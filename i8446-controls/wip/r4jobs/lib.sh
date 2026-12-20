# Shared by INFRA-8446 round 4's Job payloads. A wrapper puts this text before a payload's own, and
# the Job runs the two as one --sh command from the repository root, with RT_STORE naming the store
# command (--artifacts /work/art). A payload sets STORE_PREFIX before its first store.
set -u
art=/work/art
summary=$art/summary.tsv
misses=0
store_failures=0
mkdir -p "$art/logs"
[ -n "${RT_STORE:-}" ] || {
	echo "i8446: RT_STORE is unset: the Job needs --artifacts /work/art"
	exit 2
}

# store <file under /work/art>: a result the store does not hold cannot be read after the pod, so a
# failed store counts against the verdict.
store() {
	local name=$STORE_PREFIX/${1#"$art"/}
	"$RT_STORE" put "$1" "$name" && return 0
	store_failures=$((store_failures + 1))
	printf 'i8446: the store of %s as %s failed\n' "$1" "$name" | tee -a "$summary"
}

record() { # <what> <exit> <seconds> <detail>
	printf '%s\texit=%s\tseconds=%s\t%s\n' "$@" | tee -a "$summary"
	store "$summary"
}

named() { # <log> <PASS|FAIL|SKIP>: the tests of that result at any depth, one a line
	grep -aoE -- "--- $2: [^ ]+" "$1" | cut -d' ' -f3 | sort -u
}

# names_in <BUILD.bazel> <list>: the test names of a list such as ALONE = [...], joined by |.
names_in() {
	awk -v list="$2" '$0 ~ "^" list " = \\[" { on = 1; next } on && /^\]/ { exit } on' "$1" |
		grep -oE '"Test[A-Za-z0-9_]+"' | tr -d '"' | paste -sd '|'
}

isset() { if [ -n "${!1+x}" ]; then echo set; else echo unset; fi; }

# env_prints [<name>...]: what a go test call receives, printed in that call's own environment, as
# Verification v24 requires of a recorded run: GOFLAGS, FORCED_RUN_GOFLAGS, go env GOFLAGS, the two
# variables that decide how internal/cmdtest builds a child, and whether each named variable is set.
env_prints() {
	local v
	printf 'FORCED_RUN_GOFLAGS=%s\n' "${FORCED_RUN_GOFLAGS-<unset>}"
	printf 'GOFLAGS=%s\n' "${GOFLAGS-<unset>}"
	printf 'go env GOFLAGS=%s\n' "$(go env GOFLAGS)"
	printf 'CGO_ENABLED=%s; go env CGO_ENABLED=%s\n' "${CGO_ENABLED-<unset>}" "$(go env CGO_ENABLED)"
	for v in ENVOY_TEST_BINARIES ENVOY_TEST_GO_OVERLAY; do
		if [ -n "${!v+x}" ]; then printf '%s is set: %s\n' "$v" "${!v}"; else printf '%s is unset\n' "$v"; fi
	done
	for v in "$@"; do
		if [ -n "${!v+x}" ]; then printf '%s is set\n' "$v"; else printf '%s is unset\n' "$v"; fi
	done
}

# begin <commit>: the header of every payload, and the refusal of any other checkout.
begin() {
	local got
	got=$(git rev-parse HEAD)
	{
		printf 'head %s, want %s, start %s, %s\n' "$got" "$1" "$(date -u +%FT%TZ)" "$(go version)"
		printf 'job %s, pod %s, image %s\n' "${PROOF_JOB_NAME:-unknown}" "${PROOF_POD_NAME:-unknown}" "${PROOF_IMAGE:-unknown}"
		env_prints
		printf 'DISPATCH_TEST_DATABASE_URL is %s\n' "$(isset DISPATCH_TEST_DATABASE_URL)"
	} | tee "$art/head.txt"
	store "$art/head.txt"
	if [ "$got" != "$1" ]; then
		record checkout refused 0 "HEAD is $got, not $1"
		exit 2
	fi
}

# step <what> <log name> <dir> <top-level passes wanted: a number, any or none> <command...>: one
# command, its log stored as it ends. A failure, a race report, a skip that $gvisor does not name or
# another count of passes than wanted counts against the Job.
step() {
	local what=$1 log=$art/logs/$2.log dir=$3 want=$4 start code pass fails skips owed odd races detail short=0
	shift 4
	start=$SECONDS
	{
		printf 'i8446: in %s: %s\n' "$dir" "${*@Q}"
		(cd "$dir" && "$@")
	} >"$log" 2>&1
	code=$?
	store "$log"
	pass=$(grep -c '^--- PASS: ' "$log")
	fails=$(named "$log" FAIL | paste -sd ' ')
	skips=$(named "$log" SKIP)
	owed=$(comm -12 <(printf '%s\n' "$skips" | sed '/^$/d') "$gvisor" | paste -sd ' ')
	odd=$(comm -23 <(printf '%s\n' "$skips" | sed '/^$/d') "$gvisor" | paste -sd ' ')
	races=$(grep -c '^WARNING: DATA RACE' "$log")
	detail="pass=$pass races=$races"
	[ -n "$fails" ] && detail+="; failed: $fails"
	[ -n "$owed" ] && detail+="; skipped by their own gVisor check, owed to the hosted run: $owed"
	[ -n "$odd" ] && detail+="; skipped, so not run: $odd"
	if { [ "$want" = any ] && [ "$pass" = 0 ]; } || { [ "$want" != any ] && [ "$want" != none ] && [ "$pass" != "$want" ]; }; then
		short=1
		detail+="; wanted top-level passes: $want"
	fi
	if [ "$code" != 0 ] || [ -n "$odd" ] || [ "$short" = 1 ] || [ "$races" != 0 ]; then
		misses=$((misses + 1))
	fi
	record "$what" "$code" "$((SECONDS - start))" "$detail"
}

miss() { # <what> <exit> <detail>: a result other than wanted that no step counted
	misses=$((misses + 1))
	record "$1" "$2" 0 "$3"
}

# verdict: the payload's last command; its status is the Job's.
verdict() {
	local word=fail
	record "end $(date -u +%FT%TZ)" "$misses" "$SECONDS" "results other than wanted: $misses; failed stores: $store_failures"
	[ "$misses" = 0 ] && [ "$store_failures" = 0 ] && word=pass
	printf 'i8446: VERDICT %s: %s results other than wanted, %s failed stores\n' "$word" "$misses" "$store_failures"
	[ "$word" = pass ]
}
