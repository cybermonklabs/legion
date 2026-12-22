package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os/exec"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// closingGitHub is what a test of a close of pull requests adds to the fake repository, which opens,
// reads and closes pull requests itself and leaves a comment on one to its caller: it answers each
// comment, and keeps each comment's body and each close, with the bearer token of the request that
// made it, in the order they came.
type closingGitHub struct {
	mu     sync.Mutex
	called []string
}

// comment answers r where it is a comment on a pull request of acme/widgets, and reports whether
// it was.
func (g *closingGitHub) comment(w http.ResponseWriter, r *http.Request) bool {
	rest, ok := strings.CutPrefix(r.URL.Path, "/repos/acme/widgets/issues/")
	number, isComment := strings.CutSuffix(rest, "/comments")
	if !ok || !isComment || r.Method != http.MethodPost {
		return false
	}
	var body struct {
		Body string `json:"body"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return false
	}
	g.record(fmt.Sprintf("comment %q on #%s with %s", body.Body, number, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")))
	w.WriteHeader(http.StatusCreated)
	_, _ = w.Write([]byte(`{}`))
	return true
}

// closed keeps the close of a pull request that r is, before the fake answers it.
func (g *closingGitHub) closed(r *http.Request) {
	if number, ok := strings.CutPrefix(r.URL.Path, "/repos/acme/widgets/pulls/"); ok && r.Method == http.MethodPatch {
		g.record(fmt.Sprintf("close #%s with %s", number, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")))
	}
}

func (g *closingGitHub) record(call string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.called = append(g.called, call)
}

// calls is each comment and close the fake received, in order.
func (g *closingGitHub) calls() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.called)
}

// pullRequestsOnGitHub stands the fake of the rig up with closing's answers beside its own, and
// opens, as the fake opens pull requests of a branch that holds a commit main lacks, one pull request
// of each branch of branches, in order, so the first is its #1. It records each as the issue's
// pull request of its branch, open against main.
func (rig *taskBranchRig) pullRequestsOnGitHub(t *testing.T, closing *closingGitHub, branches ...string) {
	t.Helper()
	api := githubtest.Server(t, githubtest.Spec{Record: closing.closed, Handle: func(w http.ResponseWriter, r *http.Request) {
		if !closing.comment(w, r) && !rig.github.Handler(w, r) {
			githubtest.Unexpected(t, w, r)
		}
	}})
	rig.runner.githubAPI = api
	ctx := context.Background()
	client := githubrest.Client{Token: "test", API: githubrest.RepositoryAPI(api, ghrepo.MustParse("acme/widgets"))}
	for i, branch := range branches {
		number := i + 1
		head := rig.github.Commit(t, branch, map[string]string{fmt.Sprintf("pull-%d.txt", number): "work\n"}, fmt.Sprintf("work for #%d", number))
		if err := client.Post(ctx, "/pulls", map[string]string{"title": fmt.Sprintf("LEGION-208: #%d", number), "head": branch, "base": "main"}, nil); err != nil {
			t.Fatalf("open the pull request of %s: %v", branch, err)
		}
		pr := record.PullRequest{Issue: taskBranchIssue.Key, Repo: "acme/widgets", Number: number, Branch: branch, Base: "main",
			HeadSHA: head, Failing: []string{}, State: record.PullRequestOpen, MergeState: record.MergeStateClean}
		if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error { return rig.records.PutPullRequest(ctx, tx, pr) }); err != nil {
			t.Fatalf("record pull request #%d: %v", number, err)
		}
	}
}

// merge applies the merge of pull request number as GitHub sends it (applyFact).
func (rig *taskBranchRig) merge(t *testing.T, number int) {
	t.Helper()
	applyFact(t, rig.pool, "test", fmt.Sprintf("merged-%d", number),
		intake.PullRequestMerged{Repo: "acme/widgets", Number: number, MergeSHA: fmt.Sprintf("merge-%d", number)}, rig.runner.handlers...)
}

// queuedPayloadsOf is the payload of each row of kind the outbox holds, in the order they were queued,
// each decoded as a T.
func queuedPayloadsOf[T any](t *testing.T, rig *taskBranchRig, kind record.OutboxKind) []T {
	t.Helper()
	rows, err := rig.pool.Query(context.Background(), `select payload from outbox where kind = $1 order by id`, string(kind))
	var payloads [][]byte
	if err == nil {
		payloads, err = pgx.CollectRows(rows, pgx.RowTo[[]byte])
	}
	if err != nil {
		t.Fatalf("read the %s rows: %v", kind, err)
	}
	decoded := make([]T, len(payloads))
	for i, payload := range payloads {
		if err := json.Unmarshal(payload, &decoded[i]); err != nil {
			t.Fatalf("decode a %s row: %v", kind, err)
		}
	}
	return decoded
}

// pullRequestStates is the state the fake holds each pull request in, by number.
func (rig *taskBranchRig) pullRequestStates() map[int]string {
	states := map[int]string{}
	for _, pull := range rig.github.PullRequests() {
		states[pull.Number] = pull.State
	}
	return states
}

// Only an exact head on the default branch can be closed after a sibling merge. The merge of
// #2 leaves #1 and #3 as cleanup candidates, but only #1 is on main. #5 is not any task's pull
// request and cannot be a candidate.
func TestTheMergeClosesEachOtherPullRequestOfTheIssue(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "b", needs: []string{"a", "c", "d"}}, plannedTask{id: "c"}, plannedTask{id: "d"})
	closing := &closingGitHub{}
	rig.pullRequestsOnGitHub(t, closing, rig.branch(t, "a"), rig.branch(t, "b"), rig.branch(t, "c"), rig.branch(t, "d"), "legion/LEGION-208.gone")
	client := githubrest.Client{Token: "test", API: githubrest.RepositoryAPI(rig.runner.githubAPI, ghrepo.MustParse("acme/widgets"))}
	if err := client.Post(t.Context(), "/merges", map[string]string{"base": "main", "head": rig.branch(t, "a")}, nil); err != nil {
		t.Fatalf("integrate only #1's exact head into main: %v", err)
	}
	closeRows := func() []record.TaskPullRequestsClose {
		return queuedPayloadsOf[record.TaskPullRequestsClose](t, rig, record.OutboxKindTaskPullRequestsClose)
	}

	rig.merge(t, 4)
	if closes := closeRows(); len(closes) != 0 {
		t.Fatalf("the rows that close pull requests after d's merge = %+v, want none: d is no task that merges", closes)
	}

	rig.merge(t, 2)
	closes := closeRows()
	if len(closes) != 1 || closes[0].Generation != taskBranchIssue.Generation || len(closes[0].Numbers) != 0 ||
		closes[0].Comment != "Merged in #2." || !slices.Equal(closes[0].SiblingHeads, []record.CloseTaskHead{
		{Task: "a", Repo: "acme/widgets", Number: 1, Head: rig.github.Head(t, rig.branch(t, "a")), DefaultBranch: "main"},
		{Task: "c", Repo: "acme/widgets", Number: 3, Head: rig.github.Head(t, rig.branch(t, "c")), DefaultBranch: "main"},
	}) {
		t.Fatalf("sibling cleanup rows after b's merge = %+v, want the guarded candidates #1 and #3 only", closes)
	}
	var id int64
	if err := rig.pool.QueryRow(t.Context(), `select id from outbox where kind = $1`, string(record.OutboxKindTaskPullRequestsClose)).Scan(&id); err != nil {
		t.Fatalf("read the guarded cleanup row: %v", err)
	}
	if err := rig.execute(id); err != nil {
		t.Fatalf("execute the guarded cleanup row: %v", err)
	}
	calls := []string{
		"close #1 with implement-app-token-for-acme", `comment "Merged in #2." on #1 with implement-app-token-for-acme`,
	}
	if got := closing.calls(); !slices.Equal(got, calls) {
		t.Errorf("the comments and closes GitHub received = %q, want %q", got, calls)
	}
	if got, want := rig.pullRequestStates(), map[int]string{1: "closed", 2: "open", 3: "open", 4: "open", 5: "open"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the pull requests on GitHub stand %v, want %v: only #1 was proved on main", got, want)
	}
}

func TestASiblingCloseSettlesBeforeTheIssueCanFinish(t *testing.T) {
	t.Parallel()
	t.Run("the proved head stays put", func(t *testing.T) { siblingCloseInVerifying(t, siblingCloseScenario{}) })
	t.Run("a missing comment route does not hold a proved close", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{commentMissing: true})
	})
	t.Run("a PATCH 404 settles a missing pull request", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{patchMissing: true})
	})
	t.Run("a PATCH 5xx retries once the timeline shows no close since the attempt", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{rejectOnce: true, serverError: true})
	})
	t.Run("a rate-limited PATCH still retries", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{rejectOnce: true, rateLimited: true})
	})
	t.Run("the head moves during the close and the timeline shows Legion's own close", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{pushDuring: true})
	})
	t.Run("the head moved before the close", func(t *testing.T) { siblingCloseInVerifying(t, siblingCloseScenario{pushBefore: true}) })
	t.Run("a rejected close retries the unchanged head", func(t *testing.T) { siblingCloseInVerifying(t, siblingCloseScenario{rejectOnce: true}) })
	t.Run("recovery does not reopen a later explicit close", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{pushDuring: true, recloseDuringRecovery: true})
	})
	t.Run("a same-second reopen during the comment wins", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{reopenOnComment: true})
	})
	t.Run("a reopen during the comment in the second of the close and of the prior update wins", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{reopenOnComment: true, closeInRowSecond: true})
	})
	t.Run("a person's close deferred during a refused write is read before the attempt ends", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{rejectOnce: true, rateLimited: true, closeDuringRefusedWrite: true})
	})
	t.Run("a push that rewinds main during the write undoes Legion's close", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{rewindDuringWrite: true})
	})
	t.Run("a push that keeps the head on main during the write keeps Legion's close", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{advanceDuringWrite: true})
	})
	t.Run("a person's close in the second of a masked close and its reopen is recorded", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{maskedClose: true, finalCloseSameSecond: true})
	})
	t.Run("a reopen tied to a settled final close does not reopen the record", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{maskedClose: true, finalCloseFirst: true})
	})
	t.Run("a person's close tied to Legion's compensation is recorded", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{rewindDuringWrite: true, closeAfterCompensation: true})
	})
	t.Run("only Legion's own close after its compensation changes nothing", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{rewindDuringWrite: true, oldCloseAfterCompensation: true})
	})
	t.Run("an older tied close after a reopen around a refused write does not close the record", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{rejectOnce: true, rateLimited: true, closeInRowSecond: true, reopenDuringRefusedWrite: true})
	})
	t.Run("a push that restores the head before the closer read keeps Legion's close", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{rewindDuringWrite: true, restoreDuringCloserRead: true})
	})
	t.Run("a same-second reopen before the post-close read wins", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{pushDuring: true, reopenBeforeRead: true})
	})
	t.Run("a generation change during the pre-close read prevents the write", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{changeGenerationOnRead: true})
	})
	t.Run("a lost close response does not close an explicitly reopened pull request again", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{lostClose: true, reopenBeforeRead: true})
	})
	t.Run("a lost close response still settles the proved head that stayed closed", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{lostClose: true})
	})
	t.Run("a human close delivered during the final read is counted after a new read", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{pushDuring: true, closeDuringRead: true})
	})
	t.Run("a PATCH 5xx that hid a close a person reopened in the same second is not retried", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{maskedClose: true})
	})
	t.Run("a PATCH 5xx whose timeline holds the attempt past its first page is not retried", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{maskedClose: true, timeline: timelineTruncated})
	})
	t.Run("a PATCH 5xx whose timeline GitHub refuses is not retried", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{maskedClose: true, timeline: timelineForbidden})
	})
	t.Run("a person's same-second reopen and close after a push during the close is held, not undone", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{pushDuring: true, recloseBeforeRead: true})
	})
	t.Run("a close at a pushed head whose issue read GitHub refuses is held, not undone", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{pushDuring: true, timeline: timelineForbidden})
	})
	t.Run("a close at a pushed head that GitHub names no closer for is held, not undone", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{pushDuring: true, timeline: timelineWithoutClose})
	})
	t.Run("a person's close after Legion's that the events list lacks is held, not undone", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{pushDuring: true, laggingEvents: true})
	})
	t.Run("a closer with Legion's login and another user id is held, not undone", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{pushDuring: true, closerLookalike: true})
	})
	t.Run("a PATCH 404 of a pull request GitHub still reads open keeps its hold", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{patchRefused: true})
	})
	t.Run("a close delivered during the merge comment does not post the comment again", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{closeOnComment: true})
	})
	t.Run("a close delivered during a refused merge comment does not post the comment again", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{closeOnComment: true, commentRefused: true})
	})
	t.Run("a PATCH 5xx retries when the only events are a person's reopen before the attempt", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{rejectOnce: true, serverError: true, lastUpdateWasReopen: true})
	})
	t.Run("a PATCH 5xx retries after a person's reopen two seconds before the attempt", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{rejectOnce: true, serverError: true, lastUpdateWasReopen: true, recentReopen: true})
	})
	t.Run("a PATCH 5xx retries after a person's reopen of a close the second before", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{rejectOnce: true, serverError: true, lastUpdateWasReopen: true, recentReopen: true,
			splitReopen: true})
	})
	t.Run("a PATCH 5xx whose masked close shares the second of the last update is not retried", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{maskedClose: true, maskedInLastSecond: true})
	})
	t.Run("a PATCH 5xx is not retried after a person's close and reopen newer than the read", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{rejectOnce: true, serverError: true, personPairAfterRead: true})
	})
	t.Run("a person's close that arrives while Legion reads who closed it is not undone", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{pushDuring: true, recloseDuringEvents: true})
	})
	t.Run("a person's reopen before Legion reads who closed it is read again, not settled closed", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{pushDuring: true, reopenBeforeEvents: true})
	})
	t.Run("a PATCH 5xx after the notice of a missing proof still tells the architect of the hold", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{maskedClose: true, noticedUnproved: true})
	})
	t.Run("Legion's own close after a person's reopen in the same second is still Legion's to undo", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{pushDuring: true, reopenedBeforeClose: true})
	})
	t.Run("Legion's own reopen applied late is read again, not settled closed", func(t *testing.T) {
		siblingCloseInVerifying(t, siblingCloseScenario{pushDuring: true, reopenedBeforeClose: true, reopenTimesOut: true})
	})
}

// siblingCloseScenario is what happens around the cleanup of #1. recloseBeforeRead has a person
// reopen #1 and close it again in the second of the close; maskedClose has GitHub make the close,
// a person reopen #1 in the same second, and the gateway answer the close 502; patchRefused
// answers the close 404 while #1 stays open; closeOnComment delivers the webhook of the close
// during the merge comment, which commentRefused refuses; timeline is what #1's events and its
// issue read show of who closed it. lastUpdateWasReopen makes a person's close and reopen #1's
// last update, an hour before GitHub's clock at the cleanup, or two seconds with recentReopen.
// recloseDuringEvents has a person reopen and close #1 in the second of the close while Legion
// reads #1 as an issue, and delivers the close's webhook then. reopenBeforeEvents has a person
// reopen #1 after the read that found it closed, with no webhook. noticedUnproved has the
// architect told that #1's head lacked proof before a read proved it. reopenedBeforeClose has a
// person close and reopen #1 in the second of the close, before it. reopenTimesOut has the gateway
// time out Legion's reopen, which GitHub applies only while a later issue read of #1 is in
// flight. laggingEvents has a person reopen and close #1 after Legion's close in the same second,
// which #1's events list does not yet show. closerLookalike has #1's issue read name its closer
// with the bot's login and another user id.
type siblingCloseScenario struct {
	pushBefore, pushDuring, rejectOnce       bool
	recloseDuringRecovery, reopenOnComment   bool
	reopenBeforeRead, changeGenerationOnRead bool
	lostClose, closeDuringRead               bool
	commentMissing                           bool
	patchMissing, serverError                bool
	rateLimited                              bool

	recloseBeforeRead, maskedClose bool
	patchRefused, closeOnComment   bool
	commentRefused                 bool
	timeline                       siblingTimeline

	lastUpdateWasReopen, recloseDuringEvents bool
	// recentReopen puts GitHub's Date two seconds after #1's last update; splitReopen moves the
	// person's close of that update to the second before. maskedInLastSecond stamps the masked
	// close and the person's reopen with #1's last update, the second the reads still show, and
	// GitHub's Date two seconds later.
	recentReopen, splitReopen, maskedInLastSecond bool
	reopenBeforeEvents, noticedUnproved           bool
	reopenedBeforeClose, reopenTimesOut           bool
	laggingEvents, closerLookalike                bool
	// personPairAfterRead lists a person's close and reopen a second after the clock every read of
	// #1 shows: the events are newer than the read that followed the 5xx.
	personPairAfterRead bool
	// closeInRowSecond closes #1 in the second #1's record was last updated in. closeDuringRefusedWrite
	// has a person close #1 while a rate-limited write is in flight, delivers that webhook before the
	// refusal, refuses the next read too, and rewinds main off #1's head before the retry.
	// rewindDuringWrite and advanceDuringWrite process a push of main while the close is in flight:
	// back to before #1's merge, or forward to a commit on top of it. finalCloseSameSecond has a person
	// close #1 again, after the masked close and the reopen, in the same second.
	closeInRowSecond, closeDuringRefusedWrite bool
	rewindDuringWrite, advanceDuringWrite     bool
	finalCloseSameSecond                      bool
	// finalCloseFirst delivers the person's final close in the masked close's second before the
	// earlier reopen, and settles the read they ask for between them. closeAfterCompensation has a
	// person close #1 again in the second of Legion's close and its compensation, and delivers it
	// after settlement; oldCloseAfterCompensation delivers only Legion's own close then. Both also
	// deliver an older close. reopenDuringRefusedWrite has a person close and reopen #1 in its
	// recorded second while a write is refused, delivers only the reopen, and delivers the older
	// close after a rewind. restoreDuringCloserRead pushes #1's head back onto main before GitHub
	// answers the read of who closed #1.
	finalCloseFirst, closeAfterCompensation            bool
	oldCloseAfterCompensation, restoreDuringCloserRead bool
	reopenDuringRefusedWrite                           bool
}

// siblingTimeline is what GitHub shows of a close attempt: #1's issue events, the bounded read
// after a 5xx, and #1 read as an issue, whose closed_by names who made its close.
type siblingTimeline int

const (
	// timelineShown lists each close and reopen, the attempt's among them, and names who closed #1.
	timelineShown siblingTimeline = iota
	// timelineForbidden refuses both reads, as GitHub refuses a token without permission to read issues.
	timelineForbidden
	// timelineWithoutClose lists no event of the close GitHub made and names no one as its closer.
	timelineWithoutClose
	// timelineTruncated lists a hundred older mentions first, so the attempt's events fall past the
	// first page of any size GitHub serves.
	timelineTruncated
)

// implementBotLogin is the implement App's bot login, as implementBotTokens' leases name it.
const implementBotLogin = "legion-implementer[bot]"

// siblingPerson is the login of a person who closes, reopens and mentions #1.
const siblingPerson = "octo-maintainer"

// implementBotTokens is roleTokens whose implement App leases name the App's bot, as a token
// manager's leases do (appauth.Lease.Identity), so the cleanup can tell its own close from a
// person's by the bot user id in the lease of the token it closed with.
type implementBotTokens struct{ roleTokens }

func (t implementBotTokens) Token(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	lease, err := t.roleTokens.Token(ctx, role, owner)
	return implementBotLease(lease, role), err
}

func (t implementBotTokens) ReadToken(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	lease, err := t.roleTokens.ReadToken(ctx, role, owner)
	return implementBotLease(lease, role), err
}

// implementBotLease is lease, naming the implement App's bot where role is the implement App.
func implementBotLease(lease appauth.Lease, role appauth.AppRole) appauth.Lease {
	if role == appauth.Implement {
		lease.Identity = appauth.GitIdentity{Name: implementBotLogin, Email: "100000001+" + implementBotLogin + "@users.noreply.github.com"}
	}
	return lease
}

// siblingPullEvent is one issue event of #1: its id, what happened (closed, reopened or mentioned),
// the login of who did it, and GitHub's second for it.
type siblingPullEvent struct {
	id           int64
	event, actor string
	at           time.Time
}

// githubUser is login as GitHub names a user: the implement App's bot as a Bot with the user id
// its lease's noreply email carries, a person as a User, and no one as null.
func githubUser(login string) any {
	switch login {
	case "":
		return nil
	case implementBotLogin:
		return map[string]any{"login": login, "id": 100000001, "node_id": "BOT_kgDOBfXk4Q", "type": "Bot", "site_admin": false}
	}
	return map[string]any{"login": login, "id": 583231, "node_id": "MDQ6VXNlcjU4MzIzMQ==", "type": "User", "site_admin": false}
}

// answer is e as GitHub lists an issue event: the bot of a GitHub App acts as a Bot and names the
// App that performed the event, and a person acts as a User and names none.
func (e siblingPullEvent) answer() map[string]any {
	actor := githubUser(e.actor)
	var app any
	if e.actor == implementBotLogin {
		app = map[string]any{"id": 12345, "slug": "legion-implementer", "node_id": "A_kwHOAcmeQw", "name": "legion-implementer"}
	}
	kind := map[string]string{"closed": "CE", "reopened": "REE", "mentioned": "MEE"}[e.event]
	return map[string]any{
		"id": e.id, "node_id": fmt.Sprintf("%s_lADOAcme%d", kind, e.id),
		"url": fmt.Sprintf("https://api.github.com/repos/acme/widgets/issues/events/%d", e.id), "actor": actor,
		"event": e.event, "commit_id": nil, "commit_url": nil,
		"created_at": e.at.UTC().Format(time.RFC3339), "performed_via_github_app": app,
	}
}

// answerIssueEvents answers r, GitHub's list of the issue events of #1, with the page of events r
// asks for, oldest first: per_page events (30 where r names none, at most 100) on page page (the
// first where r names none), with the Link header GitHub sends for the pages before and after it.
func answerIssueEvents(w http.ResponseWriter, r *http.Request, events []siblingPullEvent) {
	query := r.URL.Query()
	perPage, page := 30, 1
	if n, err := strconv.Atoi(query.Get("per_page")); err == nil && n > 0 {
		perPage = min(n, 100)
	}
	if n, err := strconv.Atoi(query.Get("page")); err == nil && n > 0 {
		page = n
	}
	last := max(1, (len(events)+perPage-1)/perPage)
	start := min(len(events), (page-1)*perPage)
	end := min(len(events), start+perPage)
	link := func(to int, rel string) string {
		values := url.Values{"per_page": {strconv.Itoa(perPage)}, "page": {strconv.Itoa(to)}}
		return fmt.Sprintf("<http://%s%s?%s>; rel=%q", r.Host, r.URL.Path, values.Encode(), rel)
	}
	var links []string
	if page > 1 {
		links = append(links, link(page-1, "prev"))
	}
	if page < last {
		links = append(links, link(page+1, "next"), link(last, "last"))
	}
	if page > 1 {
		links = append(links, link(1, "first"))
	}
	if len(links) != 0 {
		w.Header().Set("Link", strings.Join(links, ", "))
	}
	answers := make([]map[string]any, 0, end-start)
	for _, event := range events[start:end] {
		answers = append(answers, event.answer())
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(answers)
}

func siblingCloseInVerifying(t *testing.T, scenario siblingCloseScenario) {
	t.Helper()
	const advanced = "9999999999999999999999999999999999999999"
	rig := newTaskBranchRig(t, plannedTask{id: "t"}, plannedTask{id: "m", needs: []string{"t"}})
	closing := &closingGitHub{}
	branch := rig.branch(t, "t")
	rig.pullRequestsOnGitHub(t, closing, branch, rig.branch(t, "m"))
	client := githubrest.Client{Token: "test", API: githubrest.RepositoryAPI(rig.runner.githubAPI, ghrepo.MustParse("acme/widgets"))}
	preMerge := rig.github.Head(t, "main")
	if err := client.Post(t.Context(), "/merges", map[string]string{"base": "main", "head": branch}, nil); err != nil {
		t.Fatal(err)
	}
	proved := rig.github.Head(t, branch)
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		issue := taskBranchIssue
		task := storedTaskID(t, tx, rig.records, issue.Key, issue.Generation, "t")
		if err := rig.records.MoveTask(ctx, tx, task, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskPassed); err != nil {
			return err
		}
		m := storedTaskID(t, tx, rig.records, issue.Key, issue.Generation, "m")
		return rig.records.MoveTask(ctx, tx, m, record.TaskPlace{Kind: record.PlaceMerge}, record.TaskRunning)
	}); err != nil {
		t.Fatal(err)
	}
	input := taskBranchIssue
	input.Phase, input.Status = "merging", "retro"
	putOutboxIssue(t, rig.pool, rig.records, input)
	rig.merge(t, 2)
	issue := recordOf(t, rig.pool, rig.records, input.Key)
	if issue.Phase != "verifying" {
		t.Fatalf("after #2's merge the issue stands at %s, want verifying", issue.Phase)
	}
	now := time.Now().UTC()
	proof := record.CloseTaskHead{Task: "t", Repo: "acme/widgets", Number: 1, Head: proved, DefaultBranch: "main"}
	mainTip := rig.github.Head(t, "main")
	// moveMain moves main from before to after and applies the push as its webhook would.
	moveMain := func(ctx context.Context, before, after string) {
		if output, err := exec.CommandContext(ctx, "git", "--git-dir", rig.github.Dir(), "update-ref", "refs/heads/main", after, before).CombinedOutput(); err != nil {
			t.Errorf("move main to %s: %v: %s", after, err, output)
			return
		}
		if _, err := intake.ApplyFact(ctx, rig.pool, "test", "push-main-"+after, intake.BasePush{Repo: "acme/widgets", Branch: "main",
			Before: before, After: after}, rig.runner.handlers...); err != nil {
			t.Errorf("apply the push of main to %s: %v", after, err)
		}
	}
	var forward string
	if scenario.advanceDuringWrite {
		forward = rig.github.Commit(t, "main", map[string]string{"later.txt": "later work\n"}, "Advance main")
		if output, err := exec.Command("git", "--git-dir", rig.github.Dir(), "update-ref", "refs/heads/main", mainTip, forward).CombinedOutput(); err != nil {
			t.Fatalf("take the later commit off main until the write: %v: %s", err, output)
		}
	}
	if scenario.noticedUnproved {
		applyFact(t, rig.pool, "test", "unproved-close-check", intake.CloseChecksRead{Issue: issue.Key, Generation: issue.Generation,
			ReadAt: now.Add(-time.Second), Answer: &record.CheckReadAnswer{}}, rig.runner.handlers...)
		if notices := pullRequestNotices(t, rig, issue.Key); len(notices) != 1 || !strings.Contains(notices[0], "without proof") {
			t.Fatalf("architect notices naming #1 before its proof = %q, want one saying its head lacks proof", notices)
		}
	}
	applyFact(t, rig.pool, "test", "counted-close-check", intake.CloseChecksRead{Issue: issue.Key, Generation: issue.Generation,
		ReadAt: now, Answer: &record.CheckReadAnswer{TaskHeadProofs: []record.CloseTaskHeadProof{currentProof(t, rig, proof, mainTip)}}}, rig.runner.handlers...)
	held := recordOf(t, rig.pool, rig.records, issue.Key)
	var wait record.StoredWait
	if err := json.Unmarshal(held.CloseWait, &wait); err != nil {
		t.Fatal(err)
	}
	if held.Phase != "verifying" || wait.Unread != nil || wait.Unapproved != nil || wait.NextChange != nil ||
		len(wait.Checks)+len(wait.Beneath)+len(wait.OpenChildren)+len(wait.PullRequests)+len(wait.ProductionHolds())+len(wait.Defects) != 0 ||
		len(wait.UnmergedTaskHeads) != 0 || len(wait.CleaningTaskHeads) != 1 || wait.CleaningTaskHeads[0].CloseTaskHead != proof {
		t.Fatalf("before cleanup, #1's head must be the sole hold on verifying: phase = %s, wait = %s", held.Phase, held.CloseWait)
	}

	var mu sync.Mutex
	head, state, at := proved, "open", now.Truncate(time.Second)
	if scenario.pushBefore {
		head, at = advanced, now.Add(time.Second)
	}
	if scenario.closeInRowSecond {
		// #1's record was last updated in the second the cleanup closes it.
		if tag, err := rig.pool.Exec(t.Context(), `update pull_requests set head_updated_at = $1 where repo = 'acme/widgets' and number = 1`,
			at); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("set #1's recorded clock: %v, %v", tag, err)
		}
	}
	reject := scenario.rejectOnce
	var loseReopenRead bool
	var closedAt time.Time
	changeGeneration := scenario.changeGenerationOnRead
	var writes []string
	loseClose, closeDuringRead := scenario.lostClose, scenario.closeDuringRead
	var humanClose time.Time
	var refusedComments int
	var reads int
	// exchanges is each read and write of #1 and each read of its events, in the order GitHub
	// answered them. events is #1's issue events as GitHub lists them, oldest first, each with its
	// own id: a person closed and reopened #1 an hour before the cleanup, and each close and reopen
	// below adds its own, by the implement App's bot or by a person.
	var exchanges []string
	var events []siblingPullEvent
	logEvent := func(event, actor string, when time.Time) {
		events = append(events, siblingPullEvent{id: 15000000001 + int64(len(events)), event: event, actor: actor, at: when})
	}
	// A person closed and reopened #1 an hour before the cleanup, or, with lastUpdateWasReopen, at
	// #1's last update, which GitHub's clock at the cleanup places an hour, or two seconds, before it.
	if scenario.lastUpdateWasReopen {
		personClose := at
		if scenario.splitReopen {
			personClose = at.Add(-time.Second)
		}
		logEvent("closed", siblingPerson, personClose)
		logEvent("reopened", siblingPerson, at)
	} else {
		logEvent("closed", siblingPerson, at.Add(-time.Hour))
		logEvent("reopened", siblingPerson, at.Add(-time.Hour))
	}
	if scenario.personPairAfterRead {
		logEvent("closed", siblingPerson, at.Add(time.Second))
		logEvent("reopened", siblingPerson, at.Add(time.Second))
	}
	if scenario.timeline == timelineTruncated {
		// A busy pull request: a hundred mentions before the cleanup fill the first page.
		for i := range 100 {
			logEvent("mentioned", siblingPerson, at.Add(-30*time.Minute+time.Duration(i)*time.Second))
		}
	}
	maskClose := scenario.maskedClose
	var commentPosts int
	// closer is the login GitHub names as who made #1's current close (an issue's closed_by), ""
	// for none. reopenPending is Legion's reopen whose answer timed out, which GitHub applies later.
	var closer string
	var reopenTimedOut, reopenPending bool
	// refuseNextRead answers the next read of #1 with a rate-limit refusal; restored says that the
	// second push of restoreDuringCloserRead has put #1's head back on main.
	var refuseNextRead, restored bool
	refuse := func(w http.ResponseWriter, documentation string) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"Resource not accessible by integration","documentation_url":"` + documentation + `","status":"403"}`))
	}
	rig.runner.tokens = implementBotTokens{}
	rig.runner.githubAPI = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/widgets/pulls/1" || r.URL.Path == "/repos/acme/widgets/issues/1/events" || r.URL.Path == "/repos/acme/widgets/issues/1" {
			if got := r.Header.Get("Authorization"); got != "Bearer implement-app-token-for-acme" {
				t.Errorf("%s %s was authorized as %q, want the implement App's installation token", r.Method, r.URL.Path, got)
			}
		}
		if r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets/issues/1/events" {
			mu.Lock()
			defer mu.Unlock()
			exchanges = append(exchanges, "GET events")
			if scenario.timeline == timelineForbidden {
				refuse(w, "https://docs.github.com/rest/issues/events#list-issue-events")
				return
			}
			if reopenPending {
				// GitHub applies the reopen whose answer timed out; no webhook arrives.
				reopenPending = false
				state, closer = "open", ""
				logEvent("reopened", implementBotLogin, closedAt)
			}
			answerIssueEvents(w, r, events)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets/issues/1" {
			mu.Lock()
			defer mu.Unlock()
			exchanges = append(exchanges, "GET issue")
			if scenario.restoreDuringCloserRead && !restored {
				// A second push puts #1's head back on main before GitHub answers.
				restored = true
				moveMain(r.Context(), preMerge, mainTip)
			}
			if scenario.timeline == timelineForbidden {
				refuse(w, "https://docs.github.com/rest/issues/issues#get-an-issue")
				return
			}
			issueState, issueCloser := state, closer
			switch {
			case scenario.recloseDuringEvents && !slices.Contains(exchanges[:len(exchanges)-1], "GET issue"):
				// GitHub reads #1 as Legion closed it, then a person reopens #1 and closes it again
				// in the second of the close, and GitHub delivers that close's webhook before the
				// read arrives. The reopen's webhook comes later.
				logEvent("reopened", siblingPerson, closedAt)
				logEvent("closed", siblingPerson, closedAt)
				closer = siblingPerson
				if _, err := intake.ApplyFact(r.Context(), rig.pool, "test", "person-close-during-issue-read", intake.PullRequestClosed{
					Repo: "acme/widgets", Number: 1, HeadSHA: head, UpdatedAt: closedAt, ClosedAt: closedAt,
				}, rig.runner.handlers...); err != nil {
					t.Errorf("apply the person's close during the issue read: %v", err)
				}
			case scenario.reopenBeforeEvents && state == "closed":
				// A person reopens #1 after the read that found it closed; no webhook arrives.
				state, closer = "open", ""
				logEvent("reopened", siblingPerson, closedAt)
				issueState, issueCloser = state, closer
			case reopenPending:
				// GitHub applies the reopen whose answer timed out; no webhook arrives.
				reopenPending = false
				state, closer = "open", ""
				logEvent("reopened", implementBotLogin, closedAt)
				issueState, issueCloser = state, closer
			}
			var closedAtField any
			if issueState == "closed" {
				closedAtField = closedAt
			}
			closedBy := githubUser(issueCloser)
			if scenario.closerLookalike && issueCloser == implementBotLogin {
				// Another account whose login reads as the bot's, as a renamed or spoofed display would.
				closedBy = map[string]any{"login": implementBotLogin, "id": 100000002, "node_id": "U_kgDOBfXk4g", "type": "User", "site_admin": false}
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 1, "state": issueState, "updated_at": at, "closed_at": closedAtField,
				"closed_by": closedBy, "pull_request": map[string]any{"url": "https://api.github.com/repos/acme/widgets/pulls/1"}})
			return
		}
		if r.URL.Path != "/repos/acme/widgets/pulls/1" {
			if scenario.closeOnComment && r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widgets/issues/1/comments" {
				mu.Lock()
				commentPosts++
				first := commentPosts == 1
				late := intake.PullRequestClosed{Repo: "acme/widgets", Number: 1, HeadSHA: head, UpdatedAt: closedAt, ClosedAt: closedAt}
				mu.Unlock()
				if first {
					// GitHub delivers the webhook of the close while the comment is in flight.
					if _, err := intake.ApplyFact(r.Context(), rig.pool, "test", "provisional-close", late, rig.runner.handlers...); err != nil {
						t.Errorf("apply the close webhook during the comment: %v", err)
					}
				}
				if scenario.commentRefused {
					http.Error(w, "pull request comment not found", http.StatusNotFound)
					return
				}
			}
			if scenario.commentMissing && r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widgets/issues/1/comments" {
				mu.Lock()
				refusedComments++
				mu.Unlock()
				http.Error(w, "pull request comment not found", http.StatusNotFound)
				return
			}
			if scenario.reopenOnComment && r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widgets/issues/1/comments" {
				mu.Lock()
				state, closer = "open", ""
				logEvent("reopened", siblingPerson, closedAt)
				reopened := intake.PullRequestOpened{Repo: "acme/widgets", Number: 1, Branch: branch, Base: "main",
					HeadSHA: head, UpdatedAt: closedAt, Reopened: true}
				mu.Unlock()
				if _, err := intake.ApplyFact(r.Context(), rig.pool, "test", "same-second-reopen", reopened, rig.runner.handlers...); err != nil {
					t.Errorf("apply the same-second reopen before answering the comment: %v", err)
				}
			}
			if !closing.comment(w, r) && !rig.github.Handler(w, r) {
				githubtest.Unexpected(t, w, r)
			}
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodGet {
			reads++
			exchanges = append(exchanges, "GET pull")
			if refuseNextRead {
				refuseNextRead = false
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.Header().Set("Retry-After", "1")
				http.Error(w, "API rate limit exceeded for installation", http.StatusForbidden)
				return
			}
		}
		if state == "missing" {
			http.Error(w, "pull request not found", http.StatusNotFound)
			return
		}
		if r.Method == http.MethodGet && loseReopenRead {
			loseReopenRead = false
			http.Error(w, "the reopen succeeded but its read failed", http.StatusServiceUnavailable)
			return
		}
		if r.Method == http.MethodGet && changeGeneration {
			changeGeneration = false
			tag, err := rig.pool.Exec(r.Context(), `update issues set generation = generation + 1 where key = $1 and generation = $2`,
				issue.Key, int64(issue.Generation))
			if err != nil || tag.RowsAffected() != 1 {
				t.Errorf("change generation during the live pull request read: %v, %v", tag, err)
			}
		}
		replyState := state
		replyAt := at
		if r.Method == http.MethodGet && closeDuringRead && slices.Equal(writes, []string{"closed", "open"}) {
			closeDuringRead = false
			humanClose = at.Add(time.Second)
			state, at, closedAt, closer = "closed", humanClose, humanClose, siblingPerson
			logEvent("closed", siblingPerson, humanClose)
			if _, err := intake.ApplyFact(r.Context(), rig.pool, "test", "close-during-final-read", intake.PullRequestClosed{
				Repo: "acme/widgets", Number: 1, HeadSHA: head, UpdatedAt: humanClose, ClosedAt: humanClose,
			}, rig.runner.handlers...); err != nil {
				t.Errorf("apply the human close during the final read: %v", err)
			}
		}
		if r.Method == http.MethodPatch {
			var body struct{ State string }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
				http.Error(w, "invalid state change", http.StatusBadRequest)
				return
			}
			exchanges = append(exchanges, "PATCH "+body.State)
			if scenario.patchMissing {
				state = "missing"
				writes = append(writes, state)
				http.Error(w, "pull request not found", http.StatusNotFound)
				return
			}
			if scenario.patchRefused {
				// The write route answers 404 while #1 stays open and readable.
				http.Error(w, "Not Found", http.StatusNotFound)
				return
			}
			if maskClose {
				// GitHub makes the close, a person reopens #1 in the same second, and the gateway
				// loses GitHub's answer. GitHub delivers both webhooks after the cleanup. The events
				// carry GitHub's clock at the write, not #1's older clock that the reads still show.
				maskClose = false
				writes = append(writes, "closed")
				now := time.Now().UTC().Truncate(time.Second)
				if scenario.maskedInLastSecond {
					now = at
				}
				logEvent("closed", implementBotLogin, now)
				logEvent("reopened", siblingPerson, now)
				http.Error(w, "the gateway lost GitHub's answer to the close", http.StatusBadGateway)
				return
			}
			if scenario.reopenTimesOut && body.State == "open" && !reopenTimedOut {
				reopenTimedOut, reopenPending = true, true
				http.Error(w, "the gateway timed out waiting for GitHub", http.StatusGatewayTimeout)
				return
			}
			if reject {
				reject = false
				if scenario.closeDuringRefusedWrite {
					// A person closes #1 while the refused write is in flight. Its webhook arrives
					// before the refusal, and the next read is refused too.
					at = at.Add(time.Second)
					state, closedAt, closer = "closed", at, siblingPerson
					logEvent("closed", siblingPerson, at)
					if _, err := intake.ApplyFact(r.Context(), rig.pool, "test", "person-close-during-refused-write", intake.PullRequestClosed{
						Repo: "acme/widgets", Number: 1, HeadSHA: head, UpdatedAt: at, ClosedAt: at,
					}, rig.runner.handlers...); err != nil {
						t.Errorf("apply the person's close during the refused write: %v", err)
					}
					refuseNextRead = true
				}
				if scenario.reopenDuringRefusedWrite {
					// A person closes and reopens #1 in the second its record holds while the refused
					// write is in flight. Only the reopen's webhook arrives before the refusal.
					logEvent("closed", siblingPerson, at)
					logEvent("reopened", siblingPerson, at)
					if _, err := intake.ApplyFact(r.Context(), rig.pool, "test", "person-reopen-during-refused-write", intake.PullRequestOpened{
						Repo: "acme/widgets", Number: 1, Branch: branch, Base: "main", HeadSHA: head, UpdatedAt: at, Reopened: true,
					}, rig.runner.handlers...); err != nil {
						t.Errorf("apply the person's reopen during the refused write: %v", err)
					}
				}
				status := http.StatusUnprocessableEntity
				if scenario.serverError {
					status = http.StatusServiceUnavailable
				} else if scenario.rateLimited {
					status = http.StatusForbidden
					w.Header().Set("X-RateLimit-Remaining", "0")
					w.Header().Set("Retry-After", "1")
				}
				http.Error(w, "request failed before any write", status)
				return
			}
			state = body.State
			replyState = state
			writes = append(writes, state)
			if state == "closed" {
				if !scenario.closeInRowSecond {
					at = at.Add(time.Second)
				}
				closedAt = at
				if scenario.rewindDuringWrite {
					moveMain(r.Context(), mainTip, preMerge)
				}
				if scenario.advanceDuringWrite {
					moveMain(r.Context(), mainTip, forward)
				}
				if scenario.pushDuring {
					head = advanced
				}
				if scenario.reopenedBeforeClose {
					// A person closed and reopened #1 in this second, before the close.
					logEvent("closed", siblingPerson, at)
					logEvent("reopened", siblingPerson, at)
				}
				switch scenario.timeline {
				case timelineWithoutClose:
				default:
					logEvent("closed", implementBotLogin, at)
					closer = implementBotLogin
				}
				if scenario.recloseBeforeRead || scenario.laggingEvents {
					// A person reopens #1 and closes it again in the second of the close. GitHub
					// delivers both webhooks after the cleanup, and with laggingEvents its events
					// list does not show them yet.
					if !scenario.laggingEvents {
						logEvent("reopened", siblingPerson, at)
						logEvent("closed", siblingPerson, at)
					}
					closer = siblingPerson
				}
				if !scenario.closeOnComment {
					if _, err := intake.ApplyFact(r.Context(), rig.pool, "test", "provisional-close", intake.PullRequestClosed{
						Repo: "acme/widgets", Number: 1, HeadSHA: head, UpdatedAt: at, ClosedAt: at,
					}, rig.runner.handlers...); err != nil {
						t.Errorf("apply the provisional webhook: %v", err)
					}
					if after, err := rig.runner.recordedIssue(r.Context(), issue.Key); err != nil || after == nil || after.Phase != "verifying" {
						t.Errorf("issue after the provisional webhook = %+v, %v, want verifying before settlement", after, err)
					}
				}
				replyAt = at
				if scenario.reopenBeforeRead {
					state, closer = "open", ""
					logEvent("reopened", siblingPerson, closedAt)
					if _, err := intake.ApplyFact(r.Context(), rig.pool, "test", "reopen-before-post-close-read", intake.PullRequestOpened{
						Repo: "acme/widgets", Number: 1, Branch: branch, Base: "main", HeadSHA: head,
						UpdatedAt: closedAt, Reopened: true,
					}, rig.runner.handlers...); err != nil {
						t.Errorf("apply the same-second reopen before the next read: %v", err)
					}
				}
				if loseClose {
					loseClose = false
					loseReopenRead = true
					http.Error(w, "the gateway lost GitHub's response after the close", http.StatusBadGateway)
					return
				}
			}
			if body.State == "open" {
				logEvent("reopened", implementBotLogin, at)
				closer = ""
			}
			if state == "open" && scenario.recloseDuringRecovery {
				loseReopenRead = true
			}
		}
		repository := map[string]string{"full_name": "acme/widgets"}
		if scenario.lastUpdateWasReopen || scenario.maskedInLastSecond {
			lead := time.Hour
			if scenario.recentReopen || scenario.maskedInLastSecond {
				lead = 2 * time.Second
			}
			w.Header().Set("Date", at.Add(lead).UTC().Format(http.TimeFormat))
		}
		var closed *time.Time
		if replyState == "closed" {
			closed = &closedAt
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"number": 1, "state": replyState, "merged": false,
			"head": map[string]any{"sha": head, "ref": branch, "repo": repository},
			"base": map[string]any{"ref": "main", "repo": repository}, "updated_at": replyAt, "closed_at": closed})
	}})
	var id int64
	if err := rig.pool.QueryRow(t.Context(), `select id from outbox where kind = $1`, string(record.OutboxKindTaskPullRequestsClose)).Scan(&id); err != nil {
		t.Fatal(err)
	}
	runErr := rig.execute(id)
	if scenario.maskedClose {
		// Drive each retry the executor schedules: none may send the close again.
		for retries := 0; runErr != nil && retries < 2; retries++ {
			var due time.Time
			if err := rig.pool.QueryRow(t.Context(), `select next_at from outbox where id = $1`, id).Scan(&due); err != nil {
				t.Fatalf("read the queued reconciliation: %v", err)
			}
			runErr = rig.executeAt(id, due.Add(time.Second))
		}
		mu.Lock()
		gotWrites, gotState, gotExchanges, masked := slices.Clone(writes), state, slices.Clone(exchanges), at
		mu.Unlock()
		if gotState != "open" || !slices.Equal(gotWrites, []string{"closed"}) || len(closing.calls()) != 0 {
			t.Fatalf("a 5xx hid a close that a person reopened in the same second: GitHub has state %q, writes %q and comments %q; "+
				"want the person's reopen to stand after the one close", gotState, gotWrites, closing.calls())
		}
		if eventsRead := slices.Index(gotExchanges, "GET events"); eventsRead != 3 || slices.Contains(gotExchanges[eventsRead+1:], "GET events") {
			t.Fatalf("GitHub's exchanges = %q, want one read of #1's events, after the read that followed the 5xx", gotExchanges)
		}
		// GitHub delivers the close and the person's reopen after the cleanup.
		if scenario.finalCloseFirst {
			// The person's final close in the same second arrives with Legion's close, and the read
			// they ask for settles #1 closed before the earlier reopen arrives.
			mu.Lock()
			state, closedAt, closer = "closed", masked, siblingPerson
			logEvent("closed", siblingPerson, masked)
			mu.Unlock()
			applyFact(t, rig.pool, "test", "late-masked-close", intake.PullRequestClosed{Repo: "acme/widgets", Number: 1,
				HeadSHA: proved, UpdatedAt: masked, ClosedAt: masked}, rig.runner.handlers...)
			applyFact(t, rig.pool, "test", "late-same-second-final-close", intake.PullRequestClosed{Repo: "acme/widgets", Number: 1,
				HeadSHA: proved, UpdatedAt: masked, ClosedAt: masked}, rig.runner.handlers...)
			executeQueuedSiblingReads(t, rig, id)
			assertSiblingPullHead(t, rig, proved, record.PullRequestClosed)
			applyFact(t, rig.pool, "test", "late-earlier-reopen", intake.PullRequestOpened{Repo: "acme/widgets", Number: 1, Branch: branch,
				Base: "main", HeadSHA: proved, UpdatedAt: masked, Reopened: true}, rig.runner.handlers...)
			executeQueuedSiblingReads(t, rig, id)
			mu.Lock()
			finalWrites := slices.Clone(writes)
			mu.Unlock()
			if !slices.Equal(finalWrites, []string{"closed"}) {
				t.Fatalf("GitHub received writes %q after the tied webhooks, want only the masked close", finalWrites)
			}
			assertSiblingPullHead(t, rig, proved, record.PullRequestClosed)
			return
		}
		applyFact(t, rig.pool, "test", "late-masked-close", intake.PullRequestClosed{Repo: "acme/widgets", Number: 1,
			HeadSHA: proved, UpdatedAt: masked, ClosedAt: masked}, rig.runner.handlers...)
		applyFact(t, rig.pool, "test", "late-same-second-reopen", intake.PullRequestOpened{Repo: "acme/widgets", Number: 1, Branch: branch,
			Base: "main", HeadSHA: proved, UpdatedAt: masked, Reopened: true}, rig.runner.handlers...)
		if scenario.finalCloseSameSecond {
			// A person closes #1 again in the same second, and GitHub delivers that close last. No
			// clock orders the three, so only GitHub's state says which came last.
			mu.Lock()
			state, closedAt, closer = "closed", masked, siblingPerson
			logEvent("closed", siblingPerson, masked)
			mu.Unlock()
			applyFact(t, rig.pool, "test", "late-same-second-final-close", intake.PullRequestClosed{Repo: "acme/widgets", Number: 1,
				HeadSHA: proved, UpdatedAt: masked, ClosedAt: masked}, rig.runner.handlers...)
			executeQueuedSiblingReads(t, rig, id)
			mu.Lock()
			finalWrites := slices.Clone(writes)
			mu.Unlock()
			if !slices.Equal(finalWrites, []string{"closed"}) {
				t.Fatalf("GitHub received writes %q after the tied closes, want only the masked close", finalWrites)
			}
			assertSiblingPullHead(t, rig, proved, record.PullRequestClosed)
			return
		}
		assertSiblingPullHead(t, rig, proved, record.PullRequestOpen)
		applyFact(t, rig.pool, "test", "repeat-proof-after-masked-close", intake.CloseChecksRead{Issue: issue.Key, Generation: issue.Generation,
			ReadAt: now.Add(time.Minute), Answer: &record.CheckReadAnswer{TaskHeadProofs: []record.CloseTaskHeadProof{currentProof(t, rig, proof, mainTip)}}}, rig.runner.handlers...)
		if got := recordOf(t, rig.pool, rig.records, issue.Key); got.Phase != "verifying" {
			t.Fatalf("after a close a person reopened in the same second, issue = %s, want verifying", got.Phase)
		}
		wantNotices := 1
		if scenario.noticedUnproved {
			wantNotices = 2
		}
		if notices := pullRequestNotices(t, rig, issue.Key); len(notices) != wantNotices || !strings.Contains(notices[len(notices)-1], proved) ||
			!strings.Contains(notices[len(notices)-1], "could not confirm") {
			t.Fatalf("architect notices naming #1 = %q, want the last of %d to say that Legion could not confirm its close at %s",
				notices, wantNotices, proved)
		}
		return
	}
	if scenario.recloseDuringEvents || scenario.reopenBeforeEvents || scenario.reopenTimesOut {
		// Drive each retry the executor schedules after the issue read found #1 changed.
		for retries := 0; runErr != nil && retries < 3; retries++ {
			var due time.Time
			if err := rig.pool.QueryRow(t.Context(), `select next_at from outbox where id = $1`, id).Scan(&due); err != nil {
				t.Fatalf("read the queued reconciliation: %v", err)
			}
			runErr = rig.executeAt(id, due.Add(time.Second))
		}
		if runErr != nil {
			t.Fatalf("settle #1 after the issue read: %v", runErr)
		}
		mu.Lock()
		gotWrites, gotState, gotExchanges := slices.Clone(writes), state, slices.Clone(exchanges)
		mu.Unlock()
		wantReopens := 0
		if scenario.reopenTimesOut {
			wantReopens = 1
		}
		reopens := 0
		for _, exchange := range gotExchanges {
			if exchange == "PATCH open" {
				reopens++
			}
		}
		if !slices.Equal(gotWrites, []string{"closed"}) || reopens != wantReopens || len(closing.calls()) != 0 {
			t.Fatalf("GitHub received writes %q, exchanges %q and comments %q; want the one close and %d reopen attempts",
				gotWrites, gotExchanges, closing.calls(), wantReopens)
		}
		if scenario.recloseDuringEvents {
			if gotState != "closed" {
				t.Fatalf("GitHub holds #1 %s, want the person's close to stand", gotState)
			}
			assertSiblingPullHead(t, rig, advanced, record.PullRequestClosed)
			return
		}
		if gotState != "open" {
			t.Fatalf("GitHub holds #1 %s, want the reopen to stand", gotState)
		}
		assertSiblingPullHead(t, rig, advanced, record.PullRequestOpen)
		if got := recordOf(t, rig.pool, rig.records, issue.Key); got.Phase != "verifying" {
			t.Fatalf("after a person reopened #1 at an unproved head, issue = %s, want verifying", got.Phase)
		}
		if notices := pullRequestNotices(t, rig, issue.Key); len(notices) != 1 || !strings.Contains(notices[0], advanced) {
			t.Fatalf("architect notices naming #1 = %q, want one naming the pushed head %s", notices, advanced)
		}
		return
	}
	if scenario.recloseBeforeRead || scenario.laggingEvents || scenario.closerLookalike || (scenario.pushDuring && scenario.timeline != timelineShown) {
		mu.Lock()
		gotWrites, gotState, gotExchanges, firstClose := slices.Clone(writes), state, slices.Clone(exchanges), closedAt
		mu.Unlock()
		if gotState != "closed" || !slices.Equal(gotWrites, []string{"closed"}) || len(closing.calls()) != 0 {
			t.Fatalf("a close at the pushed head that GitHub does not name as Legion's must stand: GitHub has state %q, writes %q "+
				"and comments %q; want the one close and no reopen", gotState, gotWrites, closing.calls())
		}
		if issueRead := slices.Index(gotExchanges, "GET issue"); issueRead != 3 || slices.Contains(gotExchanges[issueRead+1:], "GET issue") {
			t.Fatalf("GitHub's exchanges = %q, want one read of #1 as an issue, after the read that found the close", gotExchanges)
		}
		applyFact(t, rig.pool, "test", "repeat-close-check", intake.CloseChecksRead{Issue: issue.Key, Generation: issue.Generation,
			ReadAt: now.Add(time.Minute), Answer: &record.CheckReadAnswer{}}, rig.runner.handlers...)
		if got := recordOf(t, rig.pool, rig.records, issue.Key); got.Phase != "verifying" {
			t.Fatalf("a close GitHub does not name as Legion's at the pushed head left the issue at %s, want verifying", got.Phase)
		}
		if notices := pullRequestNotices(t, rig, issue.Key); len(notices) != 1 || !strings.Contains(notices[0], advanced) {
			t.Fatalf("architect notices naming #1 = %q, want one naming the pushed head %s", notices, advanced)
		}
		if scenario.recloseBeforeRead {
			// GitHub delivers the person's reopen and close after the cleanup.
			applyFact(t, rig.pool, "test", "late-person-reopen", intake.PullRequestOpened{Repo: "acme/widgets", Number: 1, Branch: branch,
				Base: "main", HeadSHA: advanced, UpdatedAt: firstClose, Reopened: true}, rig.runner.handlers...)
			applyFact(t, rig.pool, "test", "late-person-close", intake.PullRequestClosed{Repo: "acme/widgets", Number: 1,
				HeadSHA: advanced, UpdatedAt: firstClose, ClosedAt: firstClose}, rig.runner.handlers...)
			assertSiblingPullHead(t, rig, advanced, record.PullRequestClosed)
		}
		return
	}
	if scenario.patchRefused {
		mu.Lock()
		gotState, gotExchanges := state, slices.Clone(exchanges)
		mu.Unlock()
		if got := recordOf(t, rig.pool, rig.records, issue.Key); got.Phase != "verifying" || gotState != "open" || len(closing.calls()) != 0 {
			t.Fatalf("a PATCH 404 of a pull request GitHub still reads open: phase = %s, GitHub state %q, comments %q; want verifying with #1 open",
				got.Phase, gotState, closing.calls())
		}
		assertSiblingPullHead(t, rig, proved, record.PullRequestOpen)
		if refused := slices.Index(gotExchanges, "PATCH closed"); refused < 0 || !slices.Contains(gotExchanges[refused+1:], "GET pull") {
			t.Fatalf("GitHub's exchanges = %q, want a fresh read of #1 after the refused close", gotExchanges)
		}
		return
	}
	if scenario.closeOnComment {
		if runErr == nil {
			t.Fatal("the close delivered during the comment did not send the settlement back for a fresh read")
		}
		for retries := 0; runErr != nil && retries < 2; retries++ {
			var due time.Time
			if err := rig.pool.QueryRow(t.Context(), `select next_at from outbox where id = $1`, id).Scan(&due); err != nil {
				t.Fatalf("read the queued settlement: %v", err)
			}
			runErr = rig.executeAt(id, due.Add(time.Second))
		}
		if runErr != nil {
			t.Fatalf("settle the close after its webhook during the comment: %v", runErr)
		}
		mu.Lock()
		gotWrites, gotState, posts := slices.Clone(writes), state, commentPosts
		mu.Unlock()
		if posts != 1 || !slices.Equal(gotWrites, []string{"closed"}) || gotState != "closed" {
			t.Fatalf("GitHub received %d merge comments and writes %q, and holds #1 %s; want the one close and the comment sent once",
				posts, gotWrites, gotState)
		}
		if got := recordOf(t, rig.pool, rig.records, issue.Key); got.Phase != "done" {
			t.Fatalf("issue after the settled close = %s, want done", got.Phase)
		}
		return
	}
	if scenario.personPairAfterRead {
		// Drive each retry the executor schedules: none may send the close again.
		for retries := 0; runErr != nil && retries < 2; retries++ {
			var due time.Time
			if err := rig.pool.QueryRow(t.Context(), `select next_at from outbox where id = $1`, id).Scan(&due); err != nil {
				t.Fatalf("read the queued reconciliation: %v", err)
			}
			runErr = rig.executeAt(id, due.Add(time.Second))
		}
		mu.Lock()
		gotWrites, gotState, gotExchanges := slices.Clone(writes), state, slices.Clone(exchanges)
		mu.Unlock()
		if want := []string{"GET pull", "PATCH closed", "GET pull", "GET events"}; gotState != "open" || len(gotWrites) != 0 ||
			!slices.Equal(gotExchanges, want) || len(closing.calls()) != 0 {
			t.Fatalf("after a 5xx and a person's close and reopen newer than the read, GitHub has state %q, writes %q, exchanges %q "+
				"and comments %q; want #1 left open after %q", gotState, gotWrites, gotExchanges, closing.calls(), want)
		}
		applyFact(t, rig.pool, "test", "repeat-proof-after-newer-pair", intake.CloseChecksRead{Issue: issue.Key, Generation: issue.Generation,
			ReadAt: now.Add(time.Minute), Answer: &record.CheckReadAnswer{TaskHeadProofs: []record.CloseTaskHeadProof{currentProof(t, rig, proof, mainTip)}}}, rig.runner.handlers...)
		if got := recordOf(t, rig.pool, rig.records, issue.Key); got.Phase != "verifying" {
			t.Fatalf("after a person's close and reopen newer than the read, issue = %s, want verifying", got.Phase)
		}
		if notices := pullRequestNotices(t, rig, issue.Key); len(notices) != 1 || !strings.Contains(notices[0], proved) ||
			!strings.Contains(notices[0], "could not confirm") {
			t.Fatalf("architect notices naming #1 = %q, want one saying that Legion could not confirm its close at %s", notices, proved)
		}
		return
	}
	if scenario.reopenDuringRefusedWrite {
		if runErr != nil {
			t.Fatalf("settle the refused write after the tied reopen: %v", runErr)
		}
		// main rewinds off #1's head, and then the person's older close from the same second arrives.
		moveMain(t.Context(), mainTip, preMerge)
		mu.Lock()
		tied := at
		mu.Unlock()
		applyFact(t, rig.pool, "test", "older-tied-close-after-refused-write", intake.PullRequestClosed{Repo: "acme/widgets", Number: 1,
			HeadSHA: proved, UpdatedAt: tied, ClosedAt: tied}, rig.runner.handlers...)
		executeQueuedSiblingReads(t, rig, id)
		mu.Lock()
		gotWrites, gotState := slices.Clone(writes), state
		mu.Unlock()
		if len(gotWrites) != 0 || gotState != "open" || len(closing.calls()) != 0 {
			t.Fatalf("after the refused write GitHub received writes %q and comments %q and holds #1 %s; want no write and #1 open",
				gotWrites, closing.calls(), gotState)
		}
		assertSiblingPullHead(t, rig, proved, record.PullRequestOpen)
		return
	}
	if scenario.closeDuringRefusedWrite {
		if runErr == nil {
			t.Fatal("the refused write and the refused read did not ask for a retry")
		}
		// main rewinds off #1's head before the retry, so ancestry can no longer reach #1.
		moveMain(t.Context(), mainTip, preMerge)
		var due time.Time
		if err := rig.pool.QueryRow(t.Context(), `select next_at from outbox where id = $1`, id).Scan(&due); err != nil {
			t.Fatalf("read the retried cleanup: %v", err)
		}
		if err := rig.executeAt(id, due.Add(time.Second)); err != nil {
			t.Fatalf("retry after the refused write: %v", err)
		}
		mu.Lock()
		gotWrites, gotExchanges := slices.Clone(writes), slices.Clone(exchanges)
		mu.Unlock()
		patches := 0
		for _, exchange := range gotExchanges {
			if strings.HasPrefix(exchange, "PATCH") {
				patches++
			}
		}
		if len(gotWrites) != 0 || patches != 1 || len(closing.calls()) != 0 {
			t.Fatalf("after the refused write GitHub received writes %q, exchanges %q and comments %q; want the one refused close",
				gotWrites, gotExchanges, closing.calls())
		}
		assertSiblingPullHead(t, rig, proved, record.PullRequestClosed)
		return
	}
	if scenario.rejectOnce {
		if runErr == nil {
			t.Fatal("the failed PATCH did not request a retry")
		}
		mu.Lock()
		readCount := reads
		mu.Unlock()
		if scenario.serverError && readCount < 2 {
			t.Fatalf("a PATCH 5xx was retried without reconciling the live pull request: %d reads, want the pre- and post-close reads", readCount)
		}
		if scenario.serverError {
			mu.Lock()
			firstRun := slices.Clone(exchanges)
			mu.Unlock()
			// The read after the 5xx shows the head and clock of the read before it, so only #1's events
			// tell whether GitHub made the close: they show none since the attempt, only the person's
			// close and reopen an hour before.
			if want := []string{"GET pull", "PATCH closed", "GET pull", "GET events"}; !slices.Equal(firstRun, want) {
				t.Fatalf("GitHub's exchanges before the retry = %q, want %q: a 5xx is retried only after #1's events show no close since the attempt",
					firstRun, want)
			}
		}
		var due time.Time
		var attempting bool
		if err := rig.pool.QueryRow(t.Context(), `select next_at, payload ? 'closing_head' from outbox where id = $1`, id).
			Scan(&due, &attempting); err != nil || attempting {
			t.Fatalf("retry after an unchanged open head: checkpoint = %v, read error = %v", attempting, err)
		}
		runErr = rig.executeAt(id, due.Add(time.Second))
		if scenario.serverError {
			mu.Lock()
			all := slices.Clone(exchanges)
			mu.Unlock()
			if want := []string{"GET pull", "PATCH closed", "GET pull", "GET events", "GET pull", "PATCH closed", "GET pull"}; !slices.Equal(all, want) {
				t.Fatalf("GitHub's exchanges = %q, want %q: one read of #1's events, then the retried close", all, want)
			}
		}
	}
	if scenario.lostClose || scenario.closeDuringRead {
		// Drive each scheduled retry through the real executor. A lost post-write read does
		// not entitle it to send another close. An invalidated read must get another answer.
		for retries := 0; runErr != nil && retries < 2; retries++ {
			var due time.Time
			if err := rig.pool.QueryRow(t.Context(), `select next_at from outbox where id = $1`, id).Scan(&due); err != nil {
				t.Fatalf("read the queued reconciliation: %v", err)
			}
			runErr = rig.executeAt(id, due.Add(time.Second))
		}
		if runErr != nil {
			t.Fatalf("reconcile the pull request: %v", runErr)
		}
		mu.Lock()
		gotWrites, gotState, reportedClose := slices.Clone(writes), state, humanClose
		reopenedAt := at
		mu.Unlock()
		if scenario.closeDuringRead {
			if gotState != "closed" || !slices.Equal(gotWrites, []string{"closed", "open"}) {
				t.Fatalf("the explicit close must stand without another GitHub write: state = %q, writes = %q", gotState, gotWrites)
			}
			assertSiblingPullState(t, rig, advanced, record.PullRequestClosed, reportedClose)
			if got := recordOf(t, rig.pool, rig.records, issue.Key); got.Phase != "done" {
				t.Fatalf("issue after the fresh read of the explicit close = %s, want done", got.Phase)
			}
			return
		}
		if !scenario.reopenBeforeRead {
			if gotState != "closed" || !slices.Equal(gotWrites, []string{"closed"}) || len(closing.calls()) != 1 {
				t.Fatalf("the proved close must stand without another write: state = %q, writes = %q, comments = %q", gotState, gotWrites, closing.calls())
			}
			assertSiblingPullState(t, rig, proved, record.PullRequestClosed, reopenedAt)
			if got := recordOf(t, rig.pool, rig.records, issue.Key); got.Phase != "done" {
				t.Fatalf("issue after the fresh read of the proved close = %s, want done", got.Phase)
			}
			return
		}
		if gotState != "open" || !slices.Equal(gotWrites, []string{"closed"}) || len(closing.calls()) != 0 {
			t.Fatalf("the response was lost after the close: GitHub has state %q, writes %q and comments %q; want just the first close and no comment",
				gotState, gotWrites, closing.calls())
		}
		assertSiblingPullState(t, rig, proved, record.PullRequestOpen, reopenedAt)
		applyFact(t, rig.pool, "test", "late-close-after-lost-response", intake.PullRequestClosed{Repo: "acme/widgets", Number: 1,
			HeadSHA: proved, UpdatedAt: reopenedAt, ClosedAt: reopenedAt}, rig.runner.handlers...)
		assertSiblingPullState(t, rig, proved, record.PullRequestOpen, reopenedAt)
		applyFact(t, rig.pool, "test", "repeat-proof-after-reopen", intake.CloseChecksRead{Issue: issue.Key, Generation: issue.Generation,
			ReadAt: now.Add(time.Minute), Answer: &record.CheckReadAnswer{TaskHeadProofs: []record.CloseTaskHeadProof{currentProof(t, rig, proof, mainTip)}}}, rig.runner.handlers...)
		if got := recordOf(t, rig.pool, rig.records, issue.Key); got.Phase != "verifying" {
			t.Fatalf("after the ambiguous close and explicit reopen, issue = %s, want verifying", got.Phase)
		}
		var notices int
		if err := rig.pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = 'notice'
			and payload->>'kind' = 'close-unmerged-task-head' and strpos(payload->>'reason', $2) > 0`, issue.Key, proved).
			Scan(&notices); err != nil || notices != 1 {
			t.Fatalf("architect notices for the reopened head = %d, %v, want one", notices, err)
		}
		explicitAt := reopenedAt.Add(2 * time.Minute)
		mu.Lock()
		state, at, closedAt, closer = "closed", explicitAt, explicitAt, siblingPerson
		mu.Unlock()
		applyFact(t, rig.pool, "test", "close-after-ambiguous-reopen", intake.PullRequestClosed{Repo: "acme/widgets", Number: 1,
			HeadSHA: proved, UpdatedAt: explicitAt, ClosedAt: explicitAt}, rig.runner.handlers...)
		// The tied late close asked for a read of #1, which records what GitHub shows.
		executeQueuedSiblingReads(t, rig, id)
		assertSiblingPullState(t, rig, proved, record.PullRequestClosed, explicitAt)
		if got := recordOf(t, rig.pool, rig.records, issue.Key); got.Phase != "done" {
			t.Fatalf("issue after the later explicit close = %s, want done", got.Phase)
		}
		return
	}
	if scenario.recloseDuringRecovery || scenario.reopenOnComment {
		if runErr == nil {
			t.Fatal("the incomplete attempt must retry without retiring its checkpoint")
		}
		var due time.Time
		var raw []byte
		if err := rig.pool.QueryRow(t.Context(), `select next_at, payload from outbox where id = $1`, id).
			Scan(&due, &raw); err != nil {
			t.Fatalf("read the pending cleanup: %v", err)
		}
		var pending record.TaskPullRequestsClose
		if err := json.Unmarshal(raw, &pending); err != nil || pending.ClosingHead == nil {
			t.Fatalf("cleanup checkpoint was lost: %s, %v", raw, err)
		}
		if after := recordOf(t, rig.pool, rig.records, issue.Key); after.Phase != "verifying" {
			t.Fatalf("the incomplete cleanup moved the issue to %s", after.Phase)
		}
		mu.Lock()
		firstClose := closedAt
		mu.Unlock()
		if scenario.recloseDuringRecovery {
			if pending.ClosedAt == nil || !pending.ClosedAt.Equal(firstClose) || pending.ClosedHead != advanced {
				t.Fatalf("durable compensation target = %s, want the changed head at the first close", raw)
			}
			secondClose := firstClose.Add(time.Second)
			mu.Lock()
			state, at, closedAt, closer = "closed", secondClose, secondClose, siblingPerson
			logEvent("closed", siblingPerson, secondClose)
			mu.Unlock()
			applyFact(t, rig.pool, "test", "explicit-second-close", intake.PullRequestClosed{Repo: "acme/widgets", Number: 1,
				HeadSHA: advanced, UpdatedAt: secondClose, ClosedAt: secondClose}, rig.runner.handlers...)
		} else {
			wantErr := "recorded lifecycle"
			if scenario.closeInRowSecond {
				wantErr = "arrived during sibling cleanup"
			}
			if !pending.ConfirmedClosed || !strings.Contains(runErr.Error(), wantErr) {
				t.Fatalf("same-second reopen did not reject the stale settlement: checkpoint = %s, error = %v", raw, runErr)
			}
			assertSiblingPullState(t, rig, proved, record.PullRequestOpen, firstClose)
		}
		if err := rig.executeAt(id, due.Add(time.Second)); err != nil {
			t.Fatalf("retry after the race: %v", err)
		}
		mu.Lock()
		gotWrites, gotState := slices.Clone(writes), state
		mu.Unlock()
		if scenario.recloseDuringRecovery {
			if !slices.Equal(gotWrites, []string{"closed", "open"}) || gotState != "closed" {
				t.Fatalf("the later explicit close must stay closed: writes = %q, state = %s", gotWrites, gotState)
			}
			assertSiblingPullState(t, rig, advanced, record.PullRequestClosed, firstClose.Add(time.Second))
			key := fmt.Sprintf("acme/widgets#1/%q/%s", advanced, firstClose.UTC().Format(time.RFC3339Nano))
			var marked bool
			if err := rig.pool.QueryRow(t.Context(), `select exists (select from processed_events
				where source = 'compensated-sibling-pr-close' and event_id = $1)`, key).Scan(&marked); err != nil || !marked {
				t.Fatalf("the first provisional close lost its compensation mark: %t, %v", marked, err)
			}
		} else {
			if !slices.Equal(gotWrites, []string{"closed"}) || gotState != "open" {
				t.Fatalf("the explicit reopen must stay open without another close write: writes = %q, state = %s", gotWrites, gotState)
			}
			assertSiblingPullState(t, rig, proved, record.PullRequestOpen, firstClose)
		}
		return
	}
	if scenario.restoreDuringCloserRead {
		for retries := 0; runErr != nil && retries < 2; retries++ {
			var due time.Time
			if err := rig.pool.QueryRow(t.Context(), `select next_at from outbox where id = $1`, id).Scan(&due); err != nil {
				t.Fatalf("read the retried cleanup: %v", err)
			}
			runErr = rig.executeAt(id, due.Add(time.Second))
		}
		if runErr != nil {
			t.Fatalf("settle the close after main moved twice: %v", runErr)
		}
		mu.Lock()
		gotWrites, gotState := slices.Clone(writes), state
		mu.Unlock()
		if !slices.Equal(gotWrites, []string{"closed"}) || gotState != "closed" || len(closing.calls()) != 1 {
			t.Fatalf("main took #1's head back before the closer read answered: GitHub received writes %q and comments %q and holds #1 %s; "+
				"want the one close, its comment, and #1 closed", gotWrites, closing.calls(), gotState)
		}
		assertSiblingPullHead(t, rig, proved, record.PullRequestClosed)
		return
	}
	if runErr != nil {
		t.Fatalf("execute the guarded sibling cleanup: %v", runErr)
	}
	mu.Lock()
	gotWrites, gotState := slices.Clone(writes), state
	firstClose := closedAt
	gotRefusals := refusedComments
	mu.Unlock()
	if scenario.rewindDuringWrite || scenario.advanceDuringWrite {
		want, wantState, wantComments, wantRecord := []string{"closed", "open"}, "open", 0, record.PullRequestOpen
		if scenario.advanceDuringWrite {
			want, wantState, wantComments, wantRecord = []string{"closed"}, "closed", 1, record.PullRequestClosed
		}
		if !slices.Equal(gotWrites, want) || gotState != wantState || len(closing.calls()) != wantComments {
			t.Fatalf("a push of main during the close: GitHub received writes %q and comments %q and holds #1 %s; want writes %q, %d comments and %s",
				gotWrites, closing.calls(), gotState, want, wantComments, wantState)
		}
		assertSiblingPullHead(t, rig, proved, wantRecord)
		if scenario.closeAfterCompensation || scenario.oldCloseAfterCompensation {
			want := record.PullRequestOpen
			mu.Lock()
			if scenario.closeAfterCompensation {
				// A person closes #1 again in the second of Legion's close and its compensation.
				state, closer, want = "closed", siblingPerson, record.PullRequestClosed
				logEvent("closed", siblingPerson, firstClose)
			}
			mu.Unlock()
			applyFact(t, rig.pool, "test", "tied-close-after-compensation", intake.PullRequestClosed{Repo: "acme/widgets", Number: 1,
				HeadSHA: proved, UpdatedAt: firstClose, ClosedAt: firstClose}, rig.runner.handlers...)
			older := firstClose.Add(-time.Second)
			applyFact(t, rig.pool, "test", "older-close-after-compensation", intake.PullRequestClosed{Repo: "acme/widgets", Number: 1,
				HeadSHA: proved, UpdatedAt: older, ClosedAt: older}, rig.runner.handlers...)
			executeQueuedSiblingReads(t, rig, id)
			mu.Lock()
			finalWrites := slices.Clone(writes)
			mu.Unlock()
			if !slices.Equal(finalWrites, []string{"closed", "open"}) {
				t.Fatalf("GitHub received writes %q after the webhooks that followed the compensation, want only the close and its undo", finalWrites)
			}
			assertSiblingPullHead(t, rig, proved, want)
		}
		return
	}
	if scenario.changeGenerationOnRead {
		after := recordOf(t, rig.pool, rig.records, issue.Key)
		if after.Generation != issue.Generation+1 || gotState != "open" || len(gotWrites) != 0 || len(closing.calls()) != 0 {
			t.Fatalf("the old generation performed GitHub writes after the live read: generation = %d, state = %q, writes = %q, comments = %q",
				after.Generation, gotState, gotWrites, closing.calls())
		}
		return
	}
	if scenario.patchMissing {
		if got := recordOf(t, rig.pool, rig.records, issue.Key); got.Phase != "done" ||
			!slices.Equal(gotWrites, []string{"missing"}) || gotState != "missing" || len(closing.calls()) != 0 {
			t.Fatalf("PATCH 404: phase = %s, GitHub state writes = %q, state = %q, comments = %q",
				got.Phase, gotWrites, gotState, closing.calls())
		}
		if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			pr, err := rig.records.PullRequestRowByNumber(ctx, tx, "acme/widgets", 1)
			if err == nil && pr != nil {
				t.Errorf("GitHub reported #1 absent, but its record is still %+v", pr)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return
	}
	if !scenario.pushDuring && !scenario.pushBefore {
		if got := recordOf(t, rig.pool, rig.records, issue.Key); got.Phase != "done" ||
			!slices.Equal(gotWrites, []string{"closed"}) || gotState != "closed" {
			t.Fatalf("unchanged proved head: phase = %s, GitHub state writes = %q, final state = %q, want done and one close",
				got.Phase, gotWrites, gotState)
		}
		if scenario.commentMissing && gotRefusals != 1 {
			t.Fatalf("GitHub refused %d comments, want one refusal before the completed close", gotRefusals)
		}
		return
	}
	var wantWrites []string
	if scenario.reopenBeforeRead {
		wantWrites = []string{"closed"}
	} else if scenario.pushDuring {
		wantWrites = []string{"closed", "open"}
	}
	if gotState != "open" || !slices.Equal(gotWrites, wantWrites) || len(closing.calls()) != 0 {
		t.Fatalf("an unproved head must stay open without a merge comment: writes = %q, state = %q, comments = %q",
			gotWrites, gotState, closing.calls())
	}
	if scenario.pushDuring && !scenario.reopenBeforeRead {
		mu.Lock()
		got := slices.Clone(exchanges)
		mu.Unlock()
		// The close GitHub answers names the clock the cleanup recorded, which a person's close in the
		// same second names too: only #1's closed_by, read with its state, names the close as the
		// implement App's own.
		if want := []string{"GET pull", "PATCH closed", "GET pull", "GET issue", "PATCH open", "GET pull"}; !slices.Equal(got, want) {
			t.Fatalf("GitHub's exchanges = %q, want %q: Legion reopens a close at a pushed head only after #1's issue read names the close as its own",
				got, want)
		}
	}
	if scenario.pushDuring {
		applyFact(t, rig.pool, "test", "late-close-webhook", intake.PullRequestClosed{Repo: "acme/widgets", Number: 1,
			HeadSHA: advanced, UpdatedAt: firstClose, ClosedAt: firstClose}, rig.runner.handlers...)
	}
	if got := recordOf(t, rig.pool, rig.records, issue.Key); got.Phase != "verifying" {
		t.Fatalf("issue stands at %s, want verifying", got.Phase)
	}
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		pr, err := rig.records.PullRequestRowByNumber(ctx, tx, "acme/widgets", 1)
		if err == nil && (pr == nil || pr.HeadSHA != advanced || pr.State != record.PullRequestOpen) {
			t.Errorf("recorded pull request = %+v, want open at %s", pr, advanced)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	applyFact(t, rig.pool, "test", "repeat-close-check", intake.CloseChecksRead{Issue: issue.Key, Generation: issue.Generation,
		ReadAt: now.Add(time.Minute), Answer: &record.CheckReadAnswer{}}, rig.runner.handlers...)
	var notices int
	if err := rig.pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = 'notice'
		and payload->>'kind' = 'close-unmerged-task-head' and strpos(payload->>'reason', $2) > 0`, issue.Key, advanced).Scan(&notices); err != nil || notices != 1 {
		t.Fatalf("architect notices on the advanced head = %d, %v, want exactly one", notices, err)
	}
	if scenario.reopenBeforeRead {
		// The suppression key names the bot's close response, not all closes of that head.
		later := firstClose.Add(2 * time.Minute)
		applyFact(t, rig.pool, "test", "later-human-close", intake.PullRequestClosed{Repo: "acme/widgets", Number: 1,
			HeadSHA: advanced, UpdatedAt: later, ClosedAt: later}, rig.runner.handlers...)
		assertSiblingPullState(t, rig, advanced, record.PullRequestClosed, later)
	}
}

func TestSiblingSettlementFromAnExpiredLeaseCannotConsumeTheCurrentLease(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, plannedTask{id: "t"}, plannedTask{id: "m", needs: []string{"t"}})
	rig.pullRequestsOnGitHub(t, &closingGitHub{}, rig.branch(t, "t"), rig.branch(t, "m"))
	rig.merge(t, 2)
	var id int64
	if err := rig.pool.QueryRow(t.Context(), `select id from outbox where kind = 'task_pull_requests_close'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	claim := func(now time.Time) record.OutboxRow {
		t.Helper()
		var row record.OutboxRow
		if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			claimed, ok, err := rig.records.ClaimRow(ctx, tx, id, now, rowLease)
			if err == nil && !ok {
				return fmt.Errorf("could not claim sibling cleanup row %d", id)
			}
			row = claimed
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return row
	}
	now := time.Now()
	stale, current := claim(now), claim(now.Add(rowLease+time.Second))
	if stale.LeaseToken == current.LeaseToken || stale.Attempts != current.Attempts {
		t.Fatalf("reclaim must change the lease without incrementing attempts: stale = %+v, current = %+v", stale, current)
	}
	pending := func() record.TaskPullRequestsClose {
		t.Helper()
		var raw []byte
		if err := rig.pool.QueryRow(t.Context(), `select payload from outbox where id = $1`, id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var row record.TaskPullRequestsClose
		if err := json.Unmarshal(raw, &row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	// Main does not contain the sibling head, so both executors reach ApplyFact to retire the
	// candidate without making a GitHub write. Let the expired executor reach it first.
	if err := rig.runner.execute(t.Context(), stale); err != nil {
		t.Fatal(err)
	}
	if row := pending(); row.SiblingDone || len(row.SiblingHeads) != 1 {
		t.Fatalf("stale lease changed the cleanup: %+v", row)
	}
	if err := rig.runner.execute(t.Context(), current); err != nil {
		t.Fatal(err)
	}
	if row := pending(); !row.SiblingDone || len(row.SiblingHeads) != 0 {
		t.Fatalf("the current lease's settlement was suppressed: %+v", row)
	}
}

func assertSiblingPullState(t *testing.T, rig *taskBranchRig, head string, state record.PullRequestState, at time.Time) {
	t.Helper()
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		pr, err := rig.records.PullRequestRowByNumber(ctx, tx, "acme/widgets", 1)
		if err == nil && (pr == nil || pr.HeadSHA != head || pr.State != state || !pr.HeadUpdatedAt.Equal(at)) {
			t.Errorf("recorded pull request = %+v, want %s at head %s and clock %s", pr, state, head, at)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// currentProof is a read's proof that head is on its default branch at tip, bound to the
// branch's current revision, as the close read makes one.
func currentProof(t *testing.T, rig *taskBranchRig, head record.CloseTaskHead, tip string) record.CloseTaskHeadProof {
	t.Helper()
	ref := record.CloseDefaultRef{Repo: head.Repo, Branch: head.DefaultBranch, Tip: tip}
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		ref.Revision, err = record.DefaultRefRevision(ctx, tx, ref.Repo, ref.Branch)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return record.CloseTaskHeadProof{Head: head, Ref: ref}
}

// assertSiblingPullHead fails t unless the record holds #1 in state at head, at whatever clock.
func assertSiblingPullHead(t *testing.T, rig *taskBranchRig, head string, state record.PullRequestState) {
	t.Helper()
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		pr, err := rig.records.PullRequestRowByNumber(ctx, tx, "acme/widgets", 1)
		if err == nil && (pr == nil || pr.HeadSHA != head || pr.State != state) {
			t.Errorf("recorded pull request = %+v, want %s at head %s", pr, state, head)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// pullRequestNotices is the reason of each notice of issue that names #1, in the order they were
// queued.
func pullRequestNotices(t *testing.T, rig *taskBranchRig, issue string) []string {
	t.Helper()
	rows, err := rig.pool.Query(t.Context(), `select payload->>'reason' from outbox where issue = $1 and kind = 'notice'
		and strpos(payload->>'reason', 'acme/widgets#1') > 0 order by id`, issue)
	var reasons []string
	if err == nil {
		reasons, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		t.Fatalf("read the notices naming #1: %v", err)
	}
	return reasons
}

// The merge of an issue of one task finds no other pull request of its tasks, so it queues no close:
// task a's pull request #1 merges, and the issue's other open pull request, #2 on a branch no task
// holds, is no task's.
func TestTheMergeOfAnIssueOfOneTaskQueuesNoCloseOfPullRequests(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, plannedTask{id: "a"})
	rig.pullRequestsOnGitHub(t, &closingGitHub{}, rig.branch(t, "a"), "legion/LEGION-208.gone")

	rig.merge(t, 1)

	if closes := outboxRowsOfKindAnywhere(t, rig.pool, record.OutboxKindTaskPullRequestsClose); closes != 0 {
		t.Fatalf("the rows that close pull requests after the merge of a plan of one task = %d, want none", closes)
	}
}

// executeQueuedSiblingReads executes each sibling cleanup row other than except once it is due,
// as the outbox would: the reads that closes tied to a reopen asked for.
func executeQueuedSiblingReads(t *testing.T, rig *taskBranchRig, except int64) {
	t.Helper()
	type queuedRead struct {
		id  int64
		due time.Time
	}
	rows, err := rig.pool.Query(t.Context(), `select id, next_at from outbox where kind = $1 and id <> $2
		and not coalesce((payload->>'sibling_done')::boolean, false) order by id`,
		string(record.OutboxKindTaskPullRequestsClose), except)
	if err != nil {
		t.Fatal(err)
	}
	queued, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (queuedRead, error) {
		var q queuedRead
		return q, row.Scan(&q.id, &q.due)
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, read := range queued {
		if err := rig.executeAt(read.id, read.due.Add(time.Second)); err != nil {
			t.Fatalf("execute the read a tied close asked for: %v", err)
		}
	}
}
