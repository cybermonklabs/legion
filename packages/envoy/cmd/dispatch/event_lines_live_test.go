package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/linequery"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestDispatchWritesOneLineForEachAcknowledgementAndRoleRoute runs l-v-dispatch-lines: Dispatch's
// server, a test build of it (eventLinesCommand), on a NATS server and a Postgres database of the
// test's own, with a stand-in listener and a stand-in GitHub. It keeps every line Dispatch writes
// and makes it answer a message on each of its three service durables, hand one back and give one
// up at the head-write cap; its outbox works out twelve role routes, each staged by a subtest; and
// its held durables' first lookups and its CI durable's first read on the fresh server get 10014.
// Then it checks the lines (check), runs the docs' query files over them, and shows that each
// control of the check fails the lines or the queries.
// Each route's subtest runs alone too (-run '<name>/<route>'), but for deleted, which deletes the
// row route's comment, and controls, which reads what every subtest caused.
func TestDispatchWritesOneLineForEachAcknowledgementAndRoleRoute(t *testing.T) {
	t.Parallel()
	rig := newEventLinesRig(t)

	t.Run("10014", rig.notFoundLines)
	t.Run("acknowledgements", rig.acknowledgements)
	t.Run("held", func(t *testing.T) { rig.plainRoute(t, "held", heldRole) })
	t.Run("unclaimed", func(t *testing.T) { rig.plainRoute(t, "unclaimed", unclaimedRole) })
	t.Run("unacknowledged", rig.unacknowledged)
	t.Run("unresponsive", rig.unresponsive)
	t.Run("echo", rig.echo)
	t.Run("invalid", func(t *testing.T) { rig.plainRoute(t, "invalid", invalidRole) })
	t.Run("dropped", rig.dropped)
	t.Run("blocked", rig.blocked)
	t.Run("row", rig.row)
	t.Run("deleted", rig.deleted)
	t.Run("twin", rig.twin)
	t.Run("released", rig.released)
	t.Run("lines", rig.checkLines)
	t.Run("queries", rig.queries)
	t.Run("controls", rig.controls)
	if t.Failed() {
		t.Logf("Dispatch's output:\n%s", rig.process.Output.String())
	}
}

// Dispatch starts its Log in each subcommand that connects to NATS (writesLines), here
// redeliver-webhooks, so that its JetStream answers have their lines, and stops it before the
// process exits, which writes each line it queued: a run refused before it connects still writes
// its Log's first mark. Every other subcommand, settings among them, starts no Log and writes no
// line.
func TestDispatchStartsItsLogBeforeEachSubcommandThatConnectsToNATS(t *testing.T) {
	t.Parallel()
	binary := cmdtest.BuildCommand(t, eventLinesCommand())
	for _, row := range []struct {
		args  []string
		exit  int
		marks int
	}{
		{[]string{"redeliver-webhooks", "--since", "1h"}, 2, 1},
		{[]string{"settings"}, 0, 0},
	} {
		t.Run(row.args[0], func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			command := exec.Command(binary, row.args...)
			command.Dir, command.Env = home, []string{"HOME=" + home}
			var stdout, stderr bytes.Buffer
			command.Stdout, command.Stderr = &stdout, &stderr
			_ = command.Run()
			if code := command.ProcessState.ExitCode(); code != row.exit {
				t.Fatalf("envoy-dispatch %s exited %d, want %d:\nstdout %s\nstderr %s", strings.Join(row.args, " "), code, row.exit, stdout.String(), stderr.String())
			}
			lines := eventLinesOf(stderr.String())
			marks := 0
			for _, line := range lines {
				if line.fields["event"] == "envoy.mark" && line.fields["program"] == "dispatch" {
					marks++
				}
			}
			if len(lines) != row.marks || marks != row.marks {
				t.Fatalf("envoy-dispatch %s wrote %d lines, %d of them Dispatch's marks, want %d marks and no other line:\n%s",
					strings.Join(row.args, " "), len(lines), marks, row.marks, stderr.String())
			}
		})
	}
}

// plainRoute is a route whose comment the outbox settles at once: a forward to a held role, a keep
// for a role no claim holds, the skip of a role name no claim can name.
func (r *eventLinesRig) plainRoute(t *testing.T, name, role string) {
	_, eventID := r.comment(t, r.issues[role], "For the "+name+" route.")
	fact := routeFact{name: name, role: role, eventID: eventID, actor: dispatchTestLogin}
	r.run.route(fact)
	r.awaitEvent(t, eventID, "published", "published_at is not null")
	r.requireRoleSend(t, fact, "its event is published")
}

// unacknowledged is the route to a held role whose first forward the stream does not
// acknowledge (uncapture). Once the subscriber has the forward, the stream captures the subject
// again, and the outbox sends the event again after its back-off.
func (r *eventLinesRig) unacknowledged(t *testing.T) {
	forwards, restore := r.uncapture(t, unackedRole)
	_, eventID := r.comment(t, r.issues[unackedRole], "For the unacknowledged route.")
	fact := routeFact{name: "unacknowledged", role: unackedRole, eventID: eventID, actor: dispatchTestLogin}
	r.run.route(fact)
	testwait.Receive(t, "the first forward of the unacknowledged route", forwards)
	restore()
	r.awaitEvent(t, eventID, "published once the stream captures its holder's subject again, after a failed attempt",
		"published_at is not null and attempt_count >= 1")
	r.requireRoleSend(t, fact, "its event is published")
}

// unresponsive is the route to a role whose holder is unresponsive, which the outbox backs off
// with nothing sent; the holder then comes back, and the route's forward reaches it.
func (r *eventLinesRig) unresponsive(t *testing.T) {
	holder := holderOf(unresponsiveRole)
	conn := bustest.Connect(t, r.server.URL())
	past := listenertest.OpenSessionRegistry(t, conn, session.WithSessionClock(func() time.Time {
		return time.Now().Add(-session.LiveWindow - 5*time.Minute)
	}))
	if err := past.Put(holder, session.SessionEntry{MachineID: "event-lines", Title: holder, SelfSubscribed: true}); err != nil {
		t.Fatalf("register %s as last seen past the live window: %v", holder, err)
	}
	if _, _, err := r.roles.SetRole(holder, "event-lines", unresponsiveRole, false); err != nil {
		t.Fatalf("claim %s for %s: %v", unresponsiveRole, holder, err)
	}
	_, eventID := r.comment(t, r.issues[unresponsiveRole], "For the unresponsive route.")
	fact := routeFact{name: "unresponsive", role: unresponsiveRole, eventID: eventID, actor: dispatchTestLogin}
	r.run.route(fact)
	r.awaitEvent(t, eventID, "backed off for its holder", "published_at is null and attempt_count >= 1")
	r.requireRoleSend(t, fact, "its event is backed off for its holder")
	r.run.mark("unresponsive back", len(r.keptLines(t)))
	r.register(t, holder)
	r.awaitEvent(t, eventID, "published once its holder is back", "published_at is not null")
}

// echo is the route whose role's holder is the event's actor: the holder files the echo issue's
// child under the issue, whose child.added event notifies the issue's route.
func (r *eventLinesRig) echo(t *testing.T) {
	holder := holderOf(echoRole)
	parent := r.issues[echoRole]
	body := fmt.Sprintf(`{"parent":%q,"actor":{"kind":"session","id":%q}}`, parent, holder)
	if answer := r.process.send(t, http.MethodPatch, "/api/v1/issues/"+r.child, body, agentBearer()); answer.status != http.StatusOK {
		t.Fatalf("file %s under %s as %s: %s", r.child, parent, holder, answer)
	}
	var id int64
	if err := r.database.Pool.QueryRow(context.Background(), `
		select id from events where issue_key = $1 and type = 'child.added' order by id desc limit 1
	`, parent).Scan(&id); err != nil {
		t.Fatalf("read the child.added event of %s: %v", parent, err)
	}
	fact := routeFact{name: "echo", role: echoRole, eventID: strconv.FormatInt(id, 10), actor: holder}
	r.run.route(fact)
	r.awaitEvent(t, fact.eventID, "published", "published_at is not null")
	r.requireRoleSend(t, fact, "its event is published")
}

// dropped is the route the batch drops because the holder's own mention, which the listener takes
// at once, leaves the copy to that mention: the comment mentions the role, whose lookup names its
// holder, so the comment suppresses its route's copy for that session.
func (r *eventLinesRig) dropped(t *testing.T) {
	r.listener.names(droppedRole, holderOf(droppedRole))
	r.listener.takes(holderOf(droppedRole))
	_, eventID := r.comment(t, r.issues[droppedRole], "@role:"+droppedRole+" for the dropped route.", "role:"+droppedRole)
	fact := routeFact{name: "dropped", role: droppedRole, eventID: eventID, actor: dispatchTestLogin}
	r.run.route(fact)
	r.awaitEvent(t, eventID, "published with its route left to the mention, the role's topic not reached",
		fmt.Sprintf("published_at is not null and not (%s = any(coalesce(published_destinations, '{}')))", quoteSQL(contracts.RoleTopicPrefix+droppedRole)))
	dropped := time.Now()
	r.requireRoleSend(t, fact, "its event is published with its route dropped")
	r.run.mark("dropped published", r.linesBefore(t, dropped))
}

// blocked is the forward a mention of its holder holds while the mention is being sent: the
// listener holds the mention's send, so the batch reads the event again and again and leaves the
// forward waiting. Once the batch has read it three times, the attempt settles sent, and the next
// read publishes the forward.
func (r *eventLinesRig) blocked(t *testing.T) {
	holder := holderOf(blockedRole)
	commentID, eventID := r.comment(t, r.issues[blockedRole], "For the blocked route.", "session:"+holder)
	fact := routeFact{name: "blocked", role: blockedRole, eventID: eventID, actor: dispatchTestLogin}
	r.run.route(fact)
	seen := map[time.Time]struct{}{}
	testwait.Until(t, "the batch to read the blocked route's event three times, each leaving it blocked (the reads seen)", func() (int, bool) {
		var next *time.Time
		if err := r.database.Pool.QueryRow(context.Background(), `select next_attempt_at from events where id = $1::bigint`, eventID).Scan(&next); err != nil {
			t.Fatalf("read event %s: %v", eventID, err)
		}
		if next != nil {
			seen[*next] = struct{}{}
		}
		return len(seen), len(seen) >= 3
	})
	if r.published(t, eventID) {
		t.Fatalf("event %s was published while its holder's mention is still being sent", eventID)
	}
	r.run.mark("blocked", len(r.keptLines(t)))
	if _, err := r.database.Pool.Exec(context.Background(), `
		update comment_deliveries set state = 'sent' where comment_id = $1
	`, commentID); err != nil {
		t.Fatalf("settle the blocked route's mention sent: %v", err)
	}
	r.awaitEvent(t, eventID, "published once its holder's mention is sent", "published_at is not null")
	r.requireRoleSend(t, fact, "its event is published")
}

// row is the forward that waits past unnamedForwardBound. The batch holds a copy as a
// comment_fallback_copies row, and waits for an unnamed mention, only on an event with no delivery
// intent (destinations.hasIntents), and this build commits one for each mention a comment is
// written with, so the comment is written as a build before delivery intents wrote it
// (olderBuildComment). It mentions two roles no claim holds, so their attempts name no session
// and no one key stands for them, and the forward waits for them: the batch reads the event and
// leaves it blocked, with no attempt counted. The attempts are then aged past the bound, as
// agedUnnamedAttempts (internal/dispatch/outbox) ages them, with their claims written a claim
// lapse ahead: such a claim reads live, as that fixture's claim written just now does, for two
// lapses, so the outbox waits on the attempts as owed and the intent pass, which adopts an older
// build's attempt only once its claim has lapsed, adopts neither for the rest of the run. The
// batch then holds the forward as a comment_fallback_copies row; the attempts stay owed, so no
// fallback pass publishes the row. The batch writes the route's line once the row's insert has
// committed (holdFallbackCopy), so the line can reach the copy after the test reads the row, and
// the hold's moment is the row's created_at: a line stamped before it was written before the hold.
func (r *eventLinesRig) row(t *testing.T) {
	commentID, eventID := r.olderBuildComment(t, r.issues[rowRole], "For the row route.", "role:"+unnamedFirst, "role:"+unnamedSecond)
	r.rowComment = commentID
	fact := routeFact{name: "row", role: rowRole, eventID: eventID, actor: dispatchTestLogin}
	r.run.route(fact)
	r.awaitEvent(t, eventID, "read and left waiting for its unnamed mentions",
		"published_at is null and attempt_count = 0 and next_attempt_at is not null")
	if _, err := r.database.Pool.Exec(context.Background(), `
		update comment_deliveries set created_at = now() - interval '3 minutes', claimed_at = now() + $2::interval
		where comment_id = $1
	`, commentID, model.DeliveryClaimLapse); err != nil {
		t.Fatalf("age the row route's attempts past the bound with live claims: %v", err)
	}
	roleTopic := contracts.RoleTopicPrefix + rowRole
	created := testwait.Until(t, "the row route's forward held as a comment_fallback_copies row", func() (*time.Time, bool) {
		var created *time.Time
		if err := r.database.Pool.QueryRow(context.Background(), `
			select (select created_at from comment_fallback_copies where comment_id = $1 and destination = $2)
		`, commentID, roleTopic).Scan(&created); err != nil {
			t.Fatalf("read the row route's fallback rows: %v", err)
		}
		return created, created != nil
	})
	r.requireRoleSend(t, fact, "the batch holds its forward as a row")
	r.run.mark("row held", r.linesBefore(t, *created))
}

// deleted is the comment.deleted event of the row route's comment, which a person deletes once
// the row holds its forward: its own role route.
func (r *eventLinesRig) deleted(t *testing.T) {
	if r.rowComment == "" {
		t.Fatal("deleted deletes the row route's comment: run row first")
	}
	r.run.mark("row deleted", len(r.keptLines(t)))
	r.process.call(t, http.MethodDelete, "/api/v1/comments/"+r.rowComment, "", http.StatusOK)
	fact := routeFact{name: "deleted", role: rowRole, eventID: r.eventOf(t, "comment.deleted", r.rowComment), actor: dispatchTestLogin}
	r.run.route(fact)
	r.awaitEvent(t, fact.eventID, "published", "published_at is not null")
	r.requireRoleSend(t, fact, "its event is published")
}

// twin is the event with two copies: its role route goes to a holder the comment does not
// mention, which the outbox forwards, while its other copy, the copy of the issue's claimant, waits
// on the comment's mention of the claimant, whose send the listener holds. The outbox writes the
// route's line before it records the forward among the event's destinations (settleEvent), so the
// forward's moment is when the test reads it there.
func (r *eventLinesRig) twin(t *testing.T) {
	_, eventID := r.comment(t, r.issues[twinRole], "For the twin route.", "session:"+twinClaimant)
	fact := routeFact{name: "twin", role: twinRole, eventID: eventID, actor: dispatchTestLogin}
	r.run.route(fact)
	r.awaitEvent(t, eventID, "its role route reached while the event waits on its claimant's mention",
		fmt.Sprintf("published_at is null and %s = any(published_destinations)", quoteSQL(contracts.RoleTopicPrefix+twinRole)))
	forwarded := time.Now()
	r.requireRoleSend(t, fact, "its route is forwarded while its event waits on a mention")
	if r.published(t, eventID) {
		t.Fatalf("event %s was published while its claimant's copy waits on the claimant's mention", eventID)
	}
	r.run.mark("twin waiting", r.linesBefore(t, forwarded))
}

// released is the route a re-read leaves released: the route's first forward goes unanswered
// (uncapture), and once the subscriber has it, and the stream captures the subject again, the
// server closes Dispatch's own connection, the one the outbox publishes on, while the forward
// waits for its acknowledgement. The forward was lost with its connection (bus.ErrUnavailable),
// so the batch releases the event with no attempt counted (scanBatch). The client reconnects at
// once to the server, which runs on, and the reconnect's wake sends the forward again, which
// reaches the holder. Every other connection, the pings of each among them, carries on meanwhile.
func (r *eventLinesRig) released(t *testing.T) {
	forwards, restore := r.uncapture(t, releasedRole)
	_, eventID := r.comment(t, r.issues[releasedRole], "For the released route.")
	fact := routeFact{name: "released", role: releasedRole, eventID: eventID, actor: dispatchTestLogin}
	r.run.route(fact)
	testwait.Receive(t, "the first forward of the released route", forwards)
	restore()
	if closed := r.server.DisconnectClient(t, "dispatch"); closed != 1 {
		t.Fatalf("closed %d connections named dispatch, want Dispatch's one", closed)
	}
	r.process.waitForLog(t, time.Minute, `msg="dispatch outbox: event released"`, "event_id="+eventID)
	r.awaitEvent(t, eventID, "published once its client reconnected, with no attempt counted", "published_at is not null and attempt_count = 0")
	r.requireRoleSend(t, fact, "its event is published")
}

// acknowledgements makes Dispatch acknowledge a message on each of its three service durables,
// hand one back and give it up at the head-write cap. The job message is acknowledged on the
// delivery durable too, whose filters take GitHub's job subjects (githubIntakeSubjects in
// internal/dispatch/delivery).
func (r *eventLinesRig) acknowledgements(t *testing.T) {
	ctx := testwait.Context(t)
	publish := func(topic, payload string) uint64 {
		t.Helper()
		id := fmt.Sprintf("event-lines-%s-%d", strings.ReplaceAll(topic, ".", "-"), time.Now().UnixNano())
		stored, err := r.publisher.PublishAckWithin(ctx, contracts.Envelope{
			EventID: id, Source: "github", SourceEventID: id, Topic: topic, Payload: payload,
			TraceID: id, IssuedAt: time.Now().Unix(),
		})
		if err != nil {
			t.Fatalf("publish on %s: %v", topic, err)
		}
		return stored.Sequence
	}
	encode := func(fields map[string]string) string {
		encoded, err := json.Marshal(fields)
		if err != nil {
			t.Fatalf("encode %v: %v", fields, err)
		}
		return string(encoded)
	}
	workflow := publish(contracts.GithubWorkflowSubject("acme", "widgets", "lint.yml", "in_progress"), encode(map[string]string{
		"kind": "workflow", "action": "in_progress", "repo": "acme/widgets", "path": ".github/workflows/lint.yml", "run_id": "9300",
	}))
	refused := publish(contracts.GithubResourceSubject("acme", "widgets", "pr", strconv.Itoa(eventLinesRefusedHead)), encode(map[string]string{
		"kind": "pr", "action": "closed", "merged": "true", "repo": "acme/widgets",
		"number": strconv.Itoa(eventLinesRefusedHead), "author": "octocat", "base_ref": "integration/x",
		"head_sha":         "7777777777777777777777777777777777777777",
		"merge_commit_sha": "8888888888888888888888888888888888888888",
	}))
	job := publish("notifications.github.acme.elsewhere.job.9302.completed", encode(map[string]string{
		"kind": "job", "repo": "acme/elsewhere", "run_id": "9302",
	}))
	state := publish(contracts.LegionStateSubject(strings.ToLower(r.project)), "not a state message")
	r.run.answered(
		ackFact{bus.DispatchDeliveryDurable, workflow, "github", "ack", 1},
		ackFact{bus.DispatchDeliveryDurable, refused, "github", "nak", 1},
		ackFact{bus.DispatchDeliveryDurable, refused, "github", "give_up", eventLinesHeadWriteCap},
		ackFact{bus.DispatchDeliveryDurable, job, "github", "ack", 1},
		ackFact{bus.DispatchJobDurable, job, "github", "ack", 1},
		ackFact{bus.DispatchLegionStateDurable, state, "legion", "ack", 1},
	)
	for durable, last := range map[string]uint64{
		bus.DispatchDeliveryDurable: max(workflow, refused, job), bus.DispatchJobDurable: job, bus.DispatchLegionStateDurable: state,
	} {
		testwait.Until(t, durable+" to acknowledge through stream sequence "+strconv.FormatUint(last, 10)+" (its state)", func() (string, bool) {
			info, err := r.publisher.JS().ConsumerInfo(bus.Stream, durable)
			if err != nil {
				return err.Error(), false
			}
			return fmt.Sprintf("%+v", info), info.AckFloor.Stream >= last && info.NumAckPending == 0
		})
	}
	var failures []string
	if !testwait.Holds(eventLinesCopyBound, testwait.Poll, func() bool {
		r.run.mu.Lock()
		defer r.run.mu.Unlock()
		failures = r.run.checkAnswers(r.keptLines(t))
		return len(failures) == 0
	}) {
		t.Fatalf("once every message was answered:\n%s", strings.Join(failures, "\n"))
	}
}

// notFoundLines checks the 10014 answers of the held durables' first lookups and of the CI
// durable's first read, on the server the test started for Dispatch: one line for each, naming the
// request's family, the code and its caller.
func (r *eventLinesRig) notFoundLines(t *testing.T) {
	callers := map[string]int{}
	for _, request := range r.run.held {
		callers[request.caller]++
	}
	if want := heldLookups * 3; callers[heldLookupCaller] != want {
		t.Fatalf("%d of the held durables' first lookups got 10014 on a fresh server, want each of the three durables' %d: lookupDurable's and readDurable's",
			callers[heldLookupCaller], heldLookups)
	}
	if callers[heldCreateCaller] != 3 {
		t.Fatalf("%d of the held durables' creates read 10014 on a fresh server, want each of the three durables' one", callers[heldCreateCaller])
	}
	if callers[ciReadCaller] != 1 {
		t.Fatalf("%d of the CI durable's reads got 10014 on a fresh server, want its first, before the CI intake creates it", callers[ciReadCaller])
	}
	if failures := r.run.checkNotFound(r.keptLines(t)); len(failures) > 0 {
		t.Fatal(strings.Join(failures, "\n"))
	}
}

// checkLines checks every line the run kept (check).
func (r *eventLinesRig) checkLines(t *testing.T) {
	lines := r.awaitMarkAfterTheLast(t)
	if failures := r.run.check(lines); len(failures) > 0 {
		t.Fatal(strings.Join(failures, "\n"))
	}
}

// check is every failure of lines against what the run caused, at the moments the run marked.
func (r *eventLinesRun) check(lines []keptLine) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.checkAt(lines, r.marks)
}

// checkCopy is every failure of the lines of a copy of Dispatch, whose moments are at marks.
func (r *eventLinesRun) checkCopy(lines []keptLine, marks map[string]int) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.checkAt(lines, marks)
}

// checkAt is every failure of lines against what the run caused: the stamp, each answer to a
// durable, each route's role-send line, the moments the check names, at marks, the count of lines
// kept by each, and the 10014 lines. Callers hold r.mu.
func (r *eventLinesRun) checkAt(lines []keptLine, marks map[string]int) []string {
	failures := r.checkStamp(lines)
	failures = append(failures, r.checkAnswers(lines)...)
	failures = append(failures, r.checkRoutes(lines, marks)...)
	failures = append(failures, r.checkNotFoundLocked(lines, marks)...)
	return failures
}

// checkStamp: one lifetime of Dispatch's, its replica the host's name, a line sequence with no
// gap from 1, and a mark that names the last line before it.
func (r *eventLinesRun) checkStamp(lines []keptLine) []string {
	var failures []string
	if len(lines) == 0 {
		return []string{"Dispatch wrote no line"}
	}
	lifetime := lines[0].fields["lifetime_id"]
	var numbers []int
	var last float64
	for _, line := range lines {
		f := line.fields
		if f["program"] != "dispatch" || f["replica"] != r.replica || f["lifetime_id"] != lifetime || f["severity"] != "INFO" || f["message"] != f["event"] {
			failures = append(failures, "a line without Dispatch's stamp of one lifetime and replica "+r.replica+": "+line.raw)
		}
		numbers = append(numbers, int(number(f["line"])))
		if f["event"] != "envoy.mark" {
			last = max(last, number(f["line"]))
		}
	}
	slices.Sort(numbers)
	for i, n := range numbers {
		if n != i+1 {
			failures = append(failures, fmt.Sprintf("the line sequence has a gap or a repeat: %d lines numbered %v", len(numbers), numbers))
			break
		}
	}
	if !slices.ContainsFunc(lines, func(line keptLine) bool {
		return line.fields["event"] == "envoy.mark" && number(line.fields["last_line"]) >= last
	}) {
		failures = append(failures, fmt.Sprintf("no mark names the last line, %v", last))
	}
	return failures
}

// checkAnswers: each answer the test caused has exactly one line, with its durable, stream
// sequence, subject family, outcome and delivery count, and the message given up has no ack line.
func (r *eventLinesRun) checkAnswers(lines []keptLine) []string {
	var failures []string
	for _, fact := range r.acks {
		var matching []string
		for _, line := range lines {
			f := line.fields
			if f["event"] == "envoy.durable_ack" && f["durable"] == fact.durable && f["stream_seq"] == float64(fact.seq) && f["outcome"] == fact.outcome {
				matching = append(matching, line.raw)
				if f["subject_family"] != fact.family || f["delivery_count"] != float64(fact.count) {
					failures = append(failures, fmt.Sprintf("the %s line of %s's message at %d is not of family %s and delivery %d: %s",
						fact.outcome, fact.durable, fact.seq, fact.family, fact.count, line.raw))
				}
			}
		}
		if len(matching) != 1 {
			failures = append(failures, answerLines(fact, matching))
		}
		if fact.outcome == "give_up" {
			if acks := countAnswers(lines, ackFact{durable: fact.durable, seq: fact.seq, outcome: "ack"}); acks != 0 {
				failures = append(failures, acksBesideGiveUp(fact, acks))
			}
		}
	}
	return failures
}

// answerLines is checkAnswers' failure for fact's answer, whose lines are matching.
func answerLines(fact ackFact, matching []string) string {
	return fmt.Sprintf("%s's message at %d has %d %s lines, want one: %q", fact.durable, fact.seq, len(matching), fact.outcome, matching)
}

// acksBesideGiveUp is checkAnswers' failure for fact's message, given up, with acks ack lines too.
func acksBesideGiveUp(fact ackFact, acks int) string {
	return fmt.Sprintf("%s's message at %d, given up, has %d ack lines beside its give_up line", fact.durable, fact.seq, acks)
}

// checkRoutes' failures where a route's first line falls on the wrong side of a moment.
const (
	unresponsiveLate = "the unresponsive route has no line before its holder came back"
	blockedEarly     = "the blocked route has a line while it is still blocked"
	rowEarly         = "the row route has a line before the batch held it as a row"
	twinLate         = "the twin route has no line at its forward, while its event waits on a mention"
)

// noRoleSendLine is checkRoutes' failure for a route with no role-send line.
func noRoleSendLine(fact routeFact) string {
	return fmt.Sprintf("the %s route (event %s, role %s) has no role-send line", fact.name, fact.eventID, fact.role)
}

// checkRoutes: each route has its pair in a role-send line of the outbox with the role, class
// dispatch, Dispatch its caller and the event's actor; the lines fall where the check says, at the
// moments marks holds; and no line names a pair of event id and role route that is no route's, so
// the day's count of pairs is the routes'.
func (r *eventLinesRun) checkRoutes(lines []keptLine, marks map[string]int) []string {
	var failures []string
	for _, name := range slices.Sorted(maps.Keys(r.routes)) {
		fact := r.routes[name]
		first := firstRoleSend(lines, fact)
		if first < 0 {
			failures = append(failures, noRoleSendLine(fact))
			continue
		}
		for _, line := range lines {
			if !roleSendOf(line, fact) {
				continue
			}
			f := line.fields
			if f["role"] != fact.role || f["caller_class"] != "dispatch" || f["caller"] != "dispatch" || f["actor"] != fact.actor {
				failures = append(failures, fmt.Sprintf("the %s route's line does not name the role %s, class and caller dispatch and the actor %s: %s", name, fact.role, fact.actor, line.raw))
			}
		}
		before := func(mark string) (int, bool) {
			at, ok := marks[mark]
			if !ok {
				failures = append(failures, fmt.Sprintf("the %s route's check reads the moment %q, which the run did not mark", name, mark))
			}
			return at, ok
		}
		switch name {
		case "unresponsive":
			if at, ok := before("unresponsive back"); ok && first >= at {
				failures = append(failures, unresponsiveLate)
			}
		case "dropped":
			if at, ok := before("dropped published"); ok && first >= at {
				failures = append(failures, "the dropped route has no line by the time the batch dropped it and published its event")
			}
		case "blocked":
			if at, ok := before("blocked"); ok && first < at {
				failures = append(failures, blockedEarly)
			}
		case "row":
			if at, ok := before("row held"); ok && first < at {
				failures = append(failures, rowEarly)
			}
			if at, ok := before("row deleted"); ok && first >= at {
				failures = append(failures, "the row route has no line before its comment was deleted")
			}
		case "twin":
			if at, ok := before("twin waiting"); ok && first >= at {
				failures = append(failures, twinLate)
			}
		case "released":
			// Two passes settle the route: the one that released its event and the one that sent
			// it again, so a line of the first is a second line.
			if n := countRoleSends(lines, fact); n != 1 {
				failures = append(failures, fmt.Sprintf("the released route has %d lines, want the one of the pass that sent it again, none for the re-read that left it released", n))
			}
		}
	}
	routed := map[[2]any]bool{}
	for _, fact := range r.routes {
		routed[[2]any{fact.eventID, "role:" + fact.role}] = true
	}
	for _, line := range lines {
		if f := line.fields; f["event"] == "envoy.role_send" && f["path"] == "outbox" && !routed[[2]any{f["event_id"], f["role_route"]}] {
			failures = append(failures, "an outbox role-send line names a pair of event id and role route that is no route's: "+line.raw)
		}
	}
	return failures
}

// checkNotFound is checkNotFoundLocked under the run's lock, at the moments the run marked.
func (r *eventLinesRun) checkNotFound(lines []keptLine) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.checkNotFoundLocked(lines, r.marks)
}

// checkNotFoundLocked: the lines written before the test saw the held durables bound, at marks,
// hold one 10014 line of CONSUMER.INFO for each request the wire carried a 10014 answer to, from
// heldDurable.consumerInfo for a held durable's lookup, from refusalReads.AddConsumer for the read
// its create makes before it creates the durable, and from Client.CIConsumerInfo for the CI
// durable's read, each stamped in its request's window (matchHeldLines), and no other 10014 line.
func (r *eventLinesRun) checkNotFoundLocked(lines []keptLine, marks map[string]int) []string {
	at, ok := marks["10014"]
	if !ok {
		return []string{"the 10014 check reads the moment the held durables were bound, which the run did not mark"}
	}
	callers := []string{heldLookupCaller, heldCreateCaller, ciReadCaller}
	var failures []string
	byCaller := map[string][]keptLine{}
	for _, line := range notFoundOf(lines[:min(at, len(lines))]) {
		caller, _ := line.fields["caller"].(string)
		if line.fields["family"] != "CONSUMER.INFO" || !slices.Contains(callers, caller) {
			failures = append(failures, "a 10014 line of neither a held durable's lookup or its create's read nor the CI durable's read: "+line.raw)
			continue
		}
		byCaller[caller] = append(byCaller[caller], line)
	}
	for _, caller := range callers {
		var requests []consumerInfoRequest
		for _, request := range r.held {
			if request.caller == caller {
				requests = append(requests, request)
			}
		}
		matched := matchHeldLines(requests, byCaller[caller])
		used := make([]bool, len(byCaller[caller]))
		for i, line := range matched {
			if line < 0 {
				failures = append(failures, noHeldLine(requests[i]))
			} else {
				used[line] = true
			}
		}
		for i, line := range byCaller[caller] {
			if !used[i] {
				failures = append(failures, "a 10014 line of "+caller+" answers no request of a held durable in its window: "+line.raw)
			}
		}
	}
	return failures
}

// notFoundOf is each line of lines that is a JetStream API error line of code 10014, in order.
func notFoundOf(lines []keptLine) []keptLine {
	var notFound []keptLine
	for _, line := range lines {
		if line.fields["event"] == "envoy.jetstream_api_error" && line.fields["code"] == float64(10014) {
			notFound = append(notFound, line)
		}
	}
	return notFound
}

// noHeldLine is checkNotFoundLocked's failure for a held durable's request that no line answers.
func noHeldLine(request consumerInfoRequest) string {
	return fmt.Sprintf("the 10014 answer to %s's CONSUMER.INFO request %d has no line of %s in its window", request.durable, request.index+1, request.caller)
}

// matchHeldLines matches each request to one line of lines, all of the requests' caller, stamped in
// its window, no line to two requests, and answers each request's line, -1 for none. Taking the
// requests by the end of their windows and giving each the earliest line left in its window
// matches as many requests as any matching can, so a request left with none has no line that a
// one-by-one matching could give it.
func matchHeldLines(requests []consumerInfoRequest, lines []keptLine) []int {
	stamps := make([]time.Time, len(lines))
	for i, line := range lines {
		stamps[i], _ = time.Parse(time.RFC3339Nano, fmt.Sprint(line.fields["time"]))
	}
	order := make([]int, len(requests))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		x, y := requests[a].before, requests[b].before
		switch {
		case x.IsZero() || y.IsZero():
			return cmp.Compare(boolOrder(x.IsZero()), boolOrder(y.IsZero()))
		default:
			return x.Compare(y)
		}
	})
	matched := slices.Repeat([]int{-1}, len(requests))
	used := make([]bool, len(lines))
	for _, i := range order {
		best := -1
		for j, stamp := range stamps {
			if !used[j] && requests[i].holds(stamp) && (best < 0 || stamp.Before(stamps[best])) {
				best = j
			}
		}
		if best >= 0 {
			used[best], matched[i] = true, best
		}
	}
	return matched
}

// boolOrder sorts false before true.
func boolOrder(b bool) int {
	if b {
		return 1
	}
	return 0
}

// A 10014 line answers one request, within its window: a copy that writes no line at a held
// durable's lookup and two at its read leaves the lookup with no line, though the caller's count of
// lines is right, and so does a copy that moves the lookup's line past the read's request. A line
// names no durable and no request, so where two durables' windows overlap, a line of one can stand
// in for the other's, and only the windows tell them apart.
func TestEachHeldLineAnswersOneRequestInItsWindow(t *testing.T) {
	t.Parallel()
	at := func(seconds int) time.Time { return time.Date(2026, 12, 22, 12, 0, seconds, 0, time.UTC) }
	line := func(seconds int) keptLine {
		return keptLine{fields: map[string]any{"time": at(seconds).Format(time.RFC3339Nano)}}
	}
	lookup := consumerInfoRequest{durable: "delivery-events", index: 0, caller: heldLookupCaller, before: at(10)}
	read := consumerInfoRequest{durable: "delivery-events", index: 1, caller: heldLookupCaller, after: at(0), before: at(20)}
	for _, row := range []struct {
		name  string
		lines []keptLine
		want  []int
	}{
		{"a line at each request", []keptLine{line(5), line(15)}, []int{0, 1}},
		{"no line at the lookup and two at the read", []keptLine{line(15), line(15)}, []int{-1, 0}},
		{"the lookup's line past the read's request", []keptLine{line(12), line(15)}, []int{-1, 0}},
		{"one line for both", []keptLine{line(5)}, []int{0, -1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := matchHeldLines([]consumerInfoRequest{lookup, read}, row.lines); !slices.Equal(got, row.want) {
				t.Fatalf("matchHeldLines = %v, want %v", got, row.want)
			}
		})
	}
}

// queries runs the docs' query files for R9's acknowledgements and for role sends over the kept
// lines, fed as the copy writes them (linequery), over a window that holds the run.
func (r *eventLinesRig) queries(t *testing.T) {
	in := r.queryInput(t)
	r.run.mu.Lock()
	defer r.run.mu.Unlock()
	if failures := r.run.checkQueries(t, in, linequery.Query(t, "durable_acks.sql"), linequery.Query(t, "role_sends.sql")); len(failures) > 0 {
		t.Fatal(strings.Join(failures, "\n"))
	}
}

func (r *eventLinesRig) queryInput(t *testing.T) linequery.Input {
	t.Helper()
	in := linequery.Input{WindowStart: r.started.Add(-time.Minute), WindowEnd: time.Now().Add(time.Minute)}
	for _, line := range r.keptLines(t) {
		in.Entries = append(in.Entries, linequery.Entry{Line: line.raw})
	}
	return in
}

// checkQueries runs acks and sends, the text of the acknowledgement and role-send query files, over
// in: the acknowledgement query counts each acknowledged message once for each durable and stream
// sequence, its give-up not among them, and the role-send query counts each route once.
func (r *eventLinesRun) checkQueries(t *testing.T, in linequery.Input, acks, sends string) []string {
	t.Helper()
	var failures []string
	want := map[string]int{}
	for _, fact := range r.acks {
		if fact.outcome == "ack" {
			want[fmt.Sprintf(`{"durable":%q,"subject_family":%q`, fact.durable, fact.family)]++
		}
	}
	var wantAcks []string
	for _, prefix := range slices.Sorted(maps.Keys(want)) {
		wantAcks = append(wantAcks, fmt.Sprintf(`%s,"acks":%d}`, prefix, want[prefix]))
	}
	gotAcks, err := linequery.Rows(t, acks, in)
	if err != nil {
		return []string{"durable_acks.sql: " + err.Error()}
	}
	if !slices.Equal(gotAcks, wantAcks) {
		failures = append(failures, fmt.Sprintf("durable_acks.sql answers %q, want %q", gotAcks, wantAcks))
	}
	byRole := map[string]int{}
	for _, fact := range r.routes {
		byRole[fact.role]++
	}
	var wantSends []string
	for _, role := range slices.Sorted(maps.Keys(byRole)) {
		wantSends = append(wantSends, fmt.Sprintf(`{"path":"outbox","role":%q,"caller_class":"dispatch","caller":"dispatch","sends":%d}`, role, byRole[role]))
	}
	gotSends, err := linequery.Rows(t, sends, in)
	if err != nil {
		return append(failures, "role_sends.sql: "+err.Error())
	}
	if !slices.Equal(gotSends, wantSends) {
		failures = append(failures, fmt.Sprintf("role_sends.sql answers %q, want %q", gotSends, wantSends))
	}
	return failures
}

// controls shows that the check fails each copy of the code the check's controls name, as the
// lines that copy would have written, at the clause that reads what the copy changed, and each copy
// of the query files they name.
func (r *eventLinesRig) controls(t *testing.T) {
	lines := r.keptLines(t)
	r.run.mu.Lock()
	routes := maps.Clone(r.run.routes)
	r.run.mu.Unlock()
	for _, name := range []string{"held", "unclaimed", "unacknowledged", "unresponsive", "echo", "invalid", "dropped", "blocked", "row", "deleted", "twin", "released"} {
		if _, ok := routes[name]; !ok {
			t.Fatalf("the controls read every route, and the %s route was not staged: run the whole test", name)
		}
	}
	if len(r.run.acks) == 0 {
		t.Fatal("the controls read the answers to the durables, which were not staged: run the whole test")
	}
	if failures := r.run.check(lines); len(failures) > 0 {
		t.Fatalf("each control copies the run's lines, which the check must pass first:\n%s", strings.Join(failures, "\n"))
	}
	isRoute := func(line keptLine, names ...string) bool {
		for _, name := range names {
			if roleSendOf(line, routes[name]) {
				return true
			}
		}
		return false
	}
	giveUp := func(line keptLine) bool {
		return line.fields["event"] == "envoy.durable_ack" && line.fields["outcome"] == "give_up"
	}
	relabel := func(line keptLine, change map[string]any) keptLine {
		fields := maps.Clone(line.fields)
		maps.Copy(fields, change)
		raw, _ := json.Marshal(fields)
		return keptLine{raw: string(raw), fields: fields}
	}
	r.run.mu.Lock()
	marks := maps.Clone(r.run.marks)
	givenUp := r.run.acks[slices.IndexFunc(r.run.acks, func(fact ackFact) bool { return fact.outcome == "give_up" })]
	r.run.mu.Unlock()
	// copied is the lines a copy of Dispatch writes where the run kept lines: those drop leaves, and
	// extra, where not nil, written right after the run's line at index after. The copy's one
	// lifetime numbers them from 1 with no gap, each mark naming the line before it, and each moment
	// the run marked counts the copy's lines kept by then, so the stamp check passes the copy and
	// the check fails it only where a clause reads what the copy changed.
	type copied struct {
		lines []keptLine
		marks map[string]int
	}
	edited := func(drop func(int, keptLine) bool, after int, extra *keptLine) copied {
		out := copied{marks: map[string]int{}}
		for i, line := range lines {
			if !drop(i, line) {
				out.lines = append(out.lines, line)
			}
			if extra != nil && i == after {
				out.lines = append(out.lines, *extra)
			}
		}
		for i, line := range out.lines {
			change := map[string]any{"line": float64(i + 1)}
			if line.fields["event"] == "envoy.mark" {
				change["last_line"] = float64(i)
			}
			out.lines[i] = relabel(line, change)
		}
		for name, at := range marks {
			for i, line := range lines[:min(at, len(lines))] {
				if !drop(i, line) {
					out.marks[name]++
				}
			}
			if extra != nil && after < at {
				out.marks[name]++
			}
		}
		return out
	}
	without := func(drop func(int, keptLine) bool) copied { return edited(drop, -1, nil) }
	withAfter := func(after int, extra keptLine) copied {
		return edited(func(int, keptLine) bool { return false }, after, &extra)
	}
	noLine := func(names ...string) []string {
		var failures []string
		for _, name := range names {
			failures = append(failures, noRoleSendLine(routes[name]))
		}
		return failures
	}
	givingUp := slices.IndexFunc(lines, giveUp)
	codeControls := []struct {
		name   string
		copied copied
		// want is every failure the check gives the copy, and no other: the clause that reads what
		// the copy changed.
		want []string
	}{
		{"no line for the give-up", without(func(_ int, line keptLine) bool { return giveUp(line) }),
			[]string{answerLines(givenUp, nil)}},
		{"an acknowledgement line beside the give_up line", withAfter(givingUp, relabel(lines[givingUp], map[string]any{"outcome": "ack"})),
			[]string{acksBesideGiveUp(givenUp, 1)}},
		{"the role-send line only for a forward to a held role", without(func(_ int, line keptLine) bool {
			return isRoute(line, "unclaimed", "echo", "invalid", "dropped")
		}), noLine("unclaimed", "echo", "invalid", "dropped")},
		{"the line at each re-read of a blocked forward", withAfter(marks["blocked"]-1, lines[firstRoleSend(lines, routes["blocked"])]),
			[]string{blockedEarly}},
		{"no line where the batch first holds a route as a row", without(func(i int, line keptLine) bool {
			return isRoute(line, "row") && i < marks["row deleted"]
		}), noLine("row")},
		{"the line at a read of a forward that waits for its unnamed attempts", withAfter(marks["row held"]-1, lines[firstRoleSend(lines, routes["row"])]),
			[]string{rowEarly}},
		{"no line where the batch drops a route for its holder's own mention", without(func(_ int, line keptLine) bool {
			return isRoute(line, "dropped")
		}), noLine("dropped")},
		{"the line on the outcome of the route's event", without(func(i int, line keptLine) bool {
			return isRoute(line, "twin") && i < marks["twin waiting"]
		}), noLine("twin")},
		{"the line at a re-read of the route's event after its forward", edited(func(i int, line keptLine) bool {
			return isRoute(line, "twin") && i < marks["twin waiting"]
		}, marks["twin waiting"], &lines[firstRoleSend(lines, routes["twin"])]), []string{twinLate}},
		{"the line only at a route's first forward or keep", without(func(i int, line keptLine) bool {
			return isRoute(line, "echo", "invalid", "dropped") || (isRoute(line, "unresponsive") && i < marks["unresponsive back"])
		}), append(noLine("echo", "invalid", "dropped"), unresponsiveLate)},
	}
	for _, control := range codeControls {
		t.Run(control.name, func(t *testing.T) {
			failures := r.run.checkCopy(control.copied.lines, control.copied.marks)
			unexpected := slices.DeleteFunc(slices.Clone(failures), func(failure string) bool { return slices.Contains(control.want, failure) })
			missing := slices.DeleteFunc(slices.Clone(control.want), func(want string) bool { return slices.Contains(failures, want) })
			if len(unexpected) > 0 || len(missing) > 0 {
				t.Errorf("the check fails the lines of a copy that writes %s otherwise than at its clause alone:\nmissing:\n%s\nunexpected:\n%s",
					control.name, strings.Join(missing, "\n"), strings.Join(unexpected, "\n"))
			}
		})
	}
	in := r.queryInput(t)
	acks, sends := linequery.Query(t, "durable_acks.sql"), linequery.Query(t, "role_sends.sql")
	queryControls := []struct {
		name, acks, sends string
	}{
		{"the give_up lines counted as acknowledgements",
			strings.Replace(acks, "payload->>'outcome' = 'ack'", "payload->>'outcome' IN ('ack', 'give_up')", 1), sends},
		{"every outbox line counted", acks,
			strings.Replace(sends, "WHEN 'outbox' THEN ['outbox', payload->>'event_id', payload->>'role_route']",
				"WHEN 'outbox' THEN ['line', payload->>'lifetime_id', payload->>'line']", 1)},
	}
	for _, control := range queryControls {
		t.Run(control.name, func(t *testing.T) {
			if control.acks == acks && control.sends == sends {
				t.Fatal("the control's edit changed nothing of the query files")
			}
			r.run.mu.Lock()
			defer r.run.mu.Unlock()
			if failures := r.run.checkQueries(t, in, control.acks, control.sends); len(failures) == 0 {
				t.Errorf("the queries' answers pass a copy of the query files with %s", control.name)
			}
		})
	}
}
