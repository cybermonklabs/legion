#!/usr/bin/env bash
# Harness for bazel/image/relock/relock.sh, the relock workflow's job, over scratch checkouts that
# hold a copy of the script, with a stand-in Bazel on PATH that logs each call, answers
# `bazel info bazel-testlogs` and writes a refresh test's undeclared outputs as a case asks.
# The entry refusals run the real relock-verify (RELOCK_VERIFY_BIN), which refuses each before it
# reads the network: an entry that lacks a field, a marker that names no line of MODULE.bazel,
# and marked lines that name no security suite, so the lock would read none. The other cases run a
# stand-in relock-verify that writes a moved lock and an empty rows record: a refresh step that
# writes outside its listed paths is refused by name; one that writes within them, with the run's
# lock and the record, lands in the upload laid out as release-push.sh relock-tree reads it; and a
# directory with no entry is a green run that runs no Bazel and uploads nothing.
#
# Run from anywhere: bash bazel/image/relock/relock.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/../../.." && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$repo_root/.github/scripts/test-lib.sh"
real_verify=$repo_root/${RELOCK_VERIFY_BIN:?RELOCK_VERIFY_BIN names the relock-verify binary}

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
unset "${!GIT_@}"
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1

mkdir -p "$work/bin"
cat > "$work/bin/bazel" <<'SH'
#!/usr/bin/env bash
# The stand-in Bazel. `test` writes each line `<path> <text>` of $STANDIN_OUTPUTS under the test's
# undeclared outputs and each `<path> <text>` of $STANDIN_CHECKOUT into the checkout, then exits
# $STANDIN_TEST_EXIT (3, a failed test, by default). `cquery --output=files` names the binary as
# Bazel does, under the execution root, $STANDIN_EXECROOT.
echo "$*" >> "$STANDIN_LOG"
case $1 in
  info)
    case $2 in
      bazel-testlogs) echo "$STANDIN_TESTLOGS" ;;
      execution_root) echo "$STANDIN_EXECROOT" ;;
    esac
    ;;
  cquery) echo bazel-out/k8-fastbuild/bin/tools/bazelci/cmd/relock-verify/relock-verify_/relock-verify ;;
  test)
    label=${*: -1}
    package=${label#//}
    package=${package%%:*}
    dir=$STANDIN_TESTLOGS/$package/${label#*:}/test.outputs
    while read -r path text; do
      [ -n "$path" ] || continue
      mkdir -p "$(dirname "$dir/$path")"
      printf '%s\n' "$text" > "$dir/$path"
    done <<<"${STANDIN_OUTPUTS:-}"
    while read -r path text; do
      [ -n "$path" ] || continue
      printf '%s\n' "$text" > "$path"
    done <<<"${STANDIN_CHECKOUT:-}"
    exit "${STANDIN_TEST_EXIT:-3}"
    ;;
esac
SH
cat > "$work/bin/relock-verify" <<'SH'
#!/usr/bin/env bash
# The stand-in relock-verify: a moved lock, a marked line at the new date and an empty record for
# each entry that names rows.
record=''
while [ $# -gt 0 ]; do
  case $1 in
    --snapshot) shift 2 ;;
    --record-dir) record=$2; shift 2 ;;
    *)
      if [ "$(jq -r '.rows' "$1")" != null ]; then
        printf '[]\n' > "$record/$(basename "$1" .json).rows.json"
      fi
      shift
      ;;
  esac
done
printf '{"relocked": true}\n' > MODULE.bazel.lock
sed -i 's/20261201T000000Z/20261214T212906Z/' MODULE.bazel
echo snapshot=20261214T212906Z
SH
chmod +x "$work/bin/bazel" "$work/bin/relock-verify"

# checkout <name> <entry text>: a committed checkout holding the script, a MODULE.bazel with two
# marked sources, its lock, a rows file, a refresh output and, unless the text is empty, the
# entry bazel/image/relock/fixture.json; sets co.
checkout() {
  co=$work/$1
  mkdir -p "$co/bazel/image/relock" "$co/image/postinst"
  cp "$script_dir/relock.sh" "$co/bazel/image/relock/relock.sh"
  cat > "$co/MODULE.bazel" <<'MODULE'
apt = use_extension("@rules_distroless//apt:extensions.bzl", "apt")
apt.sources_list(
    uris = ["https://snapshot.debian.org/archive/debian/20261201T000000Z"],  # relock:fixture
    suites = ["trixie"],
)
apt.sources_list(
    uris = ["https://snapshot.debian.org/archive/debian-security/20261201T000000Z"],  # relock:fixture
    suites = ["trixie-security"],
)
MODULE
  printf '{"committed": true}\n' > "$co/MODULE.bazel.lock"
  printf 'rows\n' > "$co/image/rows.MODULE.bazel"
  printf 'committed\n' > "$co/image/postinst/effects.txt"
  printf 'readme\n' > "$co/README"
  [ -z "$2" ] || printf '%s\n' "$2" > "$co/bazel/image/relock/fixture.json"
  git -C "$co" init -q -b main
  git -C "$co" add -A
  git -C "$co" -c user.name=fixture -c user.email=fixture@example.invalid commit -q -m seed
}

# run_relock <relock-verify> <snapshot>: the script in co, with status, stdout in out and stderr
# in err, its upload at $co.upload.
run_relock() {
  status=0
  (cd "$co" && PATH="$work/bin:$PATH" RELOCK_VERIFY=$1 STANDIN_LOG="$co.log" STANDIN_TESTLOGS="$co.testlogs" \
    bash bazel/image/relock/relock.sh "$2" "$co.upload") > "$co.out" 2> "$co.err" || status=$?
  out=$(cat "$co.out")
  err=$(cat "$co.err")
}

uploaded() {
  (cd "$co.upload" && find . -mindepth 1 ! -type d | sed 's|^\./||' | sort | tr '\n' ' ')
}

refresh_entry='{"lock_files": ["MODULE.bazel.lock"], "marker": "fixture", "rows": {"file": "image/rows.MODULE.bazel", "key": "bazel/image/keys/pgdg", "main": {"uri": "https://apt.postgresql.org/pub/repos/apt", "dist": "trixie-pgdg", "component": "main", "architecture": "amd64"}, "archive": {"uri": "https://apt-archive.postgresql.org/pub/repos/apt", "dist": "trixie-pgdg-archive", "component": "main", "architecture": "amd64"}, "rows": {"pgdg_libpq5": "newest"}}, "refresh": {"test": "//image:parity_test", "outputs": ["image/postinst"]}}'

echo "Case: a directory with no entry is a green run that runs no Bazel and uploads nothing"
checkout empty ''
run_relock "$work/bin/relock-verify" next
check "exit 0 with snapshot= and relocked=false" "$(is "$status|$out" "0|snapshot=
relocked=false")"
check "no Bazel ran and nothing is in the upload" "$(is "$([ -e "$co.log" ] && echo ran)|$([ -e "$co.upload" ] && uploaded)" "|")"

echo "Case: relock-verify refuses an entry before it reads the network"
checkout lacks-field '{"lock_files": ["MODULE.bazel.lock"], "marker": "fixture", "rows": null}'
run_relock "$real_verify" next
check "an entry that lacks a field is refused, naming the field" \
  "$(is "$status|$out|$(contains "$err" 'lacks the field "refresh"')" "1||true")"
checkout no-line '{"lock_files": ["MODULE.bazel.lock"], "marker": "listener", "rows": null, "refresh": null}'
run_relock "$real_verify" next
check "a marker that names no line is refused" \
  "$(is "$status|$out|$(contains "$err" 'no line of MODULE.bazel is marked # relock:listener')" "1||true")"
checkout no-security '{"lock_files": ["MODULE.bazel.lock"], "marker": "fixture", "rows": null, "refresh": null}'
sed -i '/debian-security/s/  # relock:fixture$//' "$co/MODULE.bazel"
git -C "$co" -c user.name=fixture -c user.email=fixture@example.invalid commit -q -am "no marked security suite"
run_relock "$real_verify" next
check "a lock without its security suite is refused" \
  "$(is "$status|$out|$(contains "$err" 'name no debian-security snapshot')" "1||true")"
check "no refusal ran Bazel or uploaded a file" "$(is "$([ -e "$co.log" ] && echo ran)|$(uploaded)" "|")"

echo "Case: a refresh step that writes outside its listed paths is refused"
checkout outside "$refresh_entry"
STANDIN_OUTPUTS=$'postinst/effects.txt regenerated\nother.txt planted' run_relock "$work/bin/relock-verify" next
check "the file outside image/postinst is named, and nothing is uploaded but the record" \
  "$(is "$status|$out|$(contains "$err" 'wrote image/other.txt, outside its listed paths image/postinst')|$(uploaded)" "1||true|fixture.rows.json ")"
checkout checkout-write "$refresh_entry"
STANDIN_CHECKOUT='README rewritten' run_relock "$work/bin/relock-verify" next
check "a refresh step that changes another file of the checkout is refused, naming it" \
  "$(is "$status|$(contains "$err" 'the relock changed README, which no relock entry lists')" "1|true")"
checkout broken "$refresh_entry"
STANDIN_TEST_EXIT=1 run_relock "$work/bin/relock-verify" next
check "a refresh step that does not run to its result is refused" \
  "$(is "$status|$(contains "$err" 'did not run to its result (bazel exited 1)')" "1|true")"

echo "Case: a relock lands in the upload laid out as relock-tree reads it"
checkout relocked "$refresh_entry"
STANDIN_OUTPUTS=$'postinst/effects.txt regenerated\npostinst/hash/link regenerated' run_relock "$work/bin/relock-verify" next
check "exit 0 with the run's snapshot and relocked=true" "$(is "$status|$out" "0|snapshot=20261214T212906Z
relocked=true")"
check "the upload holds the lock and the refresh output at their paths, and the record beside them" \
  "$(is "$(uploaded)" "MODULE.bazel.lock fixture.rows.json image/postinst/effects.txt image/postinst/hash/link snapshot.txt ")"
check "snapshot.txt holds the run's snapshot" "$(is "$(cat "$co.upload/snapshot.txt")" 20261214T212906Z)"
check "the refresh step ran uncached against the lock, and the lock's consistency was read after it" \
  "$(is "$(cat "$co.log")" "test --nocache_test_results --lockfile_mode=error --nozip_undeclared_test_outputs -- //image:parity_test
info bazel-testlogs
mod deps --lockfile_mode=error")"

checkout committed "$refresh_entry"
cat > "$work/bin/relock-verify-committed" <<'SH'
#!/usr/bin/env bash
exit 0
SH
chmod +x "$work/bin/relock-verify-committed"
run_relock "$work/bin/relock-verify-committed" committed
check "committed, with nothing changed: relocked=false and nothing uploaded" "$(is "$status|$out|$(uploaded)" "0|snapshot=
relocked=false|")"
STANDIN_OUTPUTS='postinst/effects.txt drifted' run_relock "$work/bin/relock-verify-committed" committed
check "committed, with a refresh output that changed: refused, naming it" \
  "$(is "$status|$(contains "$err" 'at the committed snapshot the run changed image/postinst')" "1|true")"

echo "Case: with no RELOCK_VERIFY, the script builds relock-verify and runs it from the execution root"
checkout built "$refresh_entry"
built=$co.execroot/bazel-out/k8-fastbuild/bin/tools/bazelci/cmd/relock-verify/relock-verify_
mkdir -p "$built"
cp "$work/bin/relock-verify" "$built/relock-verify"
STANDIN_EXECROOT="$co.execroot" run_relock '' next
check "exit 0, relocked by the built binary" "$(is "$status|$out" "0|snapshot=20261214T212906Z
relocked=true")"
check "it built relock-verify and read its path under the execution root, where no bazel-out link of the checkout leads" \
  "$(is "$(head -n 3 "$co.log")" "build //tools/bazelci/cmd/relock-verify
cquery --output=files //tools/bazelci/cmd/relock-verify
info execution_root")"

summary "relock.sh: no entry, relock-verify's entry refusals, a refresh step's paths and the upload's layout"
