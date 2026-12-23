#!/usr/bin/env bash
# compare.sh, the launcher of cores.bzl's run targets, over a stand-in runfiles tree whose
# with-tools.sh records the variables it was given and exits as the case says, so no Lean or Go
# builds: it passes on the stand-in's exit status and its last line on stdout, gives it TEST_SRCDIR,
# TEST_TIMEOUT (the target's LEANCOMPARE_TIMEOUT), TEST_UNDECLARED_OUTPUTS_DIR (LEANCOMPARE_OUTPUTS,
# or a new directory it names on stderr) and a TEST_TMPDIR it deletes after the run, and refuses a
# run with no runfiles tree.
set -euo pipefail

script=packages/daemon/internal/core/agentsession/lean/compare.sh
work=${TEST_TMPDIR:?Bazel sets TEST_TMPDIR}/compare-test
rm -rf "$work"
tree=$work/bin/target.runfiles
mkdir -p "$tree/_main/bazel/tools" "$tree/_main/bazel/sh" "$work/bin" "$work/tmp"
cp "$script" "$work/bin/target"
cp bazel/sh/deadline.sh "$tree/_main/bazel/sh/deadline.sh"
cat > "$tree/_main/bazel/tools/with-tools.sh" <<'EOF'
#!/usr/bin/env bash
printf 'TEST_SRCDIR=%s\nTEST_TIMEOUT=%s\nTEST_UNDECLARED_OUTPUTS_DIR=%s\nTEST_TMPDIR=%s\nARGS=%s\n' \
  "$TEST_SRCDIR" "$TEST_TIMEOUT" "$TEST_UNDECLARED_OUTPUTS_DIR" "$TEST_TMPDIR" "$*" > "$RECORD"
[ -d "$TEST_TMPDIR" ] && echo "tmp existed" >> "$RECORD"
echo "a line before"
echo "leancompare: target=stub seeds=1 differences=${STUB_DIFFERENCES:-0} first_seed=1 last_seed=1 seconds=0"
if [ "${STUB_EXIT:-0}" != 0 ]; then
  printf 'go test fuzz v1\nuint64(2)\n' > "$TEST_UNDECLARED_OUTPUTS_DIR/reproducer"
fi
exit "${STUB_EXIT:-0}"
EOF
chmod +x "$tree/_main/bazel/tools/with-tools.sh" "$tree/_main/bazel/sh/deadline.sh" "$work/bin/target"

failed=0
check() { if [ "$2" = true ]; then echo "PASS: $1"; else echo "FAIL: $1" >&2; failed=1; fi; }
# run <name> [VAR=value...]: the launcher as `bazel run` starts it (no RUNFILES_DIR, $0 beside its
# .runfiles); sets status, out and err.
run() {
  local name=$1
  shift
  status=0
  env -i "PATH=$PATH" "TMPDIR=$work/tmp" "RECORD=$work/$name.record" LEANCOMPARE_TARGET=stub \
    LEANCOMPARE_TIMEOUT=1860 "$@" "$work/bin/target" seeded entry.json > "$work/$name.out" 2> "$work/$name.err" || status=$?
  out=$(cat "$work/$name.out") err=$(cat "$work/$name.err")
}
is() { [ "$1" = "$2" ] && echo true || echo false; }
has() { grep -q -- "$2" <<< "$1" && echo true || echo false; }

run clean "LEANCOMPARE_OUTPUTS=$work/kept"
record=$(cat "$work/clean.record")
check "clean: exits 0" "$(is "$status" 0)"
check "clean: the last line on stdout is the run's" "$(is "$(tail -n 1 <<< "$out")" "leancompare: target=stub seeds=1 differences=0 first_seed=1 last_seed=1 seconds=0")"
check "clean: the deadline wrapper leaves five seconds for Go to exit" "$(has "$record" '^TEST_TIMEOUT=1855$')"
check "clean: TEST_SRCDIR is the runfiles tree beside the program" "$(has "$record" "^TEST_SRCDIR=$(cd "$tree" && pwd -P)\$")"
check "clean: the outputs are LEANCOMPARE_OUTPUTS" "$(has "$record" "^TEST_UNDECLARED_OUTPUTS_DIR=$work/kept\$")"
check "clean: the args pass on" "$(has "$record" '^ARGS=seeded entry.json$')"
check "clean: TEST_TMPDIR existed during the run" "$(has "$record" '^tmp existed$')"
tmp=$(sed -n 's/^TEST_TMPDIR=//p' "$work/clean.record")
check "clean: TEST_TMPDIR is deleted after it" "$([ -n "$tmp" ] && [ ! -e "$tmp" ] && echo true || echo false)"

run difference STUB_EXIT=1 STUB_DIFFERENCES=1
check "difference: exits 1, the stand-in's status" "$(is "$status" 1)"
check "difference: the last line on stdout is the run's" "$(has "$(tail -n 1 <<< "$out")" 'differences=1')"
named=$(sed -n 's/.* keeps what it finds in //p' <<< "$err")
check "difference: with no LEANCOMPARE_OUTPUTS, a new directory is named on stderr and used" \
  "$([ -n "$named" ] && [ -d "$named" ] && grep -q "^TEST_UNDECLARED_OUTPUTS_DIR=$named\$" "$work/difference.record" && echo true || echo false)"

# A file cannot serve as the output directory, even as root. The run must still execute,
# preserve the reproducer elsewhere, and return the wrapped command's status.
: > "$work/not-a-directory"
run blocked "LEANCOMPARE_OUTPUTS=$work/not-a-directory" STUB_EXIT=37 STUB_DIFFERENCES=1
named=$(sed -n 's/.* keeps what it finds in //p' <<< "$err")
check "blocked output: keeps the child status" "$(is "$status" 37)"
check "blocked output: the fallback contains the reproducer" \
  "$([ -n "$named" ] && [ -s "$named/reproducer" ] && echo true || echo false)"

rm -rf "$tree"
run none
check "none: no runfiles tree exits 2" "$(is "$status" 2)"
check "none: and says so" "$(has "$err" 'no runfiles tree')"

exit "$failed"
