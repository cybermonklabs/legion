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
diff --git a/packages/envoy/cmd/listener/api.go b/packages/envoy/cmd/listener/api.go
index 35b65ed43..76ea4541f 100644
--- a/packages/envoy/cmd/listener/api.go
+++ b/packages/envoy/cmd/listener/api.go
@@ -1139,6 +1139,8 @@ func sendHandler(d *listenerDeps, logger *logging.Logger) http.HandlerFunc {
 		// entry within the gone horizon is not gone to this route while the known-session store
 		// holds its record, which it answers from memory: only a session neither store knows is
 		// the 404 a sender routes around the pane on.
+		ctx, i8446Release := i8446Hold(ctx, item)
+		defer i8446Release()
 		target, recipientState, err := liveSessionEntry(ctx, d.clk(), d.sessions, targetSession, sendRequestBound(sendSessionReadTimeout), notGone, d.sessions.Refresh)
 		// At the edge a target is one only while the token that registered it lists one of the
 		// sender's projects and the stream's leader confirms that record is a writer's
@@ -1890,6 +1892,8 @@ func publishHandler(d *listenerDeps, logger *logging.Logger) http.HandlerFunc {
 		// moment of the publish, read from memory alone but for a controller notice lane's role
 		// claim, read once, so they cost any other publish below no JetStream request. Only this
 		// branch counts: a role send names its holder, and a refused topic reaches nobody.
+		ctx, i8446Release := i8446Hold(ctx, item)
+		defer i8446Release()
 		jetStream := d.client.PublishTakesJetStream(ctx, item.Topic)
 		recipients, connected := recipientCounts(r.Context(), d, item.Topic, item.SourceSession, jetStream)
 		item.Sender = senderStamp(ctx, d.clk(), d.registry, d.sessions, item.SourceSession)
diff --git a/packages/envoy/cmd/listener/i8446_forced_hold.go b/packages/envoy/cmd/listener/i8446_forced_hold.go
new file mode 100644
index 000000000..c4b51a88a
--- /dev/null
+++ b/packages/envoy/cmd/listener/i8446_forced_hold.go
@@ -0,0 +1,19 @@
+package main
+
+import (
+	"context"
+
+	"github.com/sjawhar/envoy/internal/contracts"
+)
+
+// i8446Hold is the route hold of the forced control of found-rows-md lines 957 and 1011, an
+// overlay that is never committed. Each route calls it right before its first bus read that takes
+// the route's context once the sender is charged, which is after the early size check where a
+// build has one: the send route before its target read (liveSessionEntry), the publish route
+// before its transport read (bus.Client.PublishTakesJetStream). The route goes on under the
+// context it returns, and calls the function it returns once the route has answered (a defer).
+// It returns ctx and a function that does nothing in every binary but that control's test binary,
+// whose test file replaces it.
+var i8446Hold = func(ctx context.Context, _ contracts.Envelope) (context.Context, func()) {
+	return ctx, func() {}
+}
diff --git a/packages/envoy/cmd/listener/i8446_forced_hold_test.go b/packages/envoy/cmd/listener/i8446_forced_hold_test.go
new file mode 100644
index 000000000..07c39f44a
--- /dev/null
+++ b/packages/envoy/cmd/listener/i8446_forced_hold_test.go
@@ -0,0 +1,63 @@
+package main
+
+import (
+	"context"
+	"encoding/json"
+	"fmt"
+	"sync/atomic"
+
+	"github.com/sjawhar/envoy/internal/bus"
+	"github.com/sjawhar/envoy/internal/contracts"
+)
+
+// The forced control of found-rows-md lines 957 and 1011, never committed. It makes both halves
+// of the recorded state for a route of an envelope past the test server's max payload (1,048,576
+// bytes), once the sender is charged:
+//   - The route hold (i8446Hold) waits until the route's context ends, which its budget does, and
+//     then lets the route's bus work run with that ended context.
+//   - The lock hold (bus.I8446HoldLateRead) keeps each read of the late size check
+//     (checkEnvelopePayload's read of the connection's advertised max payload) from answering
+//     until the route has answered, as a lock nats.go holds would. readWithin waits for such a
+//     read past ConnLockWait, as for any read, and production code then finds the limit unknown.
+//
+// Both holds wait on events: the route context's Done, and the close the route makes once it has
+// answered. Neither sleeps, and neither answers anything for the route. A build that refuses the
+// envelope before it charges the sender reaches neither hold, so its route answers 413 with its
+// budget whole.
+//
+// It prints one line when the binary starts, "I8446-FORCING armed", and for each route it holds
+// "I8446-HELD" when the route hold begins, "I8446-RELEASED" with the context's error when it ends,
+// and "I8446-ANSWERED" with how many late reads the lock hold kept once the route has answered.
+
+type i8446RouteKey struct{}
+
+type i8446Route struct {
+	answered  chan struct{}
+	heldReads atomic.Int32
+}
+
+func init() {
+	fmt.Println("I8446-FORCING armed")
+	i8446Hold = func(ctx context.Context, item contracts.Envelope) (context.Context, func()) {
+		encoded, err := json.Marshal(item)
+		if err != nil || len(encoded) <= 1<<20 {
+			return ctx, func() {}
+		}
+		fmt.Printf("I8446-HELD topic=%s\n", item.Topic)
+		<-ctx.Done()
+		fmt.Printf("I8446-RELEASED topic=%s err=%v\n", item.Topic, ctx.Err())
+		route := &i8446Route{answered: make(chan struct{})}
+		return context.WithValue(ctx, i8446RouteKey{}, route), func() {
+			fmt.Printf("I8446-ANSWERED topic=%s held_reads=%d\n", item.Topic, route.heldReads.Load())
+			close(route.answered)
+		}
+	}
+	bus.I8446HoldLateRead = func(ctx context.Context) {
+		route, ok := ctx.Value(i8446RouteKey{}).(*i8446Route)
+		if !ok {
+			return
+		}
+		route.heldReads.Add(1)
+		<-route.answered
+	}
+}
diff --git a/packages/envoy/internal/bus/i8446_forced_hold.go b/packages/envoy/internal/bus/i8446_forced_hold.go
new file mode 100644
index 000000000..2c2862f24
--- /dev/null
+++ b/packages/envoy/internal/bus/i8446_forced_hold.go
@@ -0,0 +1,28 @@
+package bus
+
+import "context"
+
+// I8446HoldLateRead is the lock hold of the forced control of found-rows-md lines 957 and 1011,
+// an overlay that is never committed. readWithin calls it on the goroutine of a read made under
+// the late size check's context (i8446LateCheck), before the read itself, so a hold keeps the read
+// from answering as a lock nats.go holds would, and readWithin waits for it as it waits for any
+// read. It is nil in every binary but that control's test binary of cmd/listener, whose test file
+// sets it.
+var I8446HoldLateRead func(ctx context.Context)
+
+type i8446LateCheckKey struct{}
+
+// i8446LateCheck marks ctx as the late size check's (checkEnvelopePayload's) where the hold is set.
+func i8446LateCheck(ctx context.Context) context.Context {
+	if I8446HoldLateRead == nil {
+		return ctx
+	}
+	return context.WithValue(ctx, i8446LateCheckKey{}, true)
+}
+
+// i8446HoldRead holds a read made under a context i8446LateCheck marked, where the hold is set.
+func i8446HoldRead(ctx context.Context) {
+	if I8446HoldLateRead != nil && ctx.Value(i8446LateCheckKey{}) != nil {
+		I8446HoldLateRead(ctx)
+	}
+}
diff --git a/packages/envoy/internal/bus/nats.go b/packages/envoy/internal/bus/nats.go
index 11aa564e3..814141287 100644
--- a/packages/envoy/internal/bus/nats.go
+++ b/packages/envoy/internal/bus/nats.go
@@ -3849,7 +3849,7 @@ func (c *Client) publishStoredEnvelope(ctx context.Context, subject string, item
 	// events keep (ConnectedConn): that flag still reads down for a connection nats.go has
 	// reconnected while the reconnect's event waits behind an earlier callback. The send's options
 	// add no header, so the check weighs every header the send writes.
-	if err := checkEnvelopePayload(ctx, c.Connection(), msg); err != nil {
+	if err := checkEnvelopePayload(i8446LateCheck(ctx), c.Connection(), msg); err != nil {
 		return StoredAck{}, err
 	}
 	return c.sendStored(ctx, msg, nats.Context(ctx))
@@ -4233,7 +4233,7 @@ func (c *Client) PublishCoreContext(ctx context.Context, subject string, item co
 	}
 	conn := c.Connection()
 	msg := &nats.Msg{Subject: subject, Data: data}
-	if err := checkEnvelopePayload(ctx, conn, msg); err != nil {
+	if err := checkEnvelopePayload(i8446LateCheck(ctx), conn, msg); err != nil {
 		return err
 	}
 	return c.publishConfirmed(ctx, conn, msg, conn.PublishMsg)
diff --git a/packages/envoy/internal/bus/reconnecting.go b/packages/envoy/internal/bus/reconnecting.go
index 67db69295..6192a5c80 100644
--- a/packages/envoy/internal/bus/reconnecting.go
+++ b/packages/envoy/internal/bus/reconnecting.go
@@ -436,7 +436,10 @@ func readWithin[T any](ctx context.Context, read func() T) (value T, answered bo
 	}
 	began := time.Now()
 	answer := make(chan T, 1)
-	go func() { answer <- read() }()
+	go func() {
+		i8446HoldRead(ctx)
+		answer <- read()
+	}()
 	select {
 	case value = <-answer:
 		return value, true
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
