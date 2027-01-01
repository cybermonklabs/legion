package main

import (
	"bytes"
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

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/subjectnames/subjectnamestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/roleresolution"
	"github.com/cybermonklabs/legion/packages/envoy/roleresolution/roleresolutiontest"
	"github.com/cybermonklabs/legion/packages/envoy/sessiontiming"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

// TestDispatchWritesOneLineForEachAcknowledgementAndRoleRoute runs l-v-dispatch-lines: Dispatch's
// server, a test build of it (eventLinesCommand), on a NATS server and a Postgres database of the
// test's own, with a stand-in listener and a stand-in GitHub. It keeps every line Dispatch writes
// and makes it answer a message on each of its two service durables, hand one back until the
// head-write cap, where it keeps it for reconcile, and give another up at its first delivery; its
// outbox works out the six of the eleven role routes it settles with no back-off or read again, each staged by a
// subtest; and its held durables' first lookups, its CI notification lane's first read on the fresh
// server and its github_rate pass's first read of ClickHouse's durable get 10014, and each read of
// its CI copy and receipt lanes, of the durable and of the stream itself, gets 10059, the server
// holding neither stream. Then it checks the lines (check), runs the docs' query files over them, and shows that each control of the check
// fails the lines or the queries (finish).
// The tests after it stage the other five routes, those the outbox backs off or reads again, each
// test on a Dispatch of its own that does not wait for the ClickHouse read, so that each test's
// waits end well inside a short test's deadline.
// Each route's subtest runs alone too (-run '<name>/<route>'); the controls are those of what the
// subtests that ran recorded.
func TestDispatchWritesOneLineForEachAcknowledgementAndRoleRoute(t *testing.T) {
	t.Parallel()
	rig := newEventLinesRig(t, true)

	t.Run("10014", rig.notFoundLines)
	t.Run("acknowledgements", rig.acknowledgements)
	t.Run("held", func(t *testing.T) { rig.plainRoute(t, "held", heldRole) })
	t.Run("unclaimed", func(t *testing.T) { rig.plainRoute(t, "unclaimed", unclaimedRole) })
	t.Run("echo", rig.echo)
	t.Run("invalid", func(t *testing.T) { rig.plainRoute(t, "invalid", invalidRole) })
	t.Run("skipped", rig.skipped)
	t.Run("kept", rig.kept)
	rig.finish(t)
}

// TestDispatchWritesOneLineForEachRouteHeldBackByItsHolderOrItsConnection runs two routes of
// l-v-dispatch-lines, as TestDispatchWritesOneLineForEachAcknowledgementAndRoleRoute runs the
// others: the unresponsive route, backed off until its holder comes back, and the released route,
// whose forward was lost with its connection.
func TestDispatchWritesOneLineForEachRouteHeldBackByItsHolderOrItsConnection(t *testing.T) {
	t.Parallel()
	rig := newEventLinesRig(t, false)

	t.Run("unresponsive", rig.unresponsive)
	t.Run("released", rig.released)
	rig.finish(t)
}

// TestDispatchWritesOneLineForTheRouteSentAgainAfterAnUnacknowledgedForward runs the unacknowledged
// route of l-v-dispatch-lines, as TestDispatchWritesOneLineForEachAcknowledgementAndRoleRoute runs
// the others: its forward, sent again once its holder's subject is captured again.
func TestDispatchWritesOneLineForTheRouteSentAgainAfterAnUnacknowledgedForward(t *testing.T) {
	t.Parallel()
	rig := newEventLinesRig(t, false)

	t.Run("unacknowledged", rig.unacknowledged)
	rig.finish(t)
}

// TestDispatchWritesOneLineForTheRouteReadAgainAfterItsForwardWhileItsTwinWaits runs the twin route
// of l-v-dispatch-lines, as TestDispatchWritesOneLineForEachAcknowledgementAndRoleRoute runs the
// others: its event, read again after its forward while its other copy waits on a mention.
func TestDispatchWritesOneLineForTheRouteReadAgainAfterItsForwardWhileItsTwinWaits(t *testing.T) {
	t.Parallel()
	rig := newEventLinesRig(t, false)

	t.Run("twin", rig.twin)
	rig.finish(t)
}

// TestDispatchWritesOneLineForTheRouteHeldBehindItsHoldersMention runs the behind route of
// l-v-dispatch-lines, as TestDispatchWritesOneLineForEachAcknowledgementAndRoleRoute runs the
// others: its event stays unpublished at each read while its holder's mention is being sent.
func TestDispatchWritesOneLineForTheRouteHeldBehindItsHoldersMention(t *testing.T) {
	t.Parallel()
	rig := newEventLinesRig(t, false)

	t.Run("behind", rig.behind)
	rig.finish(t)
}

func (r *eventLinesRig) finish(t *testing.T) {
	lines := r.frozenLines(t)
	want := r.queryAnswersOf(lines)
	t.Run("lines", func(t *testing.T) { r.checkLines(t, lines) })
	t.Run("queries", func(t *testing.T) { queries(t, want) })
	t.Run("controls", func(t *testing.T) { r.controls(t, lines, want) })
	if t.Failed() {
		t.Logf("Dispatch's output:\n%s", r.process.Output.String())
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

func (r *eventLinesRig) plainRoute(t *testing.T, name, role string) {
	_, eventID := r.comment(t, r.issues[role], "For the "+name+" route.")
	fact := routeFact{name: name, role: role, eventID: eventID, actor: dispatchTestLogin}
	r.run.route(fact)
	r.awaitEvent(t, eventID, "published", "published_at is not null")
	r.requireRoleSend(t, fact, "its event is published")
}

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

func (r *eventLinesRig) unresponsive(t *testing.T) {
	holder := holderOf(unresponsiveRole)
	conn := envoybustest.ConnectFixture(t, r.server.URL())
	past := roleresolutiontest.OpenSessionRegistry(t, conn, roleresolutiontest.WithSessionClock(func() time.Time {
		return time.Now().Add(-sessiontiming.LiveWindow - 5*time.Minute)
	}))
	if err := past.Put(holder, roleresolution.SessionEntry{MachineID: "event-lines", Title: holder, SelfSubscribed: true}); err != nil {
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

func (r *eventLinesRig) skipped(t *testing.T) {
	r.listener.names(skippedRole, holderOf(skippedRole))
	r.listener.takes(holderOf(skippedRole))
	r.skippedForItsMention(t, "skipped", skippedRole)
}

func (r *eventLinesRig) kept(t *testing.T) {
	r.listener.keeps(r.keptRole)
	r.skippedForItsMention(t, "kept", r.keptRole)
}

func (r *eventLinesRig) skippedForItsMention(t *testing.T, name, role string) {
	t.Helper()
	_, eventID := r.comment(t, r.issues[role], "@role:"+role+" for the "+name+" route.", "role:"+role)
	fact := routeFact{name: name, role: role, eventID: eventID, actor: dispatchTestLogin}
	r.run.route(fact)
	r.awaitEvent(t, eventID, "published with its route skipped, the role's topic not reached",
		fmt.Sprintf("published_at is not null and not (%s = any(coalesce(published_destinations, '{}')))", quoteSQL(subjectnamestest.RoleTopic(role))))
	published := time.Now()
	r.requireRoleSend(t, fact, "its event is published with its route skipped")
	r.run.mark(name+" published", r.linesBefore(t, published))
}

func (r *eventLinesRig) behind(t *testing.T) {
	holder := holderOf(behindRole)
	commentID, eventID := r.comment(t, r.issues[behindRole], "For the behind route.", "session:"+holder)
	fact := routeFact{name: "behind", role: behindRole, eventID: eventID, actor: dispatchTestLogin}
	r.run.route(fact)
	seen := map[time.Time]struct{}{}
	testwait.Until(t, "the batch to read the behind route's event three times, each leaving it unpublished (the reads seen)", func() (int, bool) {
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
	r.run.mark("behind", len(r.keptLines(t)))
	if _, err := r.database.Pool.Exec(context.Background(), `
		update comment_deliveries set state = 'sent' where comment_id = $1
	`, commentID); err != nil {
		t.Fatalf("settle the behind route's mention sent: %v", err)
	}
	r.awaitEvent(t, eventID, "published once its holder's mention is sent", "published_at is not null")
	r.requireRoleSend(t, fact, "its event is published")
}

func (r *eventLinesRig) twin(t *testing.T) {
	_, eventID := r.comment(t, r.issues[twinRole], "For the twin route.", "session:"+twinClaimant)
	fact := routeFact{name: "twin", role: twinRole, eventID: eventID, actor: dispatchTestLogin}
	r.run.route(fact)
	r.awaitEvent(t, eventID, "its role route reached while the event waits on its claimant's mention",
		fmt.Sprintf("published_at is null and %s = any(published_destinations)", quoteSQL(subjectnamestest.RoleTopic(twinRole))))
	forwarded := time.Now()
	r.requireRoleSend(t, fact, "its route is forwarded while its event waits on a mention")
	if r.published(t, eventID) {
		t.Fatalf("event %s was published while its claimant's copy waits on the claimant's mention", eventID)
	}
	r.run.mark("twin waiting", r.linesBefore(t, forwarded))
}

func (r *eventLinesRig) released(t *testing.T) {
	forwards, restore := r.uncapture(t, releasedRole)
	_, eventID := r.comment(t, r.issues[releasedRole], "For the released route.")
	fact := routeFact{name: "released", role: releasedRole, eventID: eventID, actor: dispatchTestLogin}
	r.run.route(fact)
	testwait.Receive(t, "the first forward of the released route", forwards)
	restore()
	if closed := r.server.DisconnectClient(t, "dispatch-outbox"); closed != 1 {
		t.Fatalf("closed %d connections named dispatch-outbox, want the one that the outbox sends on", closed)
	}
	r.process.awaitLoggedLine(t, logLine("dispatch outbox: event released", "event_id", eventID))
	r.awaitEvent(t, eventID, "published once its client reconnected, with no attempt counted", "published_at is not null and attempt_count = 0")
	r.requireRoleSend(t, fact, "its event is published")
}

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
	owed := publish(contracts.GithubResourceSubject("acme", "widgets", "pr", strconv.Itoa(eventLinesOwedHead)), encode(map[string]string{
		"kind": "pr", "action": "closed", "merged": "true", "repo": "acme/widgets",
		"number": strconv.Itoa(eventLinesOwedHead), "author": "octocat", "base_ref": "integration/x",
		"head_sha":         "7777777777777777777777777777777777777777",
		"merge_commit_sha": "8888888888888888888888888888888888888888",
	}))
	givenUp := publish(contracts.GithubResourceSubject("acme", "widgets", "pr", "9303"), encode(map[string]string{
		"kind": "pr", "action": "opened", "state": "open", "repo": "acme/widgets",
		"number": "no number", "author": "octocat", "base_ref": "integration/x",
		"head_sha": "9999999999999999999999999999999999999999",
	}))
	job := publish("notifications.github.acme.elsewhere.job.9302.completed", encode(map[string]string{
		"kind": "job", "repo": "acme/elsewhere", "run_id": "9302",
	}))
	state := publish(contracts.LegionStateSubject(strings.ToLower(r.project)), "not a state message")
	r.run.answered(
		ackFact{consumernames.DispatchDeliveryDurable, workflow, "github", "ack", 1},
		ackFact{consumernames.DispatchDeliveryDurable, owed, "github", "nak", 1},
		ackFact{consumernames.DispatchDeliveryDurable, owed, "github", "ack", eventLinesHeadWriteCap},
		ackFact{consumernames.DispatchDeliveryDurable, givenUp, "github", "give_up", 1},
		ackFact{consumernames.DispatchDeliveryDurable, job, "github", "ack", 1},
		ackFact{envoybustest.DispatchLegionStateDurable, state, "legion", "ack", 1},
	)
	for durable, last := range map[string]uint64{
		consumernames.DispatchDeliveryDurable: max(workflow, owed, givenUp, job), envoybustest.DispatchLegionStateDurable: state,
	} {
		testwait.Until(t, durable+" to acknowledge through stream sequence "+strconv.FormatUint(last, 10)+" (its state)", func() (string, bool) {
			info, err := r.publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, durable)
			if err != nil {
				return err.Error(), false
			}
			return fmt.Sprintf("%+v", info), info.AckFloor.Stream >= last && info.NumAckPending == 0
		})
	}
	untilWithin(t, copyBound(t), testwait.Poll, "the kept lines to hold no fault once every message was answered", func() (string, bool) {
		r.run.mu.Lock()
		defer r.run.mu.Unlock()
		failures := r.run.checkAnswers(r.keptLines(t))
		return strings.Join(failures, "\n"), len(failures) == 0
	})
}

func (r *eventLinesRig) notFoundLines(t *testing.T) {
	callers := map[string]int{}
	required := 0
	lanes := map[infoName][]infoRequest{}
	for _, request := range r.run.held {
		callers[request.caller]++
		if request.caller == clickHouseReadCaller && request.required {
			required++
		}
		if request.caller == ciReadCaller || request.caller == ciStreamReadCaller {
			lanes[request.name] = append(lanes[request.name], request)
		}
	}
	t.Logf("reads of ClickHouse's durable answered 10014: %d before the capture bound, %d afterward and before the 10014 mark",
		required, callers[clickHouseReadCaller]-required)
	if want := heldLookups * len(heldDurables); callers[heldLookupCaller] != want {
		t.Fatalf("%d of the held durables' first lookups got 10014 on a fresh server, want each of the %d durables' %d: lookupDurable's and readDurable's",
			callers[heldLookupCaller], len(heldDurables), heldLookups)
	}
	if callers[heldCreateCaller] != len(heldDurables) {
		t.Fatalf("%d of the held durables' creates read 10014 on a fresh server, want each of the %d durables' one", callers[heldCreateCaller], len(heldDurables))
	}
	for _, lane := range ciLanes {
		for _, name := range lane.reads() {
			reads := lanes[name]
			answers := make([]string, len(reads))
			for i, read := range reads {
				answers[i] = fmt.Sprintf("read %d: %d", read.index+1, read.code)
			}
			t.Logf("reads of %s the watch saw answered not found by the capture: %s", name, strings.Join(answers, ", "))
			if len(reads) == 0 || reads[0].index != 0 || slices.ContainsFunc(reads, func(read infoRequest) bool { return read.code != lane.code }) {
				t.Fatalf("the CI lane's reads of %s got not-found answers %q on a fresh server, want %d to the first and no other code", name, answers, lane.code)
			}
			if lane.binds() && len(reads) != 1 {
				t.Fatalf("%d of the reads of %s got %d on a fresh server, want its first alone, before the CI lane creates the durable", len(reads), name, lane.code)
			}
		}
	}
	if failures := r.run.checkNotFound(r.keptLines(t)); len(failures) > 0 {
		t.Fatal(strings.Join(failures, "\n"))
	}
}

func (r *eventLinesRig) checkLines(t *testing.T, lines []keptLine) {
	if failures := r.run.check(lines); len(failures) > 0 {
		t.Fatal(strings.Join(failures, "\n"))
	}
}

func (r *eventLinesRun) check(lines []keptLine) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.checkAt(lines, r.marks)
}

func (r *eventLinesRun) checkCopy(lines []keptLine, marks map[string]int) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.checkAt(lines, marks)
}

func (r *eventLinesRun) checkAt(lines []keptLine, marks map[string]int) []string {
	failures := r.checkStamp(lines)
	failures = append(failures, r.checkAnswers(lines)...)
	failures = append(failures, r.checkRoutes(lines, marks)...)
	failures = append(failures, r.checkNotFoundLocked(lines, marks)...)
	return failures
}

func (r *eventLinesRun) checkStamp(lines []keptLine) []string {
	var failures []string
	if len(lines) == 0 {
		return []string{"Dispatch wrote no line"}
	}
	lifetime, _ := lines[0].fields["lifetime_id"].(string)
	start, _ := lines[0].fields["lifetime_start"].(string)
	if _, err := time.Parse(time.RFC3339, start); lifetime == "" || err != nil {
		failures = append(failures, "Dispatch's lifetime has no id or valid start: "+lines[0].raw)
	}
	var numbers []int
	var last float64
	for _, line := range lines {
		f := line.fields
		if f["program"] != "dispatch" || f["replica"] != r.replica || f["lifetime_id"] != lifetime || f["lifetime_start"] != start || f["severity"] != "INFO" || f["message"] != f["event"] {
			failures = append(failures, "a line without Dispatch's stamp of one lifetime and replica "+r.replica+": "+line.raw)
		}
		numbers = append(numbers, int(number(f["line"])))
		if f["event"] == "envoy.mark" {
			if frontier, ok := f["last_line"].(float64); !ok || frontier != number(f["line"])-1 {
				failures = append(failures, "a mark does not name the line immediately before it: "+line.raw)
			}
		} else {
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

func (r *eventLinesRun) checkAnswers(lines []keptLine) []string {
	var failures []string
	for _, fact := range r.acks {
		var matching []string
		for _, line := range lines {
			if answerOf(line, fact) {
				matching = append(matching, line.raw)
				if f := line.fields; f["subject_family"] != fact.family || f["delivery_count"] != float64(fact.count) {
					failures = append(failures, fmt.Sprintf("the %s line of %s's message at %d is not of family %s and delivery %d: %s",
						fact.outcome, fact.durable, fact.seq, fact.family, fact.count, line.raw))
				}
			}
		}
		if len(matching) != 1 {
			failures = append(failures, answerLines(fact, matching))
		}
	}
	for _, line := range lines {
		message := slices.IndexFunc(r.acks, func(fact ackFact) bool { return answersMessage(line, fact) })
		if message >= 0 && !slices.ContainsFunc(r.acks, func(fact ackFact) bool { return answerOf(line, fact) }) {
			failures = append(failures, answerNotGiven(r.acks[message], line.fields["outcome"]))
		}
	}
	return failures
}

func answerLines(fact ackFact, matching []string) string {
	return fmt.Sprintf("%s's message at %d has %d %s lines, want one: %q", fact.durable, fact.seq, len(matching), fact.outcome, matching)
}

func answerNotGiven(message ackFact, outcome any) string {
	return fmt.Sprintf("%s's message at %d has a line of the outcome %v, an answer that it did not get", message.durable, message.seq, outcome)
}

const (
	unresponsiveLate = "the unresponsive route has no line before its holder came back"
	behindEarly      = "the behind route has a line while its forward is held behind its holder's mention"
	twinLate         = "the twin route has no line at its forward, while its event waits on a mention"
)

func noRoleSendLine(fact routeFact) string {
	return fmt.Sprintf("the %s route (event %s, role %s) has no role-send line", fact.name, fact.eventID, fact.role)
}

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
		case "skipped", "kept":
			if at, ok := before(name + " published"); ok && first >= at {
				failures = append(failures, "the "+name+" route has no line by the time the batch skipped it and published its event")
			}
		case "behind":
			if at, ok := before("behind"); ok && first < at {
				failures = append(failures, behindEarly)
			}
		case "twin":
			if at, ok := before("twin waiting"); ok && first >= at {
				failures = append(failures, twinLate)
			}
		case "released":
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

func (r *eventLinesRig) controls(t *testing.T, lines []keptLine, want queryAnswers) {
	r.run.mu.Lock()
	routes := maps.Clone(r.run.routes)
	answered := slices.Clone(r.run.acks)
	marks := maps.Clone(r.run.marks)
	r.run.mu.Unlock()
	if failures := r.run.check(lines); len(failures) > 0 {
		t.Fatalf("each control copies the run's lines, which the check must pass first:\n%s", strings.Join(failures, "\n"))
	}
	ran := func(name string) bool {
		_, ok := routes[name]
		return ok
	}
	ranOf := func(names ...string) []string {
		return slices.DeleteFunc(names, func(name string) bool { return !ran(name) })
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
	type codeControl struct {
		name   string
		copied copied
		want   []string
	}
	var codeControls []codeControl
	var queryControls []queryControl
	if len(answered) > 0 {
		givenUp := answered[slices.IndexFunc(answered, func(fact ackFact) bool { return fact.outcome == "give_up" })]
		givingUp := slices.IndexFunc(lines, giveUp)
		owed := answered[slices.IndexFunc(answered, func(fact ackFact) bool { return fact.outcome == "ack" && fact.count == eventLinesHeadWriteCap })]
		owing := slices.IndexFunc(lines, func(line keptLine) bool { return answerOf(line, owed) })
		owedGivenUp := relabel(lines[owing], map[string]any{"outcome": "give_up"})
		acknowledged := answered[slices.IndexFunc(answered, func(fact ackFact) bool { return fact.outcome == "ack" && fact.count == 1 })]
		acknowledging := slices.IndexFunc(lines, func(line keptLine) bool { return answerOf(line, acknowledged) })
		codeControls = append(codeControls,
			codeControl{"no line for the give-up", without(func(_ int, line keptLine) bool { return giveUp(line) }),
				[]string{answerLines(givenUp, nil)}},
			codeControl{"an acknowledgement line beside the give_up line", withAfter(givingUp, relabel(lines[givingUp], map[string]any{"outcome": "ack"})),
				[]string{answerNotGiven(givenUp, "ack")}},
			codeControl{"a nak line beside a message's only acknowledgement", withAfter(acknowledging, relabel(lines[acknowledging], map[string]any{"outcome": "nak"})),
				[]string{answerNotGiven(acknowledged, "nak")}},
			codeControl{"a give_up line for the envelope kept for reconcile", edited(func(i int, _ keptLine) bool { return i == owing }, owing, &owedGivenUp),
				[]string{answerLines(owed, nil), answerNotGiven(owed, "give_up")}})
		queryControls = append(queryControls, givenUpCounted(answered, want.acks))
	}
	if held := ranOf("unclaimed", "echo", "invalid", "skipped", "kept", "behind"); len(held) > 0 {
		codeControls = append(codeControls, codeControl{"the role-send line only for a forward to a held role", without(func(_ int, line keptLine) bool {
			return isRoute(line, held...)
		}), noLine(held...)})
	}
	if ran("behind") {
		codeControls = append(codeControls, codeControl{"the line at each read of a forward held behind its holder's mention", withAfter(marks["behind"]-1, lines[firstRoleSend(lines, routes["behind"])]),
			[]string{behindEarly}})
	}
	if skips := ranOf("skipped", "kept"); len(skips) > 0 {
		codeControls = append(codeControls, codeControl{"no line for a route skipped for its role's mention", without(func(_ int, line keptLine) bool {
			return isRoute(line, skips...)
		}), noLine(skips...)})
	}
	if ran("twin") {
		late := edited(func(i int, line keptLine) bool {
			return isRoute(line, "twin") && i < marks["twin waiting"]
		}, marks["twin waiting"]-1, &lines[firstRoleSend(lines, routes["twin"])])
		late.marks["twin waiting"]--
		codeControls = append(codeControls,
			codeControl{"the line on the outcome of the route's event", without(func(i int, line keptLine) bool {
				return isRoute(line, "twin") && i < marks["twin waiting"]
			}), noLine("twin")},
			codeControl{"the line at a re-read of the route's event after its forward", late, []string{twinLate}})
	}
	if first := ranOf("echo", "invalid", "skipped", "kept", "behind"); len(first) > 0 || ran("unresponsive") {
		failures := noLine(first...)
		if ran("unresponsive") {
			failures = append(failures, unresponsiveLate)
			queryControls = append(queryControls, everyLineCounted(lines, routes, want.sends))
		}
		codeControls = append(codeControls, codeControl{"the line only at a route's first forward or keep", without(func(i int, line keptLine) bool {
			return isRoute(line, first...) || (ran("unresponsive") && isRoute(line, "unresponsive") && i < marks["unresponsive back"])
		}), failures})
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
	runQueryControls(t, queryControls, want.in)
}
