//go:build linux || darwin

package messaging_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReleaseNativeArtifactSelection(t *testing.T) {
	data, err := os.ReadFile(".github/workflows/release.yml")
	if err != nil {
		t.Fatal(err)
	}
	const invocation = "      - name: Verify capabilities (runtime truth-check)\n        run: bash scripts/verify-native-release.sh \"${{ runner.temp }}/wfctl-bin/wfctl\"\n"
	if strings.Count(string(data), invocation) != 1 {
		t.Fatal("expected one shared release capability check")
	}
	gate, err := filepath.Abs("scripts/verify-native-release.sh")
	if err != nil {
		t.Fatal(err)
	}
	find := func(name string) string {
		t.Helper()
		path, err := exec.LookPath(name)
		if err != nil {
			if os.Getenv("GITHUB_ACTIONS") == "true" {
				t.Fatalf("required release fixture tool %s: %v", name, err)
			}
			t.Skipf("release fixture requires %s", name)
		}
		return path
	}
	bash, jq := find("bash"), find("jq")
	const plugin = "workflow-plugin-messaging-core"
	for _, name := range []string{
		"amd64", "arm64", "verifier-failure",
		"unsupported-runner", "wrong-os", "wrong-arch", "wrong-type", "wrong-name", "wrong-build",
		"empty", "duplicate", "malformed", "not-array", "multiple-documents", "missing-path", "nonstring-path",
		"wrong-basename", "missing-file", "directory", "nonexecutable", "traversal", "outside",
		"symlink-file", "symlink-parent", "symlink-grandparent", "symlink-dist",
	} {
		t.Run(name, func(t *testing.T) {
			work := t.TempDir()
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			write := func(rel, content string, mode os.FileMode) {
				t.Helper()
				must(os.WriteFile(filepath.Join(work, rel), []byte(content), mode))
			}
			machine, arch, other := "x86_64", "amd64", "arm64"
			if name == "arm64" {
				machine, arch, other = "aarch64", "arm64", "amd64"
			} else if name == "unsupported-runner" {
				machine = "riscv64"
			}
			must(os.Mkdir(filepath.Join(work, "bin"), 0o700))
			must(os.Mkdir(filepath.Join(work, "wfctl-bin"), 0o700))
			write("bin/uname", "#!/bin/sh\ncase \"$1\" in -s) echo Linux;; -m) echo "+machine+";; *) exit 1;; esac\n", 0o700)
			write("bin/wfctl", "#!/bin/sh\necho ambient >> receipt\nexit 99\n", 0o700)
			verifier := "#!/bin/sh\nprintf '%s\\n' \"$0\" \"$@\" >> receipt\n"
			if name == "verifier-failure" {
				verifier += "exit 42\n"
			}
			write("wfctl-bin/wfctl", verifier, 0o700)

			// Even invalid paths point to an existing executable where possible.
			// The fake verifier records argv only and never runs the artifact.
			dir := "dist/" + plugin + "_linux_" + arch
			bin := dir + "/" + plugin
			if name == "symlink-dist" {
				must(os.Mkdir(filepath.Join(work, "actual"), 0o700))
				must(os.Symlink("actual", filepath.Join(work, "dist")))
			}
			must(os.MkdirAll(filepath.Join(work, dir), 0o700))
			row := map[string]any{"type": "Binary", "goos": "linux", "goarch": arch, "name": plugin, "extra": map[string]string{"ID": plugin}}
			switch name {
			case "wrong-os":
				row["goos"] = "darwin"
			case "wrong-arch":
				row["goarch"] = other
			case "wrong-type":
				row["type"] = "Archive"
			case "wrong-name":
				row["name"] = plugin + "-helper"
			case "wrong-build":
				row["extra"] = map[string]string{"ID": "other"}
			case "wrong-basename":
				bin += "-helper"
			case "traversal":
				bin = dir + "/../" + plugin
			case "outside":
				bin = plugin
			case "symlink-parent", "symlink-grandparent":
				must(os.Symlink(filepath.Base(dir), filepath.Join(work, "dist", "alias")))
				bin = "dist/alias/" + plugin
				if name == "symlink-grandparent" {
					must(os.Mkdir(filepath.Join(work, dir, "nested"), 0o700))
					bin = "dist/alias/nested/" + plugin
				}
			}
			switch name {
			case "missing-file":
			case "directory":
				must(os.Mkdir(filepath.Join(work, bin), 0o700))
			case "nonexecutable":
				write(bin, "inert", 0o600)
			case "symlink-file":
				write(dir+"/other", "inert", 0o700)
				must(os.Symlink("other", filepath.Join(work, bin)))
			default:
				write(bin, "inert", 0o700)
			}
			row["path"] = bin
			rows := []map[string]any{row}
			switch name {
			case "amd64", "arm64":
				rows = append([]map[string]any{{"type": "Binary", "goos": "linux", "goarch": other, "name": plugin, "extra": map[string]string{"ID": plugin}, "path": "dist/other/" + plugin}}, row)
			case "missing-path":
				delete(row, "path")
			case "nonstring-path":
				row["path"] = 17
			case "empty":
				rows = []map[string]any{}
			case "duplicate":
				rows = append(rows, row)
			}
			raw, err := json.Marshal(rows)
			must(err)
			switch name {
			case "malformed":
				raw = []byte("[")
			case "not-array":
				raw, err = json.Marshal(map[string]any{"binary": row})
				must(err)
			case "multiple-documents":
				raw = append(raw, []byte("\n[]")...)
			}
			write("dist/artifacts.json", string(raw), 0o600)

			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, bash, gate, filepath.Join(work, "wfctl-bin", "wfctl"))
			cmd.Dir = work
			cmd.Env = []string{"PATH=" + filepath.Join(work, "bin") + ":" + filepath.Dir(jq) + ":/usr/bin:/bin", "RUNNER_TEMP=" + work}
			cmd.WaitDelay = time.Second
			output, runErr := cmd.CombinedOutput()
			got, readErr := os.ReadFile(filepath.Join(work, "receipt"))
			switch name {
			case "amd64", "arm64", "verifier-failure":
				want := filepath.Join(work, "wfctl-bin", "wfctl") + "\nplugin\nverify-capabilities\n--binary\n" + bin + "\n.\n"
				if readErr != nil || string(got) != want {
					t.Fatalf("expected one exact invocation, got %q, read=%v run=%v output=%s", got, readErr, runErr, output)
				}
				var exit *exec.ExitError
				if name == "verifier-failure" {
					if !errors.As(runErr, &exit) || exit.ExitCode() != 42 {
						t.Fatalf("verifier exit not preserved: %v", runErr)
					}
				} else if runErr != nil {
					t.Fatalf("valid artifact refused: %v output=%s", runErr, output)
				}
				if name == "verifier-failure" {
					if strings.Contains(string(output), "NATIVE_BINARY=") {
						t.Fatalf("failed verifier produced success receipt: %s", output)
					}
				} else if string(output) != "NATIVE_BINARY="+bin+"\n" {
					t.Fatalf("missing exact verified binary receipt: %s", output)
				}
			default:
				if runErr == nil || !os.IsNotExist(readErr) || !strings.Contains(string(output), "::error::Invalid native messaging-core artifact") || strings.Contains(string(output), "NATIVE_BINARY=") {
					t.Fatalf("expected selection refusal before verification: err=%v receipt=%q read=%v output=%s", runErr, got, readErr, output)
				}
			}
		})
	}
}
