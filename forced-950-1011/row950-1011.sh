# row950-1011.sh: the forced control of found-rows-md lines 957 (found 950) and 1011, run once in
# one builds Job at M, the early-413 repair's merge commit:
#   legion-remote-test.sh --ref <M> --out "$OUT/row950-1011.log" --mem 12Gi --deadline 7200 \
#     --artifacts /work/art --sh "$(cat row950-1011.bound.sh)"
# It runs at the root of that checkout of M. It commits and pushes nothing: its trees are git
# worktrees in a directory of its own under $TMPDIR, which the pod discards.
#
# Trees, each at M:
#   M-plain   M as merged.
#   M-forced  M with control-950-1011-hold.patch applied.
#   B-forced  M with only the repair's production hunks reversed, then the control patch applied.
#             The reverse patch is M's own squash diff, git diff M^1 M, restricted to
#             packages/envoy/cmd/listener/api.go and packages/envoy/internal/bus/nats.go; the
#             script checks that B differs from M by exactly those hunks reversed. The repair's
#             third production file, packages/envoy/internal/bus/reconnecting.go, changes only a
#             doc comment, so it stays as M has it, and so do the repair's tests.
# The control patch, written below, makes two holds for a route of an envelope past the max
# payload, once the sender is charged: it holds the route right before its first bus read until
# the route's budget ends, and then it keeps the late size check's read of the connection's limit
# from answering until the route has answered, as a lock nats.go holds would (its test file says
# how).
#
# Before any run, the script stops (exit 70) unless both original tests' bodies equal the recorded
# SHA-256 values in every tree, and unless $RT_STORE names an executable that stores every setup
# file. It writes `git status --porcelain` of each tree before the first invocation
# (<tree>.status-before) and after the last (<tree>.status-after).
#
# The twelve invocations, each one go test process from packages/envoy of its tree:
#   reverted-forced-1..3  B-forced  TestMessageHandlersAnswerAMessageNATSCannotTakeWholeWith413
#   fixed-forced-1..3     M-forced  TestMessageHandlersAnswerAMessageNATSCannotTakeWholeWith413
#   original-950-1..3     M-plain   TestMessageHandlersAnswerAMessageNATSCannotTakeWholeWith413
#   original-1011-1..3    M-plain   TestSendAnswersServiceUnavailableWhenTheBusRefusesThePublish
# Each runs as
#   timeout 2400 env CGO_ENABLED=1 GOGC=20 GOMAXPROCS=2 GOFLAGS=-p=1 GODEBUG=checkfinalizers=1 \
#     go test -p=1 -race -count=1 -v -timeout 30m -run '^<test>$' ./cmd/listener/
# with its output in /work/art/<id>.log and its exit status in /work/art/<id>.exit, both stored
# through $RT_STORE as soon as the invocation ends. exits.tsv holds one line per invocation. Every
# line the script prints starts "row950-1011: ".
#
# Exit: 0 once all twelve invocations ran and every file was stored, whatever each invocation's
# outcome (row950-1011-reader.py reads the outcomes); 70 at the first setup failure or failed
# store, with every file written so far still in /work/art, which the pod packs whatever the exit.
set -uo pipefail

COUNT=3
M=1e3411a725aa98b28411e009695bfb2ee2eee475
ART=/work/art
TREES=(M-plain M-forced B-forced)
T950=TestMessageHandlersAnswerAMessageNATSCannotTakeWholeWith413
T1011=TestSendAnswersServiceUnavailableWhenTheBusRefusesThePublish
BODY950=5eadb4917c68e3375e033675c1ba69f352284f5da75e528baaf15e9c2bbfd4c6
BODY1011=8cdc18fa9821c486a02099699a5bf736eb807fe8502e0da8882ee902852e42aa
PROD_FILES=(packages/envoy/cmd/listener/api.go packages/envoy/internal/bus/nats.go)

mkdir -p "$ART" || exit 70
say() { printf 'row950-1011: %s\n' "$*" | tee -a "$ART/summary.txt"; }
stop() {
	say "STOP: $*"
	exit 70
}
# store <file in $ART>: stores it under its own name, or stops the run.
store() {
	"$RT_STORE" put "$ART/$1" "$1" >>"$ART/store.txt" 2>&1 || stop "the store of $1 failed (store.txt)"
}
# status <tree> <when>: writes and stores the tree's git status --porcelain as <tree>.status-<when>.
status() {
	(cd "$F/$1" && git status --porcelain) >"$ART/$1.status-$2" || stop "cannot write the $2 status of $1"
	say "$1 status $2: $(tr '\n' ' ' <"$ART/$1.status-$2")"
	store "$1.status-$2"
}

[ -n "${RT_STORE:-}" ] && [ -x "$RT_STORE" ] || stop "RT_STORE names no executable store; run with --artifacts"
F=$(mktemp -d "${TMPDIR:-/tmp}/row950-1011.XXXXXX") || stop "cannot make the trees' directory"
say "count $COUNT, M $M, $(go version), $(git --version), store $RT_STORE, trees under $F"
[ "$(git rev-parse HEAD)" = "$M" ] || stop "HEAD is $(git rev-parse HEAD), not M"
git fetch -q --depth=2 origin "$M" || stop "cannot fetch M with its parent"
parent=$(git rev-parse "$M^1") || stop "M's parent is not in this clone"
say "M^1 $parent"

git diff --full-index "$M^1" "$M" -- "${PROD_FILES[@]}" >"$ART/8937-production.patch" || stop "cannot read M's squash diff"
git diff --stat "$M^1" "$M" >"$ART/8937-squash.stat" || stop "cannot read M's squash diff"
say "8937-production.patch sha256 $(sha256sum <"$ART/8937-production.patch" | cut -c1-64), $(wc -l <"$ART/8937-production.patch") lines"

cat >"$ART/control-950-1011-hold.patch" <<'CONTROL_PATCH' || stop "cannot write the control patch"
@CONTROL_PATCH@
CONTROL_PATCH
say "control-950-1011-hold.patch sha256 $(sha256sum <"$ART/control-950-1011-hold.patch" | cut -c1-64)"

for tree in "${TREES[@]}"; do
	git worktree add -q --detach "$F/$tree" "$M" || stop "cannot add the worktree $tree"
done
(cd "$F/B-forced" && git apply --check -R "$ART/8937-production.patch" && git apply -R "$ART/8937-production.patch") ||
	stop "the reverse patch does not apply to M"
(cd "$F/B-forced" && git diff "$M") >"$ART/B-vs-M.diff" || stop "cannot write B-vs-M.diff"
inverse=$(git diff --full-index "$M" "$M^1" -- "${PROD_FILES[@]}" | grep -v '^index ' | sha256sum | cut -c1-64)
reverted=$(grep -v '^index ' "$ART/B-vs-M.diff" | sha256sum | cut -c1-64)
[ "$inverse" = "$reverted" ] || stop "B differs from M by more or less than the repair's production hunks reversed"
say "B-forced: B-vs-M.diff sha256 $(sha256sum <"$ART/B-vs-M.diff" | cut -c1-64), equal to M's production hunks reversed"
for tree in M-forced B-forced; do
	(cd "$F/$tree" && git apply --check "$ART/control-950-1011-hold.patch" && git apply "$ART/control-950-1011-hold.patch") ||
		stop "the control patch does not apply to $tree"
	say "$tree: control applied"
done

# Each original test's body, from its func line to its first line that is a lone "}", with a final
# line feed.
body_sha() { awk -v f="func $2(" 'index($0, f) == 1 {on = 1} on {print} on && /^}$/ {exit}' "$1" | sha256sum | cut -c1-64; }
for tree in "${TREES[@]}"; do
	b950=$(body_sha "$F/$tree/packages/envoy/cmd/listener/api_test.go" "$T950")
	b1011=$(body_sha "$F/$tree/packages/envoy/cmd/listener/send_route_acceptance_test.go" "$T1011")
	say "$tree bodies: $T950 $b950, $T1011 $b1011"
	[ "$b950" = "$BODY950" ] && [ "$b1011" = "$BODY1011" ] || stop "an original test's body in $tree differs from its recorded SHA-256"
done
for name in 8937-production.patch 8937-squash.stat B-vs-M.diff control-950-1011-hold.patch; do
	store "$name"
done
for tree in "${TREES[@]}"; do status "$tree" before; done

printf 'id\ttree\ttest\texit\tstarted\tended\n' >"$ART/exits.tsv" || stop "cannot write exits.tsv"
run() {
	local id=$1 tree=$2 test=$3 started ended code
	started=$(date -u +%FT%TZ)
	(cd "$F/$tree/packages/envoy" && timeout 2400 env CGO_ENABLED=1 GOGC=20 GOMAXPROCS=2 GOFLAGS=-p=1 GODEBUG=checkfinalizers=1 \
		go test -p=1 -race -count=1 -v -timeout 30m -run "^${test}\$" ./cmd/listener/) >"$ART/$id.log" 2>&1
	code=$?
	ended=$(date -u +%FT%TZ)
	echo "$code" >"$ART/$id.exit" || stop "cannot write $id.exit"
	printf '%s\t%s\t%s\t%s\t%s\t%s\n' "$id" "$tree" "$test" "$code" "$started" "$ended" >>"$ART/exits.tsv" || stop "cannot write exits.tsv"
	say "$id: exit $code, $started to $ended"
	store "$id.log"
	store "$id.exit"
}
for i in $(seq 1 "$COUNT"); do run "reverted-forced-$i" B-forced "$T950"; done
for i in $(seq 1 "$COUNT"); do run "fixed-forced-$i" M-forced "$T950"; done
for i in $(seq 1 "$COUNT"); do run "original-950-$i" M-plain "$T950"; done
for i in $(seq 1 "$COUNT"); do run "original-1011-$i" M-plain "$T1011"; done
for tree in "${TREES[@]}"; do status "$tree" after; done
store exits.tsv
say "done"
store summary.txt
