//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
)

const singleNodeNotifications = "ENVOY_NOTIFICATIONS"

func TestSingleNodeTreeStopLive(t *testing.T) {
	unknown := singleNodeVerdict(t, "tree-stop")
	inputs := singleNodeTestInputs(t, "tree-stop")
	control := inputs.TreeStopControl
	r, services := singleNodeRig(t, false, deliveryRigOptions{
		Instructions: singleNodeTreeInstructions, AdmissionCap: inputs.AdmissionCap, ParentStatusRule: true,
	})
	r.requireModel()
	conn := singleNodePostgres(t, r.daemonDSN)
	board := singleNodePostgres(t, r.dispatch.database)
	t.Log("== tree-stop-issues")
	p := newSingleNodeRun(r, "tree-stop-p", singleNodeTreeSpec("P", "The root C first runs under."), "", "")
	q := newSingleNodeRun(r, "tree-stop-q", singleNodeTreeSpec("Q", "The root a person moves C under."), "", "")
	c := newSingleNodeRun(r, "tree-stop-c", singleNodeTreeSpec("C", "The child a person moves from under P to under Q."), "", "")
	r.writeEvidence("tree-stop/issues.txt", fmt.Appendf(nil, "P %s\nQ %s\nC %s\n", p.issue, q.issue, c.issue))
	patches := []json.RawMessage{}
	defer func() { r.evidenceJSON("tree-stop/patches.json", patches) }()
	patch := func(issue string, fields map[string]any) error {
		var reply json.RawMessage
		err := singleNodeIssuePatch(t.Context(), r, issue, fields, &reply)
		if err == nil {
			patches = append(patches, reply)
		}
		return err
	}
	move := func(parent string) []singleNodeTreeEvent {
		info, err := services.js.StreamInfo(singleNodeNotifications)
		if err != nil {
			t.Fatalf("read stream position before moving %s to %s: %v", c.issue, parent, err)
		}
		if err := patch(c.issue, map[string]any{"parent": parent}); err != nil {
			t.Fatalf("move %s to parent %s: %v", c.issue, parent, err)
		}
		row, err := singleNodeIssue(t.Context(), r, c.issue)
		if err != nil || row.Parent != parent {
			t.Fatalf("Dispatch parent read-back for %s: got %q, want %q: %v", c.issue, row.Parent, parent, err)
		}
		var events []singleNodeTreeEvent
		if err := singleNodeAwait(t.Context(), 120*time.Second, func(ctx context.Context) error {
			var err error
			events, err = singleNodeReadMove(ctx, services.js, r.project, c.issue, parent, info.State.LastSeq)
			if err != nil {
				return err
			}
			return singleNodeMovePublication(ctx, board, c.issue, events)
		}); err != nil {
			t.Fatalf("read Dispatch issue.updated for %s under %s: %v", c.issue, parent, err)
		}
		return events
	}

	r.stopDaemon()
	reparent := move(p.issue)
	r.evidenceJSON("tree-stop/reparent-event.json", reparent)
	held := make([]singleNodeHeld, 0, len(reparent))
	for _, event := range reparent {
		copy, err := singleNodeWithhold(t.Context(), services.js, event)
		if err != nil {
			t.Fatalf("withhold C's original move under P on %s: %v", event.Subject, err)
		}
		held = append(held, copy)
	}
	r.evidenceJSON("tree-stop/withheld-event.json", held)
	r.startDaemon()
	t.Log("ok: tree-stop-issues")

	t.Log("== tree-stop-start")
	p.must("start")
	singleNodeWaitLive(t, r, p.issue, 10*time.Minute)
	if err := patch(c.issue, map[string]any{"status": "todo", "labels_add": []string{"legion"}}); err != nil {
		t.Fatalf("start child issue %s: %v", c.issue, err)
	}
	singleNodeWaitLive(t, r, c.issue, 10*time.Minute)
	q.must("start")
	singleNodeWaitLive(t, r, q.issue, 10*time.Minute)
	claims, _, err := r.claimsList(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	r.evidenceJSON("tree-stop/c-sessions-before-move.json", singleNodeLiveClaims(claims, c.issue, singleNodePaneProbe(t.Context(), r)))
	t.Log("ok: tree-stop-start")

	t.Log("== tree-stop-move")
	newParent := move(q.issue)
	r.evidenceJSON("tree-stop/move-event.json", newParent)
	if err := singleNodeAwait(t.Context(), 5*time.Minute, func(ctx context.Context) error {
		return singleNodeTaken(ctx, services.js, r.project, newParent[len(newParent)-1].Seq)
	}); err != nil {
		t.Fatalf("daemon did not acknowledge C's move under Q: %v", err)
	}
	t.Log("ok: tree-stop-move")

	t.Log("== tree-stop-restart")
	r.restartDaemon()
	singleNodeWaitLive(t, r, c.issue, 5*time.Minute)
	t.Log("ok: tree-stop-restart")

	t.Log("== tree-stop-late-event")
	var unknowns, failures []string
	eventID := reparent[0].ID
	switch count, all, err := singleNodeTreeApplied(t.Context(), conn, eventID); {
	case err != nil:
		unknowns = append(unknowns, fmt.Sprintf("could not read applied Dispatch facts before late delivery: %v", err))
	case all == 0:
		unknowns = append(unknowns, "the store holds no applied Dispatch facts, so its silence on the held event proves nothing")
	case count != 0:
		unknowns = append(unknowns, fmt.Sprintf("the daemon already applied held event %s before late delivery (%d of %d facts)", eventID, count, all))
	}
	late, err := singleNodeDeliver(t.Context(), services.js, held[0])
	if err != nil {
		t.Fatalf("republish the held move under P: %v", err)
	}
	r.evidenceJSON("tree-stop/late-event.json", late)
	switch {
	case late.Duplicate || !late.SameSubject || !late.SameData:
		unknowns = append(unknowns, fmt.Sprintf("notification stream did not store the held event under its original subject and bytes: %+v", late))
	default:
		if err := singleNodeAwait(t.Context(), 5*time.Minute, func(ctx context.Context) error {
			return singleNodeTaken(ctx, services.js, r.project, late.Seq)
		}); err != nil {
			unknowns = append(unknowns, fmt.Sprintf("daemon did not acknowledge late stream sequence %d: %v", late.Seq, err))
		} else if err := singleNodeAwait(t.Context(), time.Minute, func(ctx context.Context) error {
			count, _, err := singleNodeTreeApplied(ctx, conn, eventID)
			if err == nil && count == 0 {
				err = errors.New("the store lacks the held Dispatch event")
			}
			return err
		}); err != nil {
			unknowns = append(unknowns, fmt.Sprintf("daemon acknowledged late sequence %d but applied no observed fact of %s: %v", late.Seq, eventID, err))
		}
	}
	r.evidenceJSON("tree-stop/consumers-after-late-event.json", singleNodeTreeConsumers(t.Context(), services.js, r.project))
	if len(unknowns) == 0 {
		t.Log("ok: tree-stop-late-event")
	} else {
		t.Logf("tree-stop-late-event UNKNOWN: %s", strings.Join(unknowns, ", "))
	}

	t.Log("== tree-stop-stop")
	if err := singleNodeAwait(t.Context(), 10*time.Minute, func(ctx context.Context) error {
		return singleNodeHasLive(ctx, r, p.issue)
	}); err != nil {
		t.Logf("P had no observed live session after 600s: %v", err)
	}
	claims, raw, err := r.claimsList(t.Context())
	if err != nil {
		t.Fatalf("read claims before P's stop: %v", err)
	}
	r.writeEvidence("tree-stop/claims-before-stop.json", raw)
	probePane := singleNodePaneProbe(t.Context(), r)
	pLive := singleNodeLiveClaims(claims, p.issue, probePane)
	cLive := singleNodeLiveClaims(claims, c.issue, probePane)
	r.evidenceJSON("tree-stop/sessions-before-stop.json", append(slices.Clone(pLive), cLive...))
	if len(pLive) == 0 {
		unknowns = append(unknowns, "no session of P was live before its stop")
	}
	if len(cLive) == 0 {
		unknowns = append(unknowns, "no session of C was live before P's stop")
	}
	watched := slices.Clone(pLive)
	if control != "" {
		watched = append(watched, cLive...)
	}
	stoppedAt := time.Now().UTC()
	if err := patch(p.issue, map[string]any{"status": "backlog"}); err != nil {
		t.Logf("Dispatch refused the person's backlog move of P: %v", err)
	}
	row, err := singleNodeIssue(t.Context(), r, p.issue)
	r.writeEvidence("tree-stop/p-stop.txt", fmt.Appendf(nil, "%s %s\n", stoppedAt.Format(time.RFC3339Nano), row.Status))
	if err != nil || row.Status != "backlog" {
		unknowns = append(unknowns, fmt.Sprintf("P never reached backlog: Dispatch shows status %q, error %v", row.Status, err))
	} else {
		f, u := singleNodeWatchStop(t, r, watched, cLive, control)
		failures, unknowns = append(failures, f...), append(unknowns, u...)
	}
	child, err := singleNodeIssue(t.Context(), r, c.issue)
	if err != nil {
		unknowns = append(unknowns, fmt.Sprintf("Dispatch could not read C's parent after P's stop: %v", err))
	} else if child.Parent != q.issue {
		failures = append(failures, fmt.Sprintf("Dispatch shows C (%s) under %s, want Q (%s)", c.issue, child.Parent, q.issue))
	}
	if len(failures)+len(unknowns) == 0 {
		t.Log("ok: tree-stop-stop")
	}
	t.Log("== tree-stop-capture")
	for _, run := range []singleNodeRun{p, q, c} {
		run.capture()
	}
	t.Log("== tree-stop-verdict")
	r.evidenceJSON("tree-stop/verdict.json", map[string][]string{"failures": failures, "unknowns": unknowns})
	if len(failures) > 0 {
		t.Fatalf("%s (unobserved: %v)", strings.Join(failures, ", "), unknowns)
	}
	if len(unknowns) > 0 {
		unknown(strings.Join(unknowns, ", "))
	}
	t.Log("ok: tree-stop-verdict")
}

type singleNodeIssueRow struct {
	Status, Parent string
	LastSeq        *int64 `json:"last_seq"`
}

func singleNodeIssue(ctx context.Context, r *deliveryRig, key string) (singleNodeIssueRow, error) {
	var row singleNodeIssueRow
	_, err := r.dispatchRead(ctx, "/api/v1/issues/"+key, &row)
	return row, err
}

func singleNodeIssuePatch(ctx context.Context, r *deliveryRig, key string, fields map[string]any, result any) error {
	var err error
	for attempt := 1; attempt <= 5; attempt++ {
		var current singleNodeIssueRow
		current, err = singleNodeIssue(ctx, r, key)
		if err != nil {
			return err
		}
		if current.LastSeq == nil {
			return fmt.Errorf("Dispatch issue %s has no last_seq", key)
		}
		fields["expected_sequence"] = *current.LastSeq
		_, err = deliveryHTTP(ctx, pollClient, http.MethodPatch, r.dispatchURL+"/api/v1/issues/"+key, "X-Dispatch-User", "smoke", fields, result)
		if err == nil || ctx.Err() != nil {
			return err
		}
		r.t.Logf("Dispatch refused issue %s write at sequence %d (attempt %d of 5): %v", key, *current.LastSeq, attempt, err)
		if attempt < 5 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(2 * time.Second):
			}
		}
	}
	return err
}

type singleNodeTreeEvent struct {
	Seq      uint64   `json:"stream_seq"`
	Subject  string   `json:"subject"`
	ID       string   `json:"event_id"`
	Type     string   `json:"type"`
	EventSeq uint64   `json:"dispatch_seq"`
	Parent   string   `json:"parent"`
	Changed  []string `json:"changed"`
}

func singleNodeReadMove(ctx context.Context, js nats.JetStreamContext, project, issue, parent string, after uint64) ([]singleNodeTreeEvent, error) {
	info, err := js.StreamInfo(singleNodeNotifications, nats.Context(ctx))
	if err != nil {
		return nil, err
	}
	if info.State.LastSeq > after+1000 {
		return nil, fmt.Errorf("notification window contains more than 1000 positions after %d", after)
	}
	short := "notifications.dispatch.issue." + issue + "."
	qualified := "notifications.dispatch.issue." + project + "." + issue + "."
	var copies []singleNodeTreeEvent
	for seq := max(after+1, info.State.FirstSeq); seq <= info.State.LastSeq; seq++ {
		raw, err := js.GetMsg(singleNodeNotifications, seq, nats.Context(ctx))
		if errors.Is(err, nats.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !strings.HasPrefix(raw.Subject, short) && !strings.HasPrefix(raw.Subject, qualified) {
			continue
		}
		var envelope struct {
			ID      string `json:"event_id"`
			Payload string
		}
		var event struct {
			Issue   string `json:"issue_key"`
			Type    string
			Seq     uint64
			Payload struct {
				Parent  string
				Changed []string
			}
		}
		if json.Unmarshal(raw.Data, &envelope) != nil || json.Unmarshal([]byte(envelope.Payload), &event) != nil {
			continue
		}
		if envelope.ID != "" && event.Issue == issue && event.Type == "issue.updated" && event.Payload.Parent == parent && slices.Contains(event.Payload.Changed, "parent") {
			copies = append(copies, singleNodeTreeEvent{Seq: raw.Sequence, Subject: raw.Subject, ID: envelope.ID, Type: event.Type,
				EventSeq: event.Seq, Parent: parent, Changed: event.Payload.Changed})
		}
	}
	if len(copies) == 0 {
		return nil, fmt.Errorf("ENVOY_NOTIFICATIONS holds no matching issue.updated for %s under %s after sequence %d", issue, parent, after)
	}
	return copies, nil
}

// Dispatch publishes both legacy and project-qualified copies. Wait for its outbox to have
// published the event before withholding any copies, so another copy cannot arrive on restart.
func singleNodeMovePublication(ctx context.Context, conn *pgx.Conn, issue string, events []singleNodeTreeEvent) error {
	first := events[0]
	var published bool
	var destinations []string
	if err := conn.QueryRow(ctx, `select published_at is not null, published_destinations
	  from events where issue_key = $1 and seq = $2 and type = 'issue.updated'`,
		issue, first.EventSeq).Scan(&published, &destinations); err != nil {
		return err
	}
	if !published {
		return fmt.Errorf("Dispatch has not finished publishing %s", first.ID)
	}
	for _, topic := range destinations {
		if strings.HasPrefix(topic, "notifications.dispatch.issue.") &&
			!slices.ContainsFunc(events, func(event singleNodeTreeEvent) bool { return event.ID == first.ID && event.Subject == topic }) {
			return fmt.Errorf("stream has not returned the %s copy of %s", topic, first.ID)
		}
	}
	return nil
}

type singleNodeHeld struct {
	Event        singleNodeTreeEvent `json:"event"`
	OriginalID   string              `json:"original_msg_id"`
	Headers      nats.Header         `json:"header"`
	Data         []byte              `json:"data"`
	Withheld     bool                `json:"withheld"`
	StreamAnswer string              `json:"stream_answer"`
}

func singleNodeWithhold(ctx context.Context, js nats.JetStreamContext, event singleNodeTreeEvent) (singleNodeHeld, error) {
	raw, err := js.GetMsg(singleNodeNotifications, event.Seq, nats.Context(ctx))
	if err != nil {
		return singleNodeHeld{}, err
	}
	var envelope struct {
		ID string `json:"event_id"`
	}
	if err := json.Unmarshal(raw.Data, &envelope); err != nil || envelope.ID != event.ID || raw.Subject != event.Subject {
		return singleNodeHeld{}, fmt.Errorf("stream sequence %d no longer identifies Dispatch event %s: %v", event.Seq, event.ID, err)
	}
	held := singleNodeHeld{Event: event, OriginalID: raw.Header.Get(nats.MsgIdHdr), Data: raw.Data, Headers: nats.Header{}}
	for key, values := range raw.Header {
		if !strings.HasPrefix(strings.ToLower(key), "nats-") {
			held.Headers[key] = slices.Clone(values)
		}
	}
	if err := js.DeleteMsg(singleNodeNotifications, event.Seq, nats.Context(ctx)); err != nil {
		return held, err
	}
	if _, err := js.GetMsg(singleNodeNotifications, event.Seq, nats.Context(ctx)); !errors.Is(err, nats.ErrMsgNotFound) {
		return held, fmt.Errorf("stream did not confirm sequence %d absent: %v", event.Seq, err)
	}
	held.Withheld, held.StreamAnswer = true, "no message found"
	return held, nil
}

type singleNodeLate struct {
	Seq         uint64 `json:"seq"`
	ID          string `json:"event_id"`
	PublishID   string `json:"msg_id"`
	Duplicate   bool   `json:"duplicate"`
	SameSubject bool   `json:"same_subject"`
	SameData    bool   `json:"same_data"`
}

func singleNodeDeliver(ctx context.Context, js nats.JetStreamContext, held singleNodeHeld) (singleNodeLate, error) {
	prior := held.OriginalID
	if prior == "" {
		prior = fmt.Sprintf("seq-%d", held.Event.Seq)
	}
	id := prior + ".late." + strconv.FormatInt(time.Now().UnixNano(), 10)
	msg := &nats.Msg{Subject: held.Event.Subject, Data: held.Data, Header: held.Headers}
	ack, err := js.PublishMsg(msg, nats.MsgId(id), nats.ExpectStream(singleNodeNotifications), nats.Context(ctx))
	if err != nil {
		return singleNodeLate{}, err
	}
	late := singleNodeLate{Seq: ack.Sequence, ID: held.Event.ID, PublishID: id, Duplicate: ack.Duplicate}
	back, err := js.GetMsg(singleNodeNotifications, ack.Sequence, nats.Context(ctx))
	if err != nil {
		return late, err
	}
	late.SameSubject, late.SameData = back.Subject == held.Event.Subject, bytes.Equal(back.Data, held.Data)
	return late, nil
}

func singleNodeTreeConsumers(ctx context.Context, js nats.JetStreamContext, project string) []nats.ConsumerInfo {
	logical := "legion-go-" + project + "-dispatch"
	var consumers []nats.ConsumerInfo
	for info := range js.Consumers(singleNodeNotifications, nats.Context(ctx)) {
		if info.Name == logical || strings.HasPrefix(info.Name, logical+"~") || slices.Contains(slices.Collect(maps.Values(info.Config.Metadata)), logical) {
			consumers = append(consumers, *info)
		}
	}
	return consumers
}

func singleNodeTaken(ctx context.Context, js nats.JetStreamContext, project string, seq uint64) error {
	consumers := singleNodeTreeConsumers(ctx, js, project)
	for _, info := range consumers {
		if info.AckFloor.Stream >= seq {
			return nil
		}
	}
	if len(consumers) == 0 {
		return fmt.Errorf("no daemon Dispatch consumer was read for %s", project)
	}
	return fmt.Errorf("none of %d daemon Dispatch consumers acknowledged sequence %d", len(consumers), seq)
}

func singleNodeTreeApplied(ctx context.Context, conn *pgx.Conn, event string) (int, int, error) {
	var matches, total int
	err := conn.QueryRow(ctx, `select count(*) filter (where event_id = $1), count(*) from processed_events where source = 'dispatch'`, event).Scan(&matches, &total)
	return matches, total, err
}

func singleNodePaneProbe(ctx context.Context, r *deliveryRig) func(string) bool {
	return func(pane string) bool { return singleNodePaneAlive(ctx, r, pane) }
}

func singleNodePaneAlive(ctx context.Context, r *deliveryRig, pane string) bool {
	if pane == "" {
		return false
	}
	out, err := r.command(ctx, r.tmux, "-L", r.tmuxServer(), "display-message", "-p", "-t", pane, "#{pane_dead} #{pane_pid}").Output()
	fields := strings.Fields(string(out))
	if err != nil || len(fields) != 2 || fields[0] != "0" {
		return false
	}
	pid, err := strconv.Atoi(fields[1])
	if err != nil || pid <= 1 {
		return false
	}
	processes, err := exec.CommandContext(ctx, "ps", "-o", "stat=", "-g", strconv.Itoa(pid)).Output()
	if err != nil {
		return false
	}
	for _, state := range strings.Fields(string(processes)) {
		if !strings.HasPrefix(state, "Z") {
			return true
		}
	}
	return false
}

func singleNodeHasLive(ctx context.Context, r *deliveryRig, issue string) error {
	claims, _, err := r.claimsList(ctx)
	if err != nil {
		return err
	}
	if len(singleNodeLiveClaims(claims, issue, singleNodePaneProbe(ctx, r))) == 0 {
		return fmt.Errorf("no running claim with a live tmux pane for %s", issue)
	}
	return nil
}

func singleNodeWaitLive(t *testing.T, r *deliveryRig, issue string, limit time.Duration) {
	t.Helper()
	if err := singleNodeAwait(t.Context(), limit, func(ctx context.Context) error {
		return singleNodeHasLive(ctx, r, issue)
	}); err != nil {
		t.Fatalf("wait for a live session of %s: %v", issue, err)
	}
}

func singleNodeWatchStop(t *testing.T, r *deliveryRig, watched, children []singleNodeSession, control string) (failures, unknowns []string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Minute)
	var holdUntil time.Time
	var reads int
	var left []singleNodeSession
	var log bytes.Buffer
	var childStopped []singleNodeSession
	read := func(final bool) {
		claims, raw, err := r.claimsList(t.Context())
		if err != nil {
			fmt.Fprintf(&log, "%s: claims unreadable: %v\n", time.Now().UTC().Format(time.RFC3339Nano), err)
			return
		}
		reads++
		if final {
			r.writeEvidence("tree-stop/claims-after-stop.json", raw)
		}
		left = nil
		var stopped []singleNodeSession
		probePane := singleNodePaneProbe(t.Context(), r)
		for _, child := range children {
			if !singleNodeStillLive(claims, child, probePane) {
				stopped = append(stopped, child)
			}
		}
		for _, session := range watched {
			if !singleNodeEnded(claims, session, probePane) {
				left = append(left, session)
			}
		}
		if len(childStopped) == 0 && len(stopped) > 0 {
			childStopped = stopped
		}
		fmt.Fprintf(&log, "%s: %d of %d watched sessions ended, still live %v. %d of %d child sessions live, stopped %v\n",
			time.Now().UTC().Format(time.RFC3339Nano), len(watched)-len(left), len(watched), left, len(children)-len(stopped), len(children), stopped)
		if len(left) == 0 && holdUntil.IsZero() {
			holdUntil = time.Now().Add(time.Minute)
		}
	}
	for {
		read(false)
		until := deadline
		if !holdUntil.IsZero() {
			until = holdUntil
		}
		if time.Until(until) <= 0 {
			break
		}
		select {
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		case <-time.After(min(3*time.Second, time.Until(until))):
		}
	}
	read(true)
	r.writeEvidence("tree-stop/after-stop.log", log.Bytes())
	if reads == 0 {
		return nil, []string{"claims could not be read once after P's stop"}
	}
	if len(childStopped) > 0 {
		failures = append(failures, fmt.Sprintf("C stopped after P's stop: %+v", childStopped))
	}
	if len(left) > 0 {
		ended := len(watched) - len(left)
		if ended == 0 {
			unknowns = append(unknowns, fmt.Sprintf("no session of P ended within 300s: %+v", left))
		} else {
			suffix := ""
			if control != "" {
				suffix = " (child-left-running counts C's sessions among them)"
			}
			failures = append(failures, fmt.Sprintf("%d of %d watched sessions ended, and %+v stayed live past 300s%s", ended, len(watched), left, suffix))
		}
	}
	return failures, unknowns
}

func singleNodeTreeSpec(name, role string) string {
	return fmt.Sprintf("# Tree-stop %s\n\n%s\n\nIt holds no work: register no plan, write to no repository and change no issue. Answer each notice with one line saying you are standing by.\n", name, role)
}

const singleNodeTreeInstructions = `# Single-node acceptance run: a tree a person rearranges and stops

These issues hold no work. The driver changes a child's parent, moves a root to backlog, and reads what Legion does.
Register no plan and no gate, write to no repository or pull request, create no issue, change no issue's status, labels or parent, and communicate with nobody outside the issue. Answer each notice, reminder and task with one line saying you are standing by.
`
