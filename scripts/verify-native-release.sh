#!/usr/bin/env bash
# Shared native artifact gate; caller supplies its pinned wfctl absolute path.
set -euo pipefail
[[ $# == 1 && "$1" == /* ]] || { echo "Expected one absolute wfctl path" >&2; exit 1; }
wfctl=$1
refuse() {
  echo "::error::Invalid native messaging-core artifact: $1" >&2
  exit 1
}
case "$(uname -s)/$(uname -m)" in
  Linux/x86_64|Linux/amd64) arch=amd64 ;;
  Linux/aarch64|Linux/arm64) arch=arm64 ;;
  *) refuse "unsupported runner" ;;
esac
[[ -d dist && ! -L dist && -f dist/artifacts.json && ! -L dist/artifacts.json ]] || refuse "missing or linked dist metadata"
BIN=$(jq -ers --arg arch "$arch" --arg plugin workflow-plugin-messaging-core '
  select(length == 1 and (.[0] | type) == "array") | .[0]
  | select(all(.[]; type == "object"))
  | map(select(.type == "Binary" and .goos == "linux" and .goarch == $arch))
  | select(length == 1) | .[0]
  | select(.name == $plugin and .extra.ID == $plugin)
  | .path | strings
  | select(test("\\Adist/([A-Za-z0-9_-][A-Za-z0-9_.-]*/)*" + $plugin + "\\z"))
' dist/artifacts.json) || refuse "expected one linux/$arch Binary with matching name, build ID and path"
parent=$BIN
while [[ "$parent" != dist ]]; do
  [[ "$parent" == dist/* ]] || refuse "binary path outside dist"
  parent=${parent%/*}
  [[ -d "$parent" && ! -L "$parent" ]] || refuse "missing or linked binary directory"
done
[[ -f "$BIN" && -x "$BIN" && ! -L "$BIN" ]] || refuse "expected a regular executable"
"$wfctl" plugin verify-capabilities --binary "$BIN" .
printf 'NATIVE_BINARY=%s\n' "$BIN"
