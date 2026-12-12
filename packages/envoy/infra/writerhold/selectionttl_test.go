package writerhold

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/infra/writerhold/holdtest"
	"github.com/sjawhar/envoy/internal/bus/kvrecords"
	"github.com/sjawhar/envoy/internal/holdrecord"
)

// The client names of a listener of an older build and of the TTL build, as the auth service reads
// them: the word selection-ttl after the first word is the TTL build's.
const (
	olderBuildName = "envoy-listener legion@0000000000000000000000000000000000000000"
	ttlBuildName   = "envoy-listener legion@1111111111111111111111111111111111111111 selection-ttl"
)

// seedSessionBucket makes KV_envoy_session_consumers as the topology apply makes it, allowing a
// per-message TTL (consumernames.CreateSessionBucket), with its sentinel and a hold's barrier,
// each written with no Nats-TTL as their writers write them, as the operator under a
// streams-update hold of no steps, which it then releases. holdtest's seed makes the bucket only
// where it is missing, so a seed after this one keeps it.
func (h *heldStack) seedSessionBucket() {
	h.t.Helper()
	ctx := context.Background()
	id := h.s.Prepare(h.t, holdrecord.WorkflowStreamsUpdate)
	h.s.HoldWithoutTheSteps(h.t, id)
	nc, err := h.s.ConnectOperator(ctx)
	require.NoError(h.t, err)
	within, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	_, err = consumernames.CreateSessionBucket(within, nc, 3, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1})
	require.NoError(h.t, err, "make %s with its sentinel", sessionConsumersStream)
	js, err := jetstream.New(nc)
	require.NoError(h.t, err)
	require.NoError(h.t, holdrecord.Barrier(within, js, consumernames.SessionBucket, id), "put the hold's barrier in %s", sessionConsumersStream)
	nc.Close()
	_, err = h.s.Records.Admit(ctx, id, holdrecord.Request{Command: CommandStreamsUpdate}, nil)
	require.NoError(h.t, err)
	require.NoError(h.t, h.s.Records.AppendDone(ctx, id, CommandStreamsUpdate, nil))
	h.s.Release(h.t, id)
}

// selectionWriter connects the listener entry of the stack's first listener machine, whose grant
// writes every key of the selection bucket, under the client name name, closed when the test ends;
// its error is the server's refusal.
func (h *heldStack) selectionWriter(name string) (*nats.Conn, error) {
	h.t.Helper()
	return h.s.Connect(h.s.Cluster.URL(), h.s.ListenerCredential(holdtest.ListenerMachines[0]), nats.Name(name))
}

// plantUntimed writes key's record, naming current, on nc with no Nats-TTL, conditional on the key
// never having been written, as an older build's KVStore wrote every record, and answers its
// revision.
func plantUntimed(t *testing.T, nc *nats.Conn, key, current string) uint64 {
	t.Helper()
	data, err := consumernames.EncodeRecord(consumernames.Record{Key: key, Current: current, Start: 4})
	require.NoError(t, err)
	msg := &nats.Msg{Subject: "$KV." + consumernames.SessionBucket + "." + key, Header: nats.Header{}, Data: data}
	msg.Header.Set(jetstream.ExpectedLastSubjSeqHeader, "0")
	js, err := jetstream.New(nc)
	require.NoError(t, err)
	ack, err := js.PublishMsg(t.Context(), msg)
	require.NoError(t, err, "plant %s with no Nats-TTL", key)
	return ack.Sequence
}

// writeTimed writes key's record on nc as the TTL build writes it (consumernames.KVStore.Write,
// with RecordTTL).
func writeTimed(t *testing.T, nc *nats.Conn, key string) {
	t.Helper()
	_, err := consumernames.NewKVStore(consumernames.ConnRequester{Conn: nc}).Write(t.Context(), key, consumernames.Record{Start: 3}, 0)
	require.NoError(t, err, "write %s with the record TTL", key)
}

// selectionMessage is a key's last message in the selection bucket: its sequence, its Nats-TTL and
// its value.
type selectionMessage struct {
	Seq  uint64
	TTL  string
	Data []byte
}

// lastSelectionMessage reads key's last message in the selection bucket as the operator, on a
// connection it closes before it returns.
func (h *heldStack) lastSelectionMessage(key string) selectionMessage {
	h.t.Helper()
	nc, err := h.s.ConnectOperator(context.Background())
	require.NoError(h.t, err)
	defer nc.Close()
	var answer struct {
		Message *struct {
			Seq    uint64 `json:"seq"`
			Header []byte `json:"hdrs"`
			Data   []byte `json:"data"`
		} `json:"message"`
	}
	require.NoError(h.t, streams.Request(h.t.Context(), nc, "$JS.API.STREAM.MSG.GET."+sessionConsumersStream,
		map[string]string{"last_by_subj": "$KV." + consumernames.SessionBucket + "." + key}, &answer), "read %s's last message", key)
	require.NotNil(h.t, answer.Message, "the read of %s's last message answered none", key)
	read := selectionMessage{Seq: answer.Message.Seq, Data: answer.Message.Data}
	if len(answer.Message.Header) > 0 {
		header, err := nats.DecodeHeadersMsg(answer.Message.Header)
		require.NoError(h.t, err)
		read.TTL = header.Get(jetstream.MsgTTLHeader)
	}
	return read
}

// audit runs `envoy-infra hold selection-ttl-audit` with the hub's client URLs and the operator's
// token file on an Operator whose connections connect makes, and Deps whose broker routes fail the
// test when the audit opens them, and returns its exit code and output.
func (h *heldStack) audit(connect func(context.Context) (*nats.Conn, error)) (int, string, string) {
	h.t.Helper()
	d := h.d
	d.Records = func(context.Context, HubFlags, bool) (*holdrecord.Client, error) {
		h.t.Error("selection-ttl-audit opened the secrets broker's hold routes")
		return nil, errors.New("the audit opens no route of the broker")
	}
	d.Operator = func(context.Context, HubFlags) (*Operator, error) { return &Operator{Connect: connect}, nil }
	var stdout, stderr bytes.Buffer
	code := Command(context.Background(), []string{actionSelectionTTLAudit, "--token-file", "/dev/null", "--nats", h.s.Cluster.URL()}, &stdout, &stderr, d)
	h.t.Logf("envoy-infra hold selection-ttl-audit: exit %d\n%s%s", code, stdout.String(), stderr.String())
	return code, stdout.String(), stderr.String()
}

// cutoffCommit is the TTL commit and the build every writer names in a cutoff read of these tests.
var cutoffCommit = strings.Repeat("1", 40)

// cutoffPassLine is the PASS line of a passing cutoff read, as
// packages/envoy/scripts/lib/selection-ttl-cutoff-judge.jq prints it: with final, the final read's
// tail after the switch at switched, which it began minutes after.
func cutoffPassLine(final bool, switched time.Time, minutes int) string {
	line := "PASS: both reads of the 3 server(s) of envoy/envoy-nats (envoy-nats-0, envoy-nats-1, envoy-nats-2) are whole and agree, " +
		"every route is to one of them and none has a leaf node; the 2 writer connection(s) each name selection-ttl and a build at or after " +
		cutoffCommit + " (legion@" + cutoffCommit + ")"
	if final {
		line += ", each opened after the switch at " + switched.Format(cutoffSwitchedForm) + ", the read began " + strconv.Itoa(minutes) +
			" min after it, and no auth.conf user can write the keys of envoy_session_consumers"
	}
	return line
}

// finalCutoffRead is the standard output of a passing `selection-ttl-cutoff.sh final` made minutes
// after the switch at switched, and preSwitchCutoffRead that of a passing pre-switch read.
func finalCutoffRead(switched time.Time, minutes int) string {
	return cutoffPassLine(true, switched, minutes) + "\nselection-ttl-cutoff: PASS\n"
}

func preSwitchCutoffRead() string {
	return cutoffPassLine(false, time.Time{}, 0) + "\nselection-ttl-cutoff: PASS\n"
}

// writeCutoffRead writes text into a file of the test's own and answers its path.
func writeCutoffRead(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cutoff-read.txt")
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
	return path
}

// The audit runs as the operator under its real grant (holdtest's stack: the broker's hold routes
// on Postgres, the auth service and a three-member cluster), outside any hold, and opens no route
// of the broker. On a hub with no selection bucket it passes, naming the bucket absent. On a bucket
// whose records the TTL build wrote it passes, naming the sentinel and the barrier, which carry no
// Nats-TTL by design, as system keys it does not count. Once an older build has planted a
// session's and a listener durable's record with no Nats-TTL it fails (exit 1), naming each by its
// key and revision and never its value, and names neither record the TTL build wrote. Run with an
// audit that reads no header, the planted bucket passes; with one that counts the sentinel or the
// barrier, the clean bucket fails; with one that fails a missing bucket, the first row does.
func TestHoldTheSelectionTTLAuditReadsEveryRecordAsTheOperator(t *testing.T) {
	h := newHeldStack(t)
	code, stdout, _ := h.audit(h.s.ConnectOperator)
	require.Zero(t, code, "the audit of a hub with no selection bucket")
	require.Contains(t, stdout, "ABSENT "+sessionConsumersStream)
	require.Contains(t, stdout, "selection-ttl-audit: CLEAN")

	h.seedSessionBucket()
	ttl, err := h.selectionWriter(ttlBuildName)
	require.NoError(t, err)
	writeTimed(t, ttl, "ses-live")
	writeTimed(t, ttl, consumernames.DurableKey("listener-live"))
	ttl.Close()
	code, stdout, _ = h.audit(h.s.ConnectOperator)
	require.Zero(t, code, "the audit of a bucket the TTL build wrote")
	require.Contains(t, stdout, `SENTINEL "`+consumernames.SentinelKey+`"`)
	require.Contains(t, stdout, `BARRIER "`+consumernames.HoldBarrierKey+`"`)
	require.Contains(t, stdout, "read 1 session records and 1 durable records of "+sessionConsumersStream)
	require.Contains(t, stdout, cutoffNote)
	require.Contains(t, stdout, "selection-ttl-audit: CLEAN")
	// kvrecords.HoldBarrierKey is #6707's name of the key, which the writer hold's barrier reads and
	// its restore skips; consumernames.HoldBarrierKey is the TTL audit's. kvrecords imports
	// consumernames, so the audit cannot import kvrecords' name, and the two must spell one key.
	require.Equal(t, kvrecords.HoldBarrierKey, consumernames.HoldBarrierKey, "the two names of the hold's barrier key differ")

	older, err := h.selectionWriter(olderBuildName)
	require.NoError(t, err)
	current := consumernames.FreshName("session")
	session := plantUntimed(t, older, "ses-old", current)
	durable := plantUntimed(t, older, consumernames.DurableKey("listener-old"), "")
	older.Close()
	code, stdout, stderr := h.audit(h.s.ConnectOperator)
	require.Equal(t, 1, code, "the audit of a bucket holding records without a Nats-TTL")
	require.Contains(t, stdout, fmt.Sprintf(`UNTIMED session record "ses-old": revision %d, no Nats-TTL`, session))
	require.Contains(t, stdout, fmt.Sprintf(`UNTIMED durable record %q: revision %d, no Nats-TTL`, consumernames.DurableKey("listener-old"), durable))
	require.NotContains(t, stdout, `UNTIMED session record "ses-live"`)
	require.NotContains(t, stdout, "listener-live")
	require.NotContains(t, stdout+stderr, current, "the audit printed a record's value")
	require.Contains(t, stdout, "selection-ttl-audit: UNTIMED")
	require.Contains(t, stderr, "2 session or durable records of "+sessionConsumersStream+" carry no Nats-TTL")
}

// The audit's read is the operator's: the same command on a connection of the topology service
// (natsgrant.Topology, the grant `topology check` runs under) is refused at its first stored-message
// get, which that grant does not hold, and ends UNKNOWN (exit 2) naming the server's permissions
// violation for $JS.API.STREAM.MSG.GET.KV_envoy_session_consumers, at once rather than at a request's
// timeout. The control is the same command as the operator, which reads the bucket clean. Run with
// a topology grant that holds the get, the refused row passes the audit; with an audit that reads
// the bucket through a call both grants hold, it does too.
func TestHoldTheSelectionTTLAuditIsRefusedUnderTheTopologyGrant(t *testing.T) {
	h := newHeldStack(t)
	h.seedSessionBucket()
	code, stdout, _ := h.audit(h.s.ConnectOperator)
	require.Zero(t, code, "control: the audit as the operator")
	require.Contains(t, stdout, "selection-ttl-audit: CLEAN")

	topologyService := func(context.Context) (*nats.Conn, error) {
		return h.s.Connect(h.s.Cluster.URL(), h.s.TopologyCredential()...)
	}
	code, stdout, stderr := h.audit(topologyService)
	require.Equal(t, 2, code, "the audit under the topology's grant")
	require.Contains(t, stderr, `Permissions Violation for Publish to "$JS.API.STREAM.MSG.GET.`+sessionConsumersStream+`"`)
	require.Contains(t, stderr, "UNKNOWN "+StepTTLAudit)
	require.NotContains(t, stdout, "selection-ttl-audit: CLEAN")
}

// The held rewrite gives each record an older build wrote with no Nats-TTL the record TTL, and the
// audit passes after it. Beside a record the TTL build wrote, an older build plants a session's and
// a listener durable's record with none, and the audit fails: the fault control, a bucket the
// rewrite has not run on. A rewrite given a passing pre-switch read in place of the final one is
// refused before it writes anything to the hold. Given the final read, `hold selection-ttl-rewrite
// --hold` in a selection-ttl hold writes each planted record again with Nats-TTL 720h0m0s and its
// value as it was, journals its intent with the read's sha256 and switch time and its done entry
// with what it rewrote, and leaves the sentinel, the barrier and the TTL build's record at their
// revisions; after `hold release` the audit passes. Run with the rewrite left out, the last audit
// fails; with a rewrite that also writes the system keys, the sentinel's and the barrier's rows do.
func TestHoldTheSelectionTTLRewriteGivesEachUntimedRecordTheTTL(t *testing.T) {
	h := newHeldStack(t)
	h.seedSessionBucket()
	h.seedProtectedStreams()
	older, err := h.selectionWriter(olderBuildName)
	require.NoError(t, err)
	current := consumernames.FreshName("session")
	durableKey := consumernames.DurableKey("listener-old")
	plantUntimed(t, older, "ses-old", current)
	plantUntimed(t, older, durableKey, "")
	older.Close()
	ttl, err := h.selectionWriter(ttlBuildName)
	require.NoError(t, err)
	writeTimed(t, ttl, "ses-live")
	ttl.Close()
	kept := map[string]selectionMessage{}
	for _, key := range []string{consumernames.SentinelKey, consumernames.HoldBarrierKey, "ses-live"} {
		kept[key] = h.lastSelectionMessage(key)
	}
	untimed := map[string]selectionMessage{}
	for _, key := range []string{"ses-old", durableKey} {
		untimed[key] = h.lastSelectionMessage(key)
		require.Empty(t, untimed[key].TTL, "%s was planted with a Nats-TTL", key)
	}

	code, stdout, _ := h.audit(h.s.ConnectOperator)
	require.Equal(t, 1, code, "the fault control: the audit with no rewrite")
	require.Contains(t, stdout, "selection-ttl-audit: UNTIMED")

	id := h.s.Prepare(t, holdrecord.WorkflowSelectionTTL)
	h.s.HoldWithoutTheSteps(t, id)
	switched := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	at := switched.Format(cutoffSwitchedForm)
	code, _, stderr := h.run(actionSelectionTTLRewrite, "--hold", id, "--reason", "a pre-switch read", "--cutoff-read", writeCutoffRead(t, preSwitchCutoffRead()), "--cutoff-switched-at", at)
	require.Equal(t, 1, code, "the rewrite given a pre-switch read")
	require.Contains(t, stderr, "is no final read after the switch at "+at)
	require.Equal(t, []string{"hold set intent", "hold set done"}, h.journalCommands(id), "the refused rewrite wrote to the hold's journal")

	read := finalCutoffRead(switched, 75)
	code, stdout, _ = h.run(actionSelectionTTLRewrite, "--hold", id, "--reason", "the final read passed", "--cutoff-read", writeCutoffRead(t, read), "--cutoff-switched-at", at)
	require.Zero(t, code, "the rewrite given the final read")
	require.Contains(t, stdout, holdrecord.CommandSelectionTTLRewrite+" done in hold "+id)
	for key, kind := range map[string]consumernames.KeyKind{"ses-old": consumernames.KindSession, durableKey: consumernames.KindDurable} {
		was, now := untimed[key], h.lastSelectionMessage(key)
		require.Contains(t, stdout, fmt.Sprintf("REWRITTEN %s %q: revision %d, now revision %d with Nats-TTL %s", kind, key, was.Seq, now.Seq, consumernames.RecordTTL))
		require.Equal(t, consumernames.RecordTTL.String(), now.TTL, "%s's Nats-TTL after the rewrite", key)
		require.Equal(t, was.Data, now.Data, "the rewrite changed %s's value", key)
	}
	for key, was := range kept {
		require.Equal(t, was, h.lastSelectionMessage(key), "the rewrite changed %s", key)
	}
	require.NotContains(t, stdout, current, "the rewrite printed a record's value")
	require.Equal(t, []string{"hold set intent", "hold set done", holdrecord.CommandSelectionTTLRewrite + " intent", holdrecord.CommandSelectionTTLRewrite + " done"},
		h.journalCommands(id))
	ops := h.journal(id).Ops
	sum := sha256.Sum256([]byte(read))
	intent, done := ops[len(ops)-2], ops[len(ops)-1]
	require.Equal(t, hex.EncodeToString(sum[:]), intent.Inputs["cutoff_read_sha256"])
	require.Equal(t, switched.Format(time.RFC3339), intent.Inputs["cutoff_switched_at"])
	require.Equal(t, switched.Add(75*time.Minute).Format(time.RFC3339), intent.Inputs["cutoff_read_began"])
	require.Equal(t, map[string]string{"untimed_read": "2", "rewritten": "2", "newer": "0", "gone": "0"},
		map[string]string{"untimed_read": done.Outputs["untimed_read"], "rewritten": done.Outputs["rewritten"], "newer": done.Outputs["newer"], "gone": done.Outputs["gone"]})
	require.NotEmpty(t, done.Outputs["rewritten_sha256"])

	code, _, _ = h.run(actionRelease, "--hold", id, "--reason", "the rewrite is done")
	require.Zero(t, code, "release after the rewrite")
	code, stdout, _ = h.audit(h.s.ConnectOperator)
	require.Zero(t, code, "the audit after the rewrite")
	require.Contains(t, stdout, "selection-ttl-audit: CLEAN")
}

// An audit made before the writer cutoff admits no bound. With BROKER_NATS_REQUIRE_SELECTION_TTL
// off, a clean audit is followed by a listener of an older build, whose client name lacks
// selection-ttl, which the auth service admits and which stores a record with no Nats-TTL, and the
// next audit fails naming it. With the setting on, that listener is refused at its connect and the
// next audit stays clean; the control is a listener of the TTL build, admitted, whose record
// carries the TTL. Run with an auth service that admits the older build with the setting on, the
// second row's audit fails; with an audit that reads no header, the first row's passes.
func TestHoldAnAuditBeforeTheWriterCutoffAdmitsNoBound(t *testing.T) {
	t.Run("the setting off", func(t *testing.T) {
		h := newHeldStack(t)
		h.seedSessionBucket()
		code, stdout, _ := h.audit(h.s.ConnectOperator)
		require.Zero(t, code, "the audit before the older build writes")
		require.Contains(t, stdout, "selection-ttl-audit: CLEAN")
		require.Contains(t, stdout, cutoffNote)

		older, err := h.selectionWriter(olderBuildName)
		require.NoError(t, err, "the older build, with the setting off")
		revision := plantUntimed(t, older, "ses-after-the-audit", consumernames.FreshName("session"))
		older.Close()
		code, stdout, _ = h.audit(h.s.ConnectOperator)
		require.Equal(t, 1, code, "the audit after the older build wrote")
		require.Contains(t, stdout, fmt.Sprintf(`UNTIMED session record "ses-after-the-audit": revision %d, no Nats-TTL`, revision))
	})
	t.Run("the setting on", func(t *testing.T) {
		h := newHeldStackWith(t, holdtest.Options{RequireSelectionTTL: true})
		h.seedSessionBucket()
		code, stdout, _ := h.audit(h.s.ConnectOperator)
		require.Zero(t, code, "the audit before the older build tries")
		require.Contains(t, stdout, "selection-ttl-audit: CLEAN")

		_, err := h.selectionWriter(olderBuildName)
		require.ErrorIs(t, err, nats.ErrAuthorization, "the older build, with the setting on")
		ttl, err := h.selectionWriter(ttlBuildName)
		require.NoError(t, err, "control: the TTL build, with the setting on")
		writeTimed(t, ttl, "ses-ttl-build")
		ttl.Close()
		code, stdout, _ = h.audit(h.s.ConnectOperator)
		require.Zero(t, code, "the audit after the older build was refused")
		require.Contains(t, stdout, "read 1 session records and 0 durable records of "+sessionConsumersStream)
		require.Contains(t, stdout, "selection-ttl-audit: CLEAN")
	})
}

// The rewrite takes only a passing final cutoff read made at least an hour after the switch it
// names, and not after now: a pre-switch read, a final read of another switch, a failed read, a
// read holding an UNKNOWN line, one begun less than an hour after the switch, one that began after
// now, an empty file and a missing one are each refused, and the final read is taken with its
// sha256 and times. On the command line a rewrite with no read is a usage error, a rewrite given a
// refused read exits 1 before it opens the broker's routes or the hub, and the audit takes neither
// flag. It needs no stack. Run with a check that reads the verdict line alone, the pre-switch and
// other-switch rows pass.
func TestTheSelectionTTLRewriteTakesOnlyAPassingFinalCutoffRead(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	switched := now.Add(-2 * time.Hour)
	at := switched.Format(cutoffSwitchedForm)
	final := finalCutoffRead(switched, 75)
	got, err := readCutoffRead(writeCutoffRead(t, final), at, now)
	require.NoError(t, err, "the final read")
	sum := sha256.Sum256([]byte(final))
	require.Equal(t, cutoffRead{SHA256: hex.EncodeToString(sum[:]), SwitchedAt: switched, Began: switched.Add(75 * time.Minute)}, got)

	for _, row := range []struct {
		name, text, at, refusal string
	}{
		{"a pre-switch read", preSwitchCutoffRead(), at, "is no final read after the switch at " + at},
		{"a final read of another switch", finalCutoffRead(switched.Add(-time.Hour), 135), at, "is no final read after the switch at " + at},
		{"a failed read", "FAIL: writer x opened before the switch\nselection-ttl-cutoff: FAIL\n", at, `does not end with "selection-ttl-cutoff: PASS"`},
		{"a read holding an UNKNOWN line", "UNKNOWN: pod envoy-nats-1 did not answer\n" + final, at, "holds a UNKNOWN line"},
		{"a read begun within the hour", finalCutoffRead(switched, 59), at, "less than the 1h0m0s the final read waits"},
		{"a read that began after now", finalCutoffRead(now.Add(-30*time.Minute), 75), now.Add(-30 * time.Minute).Format(cutoffSwitchedForm), "after now"},
		{"an empty file", "", at, "does not end with"},
	} {
		_, err := readCutoffRead(writeCutoffRead(t, row.text), row.at, now)
		var refusal *Refusal
		require.ErrorAs(t, err, &refusal, row.name)
		require.Contains(t, err.Error(), row.refusal, row.name)
	}
	_, err = readCutoffRead(filepath.Join(t.TempDir(), "absent.txt"), at, now)
	require.ErrorContains(t, err, "read the cutoff read", "a missing file")

	untouched := Deps{
		Records: func(context.Context, HubFlags, bool) (*holdrecord.Client, error) {
			t.Error("a refused rewrite opened the broker's hold routes")
			return nil, errors.New("not opened")
		},
		Operator: func(context.Context, HubFlags) (*Operator, error) {
			t.Error("a refused rewrite reached the hub")
			return nil, errors.New("not reached")
		},
	}
	run := func(args ...string) (int, string) {
		var stdout, stderr bytes.Buffer
		code := Command(context.Background(), append(append(args, commonArgs...), "--nats", "nats://127.0.0.1:4222", "--reason", "a row's rewrite"), &stdout, &stderr, untouched)
		return code, stderr.String()
	}
	code, stderr := run(actionSelectionTTLRewrite, "--hold", "h-1", "--cutoff-switched-at", at)
	require.Equal(t, 2, code, "a rewrite with no cutoff read")
	require.Contains(t, stderr, "--cutoff-read is required")
	code, stderr = run(actionSelectionTTLRewrite, "--hold", "h-1", "--cutoff-read", writeCutoffRead(t, preSwitchCutoffRead()), "--cutoff-switched-at", at)
	require.Equal(t, 1, code, "a rewrite given a pre-switch read")
	require.Contains(t, stderr, "is no final read after the switch at "+at)
	code, stderr = run(actionSelectionTTLAudit, "--cutoff-read", writeCutoffRead(t, final))
	require.Equal(t, 2, code, "an audit given a cutoff read")
	require.Contains(t, stderr, "--cutoff-read and --cutoff-switched-at are selection-ttl-rewrite's")
}
