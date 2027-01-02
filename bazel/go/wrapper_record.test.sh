#!/usr/bin/env bash
# wrapper_record.test.sh [wrapper.sh]: wrapper.sh --record (INFRA-9656, the record made in Bazel's test action) with a fake inner,
# a fake recorder and a fake checker; no Bazel. Run it with bash. Exit 0 when every case that must hold holds.
#
# A case marked KNOWN RED states a fault that an outside reader found (2 January 2027) and nobody has repaired. It prints
# "KNOWN RED: <fault>. Missing: <what>" and does not fail the run while the fault is there. Once the fault is gone it fails
# the run and asks to lose its mark, so that it then guards the repair.
set -u
W=${1:-$(cd "$(dirname "$0")" && pwd)/wrapper.sh}
d=$(mktemp -d)
trap 'rm -rf "$d"' EXIT
bad=0

rf=$d/rf main=$rf/_main
mkdir -p "$main/p"
# The inner counts its starts (not the -test.list ones) and says that it ran, as a recorded program does.
cat >"$main/inner" <<'SH'
#!/bin/sh
case " $* " in *" -test.list "*) printf 'TestA\nTestB\n'; exit 0 ;; esac
echo x >>"$COUNT"
[ -z "${LEGION_RAN_DIR:-}" ] || echo x >"$LEGION_RAN_DIR/p1"
exit 0
SH
# The recorder logs how compose was called.
cat >"$main/rec" <<'SH'
#!/bin/sh
case $1 in
  ready) mkdir -p "$2"; : >"$2/told" ;;
  compose)
    echo "$*" >>"$COMPOSE_LOG"
    shift
    while [ $# -gt 0 ]; do [ "$1" = -out ] && echo '{}' >"$2"; shift; done ;;
esac
SH
for v in 0 1; do printf '#!/bin/sh\nexit %s\n' "$v" >"$main/checker$v"; done
printf 'TestA\t60\n' >"$main/p/caps.tsv"
chmod +x "$main/inner" "$main/rec" "$main/checker0" "$main/checker1"
printf 'TestA\nTestB\n' >"$d/declared"

# run <name> [VAR=value...] -- <inner args...>: one run of the wrapper; sets code, starts (the inner's), out (its outputs).
run() {
	local name=$1
	shift
	local envs=()
	while [ $# -gt 0 ] && [ "$1" != -- ]; do envs+=("$1"); shift; done
	shift
	out=$d/out-$name
	rm -rf "$out" "$d/tmp-$name"
	mkdir -p "$out" "$d/tmp-$name"
	: >"$d/count-$name"
	(cd "$rf" && env TEST_SRCDIR="$rf" TEST_TMPDIR="$d/tmp-$name" TEST_UNDECLARED_OUTPUTS_DIR="$out" \
		LEGION_CASE_CAP_TARGET=//p:t LEGION_CASE_CAPS=_main/p/caps.tsv LEGION_CASE_CAP_CHECK=_main/checker0 \
		GO_TEST_DECLARED_TESTS="$d/declared" COUNT="$d/count-$name" COMPOSE_LOG="$d/compose-$name" "${envs[@]}" \
		sh "$W" --record ./_main/rec ./_main/inner "$@") >"$d/log-$name" 2>&1
	code=$?
	starts=$(wc -l <"$d/count-$name" | tr -d ' ') last=$name
}
holds() { # holds <what> <condition...>
	local what=$1
	shift
	if "$@"; then echo "ok: $what"; else echo "FAIL: $what (log: $(tail -n 3 "$d/log-$last" | tr '\n' ' ' | cut -c1-400))"; bad=1; fi
}
# known_red <fault> <missing> <condition that holds once repaired...>
known_red() {
	local fault=$1 missing=$2
	shift 2
	if "$@"; then
		echo "FAIL: this known-red case passes now, remove its mark (it was missing $missing)"
		bad=1
	else
		echo "KNOWN RED: $fault. Missing: $missing"
	fi
}
list() { if [ $# = 0 ]; then : >"$main/p/t_stored_passes.tsv"; else printf '%s\n' "$@" >"$main/p/t_stored_passes.tsv"; fi; }

# The digest of the inner's own arguments, as the wrapper takes it: read from its own record.
list
run first -- -test.v
holds "a first run passes, starts the inner once and leaves a record" test "$code" = 0 -a "$starts" = 1 -a -f "$out/record/answers.json"
digest=$(sha256sum <"$out/record/args" | cut -c1-16)

# Control: a list that holds both tests, made with these arguments, leaves the inner out.
held() { list "TestA	stored pass recorded at c0ffee args $digest" "TestB	stored pass recorded at c0ffee args $digest"; }
held
run held LEGION_RECORD_REUSE=1 -- -test.v
holds "a list of both tests with these arguments' digest leaves the inner out (control)" test "$code" = 0 -a "$starts" = 0

# Reader point 5: the checker and the case caps belong to the record, or a changed cap passes without a check.
list
run caps -- -test.v
known_red "compose is not given the case-cap checker or the caps file, so a record holds when either changes" \
	"wrapper.sh passes \$checker and \$caps (and the check) to compose, so that their digests are answers" \
	grep -q -- "checker0.*caps.tsv\|caps.tsv.*checker0" "$d/compose-caps"

# Reader point 6: a run that Bazel repeats or that someone forces asks no record.
held
run repeated LEGION_RECORD_REUSE=1 TEST_RUN_NUMBER=2 -- -test.v
known_red "with --runs_per_test (TEST_RUN_NUMBER=2) the inner does not start, because the list holds" \
	"wrapper.sh uses no list for a recorded target when TEST_RUN_NUMBER is set" \
	test "$starts" = 1
run forced -- -test.v
known_red "without the caller's consent to reuse (a forced fresh run: --nocache_test_results tells the test nothing) the inner does not start" \
	"an explicit reuse policy: a recorded target uses a list only where the caller sets LEGION_RECORD_REUSE=1" \
	test "$starts" = 1

# Reader point 7: the arguments' encoding is unambiguous, and a list row of a recorded target must carry their digest.
list
run one -- "one
two"
one_args=$(od -An -c "$out/record/args" | tr -s ' ')
run two -- one two
known_red "one argument 'one<newline>two' and the two arguments one, two give the same record/args bytes ($one_args)" \
	"wrapper.sh writes the inner's arguments separated by NUL" \
	test "$(od -An -c "$d/out-one/record/args" | tr -s ' ')" != "$(od -An -c "$d/out-two/record/args" | tr -s ' ')"
list "TestA	an old stored pass" "TestB	an old stored pass"
run legacy LEGION_RECORD_REUSE=1 -- -test.v
known_red "a recorded target leaves out tests by list rows that carry no arguments' digest" \
	"wrapper.sh refuses, for a recorded target, a row without 'args <digest>'" \
	test "$starts" = 1

exit "$bad"
