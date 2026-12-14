package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// mergeGitHub is GitHub as the turn's read of a blocker's merge reaches it: other/repo, whose
// default branch is trunk, with the pull requests pulls holds by number, each answered as GET
// /pulls/{number} answers it.
func mergeGitHub(t *testing.T, pulls map[int]string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/other/repo" {
			_, _ = fmt.Fprint(w, `{"full_name":"other/repo","default_branch":"trunk"}`)
			return
		}
		for number, body := range pulls {
			if r.URL.Path == fmt.Sprintf("/repos/other/repo/pulls/%d", number) {
				_, _ = fmt.Fprint(w, body)
				return
			}
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(server.Close)
	return server
}

// blockerMergedPull is a pull request GitHub shows merged into base of other/repo at noon.
func blockerMergedPull(number int, base string) string {
	return fmt.Sprintf(`{"number":%d,"state":"closed","merged":true,"merged_at":"2026-12-13T12:00:00Z","base":{"ref":%q,"repo":{"full_name":"other/repo"}},"head":{"ref":"work","repo":{"full_name":"other/repo"}}}`,
		number, base)
}

// blockerOpenPull is a pull request GitHub shows open onto trunk of other/repo.
func blockerOpenPull(number int) string {
	return fmt.Sprintf(`{"number":%d,"state":"open","base":{"ref":"trunk","repo":{"full_name":"other/repo"}},"head":{"ref":"more","repo":{"full_name":"other/repo"}}}`, number)
}

// A root blocked by an issue of another project starts once that issue's work has merged into the
// default branch of its repository, though Dispatch still shows the issue in verifying: the turn
// reads the blocker's pull request from Dispatch and its merge from GitHub, the mirror writes the
// read, and the judgement of the same pass sees the root wait for a slot alone. A pull request of
// the blocker still open beside the merged one, linked or attributed to it by Dispatch, and a merge
// into another branch, hold the root.
func TestTheTurnStartsAnIssueWhoseBlockerMergedItsWork(t *testing.T) {
	t.Parallel()
	log := []json.RawMessage{
		json.RawMessage(`{"seq":1,"type":"issue.created","created_at":"2026-12-13T09:00:00Z","payload":{"status":"todo"}}`),
		json.RawMessage(`{"seq":5,"type":"issue.updated","created_at":"2026-12-13T12:30:00Z","payload":{"status":"verifying","changed":["status"]}}`),
	}
	for _, tc := range []struct {
		name    string
		pulls   map[int]string
		links   []dispatch.IssueLink
		also    []dispatch.IssuePullRequest
		started bool
	}{
		{name: "merged into the default branch", pulls: map[int]string{4: blockerMergedPull(4, "trunk")}, started: true},
		{name: "an open pull request linked beside the merged one", pulls: map[int]string{4: blockerMergedPull(4, "trunk"), 5: blockerOpenPull(5)},
			links: []dispatch.IssueLink{{URL: "https://github.com/other/repo/pull/5"}}},
		{name: "an open pull request Dispatch attributes beside the merged one", pulls: map[int]string{4: blockerMergedPull(4, "trunk"), 6: blockerOpenPull(6)},
			also: []dispatch.IssuePullRequest{{Repo: "other/repo", Number: 6, State: "open", URL: "https://github.com/other/repo/pull/6"}}},
		{name: "merged into another issue's branch", pulls: map[int]string{4: blockerMergedPull(4, "legion/OTHER-3")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			github := mergeGitHub(t, tc.pulls)
			attributed := append(slices.Clone(tc.also), dispatch.IssuePullRequest{Repo: "other/repo", Number: 4, State: "merged", URL: "https://github.com/other/repo/pull/4"})
			client := &tickDispatch{
				issues: map[string]dispatch.Issue{foreignBlocker: {Key: foreignBlocker, Project: foreignProject, Status: "verifying", LastSeq: 5,
					PullRequests: attributed, PullRequestsKnown: true, Links: tc.links, LinksKnown: true}},
				logs: map[string][]json.RawMessage{foreignBlocker: log},
			}
			w := tickRuntime(t, pool, client)
			w.tokens, w.githubAPI = roleTokens{}, github.URL
			w.defaultBranches = newDefaultBranches(roleTokens{}, nil, github.URL, defaultBranchTTL, time.Now)
			seedWaitingRoot(t, pool, "CAPTURE-50", "A")
			seedTickMirror(t, pool, "CAPTURE-50", "todo", 1, foreignBlocker)
			seedForeignMirror(t, pool, foreignBlocker, "in_progress", 4)
			seedFixtureRank(t, pool, "CAPTURE", nil, []string{"CAPTURE-50"}, nil)

			w.applyControllerTick(context.Background(), time.Now())
			drainFixtureRank(t, pool, w.admission, client, w.handlers...)

			if row := foreignMirrored(t, pool)[foreignBlocker]; row.Status != "verifying" {
				t.Fatalf("the mirror holds %s at %q, want verifying: the blocker is not done", foreignBlocker, row.Status)
			}
			slotted := tickSlotted(t, pool)
			if started := slices.Equal(slotted, []string{"CAPTURE-50"}); started != tc.started {
				t.Fatalf("slots = %v, want CAPTURE-50 started %t", slotted, tc.started)
			}
			if read := storedMerge(t, pool, foreignBlocker); read == nil || !read.Known || len(read.PullRequests) != len(tc.pulls) {
				t.Fatalf("the stored merge of %s = %+v, want Dispatch's read of its %d pull requests", foreignBlocker, read, len(tc.pulls))
			}
			var accepted int
			if err := pool.QueryRow(context.Background(), `select count(*) from blocker_acceptances where dependent = 'CAPTURE-50' and blocker = $1 and generation = 1`,
				foreignBlocker).Scan(&accepted); err != nil {
				t.Fatal(err)
			}
			if want := map[bool]int{true: 1, false: 0}[tc.started]; accepted != want {
				t.Fatalf("CAPTURE-50 holds %d acceptances of %s's merge, want %d: the pass that starts it past the merge accepts it", accepted, foreignBlocker, want)
			}
		})
	}
}

// storedMerge is the merge read the store holds of key, nil for none.
func storedMerge(t *testing.T, pool *store.Pool, key string) *record.BlockerMerge {
	t.Helper()
	rows, err := store.ReadOnly(t.Context(), pool, "read the stored merge", func(ctx context.Context, tx pgx.Tx) ([]record.DispatchIssueRow, error) {
		return record.NewStore().DispatchIssuesOf(ctx, tx, []string{key})
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Key == key {
			return row.Merge
		}
	}
	return nil
}

// The turn's read of the track of a blocker the daemon records takes two things from Dispatch: the
// pull requests it attributes to the issue, every one of them with the state Dispatch names, which
// its row read lists, and the issue's event log through the sequence that read showed, which says
// when the issue was last reopened from done. A read that kept one of two attributed pull requests
// would miss one still open beside a merged one, and release the wait while work is open. An
// answer whose event log does not reach that sequence leaves the history unknown, which holds the
// blocker's dependents until it is done, so the live proof's board answers as Dispatch does
// (blocker_merge_live_test.go seeds both).
func TestTheTurnReadsARecordedBlockersTrackFromDispatchsAnswerAndItsEventLog(t *testing.T) {
	t.Parallel()
	const blocker = "CAPTURE-9"
	for _, tc := range []struct {
		name   string
		answer func(*liveDispatch)
		want   record.BlockerTrack
	}{
		{name: "an answer with no event log", answer: func(*liveDispatch) {},
			want: record.BlockerTrack{Issue: blocker, Seq: 1, Status: "retro", AttributionKnown: true, Attributed: []record.BlockerPullRequest{}}},
		{name: "an answer that names two pull requests and the log", want: record.BlockerTrack{Issue: blocker, Seq: 1, Status: "retro",
			HistoryKnown: true, AttributionKnown: true, Attributed: []record.BlockerPullRequest{
				{Repo: liveRepo, Number: 8, State: record.PullRequestOpen}, {Repo: liveRepo, Number: 7, State: record.PullRequestMerged}}},
			answer: func(board *liveDispatch) {
				board.attributePullRequest(blocker, liveRepo, 8, "open")
				board.attributePullRequest(blocker, liveRepo, 7, "merged")
				board.retainIssueUpdate(blocker, 1, "retro", "", false)
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			board := newLiveDispatch(t, "CAPTURE")
			board.show(blocker, "retro")
			tc.answer(board)
			w := &workflowRuntime{dispatch: dispatch.New(board.url, nil), log: slog.New(slog.NewTextHandler(io.Discard, nil))}
			issue, err := w.dispatch.IssueRow(context.Background(), blocker)
			if err != nil {
				t.Fatalf("read %s from the board: %v", blocker, err)
			}
			track, read := w.readTrack(context.Background(), blocker, issue)
			if !read || !reflect.DeepEqual(track, tc.want) {
				t.Fatalf("the turn read the track %+v (read %t), want %+v", track, read, tc.want)
			}
		})
	}
}
