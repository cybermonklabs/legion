//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/cievidence"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type statesLostRun struct {
	delivery     string
	raw, receipt uint64
	epoch        int64
	from         time.Time
}

func (r *statesProof) loseTerminalCopy(pull statesPull, head string, done statesRun) statesLostRun {
	r.t.Helper()
	copies := statesCopyIntake
	r.ciApplied("pause-ci-intake", copies)
	ctx, cancel := context.WithTimeout(r.t.Context(), statesWait)
	defer cancel()
	js, err := jetstream.New(r.bus.conn)
	if err != nil {
		r.fail("pause-ci-intake", "open JetStream: %v", err)
	}
	if _, err := js.PauseConsumer(ctx, copies.stream, copies.durable, time.Now().Add(statesWait)); err != nil {
		r.fail("pause-ci-intake", "pause %s on %s: %v", copies.durable, copies.stream, err)
	}
	defer func() {
		resume, cancel := context.WithTimeout(context.WithoutCancel(r.t.Context()), statesWait)
		defer cancel()
		if _, err := js.ResumeConsumer(resume, copies.stream, copies.durable); err != nil {
			r.fail("resume-ci-intake", "resume %s on %s: %v", copies.durable, copies.stream, err)
		}
	}()

	lost := statesLostRun{delivery: fmt.Sprintf("check-states-lost-run-%d", done.id), from: time.Now()}
	r.listener.postAs("check_run", lost.delivery, checkRunHook("completed", pull, head, done))
	tail := strings.ReplaceAll(liveRepo, "/", ".") + ".check_run.completed"
	receiptSubject, rawSubject := cievidence.ReceiptsSubjectPrefix+tail, cievidence.CopiesSubjectPrefix+tail
	receipt, err := r.bus.js.GetLastMsg(cievidence.ReceiptsStream, receiptSubject, nats.Context(ctx))
	if err != nil {
		r.fail("lost-copy-receipt", "read the listener's receipt for %s on %s: %v", lost.delivery, receiptSubject, err)
	}
	stream, err := r.bus.js.StreamInfo(copies.stream, nats.Context(ctx))
	if err != nil {
		r.fail("lost-copy-raw", "read %s: %v", copies.stream, err)
	}
	lost.epoch = stream.Created.UnixMicro()
	var envelope struct {
		Source        string `json:"source"`
		SourceEventID string `json:"source_event_id"`
		Payload       string `json:"payload"`
	}
	var proof struct {
		HeadSHA     string `json:"head_sha"`
		Kind        string `json:"kind"`
		ObjectID    int64  `json:"object_id"`
		RawStream   string `json:"raw_stream"`
		RawSequence uint64 `json:"raw_sequence"`
		RawEpoch    int64  `json:"raw_epoch"`
	}
	if json.Unmarshal(receipt.Data, &envelope) != nil || json.Unmarshal([]byte(envelope.Payload), &proof) != nil ||
		envelope.Source != "envoy" || envelope.SourceEventID != lost.delivery || proof.HeadSHA != head ||
		proof.Kind != "check_run" || proof.ObjectID != done.id || proof.RawStream != copies.stream ||
		proof.RawSequence == 0 || proof.RawEpoch != lost.epoch {
		r.fail("lost-copy-receipt", "receipt #%d does not name %s, check run %d at %.12s, copied to %s of epoch %d: %+v",
			receipt.Sequence, lost.delivery, done.id, head, copies.stream, lost.epoch, proof)
	}
	opened := r.firstReceiptOf(ctx, receipt, receiptSubject, lost.delivery)
	lost.raw, lost.receipt = proof.RawSequence, opened.Sequence
	raw, err := r.bus.js.GetMsg(copies.stream, lost.raw, nats.Context(ctx))
	if err != nil || raw.Subject != rawSubject || !bytes.Contains(raw.Data, []byte(lost.delivery)) {
		r.fail("lost-copy-raw", "receipt #%d points to %s raw #%d: found %v, error %v", lost.receipt, rawSubject, lost.raw, raw != nil, err)
	}
	var info *nats.ConsumerInfo
	testwait.Holds(statesWait, 200*time.Millisecond, func() bool {
		info, err = r.bus.js.ConsumerInfo(copies.stream, copies.durable, nats.Context(ctx))
		return err != nil || info.NumPending != 0
	})
	if err != nil || info.Delivered.Stream >= lost.raw || info.NumAckPending != 0 || info.NumPending != 1 {
		r.fail("pause-ci-intake", "%s on %s must hold raw #%d alone unread, so the purge loses nothing else: %+v, %v",
			copies.durable, copies.stream, lost.raw, info, err)
	}
	copyStream, err := js.Stream(ctx, copies.stream)
	if err != nil {
		r.fail("lost-copy-raw", "open %s: %v", copies.stream, err)
	}
	first, err := copyStream.GetMsg(ctx, info.Delivered.Stream+1, jetstream.WithGetMsgSubject(cievidence.CopiesSubjects))
	if err != nil {
		r.fail("pause-ci-intake", "read the first stored copy after delivered #%d on %s: %v", info.Delivered.Stream, copies.stream, err)
	}
	if first.Sequence != lost.raw {
		r.fail("pause-ci-intake", "%s has stored copy #%d before the intended unread copy #%d", copies.stream, first.Sequence, lost.raw)
	}
	next, err := copyStream.GetMsg(ctx, lost.raw+1, jetstream.WithGetMsgSubject(cievidence.CopiesSubjects))
	if err == nil {
		r.fail("pause-ci-intake", "%s has extra stored copy #%d after the intended unread copy #%d", copies.stream, next.Sequence, lost.raw)
	}
	if !errors.Is(err, jetstream.ErrMsgNotFound) {
		r.fail("pause-ci-intake", "read past the intended unread copy #%d on %s: %v", lost.raw, copies.stream, err)
	}
	r.purgeCopiesBefore(ctx, copyStream, lost.epoch, lost.raw)
	r.purgeCopiesBefore(ctx, copyStream, lost.epoch, lost.raw+1)
	if _, err := r.bus.js.GetMsg(copies.stream, lost.raw, nats.Context(ctx)); !errors.Is(err, nats.ErrMsgNotFound) {
		r.fail("lost-copy-raw", "raw #%d did not read back as missing: %v", lost.raw, err)
	}
	kept, err := r.bus.js.GetMsg(cievidence.ReceiptsStream, lost.receipt, nats.Context(ctx))
	if err != nil || kept.Subject != receiptSubject || !bytes.Equal(kept.Data, opened.Data) {
		r.fail("lost-copy-receipt", "receipt #%d did not survive the loss of copy #%d: %v", lost.receipt, lost.raw, err)
	}
	r.note("with %s paused, purged the acknowledged copies before #%d from %s, then check_run %d's copy #%d at %.12s alone; receipt #%d on %s survived (copy epoch %d)",
		copies.durable, lost.raw, copies.stream, done.id, lost.raw, head, lost.receipt, cievidence.ReceiptsStream, lost.epoch)
	return lost
}

func (r *statesProof) firstReceiptOf(ctx context.Context, last *nats.RawStreamMsg, subject, delivery string) *nats.RawStreamMsg {
	r.t.Helper()
	for seq := last.Sequence - 1; seq > 0 && last.Sequence-seq <= 1000; seq-- {
		msg, err := r.bus.js.GetMsg(cievidence.ReceiptsStream, seq, nats.Context(ctx))
		if errors.Is(err, nats.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			r.fail("lost-copy-receipt", "read receipt #%d on %s: %v", seq, cievidence.ReceiptsStream, err)
		}
		var envelope struct {
			SourceEventID string `json:"source_event_id"`
		}
		if msg.Subject == subject && json.Unmarshal(msg.Data, &envelope) == nil && envelope.SourceEventID == delivery {
			return msg
		}
	}
	r.fail("lost-copy-receipt", "no receipt of %s before #%d on %s", delivery, last.Sequence, subject)
	return nil
}

func (r *statesProof) purgeCopiesBefore(ctx context.Context, copies jetstream.Stream, epoch int64, before uint64) {
	r.t.Helper()
	if err := copies.Purge(ctx, jetstream.WithPurgeSequence(before)); err != nil {
		r.fail("lost-copy-raw", "purge %s before #%d: %v", cievidence.CopiesStream, before, err)
	}
	info, err := copies.Info(ctx)
	if err != nil {
		r.fail("lost-copy-raw", "read %s after its purge before #%d: %v", cievidence.CopiesStream, before, err)
	}
	if info.Created.UnixMicro() != epoch || info.State.FirstSeq != before {
		r.fail("lost-copy-raw", "%s after its purge before #%d has epoch %d and first sequence %d, want %d and %d",
			cievidence.CopiesStream, before, info.Created.UnixMicro(), info.State.FirstSeq, epoch, before)
	}
}

func (r *statesProof) awaitReceiptRepair(head string, done statesRun, lost statesLostRun, assertion string) statesLoggedRequest {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.t.Context(), statesWait)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	var claimed, answered int64
	for {
		err := r.dispatchDB.QueryRow(ctx, `
			select claimed_through, answered_through from ci_receipt_debts
			where repo = $1 and head_sha = $2 and kind = 'check_run' and object_id = $3
			and stream_epoch = $4 and delivery_guid = $5 and raw_seq = $6 and receipt_seq = $7 and raw_stream = $8`,
			liveRepo, head, done.id, lost.epoch, lost.delivery, int64(lost.raw), int64(lost.receipt), cievidence.CopiesStream).Scan(&claimed, &answered)
		if err == nil && claimed >= int64(lost.raw) && answered >= int64(lost.raw) {
			break
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) && ctx.Err() == nil {
			r.fail(assertion, "read durable recovery of receipt #%d: %v", lost.receipt, err)
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			r.fail(assertion, "receipt #%d did not prove an applied repair of raw #%d at %.12s: claimed through %d, answered through %d",
				lost.receipt, lost.raw, head, claimed, answered)
		}
	}
	return r.requireReceiptRepairRead(head, done, lost, assertion)
}

func (r *statesProof) requireReceiptRepairRead(head string, done statesRun, lost statesLostRun, assertion string) statesLoggedRequest {
	r.t.Helper()
	var repaired []statesLoggedRequest
	for _, request := range r.github.readsOf(head, lost.from) {
		if request.maker == statesMakerRepair {
			repaired = append(repaired, request)
		}
	}
	want := fmt.Sprintf("/repos/%s/check-runs/%d", liveRepo, done.id)
	if len(repaired) != 1 || repaired[0].path != want {
		r.fail(assertion, "receipt #%d authorized repair requests %s, want one read of %s", lost.receipt, requestLines(repaired), want)
	}
	r.note("receipt #%d's answer is applied; its one repair read of %.12s: %s", lost.receipt, head, repaired[0])
	return repaired[0]
}

type statesCICopy struct {
	at      time.Time
	subject string
	kind    string
	data    []byte
	repair  *statesRepairAnswer
}

func (c statesCICopy) String() string {
	if c.repair != nil {
		return fmt.Sprintf("%s %s: %s %d, %d (need %s, %s)", c.at.UTC().Format("15:04:05.000"), c.subject, c.repair.Kind, c.repair.ObjectID, c.repair.Status, c.repair.Need, c.repair.Reason)
	}
	return c.at.UTC().Format("15:04:05.000") + " " + c.subject
}

type statesRepairAnswer struct {
	Kind     string `json:"kind"`
	ObjectID int64  `json:"object_id"`
	HeadSHA  string `json:"head_sha"`
	Need     string `json:"need"`
	Reason   string `json:"reason"`
	Status   int    `json:"status"`
}

type statesCILane struct {
	mu     sync.Mutex
	copies []statesCICopy
}

func watchCILane(r *statesProof) *statesCILane {
	r.t.Helper()
	lane := &statesCILane{}
	for _, subjects := range []string{cievidence.CopiesSubjects, cievidence.ReceiptsSubjects, "notifications.github.*.*.ci.>"} {
		subscription, err := r.bus.conn.Subscribe(subjects, lane.take)
		if err != nil {
			r.t.Fatalf("subscribe to %s: %v", subjects, err)
		}
		r.t.Cleanup(func() { _ = subscription.Unsubscribe() })
	}
	if err := r.bus.conn.Flush(); err != nil {
		r.t.Fatalf("flush the CI lane's subscriptions: %v", err)
	}
	return lane
}

func (l *statesCILane) take(message *nats.Msg) {
	copied := statesCICopy{at: time.Now(), subject: message.Subject, data: slices.Clone(message.Data)}
	tokens := strings.Split(message.Subject, ".")
	switch {
	case strings.HasPrefix(message.Subject, cievidence.CopiesSubjectPrefix) && len(tokens) > 5:
		copied.kind = tokens[5]
	case strings.HasPrefix(message.Subject, cievidence.ReceiptsSubjectPrefix):
		copied.kind = "receipt"
	case len(tokens) == 6 && tokens[5] == "repair":
		copied.kind = "repair"
	default:
		copied.kind = "reference"
	}
	if copied.kind == "repair" {
		var envelope struct {
			Payload string `json:"payload"`
		}
		var answer statesRepairAnswer
		if json.Unmarshal(message.Data, &envelope) == nil && json.Unmarshal([]byte(envelope.Payload), &answer) == nil {
			copied.repair = &answer
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.copies = append(l.copies, copied)
}

func (l *statesCILane) of(kind, head string, from time.Time) []statesCICopy {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []statesCICopy
	for _, copied := range l.copies {
		if copied.kind != kind || copied.at.Before(from) {
			continue
		}
		if copied.repair != nil && copied.repair.HeadSHA != head || copied.repair == nil && !bytes.Contains(copied.data, []byte(head)) {
			continue
		}
		out = append(out, copied)
	}
	return out
}

func (l *statesCILane) naming(head string, from time.Time) []statesCICopy {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []statesCICopy
	for _, copied := range l.copies {
		if !copied.at.Before(from) && bytes.Contains(copied.data, []byte(head)) {
			out = append(out, copied)
		}
	}
	return out
}

func copyLines(copies []statesCICopy) string {
	if len(copies) == 0 {
		return "none"
	}
	lines := make([]string, len(copies))
	for index, copied := range copies {
		lines[index] = copied.String()
	}
	return strings.Join(lines, "; ")
}

func (g *ciEventsRows) requireCopies(head string, from time.Time, assertion string, kinds ...string) {
	g.t.Helper()
	var seen []string
	for _, kind := range kinds {
		copies := g.lane.of(kind, head, from)
		if len(copies) == 0 {
			g.fail(assertion, "%s carried no %s copy naming %.12s since %s", cievidence.CopiesStream, kind, head, from.UTC().Format("15:04:05.000"))
		}
		seen = append(seen, copyLines(copies))
	}
	g.note("read back: %s carried, naming %.12s: %s", cievidence.CopiesStream, head, strings.Join(seen, "; "))
}

type ciEventsCI struct {
	Run    string `json:"run"`
	State  string `json:"state"`
	Case   string `json:"case"`
	Detail string `json:"detail"`
	Line   string `json:"line"`
	Commit string `json:"commit"`
	Repo   string `json:"repo"`
	Result string `json:"result"`
}

type ciEventsResult struct {
	ID        string    `json:"id"`
	Verdict   string    `json:"verdict"`
	Role      string    `json:"role"`
	Observed  string    `json:"observed"`
	CommitSHA string    `json:"commit_sha"`
	CreatedAt time.Time `json:"created_at"`
	Actor     struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"actor"`
}

type ciEventsSubject struct {
	Basis struct {
		Commit string `json:"commit"`
	} `json:"basis"`
	Answer string      `json:"answer"`
	Reason string      `json:"reason"`
	CI     *ciEventsCI `json:"ci"`
}

type ciEventsCheck struct {
	BlockID    string           `json:"block_id"`
	CI         *ciEventsCI      `json:"ci"`
	Results    []ciEventsResult `json:"results"`
	PassStands struct {
		Subjects []ciEventsSubject `json:"subjects"`
	} `json:"pass_stands"`
}

type ciEventsRoute struct {
	route string
	check ciEventsCheck
}

type ciEventsReads struct {
	routes []ciEventsRoute
	daemon dispatch.CheckBlock
}

func (g *ciEventsRows) reads(issue *statesIssue, assertion string) ciEventsReads {
	g.t.Helper()
	var v1 struct {
		Checks []ciEventsCheck `json:"checks"`
	}
	g.dispatch.agentGet("/api/v1/issues/"+issue.key+"/results", &v1)
	var v2 struct {
		Items []ciEventsCheck `json:"items"`
	}
	g.dispatch.agentGet("/api/v2/issues/"+issue.key+"/checks", &v2)
	var reads ciEventsReads
	for _, answer := range []struct {
		route  string
		checks []ciEventsCheck
	}{{"GET /api/v1/issues/{key}/results", v1.Checks}, {"GET /api/v2/issues/{key}/checks", v2.Items}} {
		index := slices.IndexFunc(answer.checks, func(check ciEventsCheck) bool { return check.BlockID == "k3" })
		if index < 0 {
			g.fail(assertion, "%s of %s holds no check k3: %+v", answer.route, issue.key, answer.checks)
		}
		reads.routes = append(reads.routes, ciEventsRoute{route: answer.route, check: answer.checks[index]})
	}
	ctx, cancel := context.WithTimeout(context.Background(), statesWait)
	defer cancel()
	results, err := g.daemonClient.IssueResults(ctx, issue.key)
	if err != nil {
		g.fail(assertion, "the daemon's client did not read the results of %s: %v", issue.key, err)
	}
	index := slices.IndexFunc(results.Checks, func(check dispatch.CheckBlock) bool { return check.BlockID == "k3" })
	if index < 0 {
		g.fail(assertion, "the daemon's client read no check k3 of %s: %+v", issue.key, results.Checks)
	}
	reads.daemon = results.Checks[index]
	return reads
}

type ciEventsWant struct {
	state, ciCase, result string
	detail                []string
	answer, reason        string
}

func (g *ciEventsRows) requireReads(reads ciEventsReads, head, assertion string, want ciEventsWant) {
	g.t.Helper()
	for _, read := range reads.routes {
		ci := read.check.CI
		switch {
		case ci == nil:
			g.fail(assertion, "%s gives k3 no ci member, want %s (%s) at %.12s", read.route, want.state, want.ciCase, head)
		case ci.Run != statesCIJob || ci.State != want.state || ci.Case != want.ciCase || ci.Commit != head || ci.Repo != liveRepo || ci.Result != want.result:
			g.fail(assertion, "%s gives k3 the ci member %+v, want run %s, %s (%s) at %s of %s with result %q",
				read.route, *ci, statesCIJob, want.state, want.ciCase, head, liveRepo, want.result)
		}
		for _, words := range want.detail {
			if !strings.Contains(ci.Detail, words) {
				g.fail(assertion, "%s gives k3 the detail %q, which does not hold %q", read.route, ci.Detail, words)
			}
		}
		index := slices.IndexFunc(read.check.PassStands.Subjects, func(subject ciEventsSubject) bool { return subject.Basis.Commit == head })
		if index < 0 {
			g.fail(assertion, "%s gives k3 no pass_stands subject at %.12s: %+v", read.route, head, read.check.PassStands.Subjects)
		}
		subject := read.check.PassStands.Subjects[index]
		if subject.Answer != want.answer || subject.Reason != want.reason || subject.CI == nil || subject.CI.Case != want.ciCase {
			g.fail(assertion, "%s gives k3 at %.12s the subject %+v (ci %+v), want %s (%q) with the CI case %s",
				read.route, head, subject, subject.CI, want.answer, want.reason, want.ciCase)
		}
	}
	if first, second := reads.routes[0], reads.routes[1]; *first.check.CI != *second.check.CI {
		g.fail(assertion, "%s gives k3 the ci member %+v and %s gives %+v: the routes read one answer", first.route, *first.check.CI, second.route, *second.check.CI)
	}
	index := slices.IndexFunc(reads.daemon.PassStands.Subjects, func(subject dispatch.PassStandsSubject) bool { return subject.Basis.Commit == head })
	if index < 0 {
		g.fail(assertion, "the daemon's client reads k3 with no subject at %.12s: %+v", head, reads.daemon.PassStands)
	}
	if subject := reads.daemon.PassStands.Subjects[index]; subject.Answer != want.answer || subject.Reason != want.reason {
		g.fail(assertion, "the daemon's client reads k3 at %.12s %s (%q), want %s (%q)", head, subject.Answer, subject.Reason, want.answer, want.reason)
	}
	ci := reads.routes[0].check.CI
	g.note("read back: both routes read k3 at %.12s %s (%s), result %q: %s; the daemon's client reads it %s (%q)",
		head, ci.State, ci.Case, ci.Result, ci.Detail, want.answer, want.reason)
}

func (g *ciEventsRows) requireDerived(reads ciEventsReads, head string, run statesRun, verdict, observed, assertion string) {
	g.t.Helper()
	id := "ci-run:" + strconv.FormatInt(run.id, 10)
	completed := run.completedAt.UTC().Truncate(time.Second)
	for _, read := range reads.routes {
		index := slices.IndexFunc(read.check.Results, func(result ciEventsResult) bool { return result.ID == id })
		if index < 0 {
			g.fail(assertion, "%s gives k3 the results %+v, want among them %s", read.route, read.check.Results, id)
		}
		derived := read.check.Results[index]
		switch {
		case derived.Verdict != verdict || derived.Role != "ci" || derived.CommitSHA != head:
			g.fail(assertion, "%s gives %s as a %s of role %q at %.12s, want a %s of role ci at %.12s", read.route, id, derived.Verdict, derived.Role, derived.CommitSHA, verdict, head)
		case derived.Actor.Kind != "github_app" || derived.Actor.ID != "github-actions":
			g.fail(assertion, "%s gives %s the actor %s %s, want github_app github-actions", read.route, id, derived.Actor.Kind, derived.Actor.ID)
		case !derived.CreatedAt.Equal(completed):
			g.fail(assertion, "%s gives %s the time %s, want the run's completion %s", read.route, id, derived.CreatedAt.UTC().Format(time.RFC3339), completed.Format(time.RFC3339))
		case derived.Observed != observed:
			g.fail(assertion, "%s gives %s the observed text %q, want %q", read.route, id, derived.Observed, observed)
		}
	}
	g.note("read back: both routes give k3 the result %s, a %s by github_app github-actions at %s, observed %q", id, verdict, completed.Format(time.RFC3339), observed)
}

func (g *ciEventsRows) requireState(issue *statesIssue, head string, from time.Time, after, assertion, state, reason, ciCase string) statesEvent {
	g.t.Helper()
	event := g.awaitState(issue, head, from, after, assertion, func(event statesEvent) bool {
		return event.state == state && event.reason == reason && event.ciCase == ciCase
	})
	if held, heldReason, heldCase, found := g.publishedState(issue.key, "k3", head); !found || held != state || heldReason != reason || heldCase != ciCase {
		g.fail(assertion, "Dispatch's check_states holds k3 at %.12s as %q (%s/%s, held %t) after it published %s", head, held, heldReason, heldCase, found, event)
	}
	g.note("read back: %s, %s after %s; Dispatch's check_states holds the same", event, event.at.Sub(from).Round(time.Millisecond), after)
	return event
}

func (g *ciEventsRows) requireNeverYes(issue *statesIssue, head string, from time.Time, assertion string) {
	g.t.Helper()
	if events := g.bus.statesOf(issue.key, "k3", head, from); isYesAny(events) {
		g.fail(assertion, "k3 at %.12s was published yes: %s", head, eventLines(events))
	}
}

func (g *ciEventsRows) feedingReads(head string, from time.Time) []statesLoggedRequest {
	var out []statesLoggedRequest
	for _, read := range g.github.readsOf(head, from) {
		if read.maker != statesMakerReconcile {
			out = append(out, read)
		}
	}
	return out
}

func (g *ciEventsRows) requireLaneOnly(head string, from time.Time, event statesEvent) {
	g.t.Helper()
	for _, read := range g.feedingReads(head, from) {
		if read.at.Before(event.at) {
			g.fail("lane-only", "%.12s was read from GitHub (%s) before %s, so the state does not show the deliveries alone: %s",
				head, read, event, requestLines(g.github.readsOf(head, from)))
		}
	}
	g.note("read back: no CI repair, backfill or API-client read of %.12s before %s (reads of it since the row began, by any process: %s)",
		head, event, requestLines(g.github.readsOf(head, from)))
}

func (g *ciEventsRows) requireLaneOrRepairOnly(head string, from time.Time, event statesEvent) {
	g.t.Helper()
	for _, read := range g.feedingReads(head, from) {
		if read.at.Before(event.at) && read.maker != statesMakerRepair {
			g.fail("lane-only", "%.12s was read from GitHub (%s) before %s by a process whose answer does not travel on the lane: %s",
				head, read, event, requestLines(g.github.readsOf(head, from)))
		}
	}
	g.note("read back: no backfill or API-client read of %.12s before %s (reads of it since the row began, by any process: %s)",
		head, event, requestLines(g.github.readsOf(head, from)))
}
