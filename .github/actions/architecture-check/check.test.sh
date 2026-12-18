#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script="$script_dir/check.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/../../scripts/test-lib.sh"

gowork_go() {
  mkdir -p "$1/.github/actions/architecture-check"
  printf 'go %s\n\nuse ./packages/envoy\n' "$2" > "$1/go.work"
}

gowork_toolchain() {
  mkdir -p "$1/.github/actions/architecture-check"
  printf 'go %s\n\ntoolchain go%s\n\nuse ./packages/envoy\n' "$2" "$3" > "$1/go.work"
}

standin_go() {
  mkdir -p "$1/bin"
  cat > "$1/bin/go" <<SCRIPT
#!/usr/bin/env bash
if [ "\$1" = "env" ] && [ "\$2" = "GOVERSION" ]; then
  echo "$2"
else
  echo "stand-in go: unexpected arguments: \$*" >&2
  exit 1
fi
SCRIPT
  chmod +x "$1/bin/go"
}

standin_go_env() {
  mkdir -p "$1/bin"
  cat > "$1/bin/go" <<SCRIPT
#!/usr/bin/env bash
if [ "\$1" = "env" ] && [ "\$2" = "GOVERSION" ]; then
  if [ "\$GOTOOLCHAIN" = "local" ] && [ "\$GOWORK" = "off" ] && [ "\$GOENV" = "off" ]; then
    echo "$2"
  else
    echo "$3"
  fi
else
  echo "stand-in go: unexpected arguments: \$*" >&2
  exit 1
fi
SCRIPT
  chmod +x "$1/bin/go"
}

echo "case: the Go on PATH matches go.work's go line"
d="$work/match"
gowork_go "$d" "1.27.3"
standin_go "$d" "go1.27.3"
out=$(GITHUB_ACTION_PATH="$d/.github/actions/architecture-check" PATH="$d/bin:$PATH" \
  bash "$check_script" go-path 2>&1) && status=0 || status=$?
check "exits 0" "$(is "$status" 0)"

echo "case: the Go on PATH differs from go.work's go line"
d="$work/mismatch"
gowork_go "$d" "1.27.3"
standin_go "$d" "go1.26.0"
out=$(GITHUB_ACTION_PATH="$d/.github/actions/architecture-check" PATH="$d/bin:$PATH" \
  bash "$check_script" go-path 2>&1) && status=0 || status=$?
check "exits 2" "$(is "$status" 2)"
check "names the Go on PATH" "$(contains "$out" 'go1.26.0')"
check "names the go.work release" "$(contains "$out" 'go1.27.3')"
check "names go.work as its source" "$(contains "$out" 'go.work names go1.27.3')"
check "says to install the go.work release" "$(contains "$out" 'install go1.27.3 before the action')"

echo "case: a module's go.mod names an older language version, and go.work's release still decides"
d="$work/module-language-version"
gowork_go "$d" "1.27.3"
mkdir -p "$d/packages/envoy"
printf 'module example\n\ngo 1.26.0\n' > "$d/packages/envoy/go.mod"
standin_go "$d" "go1.27.3"
out=$(GITHUB_ACTION_PATH="$d/.github/actions/architecture-check" PATH="$d/bin:$PATH" \
  bash "$check_script" go-path 2>&1) && status=0 || status=$?
check "exits 0" "$(is "$status" 0)"

echo "case: a tree with no go.work at its root is refused"
d="$work/no-go-work"
mkdir -p "$d/.github/actions/architecture-check" "$d/packages/envoy"
printf 'module example\n\ngo 1.27.3\n' > "$d/packages/envoy/go.mod"
standin_go "$d" "go1.27.3"
out=$(GITHUB_ACTION_PATH="$d/.github/actions/architecture-check" PATH="$d/bin:$PATH" \
  bash "$check_script" go-path 2>&1) && status=0 || status=$?
check "exits 2" "$(is "$status" 2)"
check "names the missing go.work" "$(contains "$out" 'go.work not found')"

echo "case: go.work has a toolchain line and the Go on PATH matches it"
d="$work/toolchain-match"
gowork_toolchain "$d" "1.27.0" "1.27.3"
standin_go "$d" "go1.27.3"
out=$(GITHUB_ACTION_PATH="$d/.github/actions/architecture-check" PATH="$d/bin:$PATH" \
  bash "$check_script" go-path 2>&1) && status=0 || status=$?
check "exits 0 when Go matches the toolchain line" "$(is "$status" 0)"

echo "case: go.work has a toolchain line and the Go on PATH matches the go line, not the toolchain"
d="$work/toolchain-mismatch"
gowork_toolchain "$d" "1.27.0" "1.27.3"
standin_go "$d" "go1.27.0"
out=$(GITHUB_ACTION_PATH="$d/.github/actions/architecture-check" PATH="$d/bin:$PATH" \
  bash "$check_script" go-path 2>&1) && status=0 || status=$?
check "exits 2 when Go matches go line but not toolchain line" "$(is "$status" 2)"
check "names the toolchain release" "$(contains "$out" 'go1.27.3')"
check "says to install the toolchain release" "$(contains "$out" 'install go1.27.3 before the action')"

echo "case: the caller's GOTOOLCHAIN/GOWORK/GOENV cannot change the version"
d="$work/env-pinned"
gowork_go "$d" "1.27.3"
standin_go_env "$d" "go1.27.3" "go1.28.0"
out=$(GITHUB_ACTION_PATH="$d/.github/actions/architecture-check" PATH="$d/bin:$PATH" \
  bash "$check_script" go-path 2>&1) && status=0 || status=$?
check "exits 0 with pinned settings" "$(is "$status" 0)"
out=$(GITHUB_ACTION_PATH="$d/.github/actions/architecture-check" PATH="$d/bin:$PATH" \
  GOTOOLCHAIN=auto GOWORK='' GOENV='' \
  bash "$check_script" go-path 2>&1) && status=0 || status=$?
check "still exits 0 even when the caller sets GOTOOLCHAIN=auto" "$(is "$status" 0)"

echo "case: a go line without a patch number is refused"
d="$work/no-patch"
gowork_go "$d" "1.27"
standin_go "$d" "go1.27.0"
out=$(GITHUB_ACTION_PATH="$d/.github/actions/architecture-check" PATH="$d/bin:$PATH" \
  bash "$check_script" go-path 2>&1) && status=0 || status=$?
check "exits 2" "$(is "$status" 2)"
check "names the incomplete release" "$(contains "$out" 'go1.27')"
check "says path mode needs a full release" "$(contains "$out" 'path mode needs a full release')"

echo "case: an unknown mode is refused"
out=$(GITHUB_ACTION_PATH="$d/.github/actions/architecture-check" \
  bash "$check_script" banana 2>&1) && status=0 || status=$?
check "exits 2" "$(is "$status" 2)"
check "prints usage" "$(contains "$out" 'usage: check.sh')"

summary "check.sh go-path"
