#!/usr/bin/env bash
# Tests for sandbox-rc.sh, the lines setup-bazel adds to ~/.bazelrc for the hermetic
# linux-sandbox: the option lines and the system mounts, the digest over exactly those, and the
# mount of each tool's directory, which never shows the checkout or Bazel's output user root.
# Each case runs the real script with a fixture HOME, RUNNER_TEMP, GITHUB_WORKSPACE and PATH.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
rc="$script_dir/sandbox-rc.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
failures=0
cases=0

# check NAME COMMAND...: one check, which passes where COMMAND succeeds.
check() {
  local name=$1
  shift
  cases=$((cases + 1))
  if "$@"; then
    echo "  ok: $name"
  else
    echo "  FAIL: $name" >&2
    failures=$((failures + 1))
  fi
}
line() { grep -qxF -- "$2" <<< "$1"; }
no_line() { ! grep -qxF -- "$2" <<< "$1"; }
no_text() { ! grep -qF -- "$2" <<< "$1"; }
digest() { sed -n 's/^test --test_env=LEGION_TEST_SANDBOX=linux-sandbox-//p' <<< "$1"; }
mount() { printf 'build --sandbox_add_mount_pair=%s' "$1"; }

home=$work/home
temp=$home/work/_temp
checkout=$home/work/legion/legion
mkdir -p "$temp/tool-a/bin" "$temp/claude-code-1/node_modules/.bin" "$temp/with space/bin" "$home/.bun/bin" \
  "$home/.cache/go-build" "$home/.cache/bazel" "$home/go/pkg/mod" "$checkout/node_modules/.bin" "$work/ms-playwright"
touch "$temp/claude-code-1/node_modules/.bin/claude" "$temp/run-identity.env"
# Two other spellings of the checkout: a link to HOME, which holds it, and a link to the checkout.
ln -s "$home" "$work/home-link"
ln -s "$checkout" "$work/checkout-link"
# Links to HOME and RUNNER_TEMP, for a job whose variables name them so, and a link to /usr/bin.
ln -s "$home" "$work/home-alias"
ln -s "$temp" "$work/temp-alias"
ln -s /usr/bin "$work/system-bin-link"
mkdir -p "$temp/tool-b/bin" "$temp/tool-b/lib"
# The resolver configuration in each layout a runner has: a link to a stub outside the system
# directories (a hosted runner's /run/systemd/resolve), a link into the checkout, a file under a
# system directory (a container's /etc/resolv.conf), and none.
mkdir -p "$work/run/resolve"
touch "$work/run/resolve/stub-resolv.conf" "$checkout/resolv.conf"
ln -s "$work/run/resolve/stub-resolv.conf" "$work/resolv-stub"
ln -s "$checkout/resolv.conf" "$work/resolv-in-checkout"

# run PATH [FILE]: the script's output (its errors in $work/err, its status in $status) in a job
# whose PATH is PATH and the system's own directories, whose checkout is $workspace, whose HOME and
# RUNNER_TEMP are $run_home and $run_temp, and whose resolver configuration is $run_resolv.
workspace=$checkout
run_home=$home
run_temp=$temp
run_resolv=$work/no-resolv.conf
run() {
  status=0
  out=$(env -i HOME="$run_home" RUNNER_TEMP="$run_temp" GITHUB_WORKSPACE="$workspace" PATH="$1:/usr/bin:/bin" \
    GOCACHE="$home/.cache/go-build" GOMODCACHE="$home/go/pkg/mod" SANDBOX_RC_RESOLV_CONF="$run_resolv" \
    LEGION_TEST_CLAUDE="$temp/claude-code-1/node_modules/.bin/claude" PLAYWRIGHT_BROWSERS_PATH="$work/ms-playwright" \
    bash "$rc" ${2:+"$2"} 2> "$work/err") || status=$?
  err=$(cat "$work/err")
}

echo "case: the option lines, the system mounts, the digest, then the tools"
run "$temp/tool-a/bin:$home/.bun/bin:$checkout/node_modules/.bin:$home:/usr/local/bin:$work/missing:relative/bin"
check "exits 0" [ "$status" = 0 ]
check "the hermetic sandbox is on" line "$out" "build --experimental_use_hermetic_linux_sandbox"
check "the strategy is pinned" line "$out" "build --spawn_strategy=worker,linux-sandbox,local"
check "/usr is mounted" line "$out" "$(mount /usr)"
check "/etc is mounted" line "$out" "$(mount /etc)"
check "a 12-hex digest" [ -n "$(digest "$out" | grep -xE '[0-9a-f]{12}')" ]
check "a tool under RUNNER_TEMP brings its install directory" line "$out" "$(mount "$temp/tool-a")"
check "a tool under HOME brings its directory under HOME" line "$out" "$(mount "$home/.bun")"
check "a pinned tool's variable brings its install directory" line "$out" "$(mount "$temp/claude-code-1")"
check "GOMODCACHE brings ~/go" line "$out" "$(mount "$home/go")"
check "the browsers outside HOME and RUNNER_TEMP are mounted as their directory" line "$out" "$(mount "$work/ms-playwright")"
check "the run's identity file is not mounted" no_text "$out" "run-identity.env"
check "RUNNER_TEMP is not mounted" no_line "$out" "$(mount "$temp")"
check "GOCACHE is mounted alone, as HOME/.cache holds Bazel's output user root" line "$out" "$(mount "$home/.cache/go-build")"
check "HOME/.cache is not mounted" no_line "$out" "$(mount "$home/.cache")"
check "HOME is not mounted" no_line "$out" "$(mount "$home")"
check "the work directory is not mounted" no_line "$out" "$(mount "$home/work")"
check "nothing of the checkout is mounted" no_text "$out" "=$checkout"
check "a tool inside the checkout is refused, by name" grep -qF "the tool directory $checkout/node_modules/.bin is, holds or lies inside $checkout" <<< "$err"
check "HOME on PATH is refused, by name" grep -qF "the tool directory $home is, holds or lies inside $checkout" <<< "$err"
check "a system directory on PATH is not mounted again" no_line "$out" "$(mount /usr/local/bin)"
check "a missing PATH entry is skipped" no_text "$out" missing
check "a relative PATH entry is skipped" no_text "$out" relative
check "each mount comes once" [ "$(grep -c -- '--sandbox_add_mount_pair=' <<< "$out")" = "$(grep -- '--sandbox_add_mount_pair=' <<< "$out" | sort -u | wc -l)" ]
check "the tool mounts follow the digest line" [ "$(sed -n '/LEGION_TEST_SANDBOX/,$p' <<< "$out" | grep -c "$temp/tool-a")" = 1 ]
first=$(digest "$out")

echo "case: another spelling of the checkout is caught"
run "$temp/tool-a/../../legion/legion/node_modules/.bin:$work/home-link:$work/checkout-link/node_modules/.bin"
check "exits 0" [ "$status" = 0 ]
check "a path through .. into the checkout is refused" grep -qF "the tool directory $checkout/node_modules/.bin is, holds or lies inside $checkout" <<< "$err"
check "a link to HOME is refused" grep -qF "the tool directory $work/home-link is, holds or lies inside $checkout" <<< "$err"
check "a path through a link to the checkout is refused" grep -qF "the tool directory $work/checkout-link/node_modules/.bin is, holds or lies inside $checkout" <<< "$err"
check "no link to HOME is mounted" no_text "$out" "$work/home-link"
check "no link to the checkout is mounted" no_text "$out" "$work/checkout-link"
check "no .. is mounted" no_text "$out" "/.."

echo "case: a system directory that holds the checkout fails the script"
workspace=/usr/share/legion-checkout-fixture/legion
run "$temp/tool-a/bin"
check "the script fails" [ "$status" = 1 ]
check "and names the directory" grep -qF "the system directory /usr is, holds or lies inside $workspace" <<< "$err"
workspace=$checkout

echo "case: the resolver configuration in each layout, outside the digest and never inside the checkout"
run_resolv=$work/resolv-stub
run "$temp/tool-a/bin"
check "a link to a stub outside the system directories mounts the stub" line "$out" "$(mount "$work/run/resolve/stub-resolv.conf")"
check "after the digest line, outside the digest" [ "$(sed -n '/LEGION_TEST_SANDBOX/,$p' <<< "$out" | grep -cxF "$(mount "$work/run/resolve/stub-resolv.conf")")" = 1 ]
with_stub=$(digest "$out")
run_resolv=/usr/bin/env
run "$temp/tool-a/bin"
check "a file under a system directory is not mounted again" no_text "$out" "$(mount /usr/bin/env)"
check "and keeps the digest" [ "$(digest "$out")" = "$with_stub" ]
run_resolv=$work/no-resolv.conf
run "$temp/tool-a/bin"
check "no resolver configuration mounts none" no_text "$out" "resolv"
check "and keeps the digest" [ "$(digest "$out")" = "$with_stub" ]
run_resolv=$work/resolv-in-checkout
run "$temp/tool-a/bin"
check "a link into the checkout fails the script" [ "$status" = 1 ]
check "and names the file" grep -qF "the file $work/resolv-in-checkout links to, $checkout/resolv.conf, is, holds or lies inside $checkout" <<< "$err"
run_resolv=$work/no-resolv.conf

echo "case: HOME and RUNNER_TEMP named through links, the tool by its real path"
run_home=$work/home-alias run_temp=$work/temp-alias
run "$temp/tool-b/bin"
run_home=$home run_temp=$temp
check "exits 0" [ "$status" = 0 ]
check "the tool's install directory is mounted, its lib beside its bin" line "$out" "$(mount "$temp/tool-b")"
check "its bin alone is not" no_line "$out" "$(mount "$temp/tool-b/bin")"

echo "case: a link to a system directory on PATH"
run "$work/system-bin-link"
check "exits 0" [ "$status" = 0 ]
check "is mounted at its own path, which no system mount holds" line "$out" "$(mount "$work/system-bin-link")"

echo "case: the digest holds the options and the system mounts, not the tools"
run "$temp/tool-a/bin"
check "another PATH keeps the digest" [ "$(digest "$out")" = "$first" ]
sed 's/^# The hermetic/# A comment changed: the hermetic/' "$script_dir/sandbox.bazelrc" > "$work/comment.bazelrc"
run "$temp/tool-a/bin" "$work/comment.bazelrc"
check "a changed comment keeps the digest" [ "$(digest "$out")" = "$first" ]
{ cat "$script_dir/sandbox.bazelrc"; echo "build --sandbox_debug"; } > "$work/option.bazelrc"
run "$temp/tool-a/bin" "$work/option.bazelrc"
check "a changed option changes the digest" [ "$(digest "$out")" != "$first" ]

echo "case: a path or a line Bazel would read otherwise is refused"
run "$temp/with space/bin"
check "a tool directory with a space fails the script" [ "$status" = 1 ]
check "and names it" grep -qF "the path '$temp/with space'" <<< "$err"
printf 'build --spawn_strategy=linux-sandbox # a\\\n' > "$work/backslash.bazelrc"
run "$temp/tool-a/bin" "$work/backslash.bazelrc"
check "an option file with a backslash is refused" [ "$status" = 1 ]

echo "$((cases - failures)) of $cases checks of sandbox-rc.sh passed"
[ "$failures" = 0 ]
