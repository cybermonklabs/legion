package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// A correction that moves an issue to another repository (workflow's ApplyRepositoryChange) keeps
// the issue's open pull request rows of the repository it left as they stood, and no GitHub fact of
// such a row that the issue does not link applies to the issue (record.HoldsPullRequest).
// Its close, merge and reopen still apply to the row alone, so the row's state stays GitHub's: each
// launch of the issue names its open left rows (RepositoryCorrection), and the start would
// otherwise read them at every start.
//
// So the close, the merge and the reopen GitHub sent write the row and nothing else: no outbox row,
// no phase change, no issue marked moved. The start reads no row that is no longer open. It reads
// an open left row of an issue in the workflow once per start for its end; a head GitHub
// moved is not followed and no merge state is read. An issue out of the workflow is skipped
// until a link makes the pull request its own again; the ordinary rules then apply.
//
// A correction that brings the issue back to the row's repository, under either name of its rename
// pair, or the issue's link of the pull request, sets the row open again where its end was written
// alone, and asks one merge-state read of it, so the end applies in full: whether GitHub ended it
// after the move or before it with the consumer applying it after (the end's clock decides nothing),
// and however many repositories the issue worked on between. An end applied in full while the pull
// request was the issue's is not applied again by a return, and GitHub's reopen of such an end while
// the issue is away is not written: a return reads only open rows, and the start's read of the
// issue's task branches finds such a pull request. A return, or a link, asks a read of a row that
// stayed open too, so a head it moved while left is followed. A close GitHub redelivers after the
// reopen that undid it changes nothing, so the row stays open as GitHub holds it. A row its issue's
// record left before it carried that repository is left behind as one a correction left is: its
// close applies to it, and the start reads it once and no more. A row whose issue's record names no
// GitHub repository yet is read by no start, which counts it, since no fact or read applies to it
// until the boot names it. CAPTURE-2's #87 is already current and is not read.
func TestAPullRequestAnIssueLeftTakesItsEndAndTheStartReadsItOnlyForThat(t *testing.T) {
	t.Parallel()
	// at is GitHub's clock of an end made after the issue moved away, which happens at the
	// engine's clock, now; before is that of an end made before it.
	now := time.Now().UTC().Truncate(time.Second)
	at, before := now.Add(time.Hour), now.Add(-time.Hour)
	closedAnswer := startAnswer{state: "closed", head: "code", base: "main", mergeable: "null", mergeState: "unknown"}
	openAnswer := startAnswer{state: "open", head: "code", base: "main", mergeable: "true", mergeState: "clean"}
	closed := intake.PullRequestClosed{Repo: "acme/widgets", Number: 86, HeadSHA: "code", UpdatedAt: at}
	away := []string{"acme/gadgets"}
	for _, tc := range []struct {
		name string
		// uncorrected puts CAPTURE-1's record on acme/gadgets with no correction, as a record
		// written before it carried its repository holds one, instead of moving it there (away);
		// unnamed takes GitHub's spelling of its repository off its record, as a record written
		// before it carried that spelling holds none until the boot names it. renamed configures
		// acme/widgets as renamed to acme/gizmos.
		uncorrected, unnamed, renamed bool
		away                          []string
		// own is each fact the listener stored for #86 while it was CAPTURE-1's own, applied
		// before the moves away, and own86 the state they leave #86's row in. stored is each fact
		// stored for #86 after the moves away, applied in order as the GitHub consumer applies it,
		// and stored86 the state they leave #86's row in.
		own      []intake.Fact
		own86    record.PullRequestState
		stored   []intake.Fact
		stored86 record.PullRequestState
		// back is each correction after the stored facts, and linkAfter has CAPTURE-1 link #86
		// through a Dispatch read of its links after them; back86 is the state they leave #86's
		// row in, with queued86 whether they asked a merge-state read of #86. readQueued makes that
		// read before the starts, as the daemon's merge-state reader does once the transaction
		// commits, and the starts' counts below are of the starts alone.
		back       []string
		linkAfter  bool
		back86     record.PullRequestState
		queued86   bool
		readQueued bool
		// answer86 is GitHub's answer for #86 at the starts.
		answer86 startAnswer
		// done puts CAPTURE-1 out of the workflow (phase done) before the starts, and linkBetween
		// has CAPTURE-1 link #86 between the two starts.
		done, linkBetween bool
		// reads86 is how many times the two starts ask GitHub for #86, under either name.
		// passedOver and unnamedOver how many starts count one row they passed over as left by an
		// issue out of the workflow and as of an unnamed record. state86, head86 and merge86 are
		// what the record holds of #86 after both starts, and full86 how many outbox rows of
		// CAPTURE-1 name #86 then, which only an end applied in full writes (-1: not counted).
		reads86                 int
		passedOver, unnamedOver int
		state86                 record.PullRequestState
		head86, merge86         string
		full86                  int
	}{
		{name: "the close GitHub sent closes the row", away: away, answer86: closedAnswer,
			stored: []intake.Fact{closed}, stored86: record.PullRequestClosed,
			state86: record.PullRequestClosed, head86: "code"},
		{name: "the merge GitHub sent merges the row", away: away, answer86: startAnswer{state: "closed", merged: true, head: "code", base: "main", mergeable: "null", mergeState: "unknown"},
			stored:   []intake.Fact{intake.PullRequestMerged{Repo: "acme/widgets", Number: 86, MergeSHA: "merge-86", HeadSHA: "code", Base: "main", MergedAt: at}},
			stored86: record.PullRequestMerged, state86: record.PullRequestMerged, head86: "code", merge86: "merge-86"},
		{name: "the reopen GitHub sent after its close opens the row again", away: away, answer86: openAnswer,
			stored: []intake.Fact{closed, intake.PullRequestOpened{Repo: "acme/widgets", Number: 86, Branch: "legion/CAPTURE-1", HeadSHA: "code", Base: "main",
				UpdatedAt: at.Add(time.Hour), Reopened: true}},
			stored86: record.PullRequestOpen, reads86: 2, state86: record.PullRequestOpen, head86: "code"},
		{name: "a close redelivered after the reopen that undid it leaves the row open", away: away, answer86: openAnswer,
			stored: []intake.Fact{intake.PullRequestOpened{Repo: "acme/widgets", Number: 86, Branch: "legion/CAPTURE-1", HeadSHA: "code", Base: "main",
				UpdatedAt: at.Add(time.Hour), Reopened: true}, closed},
			stored86: record.PullRequestOpen, reads86: 2, state86: record.PullRequestOpen, head86: "code"},
		{name: "a reopen older than the close the row holds changes nothing", away: away, answer86: closedAnswer,
			stored: []intake.Fact{closed, intake.PullRequestOpened{Repo: "acme/widgets", Number: 86, Branch: "legion/CAPTURE-1", HeadSHA: "code", Base: "main",
				UpdatedAt: before, Reopened: true}},
			stored86: record.PullRequestClosed, state86: record.PullRequestClosed, head86: "code"},
		{name: "a reopen of a merged row changes nothing", away: away, answer86: startAnswer{state: "closed", merged: true, head: "code", base: "main", mergeable: "null", mergeState: "unknown"},
			stored: []intake.Fact{intake.PullRequestMerged{Repo: "acme/widgets", Number: 86, MergeSHA: "merge-86", HeadSHA: "code", Base: "main", MergedAt: at},
				intake.PullRequestOpened{Repo: "acme/widgets", Number: 86, Branch: "legion/CAPTURE-1", HeadSHA: "code", Base: "main", UpdatedAt: at.Add(time.Hour), Reopened: true}},
			stored86: record.PullRequestMerged, state86: record.PullRequestMerged, head86: "code", merge86: "merge-86"},
		{name: "a close while the issue was away applies in full once it comes back", away: away, answer86: closedAnswer,
			stored: []intake.Fact{closed}, stored86: record.PullRequestClosed, back: []string{"acme/widgets"}, back86: record.PullRequestOpen, queued86: true,
			reads86: 1, state86: record.PullRequestClosed, head86: "code", full86: 1},
		{name: "a close while the issue was away applies in full by the read its return queues", away: away, answer86: closedAnswer,
			stored: []intake.Fact{closed}, stored86: record.PullRequestClosed, back: []string{"acme/widgets"}, back86: record.PullRequestOpen, queued86: true,
			readQueued: true, state86: record.PullRequestClosed, head86: "code", full86: 1},
		{name: "a merge while the issue was away applies in full by the read its return queues", away: away,
			answer86: startAnswer{state: "closed", merged: true, head: "code", base: "main", mergeable: "null", mergeState: "unknown"},
			stored:   []intake.Fact{intake.PullRequestMerged{Repo: "acme/widgets", Number: 86, MergeSHA: "merge-86", HeadSHA: "code", Base: "main", MergedAt: at}},
			stored86: record.PullRequestMerged, back: []string{"acme/widgets"}, back86: record.PullRequestOpen, queued86: true,
			readQueued: true, state86: record.PullRequestMerged, head86: "code", merge86: "merge-86", full86: -1},
		{name: "a close while the issue was away applies in full once the issue links it", away: away, answer86: closedAnswer,
			stored: []intake.Fact{closed}, stored86: record.PullRequestClosed, linkAfter: true, back86: record.PullRequestOpen, queued86: true,
			reads86: 1, state86: record.PullRequestClosed, head86: "code", full86: 1},
		{name: "a close GitHub made before the move and the consumer applied after it applies in full once the issue comes back", away: away, answer86: closedAnswer,
			stored:   []intake.Fact{intake.PullRequestClosed{Repo: "acme/widgets", Number: 86, HeadSHA: "code", UpdatedAt: before}},
			stored86: record.PullRequestClosed, back: []string{"acme/widgets"}, back86: record.PullRequestOpen, queued86: true,
			reads86: 1, state86: record.PullRequestClosed, head86: "code", full86: 1},
		{name: "a close while the issue was away applies in full once it comes back through another repository", away: away, answer86: closedAnswer,
			stored: []intake.Fact{closed}, stored86: record.PullRequestClosed, back: []string{"acme/tools", "acme/widgets"}, back86: record.PullRequestOpen, queued86: true,
			reads86: 1, state86: record.PullRequestClosed, head86: "code", full86: 1},
		{name: "a close while the issue was away applies in full once it comes back under its repository's other name", renamed: true, away: away, answer86: closedAnswer,
			stored: []intake.Fact{closed}, stored86: record.PullRequestClosed, back: []string{"acme/gizmos"}, back86: record.PullRequestOpen, queued86: true,
			reads86: 1, state86: record.PullRequestClosed, head86: "code", full86: 1},
		{name: "a row that stayed open is read when the issue comes back", away: away, answer86: openAnswer,
			back: []string{"acme/widgets"}, back86: record.PullRequestOpen, queued86: true,
			reads86: 1, state86: record.PullRequestOpen, head86: "code"},
		{name: "a row that stayed open is read when the issue links it", away: away, answer86: openAnswer,
			linkAfter: true, back86: record.PullRequestOpen, queued86: true,
			reads86: 1, state86: record.PullRequestOpen, head86: "code"},
		{name: "a close applied in full before the move is not applied again when the issue comes back", away: away, answer86: closedAnswer,
			own: []intake.Fact{closed}, own86: record.PullRequestClosed, back: []string{"acme/widgets"}, back86: record.PullRequestClosed,
			state86: record.PullRequestClosed, head86: "code", full86: 1},
		{name: "a reopen of a close applied in full before the move is not written while the issue is away", away: away, answer86: openAnswer,
			own: []intake.Fact{closed}, own86: record.PullRequestClosed,
			stored: []intake.Fact{intake.PullRequestOpened{Repo: "acme/widgets", Number: 86, Branch: "legion/CAPTURE-1", HeadSHA: "code", Base: "main",
				UpdatedAt: at.Add(time.Hour), Reopened: true}},
			stored86: record.PullRequestClosed, state86: record.PullRequestClosed, head86: "code", full86: 1},
		{name: "a close whose webhook never came is read once while the issue works", away: away, answer86: closedAnswer,
			reads86: 1, state86: record.PullRequestClosed, head86: "code"},
		{name: "an open row whose head moved is read once a start for its end alone", away: away,
			answer86: startAnswer{state: "open", head: "pushed", base: "main", mergeable: "false", mergeState: "dirty"},
			reads86:  2, state86: record.PullRequestOpen, head86: "code"},
		{name: "a row of an issue out of the workflow is not read", away: away, answer86: closedAnswer, done: true,
			passedOver: 2, state86: record.PullRequestOpen, head86: "code"},
		{name: "a row the issue links once out of the workflow is read as its issue's", away: away, answer86: closedAnswer, done: true, linkBetween: true,
			reads86: 1, passedOver: 1, state86: record.PullRequestClosed, head86: "code", full86: -1},
		{name: "the close of a row its issue's record left before it carried that repository closes the row", uncorrected: true, answer86: closedAnswer,
			stored: []intake.Fact{closed}, stored86: record.PullRequestClosed, state86: record.PullRequestClosed, head86: "code"},
		{name: "a row its issue's record left before it carried that repository is read once and no more", uncorrected: true, answer86: closedAnswer,
			reads86: 1, state86: record.PullRequestClosed, head86: "code"},
		{name: "a row of a record that names no GitHub repository yet takes no fact and is read by no start", unnamed: true, answer86: closedAnswer,
			stored: []intake.Fact{closed}, stored86: record.PullRequestOpen, unnamedOver: 2, state86: record.PullRequestOpen, head86: "code"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			seedCapture(t, pool, phase.Testing, "testing", record.PhaseRow{Issue: "CAPTURE-1", Role: claim.RoleTester, Claim: "test-claim"})
			seedSecondIssue(t, pool)
			if _, err := pool.Exec(ctx, `update pull_requests set merge_state = 'clean', mergeability = 'MERGEABLE',
				state_read_at = $1, evidence_read_at = $1, reviews_requested = 2, head_checks = 'concluded',
				null_mergeable_reads = 2, null_mergeable_since = $1 where number = 86`, now.Add(-2*time.Second)); err != nil {
				t.Fatalf("record #86's last merge answer before the issue moves: %v", err)
			}
			if _, err := pool.Exec(ctx, `update pull_requests set merge_state = 'clean', mergeability = 'MERGEABLE' where number = 87`); err != nil {
				t.Fatalf("record #87's merge answer: %v", err)
			}
			var mu sync.Mutex
			requests := map[string]int{}
			api := githubtest.Serve(t, githubtest.Spec{Token: "outbox-token", Handle: func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				requests[r.URL.Path]++
				mu.Unlock()
				switch path := r.URL.Path; {
				case path == "/repos/acme/widgets/pulls/86" || path == "/repos/acme/gizmos/pulls/86":
					w.Write([]byte(tc.answer86.json(86, "CAPTURE-1", at)))
				case path == "/repos/acme/widgets/pulls/87":
					w.Write([]byte(currentAnswer.json(87, "CAPTURE-2", at)))
				case strings.HasPrefix(path, "/repos/acme/") && strings.HasSuffix(path, "/pulls"):
					w.Write([]byte(`[]`))
				default:
					http.NotFound(w, r)
				}
			}})
			logs := &syncBuffer{}
			w := readRuntime(pool, api.URL, slog.New(slog.NewJSONHandler(logs, nil)))
			if tc.renamed {
				w.engineUnder(record.NewStore(), ghrepo.MustRenames(ghrepo.MustRename("acme/widgets", "acme/gizmos")))
			}
			move := func(repo string) {
				t.Helper()
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					stored, err := w.records.Issue(ctx, tx, "CAPTURE-1")
					if err != nil {
						return err
					}
					return w.engine.ApplyRepositoryChange(ctx, tx, *stored, intake.DispatchIssue{Key: "CAPTURE-1", ResolvedRepo: repo,
						RepositoryRead: &ghbranch.Repository{Name: ghrepo.MustParse(repo), DefaultBranch: "main"}})
				}); err != nil {
					t.Fatalf("move CAPTURE-1's record to %s: %v", repo, err)
				}
			}
			apply := func(facts []intake.Fact, want record.PullRequestState, kind string) {
				t.Helper()
				for i, fact := range facts {
					if _, err := intake.ApplyFact(ctx, pool, "github", fmt.Sprintf("github.%s-86-%d", kind, i), fact, w.handlers...); err != nil {
						t.Fatalf("apply fact %d GitHub sent for #86: %v", i, err)
					}
				}
				if row := row86(t, pool); row == nil || row.State != want {
					t.Fatalf("after the facts GitHub sent for #86 (%s), its row is %+v, want it %q", kind, row, want)
				}
			}
			if len(tc.own) > 0 {
				apply(tc.own, tc.own86, "own")
			}
			switch {
			case tc.uncorrected:
				if _, err := pool.Exec(ctx, `update issues set repo = 'acme/gadgets', github_repo = 'acme/gadgets' where key = 'CAPTURE-1'`); err != nil {
					t.Fatalf("put CAPTURE-1's record on acme/gadgets with no correction: %v", err)
				}
			case tc.unnamed:
				if _, err := pool.Exec(ctx, `update issues set github_repo = '' where key = 'CAPTURE-1'`); err != nil {
					t.Fatalf("take GitHub's spelling of its repository off CAPTURE-1's record: %v", err)
				}
			}
			for _, repo := range tc.away {
				move(repo)
			}
			if len(tc.stored) > 0 {
				standing := captureStanding(t, pool)
				apply(tc.stored, tc.stored86, "left")
				if after := captureStanding(t, pool); after != standing {
					t.Fatalf("the facts GitHub sent for #86 moved CAPTURE-1 from %+v to %+v: a change of a row its issue left writes that row alone", standing, after)
				}
			}
			for _, repo := range tc.back {
				move(repo)
			}
			if tc.linkAfter {
				// A Dispatch read of CAPTURE-1 at the sequence its record took names #86 among its
				// links (workflow.Engine.TakeRead, takeLinks).
				if _, err := pool.Exec(ctx, `update issues set last_dispatch_seq = 7 where key = 'CAPTURE-1'`); err != nil {
					t.Fatalf("set CAPTURE-1's Dispatch sequence: %v", err)
				}
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					return w.engine.TakeRead(ctx, tx, intake.DispatchIssue{Key: "CAPTURE-1", Seq: 7, LinksKnown: true,
						Links: []intake.PullRequestLink{{Repo: "acme/widgets", Number: 86}}})
				}); err != nil {
					t.Fatalf("take the Dispatch read that links #86 from CAPTURE-1: %v", err)
				}
			}
			if len(tc.back) > 0 || tc.linkAfter {
				row := row86(t, pool)
				w.mergeStateMu.Lock()
				_, queued := w.mergeStateQueued[pullReadOf("acme/widgets", 86)]
				w.mergeStateMu.Unlock()
				if row == nil || row.State != tc.back86 || queued != tc.queued86 {
					t.Fatalf("after CAPTURE-1 came back to acme/widgets or linked #86, its row is %+v and a merge-state read of it is queued: %t; want it %q and %t",
						row, queued, tc.back86, tc.queued86)
				}
				if tc.queued86 {
					apply([]intake.Fact{intake.PullRequestMergeability{Repo: "acme/widgets", Number: 86, HeadSHA: "code",
						Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean, ReadAt: now.Add(-time.Second)}}, record.PullRequestOpen, "older-answer")
					pr := row86(t, pool)
					if pr.MergeState != record.MergeStateUnread || !pr.StateReadAt.IsZero() || pr.MergeReadFence.Before(now) ||
						pr.ReviewsRequested != nil || pr.HeadChecks != record.HeadChecksUnread || pr.NullMergeableReads != 0 {
						t.Fatalf("an older answer obscured the read owed after a return or link: %+v", pr)
					}
				}
			}
			if tc.readQueued {
				if _, _, _, err := w.readMergeState(ctx, pullReadOf("acme/widgets", 86)); err != nil {
					t.Fatalf("the merge-state read the return queued: %v", err)
				}
				row, full := row86(t, pool), fullEnds86(t, pool)
				if row == nil || row.State != tc.state86 || tc.full86 >= 0 && full != tc.full86 {
					t.Fatalf("after the read the return queued, #86's row is %+v and the outbox holds %d rows of CAPTURE-1 naming #86; want it %q, with %d",
						row, full, tc.state86, tc.full86)
				}
				// Only a merge applied in full as the issue's own pull request records it merged as
				// its own; one written on the row alone never does.
				if tc.state86 == record.PullRequestMerged && !row.MergedAsOwn {
					t.Fatalf("after the read the return queued, #86's row is %+v, want its merge applied in full as CAPTURE-1's own (MergedAsOwn)", row)
				}
				mu.Lock()
				clear(requests)
				mu.Unlock()
			}
			if tc.done {
				if _, err := pool.Exec(ctx, `update issues set phase = 'done' where key = 'CAPTURE-1'`); err != nil {
					t.Fatalf("put CAPTURE-1 out of the workflow: %v", err)
				}
			}

			w.readIssuesAtStart(ctx)
			if tc.linkBetween {
				if _, err := pool.Exec(ctx, `insert into pull_request_links (issue, repo, number) values ('CAPTURE-1', 'acme/widgets', 86)`); err != nil {
					t.Fatalf("link acme/widgets#86 from CAPTURE-1: %v", err)
				}
				if _, err := pool.Exec(ctx, `update pull_requests set merge_state = 'unknown', mergeability = 'UNKNOWN' where number = 86`); err != nil {
					t.Fatalf("record #86's merge answer as unknown: %v", err)
				}
			}
			w.readIssuesAtStart(ctx)

			counted := func(message string) int {
				n := 0
				for _, line := range loggedMessages(t, logs.String(), message) {
					if line["pullRequests"] == float64(1) {
						n++
					}
				}
				return n
			}
			passedOver := counted("the start reads no open pull request its issue left on another repository")
			unnamedOver := counted("the start reads no open pull request whose issue's record names no GitHub repository yet")
			mu.Lock()
			reads86 := requests["/repos/acme/widgets/pulls/86"] + requests["/repos/acme/gizmos/pulls/86"]
			reads87 := requests["/repos/acme/widgets/pulls/87"]
			others := map[string]int{}
			for path, n := range requests {
				switch {
				case path == "/repos/acme/widgets/pulls/86", path == "/repos/acme/gizmos/pulls/86", path == "/repos/acme/widgets/pulls/87", strings.HasSuffix(path, "/pulls"):
				default:
					others[path] = n
				}
			}
			mu.Unlock()
			if reads86 != tc.reads86 || passedOver != tc.passedOver || unnamedOver != tc.unnamedOver {
				t.Fatalf("two starts read #86 %d times, passed it over at %d starts and counted it unnamed at %d; want %d, %d and %d",
					reads86, passedOver, unnamedOver, tc.reads86, tc.passedOver, tc.unnamedOver)
			}
			if len(others) != 0 {
				t.Fatalf("the starts asked GitHub %v besides the two pull requests and the branch listings: the read of a row its issue left follows no head and reads no merge state", others)
			}
			if reads87 != 0 {
				t.Fatalf("two starts read CAPTURE-2's current #87 %d times, want 0", reads87)
			}
			row := row86(t, pool)
			if row == nil || row.State != tc.state86 || row.HeadSHA != tc.head86 || row.MergeSHA != tc.merge86 {
				t.Fatalf("after the starts #86's row is %+v, want state %q at head %q with merge %q", row, tc.state86, tc.head86, tc.merge86)
			}
			if full := fullEnds86(t, pool); tc.full86 >= 0 && full != tc.full86 {
				t.Fatalf("the outbox holds %d rows of CAPTURE-1 naming #86, want %d: only an end applied in full writes one, and a return applies none twice", full, tc.full86)
			}
		})
	}
}

// row86 is the row the record holds of acme/widgets#86, under that name or acme/gizmos, the name a
// configured rename moves it to; nil for none.
func row86(t *testing.T, pool *store.Pool) *record.PullRequest {
	t.Helper()
	var pr *record.PullRequest
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		pr, err = ghrepo.Under(ghrepo.MustRenames(ghrepo.MustRename("acme/widgets", "acme/gizmos")), "acme/widgets", func(name string) (*record.PullRequest, error) {
			return record.NewStore().PullRequestRowByNumber(ctx, tx, name, 86)
		})
		return err
	}); err != nil {
		t.Fatalf("read #86's row: %v", err)
	}
	return pr
}

// fullEnds86 is how many outbox rows of CAPTURE-1 name #86: the read of its tasks' branches a close
// in full queues (record.PullRequestBranchRead), or the notice of its last pull request closed
// without a merge, which no write of the row alone queues.
func fullEnds86(t *testing.T, pool *store.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox where issue = 'CAPTURE-1'
		and (payload->>'number' = '86' or payload->>'reason' like '%#86 %')`).Scan(&n); err != nil {
		t.Fatalf("count the outbox rows of CAPTURE-1 naming #86: %v", err)
	}
	return n
}

// captureFootprint is what a fact of a pull request can change beyond its row: CAPTURE-1's phase
// and the moment the record last marked it moved, and how many rows the outbox holds, which every
// notice, read and status write the workflow queues adds to.
type captureFootprint struct {
	phase, moved string
	outbox       int
}

func captureStanding(t *testing.T, pool *store.Pool) captureFootprint {
	t.Helper()
	var footprint captureFootprint
	if err := pool.QueryRow(context.Background(), `select phase, coalesce(moved_at::text, ''), (select count(*) from outbox)
		from issues where key = 'CAPTURE-1'`).Scan(&footprint.phase, &footprint.moved, &footprint.outbox); err != nil {
		t.Fatalf("read CAPTURE-1's phase, moved mark and the outbox: %v", err)
	}
	return footprint
}
