#!/usr/bin/env bash
# Tests for `quint-check.sh`: its compile and tlc-data kinds, through which the deep run compiles
# plan-workflow's family_data.qnt once and each TLC part checks its own plans on that module, and the
# transpile's QUINT_TLC_COMPILE, the patched compile that runs for `quint compile --target=tlaplus`
# alone.
#
# Each case runs the real script from a directory of its own, with a JAVA_HOME, a QUINT_HOME and a
# bin directory first on PATH that hold stand-ins, so no case runs Java, TLC or Quint:
#   - JAVA_HOME/bin/java, for TLC: it records its arguments, the wrapper module, the wrapper's .cfg
#     and the files beside the wrapper, prints the case's TLC output (tlc.out) and exits with the
#     case's status (tlc.status), and where the case holds a file trace, writes it at the path
#     after `-dumpTrace json`, as TLC writes the trace of a violation;
#   - the Apalache distribution at the path the script derives from QUINT_HOME and
#     APALACHE_VERSION: lib/apalache.jar, an empty file the script checks and the stand-in java does
#     not read, and bin/apalache-mc, which records its arguments and listens on the port its
#     --port names, as the server a transpile starts does, until the script stops it;
#   - quint on PATH and patched-quint, the patched compile a case names in QUINT_TLC_COMPILE: each
#     records its arguments in a file of its own name, and for `compile` prints a TLA+ module named
#     after its --main, or fails where the case holds a file compile-fails.
#
# Run from anywhere: .github/scripts/quint-check.test.sh
# CI runs it as //.github/scripts:quint_check_test.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script="$script_dir/quint-check.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

apalache=0.62.4

# fixture <name>: a case directory with the stand-ins, a Quint module family_data.qnt, and the
# output of a TLC run that holds; prints its path.
fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/jdk/bin" "$root/bin" "$root/quint-home/apalache-dist-$apalache/apalache/lib" \
    "$root/quint-home/apalache-dist-$apalache/apalache/bin" "$root/temp"
  : > "$root/quint-home/apalache-dist-$apalache/apalache/lib/apalache.jar"
  cat > "$root/quint-home/apalache-dist-$apalache/apalache/bin/apalache-mc" <<'SERVER'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$CASE_ROOT/apalache-mc.args"
[ "$1" = server ] && [[ $2 == --port=* ]] || exit 2
exec python3 -c 'import socket, sys, time
s = socket.socket()
s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind(("127.0.0.1", int(sys.argv[1])))
s.listen()
time.sleep(600)' "${2#--port=}"
SERVER
  chmod +x "$root/quint-home/apalache-dist-$apalache/apalache/bin/apalache-mc"
  cat > "$root/jdk/bin/java" <<'JAVA'
#!/usr/bin/env bash
printf '%s\n' "$@" > "$CASE_ROOT/java.args"
wrapper=${*: -1}
cp -- "$wrapper" "$CASE_ROOT/wrapper.tla"
cp -- "${wrapper%.tla}.cfg" "$CASE_ROOT/wrapper.cfg"
ls -- "$(dirname -- "$wrapper")" > "$CASE_ROOT/beside"
previous=
for argument in "$@"; do
  if [ "$previous" = json ] && [ -e "$CASE_ROOT/trace" ]; then cp -- "$CASE_ROOT/trace" "$argument"; fi
  previous=$argument
done
cat -- "$CASE_ROOT/tlc.out"
exit "$(cat -- "$CASE_ROOT/tlc.status")"
JAVA
  cat > "$root/bin/quint" <<'QUINT'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$CASE_ROOT/$(basename -- "$0").args"
[ "$1" = compile ] || exit 0
if [ -e "$CASE_ROOT/compile-fails" ]; then
  echo "error: the case's compile fails"
  exit 1
fi
main=
while [ "$#" -gt 0 ]; do
  if [ "$1" = --main ]; then main=$2; fi
  shift
done
printf -- '---- MODULE %s ----\nCONSTANT FAMILY_PLANS\nVARIABLE x\n====\n' "$main"
QUINT
  cp "$root/bin/quint" "$root/bin/patched-quint"
  chmod +x "$root/jdk/bin/java" "$root/bin/quint" "$root/bin/patched-quint"
  printf 'module family_data {\n}\n' > "$root/family_data.qnt"
  # The last lines of a TLC run that checked its states and broke nothing.
  printf '%s\n' 'Model checking completed. No error has been found.' \
    '58065 states generated, 4320 distinct states found, 0 states left on queue.' \
    'The depth of the complete state graph search is 44.' > "$root/tlc.out"
  echo 0 > "$root/tlc.status"
  echo "$root"
}

# compiled <root>: a compiled module family_data.tla and a data module plans_data_0.tla in the
# case's directory; sets sha to the compiled module's SHA-256.
compiled() {
  printf -- '---- MODULE family_data ----\nCONSTANT FAMILY_PLANS\n====\n' > "$1/family_data.tla"
  printf -- '---- MODULE plans_data_0 ----\nPlansData == <<>>\n====\n' > "$1/plans_data_0.tla"
  sha=$(sha256sum -- "$1/family_data.tla" | cut -d ' ' -f 1)
}

# run_script <root> <argument>...: the script from the case's directory, with the case's stand-ins
# and settings and QUINT_TLC_COMPILE as the caller's patched variable gives it (empty: unset), and
# as a Bazel test runs it: TEST_UNDECLARED_OUTPUTS_DIR, its trace directory, is the case's
# directory, so that a relative trace file such as traces/shard-0.json is $root/traces/shard-0.json;
# sets out, status and output (what it wrote to GITHUB_OUTPUT).
patched=
run_script() {
  local root=$1
  shift
  : > "$root/output"
  local -a compile=()
  [ -z "$patched" ] || compile=(QUINT_TLC_COMPILE="$patched")
  set +e
  out=$(cd "$root" && env -u QUINT -u QUINT_TLC_COMPILE -u APALACHE_HOME ${compile[@]+"${compile[@]}"} CASE_ROOT="$root" \
    JAVA_HOME="$root/jdk" QUINT_HOME="$root/quint-home" APALACHE_VERSION="$apalache" RUNNER_TEMP="$root/temp" \
    TEST_TMPDIR="$root/temp" TEST_UNDECLARED_OUTPUTS_DIR="$root" \
    GITHUB_OUTPUT="$root/output" PATH="$root/bin:$PATH" "$script" "$@" 2>&1)
  status=$?
  set -e
  output=$(cat "$root/output")
}

# file_of <path>: the file's text, or `(none)` where there is no file.
file_of() { if [ -e "$1" ]; then cat -- "$1"; else echo '(none)'; fi; }

properties=(attestedDone noOwnPass)

echo "case: compile writes the module's TLA+, its SHA-256 beside it and in GITHUB_OUTPUT, through the patched compile"
root=$(fixture compile-patched)
patched="$root/bin/patched-quint"
run_script "$root" compile family_data.qnt "$root/out/family_data.tla"
patched=
check "exits 0" "$(is "$status" 0)"
check "the transpile is the patched compile's, with --invariant true, through the server it started" \
  "$(contains "$(file_of "$root/patched-quint.args")" '^compile --target=tlaplus --main family_data --invariant true --server-endpoint localhost:[0-9][0-9]* --verbosity=0 family_data.qnt$')"
port=$(sed -n 's/.*--server-endpoint localhost:\([0-9]*\) .*/\1/p' "$root/patched-quint.args")
check "that server is the distribution's apalache-mc, on the port the transpile names" \
  "$(is "$(file_of "$root/apalache-mc.args")" "server --port=$port")"
check "and the log says it listened there" "$(contains "$out" "the Apalache server listens on localhost:$port$")"
check "and stopped it after the transpile" \
  "$(is "$( (: </dev/tcp/127.0.0.1/"$port") 2>/dev/null && echo listening || echo stopped)" stopped)"
check "Quint transpiles nothing" "$(is "$(file_of "$root/quint.args")" '(none)')"
check "the module is the transpile's output" "$(is "$(head -n 1 "$root/out/family_data.tla")" '---- MODULE family_data ----')"
want=$(sha256sum -- "$root/out/family_data.tla" | cut -d ' ' -f 1)
check "its SHA-256 is beside it in sha256sum's form" "$(is "$(file_of "$root/out/family_data.tla.sha256")" "$want  family_data.tla")"
check "sha256sum reads that file back from the module's directory" \
  "$( (cd "$root/out" && sha256sum --check --quiet family_data.tla.sha256) && echo true || echo false)"
check "the SHA-256 goes to GITHUB_OUTPUT" "$(is "$output" "sha256=$want")"
check "and the log names it" "$(contains "$out" "SHA-256 $want (also in $root/out/family_data.tla.sha256): pass$")"
check "no TLC runs" "$(is "$(file_of "$root/java.args")" '(none)')"

echo "case: compile with no QUINT_TLC_COMPILE transpiles with Quint"
root=$(fixture compile-quint)
run_script "$root" compile family_data.qnt "$root/family_data.tla"
check "exits 0" "$(is "$status" 0)"
check "Quint transpiles" "$(contains "$(file_of "$root/quint.args")" '^compile --target=tlaplus --main family_data --invariant true')"
check "the patched compile does not" "$(is "$(file_of "$root/patched-quint.args")" '(none)')"

echo "case: compile refuses a file whose name is not the module's"
root=$(fixture compile-name)
run_script "$root" compile family_data.qnt "$root/compiled.tla"
check "exits 2" "$(is "$status" 2)"
check "names the file the module needs" "$(contains "$out" "a file named family_data.tla, since TLC finds a module by its file's name, got '$root/compiled.tla'")"
check "and transpiles nothing" "$(is "$(file_of "$root/quint.args")" '(none)')"

echo "case: compile fails where the transpile fails"
root=$(fixture compile-fails)
touch "$root/compile-fails"
run_script "$root" compile family_data.qnt "$root/out/family_data.tla"
check "exits 1" "$(is "$status" 1)"
check "says the compile failed" "$(contains "$out" 'quint compile failed after [0-9]* s; expected a TLA+ module: fail$')"
check "and writes no module" "$(is "$(file_of "$root/out/family_data.tla")" '(none)')"
check "and no SHA-256" "$(is "$output" "")"

echo "case: tlc-data holds the properties on the compiled module bound to the data module, with no Quint"
root=$(fixture data-hold)
compiled "$root"
rm "$root/bin/quint" "$root/bin/patched-quint"
run_script "$root" tlc-data hold family_data.tla "$sha" plans_data_0.tla FAMILY_PLANS=PlansData traces/shard-0.json "${properties[@]}"
check "exits 0" "$(is "$status" 0)"
check "the wrapper extends the compiled module and the data module" \
  "$(is "$(file_of "$root/wrapper.tla")" "$(printf -- '---- MODULE 1_run ----\nEXTENDS family_data, plans_data_0\n====')")"
check "the .cfg holds the tlc kind's lines and binds the constant to the data" \
  "$(is "$(file_of "$root/wrapper.cfg")" "$(printf 'INIT q_init\nNEXT q_step\nINVARIANT attestedDone\nINVARIANT noOwnPass\nCONSTANT FAMILY_PLANS <- PlansData')")"
check "the compiled module is beside the wrapper" "$(contains "$(file_of "$root/beside")" '^family_data\.tla$')"
check "and so is the data module" "$(contains "$(file_of "$root/beside")" '^plans_data_0\.tla$')"
wrapper=$(tail -n 1 "$root/java.args")
check "TLC is the tlc kind's command, its trace file made absolute" \
  "$(is "$(file_of "$root/java.args")" "$(printf '%s\n' -Xmx12G -Xss515m -cp "$root/quint-home/apalache-dist-$apalache/apalache/lib/apalache.jar" tlc2.TLC -deadlock -workers 4 -metadir "$(dirname "$wrapper")/meta" -dumpTrace json "$root/traces/shard-0.json" "$wrapper")")"
check "the log names the compiled module's SHA-256 and the data module" "$(contains "$out" "tlc-data of the compiled model family_data (family_data.tla, SHA-256 $sha) on plans_data_0 (plans_data_0.tla)")"
check "and passes on TLC's exit 0 with distinct states counted" "$(contains "$out" "expected hold, TLC's exit status 0: pass$")"
check "and starts no Apalache server, since it transpiles nothing" "$(is "$(file_of "$root/apalache-mc.args")" '(none)')"

echo "case: tlc-data binds each <constant>=<definition> between the data module and the trace file, a CONSTANT line each"
root=$(fixture data-bindings)
compiled "$root"
printf -- '---- MODULE probe_data ----\nProbeDrop == ""\n\nProbeFocus == {}\n====\n' > "$root/probe_data.tla"
run_script "$root" tlc-data hold family_data.tla "$sha" probe_data.tla DROP=ProbeDrop FOCUS=ProbeFocus traces/probe.json "${properties[@]}"
check "exits 0" "$(is "$status" 0)"
check "the wrapper extends the compiled module and the data module" \
  "$(is "$(file_of "$root/wrapper.tla")" "$(printf -- '---- MODULE 1_run ----\nEXTENDS family_data, probe_data\n====')")"
check "the .cfg holds the tlc kind's lines and a CONSTANT line for each binding, in their order" \
  "$(is "$(file_of "$root/wrapper.cfg")" "$(printf 'INIT q_init\nNEXT q_step\nINVARIANT attestedDone\nINVARIANT noOwnPass\nCONSTANT DROP <- ProbeDrop\nCONSTANT FOCUS <- ProbeFocus')")"
check "the argument after the bindings is TLC's trace file" "$(contains "$(file_of "$root/java.args")" "^$root/traces/probe\.json$")"
check "and the log names both bindings" "$(contains "$out" 'beside the wrapper; CONSTANT DROP <- ProbeDrop; CONSTANT FOCUS <- ProbeFocus$')"

echo "case: tlc-data refuses a malformed second binding, and two bindings with no property, and runs no TLC"
root=$(fixture data-bad-binding)
compiled "$root"
run_script "$root" tlc-data hold family_data.tla "$sha" plans_data_0.tla FAMILY_PLANS=PlansData FOCUS= traces/shard-0.json "${properties[@]}"
check "a second binding of no definition exits 2" "$(is "$status" 2)"
check "and is named" "$(contains "$out" "the binding is <constant>=<definition>, got 'FOCUS='")"
run_script "$root" tlc-data hold family_data.tla "$sha" plans_data_0.tla FAMILY_PLANS=PlansData DROP=ProbeDrop traces/shard-0.json
check "two bindings and no property exit 2" "$(is "$status" 2)"
check "and say what tlc-data takes" "$(contains "$out" 'one or more <constant>=<definition>, the trace file and at least one property')"
check "no case of these ran TLC" "$(is "$(file_of "$root/java.args")" '(none)')"

echo "case: tlc-data refuses a missing compiled module and runs no TLC"
root=$(fixture data-missing)
compiled "$root"
rm "$root/family_data.tla"
run_script "$root" tlc-data hold family_data.tla "$sha" plans_data_0.tla FAMILY_PLANS=PlansData traces/shard-0.json "${properties[@]}"
check "exits 2" "$(is "$status" 2)"
check "names the missing module" "$(contains "$out" "no compiled module at 'family_data.tla'")"
check "and runs no TLC" "$(is "$(file_of "$root/java.args")" '(none)')"

echo "case: tlc-data refuses a compiled module whose SHA-256 is not the one given and runs no TLC"
root=$(fixture data-other)
compiled "$root"
printf '\\* another compile\n' >> "$root/family_data.tla"
actual=$(sha256sum -- "$root/family_data.tla" | cut -d ' ' -f 1)
run_script "$root" tlc-data hold family_data.tla "$sha" plans_data_0.tla FAMILY_PLANS=PlansData traces/shard-0.json "${properties[@]}"
check "exits 2" "$(is "$status" 2)"
check "names both SHA-256s" "$(contains "$out" "the compiled module family_data.tla has the SHA-256 $actual, not $sha: it is not the module that was compiled")"
check "and runs no TLC" "$(is "$(file_of "$root/java.args")" '(none)')"
run_script "$root" tlc-data hold family_data.tla '' plans_data_0.tla FAMILY_PLANS=PlansData traces/shard-0.json "${properties[@]}"
check "an empty SHA-256 is refused too" "$(is "$status" 2)"
check "as no SHA-256" "$(contains "$out" "a SHA-256 is 64 lower-case hexadecimal characters, got ''")"

echo "case: tlc-data refuses a missing data module, a binding of no definition, and too few arguments"
root=$(fixture data-arguments)
compiled "$root"
run_script "$root" tlc-data hold family_data.tla "$sha" plans_data_9.tla FAMILY_PLANS=PlansData traces/shard-0.json "${properties[@]}"
check "a missing data module exits 2" "$(is "$status" 2)"
check "and is named" "$(contains "$out" "no data module at 'plans_data_9.tla'")"
run_script "$root" tlc-data hold family_data.tla "$sha" plans_data_0.tla FAMILY_PLANS traces/shard-0.json "${properties[@]}"
check "a binding with no definition exits 2" "$(is "$status" 2)"
check "and is named" "$(contains "$out" "the binding is <constant>=<definition>, got 'FAMILY_PLANS'")"
run_script "$root" tlc-data hold family_data.tla "$sha" plans_data_0.tla FAMILY_PLANS=PlansData traces/shard-0.json
check "no property exits 2" "$(is "$status" 2)"
check "and says what tlc-data takes" "$(contains "$out" 'tlc-data takes hold or violation, the compiled module, its SHA-256, the data module,')"
check "no case of these ran TLC" "$(is "$(file_of "$root/java.args")" '(none)')"

echo "case: tlc-data fails a hold whose TLC run counted no state"
root=$(fixture data-no-state)
compiled "$root"
printf '%s\n' 'Model checking completed. No error has been found.' \
  '0 states generated, 0 distinct states found, 0 states left on queue.' > "$root/tlc.out"
run_script "$root" tlc-data hold family_data.tla "$sha" plans_data_0.tla FAMILY_PLANS=PlansData traces/shard-0.json "${properties[@]}"
check "exits 1" "$(is "$status" 1)"
check "says a hold over no state checks nothing" "$(contains "$out" "TLC's exit status is 0 with 0 distinct states: TLC checked no")"

echo "case: tlc-data fails a hold that TLC breaks, and keeps TLC's trace file"
root=$(fixture data-broken)
compiled "$root"
printf '%s\n' 'Error: Invariant noOwnPass is violated.' '12 states generated, 9 distinct states found, 3 states left on queue.' > "$root/tlc.out"
echo 12 > "$root/tlc.status"
printf '{"state": 1}\n' > "$root/trace"
run_script "$root" tlc-data hold family_data.tla "$sha" plans_data_0.tla FAMILY_PLANS=PlansData traces/shard-0.json "${properties[@]}"
check "exits 1" "$(is "$status" 1)"
check "names the broken property" "$(contains "$out" '^quint-check.sh: broken: noOwnPass$')"
check "names the trace file" "$(contains "$out" "trace: $root/traces/shard-0.json (TLC's error trace is in its output above)")"
check "which stays" "$(is "$(file_of "$root/traces/shard-0.json")" '{"state": 1}')"
check "and fails on TLC's exit 12" "$(contains "$out" "expected hold, and TLC's exit status 12 is not 0: fail$")"

echo "case: tlc-data passes a violation on TLC's exit 12 alone"
root=$(fixture data-violation)
compiled "$root"
printf '%s\n' 'Error: Invariant noOwnPass is violated.' > "$root/tlc.out"
echo 12 > "$root/tlc.status"
run_script "$root" tlc-data violation family_data.tla "$sha" plans_data_0.tla FAMILY_PLANS=PlansData traces/broken.json noOwnPass
check "exits 0" "$(is "$status" 0)"
check "passes on 12" "$(contains "$out" "expected violation, TLC's exit status 12: pass$")"
echo 0 > "$root/tlc.status"
run_script "$root" tlc-data violation family_data.tla "$sha" plans_data_0.tla FAMILY_PLANS=PlansData traces/broken.json noOwnPass
check "and fails on 0" "$(is "$status" 1)"

echo "case: tlc-data's violation of several invariants passes on TLC's exit 12 only where TLC names one of them broken"
root=$(fixture data-violation-several)
compiled "$root"
printf '%s\n' 'Error: Invariant noOwnPass is violated.' > "$root/tlc.out"
echo 12 > "$root/tlc.status"
run_script "$root" tlc-data violation family_data.tla "$sha" plans_data_0.tla FAMILY_PLANS=PlansData traces/broken.json "${properties[@]}"
check "exits 0" "$(is "$status" 0)"
check "the .cfg holds an INVARIANT line for each property" \
  "$(is "$(file_of "$root/wrapper.cfg")" "$(printf 'INIT q_init\nNEXT q_step\nINVARIANT attestedDone\nINVARIANT noOwnPass\nCONSTANT FAMILY_PLANS <- PlansData')")"
check "the log says what passes" "$(contains "$out" "passes only on TLC's exit 12, with TLC naming one of them broken; INVARIANT attestedDone noOwnPass;")"
check "and passes on 12 naming a listed property" "$(contains "$out" "expected violation, TLC's exit status 12: pass$")"
printf '%s\n' 'Error: Invariant oneStepPerAgent is violated.' > "$root/tlc.out"
run_script "$root" tlc-data violation family_data.tla "$sha" plans_data_0.tla FAMILY_PLANS=PlansData traces/broken.json "${properties[@]}"
check "exit 12 naming an unlisted invariant fails" "$(is "$status" 1)"
check "and names it" "$(contains "$out" "expected violation of one of attestedDone noOwnPass, and TLC names oneStepPerAgent broken: fail$")"
printf '%s\n' 'Model checking completed.' > "$root/tlc.out"
run_script "$root" tlc-data violation family_data.tla "$sha" plans_data_0.tla FAMILY_PLANS=PlansData traces/broken.json "${properties[@]}"
check "exit 12 naming no invariant fails" "$(is "$status" 1)"
check "and says so" "$(contains "$out" "and TLC names no invariant broken: fail$")"
printf '%s\n' 'Error: Invariant noOwnPass is violated.' > "$root/tlc.out"
echo 0 > "$root/tlc.status"
run_script "$root" tlc-data violation family_data.tla "$sha" plans_data_0.tla FAMILY_PLANS=PlansData traces/broken.json "${properties[@]}"
check "and exit 0 fails" "$(is "$status" 1)"

echo "case: tlc's violation and tlc-data's temporal violation still name one property, and run nothing"
root=$(fixture violation-one)
compiled "$root"
run_script "$root" tlc violation family_data.qnt traces/broken.json "${properties[@]}"
check "tlc violation of two properties exits 2" "$(is "$status" 2)"
check "and names one property only" "$(contains "$out" 'a run that must break names one property')"
run_script "$root" tlc-data --temporal violation family_data.tla "$sha" plans_data_0.tla FAMILY_PLANS=PlansData traces/broken.json "${properties[@]}"
check "tlc-data violation --temporal of two properties exits 2" "$(is "$status" 2)"
check "for the same reason" "$(contains "$out" 'a run that must break names one property')"
check "neither transpiled or ran TLC" "$(is "$(file_of "$root/quint.args") $(file_of "$root/java.args")" '(none) (none)')"

echo "case: tlc-data --temporal writes PROPERTY lines, and --heap and --workers bound TLC"
root=$(fixture data-temporal)
compiled "$root"
run_script "$root" tlc-data --temporal --heap 4G --workers 2 hold family_data.tla "$sha" plans_data_0.tla FAMILY_PLANS=PlansData traces/t.json "${properties[@]}"
check "exits 0" "$(is "$status" 0)"
check "the .cfg holds a PROPERTY line for each property and no INVARIANT" \
  "$(is "$(file_of "$root/wrapper.cfg")" "$(printf 'INIT q_init\nNEXT q_step\nPROPERTY attestedDone\nPROPERTY noOwnPass\nCONSTANT FAMILY_PLANS <- PlansData')")"
check "TLC takes the heap" "$(contains "$(file_of "$root/java.args")" '^-Xmx4G$')"
check "and the workers" "$(is "$(sed -n '/^-workers$/{n;p}' "$root/java.args")" 2)"

echo "case: tlc-data refuses to run without the settings TLC needs"
root=$(fixture data-settings)
compiled "$root"
set +e
out=$(cd "$root" && env -u JAVA_HOME -u QUINT_HOME -u APALACHE_VERSION -u APALACHE_HOME PATH="$root/bin:$PATH" CASE_ROOT="$root" \
  "$script" tlc-data hold family_data.tla "$sha" plans_data_0.tla FAMILY_PLANS=PlansData t.json noOwnPass 2>&1)
status=$?
set -e
check "exits 2" "$(is "$status" 2)"
check "names the settings" "$(contains "$out" 'the environment lacks JAVA_HOME APALACHE_HOME (or QUINT_HOME and APALACHE_VERSION)')"

echo "case: the tlc kind transpiles through QUINT_TLC_COMPILE where it is set, and with Quint where it is not"
root=$(fixture tlc-patched)
patched="$root/bin/patched-quint"
run_script "$root" tlc hold family_data.qnt traces/hold.json "${properties[@]}"
patched=
check "exits 0" "$(is "$status" 0)"
check "the patched compile transpiles" "$(contains "$(file_of "$root/patched-quint.args")" '^compile --target=tlaplus --main family_data --invariant true')"
check "Quint does not" "$(is "$(file_of "$root/quint.args")" '(none)')"
check "and the wrapper binds no constant" "$(is "$(tail -n 1 "$root/wrapper.cfg")" 'INVARIANT noOwnPass')"
root=$(fixture tlc-quint)
run_script "$root" tlc hold family_data.qnt traces/hold.json "${properties[@]}"
check "with no QUINT_TLC_COMPILE, Quint transpiles" "$(contains "$(file_of "$root/quint.args")" '^compile --target=tlaplus --main family_data --invariant true')"
root=$(fixture tlc-missing-compile)
patched="$root/bin/no-such-compile"
run_script "$root" tlc hold family_data.qnt traces/hold.json "${properties[@]}"
patched=
check "a QUINT_TLC_COMPILE that names no program exits 2" "$(is "$status" 2)"
check "and is named" "$(contains "$out" "no Quint compile at '$root/bin/no-such-compile'")"

echo "case: a kind that transpiles nothing runs Quint, whatever QUINT_TLC_COMPILE says"
root=$(fixture typecheck-quint)
patched="$root/bin/patched-quint"
run_script "$root" typecheck family_data.qnt
patched=
check "exits 0" "$(is "$status" 0)"
check "Quint typechecks" "$(is "$(file_of "$root/quint.args")" 'typecheck family_data.qnt')"
check "and the patched compile runs nothing" "$(is "$(file_of "$root/patched-quint.args")" '(none)')"

summary "quint-check.sh"
