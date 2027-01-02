//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/consumernames"
	wireevents "github.com/sjawhar/envoy/dispatchwire/events"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const composedReviewOwner = "accept"

const composedReviewListenerToken = "review-listener-fixture"

const composedReviewMarker = "Outside review witness: "

type composedFailedReview struct {
	fixture            *composedOutside
	listener           *statesListener
	reviewTransport    *composedReviewTransport
	reviewStream       jetstream.Stream
	reviewFrom         uint64
	pull               composedPull
	work, review, next composedWorker
	implementation     report.Receipt
	failure            report.Receipt
	appApproval        githubReviewAnswer
	ownerPrompts       <-chan composedOwnerAcceptance
}

type composedReviewInput struct {
	Attempt string `json:"attempt"`
	Attests bool   `json:"attests"`
}

type composedReviewLaunch struct {
	Number    uint64            `json:"number"`
	Session   string            `json:"session"`
	Placement *report.Placement `json:"placement"`
}

type composedReviewCheckRead struct {
	Repository string   `json:"repository"`
	Number     int      `json:"number"`
	Head       string   `json:"head"`
	Reason     string   `json:"reason"`
	Checks     []string `json:"checks"`
}

type composedReviewAttempt struct {
	ID         string                    `json:"id"`
	Current    bool                      `json:"current"`
	PassStands bool                      `json:"pass_stands"`
	Decision   string                    `json:"decision"`
	Report     *report.Receipt           `json:"report"`
	Findings   []string                  `json:"findings"`
	Inputs     []composedReviewInput     `json:"inputs"`
	Launches   []composedReviewLaunch    `json:"launches"`
	CheckRead  []composedReviewCheckRead `json:"review_checks"`
}

func composedReviewAttemptAt(t *testing.T, view composedOutsideWorkflow, id string) composedReviewAttempt {
	t.Helper()
	for _, raw := range view.Attempts {
		var attempt composedReviewAttempt
		if err := json.Unmarshal(raw, &attempt); err != nil {
			t.Fatal(err)
		}
		if attempt.ID == id {
			return attempt
		}
	}
	t.Fatalf("Dispatch did not enumerate the observed attempt %s on %s", id, view.Issue)
	return composedReviewAttempt{}
}

func (a composedReviewAttempt) launchedAt(start composedWorkerStart, head string) bool {
	return slices.ContainsFunc(a.Launches, func(launch composedReviewLaunch) bool {
		return launch.Number == start.Launch && launch.Session == start.Session &&
			launch.Placement != nil && launch.Placement.Repository == composedSourceRepo && launch.Placement.Revision == head
	})
}

func composedReviewPhase(t *testing.T, phase string, sequence uint64) {
	t.Helper()
	type observation struct {
		Case     string `json:"case"`
		Phase    string `json:"phase"`
		Sequence uint64 `json:"sequence,omitempty"`
	}
	out, err := os.OpenFile(filepath.Join(composedEvidence(t), "review-recipient-phases.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal("open receiver phase report")
	}
	writeErr := json.NewEncoder(out).Encode(observation{Case: t.Name(), Phase: phase, Sequence: sequence})
	closeErr := out.Close()
	if writeErr != nil || closeErr != nil {
		t.Fatal("write receiver phase report")
	}
}

func composedReviewPassFirst(t *testing.T) {
	composedReviewPhase(t, "fixture-start", 0)
	r := composedReviewFailure(t, "review-pass-first", true)
	composedReviewPhase(t, "returned-worker", 0)
	composedReviewRecipients(t, r)
	r.fixture.finish([]composedWorkerStart{r.work.start, r.review.start, r.next.start}, []report.Receipt{r.implementation, r.failure})
	composedReviewPhase(t, "workflow-complete", 0)
}

func composedReviewRecipients(t *testing.T, r composedFailedReview) {
	t.Helper()
	f := r.fixture
	session, role := r.next.start.Session, string(r.next.start.Claim)
	owner := f.home.architects[r.pull.issue]
	architectRole := string(owner.launch.Claim)
	if session == "" || r.next.start.Issue != r.pull.issue || owner.session == "" || session == owner.session {
		t.Fatal("the returned branch and tree architect need distinct current sessions")
	}
	nameRole := string(f.home.roleToken(r.pull.issue, claim.RoleReviewer))
	if r.pull.branch != nameRole || nameRole == role || nameRole == architectRole {
		t.Fatalf("premise: the branch %q must carry the name of a role other than the launch's %s and the architect's %s", r.pull.branch, role, architectRole)
	}
	composedReviewPhase(t, "mailbox-registration-start", 0)
	branch := registerComposedReviewMailbox(t, r, session)
	branch.label = "the branch holder the launch names"
	architect := registerComposedReviewMailbox(t, r, owner.session)
	architect.label = "the tree architect"
	architect.claim(t, architectRole)
	named := registerComposedReviewMailbox(t, r, "ses_"+uuid.NewString())
	named.label = "the holder of the role the branch name suggests"
	named.claim(t, nameRole)
	named.awaitHolder(t, nameRole, named.session, "live")
	composedReviewPhase(t, "mailboxes-registered", 0)
	stream, err := workflowJetStream(t, f.board.natsURL).Stream(t.Context(), statesNotificationStream)
	if err != nil {
		t.Fatal(err)
	}
	r.reviewStream = stream
	start := readComposedReviewStory(t, r, "review-story-start")
	if !start.stands || start.attempt != r.next.start.Attempt || start.session != session {
		t.Fatalf("premise: the story starts with the returned implementation %s on session %s and the failed review standing: %+v",
			r.next.start.Attempt, session, start)
	}
	reviewerLaunches := f.workerRuntimes[f.home].launchesOf(r.review.start.Claim)

	row := func(name string, run func(*testing.T)) {
		passed := t.Run(name, func(t *testing.T) {
			composedReviewPhase(t, "case-start", 0)
			defer func() {
				if t.Failed() {
					composedReviewPhase(t, "case-failed", 0)
				}
			}()
			info, err := r.reviewStream.Info(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			r.reviewFrom = info.State.LastSeq + 1
			run(t)
			if !t.Failed() {
				composedReviewPhase(t, "case-passed", 0)
			}
		})
		if !passed {
			t.FailNow()
		}
	}

	run := func(t *testing.T, inbox composedReviewMailbox, review githubReviewAnswer, actorType, viaRole string, stale bool) {
		t.Helper()
		before := readComposedReviewStory(t, r, "before-review-"+strconv.FormatInt(review.ID, 10))
		event := postComposedReviewNotice(t, r, review, actorType)
		other := branch
		if inbox.session == branch.session {
			other = architect
		}
		inbox.receive(t, r, review, viaRole, stale, other, other, named)
		replayComposedReviewNotice(t, r, review, actorType, event, branch, architect, named)
		requireComposedReviewStory(t, r, before, fmt.Sprintf("review %d", review.ID))
	}

	row("absent-branch-holder-reaches-tree-architect", func(t *testing.T) {
		branch.awaitHolder(t, role, "", "")
		child := f.issue(f.home, "Managed child with its own pull", "backlog", r.pull.issue)
		document := f.document(child.Key, "a")
		f.selectAs("managed-child-review-plan", composedTeam{rig: f.home}, child.Key, uuid.NewString(),
			composedPlanBody("owner", document, 1, composedOutsideTask("a")), http.StatusOK)
		f.admitPlannedChild(f.home, child)
		childReview := r
		childReview.pull = f.openDeliveryPull(r.listener, child.Key, "managed-child-review", r.pull.base)
		local := registerComposedReviewMailbox(t, r, "ses_"+uuid.NewString())
		local.label = "the managed child's local architect"
		localRole := string(f.home.architectToken(child.Key))
		local.claim(t, localRole)
		local.awaitHolder(t, localRole, local.session, "live")
		architect.claim(t, architectRole)
		named.claim(t, nameRole)
		composedReviewPhase(t, "managed-child-and-tree-have-different-architects", 0)
		before := readComposedReviewStory(t, r, "before-review-815")
		architectLaunches := f.workerRuntimes[f.home].launchesOf(owner.launch.Claim)
		review := composedPersonReview(childReview.pull.head, "COMMENTED", 815)
		review.Body = composedReviewMarker + "person with no branch holder"
		gate := &composedReviewSendGate{body: review.Body, reached: make(chan struct{}), release: make(chan struct{}), loseReply: true}
		r.reviewTransport.gate.Store(gate)
		release := sync.OnceFunc(func() { close(gate.release) })
		defer release()
		event := postComposedReviewNotice(t, childReview, review, "User")
		select {
		case <-gate.reached:
		case <-time.After(5 * time.Second):
			t.Fatal("the review did not go to the tree architect at once: no send reached the architect within 5s")
		}
		architect.receive(t, childReview, review, architectRole, false, local, local, branch, named)
		branch.claim(t, architectRole)
		branch.awaitHolder(t, architectRole, branch.session, "live")
		release()
		testwait.WithinPolling(t, 5*time.Second, testwait.Poll, "the original architect send to settle", func() bool {
			resolved := r.reviewTransport.resolved.Load()
			return resolved != nil && resolved.target == architect.session && resolved.accepted
		})
		composedReviewPhase(t, "lost-publish-answer-resolved-for-original-architect", 0)
		architect.claim(t, architectRole)
		architect.awaitHolder(t, architectRole, architect.session, "live")
		replayComposedReviewNotice(t, childReview, review, "User", event, branch, architect, local, named)
		requireComposedReviewStory(t, r, before, "the managed child's review")
		if got := f.workerRuntimes[f.home].launchesOf(owner.launch.Claim); got != architectLaunches {
			t.Fatalf("the managed child's review made the runtime start the tree architect %s %d times, want no start", owner.launch.Claim, got-architectLaunches)
		}
	})
	row("holder-change-before-delivery-reaches-current-holder", func(t *testing.T) {
		moved := registerComposedReviewMailbox(t, r, "ses_"+uuid.NewString())
		moved.label = "the session that took the launch role"
		for i, sender := range composedReviewSenders() {
			moved.claim(t, role)
			architect.claim(t, architectRole)
			named.claim(t, nameRole)
			moved.awaitHolder(t, role, moved.session, "live")
			before := readComposedReviewStory(t, r, "before-review-"+strconv.Itoa(840+i))
			review := sender.review(840+int64(i), r.pull.head, "the branch after its role moved to "+moved.session)
			event := postComposedReviewNotice(t, r, review, sender.actorType)
			moved.receive(t, r, review, "", false, branch, branch, architect, named)
			replayComposedReviewNotice(t, r, review, sender.actorType, event, branch, architect, named, moved)
			requireComposedReviewStory(t, r, before, fmt.Sprintf("review %d", review.ID))
		}
	})
	row("moved-role-holder-receives-branch-review", func(t *testing.T) {
		branch.claim(t, role)
		named.claim(t, nameRole)
		branch.awaitHolder(t, role, session, "live")
		before := readComposedReviewStory(t, r, "before-review-816")
		review := composedPersonReview(r.pull.head, "COMMENTED", 816)
		review.Body = composedReviewMarker + "branch role moved to another session before the send"
		review.User.Login = reviewAppLogin
		gate := &composedReviewSendGate{body: review.Body, reached: make(chan struct{}), release: make(chan struct{})}
		r.reviewTransport.gate.Store(gate)
		release := sync.OnceFunc(func() { close(gate.release) })
		defer release()
		event := postComposedReviewNotice(t, r, review, "Bot")
		select {
		case <-gate.reached:
		case <-time.After(5 * time.Second):
			t.Fatal("the direct send did not reach the role-move boundary")
		}
		architect.claim(t, role)
		architect.awaitHolder(t, role, architect.session, "live")
		composedReviewPhase(t, "role-moved-before-send", 0)
		release()
		architect.receive(t, r, review, "", false, branch, branch, named)
		replayComposedReviewNotice(t, r, review, "Bot", event, branch, architect, named)
		requireComposedReviewStory(t, r, before, "the review whose holder moved during its send")
	})
	row("signed-ci-app-review-recipient", func(t *testing.T) {
		branch.claim(t, role)
		named.claim(t, nameRole)
		branch.awaitHolder(t, role, session, "live")
		before := readComposedReviewStory(t, r, "before-review-817")
		review := githubReviewAnswer{
			ID: 817, State: "CHANGES_REQUESTED", CommitID: r.pull.head,
			Body: composedReviewMarker + "CI application after the branch role moved", SubmittedAt: time.Now().UTC(),
		}
		review.User.Login = "fixture-ci[bot]"
		r.reviewTransport.predecessor.Store(true)
		defer r.reviewTransport.predecessor.Store(false)
		event := postComposedReviewNotice(t, r, review, "Bot")
		key := awaitComposedReviewOwed(t, r, event, "404")
		branch.requireQuiet(t)
		architect.requireQuiet(t)
		composedReviewPhase(t, "predecessor-listener-left-original-review-owed", 0)
		r.reviewTransport.drop.Store(&review.Body)
		defer r.reviewTransport.drop.Store(nil)
		r.reviewTransport.predecessor.Store(false)
		if awaitComposedReviewOwed(t, r, event, "503") != key {
			t.Fatal("upgrading the listener changed the undelivered branch review key")
		}
		branch.requireQuiet(t)
		architect.requireQuiet(t)
		composedReviewPhase(t, "dropped-application-send-left-review-owed", 0)
		branch.claim(t, role)
		r.reviewTransport.wrong.Store(&composedReviewWrongAnswer{body: review.Body, recipient: architect.session})
		defer r.reviewTransport.wrong.Store(nil)
		r.reviewTransport.drop.Store(nil)
		if awaitComposedReviewOwed(t, r, event, notify.ErrReviewSendUncertain.Error()) != key {
			t.Fatal("a wrong success reply changed the undelivered branch review key")
		}
		branch.requireQuiet(t)
		architect.requireQuiet(t)
		composedReviewPhase(t, "wrong-recipient-success-left-review-owed", 0)
		r.reviewTransport.wrong.Store(nil)
		branch.receive(t, r, review, "", false, architect, architect, named)
		replayComposedReviewNotice(t, r, review, "Bot", event, branch, architect, named)
		requireComposedReviewStory(t, r, before, "the application review that stayed owed")
	})
	row("older-reviewed-commit-stays-distinct-from-current-head", func(t *testing.T) {
		architect.claim(t, role)
		architect.claim(t, architectRole)
		named.claim(t, nameRole)
		architect.awaitHolder(t, role, architect.session, "live")
		before := readComposedReviewStory(t, r, "before-review-818")
		original := r
		review := composedPersonReview(original.pull.head, "COMMENTED", 818)
		review.Body = composedReviewMarker + "person reviewing an older commit"
		r.reviewTransport.drop.Store(&review.Body)
		defer r.reviewTransport.drop.Store(nil)
		event := postComposedReviewNotice(t, original, review, "User")
		awaitComposedReviewOwed(t, original, event, "503")
		composedReviewPhase(t, "undelivered-branch-role-review-pinned", 0)
		r.pull = advanceComposedReviewPull(t, f, r.listener, r.pull)
		composedReviewPhase(t, "pull-head-advanced", 0)
		f.home.restart()
		composedReviewPhase(t, "daemon-restarted", 0)
		architect.claim(t, role)
		architect.claim(t, architectRole)
		named.claim(t, nameRole)
		r.reviewTransport.drop.Store(nil)
		architect.receive(t, r, review, "", true, branch, branch, named)
		replayComposedReviewNotice(t, original, review, "User", event, branch, architect, named)
		requireComposedReviewStory(t, r, before, "the review of the older commit across the restart")
	})
	row("holder-lookup-outage-does-not-reroute-the-review", func(t *testing.T) {
		branch.claim(t, role)
		named.claim(t, nameRole)
		before := readComposedReviewStory(t, r, "before-review-819")
		r.reviewTransport.outageRole.Store(&role)
		defer r.reviewTransport.outageRole.Store(nil)
		review := composedPersonReview(r.pull.head, "COMMENTED", 819)
		review.Body = composedReviewMarker + "person during a role lookup outage"
		eventID := postComposedReviewNotice(t, r, review, "User")
		testwait.WithinPolling(t, 5*time.Second, testwait.Poll, "the same review to remain owed during the outage", func() bool {
			var pending bool
			err := f.home.pool.QueryRow(t.Context(), `select exists (select 1 from outbox
				where kind = $1 and issue = $2 and payload->'github_review'->>'source_event' = $3
				and last_error like '%503%' and first_publish is null)`,
				record.OutboxKindGitHubReviewNotice, r.pull.issue, strconv.FormatInt(eventID, 10)).Scan(&pending)
			if err != nil {
				t.Fatal(err)
			}
			return pending
		})
		composedReviewPhase(t, "outage-still-owed", 0)
		branch.requireQuiet(t)
		architect.requireQuiet(t)
		branch.claim(t, role)
		r.reviewTransport.outageRole.Store(nil)
		branch.receive(t, r, review, "", false, architect, architect, named)
		branch.stopRenewing()
		replayComposedReviewNotice(t, r, review, "User", eventID, branch, architect, named)
		requireComposedReviewStory(t, r, before, "the review during the role lookup outage")
	})
	row("foreign-project-citation-does-not-release-a-review", func(t *testing.T) {
		foreign := f.issue(f.other, "Foreign review citation witness", "backlog", "")
		pull := f.openDeliveryPull(r.listener, foreign.Key, "foreign-review-citation", r.pull.base)
		requireComposedForeignReviewRefusal(t, r, pull, func() {
			branch.claim(t, role)
			architect.claim(t, architectRole)
		})
		branch.awaitHolder(t, role, session, "live")
		architect.awaitHolder(t, architectRole, owner.session, "live")
		branch.requireQuiet(t)
		architect.requireQuiet(t)
		named.requireQuiet(t)
	})
	row("inactive-branch-holder-reaches-tree-architect", func(t *testing.T) {
		branch.awaitHolder(t, role, session, "unresponsive")
		architect.claim(t, architectRole)
		named.claim(t, nameRole)
		review := composedPersonReview(r.pull.head, "COMMENTED", 820)
		review.Body = composedReviewMarker + "person while the branch holder is unresponsive"
		run(t, architect, review, "User", architectRole, false)
	})
	row("no-review-changes-a-verdict-or-starts-work", func(t *testing.T) {
		requireComposedReviewStory(t, r, start, "every outside review")
		if got := f.workerRuntimes[f.home].launchesOf(r.review.start.Claim); got != reviewerLaunches {
			t.Fatalf("the outside reviews launched the reviewer %s, whose work had stopped, %d times, want none", r.review.start.Claim, got-reviewerLaunches)
		}
		view := f.workflow("after-outside-review-notices", r.pull.issue)
		failure := composedReviewAttemptAt(t, view, r.review.start.Attempt)
		if !composedReviewFailureStands(failure, r.failure) || view.slot(t, composedReviewOwner).Ready ||
			view.slot(t, composedReviewOwner).Attempt != "" ||
			view.slot(t, "a").Attempt != r.next.start.Attempt || len(failure.Launches) != 1 {
			t.Fatalf("outside reviews changed the authored failure, returned work, held acceptance or stopped review: %+v", failure)
		}
		composedReviewPhase(t, "verdict-unchanged", 0)
		mutant := failure
		report := *failure.Report
		report.Verdict = "pass"
		mutant.Report = &report
		if composedReviewFailureStands(mutant, r.failure) {
			t.Fatal("the original verdict assertion accepted an altered verdict")
		}
		composedReviewPhase(t, "altered-verdict-rejected", 0)
	})
}

type composedReviewSender struct {
	kind, login, actorType, state string
}

func composedReviewSenders() []composedReviewSender {
	return []composedReviewSender{
		{kind: "CI application", login: "fixture-ci[bot]", actorType: "Bot", state: "CHANGES_REQUESTED"},
		{kind: "person", login: "fixture-writer", actorType: "User", state: "COMMENTED"},
		{kind: "Legion role", login: reviewAppLogin, actorType: "Bot", state: "APPROVED"},
	}
}

func (s composedReviewSender) review(id int64, head, subject string) githubReviewAnswer {
	review := githubReviewAnswer{ID: id, CommitID: head, State: s.state, SubmittedAt: time.Now().UTC(),
		Body: composedReviewMarker + s.kind + " reviewing " + subject}
	review.User.Login = s.login
	return review
}

type composedReviewStory struct {
	attempt, session string
	stands           bool
	launches         int
}

func readComposedReviewStory(t *testing.T, r composedFailedReview, label string) composedReviewStory {
	t.Helper()
	f := r.fixture
	view := f.workflow(label, r.pull.issue)
	failure := composedReviewAttemptAt(t, view, r.review.start.Attempt)
	owner := view.slot(t, composedReviewOwner)
	story := composedReviewStory{attempt: view.slot(t, "a").Attempt, launches: len(f.workerRuntimes[f.home].launchesFor(r.pull.issue)),
		stands: composedReviewFailureStands(failure, r.failure) && !owner.Ready && owner.Attempt == ""}
	if story.attempt == r.next.start.Attempt {
		for _, launch := range composedReviewAttemptAt(t, view, story.attempt).Launches {
			if launch.Number == r.next.start.Launch {
				story.session = launch.Session
			}
		}
	}
	return story
}

func requireComposedReviewStory(t *testing.T, r composedFailedReview, before composedReviewStory, after string) {
	t.Helper()
	got := readComposedReviewStory(t, r, "after-"+strings.ReplaceAll(after, " ", "-"))
	if !got.stands {
		t.Fatalf("after %s, the reviewer's recorded failed verdict or the held acceptance changed", after)
	}
	if got.attempt != before.attempt || got.session != before.session {
		t.Fatalf("after %s, the current assignment is attempt %s on session %q, want attempt %s on session %q",
			after, got.attempt, got.session, before.attempt, before.session)
	}
	if got.launches != before.launches {
		t.Fatalf("after %s, the runtime made %d launches for %s, want none", after, got.launches-before.launches, r.pull.issue)
	}
}

func (r *composedWorkerRuntime) launchesOf(token claim.Token) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	var launches int
	for _, launch := range r.launches {
		if launch.spec.Claim == token {
			launches++
		}
	}
	return launches
}

func awaitComposedReviewOwed(t *testing.T, r composedFailedReview, event int64, cause string) string {
	t.Helper()
	var key string
	testwait.WithinPolling(t, 5*time.Second, testwait.Poll, "the same pinned review to remain owed after its send", func() bool {
		err := r.fixture.home.pool.QueryRow(t.Context(), `select first_publish->>'dedupe_key' from outbox
			where kind = $1 and first_publish is not null and payload->'github_review'->>'source_event' = $2
			and strpos(last_error, $3) > 0`,
			record.OutboxKindGitHubReviewNotice, strconv.FormatInt(event, 10), cause).Scan(&key)
		if err == pgx.ErrNoRows {
			return false
		}
		if err != nil {
			t.Fatal(err)
		}
		return key != ""
	})
	return key
}

func composedReviewFailureStands(got composedReviewAttempt, original report.Receipt) bool {
	return got.Report != nil && got.Report.ID == original.ID && got.Report.Verdict == "fail" &&
		got.Report.Commit == original.Commit && got.Decision == "fail" && !got.PassStands
}

func requireComposedForeignReviewRefusal(t *testing.T, r composedFailedReview, pull composedPull, ready func()) {
	t.Helper()
	f := r.fixture
	pullID, ok := pull.object["id"].(float64)
	if !ok || pullID < 1 {
		t.Fatal("the foreign citation did not open a pull request with a GitHub ID")
	}
	db, err := pgx.Connect(t.Context(), f.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(t.Context())

	var credited string
	var repositoryHeld bool
	testwait.WithinPolling(t, 9*time.Second, testwait.Poll, "Dispatch to settle the exact pull naming the foreign issue", func() bool {
		err := db.QueryRow(t.Context(), `select coalesce(h.issue_key, ''), exists (
			select 1 from project_repository_ids g where g.project = i.project_key and g.repository_id = h.pull_repository_id
		) from pull_request_heads h join issues i on i.key = $6
			where lower(h.repo) = $1 and h.number = $2 and h.head_sha = $3 and h.pull_repository_id = 81
			and h.pull_request_id = $4 and h.title = $5 and h.state = 'open' and h.attribution_complete
			and i.project_key = $7`, composedSourceRepo, pull.number, pull.head, int64(pullID), pull.issue+" "+pull.branch,
			pull.issue, f.other.cfg.Project).Scan(&credited, &repositoryHeld)
		if err != nil && err != pgx.ErrNoRows {
			t.Fatal(err)
		}
		return err == nil
	})
	if credited != "" || repositoryHeld {
		t.Fatalf("the pull naming foreign issue %s has credit %q or an unexpected repository grant: %t", pull.issue, credited, repositoryHeld)
	}
	composedReviewPhase(t, "foreign-attribution-refused", 0)

	ready()
	review := composedPersonReview(pull.head, "COMMENTED", 821)
	review.Body = composedReviewMarker + "person on a pull naming an issue of another project"
	delivery := f.postComposedGitHubReview(t, r.listener, pull, "submitted", review, "User")
	var held, event bool
	testwait.WithinPolling(t, 9*time.Second, testwait.Poll, "Dispatch to retain the exact signed foreign review", func() bool {
		err := db.QueryRow(t.Context(), `select i.event_id is null, exists (
			select 1 from events e where e.type = $6 and e.payload->>'delivery_id' = $5
		) from github_review_intake i
			where i.repo = $1 and i.number = $2 and i.repository_id = 81 and i.pull_id = $3 and i.review_id = $4
			and i.review->>'delivery_id' = $5 and i.review->>'reviewed_commit' = $7 and i.review->>'body' = $8`,
			composedSourceRepo, pull.number, int64(pullID), review.ID, delivery,
			wireevents.GitHubReviewSubmittedEvent, pull.head, review.Body).Scan(&held, &event)
		if err != nil && err != pgx.ErrNoRows {
			t.Fatal(err)
		}
		return err == nil
	})
	if !held || event {
		t.Fatalf("Dispatch released review %d to an issue despite the missing repository grant", review.ID)
	}
	composedReviewPhase(t, "foreign-review-retained-without-event", 0)
}

// composedReviewLiveWindow is the listener's session live window in the review recipient rows.
const composedReviewLiveWindow = 6 * time.Second

// composedReviewRenewal is how often a review mailbox renews its registration. A running session
// renews every 90 s of its 300 s live window (SESSION_HEARTBEAT_MS and SESSION_LIVE_WINDOW_MS in
// packages/contracts), and a mailbox renews at that share of composedReviewLiveWindow.
const composedReviewRenewal = composedReviewLiveWindow * 90 / 300

type composedReviewMailbox struct {
	listener     *idleRigListener
	session      string
	label        string
	streamID     string
	inbox        <-chan *nats.Msg
	consumer     jetstream.Consumer
	stopRenewing func()
}

func registerComposedReviewMailbox(t *testing.T, r composedFailedReview, session string) composedReviewMailbox {
	t.Helper()
	listener := &idleRigListener{t: t, url: r.listener.base, bearer: composedReviewListenerToken}
	conn := testnats.Connect(t, r.fixture.board.natsURL)
	inbox := make(chan *nats.Msg, 2)
	sub, err := conn.Subscribe(idleRigDeliverSubjectPrefix+session, func(msg *nats.Msg) {
		if msg.Header.Get(idleRigProbeHeader) != "1" && bytes.Contains(msg.Data, []byte(composedReviewMarker)) {
			select {
			case inbox <- msg:
			default:
				t.Errorf("Envoy repeatedly relayed the same review to %s", session)
			}
		} else if msg.Reply != "" {
			if err := msg.Respond([]byte(idleRigRelayDone)); err != nil {
				t.Errorf("acknowledge relay probe or unrelated message: %v", err)
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	registration := map[string]any{
		"session_id": session, "title": "Review recipient", "host": "127.0.0.1", "topics": []string{},
		"self_subscribed": true, "capabilities": []string{"prompt_async"},
		"delivery": map[string]any{"consumer": true, "epoch": uuid.NewString()},
	}
	status, body := listener.call("/v1/interests/subscribe", registration)
	var registered listenerwire.SubscribeResponse
	if status != http.StatusOK || json.Unmarshal([]byte(body), &registered) != nil ||
		registered.Delivery == nil || registered.Delivery.Mode != idleRigDeliveryConsumer ||
		registered.Delivery.Subject != idleRigDeliverSubjectPrefix+session || registered.Delivery.StreamID == "" {
		t.Fatalf("register the review recipient's relay: HTTP %d %s", status, body)
	}
	stopRenewing := renewComposedReviewMailbox(t, listener, registration, registered.Delivery.StreamID)
	stream, err := workflowJetStream(t, r.fixture.board.natsURL).Stream(t.Context(), statesNotificationStream)
	if err != nil {
		t.Fatal(err)
	}
	var consumer string
	consumers := stream.ListConsumers(t.Context())
	subject := idleRigAgentSubjectPrefix + session
	for info := range consumers.Info() {
		if info.Config.FilterSubject == subject || slices.Contains(info.Config.FilterSubjects, subject) {
			if consumer != "" {
				t.Fatalf("the recipient %s has two relay consumers", session)
			}
			consumer = info.Name
		}
	}
	if err := consumers.Err(); err != nil || consumer == "" {
		t.Fatalf("find the review recipient's relay consumer: %v", err)
	}
	c, err := stream.Consumer(t.Context(), consumer)
	if err != nil {
		t.Fatal(err)
	}
	return composedReviewMailbox{listener: listener, session: session, streamID: registered.Delivery.StreamID, inbox: inbox, consumer: c,
		stopRenewing: stopRenewing}
}

func renewComposedReviewMailbox(t *testing.T, listener *idleRigListener, registration map[string]any, streamID string) func() {
	t.Helper()
	encoded, err := json.Marshal(registration)
	if err != nil {
		t.Fatal(err)
	}
	renew := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), composedReviewLiveWindow)
		defer cancel()
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, listener.url+"/v1/interests/subscribe", bytes.NewReader(encoded))
		if err != nil {
			return err
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+listener.bearer)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			return err
		}
		defer response.Body.Close()
		body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
		if err != nil {
			return err
		}
		var renewed listenerwire.SubscribeResponse
		if response.StatusCode != http.StatusOK || json.Unmarshal(body, &renewed) != nil ||
			renewed.Delivery == nil || renewed.Delivery.StreamID != streamID {
			return fmt.Errorf("HTTP %d %s", response.StatusCode, body)
		}
		return nil
	}
	stop, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		ticker := time.NewTicker(composedReviewRenewal)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
			}
			err := renew()
			if err != nil {
				err = renew()
			}
			if err != nil {
				t.Errorf("renew review recipient %s's registration as a running session does: %v", registration["session_id"], err)
			}
		}
	}()
	stopRenewing := sync.OnceFunc(func() {
		close(stop)
		<-ended
	})
	t.Cleanup(stopRenewing)
	return stopRenewing
}

func (m composedReviewMailbox) claim(t *testing.T, role string) {
	t.Helper()
	listener := &idleRigListener{t: t, url: m.listener.url, bearer: m.listener.bearer}
	if status, body := listener.call("/v1/roles/set", map[string]any{"role": role, "session_id": m.session}); status != http.StatusOK {
		t.Fatalf("register %s as holder of %s: HTTP %d %s", m.session, role, status, body)
	}
}

func (m composedReviewMailbox) awaitHolder(t *testing.T, role, session, state string) {
	t.Helper()
	listener := &idleRigListener{t: t, url: m.listener.url, bearer: m.listener.bearer}
	testwait.WithinPolling(t, 9*time.Second, testwait.Poll, "Envoy to report the expected branch role holder", func() bool {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, listener.url+"/v1/roles/"+url.PathEscape(role), nil)
		if err != nil {
			t.Fatal(err)
		}
		status, body := listener.answer(req)
		var got struct {
			Holder string `json:"holder"`
			State  string `json:"holder_state"`
			Reason string `json:"reason"`
		}
		if err := json.Unmarshal([]byte(body), &got); err != nil {
			t.Fatal(err)
		}
		switch state {
		case "":
			return status == http.StatusNotFound && got.Holder == "" && got.Reason == "unclaimed"
		case "live":
			return status == http.StatusOK && got.Holder == session && got.State == state
		default:
			return status == http.StatusNotFound && got.Holder == session && got.State == state
		}
	})
}

func (m composedReviewMailbox) requireQuiet(t *testing.T) {
	t.Helper()
	select {
	case frame := <-m.inbox:
		t.Fatalf("unexpected outside review reached %s %s at stream sequence %s", m.label, m.session, frame.Header.Get(idleRigStreamSeqHeader))
	default:
	}
}

func (m composedReviewMailbox) receive(t *testing.T, r composedFailedReview, review githubReviewAnswer, role string, stale bool, other composedReviewMailbox, quiet ...composedReviewMailbox) {
	t.Helper()
	timer := time.NewTimer(9 * time.Second)
	defer timer.Stop()
	var frame *nats.Msg
	select {
	case frame = <-m.inbox:
	case <-timer.C:
		t.Fatalf("Dispatch stored review %d by %s, but Envoy did not relay it to %s %s", review.ID, review.User.Login, m.label, m.session)
	}
	topic := idleRigAgentSubjectPrefix + m.session
	var item listenerwire.Envelope
	if err := json.Unmarshal(frame.Data, &item); err != nil || item.Source != "agent" || item.EventID == "" ||
		item.DedupeKey == "" || frame.Reply == "" || !composedReviewAddressMatches(frame, item, m.session) {
		t.Fatalf("the review did not arrive as an acknowledgeable message for %q: %v", topic, err)
	}
	composedReviewPhase(t, "expected-recipient", 0)
	if composedReviewAddressMatches(frame, item, other.session) {
		t.Fatal("the recipient assertion accepted the same delivery for another session")
	}
	composedReviewPhase(t, "wrong-recipient-rejected", 0)
	text := item.Payload
	if role != "" {
		var notice record.Notice
		if err := json.Unmarshal([]byte(text), &notice); err != nil || notice.GitHubReview == nil ||
			notice.GitHubReview.ReviewID != review.ID || notice.GitHubReview.Branch != r.pull.branch ||
			notice.GitHubReview.SourceIssue != r.pull.issue {
			t.Fatalf("the architect's notification lost the review's issue, identity or recorded branch: %v", err)
		}
		text = notice.Reason
	} else if json.Valid([]byte(text)) {
		t.Fatalf("review %d reached %s as the architect's notification, not as the branch role's review", review.ID, m.session)
	}
	if problem := composedReviewTextFault(text, r.pull, review, stale); problem != "" {
		t.Fatalf("review %d reached %s with %s", review.ID, m.label, problem)
	}
	if stale {
		relabelled := strings.Replace(text, "Reviewed commit "+review.CommitID, "Reviewed commit "+r.pull.head, 1)
		unmarked := strings.Replace(text, "has been superseded", "", 1)
		if composedReviewTextMatches(relabelled, r.pull, review, stale) || composedReviewTextMatches(unmarked, r.pull, review, stale) {
			t.Fatal("the stale review assertion accepted a replaced commit or missing superseded indication")
		}
		composedReviewPhase(t, "wrong-reviewed-commit-and-missing-superseded-rejected", 0)
	}
	sequence, err := strconv.ParseUint(frame.Header.Get(idleRigStreamSeqHeader), 10, 64)
	if err != nil || sequence == 0 || frame.Header.Get("Envoy-Stream-Id") != m.streamID {
		t.Fatalf("the review relay names no exact sequence in the recipient's stream: %v", err)
	}
	acknowledged := func(info *jetstream.ConsumerInfo) bool {
		return info.AckFloor.Stream >= sequence
	}
	before, err := m.consumer.Info(t.Context())
	if err != nil || before.Delivered.Stream < sequence || acknowledged(before) {
		t.Fatalf("review %d was not pending before the recipient replied: %v", review.ID, err)
	}
	composedReviewPhase(t, "pending-before-reply", sequence)
	if review.ID == 817 {
		if err := frame.Respond([]byte("invalid-review-reply")); err != nil {
			t.Fatal("the receiver could not send the wrong-reply control")
		}
		if err := frame.Respond([]byte("nak")); err != nil {
			t.Fatal("the receiver could not decline the first copy")
		}
		select {
		case frame = <-m.inbox:
		case <-time.After(5 * time.Second):
			t.Fatal("the review did not return after the receiver declined it")
		}
		if frame.Header.Get(idleRigStreamSeqHeader) != strconv.FormatUint(sequence, 10) ||
			frame.Header.Get("Envoy-Stream-Id") != m.streamID || frame.Reply == "" {
			t.Fatal("the declined review came back on a different stream sequence")
		}
		info, err := m.consumer.Info(t.Context())
		if err != nil || acknowledged(info) {
			t.Fatal("Envoy acknowledged the review without a successful receiver reply")
		}
		composedReviewPhase(t, "wrong-reply-did-not-settle", sequence)
	}
	if err := frame.Respond([]byte(idleRigRelayDone)); err != nil {
		t.Fatalf("acknowledge the review frame: %v", err)
	}
	testwait.WithinPolling(t, 5*time.Second, testwait.Poll, "the recipient to acknowledge the review", func() bool {
		info, err := m.consumer.Info(t.Context())
		return err == nil && acknowledged(info)
	})
	composedReviewPhase(t, "acknowledged-after-reply", sequence)
	for _, mailbox := range quiet {
		mailbox.requireQuiet(t)
	}
}

func composedReviewTextMatches(text string, pull composedPull, review githubReviewAnswer, stale bool) bool {
	return composedReviewTextFault(text, pull, review, stale) == ""
}

func composedReviewTextFault(text string, pull composedPull, review githubReviewAnswer, stale bool) string {
	for _, part := range []struct{ name, want string }{
		{"no review identity", fmt.Sprintf("GitHub review %d on %s#%d", review.ID, composedSourceRepo, pull.number)},
		{"no author", review.User.Login},
		{"no state", strings.ToUpper(review.State)},
		{"no body", review.Body},
		{"no current head", "Current head " + pull.head},
	} {
		if !strings.Contains(text, part.want) {
			return part.name + ": want " + strconv.Quote(part.want)
		}
	}
	if want := "Reviewed commit " + review.CommitID; !strings.Contains(text, want) {
		return "another reviewed commit: want " + strconv.Quote(want)
	}
	if marked := strings.Contains(text, "has been superseded"); marked != stale {
		return fmt.Sprintf("superseded indication %t, want %t", marked, stale)
	}
	return ""
}

func composedReviewAddressMatches(frame *nats.Msg, item listenerwire.Envelope, session string) bool {
	return frame.Subject == idleRigDeliverSubjectPrefix+session && item.Topic == idleRigAgentSubjectPrefix+session
}

type composedReviewTransport struct {
	outageRole  atomic.Pointer[string]
	predecessor atomic.Bool
	drop        atomic.Pointer[string]
	wrong       atomic.Pointer[composedReviewWrongAnswer]
	gate        atomic.Pointer[composedReviewSendGate]
	resolved    atomic.Pointer[composedReviewResolution]
}

type composedReviewWrongAnswer struct {
	body      string
	recipient string
}

type composedReviewResolution struct {
	target   string
	accepted bool
}

type composedReviewSendGate struct {
	body             string
	reached, release chan struct{}
	loseReply        bool
}

func composedReviewSendContains(sent listenerwire.SendRequest, body string) bool {
	return strings.Contains(sent.Message, body) || sent.Payload != nil && strings.Contains(*sent.Payload, body)
}

func setComposedReviewTransport(f *composedOutside, listener *statesListener) *composedReviewTransport {
	f.t.Helper()
	target := func(address string) *httputil.ReverseProxy {
		u, err := url.Parse(address)
		if err != nil {
			f.t.Fatal(err)
		}
		return httputil.NewSingleHostReverseProxy(u)
	}
	ordinary, reviews := target(f.home.cfg.EnvoyURL), target(listener.base)
	control := new(composedReviewTransport)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case listenerwire.ReviewSendPath:
			raw, err := io.ReadAll(req.Body)
			var sent listenerwire.SendRequest
			if err != nil || json.Unmarshal(raw, &sent) != nil {
				http.Error(w, "invalid review send", http.StatusBadRequest)
				return
			}
			var topic, target string
			err = f.home.pool.QueryRow(req.Context(), `select first_publish->>'topic', coalesce(first_publish->>'review_session', '')
				from outbox where kind = $1 and first_publish->>'dedupe_key' = $2`,
				record.OutboxKindGitHubReviewNotice, sent.IdempotencyKey).Scan(&topic, &target)
			matched := topic == "session."+sent.TargetSession ||
				topic == notify.RoleTopicPrefix+sent.Role && target == sent.TargetSession
			if err != nil || !matched {
				f.t.Errorf("the review was not committed to its target before sending: %q, %v", topic, err)
				http.Error(w, "uncommitted review destination", http.StatusConflict)
				return
			}
			if control.predecessor.Load() {
				http.NotFound(w, req)
				return
			}
			if drop := control.drop.Load(); drop != nil && composedReviewSendContains(sent, *drop) {
				http.Error(w, "review fixture send dropped", http.StatusServiceUnavailable)
				return
			}
			if wrong := control.wrong.Load(); wrong != nil && strings.Contains(sent.Message, wrong.body) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(listenerwire.ReviewSendResponse{Recipient: wrong.recipient,
					EventID: "fixture-wrong-recipient", IdempotencyKey: sent.IdempotencyKey})
				return
			}
			req.Body = io.NopCloser(bytes.NewReader(raw))
			gate := control.gate.Load()
			if gate == nil || !composedReviewSendContains(sent, gate.body) || !control.gate.CompareAndSwap(gate, nil) {
				reviews.ServeHTTP(w, req)
				return
			}
			if gate.loseReply {
				reply := httptest.NewRecorder()
				reviews.ServeHTTP(reply, req)
				if reply.Code != http.StatusOK {
					http.Error(w, "review fixture original send refused", reply.Code)
					return
				}
			}
			close(gate.reached)
			select {
			case <-gate.release:
			case <-req.Context().Done():
				return
			}
			if gate.loseReply {
				http.Error(w, "review fixture original send answer lost", http.StatusServiceUnavailable)
				return
			}
			reviews.ServeHTTP(w, req)
		case listenerwire.ResolveReviewSendPath:
			if control.predecessor.Load() {
				http.NotFound(w, req)
				return
			}
			raw, err := io.ReadAll(req.Body)
			var attempt listenerwire.ResolveReviewSendRequest
			if err != nil || json.Unmarshal(raw, &attempt) != nil {
				http.Error(w, "invalid review resolution request", http.StatusBadRequest)
				return
			}
			req.Body = io.NopCloser(bytes.NewReader(raw))
			reply := httptest.NewRecorder()
			reviews.ServeHTTP(reply, req)
			var outcome listenerwire.ResolveReviewSendResponse
			if reply.Code == http.StatusOK && json.Unmarshal(reply.Body.Bytes(), &outcome) == nil && outcome.Accepted != nil {
				control.resolved.Store(&composedReviewResolution{target: attempt.TargetSession, accepted: *outcome.Accepted})
			}
			w.Header().Set("Content-Type", reply.Header().Get("Content-Type"))
			w.WriteHeader(reply.Code)
			_, _ = w.Write(reply.Body.Bytes())
		case "/v1/messages/publish":
			raw, err := io.ReadAll(req.Body)
			var sent listenerwire.PublishRequest
			if err != nil || json.Unmarshal(raw, &sent) != nil {
				http.Error(w, "invalid notice publish", http.StatusBadRequest)
				return
			}
			req.Body = io.NopCloser(bytes.NewReader(raw))
			var notice record.Notice
			if sent.Payload != nil && json.Unmarshal([]byte(*sent.Payload), &notice) == nil &&
				notice.Kind == record.GitHubReviewNoticeKind && notice.GitHubReview != nil &&
				strings.HasPrefix(notice.GitHubReview.Body, composedReviewMarker) {
				reviews.ServeHTTP(w, req)
				return
			}
			ordinary.ServeHTTP(w, req)
		default:
			if req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/v1/roles/") {
				if role := control.outageRole.Load(); role != nil && req.URL.Path == "/v1/roles/"+*role {
					http.Error(w, "review fixture role lookup unavailable", http.StatusServiceUnavailable)
					return
				}
				reviews.ServeHTTP(w, req)
				return
			}
			ordinary.ServeHTTP(w, req)
		}
	}))
	f.t.Cleanup(proxy.Close)
	token := filepath.Join(f.t.TempDir(), "envoy-fixture-token")
	writeToken(f.t, token, composedReviewListenerToken)
	f.home.cfg.EnvoyURL, f.home.cfg.EnvoyTokenFile = proxy.URL, token
	return control
}

func composedReviewPassMergeOnly(t *testing.T) {
	composedReviewPassSecond(t, "review-pass-merge-only", false, false, nil)
}

func composedReviewPassCIOK(t *testing.T) {
	composedReviewPassSecond(t, "review-pass-ci-ok", true, false, nil)
}

func composedReviewPassCIOKAfterMerge(t *testing.T) {
	composedReviewPassSecond(t, "review-pass-ci-ok-after-merge", true, true, nil)
}

func advanceComposedReviewPull(t *testing.T, f *composedOutside, listener *statesListener, original composedPull) composedPull {
	t.Helper()
	pull := original
	pull.head = f.gitHome.Commit(t, pull.branch, map[string]string{"widget.txt": "the corrected widget case\n"}, "Correct the returned implementation")
	if pull.head == original.head {
		t.Fatal("the second implementation did not create a different commit")
	}
	pull.object = maps.Clone(original.object)
	head, ok := original.object["head"].(map[string]any)
	if !ok {
		t.Fatalf("the original pull did not have a head: %+v", original.object)
	}
	revised := maps.Clone(head)
	revised["sha"] = pull.head
	pull.object["head"], pull.object["mergeable"], pull.object["mergeable_state"] = revised, true, "blocked"
	pull.object["updated_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	pull.object["requested_reviewers"], pull.object["requested_teams"] = []any{}, []any{}
	f.deliveryObservation(listener, "synchronize", pull, pull.object)
	testwait.Eventually(t, "Dispatch to record the corrected pull head", func() bool {
		return slices.ContainsFunc(f.workflow("corrected-pull-head", pull.issue).PullRequests, func(observed composedOutsidePull) bool {
			return observed.Repository == composedSourceRepo && observed.Number == pull.number && observed.Head == pull.head
		})
	})
	return pull
}

func composedReviewPassSecond(t *testing.T, name string, ciOK, mergeBeforeCompletion bool, afterClose func(*composedOutside, string)) {
	t.Helper()
	r := composedReviewFailure(t, name, afterClose == nil)
	f, listener, original := r.fixture, r.listener, r.pull
	pull := advanceComposedReviewPull(t, f, listener, original)
	second := f.report(r.next, report.Facts{Summary: "Fix the reviewed widget case", Commit: pull.head, Body: `{}`, PullRequest: pull.result()})
	reviewer := f.restartedWorker(f.home, r.review, pull.head)
	f.assertStart(reviewer, pull.issue, f.workflow("second-review", pull.issue).slot(t, "review"))
	ready := composedReviewAttemptAt(t, f.workflow("second-review-input", pull.issue), reviewer.start.Attempt)
	if reviewer.start.Attempt == r.review.start.Attempt || !ready.launchedAt(reviewer.start, pull.head) ||
		!slices.Contains(ready.Inputs, composedReviewInput{Attempt: second.Run, Attests: true}) {
		t.Fatalf("the second live reviewer did not read the returned input: %+v", ready)
	}
	requireAssessment := func(label string, receipt *report.Receipt, standing bool, reason string, checks ...string) {
		t.Helper()
		view := f.workflow(label, pull.issue)
		got := composedReviewAttemptAt(t, view, reviewer.start.Attempt)
		if receipt == nil {
			if got.Report != nil || got.PassStands {
				t.Fatalf("%s settled the review without a report: %+v", label, got)
			}
			return
		}
		if got.Report == nil || got.Report.ID != receipt.ID || got.Report.Commit != pull.head ||
			got.Report.Verdict != "pass" || got.PassStands != standing {
			t.Errorf("%s: actual Dispatch report decision %q, stands=%t, receipt=%+v; want original authored pass, stands=%t",
				label, got.Decision, got.PassStands, got.Report, standing)
		}
		acceptance := view.slot(t, composedReviewOwner)
		if !standing && (acceptance.Ready || acceptance.Attempt != "") {
			t.Errorf("%s started or released owner acceptance while ci-ok was queued: %+v", label, acceptance)
		}
		if len(got.CheckRead) != 1 {
			t.Errorf("%s: Dispatch returned review checks %+v, want one reading for pull %d at %s", label, got.CheckRead, pull.number, pull.head)
			return
		}
		read := got.CheckRead[0]
		if read.Repository != composedSourceRepo || read.Number != pull.number || read.Head != pull.head ||
			read.Reason != reason || !slices.Equal(read.Checks, checks) {
			t.Errorf("%s: Dispatch read review checks %+v, want pull %d at %s with reason %s and checks %v",
				label, read, pull.number, pull.head, reason, checks)
		}
	}
	reason, pending := "merge_checks_pending", []string{"Dispatch verification", "merge-window"}
	if ciOK {
		reason, pending = "checks_pending", []string{"ci-ok"}
		f.reviewPassChecks(listener, pull, []composedReviewCheck{{name: "ci-ok", state: "queued", id: 831}})
	} else {
		f.reviewPassChecks(listener, pull, []composedReviewCheck{
			{name: "merge-window", state: "in_progress", id: 832},
			{name: "Dispatch verification", state: "queued", id: 833},
		})
	}
	requireAssessment("before-authored-pass", nil, false, "")
	accepted := f.report(reviewer, report.Facts{Summary: "The widget correction passes review", Commit: pull.head, Verdict: "pass", Body: `{"finding":"Widget case now covered"}`})
	requireAssessment("after-authored-pass-with-checks-pending", &accepted, !ciOK, reason, pending...)
	starts := []composedWorkerStart{r.work.start, r.review.start, r.next.start, reviewer.start}
	requireOwner := func(label string) composedOwnerAcceptance {
		t.Helper()
		return f.observeOwnerAcceptance(label, pull, accepted, r.ownerPrompts)
	}
	if !ciOK && !t.Failed() {
		requireOwner("owner-start-before-merge-checks-conclude")
	}
	if afterClose == nil {
		f.reviewPassGitHubReview(listener, pull, "submitted", composedPersonReview(pull.head, "changes_requested", 813))
		dismissal := r.appApproval
		dismissal.State = "dismissed"
		f.reviewPassGitHubReview(listener, pull, "dismissed", dismissal)
		requireAssessment("after-external-request-and-dismissal", &accepted, !ciOK, reason, pending...)
	}
	if ciOK {
		if mergeBeforeCompletion {
			f.landDeliveryPull(listener, "merged-while-review-waits", pull, true)
			f.waitForMergedReviewChecks(pull)
			requireAssessment("merged-while-ci-ok-queued", &accepted, false, reason, pending...)
			if state := f.readClose("close-held-while-ci-ok-queued", pull.issue); state.State != "open" || state.Disposition != nil {
				t.Fatalf("the protected merge closed %s while required ci-ok was queued: %+v", pull.issue, state)
			}
		} else {
			f.reviewPassGitHubReview(listener, pull, "submitted", composedPersonReview(pull.head, "approved", 814))
		}
		f.reviewPassChecks(listener, pull, []composedReviewCheck{{name: "ci-ok", state: "completed", conclusion: "success", id: 831}})
		testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "Dispatch to settle the same review after ci-ok", func() bool {
			view := f.workflow("settling-ci-ok", pull.issue)
			attempt := composedReviewAttemptAt(t, view, reviewer.start.Attempt)
			return attempt.PassStands && attempt.Report != nil && attempt.Report.ID == accepted.ID
		})
		reason, pending = "checks_complete", nil
	} else {
		f.reviewPassChecks(listener, pull, []composedReviewCheck{
			{name: "merge-window", state: "completed", conclusion: "success", id: 832},
			{name: "Dispatch verification", state: "queued", id: 833},
		})
		pending = []string{"Dispatch verification"}
	}
	requireAssessment("after-pending-required-check-concludes", &accepted, true, reason, pending...)
	if !t.Failed() {
		if ciOK {
			frame := requireOwner("owner-start-after-ci-ok-concludes")
			if mergeBeforeCompletion {
				f.reportOwnerAcceptanceAndObserveClose(pull, frame)
				if afterClose != nil {
					afterClose(f, pull.issue)
				}
			} else if _, read := f.pullObservations.Load(fmt.Sprintf("/dismissal-reads/review-%d", r.appApproval.ID)); !read {
				t.Fatal("Dispatch did not read the dismissed App review by its node ID")
			}
		}
		f.finish(starts, []report.Receipt{r.implementation, r.failure, second, accepted})
	}
}
func (f *composedOutside) waitForMergedReviewChecks(pull composedPull) {
	t := f.t
	t.Helper()
	db, err := pgx.Connect(t.Context(), f.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(t.Context())
	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "Dispatch to settle the pull merge before ci-ok concludes", func() bool {
		var settled bool
		err := db.QueryRow(t.Context(), `
			select exists(select from pull_request_heads
				where lower(repo) = $1 and number = $2 and head_sha = $3 and state = 'merged')
				and not exists(select from workflow_review_checks_owed where issue_key = $4)
				and not exists(select from check_states_owed where issue_key = $4 and due_at <= now())
		`, composedSourceRepo, pull.number, pull.head, pull.issue).Scan(&settled)
		if err != nil {
			t.Fatal(err)
		}
		return settled
	})
}

type composedOwnerAcceptance struct {
	shimwire.Prompt
	stream *shim
}

func (f *composedOutside) watchOwnerPrompts(issue string) <-chan composedOwnerAcceptance {
	t := f.t
	t.Helper()
	owner := f.home.architects[issue]
	if owner.session == "" {
		t.Fatalf("the issue's original architect has no registered session: %s", issue)
	}
	built := f.streams[f.home]
	built.mu.Lock()
	address := built.address
	built.mu.Unlock()
	stream := dialShim(t, address, owner.launch.BootToken)
	acceptance := make(chan composedOwnerAcceptance, 1)
	stream.serve(func() {
		for {
			line, err := stream.lines.ReadBytes('\n')
			if err != nil {
				return
			}
			message, err := shimwire.Decode(line)
			if err != nil {
				t.Errorf("decode the architect's frame: %v", err)
				return
			}
			switch frame := message.(type) {
			case shimwire.NegotiateProtocol:
				stream.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
			case shimwire.GetState:
				stream.answerState(frame.ID, stream.inTurn.Load())
			case shimwire.Prompt:
				stream.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: true})
				stream.send(shimwire.AgentStart{DeliveryID: frame.DeliveryID})
				if launch := frame.TaskLaunch; launch != nil && strings.Contains(launch.Task, "#"+composedReviewOwner+"@") {
					select {
					case acceptance <- composedOwnerAcceptance{Prompt: frame, stream: stream}:
					case <-t.Context().Done():
						return
					}
				} else {
					stream.send(shimwire.AgentEnd{})
					stream.send(shimwire.PromptResult{ID: frame.ID, AgentInvoked: true, Status: "completed"})
				}
			}
		}
	})
	return acceptance
}

func (f *composedOutside) observeOwnerAcceptance(label string, pull composedPull, review report.Receipt, prompts <-chan composedOwnerAcceptance) composedOwnerAcceptance {
	t := f.t
	t.Helper()
	owner := f.home.architects[pull.issue]
	f.workflow(label+"-awaited", pull.issue)
	var frame composedOwnerAcceptance
	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "the assigned architect to start acceptance on "+pull.issue, func() bool {
		select {
		case frame = <-prompts:
			return true
		default:
			return false
		}
	})
	view := f.workflow(label, pull.issue)
	slot := view.slot(t, composedReviewOwner)
	launch := frame.TaskLaunch
	if launch == nil || launch.Issue != pull.issue || launch.Task != slot.Key || launch.Attempt != slot.Attempt {
		t.Fatalf("the architect received the wrong task launch: got %+v want %+v", launch, slot)
	}
	attempt := composedReviewAttemptAt(t, view, launch.Attempt)
	if !slices.Contains(attempt.Inputs, composedReviewInput{Attempt: review.Run, Attests: true}) ||
		!attempt.launchedAt(composedWorkerStart{Launch: launch.Launch, Session: owner.session}, pull.head) {
		t.Fatalf("owner acceptance did not start under %s at %s with the authored review %s: %+v", owner.session, pull.head, review.ID, attempt)
	}
	status, body := f.home.d.request(http.MethodPost, "/legion/v1/claims/task", claim.TaskDeliveryRequest{
		BootCaller: claim.BootCaller{BootToken: owner.launch.BootToken}, Generation: owner.launch.Generation,
		DeliveryID: frame.DeliveryID, TaskLaunch: *launch,
	}, false)
	var received api.ClaimTaskResponse
	if status != http.StatusOK || json.Unmarshal(body, &received) != nil || received.DeliveryID != frame.DeliveryID {
		t.Fatalf("the assigned architect could not read the active acceptance delivery: HTTP %d %s", status, body)
	}
	composedCapture(t, f.name+"-"+label+"-delivery.json", map[string]any{
		"session": owner.session, "claim": owner.launch.Claim, "launch": launch, "review": review.ID,
		"head": pull.head, "delivery": frame.DeliveryID,
	})
	return frame
}

func (f *composedOutside) reportOwnerAcceptanceAndObserveClose(pull composedPull, frame composedOwnerAcceptance) {
	t := f.t
	t.Helper()
	launch := frame.TaskLaunch
	client, session := f.architectClient(composedTeam{rig: f.home, issue: pull.issue})
	start := composedWorkerStart{Attempt: launch.Attempt, Launch: launch.Launch}
	binding, err := composedReportBinding(frame.Message, start)
	if err != nil {
		t.Fatal(err)
	}
	if state := f.readClose("close-held-before-owner-acceptance", pull.issue); state.State != "open" || state.Disposition != nil {
		t.Fatalf("Dispatch closed %s before the assigned architect reported acceptance: %+v", pull.issue, state)
	}
	reportWrite := report.Submission{
		Launch: launch.Launch, BindingID: binding,
		Facts: report.Facts{Summary: "Accept the reviewed correction", Commit: pull.head, Verdict: "pass"},
	}
	key, err := dispatch.ForwardReportKey(pull.issue, launch.Attempt, reportWrite)
	if err != nil {
		t.Fatal(err)
	}
	body := f.callKeyedWith(client, "owner-acceptance-report", http.MethodPut,
		"/api/v2/issues/"+pull.issue+"/runs/"+launch.Attempt+"/reports", key, reportWrite, http.StatusOK)
	var receipt report.Receipt
	if err := json.Unmarshal(body, &receipt); err != nil || receipt.ID == "" ||
		!receipt.ForLaunch(pull.issue, launch.Attempt, launch.Launch, session) ||
		receipt.Commit != pull.head || receipt.Verdict != "pass" || receipt.Status == report.Historical {
		t.Fatalf("acceptance did not record the bound architect's pass: %s (%v)", body, err)
	}
	frame.stream.send(shimwire.AgentEnd{})
	frame.stream.send(shimwire.PromptResult{ID: frame.ID, AgentInvoked: true, Status: "completed"})

	var closed composedCloseState
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the daemon to request verified close after acceptance", func() bool {
		closed = f.readClose("automatic-verified-close", pull.issue)
		return closed.State == "closed"
	})
	actor := scratchActor{Kind: "session", ID: dispatch.DaemonSession(f.home.cfg.Project)}
	if closed.Disposition == nil || *closed.Disposition != "verified" || closed.Request == nil ||
		closed.Request.Outcome != "closed" || closed.Request.Issue != pull.issue || closed.Request.Actor != actor {
		t.Fatalf("the daemon did not record verified close for the accepted change: %+v", closed)
	}
	f.verifiedCloseEvent(pull.issue, closed.Request.RequestID, actor)
}

func composedReviewGitHub(t *testing.T, w http.ResponseWriter, req *http.Request, name string, repo *githubtest.GitRepo, observations *sync.Map) {
	g := rankWindowGitHub{t: t, repo: composedSourceRepo, base: repo.Head(t, "main"), pulls: make(map[int]rankWindowPull),
		requiredCheck: "Dispatch verification", reviewNodes: make(map[string]map[string]any),
		dismissalRead: func(id string) { observations.Store("/dismissal-reads/"+id, true) }}
	if strings.HasPrefix(name, "review-pass-ci-ok") {
		g.requiredCheck = "ci-ok"
	}
	prefix := "/repos/" + composedSourceRepo + "/pulls/"
	observations.Range(func(key, value any) bool {
		path := key.(string)
		number, err := strconv.Atoi(strings.TrimPrefix(path, prefix))
		if err != nil {
			return true
		}
		pull := value.(map[string]any)
		head, base := pull["head"].(map[string]any), pull["base"].(map[string]any)
		sha, state := head["sha"].(string), strings.ToUpper(pull["state"].(string))
		if pull["merged"] == true {
			state = "MERGED"
		}
		checkRuns, _ := observations.Load("/repos/" + composedSourceRepo + "/commits/" + sha + "/check-runs")
		runs, _ := checkRuns.(map[string]any)
		source, _ := runs["check_runs"].([]map[string]any)
		checks := make([]any, 0, len(source))
		for _, run := range source {
			checks = append(checks, map[string]any{"__typename": "CheckRun", "name": run["name"], "databaseId": run["id"],
				"status": strings.ToUpper(run["status"].(string)), "conclusion": strings.ToUpper(run["conclusion"].(string)),
				"startedAt": run["started_at"], "completedAt": run["completed_at"],
				"checkSuite": map[string]any{"app": map[string]any{"databaseId": run["app"].(map[string]any)["id"]}}})
		}
		reviews := []map[string]any{}
		var decision any
		observations.Range(func(key, value any) bool {
			if strings.HasPrefix(key.(string), path+"/opinion/") {
				review := value.(map[string]any)
				reviews = append(reviews, review)
				if review["state"] == "CHANGES_REQUESTED" ||
					decision == nil && review["state"] == "APPROVED" && review["commit"].(map[string]string)["oid"] == sha {
					decision = review["state"]
				}
			}
			return true
		})
		for _, review := range reviews {
			node := maps.Clone(review)
			node["pullRequest"] = map[string]any{"number": number, "headRefOid": sha, "reviewDecision": decision,
				"repository": map[string]string{"nameWithOwner": g.repo}}
			g.reviewNodes[review["id"].(string)] = node
		}
		fields := map[string]any{"state": state, "updatedAt": pull["updated_at"], "reviewDecision": decision, "reviews": nil,
			"fullDatabaseId": pull["id"], "repository": map[string]any{"fullDatabaseId": base["repo"].(map[string]any)["id"]},
			"baseRefOid": g.base, "baseRef": map[string]any{"target": map[string]string{"oid": g.base}},
			"reviewRequests":           map[string]int{"totalCount": 0},
			"latestOpinionatedReviews": map[string]any{"pageInfo": map[string]bool{"hasNextPage": false}, "nodes": reviews},
			"readinessHead": map[string]any{"commit": map[string]string{"oid": sha}, "contexts": map[string]any{
				"totalCount": len(checks), "pageInfo": map[string]bool{"hasNextPage": false}, "nodes": checks}}}
		if state == "OPEN" {
			merge, err := repo.PreviewMerge(g.base, sha, pull["updated_at"].(string))
			if err != nil {
				t.Errorf("make the potential merge of %s into %s: %v", sha, g.base, err)
				return false
			}
			fields["potentialMergeCommit"] = map[string]any{"oid": merge, "readinessMerge": nil,
				"parents": map[string]any{"nodes": []map[string]string{{"oid": g.base}, {"oid": sha}}}}
		}
		g.pulls[number] = rankWindowPull{Number: number, Head: sha, HeadRef: head["ref"].(string), BaseRef: base["ref"].(string), fields: fields}
		return true
	})
	g.serve(w, req)
}

type composedReviewCheck struct {
	name, state, conclusion string
	id                      int
}

func (f *composedOutside) reviewPassChecks(listener *statesListener, pull composedPull, checks []composedReviewCheck) {
	f.t.Helper()
	now := time.Now().UTC()
	repo := map[string]any{"id": 81, "full_name": composedSourceRepo, "name": "source",
		"default_branch": "main", "owner": map[string]string{"login": "example-org"}}
	runs := make([]map[string]any, 0, len(checks))
	var deliveries []string
	for _, check := range checks {
		app := map[string]any{"id": 15368, "slug": "github-actions"}
		run := map[string]any{
			"id": check.id, "name": check.name, "head_sha": pull.head, "status": check.state,
			"conclusion": check.conclusion, "started_at": now.Format(time.RFC3339Nano),
			"html_url": fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", composedSourceRepo, check.id+1000, check.id),
			"app":      app, "pull_requests": []map[string]any{{"number": pull.number}},
			"check_suite": map[string]any{"id": check.id + 100, "head_branch": pull.branch, "head_sha": pull.head, "created_at": now.Format(time.RFC3339Nano)},
			"output":      map[string]any{"title": nil, "summary": nil},
		}
		action := "created"
		if check.state == "completed" {
			action = "completed"
			run["completed_at"] = now.Format(time.RFC3339Nano)
		}
		runs = append(runs, run)
		f.pullObservations.Store("/repos/"+composedSourceRepo+"/commits/"+pull.head+"/check-runs",
			map[string]any{"total_count": len(runs), "check_runs": slices.Clone(runs)})
		delivery := fmt.Sprintf("%s-check-%d-%s", f.name, check.id, check.state)
		listener.postAs("check_run", delivery, map[string]any{
			"action": action, "repository": repo, "sender": map[string]string{"login": "github-actions[bot]", "type": "Bot"},
			"check_run": run, "installation": map[string]int{"id": 1},
		})
		deliveries = append(deliveries, delivery)
	}
	awaitCIApplied(f.t, f.board.database, deliveries)
	composedCapture(f.t, fmt.Sprintf("%s-checks-%s.json", f.name, checks[0].state), runs)
	conn, err := pgx.Connect(f.t.Context(), f.board.database)
	if err != nil {
		f.t.Fatal(err)
	}
	defer conn.Close(f.t.Context())
	persisted := make([]json.RawMessage, 0, len(checks))
	for _, check := range checks {
		var row json.RawMessage
		err := conn.QueryRow(f.t.Context(), `
			select jsonb_build_object('repository', repo, 'head', head_sha, 'run', check_run_id,
				'name', name, 'status', status, 'conclusion', conclusion, 'delivery', delivery)
			from ci_check_runs where repo = $1 and head_sha = $2 and check_run_id = $3
				and name = $4 and status = $5 and conclusion = $6
		`, composedSourceRepo, pull.head, check.id, check.name, check.state, check.conclusion).Scan(&row)
		if err != nil {
			f.t.Fatalf("Dispatch lacks check %s/%d at pull %d head %s in state %s/%s: %v",
				check.name, check.id, pull.number, pull.head, check.state, check.conclusion, err)
		}
		persisted = append(persisted, row)
	}
	composedCapture(f.t, fmt.Sprintf("%s-check-records-%s.json", f.name, checks[0].state), persisted)
}

func composedReviewFailure(t *testing.T, name string, checkGitHubReviews bool) composedFailedReview {
	t.Helper()
	receipt := func(phase string) {
		if name == "review-pass-first" {
			composedReviewPhase(t, phase, 0)
		}
	}
	var dispatchEnv []string
	var windowRemote string
	if checkGitHubReviews {
		window := &rankWindow{t: t, server: t.TempDir()}
		windowRemote = filepath.Join(window.server, filepath.FromSlash(composedSourceRepo)+".git")
		if err := os.MkdirAll(filepath.Dir(windowRemote), 0o755); err != nil {
			t.Fatal(err)
		}
		dispatchEnv = []string{
			"DISPATCH_APP_ID=1",
			"DISPATCH_MERGE_WINDOW_REPOS=" + composedSourceRepo,
			"DISPATCH_MERGE_WINDOW_WORKER_URL=" + window.startWorker(),
		}
	}
	receipt("scratch-services-start")
	reviews := new(githubReviews)
	f := newComposedOutsideOn(t, name, func(w http.ResponseWriter, req *http.Request) bool {
		if !checkGitHubReviews && stepReaderGitHub(w, req) {
			return true
		}
		if !strings.HasPrefix(req.URL.Path, "/repos/"+composedSourceRepo+"/pulls/") || !strings.HasSuffix(req.URL.Path, "/reviews") {
			return false
		}
		if req.Method == http.MethodPost && req.Header.Get("Authorization") != "Bearer "+workflowAppToken {
			http.Error(w, "Only the review App may post a review here.", http.StatusForbidden)
			return true
		}
		return reviews.serve(w, req)
	}, true, dispatchEnv...)
	receipt("scratch-dispatch-started")
	if windowRemote != "" {
		if err := os.Symlink(f.gitHome.Dir(), windowRemote); err != nil {
			t.Fatal(err)
		}
	}
	issue := f.issue(f.home, "Review pass witness", "backlog", "")
	var listenerEnv []string
	var reviewTransport *composedReviewTransport
	if name == "review-pass-first" {
		listenerEnv = []string{"ENVOY_GITHUB_BODIES=on", "ENVOY_API_TOKEN=" + composedReviewListenerToken,
			"ENVOY_SESSION_LIVE_WINDOW=" + composedReviewLiveWindow.String()}
	}
	listener := f.deliveryListener(listenerEnv...)
	if name == "review-pass-first" {
		reviewTransport = setComposedReviewTransport(f, listener)
	}
	receipt("listener-started")
	activateCILaneLongAgo(t, f.board.database)
	f.pullObservations.Store("/repos/"+composedSourceRepo+"/collaborators/fixture-writer/permission",
		map[string]any{"permission": "write", "user": map[string]string{"login": "fixture-writer"}})
	f.workerRuntimes[f.home].ScriptPodRepository(f.home.architectToken(issue.Key), composedSourceRepo)
	f.home.boot()
	var ownerPrompts <-chan composedOwnerAcceptance
	if checkGitHubReviews {
		f.admitWithApprovedSpec(f.home, issue)
		if name != "review-pass-first" {
			ownerPrompts = f.watchOwnerPrompts(issue.Key)
		}
	}
	receipt("issue-admitted")
	branch := claim.IssueBranch(issue.Key)
	if name == "review-pass-first" {
		branch = string(f.home.roleToken(issue.Key, claim.RoleReviewer))
	}
	pull := f.openDeliveryPull(listener, issue.Key, branch, "main")
	f.reviewPassRequireMergeWindow(pull)
	db, err := pgx.Connect(t.Context(), f.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(t.Context())
	testwait.Eventually(t, "Dispatch to store the opened pull's head", func() bool {
		var stored bool
		err := db.QueryRow(t.Context(), `select exists (
			select 1 from pull_request_heads where lower(repo) = $1 and number = $2 and head_sha = $3
				and state = 'open' and (not $4 or issue_key = $5)
		)`, composedSourceRepo, pull.number, pull.head, checkGitHubReviews, issue.Key).Scan(&stored)
		if err != nil {
			t.Fatal(err)
		}
		return stored
	})
	receipt("pull-attributed")
	build := composedOutsideTask("a")
	build["repository"], build["pull_request"], build["merges"] = composedSourceRepo, pull.number, true
	technical := composedTaskAs("review", "reviewer")
	technical["attests"] = []string{"a"}
	owner := composedTaskAs(composedReviewOwner, "acceptance")
	owner["agent"], owner["attests"] = "owner", []string{"review"}
	if checkGitHubReviews {
		team := f.planTeam(f.home, issue.Key)
		plan := f.publishPlan("review-pass-plan-document", team, issue.Key, composedPlanMarkdown("a", "review", composedReviewOwner))
		f.selectAs("review-pass-selected-plan", team, issue.Key, uuid.NewString(),
			composedPlanBody("owner", plan, 1, build, technical, owner), http.StatusOK)
	} else {
		plan := f.document(issue.Key, "a", "review", composedReviewOwner)
		f.ownerPlan("review-pass-selected-plan", issue.Key, plan, 1, build, technical, owner)
		f.admitWithApprovedSpec(f.home, issue)
		if !slices.ContainsFunc(f.workflow("bound-pull", issue.Key).PullRequests, func(observed composedOutsidePull) bool {
			return observed.Repository == composedSourceRepo && observed.Number == pull.number && observed.Head == pull.head
		}) {
			t.Fatalf("the selected plan did not bind %s#%d at head %s", composedSourceRepo, pull.number, pull.head)
		}
		ownerPrompts = f.watchOwnerPrompts(issue.Key)
	}
	receipt("plan-selected")
	work := f.worker(f.home, issue.Key, claim.RoleImplementer)
	f.assertStart(work, issue.Key, f.workflow("first-implementation", issue.Key).slot(t, "a"))
	implementation := f.submitWorkerReport(work, composedWorkerReportInput{AwaitNextTask: true,
		Facts: report.Facts{Summary: "Work proposed for review", Commit: pull.head, Body: `{}`, PullRequest: pull.result()}})
	receipt("implementation-reported")
	reviewer := f.worker(f.home, issue.Key, claim.RoleReviewer)
	firstReview := f.workflow("first-review", issue.Key)
	f.assertStart(reviewer, issue.Key, firstReview.slot(t, "review"))
	receipt("reviewer-started")

	var appApproval githubReviewAnswer
	if checkGitHubReviews {
		if attempt := composedReviewAttemptAt(t, firstReview, reviewer.start.Attempt); !attempt.launchedAt(reviewer.start, pull.head) {
			t.Fatalf("the first live reviewer did not launch at %s: %+v", pull.head, attempt)
		}
		appApproval = f.reviewPassAppApproval(reviewer, pull)
		f.reviewPassGitHubReview(listener, pull, "submitted", appApproval)
		before := f.workflow("after-app-approval", issue.Key)
		if a := composedReviewAttemptAt(t, before, reviewer.start.Attempt); a.Report != nil || a.PassStands ||
			before.slot(t, composedReviewOwner).Ready || before.slot(t, "a").Attempt != work.start.Attempt {
			t.Fatalf("the review App approval settled an unreported review: %+v", a)
		}
	}
	receipt("app-review-observed")
	failed := f.submitWorkerReport(reviewer, composedWorkerReportInput{AwaitNextTask: name != "review-pass-first",
		Facts: report.Facts{Summary: "Fix the missing widget case", Commit: pull.head, Verdict: "fail", FailedTasks: []string{"a"}, Body: `{"finding":"No widget case"}`}})
	label := "after-authored-failure"
	if checkGitHubReviews {
		f.reviewPassGitHubReview(listener, pull, "submitted", composedPersonReview(pull.head, "approved", 812))
		label = "after-person-approval"
	}
	after := f.workflow(label, issue.Key)
	outcome := composedReviewAttemptAt(t, after, reviewer.start.Attempt)
	if outcome.Report == nil || outcome.Report.ID != failed.ID || outcome.Report.Verdict != "fail" || outcome.Report.Commit != pull.head ||
		outcome.Decision != "fail" || outcome.PassStands || after.slot(t, composedReviewOwner).Ready || after.slot(t, composedReviewOwner).Attempt != "" {
		t.Fatalf("the authored failure did not retain its original verdict or held acceptance: %+v", outcome)
	}
	receipt("authored-failure-stood")
	next := f.nextWorkerDelivery(work)
	returned := f.workflow("returned-implementation", issue.Key)
	f.assertStart(next, issue.Key, returned.slot(t, "a"))
	if next.start.Attempt == work.start.Attempt || !slices.Contains(composedReviewAttemptAt(t, returned, next.start.Attempt).Findings, failed.ID) {
		t.Fatalf("the returned implementer did not receive the failed review receipt %s under a new attempt", failed.ID)
	}
	return composedFailedReview{fixture: f, listener: listener, reviewTransport: reviewTransport, pull: pull, work: work, review: reviewer,
		next: next, implementation: implementation, failure: failed, appApproval: appApproval, ownerPrompts: ownerPrompts}
}

func (f *composedOutside) reviewPassRequireMergeWindow(pull composedPull) {
	f.t.Helper()
	conn, err := pgx.Connect(f.t.Context(), f.board.database)
	if err != nil {
		f.t.Fatal(err)
	}
	defer conn.Close(f.t.Context())
	tag, err := conn.Exec(f.t.Context(), `update merge_window_repositories set required_checks = array['merge-window'] where repo = $1`, composedSourceRepo)
	if err != nil || tag.RowsAffected() != 1 {
		f.t.Fatalf("configure the isolated pull %d's required merge-window check: %s, %v", pull.number, tag, err)
	}
}

func (f *composedOutside) reviewPassAppApproval(reviewer composedWorker, pull composedPull) githubReviewAnswer {
	f.t.Helper()
	const body = "Reviewed this implementation at its original head."
	if err := reviewer.input.Encode(composedWorkerReportInput{Review: &composedWorkerReviewInput{
		GitHub: f.home.github, Path: pull.path() + "/reviews", Head: pull.head, Body: body,
	}}); err != nil {
		f.t.Fatal(err)
	}
	submitted := reviewer.read(f.t).Review
	if submitted == nil || submitted.ID == 0 || submitted.CommitID != pull.head {
		f.t.Fatalf("the registered reviewer did not post the App approval at %s: %+v", pull.head, submitted)
	}
	status, answer := dispatchAnswerWith(f.t, f.home.github, http.MethodGet, pull.path()+"/reviews", nil, func(*http.Request) {})
	var reviews []githubReviewAnswer
	if status != http.StatusOK || json.Unmarshal(answer, &reviews) != nil || len(reviews) != 1 {
		f.t.Fatalf("the GitHub stand-in did not return its one posted review: HTTP %d %s", status, answer)
	}
	review := reviews[0]
	if review.ID != submitted.ID || review.CommitID != pull.head || review.User.Login != reviewAppLogin ||
		review.State != "APPROVED" || review.Body != body || review.SubmittedAt.IsZero() {
		f.t.Fatalf("the posted App approval differs from the registered reviewer's submission: %+v", review)
	}
	composedCapture(f.t, f.name+"-app-approval.json", review)
	return review
}

func composedPersonReview(head, state string, id int64) githubReviewAnswer {
	review := githubReviewAnswer{ID: id, CommitID: head, State: state, Body: "Independent repository review.",
		SubmittedAt: time.Now().UTC()}
	review.User.Login = "fixture-writer"
	return review
}

func (f *composedOutside) reviewPassGitHubReview(listener *statesListener, pull composedPull, action string, review githubReviewAnswer) {
	f.t.Helper()
	actorType := "User"
	if review.User.Login == reviewAppLogin {
		actorType = "Bot"
	}
	delivery := f.postComposedGitHubReview(f.t, listener, pull, action, review, actorType)
	db, err := pgx.Connect(f.t.Context(), f.board.database)
	if err != nil {
		f.t.Fatal(err)
	}
	defer db.Close(f.t.Context())
	testwait.WithinPolling(f.t, 20*time.Second, testwait.Poll, "Dispatch to store the exact GitHub review "+delivery, func() bool {
		var observed bool
		err := db.QueryRow(f.t.Context(), `select exists (
			select from pull_request_reviews where repo = $1 and number = $2 and reviewer = $3
				and review_id = $4 and state = $5 and commit_sha = $6
		) and exists (
			select from applied_deliveries where delivery_id = $7 and effect = 'merge_window'
		)`, composedSourceRepo, pull.number, strings.TrimSuffix(review.User.Login, "[bot]"),
			review.ID, strings.ToUpper(review.State), review.CommitID, delivery).Scan(&observed)
		if err != nil {
			f.t.Fatal(err)
		}
		return observed
	})
}

func (f *composedOutside) postComposedGitHubReview(t *testing.T, listener *statesListener, pull composedPull, action string, review githubReviewAnswer, actorType string) string {
	t.Helper()
	actor := map[string]any{"login": review.User.Login, "type": actorType, "id": 43}
	if actorType == "Bot" {
		actor["id"] = 44
		if review.User.Login == reviewAppLogin {
			actor["id"] = 1
		}
	}
	delivery := fmt.Sprintf("%s-review-%s-%d", f.name, action, review.ID)
	nodeID := fmt.Sprintf("review-%d", review.ID)
	envelope := map[string]any{
		"action": action, "pull_request": maps.Clone(pull.object), "sender": actor,
		"repository":   map[string]any{"id": 81, "full_name": composedSourceRepo, "name": "source", "default_branch": "main", "owner": map[string]string{"login": "example-org"}},
		"installation": map[string]int{"id": 1},
		"review": map[string]any{"id": review.ID, "node_id": nodeID, "state": strings.ToLower(review.State),
			"commit_id": review.CommitID, "submitted_at": review.SubmittedAt.Format(time.RFC3339Nano),
			"user": actor, "author_association": "COLLABORATOR", "body": review.Body},
	}
	f.pullObservations.Store(pull.path()+"/opinion/"+review.User.Login, map[string]any{"id": nodeID, "databaseId": review.ID,
		"state": strings.ToUpper(review.State), "submittedAt": review.SubmittedAt,
		"author": map[string]string{"login": review.User.Login}, "commit": map[string]string{"oid": review.CommitID}})
	hook := &statesListener{t: t, base: listener.base}
	hook.postAs("pull_request_review", delivery, envelope, statesHookTarget{kind: "integration", id: 1})
	composedCapture(t, delivery+".json", envelope)
	return delivery
}

func postComposedReviewNotice(t *testing.T, r composedFailedReview, review githubReviewAnswer, actorType string) int64 {
	t.Helper()
	delivery := r.fixture.postComposedGitHubReview(t, r.listener, r.pull, "submitted", review, actorType)
	composedReviewPhase(t, "signed-webhook-accepted", 0)
	event := attributedComposedReview(t, r, review, actorType, delivery)
	composedReviewPhase(t, "exact-review-attributed", 0)
	return event
}

func replayComposedReviewNotice(t *testing.T, r composedFailedReview, review githubReviewAnswer, actorType string, event int64, mailboxes ...composedReviewMailbox) {
	t.Helper()
	delivery := r.fixture.postComposedGitHubReview(t, r.listener, r.pull, "submitted", review, actorType)
	if replay := attributedComposedReview(t, r, review, actorType, delivery); replay != event {
		t.Fatal("replaying the signed review changed its Dispatch event identity")
	}
	replayComposedReviewHint(t, r, event)
	testwait.WithinPolling(t, 5*time.Second, testwait.Poll, "the acknowledged review to leave the outbox", func() bool {
		var pending bool
		err := r.fixture.home.pool.QueryRow(t.Context(), `select exists (select 1 from outbox
			where kind = $1 and payload->'github_review'->>'source_event' = $2)`,
			record.OutboxKindGitHubReviewNotice, strconv.FormatInt(event, 10)).Scan(&pending)
		if err != nil {
			t.Fatal(err)
		}
		return !pending
	})
	info, err := r.reviewStream.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var publications int
	for sequence := max(r.reviewFrom, info.State.FirstSeq); sequence <= info.State.LastSeq; sequence++ {
		stored, err := r.reviewStream.GetMsg(t.Context(), sequence)
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(stored.Subject, idleRigAgentSubjectPrefix) &&
			!strings.HasPrefix(stored.Subject, notify.RoleTopicPrefix) {
			continue
		}
		var envelope listenerwire.Envelope
		if json.Unmarshal(stored.Data, &envelope) == nil && envelope.Source == "agent" &&
			strings.Contains(envelope.Payload, review.Body) {
			publications++
		}
	}
	if publications != 1 {
		t.Fatalf("review %d left %d Envoy publications after the webhook and its Dispatch event were replayed; want exactly one", review.ID, publications)
	}
	composedReviewPhase(t, "one-review-publication-after-replay", 0)
	for _, mailbox := range mailboxes {
		mailbox.requireQuiet(t)
	}
	composedReviewPhase(t, "same-event-after-replay", 0)
}

func replayComposedReviewHint(t *testing.T, r composedFailedReview, event int64) {
	t.Helper()
	f := r.fixture
	subject := "notifications.dispatch.issue." + f.home.cfg.Project + "." + r.pull.issue + "." + wireevents.GitHubReviewSubmittedEvent
	info, err := r.reviewStream.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var hint *jetstream.RawStreamMsg
	for sequence := info.State.LastSeq; sequence >= max(info.State.FirstSeq, 1) && hint == nil; sequence-- {
		stored, err := r.reviewStream.GetMsg(t.Context(), sequence)
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		var envelope listenerwire.Envelope
		if stored.Subject == subject && json.Unmarshal(stored.Data, &envelope) == nil && envelope.Source == "dispatch" &&
			envelope.EventID == "dispatch-"+strconv.FormatInt(event, 10) {
			hint = stored
		}
	}
	if hint == nil {
		t.Fatalf("Dispatch published no notification of review event %d on %s", event, subject)
	}
	ack, err := workflowJetStream(t, f.board.natsURL).Publish(t.Context(), hint.Subject, hint.Data)
	if err != nil {
		t.Fatal(err)
	}
	consumer, err := r.reviewStream.Consumer(t.Context(), consumernames.DaemonConsumerName(f.home.cfg.Project, consumernames.DaemonDispatch))
	if err != nil {
		t.Fatal(err)
	}
	testwait.WithinPolling(t, 9*time.Second, testwait.Poll, "the daemon to settle the replayed notification of review event "+strconv.FormatInt(event, 10), func() bool {
		info, err := consumer.Info(t.Context())
		return err == nil && info.AckFloor.Stream >= ack.Sequence
	})
	composedReviewPhase(t, "dispatch-event-replayed-to-daemon", ack.Sequence)
}

func attributedComposedReview(t *testing.T, r composedFailedReview, review githubReviewAnswer, actorType, delivery string) int64 {
	t.Helper()
	db, err := pgx.Connect(t.Context(), r.fixture.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(t.Context())
	var eventID int64
	var raw []byte
	testwait.WithinPolling(t, 9*time.Second, testwait.Poll, "Dispatch to attribute the signed review "+delivery, func() bool {
		err := db.QueryRow(t.Context(), `select e.id, e.payload from github_review_intake i join events e on e.id = i.event_id
			where i.repo = $1 and i.number = $2 and i.review_id = $3 and i.review->>'delivery_id' = $4
			and e.issue_key = $5 and e.type = $6`,
			composedSourceRepo, r.pull.number, review.ID, delivery, r.pull.issue, wireevents.GitHubReviewSubmittedEvent).Scan(&eventID, &raw)
		if err != nil && err != pgx.ErrNoRows {
			t.Fatal(err)
		}
		return err == nil
	})
	var fact wireevents.GitHubReviewSubmitted
	if err := json.Unmarshal(raw, &fact); err != nil || fact.ReviewID != review.ID || fact.Branch != r.pull.branch ||
		fact.AuthorType != actorType || fact.Author != review.User.Login || fact.State != strings.ToUpper(review.State) ||
		fact.ReviewedCommit != review.CommitID || fact.WebhookHead != r.pull.head || fact.Body != "" {
		t.Fatalf("Dispatch did not attribute the exact private review metadata for %d: %v", review.ID, err)
	}
	return eventID
}

// awaitCIApplied waits until Dispatch's CI intake has applied each delivery, and fails the test
// where it parked one. Its first home, forward_count_live_test.go, went with the daemon's GitHub
// reads; this proof's CI evidence still goes through Dispatch's own intake.
func awaitCIApplied(t *testing.T, database string, deliveries []string) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), database)
	if err != nil {
		t.Fatalf("connect to Dispatch's database: %v", err)
	}
	defer conn.Close(context.Background())
	type applied struct{ applied, parked int }
	got := testwait.Until(t, "Dispatch's CI intake to apply "+strings.Join(deliveries, ", "), func() (applied, bool) {
		var read applied
		err := conn.QueryRow(t.Context(), `select
			(select count(distinct a.delivery_id) from applied_deliveries a
				where a.delivery_id = any($1) and a.effect like 'ci\_%'
				and not exists (select 1 from ci_event_held h where h.delivery_id = a.delivery_id and h.effect = a.effect)),
			(select count(*) from ci_event_parked p where p.delivery = any($1))`, deliveries).Scan(&read.applied, &read.parked)
		return read, err == nil && (read.applied == len(deliveries) || read.parked > 0)
	})
	if got.parked > 0 {
		t.Fatalf("Dispatch's CI intake parked %d of the deliveries %v; see ci_event_parked in its database", got.parked, deliveries)
	}
}
