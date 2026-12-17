#!/usr/bin/env bash
# Harness for bazel/go/cc-id.sh, the C compiler identity that keys the declared go's shared build
# cache (build_cache.bzl), over a stand-in gcc first on PATH:
#   verbose      a gcc that writes a "Configured with:" line naming a version, then its version
#                line, and 1 MB more after a pause: the identity is the version line, not the
#                configure line, and the cc1 digest, and the script reads all of gcc's output, so
#                the lines after the version line cannot end it with SIGPIPE;
#   no version   a gcc whose -### names no version fails, naming the output;
#   no cc1       a gcc whose -print-prog-name=cc1 names no file, as Apple's clang installed as gcc
#                prints a bare `cc1`: the identity is the version line and a line saying so, and
#                the script exits 0;
#   no gcc       a PATH with no gcc prints that, and exits 0;
#   repeat       the gcc of the test's own PATH, 100 runs: each exits 0 and prints the first run's
#                identity. A pipeline that leaves gcc a closed pipe failed 21 of 300 runs on a
#                devbox, so it passes 100 runs about once in 1,400.
#
# Run from anywhere: bash bazel/go/cc-id.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
cc_id=$script_dir/cc-id.sh

PASS=0
FAIL=0
check() {
  if [ "$2" = true ]; then
    echo "  PASS: $1"
    PASS=$((PASS + 1))
  else
    echo "  FAIL: $1"
    FAIL=$((FAIL + 1))
  fi
}
is() { [ "$1" = "$2" ] && echo true || echo false; }
contains() { grep -qF -- "$2" <<< "$1" && echo true || echo false; }

work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/cc-id-test.XXXXXX")
trap 'rm -rf "$work"' EXIT

# stand_in <dir> <version line> [<cc1 answer>]: a gcc in <dir> whose -### writes a configure line,
# the version line (none when it is empty), then 5,000 lines of 200 bytes after 0.3 s, and whose
# -print-prog-name=cc1 prints <cc1 answer>, by default a cc1 file beside it.
stand_in() {
  mkdir -p "$1"
  printf 'the compiler proper of %s\n' "$1" > "$1/cc1"
  cat > "$1/gcc" <<EOF
#!/usr/bin/env bash
case "\$*" in
  "-print-prog-name=cc1") echo "${3:-$1/cc1}" ;;
  *)
    echo "Using built-in specs."
    echo "Configured with: ../src/configure version 9.9 --enable-languages=c"
    [ -z "$2" ] || echo "$2"
    sleep 0.3
    line=\$(printf '%0200d' 0)
    for _ in \$(seq 5000); do echo " \$line"; done
    ;;
esac
EOF
  chmod +x "$1/gcc"
}

echo "case: verbose"
stand_in "$work/verbose" "gcc version 99.1.0 (stand-in)"
status=0
out=$(PATH="$work/verbose:$PATH" bash "$cc_id" 2>&1) || status=$?
check "exits 0" "$(is "$status" 0)"
want_cc1=$(sha256sum "$work/verbose/cc1" | cut -d ' ' -f 1)
check "the identity is the version line and the cc1 digest" \
  "$(is "$out" "$(printf 'gcc version line: gcc version 99.1.0 (stand-in)\ncc1 sha256: %s' "$want_cc1")")"

echo "case: no version"
stand_in "$work/silent" ""
status=0
out=$(PATH="$work/silent:$PATH" bash "$cc_id" 2>&1) || status=$?
check "exits 1" "$(is "$status" 1)"
check "names the output" "$(contains "$out" "names no version: Using built-in specs.")"

echo "case: no cc1"
stand_in "$work/clang" "Apple clang version 99.0.0 (clang-9900.0.1)" cc1
status=0
out=$(PATH="$work/clang:$PATH" bash "$cc_id" 2>&1) || status=$?
check "exits 0" "$(is "$status" 0)"
check "the identity is the version line and a line naming no cc1" \
  "$(is "$out" "$(printf 'gcc version line: Apple clang version 99.0.0 (clang-9900.0.1)\ncc1 sha256: none, gcc -print-prog-name=cc1 names no file (cc1)')")"

echo "case: no gcc"
mkdir -p "$work/bin"
for tool in awk sha256sum cut; do ln -s "$(command -v "$tool")" "$work/bin/$tool"; done
status=0
out=$(PATH="$work/bin" "$BASH" "$cc_id" 2>&1) || status=$?
check "exits 0" "$(is "$status" 0)"
check "says so" "$(is "$out" "no gcc on PATH")"

echo "case: repeat"
status=0
first=$(bash "$cc_id" 2>&1) || status=$?
failed=0
[ "$status" = 0 ] || { failed=1; echo "  the first run exited $status: $first"; }
for run in $(seq 100); do
  status=0
  out=$(bash "$cc_id" 2>&1) || status=$?
  if [ "$status" != 0 ] || [ "$out" != "$first" ]; then
    failed=$((failed + 1))
    echo "  run $run exited $status: $out"
  fi
done
check "100 runs over $(command -v gcc || echo 'no gcc') each exit 0 and print '${first%%$'\n'*}'" "$(is "$failed" 0)"

echo
echo "Results: $PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ] || exit 1
