#!/usr/bin/env bash
# bun-checkout.sh publish's check of an existing install, on a scratch install of two members,
# node_modules and packages/a/node_modules. It refuses every change of a member: a dependency's
# bytes (the first refusal case, so a later pass is not a check that sees nothing) and an extra
# entry, such as the .vite-temp directory, empty or holding a bundled config, that a Vite load
# leaves in the nearest node_modules where it writes its bundle there. This repository's Vite writes
# it outside the checkout (patches/vite@5.4.21.patch), so the check holds no exception for it. A
# publication that fails partway leaves no staging directory beside the checkout.
#
# Its lock writes nothing: in a user and mount namespace of the harness's own, where the checkout
# and the directory beside it are one read-only bind mount, as linux-sandbox mounts a checkout
# outside the client's TMPDIR, a published install is verified and a missing member is refused,
# naming the command that publishes it. The mount refuses every write with EROFS for every uid,
# root's included. Two publishers of one checkout at once still take turns.
#
# Run from anywhere: bash bazel/tools/bun-checkout.test.sh
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tool=$here/bun-checkout.sh
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/bun-checkout-test.XXXXXX")
# The logs and the tar stand-in sit outside $work, which the read-only cases mount read-only.
logs=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/bun-checkout-logs.XXXXXX")
src=$work/source
root=$work/checkout
trap 'rm -rf -- "$work" "$logs"' EXIT
deps=$work/install
mkdir -p "$src/node_modules/pkg" "$src/packages/a/node_modules" "$root" "$deps"
printf 'export default 1;\n' >"$src/node_modules/pkg/index.js"
printf 'export default "a";\n' >"$src/packages/a/node_modules/dep.js"
bash "$tool" archive "$src" "$deps/install.tar" node_modules packages/a/node_modules
sha256sum "$deps/install.tar" | cut -d' ' -f1 >"$deps/install.sha256"
printf 'node_modules\npackages/a/node_modules\n' >"$deps/members.txt"
printf 'packages/a\n' >"$deps/workspaces.txt"

cases=0
failures=0
# in_read_only COMMAND...: COMMAND in a user and mount namespace of its own, where $work, the
# checkout and the directory beside it, is a read-only bind mount.
in_read_only() {
  # shellcheck disable=SC2016 # the inner bash expands $1 and $@
  unshare -rm bash -c 'mount --bind "$1" "$1" && mount -o remount,bind,ro "$1" && shift && exec "$@"' _ "$work" "$@"
}
# expect WANT NAME [read-only]: publish the install into the checkout and hold its exit status to
# WANT; with read-only, the publisher runs where the checkout is a read-only mount (in_read_only).
expect() {
  local want=$1 name=$2 mode=${3:-} got=0
  cases=$((cases + 1))
  if [ "$mode" = read-only ]; then
    in_read_only bash "$tool" publish "$deps/install.tar" "$root" >"$logs/publish.log" 2>&1 || got=$?
  else
    bash "$tool" publish "$deps/install.tar" "$root" >"$logs/publish.log" 2>&1 || got=$?
  fi
  if [ "$got" = "$want" ]; then
    echo "ok: $name (exit $got)"
  else
    echo "FAIL: $name: exit $got, want $want"
    sed 's/^/  /' "$logs/publish.log"
    failures=$((failures + 1))
  fi
}

# A publication that fails partway, here at a member whose workspace directory the checkout lacks,
# leaves no staging directory beside the checkout.
cases=$((cases + 1))
if bash "$tool" publish "$deps/install.tar" "$root" >"$logs/publish.log" 2>&1; then
  echo "FAIL: a checkout without packages/a was published"
  failures=$((failures + 1))
elif compgen -G "$work/.bun-checkout.*" >/dev/null; then
  echo "FAIL: a failed publication left $(compgen -G "$work/.bun-checkout.*")"
  failures=$((failures + 1))
else
  echo "ok: a failed publication leaves no staging directory"
fi
mkdir -p "$root/packages/a"
expect 0 "the rest of the install is published"
expect 0 "the published install is verified"

printf 'export default 2;\n' >"$root/node_modules/pkg/index.js"
expect 2 "a changed dependency is refused"
cp "$src/node_modules/pkg/index.js" "$root/node_modules/pkg/index.js"
expect 0 "the dependency restored is verified"

mkdir "$root/packages/a/node_modules/.vite-temp"
expect 2 "an empty .vite-temp in a member is refused"
printf 'export default {};\n' >"$root/packages/a/node_modules/.vite-temp/vite.config.ts.timestamp-1-1.mjs"
expect 2 "a bundled config held in a member's .vite-temp is refused"
rm -rf -- "$root/packages/a/node_modules/.vite-temp"
expect 0 "the install restored is verified"

# The checkout and the directory beside it as one read-only bind mount (in_read_only), as
# linux-sandbox mounts a checkout outside the client's TMPDIR. The first case judges the mount
# itself: a write in it must fail with EROFS. Where unshare makes no namespace, that case fails
# naming why, and the read-only cases run anyway and fail with it; none is skipped.
cases=$((cases + 1))
probe=0
# shellcheck disable=SC2016 # the inner bash expands $1
probe_out=$(in_read_only bash -c ': >"$1/.write-probe"' _ "$work" 2>&1) || probe=$?
if [ "$probe" = 0 ]; then
  rm -f -- "$work/.write-probe"
  echo "FAIL: the namespace mounts the checkout read-only: a write in it succeeded"
  failures=$((failures + 1))
elif [[ "$probe_out" == *"Read-only file system"* ]]; then
  echo "ok: the namespace mounts the checkout read-only (exit $probe: Read-only file system)"
elif [[ "$probe_out" == unshare:* ]]; then
  echo "FAIL: unshare -rm made no user and mount namespace ($probe_out): the read-only cases need one; the target is tagged requires-userns"
  failures=$((failures + 1))
else
  echo "FAIL: the namespace mounts the checkout read-only: a write in it failed (exit $probe), but not with Read-only file system: $probe_out"
  failures=$((failures + 1))
fi
expect 0 "a published install is verified in a checkout this process may not write" read-only
rm -rf -- "$root/node_modules"
expect 2 "a member missing from a checkout this process may not write is refused" read-only
cases=$((cases + 1))
if grep -qF 'bazel run //bazel/tools:publish_bun_checkout' "$logs/publish.log"; then
  echo "ok: the refusal names the command that publishes the install"
else
  echo "FAIL: the refusal does not name bazel run //bazel/tools:publish_bun_checkout"
  sed 's/^/  /' "$logs/publish.log"
  failures=$((failures + 1))
fi
expect 0 "the missing member is published once the checkout is writable"

# Two publishers of one checkout at once, into a checkout without its members: one publishes, and
# the other, waiting on the lock, verifies what the first published. The tar and the flock first on
# their PATH record each run, then run the real ones. The second publisher starts only once the
# first is in tar, which a publisher runs holding the lock, and that first tar runs the real one
# only after the second publisher has called flock on the lock the first holds, or reached tar
# itself. So a publisher that takes no lock meets the first in tar and records "start start end
# end", however late it starts; with the lock the second waits its turn, the record alternates, and
# the case also holds the first tar's wait to have ended at the second's flock. Each wait gives up
# after 30 s, which only a broken run reaches. (/proc/locks would show the waiting lock outside a
# sandbox, but linux-sandbox's /proc lists no lock, so the flock stand-in is the signal.)
mkdir -p "$logs/bin"
real_tar=$(command -v tar)
real_flock=$(command -v flock)
queued="the second publisher called flock on the lock the first holds"
cat >"$logs/bin/flock" <<EOF
#!/usr/bin/env bash
echo "flock \$\$" >>"$logs/flock-calls"
exec "$real_flock" "\$@"
EOF
cat >"$logs/bin/tar" <<EOF
#!/usr/bin/env bash
echo "start \$\$" >>"$logs/tar-runs"
reason="gave up after 30 s"
for _ in \$(seq 300); do
  if [ "\$(grep -c '^start ' "$logs/tar-runs")" -ge 2 ]; then reason="a second tar started"; break; fi
  if [ "\$(grep -c '^flock ' "$logs/flock-calls")" -ge 2 ]; then reason="$queued"; break; fi
  sleep 0.1
done
[ -s "$logs/tar-waited" ] || echo "\$reason" >"$logs/tar-waited"
status=0
"$real_tar" "\$@" || status=\$?
echo "end \$\$" >>"$logs/tar-runs"
exit \$status
EOF
chmod +x "$logs/bin/tar" "$logs/bin/flock"
rm -rf -- "$root/node_modules" "$root/packages/a/node_modules"
: >"$logs/tar-runs"
: >"$logs/flock-calls"
PATH="$logs/bin:$PATH" bash "$tool" publish "$deps/install.tar" "$root" >"$logs/one.log" 2>&1 &
one=$!
for _ in $(seq 300); do
  grep -q '^start ' "$logs/tar-runs" && break
  sleep 0.1
done
PATH="$logs/bin:$PATH" bash "$tool" publish "$deps/install.tar" "$root" >"$logs/two.log" 2>&1 &
two=$!
one_status=0
wait "$one" || one_status=$?
two_status=0
wait "$two" || two_status=$?
order=$(cut -d' ' -f1 "$logs/tar-runs" | paste -sd' ' -)
published=$(cat "$logs/one.log" "$logs/two.log" | grep -c 'published 2 of 2 member' || true)
verified=$(cat "$logs/one.log" "$logs/two.log" | grep -c 'verified the existing install' || true)
cases=$((cases + 1))
waited=$(head -n 1 "$logs/tar-waited" 2>/dev/null || true)
if [ "$one_status" = 0 ] && [ "$two_status" = 0 ] && [ "$order" = "start end start end" ] &&
  [ "$published" = 1 ] && [ "$verified" = 1 ] && [ "$waited" = "$queued" ]; then
  echo "ok: two publishers at once take turns: one publishes, the other verifies (tar runs: $order; the first tar ran once $waited)"
else
  echo "FAIL: two publishers at once: exits $one_status and $two_status, tar runs '$order', $published published and $verified verified, the first tar ran once ${waited:-it never ran}; want 0 and 0, 'start end start end', 1 and 1, once $queued"
  sed 's/^/  one: /' "$logs/one.log"
  sed 's/^/  two: /' "$logs/two.log"
  failures=$((failures + 1))
fi

if [ "$cases" -eq 0 ]; then
  echo "UNKNOWN: no case ran"
  exit 1
fi
echo "bun-checkout.test.sh: $((cases - failures)) of $cases cases passed"
[ "$failures" -eq 0 ]
