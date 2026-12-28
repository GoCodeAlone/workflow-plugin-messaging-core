//go:build linux || darwin

package messaging_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

func TestNativeSnapshotHarnessGuards(t *testing.T) {
	data, err := os.ReadFile("scripts/qualify-native-release.sh")
	if err != nil {
		t.Fatal(err)
	}
	extract := func(name string) string {
		t.Helper()
		marker := name + "() {\n"
		if strings.Count(string(data), marker) != 1 {
			t.Fatalf("expected one %s function", name)
		}
		_, after, _ := strings.Cut(string(data), marker)
		body, _, ok := strings.Cut(after, "\n}\n")
		if !ok {
			t.Fatalf("incomplete %s function", name)
		}
		return marker + body + "\n}\n"
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal(err)
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, log, rc string
		pass          bool
	}{
		{"exact-native-refusal", "error: invalid syntax\n", "1", true},
		{"wrong-status", "error: invalid syntax\n", "0", false},
		{"other-error", "error: permission denied\n", "1", false},
		{"extra-line", "error: invalid syntax\nNATIVE_BINARY=dist/x\n", "1", false},
		{"missing-linefeed", "error: invalid syntax", "1", false},
		{"extra-linefeed", "error: invalid syntax\n\n", "1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := filepath.Join(t.TempDir(), "native.log")
			if err := os.WriteFile(log, []byte(tc.log), 0o600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, bash, "-e", "-o", "pipefail", "-c",
				extract("native_default_refused")+`native_default_refused "$1" "$2"`, "guard", tc.rc, log)
			cmd.Env = []string{"PATH=/usr/bin:/bin"}
			if err := cmd.Run(); (err == nil) != tc.pass {
				t.Fatalf("unexpected refusal predicate: %v", err)
			}
		})
	}
	t.Run("foreign-home-refused-before-go", func(t *testing.T) {
		parent := t.TempDir()
		scratch := filepath.Join(parent, "owned")
		foreign := filepath.Join(parent, "foreign")
		bin := filepath.Join(parent, "bin")
		if err := os.Mkdir(bin, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(bin, "go"), []byte("#!/bin/sh\nprintf called > \"$0-called\"\nexit 42\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bash, "-e", "-o", "pipefail", "-c",
			extract("configure_owned_telemetry")+`scratch=$1; configure_owned_telemetry`, "telemetry", scratch)
		cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "HOME=" + foreign, "XDG_CONFIG_HOME=" + filepath.Join(foreign, ".config")}
		var exit *exec.ExitError
		if err := cmd.Run(); !errors.As(err, &exit) || exit.ExitCode() != 1 {
			t.Fatalf("foreign HOME was not refused: %v", err)
		}
		if _, err := os.Stat(foreign); !os.IsNotExist(err) {
			t.Fatalf("foreign HOME changed: %v", err)
		}
		if _, err := os.Stat(filepath.Join(bin, "go-called")); !os.IsNotExist(err) {
			t.Fatalf("go ran before owned HOME validation: %v", err)
		}
	})
	for _, poison := range []string{"TEST_TELEMETRY_DIR", "GO_TELEMETRY_CHILD", "GO_TELEMETRY_CHILD_UPLOAD", "all"} {
		t.Run("inherited-telemetry-"+poison, func(t *testing.T) {
			scratch := t.TempDir()
			home := filepath.Join(scratch, "home")
			xdg := filepath.Join(home, ".config")
			bin := filepath.Join(scratch, "bin")
			foreign := filepath.Join(scratch, "foreign")
			calls := filepath.Join(scratch, "calls")
			if err := os.MkdirAll(xdg, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(bin, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(bin, "go"), []byte(`#!/bin/sh
set -eu
[ "${TEST_TELEMETRY_DIR+x}${GO_TELEMETRY_CHILD+x}${GO_TELEMETRY_CHILD_UPLOAD+x}" = "" ] || exit 90
case "$(uname -s)" in
  Linux) dir="$XDG_CONFIG_HOME/go/telemetry" ;;
  Darwin) dir="$HOME/Library/Application Support/go/telemetry" ;;
  *) exit 91 ;;
esac
case "$*" in
  'telemetry off') mkdir -p "$dir"; printf 'off\n' > "$dir/mode"; printf 'off\n' >> "$CALLS" ;;
  'env GOTELEMETRY GOTELEMETRYDIR GOTOOLCHAIN') printf 'env\n' >> "$CALLS"; printf 'off\n%s\nlocal\n' "$dir" ;;
  *) exit 92 ;;
esac
`), 0o700); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, bash, "-e", "-o", "pipefail", "-c",
				extract("configure_owned_telemetry")+`scratch=$1; configure_owned_telemetry`, "guard", scratch)
			cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "HOME=" + home, "XDG_CONFIG_HOME=" + xdg, "CALLS=" + calls}
			for _, pair := range []struct{ key, value string }{
				{"TEST_TELEMETRY_DIR", foreign}, {"GO_TELEMETRY_CHILD", "1"}, {"GO_TELEMETRY_CHILD_UPLOAD", "1"},
			} {
				if poison == "all" || poison == pair.key {
					cmd.Env = append(cmd.Env, pair.key+"="+pair.value)
				}
			}
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("inherited telemetry control reached Go: %v %s", err, output)
			}
			if b, err := os.ReadFile(calls); err != nil || string(b) != "off\nenv\n" {
				t.Fatalf("unexpected Go invocation sequence: %q %v", b, err)
			}
			if _, err := os.Stat(foreign); !os.IsNotExist(err) {
				t.Fatalf("foreign telemetry directory changed: %v", err)
			}
		})
	}
	t.Run("owned-telemetry-off-no-counter-tree", func(t *testing.T) {
		scratch := t.TempDir()
		home := filepath.Join(scratch, "home")
		xdg := filepath.Join(home, ".config")
		if err := os.MkdirAll(xdg, 0o700); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bash, "-e", "-o", "pipefail", "-c",
			extract("configure_owned_telemetry")+`scratch=$1; configure_owned_telemetry; go clean -modcache; configure_owned_telemetry`, "telemetry", scratch)
		cmd.Dir = scratch
		cmd.Env = []string{"PATH=" + filepath.Dir(goBin) + ":/usr/bin:/bin", "HOME=" + home,
			"XDG_CONFIG_HOME=" + xdg, "GOMODCACHE=" + filepath.Join(scratch, "mod"), "GOCACHE=" + filepath.Join(scratch, "build"),
			"GOENV=off", "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off", "GOWORK=off"}
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("owned telemetry mode/counter preimage refused: %v %s", err, output)
		}
	})
	for _, tc := range []struct {
		name       string
		body, want int
		failClean  bool
	}{
		{"clean-success", 0, 0, false},
		{"clean-preserves-body-failure", 37, 37, false},
		{"failed-cleanup-fails-success", 0, 1, true},
		{"failed-cleanup-preserves-body-failure", 37, 37, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent := t.TempDir()
			scratch := filepath.Join(parent, "owned")
			dir := filepath.Join(scratch, "mod", "example.invalid", "mod@v1.0.0")
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			must(os.MkdirAll(dir, 0o700))
			must(os.WriteFile(filepath.Join(dir, "file"), []byte("inert"), 0o444))
			// Real Go clean -modcache must remove its own read-only module
			// directory; the fake failure uses writable files for test cleanup.
			if !tc.failClean {
				must(os.Chmod(dir, 0o555))
			}
			neighbor := filepath.Join(parent, "untouched")
			must(os.WriteFile(neighbor, []byte("sentinel"), 0o600))
			path := filepath.Dir(goBin) + ":/usr/bin:/bin"
			if tc.failClean {
				bin := filepath.Join(parent, "bin")
				must(os.Mkdir(bin, 0o700))
				must(os.WriteFile(filepath.Join(bin, "go"), []byte(`#!/bin/sh
[ "$*" = 'clean -modcache' ] && [ "$GOMODCACHE" = "$EXPECTED_MODCACHE" ] || exit 93
printf called > "$GOMODCACHE/cleanup-called"
exit 42
`), 0o700))
				path = bin + ":" + path
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			home := filepath.Join(scratch, "home")
			xdg := filepath.Join(home, ".config")
			must(os.MkdirAll(xdg, 0o700))
			run := extract("cleanup") + `scratch=$1; trap cleanup EXIT; exit "$2"`
			if !tc.failClean {
				run = extract("cleanup") + extract("configure_owned_telemetry") +
					`scratch=$1; configure_owned_telemetry; trap cleanup EXIT; exit "$2"`
			}
			cmd := exec.CommandContext(ctx, bash, "-e", "-o", "pipefail", "-c", run, "cleanup", scratch, fmt.Sprint(tc.body))
			cmd.Dir = parent
			cmd.Env = []string{"PATH=" + path, "HOME=" + home, "XDG_CONFIG_HOME=" + xdg, "GOCACHE=" + filepath.Join(scratch, "build"),
				"GOMODCACHE=" + filepath.Join(scratch, "mod"), "EXPECTED_MODCACHE=" + filepath.Join(scratch, "mod"),
				"GOENV=off", "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off", "GOWORK=off"}
			output, runErr := cmd.CombinedOutput()
			got := 0
			if runErr != nil {
				var exit *exec.ExitError
				if !errors.As(runErr, &exit) {
					t.Fatalf("cleanup process: %v", runErr)
				}
				got = exit.ExitCode()
			}
			if got != tc.want {
				t.Fatalf("cleanup exit %d want %d: %s", got, tc.want, output)
			}
			if tc.failClean {
				marker, err := os.ReadFile(filepath.Join(scratch, "mod", "cleanup-called"))
				if err != nil || string(marker) != "called" || !strings.Contains(string(output), "Could not clean owned") {
					t.Fatalf("failed cleanup witness: %q %v %s", marker, err, output)
				}
			} else {
				// The former asynchronous sidecar could recreate the directory
				// just after successful removal. Check only the exact owned path.
				for range 5 {
					if _, err := os.Stat(scratch); !os.IsNotExist(err) {
						t.Fatalf("owned scratch remains or was recreated: %v", err)
					}
					time.Sleep(20 * time.Millisecond)
				}
			}
			if b, err := os.ReadFile(neighbor); err != nil || string(b) != "sentinel" {
				t.Fatalf("neighbor changed: %q %v", b, err)
			}
		})
	}
}
