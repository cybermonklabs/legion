package mergewindow_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/githubapp"
	"github.com/cybermonklabs/legion/dispatch/internal/githubapp/githubapptest"
	"github.com/cybermonklabs/legion/dispatch/internal/mergewindow"
	"github.com/cybermonklabs/legion/dispatch/internal/mergewindow/mergewindowtest"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/githubtest"
	"github.com/cybermonklabs/legion/internal/testkit/logtest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/checknames"
)

// A refused publication read cannot preserve an unrecorded success over a known hold or a
// could-not-judge conclusion whose facts have been missing for their bound.
func TestAnUnreadPublicationCannotPreventAConservativeFailure(t *testing.T) {
	for _, factsUnread := range []bool{false, true} {
		t.Run(fmt.Sprintf("current facts unread %t", factsUnread), func(t *testing.T) {
			x := newPair(t)
			x.h.Evaluator.FactWait = -1
			h := x.h
			h.Approve(2, x.q)
			h.Pass()
			h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: x.p, Conclusion: "success", LoseResponse: true})
			h.Settle(2, x.q, "ci-ok")
			h.Pass()
			unrecorded := requireLatestPublication(t, h, x.p, "success", freeTitle(1))
			h.Settle(2, x.q)
			want := "failure"
			if factsUnread {
				want = "action_required"
				load := h.Evaluator.Load
				h.Evaluator.Load = func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
					s, err := load(ctx, repo, now)
					s.Unread = "base read failed"
					return s, err
				}
			}
			h.GitHub.RefusePublicationReads(http.StatusBadGateway, 1)
			h.Pass()
			latest, ok := h.GitHub.LatestCheckRun(x.p)
			if !ok || latest.ID <= unrecorded.ID || latest.Conclusion != want {
				t.Fatalf("failed publication read left %+v over %+v, want a new %s", latest, unrecorded, want)
			}
			if !factsUnread && latest.Title != "Held by #2" {
				t.Fatalf("known conflict failure lost its holder: %+v", latest)
			}
			if factsUnread && !strings.HasPrefix(latest.Title, "Not judged: ") {
				t.Fatalf("unread facts produced something other than Not judged: %+v", latest)
			}
		})
	}
}

func TestAnUnreadPublicationStillPreservesTheConfirmedQueueStay(t *testing.T) {
	s := newStay(t, false)
	h := s.h
	h.Issue("ACME-1", "ACME", 2, "0045")
	// Refuse P's patch and its publication read: P's rank change changes only P's summary, since
	// P ranks below Q and its queue place holds nobody.
	h.GitHub.RefuseWrites(http.MethodPatch, http.StatusBadGateway, 1)
	h.Pass()
	s.failQueueRead(t)
	h.GitHub.RefusePublicationReads(http.StatusBadGateway, 1)
	h.Clock.Advance(time.Minute)
	reads := h.GitHub.PublicationReads()
	h.Pass()
	if h.GitHub.PublicationReads() <= reads {
		t.Fatal("the queue-stay control never exercised the refused publication read")
	}
	s.requireKept(t, "queue and publication unread")
	latest := requireLatestPublication(t, h, s.p, "success", queuedTitle(1))
	if latest.ID != s.run.ID {
		t.Fatalf("unread queue/publication replaced the confirmed stay: %+v -> %+v", s.run, latest)
	}
}

// A repository earlier in the pass may consume its read deadline. That elapsed time must not
// cancel the next repository's independent observation before it even makes its first read.
func TestEachRepositoryGetsItsOwnPublicationObservationDeadline(t *testing.T) {
	x := newPair(t)
	h := x.h
	h.Approve(2, x.q)
	h.Pass()
	h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: x.p, Conclusion: "success", LoseResponse: true})
	h.Settle(2, x.q, "ci-ok")
	h.Pass()
	unrecorded := requireLatestPublication(t, h, x.p, "success", freeTitle(1))
	h.Clock.Advance(time.Minute)
	load := h.Evaluator.Load
	h.Evaluator.Repos = []string{"o/paced", "o/r"}
	h.Evaluator.Load = func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
		if repo == "o/paced" {
			h.Clock.Advance(mergewindow.PassInterval)
			return mergewindow.Snapshot{Repo: repo}, nil
		}
		return load(ctx, repo, now)
	}
	before := h.GitHub.PublicationReads()
	h.Pass()
	if h.GitHub.PublicationReads() == before {
		t.Error("the second repository's observation expired before reaching GitHub")
	}
	var id int64
	var confirmed bool
	if err := h.Store.Pool.QueryRow(t.Context(), `select check_run_id, confirmed from merge_window_verdicts where repo = $1 and head_sha = $2`,
		mergewindowtest.Repo, x.p).Scan(&id, &confirmed); err != nil || id != unrecorded.ID || !confirmed {
		t.Fatalf("the second repository never confirmed its own current publication: posted run %d confirmed %t (%v), want the observed run %d confirmed",
			id, confirmed, err, unrecorded.ID)
	}
}

// The trigger is an observable write counter, not an assertion about a private flag. Its first
// count proves it sees the same pass invalidation/completion writes that a hot wake would make.
func TestANonSubjectIntentSleepsUntilExactHeadReentry(t *testing.T) {
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprintf("changes requested in the snapshot %t", refused), func(t *testing.T) {
			x := newPair(t)
			h := x.h
			h.Approve(2, x.q)
			h.Pass()
			h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: x.p, Conclusion: "success", LoseResponse: true})
			h.Settle(2, x.q, "ci-ok")
			h.Pass()
			unrecorded := requireLatestPublication(t, h, x.p, "success", freeTitle(1))
			publicationSQL(t, h, `create table publication_pass_events (event integer);
				create function count_publication_pass() returns trigger language plpgsql as $$
				begin insert into publication_pass_events values (1); return new; end $$;
				create trigger count_publication_pass after insert or update on merge_window_passes
				for each row execute function count_publication_pass()`)
			isRefused := refused
			if refused {
				load := h.Evaluator.Load
				h.Evaluator.Load = func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
					s, err := load(ctx, repo, now)
					for i := range s.PullRequests {
						if p := &s.PullRequests[i]; p.Number == 1 && isRefused && p.GitHubReadiness != nil {
							o := *p.GitHubReadiness
							o.Review = "CHANGES_REQUESTED"
							p.GitHubReadiness = &o
						}
					}
					return s, err
				}
			} else {
				h.Dismiss(1)
			}
			h.Pass()
			countPasses := func() int {
				var count int
				if err := h.Store.Pool.QueryRow(t.Context(), `select count(*) from publication_pass_events`).Scan(&count); err != nil {
					t.Fatal(err)
				}
				return count
			}
			before, reads := countPasses(), h.GitHub.PublicationReads()
			if before == 0 {
				t.Fatal("the pass-write counter did not observe the eligibility transition")
			}
			h.Pass()
			h.Clock.Advance(mergewindow.PassInterval)
			h.Pass()
			if after := countPasses(); after != before {
				t.Errorf("a non-subject intent reran completed work on wakes: pass writes %d -> %d", before, after)
			}
			if h.GitHub.PublicationReads() != reads {
				t.Error("a non-subject head caused publication traffic")
			}
			var retained int
			if err := h.Store.Pool.QueryRow(t.Context(), `select count(*) from merge_window_post_attempts where head_sha=$1 and unresolved`, x.p).Scan(&retained); err != nil || retained != 1 {
				t.Fatalf("exact-head uncertainty was discarded instead of deferred: count=%d err=%v", retained, err)
			}
			isRefused = false
			if !refused {
				h.Approve(1, x.p)
			}
			h.Settle(2, x.q)
			h.Pass()
			latest := requireLatestPublication(t, h, x.p, "failure", "Held by #2")
			if latest.ID <= unrecorded.ID || h.GitHub.PublicationReads() <= reads {
				t.Fatalf("the retained exact head did not resume observation and correction: %+v", latest)
			}
		})
	}
}

// This transport makes the two valid HTTP request timestamps distinct without sleeping or
// changing production clocks. It models an older request whose acceptance is delayed.
type completedAtTransport struct{ at time.Time }

func (c completedAtTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/check-runs") {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		_ = r.Body.Close()
		body["completed_at"] = c.at.Format(time.RFC3339)
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		r = r.Clone(r.Context())
		r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(raw)), int64(len(raw))
	}
	return http.DefaultTransport.RoundTrip(r)
}

// GitHub documents filter=latest in completed_at order, not acceptance/id order. This fake
// regression is not hosted required-check evidence. It proves the observer does not call a
// response complete while an already accepted, later-created write is absent from that filter.
func TestACompletionFilteredReadDoesNotConfirmAnUnseenLateCreate(t *testing.T) {
	x := newPair(t)
	h := x.h
	h.Approve(2, x.q)
	h.Settle(2, x.q, "ci-ok")
	older := time.Now().UTC().Add(-time.Hour)
	old := h.Evaluator
	old.GitHub = h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: completedAtTransport{older}}),
		githubapptest.WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(t)))
	arrived, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: x.p, Conclusion: "success", Before: func() { close(arrived); <-release }})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { defer close(done); old.Pass(ctx) }()
	testwait.Receive(t, "the older completed request before acceptance", arrived)
	var terminated bool
	if err := h.Store.Pool.QueryRow(t.Context(), `select pg_terminate_backend(pid) from pg_locks
		where locktype='advisory' and database=(select oid from pg_database where datname=current_database())
		and classid=$1::oid and objid=hashtext('merge-window')::oid and objsubid=2 and granted`, int64(0x4c4f4f50)).Scan(&terminated); err != nil || !terminated {
		t.Fatalf("terminate the exact old test lease: %t, %v", terminated, err)
	}
	publicationSQL(t, h, `select pg_advisory_lock(1280266064,hashtext('merge-window')); select pg_advisory_unlock(1280266064,hashtext('merge-window'))`)
	h.Evaluator = replica(old)
	h.Evaluator.GitHub = h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: completedAtTransport{older.Add(time.Minute)}}))
	h.Settle(2, x.q)
	h.Pass()
	successor := requireLatestPublication(t, h, x.p, "failure", "Held by #2")
	unblock()
	testwait.Receive(t, "the late accepted create's response", done)
	late := requireLatestPublication(t, h, x.p, "success", freeTitle(1))
	if late.ID <= successor.ID {
		t.Fatal("the fixture did not accept the older completed request after the successor")
	}
	token, _, err := h.Evaluator.GitHub.RepositoryChecksToken(t.Context(), "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	body, status, _, err := h.Evaluator.GitHub.Read(t.Context(), token, "/repos/o/r/commits/"+x.p+"/check-runs?check_name=merge-window&filter=latest&per_page=100")
	var filtered struct {
		Runs []struct{ ID int64 } `json:"check_runs"`
	}
	if err != nil || status != http.StatusOK || json.Unmarshal(body, &filtered) != nil || len(filtered.Runs) != 1 || filtered.Runs[0].ID != successor.ID {
		t.Fatalf("documented completion filter did not exclude the late accepted create: status=%d body=%s error=%v", status, body, err)
	}
	h.Clock.Advance(mergewindow.PassInterval)
	h.Pass()
	repaired := requireLatestPublication(t, h, x.p, "failure", "Held by #2")
	if repaired.ID <= late.ID {
		t.Fatal("the observer silently treated the completion-filtered response as covering the late create")
	}
}

// A page limit is not a pass request limit. Many uncertain heads on two repositories share
// the same HTTP/decode budget, and a head outside the bounded probe list stays unread.
func TestPublicationObservationRequestsAreBoundedAcrossHeadsAndRepositories(t *testing.T) {
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Evaluator.Repos = []string{"o/r", "o/other"}
	h.Evaluator.Load = groupLoad(61)
	if _, err := h.Store.Pool.Exec(t.Context(), `insert into merge_window_post_attempts
		(installation,attempted_at,repo,head_sha,unresolved,creates_run)
		select 'installation:1',$1,repo,lpad(to_hex(n),40,'0'),true,true
		from unnest(array['o/r','o/other']) repo cross join generate_series(1,61) n`, h.Clock.Now().Add(-2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	h.Pass()
	if requests := h.GitHub.PublicationRequests(); requests == 0 || requests > mergewindow.PostsPerMinute {
		t.Fatalf("one pass made %d publication requests, want 1..%d including App lookup/pages", requests, mergewindow.PostsPerMinute)
	}
	first := len(h.Posted())
	if first == 0 {
		t.Fatal("the bounded read did not permit any completely observed head to publish")
	}
	unprobed := fmt.Sprintf("%040x", 61)
	for _, p := range h.Posted() {
		if p.Head == unprobed {
			t.Fatalf("an unprobed unresolved head was treated as readable: %+v", p)
		}
	}
	h.Clock.Advance(mergewindow.PassInterval)
	before := h.GitHub.PublicationRequests()
	h.Pass()
	if requests := h.GitHub.PublicationRequests() - before; requests > mergewindow.PostsPerMinute {
		t.Fatalf("the next pass lost its shared request bound: %d", requests)
	}
	if len(h.Posted()) <= first {
		t.Fatal("due unobserved heads made no progress on the next bounded pass")
	}
}

// A refused read must not suppress the first corrective failure, but the same unresolved
// send must not consume another installation write on every retry or unrelated input wake.
func TestARefusedPublicationReadDoesNotRepeatAConfirmedFailure(t *testing.T) {
	x := newPair(t)
	h := x.h
	h.Approve(2, x.q)
	h.Pass()
	h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: x.p, Conclusion: "success", LoseResponse: true})
	h.Settle(2, x.q, "ci-ok")
	h.Pass()
	uncertain := requireLatestPublication(t, h, x.p, "success", freeTitle(1))
	h.Settle(2, x.q)
	// P is read once GitHub can no longer be making a run of the lost success.
	h.Clock.Advance(mergewindow.CreateLands)
	h.GitHub.RefusePublicationReads(http.StatusBadGateway, 100)
	beforeRead := h.GitHub.PublicationReads()
	h.Pass()
	corrected := requireLatestPublication(t, h, x.p, "failure", "Held by #2")
	if corrected.ID <= uncertain.ID || h.GitHub.PublicationReads() <= beforeRead {
		t.Fatal("the control did not exercise an unread observation followed by a fresh failure")
	}
	attempts, reads := h.GitHub.Attempts(), h.GitHub.PublicationReads()
	for i := range 4 {
		h.Clock.Advance(time.Minute)
		h.Evaluator = replica(h.Evaluator)
		h.Evaluator.Build = fmt.Sprintf("publication-refusal-wake-%d", i)
		h.Pass()
		latest := requireLatestPublication(t, h, x.p, "failure", "Held by #2")
		if latest.ID != corrected.ID || h.GitHub.Attempts() != attempts {
			t.Errorf("the same uncertainty consumed another write on wake %d: run %d -> %d, attempts %d -> %d",
				i, corrected.ID, latest.ID, attempts, h.GitHub.Attempts())
		}
		if h.GitHub.PublicationReads() != reads {
			t.Errorf("failed observation ignored durable backoff on wake %d: reads %d -> %d", i, reads, h.GitHub.PublicationReads())
		}
	}
	// Changing the current answer to success cannot treat a deferred failed observation as
	// a successful observation. The old failure stays until the exceptional read succeeds.
	h.Settle(2, x.q, "ci-ok")
	h.Pass()
	if latest := requireLatestPublication(t, h, x.p, "failure", "Held by #2"); latest.ID != corrected.ID {
		t.Errorf("an unread success changed the corrected run: %d -> %d", corrected.ID, latest.ID)
	}
	h.Settle(2, x.q)
	h.Clock.Advance(mergewindow.PassInterval)
	h.Pass()
	if h.GitHub.PublicationReads() <= reads {
		t.Error("the failed observation never became eligible for its bounded retry")
	}
	if latest := requireLatestPublication(t, h, x.p, "failure", "Held by #2"); latest.ID != corrected.ID {
		t.Errorf("another refused observation replaced the same confirmed failure: %d -> %d", corrected.ID, latest.ID)
	}
}

// A late receipt is new evidence, unlike another refusal of the same read. It must wake the
// exact head and permit a fresh failure even while the earlier observation is backed off.
func TestALatePublicationReceiptReassertsFailureOnce(t *testing.T) {
	x := newPair(t)
	h := x.h
	h.Approve(2, x.q)
	h.Pass()
	// A process replacement resets both caches: an evaluator token minted by the
	// first client has no installation provenance in a separately constructed client.
	old := replica(h.Evaluator)
	old.GitHub = h.GitHubClient(githubapptest.WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(t)))
	h.Settle(2, x.q, "ci-ok")
	arrived, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: x.p, Conclusion: "success", Before: func() { close(arrived); <-release }})
	before := h.GitHub.Attempts()
	go func() { defer close(done); old.Pass(t.Context()) }()
	testwait.Receive(t, "the uncertain success before acceptance", arrived)
	if attempts := h.GitHub.Attempts(); attempts != before+1 {
		t.Fatalf("the scoped writer did not reach the exact paused create: attempts %d -> %d", before, attempts)
	}
	t.Log("positive control: the scoped old success reached HTTP before acceptance")
	var terminated bool
	if err := h.Store.Pool.QueryRow(t.Context(), `select pg_terminate_backend(pid) from pg_locks
		where locktype='advisory' and database=(select oid from pg_database where datname=current_database())
		and classid=$1::oid and objid=hashtext('merge-window')::oid and objsubid=2 and granted`, int64(0x4c4f4f50)).Scan(&terminated); err != nil || !terminated {
		t.Fatalf("terminate only the old local publication lease: %t, %v", terminated, err)
	}
	publicationSQL(t, h, `select pg_advisory_lock(1280266064,hashtext('merge-window')); select pg_advisory_unlock(1280266064,hashtext('merge-window'))`)
	h.Evaluator = replica(old)
	h.Evaluator.GitHub = h.GitHubClient()
	h.Settle(2, x.q)
	h.GitHub.RefusePublicationReads(http.StatusBadGateway, 100)
	h.Pass()
	first := requireLatestPublication(t, h, x.p, "failure", "Held by #2")
	unblock()
	testwait.Receive(t, "the late success receipt after the successor", done)
	late := requireLatestPublication(t, h, x.p, "success", freeTitle(1))
	if late.ID <= first.ID {
		t.Fatal("the local fixture did not accept the old success after the corrective failure")
	}
	h.Evaluator = replica(h.Evaluator)
	h.Clock.Advance(time.Minute)
	h.Pass()
	reasserted := requireLatestPublication(t, h, x.p, "failure", "Held by #2")
	if reasserted.ID <= late.ID {
		t.Fatal("new late-receipt uncertainty did not permit a fresh conservative failure")
	}
	attempts := h.GitHub.Attempts()
	h.Evaluator = replica(h.Evaluator)
	h.Clock.Advance(time.Minute)
	h.Pass()
	if latest := requireLatestPublication(t, h, x.p, "failure", "Held by #2"); latest.ID != reasserted.ID || h.GitHub.Attempts() != attempts {
		t.Fatalf("the same late receipt consumed another corrective write: run %d -> %d, attempts %d -> %d",
			reasserted.ID, latest.ID, attempts, h.GitHub.Attempts())
	}
}

// GitHub's check-run API takes no idempotency key, so each create names its attempt in the run's
// external_id (<head>:<attempt id>), and the read of a head whose create went unanswered looks for
// that id before anything is created again. A create whose answer is lost and the next pass make
// one run: the pass takes the lost create's run as the head's posted run, confirmed, retires its
// attempt and writes nothing to GitHub, neither a second run of the same verdict nor a patch. The
// answer is lost where it cannot be read, and where it is a 408, which says GitHub could not answer
// in time and so whether it took the create is not known.
func TestALostCreateAndTheNextPassMakeOneRun(t *testing.T) {
	for _, row := range []struct {
		name  string
		fault mergewindowtest.CheckCreateFault
	}{
		{"an unreadable 201", mergewindowtest.CheckCreateFault{LoseResponse: true}},
		{"a 408", mergewindowtest.CheckCreateFault{Status: http.StatusRequestTimeout}},
	} {
		t.Run(row.name, func(t *testing.T) {
			x := newPair(t)
			h := x.h
			h.Approve(2, x.q)
			h.Pass()
			fault := row.fault
			fault.Head, fault.Conclusion = x.p, "success"
			h.GitHub.FaultNextCheckCreate(fault)
			h.Settle(2, x.q, "ci-ok")
			h.Pass()
			lost := requireLatestPublication(t, h, x.p, "success", freeTitle(1))
			h.Clock.Advance(time.Minute)
			writes, posted := h.GitHub.Attempts(), len(h.Posted())
			logged := logJSON(h.Evaluator)

			h.Pass()

			requireLostCreateAdopted(t, h, logged, lost, writes, posted)
		})
	}
}

// foundLine is the line the window logs for run, the run of a create whose answer was lost, where
// adopted says the run became its head's posted run. The head and the attempt are the ones the
// create's external_id names.
func foundLine(run mergewindowtest.PostedCheckRun, adopted bool) string {
	head, attempt, _ := strings.Cut(run.ExternalID, ":")
	return fmt.Sprintf("%s %s %d %t", head, attempt, run.ID, adopted)
}

// requireFoundLines fails the test unless the lines logged for the runs of lost creates are exactly
// want, in any order, each as foundLine renders it.
func requireFoundLines(t *testing.T, logged *logtest.Buffer, want ...string) {
	t.Helper()
	var got []string
	for _, record := range logtest.JSONLines(t, logged.String()) {
		if record["msg"] == "dispatch: merge window: found the run of a lost create" {
			got = append(got, fmt.Sprintf("%v %v %v %v", record["head"], record["attempt"], record["check_run"], record["adopted"]))
		}
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("the runs of lost creates logged\n  %s\nwant\n  %s\nlog:\n%s", strings.Join(got, "\n  "), strings.Join(want, "\n  "), logged.String())
	}
}

// requireLostCreateAdopted fails the test unless the pass just run took lost, the run of a create
// whose answer was lost, as its head's posted run: GitHub received no write since the pass began,
// when it had received attempts writes and posted runs; the pass logged lost's found line, adopted;
// the head's verdict row names lost's run, conclusion and title, confirmed; and no write at the head
// is left unresolved. The writes come first, so a pass that makes the run again fails naming the
// second write.
func requireLostCreateAdopted(t *testing.T, h *mergewindowtest.Harness, logged *logtest.Buffer, lost mergewindowtest.PostedCheckRun, attempts, posted int) {
	t.Helper()
	if got := h.GitHub.Attempts(); got != attempts {
		t.Fatalf("the pass after the lost create made %d writes, want none: %+v", got-attempts, h.Posted()[posted:])
	}
	requireFoundLines(t, logged, foundLine(lost, true))
	var id int64
	var conclusion, title string
	var confirmed bool
	if err := h.Store.Pool.QueryRow(t.Context(), `select check_run_id, conclusion, title, confirmed from merge_window_verdicts where repo = $1 and head_sha = $2`,
		mergewindowtest.Repo, lost.Head).Scan(&id, &conclusion, &title, &confirmed); err != nil || id != lost.ID || conclusion != lost.Conclusion || title != lost.Title || !confirmed {
		t.Fatalf("the posted run at %s = %d %s %q confirmed %t (%v), want the lost create's run %d %s %q, confirmed",
			lost.Head, id, conclusion, title, confirmed, err, lost.ID, lost.Conclusion, lost.Title)
	}
	var unresolved int
	if err := h.Store.Pool.QueryRow(t.Context(), `select count(*) from merge_window_post_attempts where head_sha = $1 and unresolved`, lost.Head).Scan(&unresolved); err != nil || unresolved != 0 {
		t.Fatalf("the unresolved check writes at %s = %d (%v), want the lost create's attempt retired", lost.Head, unresolved, err)
	}
}

// GitHub orders filter=latest by completed_at, so a lost create's run can be GitHub's latest while
// another run of the App at the head has a higher id. The adoption then writes the run unconfirmed
// in its own transaction, so a failed write after it cannot leave the head confirmed: the pass
// makes its conservative failure again. Here the write that would unconfirm the row afterwards
// fails; adopting the run confirmed makes no new run, and the test fails.
func TestARunAdoptedBesideAHigherRunIsNotConfirmed(t *testing.T) {
	x := newPair(t)
	h := x.h
	h.Approve(2, x.q)
	h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: x.p, Conclusion: "failure", LoseResponse: true})
	h.Pass()
	lost := requireLatestPublication(t, h, x.p, "failure", "Held by #2")
	// A request GitHub took after the lost create, completed an hour earlier.
	other := h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: completedAtTransport{time.Now().UTC().Add(-time.Hour)}}))
	token, _, err := other.RepositoryChecksToken(t.Context(), "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	higher, err := other.CreateCheckRun(t.Context(), token, "o", "r", githubapp.CheckRunPost{
		Name: checknames.MergeWindowCheck, HeadSHA: x.p, Conclusion: "failure", Title: "Held by #2", Summary: "An earlier request."})
	if err != nil || higher <= lost.ID {
		t.Fatalf("the higher run = %d (%v), want an id above the lost create's %d", higher, err, lost.ID)
	}
	publicationSQL(t, h, `create function refuse_unconfirm() returns trigger language plpgsql as $$
		begin raise exception 'injected failure to unconfirm the posted run'; end $$;
		create trigger refuse_unconfirm before update on merge_window_verdicts for each row
		when (old.check_run_id = new.check_run_id and old.confirmed and not new.confirmed) execute function refuse_unconfirm()`)
	h.Clock.Advance(time.Minute)
	logged := logJSON(h.Evaluator)

	h.Pass()

	requireFoundLines(t, logged, foundLine(lost, true))
	again := requireLatestPublication(t, h, x.p, "failure", "Held by #2")
	requireCreatedLines(t, logged, createdLine(x.p, "posted run not confirmed", again.ID))
}

// A lost create's run that is not GitHub's latest at its head, as one that completed before the run
// GitHub shows, gets only its receipt: the head keeps its posted run, which the higher id leaves
// unconfirmed, and the pass's own rules decide the rest. Here P's held failure is posted, then its
// success is created with a completion an hour earlier and the answer lost; the next pass finds that
// run, does not adopt it, and creates P's success again because the conclusion changed.
func TestALostCreateThatIsNotGitHubsLatestGetsOnlyItsReceipt(t *testing.T) {
	x := newPair(t)
	h := x.h
	h.Approve(2, x.q)
	h.Pass()
	held := requireLatestPublication(t, h, x.p, "failure", "Held by #2")
	// Another process, whose client stamps its creates an hour back: a client's tokens are its own.
	h.Evaluator = replica(h.Evaluator)
	h.Evaluator.GitHub = h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: completedAtTransport{time.Now().UTC().Add(-time.Hour)}}))
	h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: x.p, Conclusion: "success", LoseResponse: true})
	h.Settle(2, x.q, "ci-ok")
	h.Pass()
	lost := requireLatestPublication(t, h, x.p, "success", freeTitle(1))
	if lost.ID <= held.ID {
		t.Fatal("GitHub did not take P's success")
	}
	h.Evaluator = replica(h.Evaluator)
	h.Evaluator.GitHub = h.GitHubClient()
	h.Clock.Advance(time.Minute)
	logged := logJSON(h.Evaluator)

	h.Pass()

	requireFoundLines(t, logged, foundLine(lost, false))
	again := requireLatestPublication(t, h, x.p, "success", freeTitle(1))
	requireCreatedLines(t, logged, createdLine(x.p, "conclusion changed", again.ID))
}

// A write whose answer GitHub did not give leaves its attempt unresolved, since GitHub may have
// taken it. post sends a write only until a minute after its reservation (postSendBy), and GitHub
// ends its work on a request within ten seconds, so a complete read of the head two minutes after
// the reservation (postSettled) settles the attempt, and the head is read no more for it. A create
// whose external_id that read does not list is taken as having made no run, and the pass posts the
// verdict once. Rows: a create GitHub answered 502, or 408, without taking it, and a patch it
// answered 502 without applying. Negative control: settling only a create whose run a read lists
// leaves each row's attempt unresolved, and the head is read again every PassInterval for as long
// as the window judges it.
func TestAWriteGitHubNeverTookIsSettledByOneRead(t *testing.T) {
	for _, row := range []struct {
		name   string
		method string
		status int
	}{
		{"a create answered 502", http.MethodPost, http.StatusBadGateway},
		{"a create answered 408", http.MethodPost, http.StatusRequestTimeout},
		{"a patch answered 502", http.MethodPatch, http.StatusBadGateway},
	} {
		t.Run(row.name, func(t *testing.T) {
			x := newPair(t)
			h, w := x.h, x.w
			posted := create(x.p, "success", freeTitle(1))
			var noRun []string
			if row.method == http.MethodPatch {
				h.Pass()
				w.require(t, "P's run", posted)
				h.Issue("ACME-1", "ACME", 3, "M")
				posted = patch(x.p)
			} else {
				noRun = []string{x.p}
			}
			h.GitHub.RefuseWrites(row.method, row.status, 1)
			h.Pass()
			w.require(t, "the write GitHub did not take")
			h.Clock.Advance(mergewindow.PassInterval)
			reads := h.GitHub.PublicationReads()
			logged := logJSON(h.Evaluator)

			h.Pass()

			if h.GitHub.PublicationReads() == reads {
				t.Fatal("the pass after the write did not read P's runs, so it proves nothing")
			}
			w.require(t, "the pass that settles the write", posted)
			requireNoRunLines(t, logged, noRun...)
			var unresolved int
			if err := h.Store.Pool.QueryRow(t.Context(), `select count(*) from merge_window_post_attempts where head_sha = $1 and unresolved`, x.p).Scan(&unresolved); err != nil || unresolved != 0 {
				t.Fatalf("P's unresolved check writes = %d (%v), want the write GitHub did not take settled", unresolved, err)
			}
			reads = h.GitHub.PublicationReads()
			h.Clock.Advance(mergewindow.PassInterval)
			h.Pass()
			w.require(t, "the next pass")
			if got := h.GitHub.PublicationReads() - reads; got != 0 {
				t.Fatalf("the next pass made %d reads of P's runs, want none", got)
			}
		})
	}
}

// requireNoRunLines fails the test unless the heads of the lines logged for lost creates that no
// run lists are exactly want, in any order. The line says the create may have made a run all the
// same where an older build sent it, since that build's external_id was the head alone.
func requireNoRunLines(t *testing.T, logged *logtest.Buffer, want ...string) {
	t.Helper()
	var got []string
	for _, record := range logtest.JSONLines(t, logged.String()) {
		if record["msg"] == "dispatch: merge window: a lost create made no run, unless an older build sent it" {
			got = append(got, fmt.Sprint(record["head"]))
		}
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("the lost creates logged as making no run are at\n  %s\nwant\n  %s\nlog:\n%s", strings.Join(got, "\n  "), strings.Join(want, "\n  "), logged.String())
	}
}

// A create of a success whose answer is lost fast, as a hop's 502 is, may still be becoming a run
// at GitHub for the ten seconds GitHub works on a request. For fifteen seconds after the answer its
// head is not read and gets no new success, so a second success does not race GitHub's work: a
// failure still posts at once, and once that time is past the success posts once. Rows: P's verdict
// stays a success, or Q holds P again. Negative control: no hold makes P's success again ten
// seconds after the lost one, and the first row fails.
func TestAFastLostCreateHoldsBackOnlyASuccessForFifteenSeconds(t *testing.T) {
	for _, heldAgain := range []bool{false, true} {
		t.Run(fmt.Sprintf("held again %t", heldAgain), func(t *testing.T) {
			x := newPair(t)
			h, w := x.h, x.w
			h.Approve(2, x.q)
			h.Pass()
			w.require(t, "P held by Q", create(x.p, "failure", "Held by #2"), create(x.q, "success", freeTitle(2)))
			h.GitHub.RefuseWrites(http.MethodPost, http.StatusBadGateway, 1)
			h.Settle(2, x.q, "ci-ok")
			h.Pass()
			w.require(t, "P's success answered 502, GitHub holding no run of it", patch(x.q))
			if heldAgain {
				h.Settle(2, x.q)
				h.Clock.Advance(10 * time.Second)
				h.Pass()
				w.require(t, "Q holds P again ten seconds on", create(x.p, "failure", "Held by #2"), patch(x.q))
				return
			}
			h.Clock.Advance(10 * time.Second)
			h.Pass()
			w.require(t, "ten seconds after the lost create")
			h.Clock.Advance(20 * time.Second)
			h.Pass()
			w.require(t, "thirty seconds after the lost create", create(x.p, "success", freeTitle(1)))
		})
	}
}

// The hold after a lost success lasts its fifteen seconds whatever else happens at the head in
// them: P leaving the judged heads and coming back, or a second lost create there, a failure, which
// makes the head due for a read. Five seconds after the lost success the pass makes no success at
// P. Where P came back, a lost failure at seven seconds brings a read at ten, which the hold P's
// absence kept leaves without a success too. The read a hold leaves unread keeps the lost success's
// next read at the hold's end, and that read makes P's success once. Negative controls: without the
// hold after the answer, the second row makes P's success at five seconds; with the hold dropped
// in P's absence, the first does; with every next read five minutes on, neither makes it when the
// hold ends.
func TestAHoldOnALostSuccessOutlastsItsHeadsAbsenceAndASecondLostCreate(t *testing.T) {
	for _, absent := range []bool{true, false} {
		t.Run(fmt.Sprintf("P leaves the window %t", absent), func(t *testing.T) {
			x := newPair(t)
			h, w := x.h, x.w
			refused := false
			load := h.Evaluator.Load
			h.Evaluator.Load = func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
				s, err := load(ctx, repo, now)
				for i := range s.PullRequests {
					if p := &s.PullRequests[i]; p.Number == 1 && refused && p.GitHubReadiness != nil {
						o := *p.GitHubReadiness
						o.Review = "CHANGES_REQUESTED"
						p.GitHubReadiness = &o
					}
				}
				return s, err
			}
			h.Approve(2, x.q)
			h.Pass()
			w.require(t, "P held by Q", create(x.p, "failure", "Held by #2"), create(x.q, "success", freeTitle(2)))
			h.GitHub.RefuseWrites(http.MethodPost, http.StatusBadGateway, 1)
			h.Settle(2, x.q, "ci-ok")
			h.Pass()
			w.require(t, "P's success answered 502, GitHub holding no run of it", patch(x.q))
			h.Clock.Advance(2 * time.Second)
			if absent {
				refused = true
				h.Pass()
				refused = false
			} else {
				h.Settle(2, x.q)
				h.GitHub.RefuseWrites(http.MethodPost, http.StatusBadGateway, 1)
				h.Pass()
				h.Settle(2, x.q, "ci-ok")
			}
			w.since()
			successes := func() (n int) {
				for _, p := range w.since() {
					if p.Method == http.MethodPost && p.Head == x.p && p.Conclusion == "success" {
						n++
					}
				}
				return n
			}
			h.Clock.Advance(3 * time.Second)
			h.Pass()
			if n := successes(); n != 0 {
				t.Fatalf("five seconds after P's lost success the pass made %d successes at P, want none", n)
			}
			if absent {
				h.Clock.Advance(2 * time.Second)
				h.Settle(2, x.q)
				h.GitHub.RefuseWrites(http.MethodPost, http.StatusBadGateway, 1)
				h.Pass()
				h.Settle(2, x.q, "ci-ok")
				h.Clock.Advance(3 * time.Second)
				reads := h.GitHub.PublicationReads()
				h.Pass()
				if h.GitHub.PublicationReads() == reads {
					t.Fatal("the pass after P's lost failure did not read P's runs, so it proves nothing")
				}
				if n := successes(); n != 0 {
					t.Fatalf("ten seconds after P's lost success, P back in the window, the pass made %d successes at P, want none", n)
				}
			}
			h.Clock.Advance(mergewindow.CreateLands)
			h.Pass()
			if n := successes(); n != 1 {
				t.Fatalf("the read when the hold ended made %d successes at P, want one", n)
			}
		})
	}
}

// Only a lost success holds a head that comes back to the judged heads: a lost failure holds no
// success there. Here GitHub takes P's failure create but answers 502, and P leaves the window two
// seconds later; three seconds after that P comes back, free. The pass reads P, adopts the lost
// failure's run, and makes P's success at once. Negative control: a hold on P's return until 75
// seconds after the failure's reservation leaves P unread, and the pass makes no success.
func TestALostFailureHoldsNoSuccessAtAReturningHead(t *testing.T) {
	x := newPair(t)
	h, w := x.h, x.w
	refused := false
	load := h.Evaluator.Load
	h.Evaluator.Load = func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
		s, err := load(ctx, repo, now)
		for i := range s.PullRequests {
			if p := &s.PullRequests[i]; p.Number == 1 && refused && p.GitHubReadiness != nil {
				o := *p.GitHubReadiness
				o.Review = "CHANGES_REQUESTED"
				p.GitHubReadiness = &o
			}
		}
		return s, err
	}
	h.Approve(2, x.q)
	h.Pass()
	w.require(t, "P held by Q", create(x.p, "failure", "Held by #2"), create(x.q, "success", freeTitle(2)))
	h.Settle(2, x.q, "ci-ok")
	h.Pass()
	w.require(t, "P free", create(x.p, "success", freeTitle(1)), patch(x.q))
	h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: x.p, Conclusion: "failure", Status: http.StatusBadGateway})
	h.Settle(2, x.q)
	h.Pass()
	w.require(t, "Q holds P again, P's failure taken and answered 502", create(x.p, "failure", "Held by #2"), patch(x.q))
	h.Clock.Advance(2 * time.Second)
	refused = true
	h.Pass()
	refused = false
	w.require(t, "P with changes requested")
	h.Settle(2, x.q, "ci-ok")
	h.Clock.Advance(3 * time.Second)

	h.Pass()

	w.require(t, "P back, free", create(x.p, "success", freeTitle(1)), patch(x.q))
}

// A read of a head that is due again later holds no success there, however soon that read falls
// due: only a lost success holds one. Here P's failure create is answered 502 and the read of P after
// it is refused, so the window reads P again five minutes later; 3m50s on, P's verdict is a success,
// and a patch of P answered 502 makes P due. That pass reads P and makes P's success. Negative
// control: a hold taken from the time of P's next read holds the success, and the test fails.
func TestAReadDueAgainHoldsNoSuccess(t *testing.T) {
	x := newPair(t)
	h, w := x.h, x.w
	h.Approve(2, x.q)
	h.Pass()
	w.require(t, "P held by Q", create(x.p, "failure", "Held by #2"), create(x.q, "success", freeTitle(2)))
	h.Settle(2, x.q, "ci-ok")
	h.Pass()
	w.require(t, "P free", create(x.p, "success", freeTitle(1)), patch(x.q))
	h.Settle(2, x.q)
	h.GitHub.RefuseWrites(http.MethodPost, http.StatusBadGateway, 1)
	h.Pass()
	w.require(t, "Q holds P again, P's failure answered 502, GitHub holding no run of it", patch(x.q))
	h.Clock.Advance(10 * time.Second)
	h.GitHub.RefusePublicationReads(http.StatusBadGateway, 1)
	h.Pass()
	w.require(t, "the read of P refused: P unread, its failure posted again", create(x.p, "failure", "Held by #2"))
	h.Clock.Advance(3*time.Minute + 40*time.Second)
	h.Issue("ACME-1", "ACME", 3, "M")
	h.GitHub.RefuseWrites(http.MethodPatch, http.StatusBadGateway, 1)
	writes := h.GitHub.Attempts()
	h.Pass()
	w.require(t, "P's patch answered 502")
	if got := h.GitHub.Attempts() - writes; got != 1 {
		t.Fatalf("the pass after the issue's change made %d writes, want P's patch alone", got)
	}
	h.Settle(2, x.q, "ci-ok")
	h.Clock.Advance(10 * time.Second)
	reads := h.GitHub.PublicationReads()

	h.Pass()

	if h.GitHub.PublicationReads() == reads {
		t.Fatal("the pass did not read P's runs, so it proves nothing")
	}
	w.require(t, "P due again in 70 s", create(x.p, "success", freeTitle(1)), patch(x.q))
}

// A create of a success holds its head from before it is sent, so a pass cut off while GitHub
// holds the create leaves the hold behind. Here GitHub holds P's success create. The old pass's send
// then ends by its client's timeout, by the cancel of the pass that a rolling update's SIGTERM
// makes, or with the loss of its lease; a successor pass runs five seconds later, inside
// createLands, and GitHub takes the old create after it. The successor makes no success while the
// create is in flight, and a read after the hold adopts the old create's run, so P has one success
// run. With its lease lost, the old session records GitHub's late answer as a receipt, and the read
// adopts the receipt's run, which is GitHub's latest at P with no higher run. Negative controls: a
// hold written only once the answer is back lets the successor make P's success in the last two
// rows; a read that adopts no receipt's run makes P's success a second time in the last row.
func TestAPassCutOffMidCreateLeavesItsHold(t *testing.T) {
	for _, row := range []string{"client timeout", "pass cancelled", "lease lost"} {
		t.Run(row, func(t *testing.T) {
			x := newPair(t)
			h, w := x.h, x.w
			h.Approve(2, x.q)
			h.Pass()
			w.require(t, "P held by Q", create(x.p, "failure", "Held by #2"), create(x.q, "success", freeTitle(2)))
			// A client's tokens are its own, so the old pass is a replica with its own token cache.
			old := replica(h.Evaluator)
			if row == "client timeout" {
				old.GitHub = h.GitHubClient(githubapp.WithRequestTimeout(500 * time.Millisecond))
			} else {
				old.GitHub = h.GitHubClient(githubapptest.WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(t)))
			}
			arrived, release := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: x.p, Conclusion: "success", Before: func() {
				close(arrived)
				<-release
			}})
			h.Settle(2, x.q, "ci-ok")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan struct{})
			go func() { defer close(done); old.Pass(ctx) }()
			testwait.Receive(t, "P's success create at GitHub", arrived)
			switch row {
			case "pass cancelled":
				cancel()
				testwait.Receive(t, "the cancelled pass's end", done)
			case "client timeout":
				testwait.Receive(t, "the old pass's end", done)
			case "lease lost":
				var terminated bool
				err := h.Store.Pool.QueryRow(t.Context(), `select pg_terminate_backend(pid) from pg_locks
					where locktype='advisory' and database=(select oid from pg_database where datname=current_database())
					and classid=$1::oid and objid=hashtext('merge-window')::oid and objsubid=2 and granted`, int64(0x4c4f4f50)).Scan(&terminated)
				if err != nil || !terminated {
					t.Fatalf("terminate the held merge-window session: %t %v", terminated, err)
				}
				publicationSQL(t, h, `select pg_advisory_lock(1280266064,hashtext('merge-window')); select pg_advisory_unlock(1280266064,hashtext('merge-window'))`)
			}
			successes := func() (n int) {
				for _, p := range h.Posted() {
					if p.Method == http.MethodPost && p.Head == x.p && p.Conclusion == "success" {
						n++
					}
				}
				return n
			}
			h.Clock.Advance(5 * time.Second)
			h.Evaluator = replica(old)
			h.Evaluator.GitHub = h.GitHubClient()
			h.Pass()
			if n := successes(); n != 0 {
				t.Fatalf("the successor made %d successes at P while GitHub held the old create, want none", n)
			}
			unblock()
			testwait.Eventually(t, "GitHub takes the old pass's create", func() bool { return successes() == 1 })
			testwait.Receive(t, "the old pass's end", done)
			h.Clock.Advance(mergewindow.CreateHeld)
			h.Pass()
			if n := successes(); n != 1 {
				t.Fatalf("P has %d success runs, want 1", n)
			}
		})
	}
}

// post sends a write only until PostSendBy after its reservation, counted from the reservation and
// not from the send. Here the reservation waits on the installation's lock (publicationJournal.reserveCheckWrite) while the
// clock moves half of PostSendBy, then GitHub holds P's create unanswered: half of PostSendBy more
// ends the request, and the pass ends with the create's attempt unresolved. Negative controls:
// sending the create under the pass's own context, or counting PostSendBy from the send, leaves
// the pass waiting on GitHub, and the test fails at its give-up.
func TestAWriteIsSentOnlyUntilPostSendByAfterItsReservation(t *testing.T) {
	x := newPair(t)
	h := x.h
	h.Evaluator.GitHub = h.GitHubClient(githubapptest.WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(t)))
	arrived, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: x.p, Conclusion: "success", Before: func() { close(arrived); <-release }})
	held, err := h.Store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Rollback(t.Context())
	if _, err := held.Exec(t.Context(), `select pg_advisory_xact_lock($1,hashtext($2))`, int32(0x4d575254), "installation:1"); err != nil {
		t.Fatal(err)
	}
	go func() { defer close(done); h.Evaluator.Pass(t.Context()) }()
	testwait.Eventually(t, "P's reservation waiting on the installation's lock", func() bool {
		waiting, err := installationLockWaits(t, h.Store)
		return err == nil && waiting
	})
	h.Clock.Advance(mergewindow.PostSendBy / 2)
	if err := held.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "P's create at GitHub", arrived)

	h.Clock.Advance(mergewindow.PostSendBy / 2)

	testwait.Receive(t, "the pass once its create's send ended", done)
	var unresolved int
	if err := h.Store.Pool.QueryRow(t.Context(), `select count(*) from merge_window_post_attempts where head_sha = $1 and creates_run and unresolved`, x.p).Scan(&unresolved); err != nil || unresolved != 1 {
		t.Fatalf("P's unresolved creates = %d (%v), want the create GitHub still holds", unresolved, err)
	}
}

// installationLockWaits is whether a session waits for the lock of installation 1, which publicationJournal.reserveCheckWrite
// takes. It reads the locks of its own database alone: pg_locks holds those of every database on the server, and each
// database takes that lock under the same key.
func installationLockWaits(t *testing.T, database *store.Store) (bool, error) {
	t.Helper()
	var waiting bool
	err := database.Pool.QueryRow(t.Context(), `select exists (select 1 from pg_locks where locktype='advisory' and not granted
		and database=(select oid from pg_database where datname=current_database())
		and classid=$1::oid and objid=hashtext('installation:1')::oid and objsubid=2)`, int64(0x4d575254)).Scan(&waiting)
	return waiting, err
}

// TestTheInstallationLockWaitIsReadInItsOwnDatabase: every database takes the lock of installation 1 under the same key,
// so a wait for it in another database is no wait in this one. The control reads the same wait in the database where it is.
func TestTheInstallationLockWaitIsReadInItsOwnDatabase(t *testing.T) {
	t.Parallel()
	waits, quiet := storetest.Open(t), storetest.Open(t)
	held, err := waits.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Rollback(context.Background())
	const take = `select pg_advisory_xact_lock($1,hashtext($2))`
	if _, err := held.Exec(t.Context(), take, int32(0x4d575254), "installation:1"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		waiter, err := waits.Pool.Begin(t.Context())
		if err != nil {
			done <- err
			return
		}
		defer waiter.Rollback(context.Background())
		_, err = waiter.Exec(t.Context(), take, int32(0x4d575254), "installation:1")
		done <- err
	}()
	testwait.Eventually(t, "a second session of the first database to wait for the installation's lock", func() bool {
		waiting, err := installationLockWaits(t, waits)
		return err == nil && waiting
	})
	if waiting, err := installationLockWaits(t, quiet); err != nil || waiting {
		t.Errorf("in the database where nobody waits, a session waits for the installation's lock: %t (%v); want none", waiting, err)
	}
	if err := held.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the waiting session's lock", done); err != nil {
		t.Fatalf("the waiting session: %v", err)
	}
}
