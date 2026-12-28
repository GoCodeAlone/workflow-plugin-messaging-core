#!/usr/bin/env bash
# Native Linux/amd64 snapshot only. No release tag, upload, or credential input.
set -euo pipefail
[[ $# == 1 && "$1" == /* ]] || exit 1
wfctl=$1
[[ "$(uname -s)/$(uname -m)" == Linux/x86_64 ]] || exit 1
[[ -f "$wfctl" && ! -L "$wfctl" && -x "$wfctl" ]] || exit 1
printf '%s  %s\n' 046b445cf14ba53d7b4185b43ebd20528a7c118b33dcb8a7c38cd5094e274fb0 "$wfctl" | sha256sum -c -
scratch="$(mktemp -d "${RUNNER_TEMP:?}/messaging-native-snapshot.XXXXXXXX")"
cleanup() {
  local rc=$?
  trap - EXIT
  # Go module trees are read-only by default; clean only our explicit cache.
  if GOMODCACHE="$scratch/mod" go clean -modcache >"$scratch/cleanup.log" 2>&1; then
    if rm -rf -- "$scratch"; then
      exit "$rc"
    fi
  fi
  echo "::error::Could not clean owned native snapshot scratch" >&2
  if [[ "$rc" == 0 ]]; then rc=1; fi
  exit "$rc"
}
export HOME="$scratch/home" GOMODCACHE="$scratch/mod" GOCACHE="$scratch/build"
export XDG_CONFIG_HOME="$HOME/.config"
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_TERMINAL_PROMPT=0
export GOPROXY=https://proxy.golang.org GOSUMDB=sum.golang.org GOTOOLCHAIN=local
export GOAUTH=off GOWORK=off GOENV=off
mkdir -p "$XDG_CONFIG_HOME"
configure_owned_telemetry() {
  # The Go command may otherwise launch a sidecar that recreates HOME after rm.
  [[ "$HOME" == "$scratch/home" && "$XDG_CONFIG_HOME" == "$HOME/.config" ]] || return 1
  # These inherited Go test/sidecar flags can override or bypass normal mode.
  unset TEST_TELEMETRY_DIR GO_TELEMETRY_CHILD GO_TELEMETRY_CHILD_UPLOAD || return 1
  go telemetry off || return 1
  local expected effective
  case "$(uname -s)" in
    Linux) expected="$XDG_CONFIG_HOME/go/telemetry" ;;
    Darwin) expected="$HOME/Library/Application Support/go/telemetry" ;;
    *) return 1 ;;
  esac
  effective="$(go env GOTELEMETRY GOTELEMETRYDIR GOTOOLCHAIN)" || return 1
  [[ "$effective" == "off"$'\n'"$expected"$'\nlocal' ]] || return 1
  [[ -f "$expected/mode" && ! -L "$expected/mode" && ! -e "$expected/local" && ! -e "$expected/upload" ]]
}
# Do not launch another Go command or delete an uncertain HOME if this fails.
configure_owned_telemetry || { echo "::error::Owned Go telemetry-off setup failed" >&2; exit 1; }
trap cleanup EXIT
# Verified official immutable GoReleaser v2.20.7 assets; no action token.
url=https://github.com/goreleaser/goreleaser/releases/download/v2.20.7
curl --proto '=https' --proto-redir '=https' --fail --silent --show-error --location --max-time 120 --max-filesize 5271 \
  "$url/checksums.txt" -o "$scratch/checksums.txt"
curl --proto '=https' --proto-redir '=https' --fail --silent --show-error --location --max-time 120 --max-filesize 29440235 \
  "$url/goreleaser_Linux_x86_64.tar.gz" -o "$scratch/goreleaser.tar.gz"
printf '%s  %s\n' 8eb18c440a5009e9c2c5961e1f227f482fe3e91e26e55665f2af6772beec40df "$scratch/checksums.txt" | sha256sum -c -
printf '%s  %s\n' 64e922d54505a8ac65e01b8d494833092c28310c49f4601a41a9d5bc7cda8553 "$scratch/goreleaser.tar.gz" | sha256sum -c -
grep -Fxq '64e922d54505a8ac65e01b8d494833092c28310c49f4601a41a9d5bc7cda8553  goreleaser_Linux_x86_64.tar.gz' "$scratch/checksums.txt"
# Materialize only the pinned executable, never extract archive paths.
python3 - "$scratch" <<'PY'
import os, pathlib, shutil, sys, tarfile
p = pathlib.Path(sys.argv[1])
with tarfile.open(p / "goreleaser.tar.gz", "r:gz") as archive:
    matches = [m for m in archive if m.name == "goreleaser"]
    assert len(matches) == 1
    member = matches[0]
    assert member.isreg() and 0 < member.size <= 128 * 1024**2 and member.mode & 0o111
    with archive.extractfile(member) as source, (p / "goreleaser").open("xb") as target:
        shutil.copyfileobj(source, target)
    assert (p / "goreleaser").stat().st_size == member.size
    os.chmod(p / "goreleaser", 0o700)
# Only narrow the platform matrix; leave archive, hooks, link flags and release
# settings exactly as tracked. Refuse a changed target list until reviewed.
config = pathlib.Path(".goreleaser.yaml").read_bytes()
matrix = b"    goos:\n      - linux\n      - darwin\n    goarch:\n      - amd64\n      - arm64\n"
assert config.count(matrix) == 1
native = config.replace(matrix, b"    goos:\n      - linux\n    goarch:\n      - amd64\n", 1)
assert b"\nsnapshot:" not in native
with (p / "snapshot.yaml").open("xb") as f:
    f.write(native)
# The numeric stamp is a deliberate synthetic compatibility fixture, not a tag.
with (p / "numeric.yaml").open("xb") as f:
    f.write(native + b"\nsnapshot:\n  version_template: \"0.0.999999\"\n")
PY
"$scratch/goreleaser" --version | tee "$scratch/version.log"
grep -Eq '(^|[[:space:]])v?2\.20\.7([[:space:]]|$)' "$scratch/version.log"
"$wfctl" plugin validate-contract .
cp plugin.json "$scratch/original-plugin.json"
"$scratch/goreleaser" check --config "$scratch/snapshot.yaml"
# Snapshot implies skip publish/announce/validate; explicit skip publish as well.
"$scratch/goreleaser" release --snapshot --clean --skip=publish --config "$scratch/snapshot.yaml" --timeout=10m
# wfctl v0.63.2 unwraps to strconv.ErrSyntax, dropping Validate's context.
# The separately observed basic result below binds the exact manifest.
native_default_refused() {
  [[ "$1" == 1 ]] || return 1
  printf '%s\n' 'error: invalid syntax' | cmp -s - "$2"
}
# Observe the actual default prerelease stamp, not a fabricated one.
default_version="$(jq -er '.version | strings | select(test("^[0-9]+\\.[0-9]+\\.[0-9]+-SNAPSHOT-[0-9a-f]+$"))' plugin.json)"
printf 'DEFAULT_SNAPSHOT_VERSION=%s\n' "$default_version"
sha256sum plugin.json
status=0
"$wfctl" plugin validate-contract . >"$scratch/default-basic.log" 2>&1 || status=$?
cat "$scratch/default-basic.log"
[[ "$status" == 1 ]]
grep -Fq "manifest: invalid version \"$default_version\"" "$scratch/default-basic.log"
grep -Fq '1 contract check(s) failed' "$scratch/default-basic.log"
status=0
bash scripts/verify-native-release.sh "$wfctl" >"$scratch/default-native.log" 2>&1 || status=$?
cat "$scratch/default-native.log"
native_default_refused "$status" "$scratch/default-native.log"
status=0
"$wfctl" plugin validate-contract --for-publish --tag "v$default_version" --release-dir . . >"$scratch/default-strict.log" 2>&1 || status=$?
cat "$scratch/default-strict.log"
[[ "$status" == 1 ]]
grep -Fq "manifest: invalid version \"$default_version\"" "$scratch/default-strict.log"
grep -Fq "tag \"v$default_version\" is not release-grade semver" "$scratch/default-strict.log"
grep -Fq '2 contract check(s) failed' "$scratch/default-strict.log"
printf 'DEFAULT_SNAPSHOT_REFUSED_AS_EXPECTED_NOT_RELEASE_QUALIFICATION\n'

# Both builds use the same exact source, modulo the normal manifest stamp.
# Preserve the actual default stamp evidence before the next snapshot.
git diff --exit-code -- go.mod go.sum
cp "$scratch/original-plugin.json" plugin.json
"$wfctl" plugin validate-contract .
"$scratch/goreleaser" check --config "$scratch/numeric.yaml"
"$scratch/goreleaser" release --snapshot --clean --skip=publish --config "$scratch/numeric.yaml" --timeout=10m
bash scripts/verify-native-release.sh "$wfctl" | tee "$scratch/native.log"
[[ "$(grep -c '^NATIVE_BINARY=' "$scratch/native.log")" == 1 ]]
binary="$(sed -n 's/^NATIVE_BINARY=//p' "$scratch/native.log")"
"$wfctl" plugin validate-contract .
version="$(python3 - "$binary" <<'PY'
import hashlib, json, pathlib, re, stat, sys, tarfile
plugin = "workflow-plugin-messaging-core"
archive_name = plugin + "-linux-amd64.tar.gz"
def file(path, cap):
    p = pathlib.Path(path)
    assert p.is_file() and not p.is_symlink() and 0 < p.stat().st_size <= cap
    assert all(not parent.is_symlink() for parent in p.parents)
    return p
def digest(p):
    with p.open("rb") as f:
        return hashlib.file_digest(f, "sha256").hexdigest()
rows = json.loads(file("dist/artifacts.json", 1024**2).read_bytes())
assert isinstance(rows, list) and all(isinstance(r, dict) for r in rows)
archives = [r for r in rows if r.get("type") == "Archive"]
binaries = [r for r in rows if r.get("type") == "Binary"]
assert len(archives) == len(binaries) == 1
a, b = archives[0], binaries[0]
assert (a["goos"], a["goarch"], a["name"], a["path"]) == ("linux", "amd64", archive_name, "dist/" + archive_name)
assert b["path"] == sys.argv[1] and (b["goos"], b["goarch"]) == ("linux", "amd64")
archive = file(a["path"], 256 * 1024**2)
binary = file(b["path"], 256 * 1024**2)
manifest = file("plugin.json", 1024**2)
version = json.loads(manifest.read_bytes())["version"]
assert version == "0.0.999999"
checks = [r for r in rows if r.get("type") == "Checksum"]
assert len(checks) == 1
cs = checks[0]
assert cs["name"] == plugin + "_" + version + "_checksums.txt" and cs["path"] == "dist/" + cs["name"]
assert file(cs["path"], 1024**2).read_text().splitlines() == [digest(archive) + "  " + archive_name]
expected = {plugin: binary, "plugin.json": manifest,
            "plugin.contracts.json": file("plugin.contracts.json", 1024**2),
            "LICENSE": file("LICENSE", 1024**2)}
seen = set()
with tarfile.open(archive, "r|gz") as t:
    for m in t:
        assert m.name in expected and m.name not in seen and m.isreg()
        seen.add(m.name)
        want = expected[m.name]
        assert m.size == want.stat().st_size
        if m.name == plugin:
            assert m.mode & 0o111 and not m.mode & (stat.S_ISUID | stat.S_ISGID)
        with t.extractfile(m) as f:
            h = hashlib.file_digest(f, "sha256").hexdigest()
        assert h == digest(want)
assert seen == set(expected)
print("Native archive SHA256 " + digest(archive), file=sys.stderr)
print("Native binary SHA256 " + digest(binary), file=sys.stderr)
print(version)
PY
)"
git diff --exit-code -- go.mod go.sum
[[ "$version" == 0.0.999999 ]]
printf 'SYNTHETIC_NUMERIC_NATIVE_SNAPSHOT_VERIFIED_NOT_PUBLISH_QUALIFICATION version=%s\n' "$version"
