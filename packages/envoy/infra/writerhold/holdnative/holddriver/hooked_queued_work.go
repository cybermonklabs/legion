//go:build linux

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
)

// The hooked queued-work forced arrangement (scripts/e2e/docs/envoy-writer-hold.md, "Forced
// arrangements"). It runs on hooked nats-server processes: upstream nats-server with the hold
// points of packages/envoy/internal/testnats/testdata/hooked and the control socket of
// scripts/e2e/envoy-writer-hold/hooked/socket.patch, which only park and release goroutines at
// those points. Under a real hold, the operator's write to KV_envoy_session_consumers is parked at
// stream.apply on the stream's leader, committed and unapplied, and the held command's read of the
// bucket (writerhold.ReadBucket) begins. The bucket barrier must keep the read waiting until the
// release and then return the write; a read that answers while the write is parked, and misses it,
// is the stale read that fails the queued-work assertion (--fault skip-stream-barrier).

// hookedCaseName names the arrangement in its report. It is no case of the thirteen-case set.
const hookedCaseName = "queued-work-hooked"

// hookSocketEnv is the variable whose path each hooked server's control socket listens on.
const hookSocketEnv = "ENVOY_HOLD_HOOK_SOCKET"

// hookSocketPathMax is the longest path a Unix socket address holds: sun_path's 108 bytes, less
// its NUL.
const hookSocketPathMax = 107

// hookedKey and hookedValue are the parked write's key in KV_envoy_session_consumers and its value.
const (
	hookedKey   = "queued-hooked"
	hookedValue = "committed-queued-value"
)

// hookParkWithin bounds the wait for the hook to park the write's apply on the leader.
const hookParkWithin = 30 * time.Second

// hookBarrierWithin bounds the wait for the read's barrier publish once the read began. The
// barrier's own bound (writerhold's barrierWithin, 30s) is longer, so the release comes first.
const hookBarrierWithin = 8 * time.Second

// hookHeld is how long the read must stay unanswered after its barrier publish, the write's apply
// still parked, before the release.
const hookHeld = 2 * time.Second

// hookPoll is how often the arrangement reads the hooks while it waits.
const hookPoll = 100 * time.Millisecond

// hookAfterRelease bounds the read's and the write's answers after the release.
const hookAfterRelease = 60 * time.Second

// hookedEvidence is the arrangement's own record in the report (caseReport.Hooked).
type hookedEvidence struct {
	NATSBinary       string `json:"nats_binary"`
	NATSBinarySHA256 string `json:"nats_binary_sha256"`
	NATSBinaryKind   string `json:"nats_binary_kind"`

	HoldID      string         `json:"hold_id,omitempty"`
	HoldPhase   string         `json:"hold_phase,omitempty"`
	Generations map[string]int `json:"generations,omitempty"`
	Leader      string         `json:"leader,omitempty"`

	Parked            *hookEvent `json:"parked,omitempty"`
	ParkedAtReadStart bool       `json:"parked_at_read_start"`
	LeaderAtReadStart string     `json:"leader_at_read_start,omitempty"`
	UnbarrieredRead   string     `json:"unbarriered_read_while_parked,omitempty"`

	BarrierPublishes        []hookEvent `json:"barrier_publishes,omitempty"`
	BarrierAppliesParked    int         `json:"barrier_applies_while_parked"`
	ReadReturnedWhileParked bool        `json:"read_returned_while_parked"`
	BarrierApplies          []hookEvent `json:"barrier_applies,omitempty"`
	FollowerApplies         []hookEvent `json:"follower_applies,omitempty"`

	CallbackReads    []string `json:"callback_reads,omitempty"`
	CallbackRead     string   `json:"callback_read,omitempty"`
	ReadBucketResult string   `json:"read_bucket_result,omitempty"`
	WriteAck         string   `json:"write_ack,omitempty"`
	StoredValue      string   `json:"stored_value,omitempty"`
	StoredSeq        uint64   `json:"stored_seq,omitempty"`
	FailureKind      string   `json:"failure_kind,omitempty"`
}

// hookEvent is one event a hooked server's control socket answers.
type hookEvent struct {
	N          uint64 `json:"n"`
	At         string `json:"at"`
	Point      string `json:"point"`
	Server     string `json:"server,omitempty"`
	ServerID   string `json:"server_id,omitempty"`
	Account    string `json:"account,omitempty"`
	Stream     string `json:"stream,omitempty"`
	Subject    string `json:"subject,omitempty"`
	Client     string `json:"client,omitempty"`
	Kind       string `json:"kind,omitempty"`
	Seq        uint64 `json:"seq"`
	Recovering bool   `json:"recovering"`
}

// hookRequest is one request line to a control socket.
type hookRequest struct {
	Op        string `json:"op"`
	ID        string `json:"id,omitempty"`
	Point     string `json:"point,omitempty"`
	Stream    string `json:"stream,omitempty"`
	Subject   string `json:"subject,omitempty"`
	Park      bool   `json:"park,omitempty"`
	TimeoutMS int64  `json:"timeout_ms,omitempty"`
}

// hookAnswer is one answer line of a control socket. Event is the event the arm parked, if it
// parked one; Parked says it holds that goroutine now.
type hookAnswer struct {
	OK       bool        `json:"ok"`
	Error    string      `json:"error,omitempty"`
	Event    *hookEvent  `json:"event,omitempty"`
	Events   []hookEvent `json:"events,omitempty"`
	Parked   bool        `json:"parked"`
	Released bool        `json:"released"`
	Count    int         `json:"count,omitempty"`
}

// hookSocket is one hooked server's control socket, asked one request per connection.
type hookSocket struct {
	server string
	path   string
}

// hookArmSpec is one arm the arrangement sets on one server's hook.
type hookArmSpec struct {
	on      hookSocket
	id      string
	point   string
	stream  string
	subject string
	park    bool
}

// writeResult is the parked write's acknowledgement, or its error.
type writeResult struct {
	ack *jetstream.PubAck
	err error
}

// keyRead is one STREAM.MSG.GET (last_by_subj) of a key of KV_envoy_session_consumers, as the
// stream's leader alone answers it: the stored record and its sequence, a not-found answer, or
// neither (no answer, no responders, or another error).
type keyRead struct {
	value    string
	seq      uint64
	notFound bool
	err      error
}

func (r keyRead) String() string {
	switch {
	case r.err != nil:
		return "error: " + r.err.Error()
	case r.notFound:
		return "not found"
	}
	return fmt.Sprintf("%q at seq %d", r.value, r.seq)
}

// call sends req and reads its answer, within wait and a margin for the socket itself.
func (h hookSocket) call(ctx context.Context, req hookRequest, wait time.Duration) (hookAnswer, error) {
	ctx, cancel := context.WithTimeout(ctx, wait+5*time.Second)
	defer cancel()
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", h.path)
	if err != nil {
		return hookAnswer{}, fmt.Errorf("dial %s's hook socket %s: %w", h.server, h.path, err)
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	line, err := json.Marshal(req)
	if err != nil {
		return hookAnswer{}, fmt.Errorf("encode %s for %s's hook: %w", req.Op, h.server, err)
	}
	if _, err := conn.Write(append(line, '\n')); err != nil {
		return hookAnswer{}, fmt.Errorf("send %s to %s's hook: %w", req.Op, h.server, err)
	}
	raw, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		return hookAnswer{}, fmt.Errorf("read %s's hook answer to %s: %w", h.server, req.Op, err)
	}
	var ans hookAnswer
	if err := json.Unmarshal(raw, &ans); err != nil {
		return hookAnswer{}, fmt.Errorf("decode %s's hook answer to %s: %w", h.server, req.Op, err)
	}
	if !ans.OK {
		return ans, fmt.Errorf("%s's hook refused %s %q: %s", h.server, req.Op, req.ID, ans.Error)
	}
	return ans, nil
}

func (h hookSocket) arm(ctx context.Context, spec hookArmSpec) error {
	_, err := h.call(ctx, hookRequest{Op: "arm", ID: spec.id, Point: spec.point, Stream: spec.stream, Subject: spec.subject, Park: spec.park}, 0)
	return err
}

func (h hookSocket) events(ctx context.Context, id string) (hookAnswer, error) {
	return h.call(ctx, hookRequest{Op: "events", ID: id}, 0)
}

func (h hookSocket) waitParked(ctx context.Context, id string, within time.Duration) (hookAnswer, error) {
	return h.call(ctx, hookRequest{Op: "wait_parked", ID: id, TimeoutMS: within.Milliseconds()}, within)
}

// release releases arm id, or every arm when id is empty.
func (h hookSocket) release(ctx context.Context, id string) error {
	_, err := h.call(ctx, hookRequest{Op: "release", ID: id}, 0)
	return err
}

// hookEventsOn is the events arm id recorded on each of servers, in their order.
func hookEventsOn(ctx context.Context, hooks map[string]hookSocket, servers []string, id string) ([]hookEvent, error) {
	var all []hookEvent
	for _, name := range servers {
		ans, err := hooks[name].events(ctx, id)
		if err != nil {
			return nil, err
		}
		all = append(all, ans.Events...)
	}
	return all, nil
}

// readSessionConsumerRecord reads key's last record in KV_envoy_session_consumers with
// STREAM.MSG.GET (last_by_subj), which Operator(held) grants, decoding the record's sequence and
// data.
func readSessionConsumerRecord(ctx context.Context, nc *nats.Conn, key string) keyRead {
	var answer struct {
		Message *struct {
			Seq  uint64 `json:"seq"`
			Data []byte `json:"data"`
		} `json:"message,omitempty"`
	}
	err := streams.Request(ctx, nc, "$JS.API.STREAM.MSG.GET.KV_"+bus.SessionConsumersBucket,
		map[string]string{"last_by_subj": "$KV." + bus.SessionConsumersBucket + "." + key}, &answer)
	var apiErr *jetstream.APIError
	switch {
	case errors.As(err, &apiErr) && apiErr.ErrorCode == jetstream.JSErrCodeMessageNotFound:
		return keyRead{notFound: true}
	case err != nil:
		return keyRead{err: err}
	case answer.Message == nil:
		return keyRead{err: fmt.Errorf("STREAM.MSG.GET of %s answered no message", key)}
	}
	return keyRead{value: string(answer.Message.Data), seq: answer.Message.Seq}
}

// streamLeaderOf is stream's leader by its STREAM.INFO, asked again within within while it names
// none.
func streamLeaderOf(ctx context.Context, nc *nats.Conn, stream string, within time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	for {
		info, found, err := streams.StreamInfo(ctx, nc, stream)
		switch {
		case err == nil && !found:
			return "", fmt.Errorf("stream %s is not found", stream)
		case err == nil && info.Cluster != nil && info.Cluster.Leader != "":
			return info.Cluster.Leader, nil
		case err == nil:
			err = fmt.Errorf("stream %s names no leader", stream)
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("stream %s's leader within %s: %w", stream, within, err)
		case <-time.After(hookPoll):
		}
	}
}

// caseHookedQueuedWork runs the hooked queued-work forced arrangement on cfg.natsBin, the hooked
// nats-server (--hooked-nats-bin). The verdict is the driver's own, from what the hooks recorded
// and what the reads answered; the hooks decide nothing.
func caseHookedQueuedWork(ctx context.Context, cfg driverConfig, report *caseReport) {
	ev := &hookedEvidence{NATSBinary: cfg.natsBin, NATSBinaryKind: "hooked"}
	report.Hooked = ev
	sum, err := fileSHA256(cfg.natsBin)
	if err != nil {
		markUnknown(report, "setup", "digest the hooked nats-server binary: %v", err)
		return
	}
	ev.NATSBinarySHA256 = sum

	s, err := startStack(ctx, cfg, stackOptions{hookSockets: true})
	if err != nil {
		markUnknown(report, "setup", "start stack on the hooked nats-server: %v", err)
		return
	}
	defer func() {
		s.populateReportMetadata(ctx, report)
		s.close()
	}()
	hooks := make(map[string]hookSocket, len(s.servers))
	names := make([]string, 0, len(s.servers))
	for _, srv := range s.servers {
		hooks[srv.name] = hookSocket{server: srv.name, path: srv.hookSocket}
		names = append(names, srv.name)
	}
	// Every arm is released before the stack stops, a parked goroutine's included. A server's own
	// Shutdown releases its arms as well (hooked/socket.patch), so its stop never waits on one.
	defer func() {
		releaseCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, name := range names {
			_ = hooks[name].release(releaseCtx, "")
		}
	}()

	// A real hold of the buckets-recreate workflow, through heldcmd.Run: the hold's own restart
	// of every server, then phase held.
	prepArgs := append([]string{"prepare", "--workflow", string(holdrecord.WorkflowBucketsRecreate), "--reason", "queued-work-hooked prepare"},
		s.commonHoldFlags(s.natsURLs(), false)...)
	prepCode, prepOut, prepErr := s.runHeldCmd(ctx, "hold", prepArgs)
	holdID := strings.TrimSpace(prepOut)
	if prepCode != 0 || holdID == "" {
		markUnknown(report, "hold-prepare", "hold prepare exit=%d: %s", prepCode, strings.TrimSpace(prepErr))
		return
	}
	setArgs := append([]string{"set", "--hold", holdID, "--reason", "queued-work-hooked set"},
		s.commonHoldFlags(s.natsURLs(), true)...)
	setArgs = append(setArgs, s.brokerSelectFlags()...)
	setCode, _, setErr := s.runHeldCmd(ctx, "hold", setArgs)
	st := s.readHoldStatus(ctx, holdID)
	ev.HoldID, ev.HoldPhase = holdID, st.Phase
	ev.Generations = map[string]int{}
	for _, name := range names {
		if p, err := s.nativeHost.Process(name); err == nil {
			ev.Generations[name] = len(p.History())
		}
	}
	if setCode != 0 || st.Phase != "held" {
		markUnknown(report, "hold-set", "hold set failed (exit=%d phase=%q): %s", setCode, st.Phase, strings.TrimSpace(setErr))
		return
	}
	for _, name := range names {
		if ev.Generations[name] < 2 {
			markUnknown(report, "hold-set", "server %s ran %d generation(s): the hold did not restart it", name, ev.Generations[name])
			return
		}
	}

	opNC, err := writerhold.ConnectOperator(s.natsURLs(), s.operatorToken, "queued-work-hooked")
	if err != nil {
		markUnknown(report, "observe", "connect the operator under the hold: %v", err)
		return
	}
	defer opNC.Close()
	js, err := jetstream.New(opNC)
	if err != nil {
		markUnknown(report, "observe", "open the operator's JetStream: %v", err)
		return
	}

	stream := "KV_" + bus.SessionConsumersBucket
	subject := "$KV." + bus.SessionConsumersBucket + "." + hookedKey
	barrierSubject := "$KV." + bus.SessionConsumersBucket + ".hold.barrier"
	leader, err := streamLeaderOf(ctx, opNC, stream, 30*time.Second)
	if err != nil {
		markUnknown(report, "observe", "the leader of %s: %v", stream, err)
		return
	}
	ev.Leader = leader
	lh, ok := hooks[leader]
	if !ok {
		markUnknown(report, "observe", "stream %s's leader %q is no declared server", stream, leader)
		return
	}
	var followers []string
	for _, name := range names {
		if name != leader {
			followers = append(followers, name)
		}
	}

	// The leader parks the write's apply and records the barrier's; every server records the
	// barrier's publish (its client's server reports it); each follower records the write's apply.
	specs := []hookArmSpec{
		{lh, "park-apply", "stream.apply", stream, subject, true},
		{lh, "barrier-apply", "stream.apply", stream, barrierSubject, false},
	}
	for _, name := range names {
		specs = append(specs, hookArmSpec{hooks[name], "barrier-publish", "client.publish", "", barrierSubject, false})
	}
	for _, name := range followers {
		specs = append(specs, hookArmSpec{hooks[name], "follower-apply", "stream.apply", stream, subject, false})
	}
	for _, spec := range specs {
		if err := spec.on.arm(ctx, spec); err != nil {
			markUnknown(report, "hook-arm", "%v", err)
			return
		}
	}

	written := make(chan writeResult, 1)
	go func() {
		wctx, cancel := context.WithTimeout(ctx, hookParkWithin+hookAfterRelease)
		defer cancel()
		ack, err := js.Publish(wctx, subject, []byte(hookedValue))
		written <- writeResult{ack: ack, err: err}
	}()

	// The hook's own observation: the write committed (a leader applies only committed entries)
	// and parked before its apply, on the leader, which alone answers STREAM.MSG.GET.
	parkAns, err := lh.waitParked(ctx, "park-apply", hookParkWithin)
	if err != nil {
		markUnknown(report, "hook-park", "the write's apply was not parked on leader %s: %v", leader, err)
		return
	}
	parked := parkAns.Event
	if parked == nil {
		markUnknown(report, "hook-park", "leader %s's hook answered no parked event", leader)
		return
	}
	ev.Parked = parked
	if parked.Point != "stream.apply" || parked.Server != leader || parked.Stream != stream || parked.Subject != subject ||
		parked.Recovering || parked.Seq == 0 {
		markUnknown(report, "hook-park", "the hook parked an event that is not the write's committed apply on leader %s: %+v", leader, *parked)
		return
	}

	// With the apply parked, a read with no barrier misses the committed write: the race the
	// barrier exists for is forced.
	control := readSessionConsumerRecord(ctx, opNC, hookedKey)
	ev.UnbarrieredRead = control.String()
	if !control.notFound {
		markUnknown(report, "precondition",
			"STREAM.MSG.GET with no barrier, the write's apply parked on leader %s, answered %s, not the leader's miss: the arrangement did not force the race",
			leader, control)
		return
	}

	leaderNow, err := streamLeaderOf(ctx, opNC, stream, 10*time.Second)
	if err != nil {
		markUnknown(report, "precondition", "the leader of %s when the read begins: %v", stream, err)
		return
	}
	ev.LeaderAtReadStart = leaderNow
	status, err := lh.events(ctx, "park-apply")
	if err != nil {
		markUnknown(report, "precondition", "read leader %s's hook when the read begins: %v", leader, err)
		return
	}
	ev.ParkedAtReadStart = status.Parked
	if leaderNow != leader || !status.Parked {
		markUnknown(report, "precondition", "when the read began, stream %s's leader was %s (the apply parked on %s), and the hook parked it: %t",
			stream, leaderNow, leader, status.Parked)
		return
	}

	// The held command's read: the bucket barrier, then the callback's read of the key.
	var readsMu sync.Mutex
	var reads []keyRead
	readDone := make(chan error, 1)
	go func() {
		readDone <- writerhold.ReadBucket(ctx, opNC, bus.SessionConsumersBucket, holdID, func(rctx context.Context) error {
			r := readSessionConsumerRecord(rctx, opNC, hookedKey)
			readsMu.Lock()
			reads = append(reads, r)
			readsMu.Unlock()
			return r.err
		})
	}()

	// The read either answers while the apply is parked, or waits: then its barrier publish is
	// seen, and the read must stay unanswered for hookHeld after it.
	var barrierSeen time.Time
	var readErr error
	returnedParked := false
	giveUp := time.Now().Add(hookBarrierWithin)
	ticker := time.NewTicker(hookPoll)
	defer ticker.Stop()
watch:
	for {
		select {
		case readErr = <-readDone:
			returnedParked = true
			break watch
		case <-ctx.Done():
			break watch
		case <-ticker.C:
		}
		if barrierSeen.IsZero() {
			if seen, err := hookEventsOn(ctx, hooks, names, "barrier-publish"); err == nil && len(seen) > 0 {
				barrierSeen = time.Now()
			}
		}
		switch {
		case !barrierSeen.IsZero() && time.Since(barrierSeen) >= hookHeld:
			break watch
		case barrierSeen.IsZero() && time.Now().After(giveUp):
			break watch
		}
	}

	// What the hooks hold before the release: the apply still parked, the barrier's publishes,
	// and no barrier applied on the leader.
	parkedStatus, parkedErr := lh.events(ctx, "park-apply")
	stillParked := parkedErr == nil && parkedStatus.Parked
	publishes, publishErr := hookEventsOn(ctx, hooks, names, "barrier-publish")
	ev.BarrierPublishes = publishes
	barrierApplied, barrierErr := lh.events(ctx, "barrier-apply")
	ev.BarrierAppliesParked = len(barrierApplied.Events)
	ev.ReadReturnedWhileParked = returnedParked && stillParked

	releaseErr := lh.release(ctx, "park-apply")
	returned := returnedParked
	if !returned && releaseErr == nil {
		select {
		case readErr = <-readDone:
			returned = true
		case <-time.After(hookAfterRelease):
		}
	}
	var wr writeResult
	if releaseErr == nil {
		select {
		case wr = <-written:
		case <-time.After(hookAfterRelease):
			wr = writeResult{err: fmt.Errorf("no acknowledgement within %s of the release", hookAfterRelease)}
		}
	} else {
		wr = writeResult{err: fmt.Errorf("the apply was not released: %w", releaseErr)}
	}
	if wr.err != nil {
		ev.WriteAck = "error: " + wr.err.Error()
	} else {
		ev.WriteAck = fmt.Sprintf("stream %s seq %d", wr.ack.Stream, wr.ack.Sequence)
	}
	stored := readSessionConsumerRecord(ctx, opNC, hookedKey)
	ev.StoredValue, ev.StoredSeq = stored.value, stored.seq
	if applies, err := lh.events(ctx, "barrier-apply"); err == nil {
		ev.BarrierApplies = applies.Events
	}
	if applies, err := hookEventsOn(ctx, hooks, followers, "follower-apply"); err == nil {
		ev.FollowerApplies = applies
	}

	readsMu.Lock()
	got := append([]keyRead(nil), reads...)
	readsMu.Unlock()
	for _, r := range got {
		ev.CallbackReads = append(ev.CallbackReads, r.String())
	}
	var last keyRead
	haveRead := len(got) > 0
	if haveRead {
		last = got[len(got)-1]
		ev.CallbackRead = last.String()
	}
	switch {
	case !returned:
		ev.ReadBucketResult = "no answer"
	case readErr != nil:
		ev.ReadBucketResult = readErr.Error()
	default:
		ev.ReadBucketResult = "nil"
	}
	storedCommitted := stored.err == nil && !stored.notFound && stored.value == hookedValue && stored.seq == parked.Seq
	where := fmt.Sprintf("the committed write %s (seq %d of %s) parked unapplied at stream.apply on leader %s, the server that answers the read",
		subject, parked.Seq, stream, leader)

	switch {
	case parkedErr != nil || publishErr != nil || barrierErr != nil:
		markUnknown(report, "observe", "read the hooks before the release: %v", errors.Join(parkedErr, publishErr, barrierErr))
	case releaseErr != nil:
		markUnknown(report, "hook-release", "release the parked apply on leader %s: %v", leader, releaseErr)
	case ctx.Err() != nil:
		markUnknown(report, "observe", "the run's deadline passed while the apply was parked: %v", ctx.Err())
	case returnedParked:
		switch {
		case !stillParked:
			markUnknown(report, "observe", "the read returned, but the hook no longer held the apply on leader %s when it was read", leader)
		case !haveRead:
			markUnknown(report, "read", "ReadBucket returned before its callback read, with %s: a timeout or setup failure, not a stale read", ev.ReadBucketResult)
		case last.err != nil:
			markUnknown(report, "read", "the callback's read got no answer while %s: %v", where, last.err)
		case !storedCommitted:
			markUnknown(report, "observe", "after the release the key's stored record is %s, not the parked write at seq %d", stored, parked.Seq)
		case last.value == hookedValue:
			markUnknown(report, "observe", "the callback's read answered %s while the hook held its apply unapplied: the observations disagree", last)
		default:
			ev.FailureKind = "stale-read"
			markFail(report, "queued-work",
				"stale read: the callback's read answered %s while %s (no barrier held it); after the release the stored record is %s",
				last, where, stored)
		}
	case !returned:
		markUnknown(report, "read", "ReadBucket did not answer within %s of the release (barrier publishes seen: %d)", hookAfterRelease, len(publishes))
	case len(publishes) == 0:
		markUnknown(report, "barrier", "no barrier request was seen within %s of the read's start while %s", hookBarrierWithin, where)
	case ev.BarrierAppliesParked != 0:
		markUnknown(report, "observe", "leader %s applied %d barrier put(s) while the hook held the write's apply: the observations disagree", leader, ev.BarrierAppliesParked)
	case readErr != nil:
		markUnknown(report, "read", "ReadBucket after the release: %v", readErr)
	case !haveRead || last.err != nil:
		markUnknown(report, "read", "the callback's read after the release got no answer: %s", ev.CallbackRead)
	case last.notFound || last.value != hookedValue:
		ev.FailureKind = "stale-read-behind-barrier"
		markFail(report, "queued-work",
			"the read waited behind its barrier for %s, and after the release answered %s, not the committed write", where, last)
	case last.seq != parked.Seq || !storedCommitted || wr.err != nil:
		markUnknown(report, "observe", "the read answered %s, the write's acknowledgement is %s and the stored record %s, not all the parked write at seq %d",
			last, ev.WriteAck, stored, parked.Seq)
	default:
		markPass(report, "%s when the callback's read began; the barrier put (%d publish(es)) waited %s unapplied behind it, the release applied it, and the callback read %s; stored %s; write acknowledged at %s",
			where, len(publishes), hookHeld, last, stored, ev.WriteAck)
	}
}
