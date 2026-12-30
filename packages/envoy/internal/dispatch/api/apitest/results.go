//go:build testhooks

package apitest

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"hash/crc32"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const TwoChecks = ":::check{#k1 surface=\"cli\" run=\"go test ./...\" negative_control=\"Break it and watch it fail.\"}\n" +
	"The server records a result against a check.\n" +
	":::\n\n" +
	":::check{#k2 when=\"after_merge\"}\n" +
	"Production answers at the merged commit.\n" +
	":::\n"

const AfterMergeAndDefaultChecks = ":::check{#k4 when=\"after_merge\"}\n" +
	"The branch the work merged into answers at the merged commit.\n" +
	":::\n\n" +
	":::check{#k5 when=\"default_branch\"}\n" +
	"The trunk answers at the merged commit.\n" +
	":::\n"

const (
	HeadCommit        = "1111111111111111111111111111111111111111"
	NewHeadCommit     = "2222222222222222222222222222222222222222"
	MergeCommit       = "3333333333333333333333333333333333333333"
	IntegrationCommit = "4444444444444444444444444444444444444444"
	StrayCommit       = "5555555555555555555555555555555555555555"
	BaseMergeCommit   = "6666666666666666666666666666666666666666"
	NearHeadCommit    = "111111111111aaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

type RecordedResult struct {
	Result displaymodel.CheckResult `json:"result"`
	Line   string                   `json:"line"`
}

type IssueResults struct {
	Issue                  string                    `json:"issue"`
	VerificationArtifactID string                    `json:"verification_artifact_id"`
	Checks                 []displaymodel.CheckBlock `json:"checks"`
}

func ResultBody(check, verdict, commit string, fields map[string]any) map[string]any {
	body := map[string]any{
		"check": check, "role": "implementer", "verdict": verdict, "commit": commit,
		"negative_control": "Broke what the check proves and the run failed.",
	}
	for name, value := range fields {
		body[name] = value
	}
	return body
}

func ReadResults(t *testing.T, handler http.Handler, issue string) IssueResults {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s: status=%d body=%s", issue, response.Code, response.Body.String())
	}
	return DecodeBody[IssueResults](t, response)
}

func CheckOf(t *testing.T, read IssueResults, blockID string) displaymodel.CheckBlock {
	t.Helper()
	for _, check := range read.Checks {
		if check.BlockID == blockID {
			return check
		}
	}
	t.Fatalf("the read holds no check %s: %+v", blockID, read.Checks)
	return displaymodel.CheckBlock{}
}

func WriteHead(t *testing.T, database *store.Store, repo string, number int, sha, state, issueKey string) {
	t.Helper()
	WriteHeadOnBase(t, database, repo, number, sha, state, issueKey, "main")
}

func TestPullIDs(repo string, number int) (int64, int64) {
	repo = strings.ToLower(repo)
	repositoryID := int64(crc32.ChecksumIEEE([]byte(repo))) + 1
	switch repo {
	case CloseRepo:
		repositoryID = InclusionRepoID
	case InclusionRepo:
		repositoryID = InclusionRepoID + 1
	}
	return repositoryID, TestPullID(repositoryID, number)
}

// testRepositoryIDOf is GitHub's id of repo as the fixtures give it (testPullIDs): a fake's
// repository read answers it, so a default-repository write records it for the project as
// production does (recordProjectRepository).
func TestRepositoryIDOf(repo string) int64 {
	repositoryID, _ := TestPullIDs(repo, 0)
	return repositoryID
}

func TestPullID(repositoryID int64, number int) int64 {
	return repositoryID*1_000_000_000 + int64(number)
}

// withTestPullIDs gives head GitHub's ids of its pull request (testPullIDs) where it names none, as
// every head row production writes carries them from GitHub's read (R34): a head without them is
// credited to no issue (attributionHeld) and delivers no task.
func WithTestPullIDs(head delivery.PullRequestHead) delivery.PullRequestHead {
	if head.PullRepositoryID == 0 && head.PullRequestID == 0 {
		head.PullRepositoryID, head.PullRequestID = TestPullIDs(head.Repo, head.Number)
	}
	return head
}

func WriteHeadOnBase(t *testing.T, database *store.Store, repo string, number int, sha, state, issueKey, baseRef string) {
	t.Helper()
	var attributed *string
	if issueKey != "" {
		attributed = &issueKey
	}
	var mergedAt *time.Time
	rule := 0
	if state == "merged" {
		at := MergedHeadsAt.Add(time.Duration(number) * time.Second)
		mergedAt, rule = &at, delivery.AttributionRuleVersion
	}
	repositoryID, pullID := TestPullIDs(repo, number)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at,
			merged_at, attribution_rule, pull_repository_id, pull_request_id, attribution_whole_read_at)
		values ($1, $2, $3, 'legion/work', $4, $5, $6, now(), now(), $7, $8, $9, $10, clock_timestamp())
		on conflict (repo, number) do update set head_sha = excluded.head_sha, base_ref = excluded.base_ref,
			state = excluded.state, issue_key = excluded.issue_key, merged_at = excluded.merged_at,
			pull_repository_id = excluded.pull_repository_id, pull_request_id = excluded.pull_request_id,
			attribution_rule = case when excluded.state = 'merged'
				then excluded.attribution_rule else pull_request_heads.attribution_rule end,
			attribution_whole_read_at = greatest(clock_timestamp(), pull_request_heads.attribution_whole_read_at + interval '1 microsecond'),
			attribution_commit_trailer_keys = null, attribution_commit_keys = null,
			attribution_commit_keys_head = null, attribution_history_decided = null
	`, repo, number, sha, baseRef, state, attributed, mergedAt, rule, repositoryID, pullID); err != nil {
		t.Fatalf("store the head of %s#%d on %s: %v", repo, number, baseRef, err)
	}
}

var MergedHeadsAt = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

func RecordMerge(t *testing.T, database *store.Store, repo string, number int, issueKey, baseRef string) {
	t.Helper()
	attributed := issueKey
	repositoryID, pullID := TestPullIDs(repo, number)
	if err := delivery.UpsertPullRequestHead(context.Background(), database.Pool, nil, delivery.PullRequestHead{
		Repo: repo, Number: number, HeadSHA: HeadCommit, HeadRef: "legion/work",
		PullRepositoryID: repositoryID, PullRequestID: pullID,
		BaseRef: baseRef, State: "merged", IssueKey: &attributed, AttributionSource: "title",
		AttributionComplete: true, Title: "A change",
		URL:            fmt.Sprintf("https://github.com/%s/pull/%d", repo, number),
		MergeCommitSHA: BaseMergeCommit,
	}); err != nil {
		t.Fatalf("record the merge of %s#%d into %s: %v", repo, number, baseRef, err)
	}
}

func WriteKnownMergeOnBase(t *testing.T, database *store.Store, repo string, number int, head, issue, base, merge string) {
	t.Helper()
	WriteHeadOnBase(t, database, repo, number, head, "merged", issue, base)
	if _, err := database.Pool.Exec(context.Background(),
		`update pull_request_heads set merge_commit_sha = $3, merged_at = $4,
		 attribution_rule = $5, checked_at = clock_timestamp()
		 where repo = $1 and number = $2`, repo, number, merge,
		time.Date(2026, time.November, 20, 12, 0, 0, 0, time.UTC), delivery.AttributionRuleVersion); err != nil {
		t.Fatalf("fill the merge of %s#%d: %v", repo, number, err)
	}
}

func ResultRead(t *testing.T, read IssueResults, blockID, resultID string) displaymodel.CheckResult {
	t.Helper()
	for _, result := range CheckOf(t, read, blockID).Results {
		if result.ID == resultID {
			return result
		}
	}
	t.Fatalf("check %s holds no result %s", blockID, resultID)
	return displaymodel.CheckResult{}
}

func StandsAt(
	t *testing.T, read IssueResults, blockID, resultID, what, stands string, moved bool,
) model.ResultCommitStands {
	t.Helper()
	result := ResultRead(t, read, blockID, resultID)
	if result.CommitStands == nil || result.CheckWordsMoved == nil {
		t.Fatalf("%s carries commit_stands=%+v and check_words_moved=%v, want both",
			what, result.CommitStands, result.CheckWordsMoved)
	}
	if result.CommitStands.Answer != stands || *result.CheckWordsMoved != moved {
		t.Fatalf("%s stands %q with the check's words moved=%v, want %q and moved=%v",
			what, result.CommitStands.Answer, *result.CheckWordsMoved, stands, moved)
	}
	return *result.CommitStands
}

func ComparedNothing(t *testing.T, read IssueResults, blockID, reason, passStands string) {
	t.Helper()
	check := CheckOf(t, read, blockID)
	if len(check.ComparedWith) != 0 || check.ComparedNothing != reason {
		t.Fatalf("check %s compared with %+v for the reason %q, want nothing compared for %q",
			blockID, check.ComparedWith, check.ComparedNothing, reason)
	}
	if check.PassStands.Answer != passStands {
		t.Fatalf("check %s answers pass_stands %q, want %q", blockID, check.PassStands.Answer, passStands)
	}
}

const NoDeletedBranch = ""

type GitHubRoute struct {
	Pattern string
	Handler http.HandlerFunc
}

var fixtureAppKey = sync.OnceValues(func() (string, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})), nil
})

func FixtureAppPEM(t testing.TB) string {
	t.Helper()
	pemText, err := fixtureAppKey()
	if err != nil {
		t.Fatalf("generate fixture key: %v", err)
	}
	return pemText
}

var ciReadKinds = []githubtest.Kind{githubtest.CheckRuns, githubtest.CheckSuites, githubtest.Statuses,
	githubtest.Rollups, githubtest.GraphQLCheckSuites, githubtest.WorkflowRuns}

func RequireNoCIReadOfGitHub(t *testing.T, counter *githubtest.Counter, what string) {
	t.Helper()
	if problems := CiReadProblems(counter); len(problems) != 0 {
		t.Fatalf("%s: %s", what, strings.Join(problems, "; "))
	}
}

type LinkedGitHub struct {
	Mu                                 sync.Mutex
	Held                               map[string][]string
	Pulls                              map[string]string
	Merged                             map[string]LinkedMerge
	Heads                              map[string]int
	Branches                           map[string][]string
	ExactBranches                      map[string]string
	Uninstalled                        []string
	Unminted                           []string
	MintStatus                         int
	MintBody                           string
	Failing                            []string
	Sealed                             []string
	Refusing                           []string
	RateLimited                        []string
	Erroring                           []string
	Hidden                             []string
	StateReads, ReadThroughs, Compares map[string]int
	Served                             []string
}

type LinkedMerge struct {
	Title, HeadRef, HeadSHA, Base, MergeCommit, MergedAt string
}

const LinkedReadUpdatedAt = "2126-11-01T00:00:00Z"

func (merge LinkedMerge) Serve(w http.ResponseWriter, repo, number string) {
	n, err := strconv.Atoi(number)
	if err != nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	repositoryID, pullID := TestPullIDs(repo, n)
	repository := map[string]any{"id": repositoryID, "full_name": repo}
	body, err := json.Marshal(map[string]any{
		"id": pullID, "number": n, "title": merge.Title, "body": "",
		"html_url": fmt.Sprintf("https://github.com/%s/pull/%s", repo, number),
		"user":     map[string]any{"login": "alice"}, "labels": []any{},
		"state": "closed", "merged": true, "merged_at": merge.MergedAt, "merge_commit_sha": merge.MergeCommit,
		"created_at": "2026-11-13T00:00:00Z", "updated_at": LinkedReadUpdatedAt,
		"head": map[string]any{"ref": merge.HeadRef, "sha": merge.HeadSHA, "repo": repository},
		"base": map[string]any{"ref": merge.Base, "repo": repository},
	})
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	_, _ = w.Write(body)
}

func (g *LinkedGitHub) Counts(repo string) (stateReads, readThroughs int) {
	g.Mu.Lock()
	defer g.Mu.Unlock()
	return g.StateReads[repo], g.ReadThroughs[repo]
}

func (g *LinkedGitHub) CompareReads(repo string) int {
	g.Mu.Lock()
	defer g.Mu.Unlock()
	return g.Compares[repo]
}

func (g *LinkedGitHub) Requests() []string {
	g.Mu.Lock()
	defer g.Mu.Unlock()
	return slices.Clone(g.Served)
}

const RateLimitWait = time.Minute

type CommitPullsFake struct {
	mu            sync.Mutex
	Asked         map[string]int
	answer        func(repo, sha string) string
	commitList    func(repo, number string) string
	requests      int
	Forks         map[string]bool
	Names         map[string]string
	Gone          map[string]bool
	servesCommits bool
	CommitReads   map[string]int
}

func (f *CommitPullsFake) Fork(repo string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Forks[repo] = true
}

func (f *CommitPullsFake) Renamed(repo, current string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Names[repo] = current
}

func (f *CommitPullsFake) GoneAt(sha string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Gone[sha] = true
}

func (f *CommitPullsFake) HoldsCommits() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.servesCommits = true
}

func (f *CommitPullsFake) CommitAsks(sha string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.CommitReads[sha]
}

func (f *CommitPullsFake) ServeCommit(w http.ResponseWriter, r *http.Request) {
	sha := r.PathValue("sha")
	f.mu.Lock()
	served, gone := f.servesCommits, f.Gone[sha]
	if served {
		f.CommitReads[sha]++
	}
	f.mu.Unlock()
	switch {
	case !served:
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	case gone:
		writeNoCommitFound(w, sha)
	default:
		fmt.Fprint(w, sha)
	}
}

func writeNoCommitFound(w http.ResponseWriter, sha string) {
	w.WriteHeader(http.StatusUnprocessableEntity)
	fmt.Fprintf(w, `{"message":"No commit found for SHA: %s"}`, sha)
}

func (f *CommitPullsFake) ServeRepository(w http.ResponseWriter, r *http.Request) {
	repo := r.PathValue("owner") + "/" + r.PathValue("repo")
	f.mu.Lock()
	name, fork := f.Names[repo], f.Forks[repo]
	// GitHub keeps a repository's id across a rename: both names answer the id of the name the
	// fixtures gave it first (testPullIDs), so a default-repository write records it.
	key := repo
	for old, current := range f.Names {
		if strings.EqualFold(current, repo) {
			key = old
		}
	}
	f.mu.Unlock()
	if name == "" {
		name = repo
	}
	repositoryID, _ := TestPullIDs(key, 0)
	fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main","fork":%t}`, repositoryID, name, fork)
}

func (f *CommitPullsFake) ListsCommits(body func(repo, number string) string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.commitList = body
}

func (f *CommitPullsFake) Sent() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests
}

func (f *CommitPullsFake) Record(*http.Request) {
	f.mu.Lock()
	f.requests++
	f.mu.Unlock()
}

func (f *CommitPullsFake) ServeCommitList(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	list := f.commitList
	f.mu.Unlock()
	if list == nil {
		fmt.Fprint(w, `[]`)
		return
	}
	fmt.Fprint(w, list(r.PathValue("owner")+"/"+r.PathValue("repo"), r.PathValue("number")))
}

func (f *CommitPullsFake) Answers(body func(repo, sha string) string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answer = body
}

func (f *CommitPullsFake) Asks(repo string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Asked[repo]
}

func (f *CommitPullsFake) ServeCommitPulls(w http.ResponseWriter, r *http.Request) {
	repo, sha := r.PathValue("owner")+"/"+r.PathValue("repo"), r.PathValue("sha")
	f.mu.Lock()
	f.Asked[repo]++
	answer, gone := f.answer, f.Gone[sha]
	f.mu.Unlock()
	switch {
	case gone:
		writeNoCommitFound(w, sha)
	case answer == nil:
		fmt.Fprint(w, `[]`)
	default:
		fmt.Fprint(w, f.originalIDs(answer(repo, sha)))
	}
}

// originalIDs gives every id body names under a renamed repository's new name the id of the
// original repository, as GitHub keeps a repository's id across a rename: a pull of the new name
// is the same repository's, so its repository id, and the pull id built on it (testPullID), are
// the original name's, the id the project recorded.
func (f *CommitPullsFake) originalIDs(body string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for original, current := range f.Names {
		if strings.EqualFold(original, current) {
			continue
		}
		body = strings.ReplaceAll(body, fmt.Sprintf(`"id":%d`, TestRepositoryIDOf(current)),
			fmt.Sprintf(`"id":%d`, TestRepositoryIDOf(original)))
	}
	return body
}

func OpenPullAt(number int, issueKey string) func(repo, sha string) string {
	return func(repo, sha string) string {
		repositoryID, pullID := TestPullIDs(repo, number)
		return fmt.Sprintf(`[{"id":%d,"number":%d,"title":%q,"body":"","html_url":"https://github.com/%s/pull/%d",
			"state":"open","merged":false,"updated_at":"2026-11-05T07:15:08Z",
			"head":{"ref":"legion/x","sha":%q,"repo":{"id":%d,"full_name":%q}},"base":{"ref":"main","repo":{"id":%d,"full_name":%q}}}]`,
			pullID, number, issueKey+" the work", repo, number, sha, repositoryID, repo, repositoryID, repo)
	}
}

const (
	checkParagraph          = "The server records a result against a check."
	RespelledCheckParagraph = "The server records a result against a check\\."
	RespelledCheckBlock     = ":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\n" + RespelledCheckParagraph + "\n:::"
	RespelledCheck          = RespelledCheckBlock + "\n\n" +
		":::check{#k3 surface=\"cli\" run=\"go test ./...\"}\n" +
		"A sibling check nobody reworded.\n" +
		":::\n"
)

func RespellVerification(t *testing.T, database *store.Store, artifactID string, number int) {
	t.Helper()
	ctx := context.Background()
	var written, paragraph string
	if err := database.Pool.QueryRow(ctx, `
		select (select text from document_block_texts where artifact_id = $1 and block_id = 'k1' and version = $2),
		       (select block_id from document_block_texts where artifact_id = $1 and version = $2 and text = $3)
	`, artifactID, number, checkParagraph).Scan(&written, &paragraph); err != nil {
		t.Fatalf("read check k1 and its paragraph at version %d: %v", number, err)
	}
	if written == RespelledCheckBlock {
		t.Fatalf("this build writes check k1 as %q; the test needs a spelling no build writes", written)
	}
	another := pmdoc.RendererVersion - 1
	StoreVersionAs(t, database, artifactID, number, RespelledCheck, &another)
	for id, body := range map[string]string{"k1": RespelledCheckBlock, paragraph: RespelledCheckParagraph} {
		indexed, err := database.Pool.Exec(ctx, `
			update document_blocks set text_sha256 = $3, excerpt = $4
			where artifact_id = $1 and block_id = $2 and changed_version = $5
		`, artifactID, id, refs.BlockTextSum(body), text.HeadRunes(body, refs.BlockExcerptRunes), number)
		if err != nil || indexed.RowsAffected() != 1 {
			t.Fatalf("index block %s as %q at version %d: %d rows (%v)", id, body, number, indexed.RowsAffected(), err)
		}
		recorded, err := database.Pool.Exec(ctx, `
			update document_block_texts set text = $3 where artifact_id = $1 and block_id = $2 and version = $4
		`, artifactID, id, body, number)
		if err != nil || recorded.RowsAffected() != 1 {
			t.Fatalf("record block %s as %q at version %d: %d rows (%v)", id, body, number, recorded.RowsAffected(), err)
		}
	}
}

type CheckRunsFake struct {
	mu        sync.Mutex
	runs      map[string][]map[string]any
	fault     int
	faultBody string
	hold      *CiHeldRead
	asked     map[string]int
	Record    *ListenerCIRig
}

func NewCheckRunsFake() *CheckRunsFake {
	return &CheckRunsFake{runs: map[string][]map[string]any{}, asked: map[string]int{}}
}

func (f *CheckRunsFake) Set(sha string, runs ...map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs[sha] = runs
}

func (f *CheckRunsFake) Deliver(t *testing.T, number int, sha string) {
	t.Helper()
	f.mu.Lock()
	runs := f.runs[sha]
	f.mu.Unlock()
	DeliverListenerCIRuns(t, f.Record, "acme/widgets", number, sha, runs)
}

func (f *CheckRunsFake) FailWith(status int) {
	f.FailWithBody(status, "")
}

func (f *CheckRunsFake) FailWithBody(status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fault, f.faultBody = status, body
}

func (f *CheckRunsFake) HoldEveryRead(t *testing.T) *CiHeldRead {
	t.Helper()
	held := NewCIHeldRead(t)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hold = held
	return held
}

func (f *CheckRunsFake) Reads(sha string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.asked[sha]
}

func (f *CheckRunsFake) AllReads() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	total := 0
	for _, asked := range f.asked {
		total += asked
	}
	return total
}

func (f *CheckRunsFake) Serve(w http.ResponseWriter, r *http.Request) {
	sha := r.PathValue("sha")
	page, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil || page < 1 || r.URL.Query().Get("filter") != "all" {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = fmt.Fprintf(w, `{"message":"want filter=all and a page, got %s"}`, r.URL.RawQuery)
		return
	}
	f.mu.Lock()
	f.asked[sha]++
	fault, faultBody, hold, runs := f.fault, f.faultBody, f.hold, f.runs[sha]
	f.mu.Unlock()
	if hold != nil {
		hold.Wait(r)
		return
	}
	if fault != 0 {
		w.WriteHeader(fault)
		if faultBody != "" {
			_, _ = fmt.Fprint(w, faultBody)
			return
		}
		_, _ = fmt.Fprintf(w, `{"message":"Server Error at the check runs of %s"}`, sha)
		return
	}
	from, to := min((page-1)*100, len(runs)), min(page*100, len(runs))
	if to < len(runs) {
		githubtest.LinkNextPage(w, r, page+1)
	}
	body, err := json.Marshal(map[string]any{"total_count": len(runs), "check_runs": runs[from:to]})
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	_, _ = w.Write(body)
}

const CiRunCompletedAt = "2026-11-12T10:00:00Z"

func CompletedRun(id int64, name, conclusion string) map[string]any {
	return map[string]any{
		"id": id, "name": name, "status": "completed", "conclusion": conclusion,
		"completed_at": CiRunCompletedAt, "html_url": CiRunURL(id),
		"output":      map[string]any{"title": nil, "summary": nil},
		"app":         map[string]any{"id": 15368, "slug": "github-actions"},
		"check_suite": map[string]any{"id": id},
	}
}

func PendingRun(id int64, name, status string) map[string]any {
	return map[string]any{
		"id": id, "name": name, "status": status, "conclusion": nil, "completed_at": nil,
		"html_url": CiRunURL(id), "output": map[string]any{"title": nil, "summary": nil},
		"app":         map[string]any{"id": 15368, "slug": "github-actions"},
		"check_suite": map[string]any{"id": id},
	}
}

func CiRunURL(id int64) string {
	return fmt.Sprintf("https://github.com/acme/widgets/runs/%d", id)
}

func IssueOfProject(t *testing.T, handler http.Handler, project, title, verification string) string {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": project, "title": title, "spec": "A spec\n", "force": true}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue of %s: status=%d body=%s", project, response.Code, response.Body.String())
	}
	key := DecodeBody[model.Issue](t, response).Key
	UploadDocument(t, handler, "/api/v1/issues/"+key, "verification.md", verification)
	return key
}

func CiVerdictLineOf(blockID, run, verdict, sha string) string {
	return fmt.Sprintf("- Check %s (before_merge): %s at %s, from CI run %s. The server builds at the head.",
		blockID, verdict, sha, run)
}

func CiUnconcludedLineOf(blockID, run, ciCase string) string {
	return fmt.Sprintf("- Check %s (before_merge): CI run %s has no result (%s)", blockID, run, ciCase)
}

func AssertCI(t *testing.T, check displaymodel.CheckBlock, run, state, ciCase, line string) {
	t.Helper()
	if check.CI == nil {
		t.Fatalf("check %s carries no ci, want state %s (%s)", check.BlockID, state, ciCase)
	}
	if got := *check.CI; got.Run != run || got.State != state || got.Case != ciCase || got.Line != line || got.Detail == "" {
		t.Fatalf("check %s ci = %+v, want run %q, state %q, case %q, a detail and the line %q",
			check.BlockID, got, run, state, ciCase, line)
	}
	if state == model.CIStateUnread && !check.CIUnread {
		t.Fatalf("check %s reads ci unread (%s) with no ci_unread", check.BlockID, ciCase)
	}
}

type StoredRows struct {
	Heads, Branches, Events int
}

func CountStoredRows(t *testing.T, database *store.Store) StoredRows {
	t.Helper()
	var rows StoredRows
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from pull_request_heads), (select count(*) from branch_commits),
			(select count(*) from events)
	`).Scan(&rows.Heads, &rows.Branches, &rows.Events); err != nil {
		t.Fatalf("count the stored rows: %v", err)
	}
	return rows
}

func ResultRowsOn(t *testing.T, database *store.Store, key string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from check_results where check_issue_key = $1
	`, key).Scan(&count); err != nil {
		t.Fatalf("count %s's results: %v", key, err)
	}
	return count
}

func WriteResultsDefaultBranch(t *testing.T, database *store.Store, repo, branch string) {
	t.Helper()
	if err := delivery.RecordDefaultBranch(t.Context(), database.Pool, repo, branch, time.Now(), "repository_read"); err != nil {
		t.Fatal(err)
	}
}

func WriteResultsBranchMembership(t *testing.T, database *store.Store, repo, branch, tip string, carried, absent []string) {
	t.Helper()
	ctx, pool, at := t.Context(), database.Pool, time.Now()
	if _, _, err := delivery.RecordBranchTip(ctx, pool, repo, branch, tip, at); err != nil {
		t.Fatal(err)
	}
	for _, sha := range carried {
		if err := delivery.RecordCommitOnBranch(ctx, pool, repo, branch, sha, true, tip, at); err != nil {
			t.Fatal(err)
		}
	}
	for _, sha := range absent {
		if err := delivery.RecordCommitOnBranch(ctx, pool, repo, branch, sha, false, tip, at); err != nil {
			t.Fatal(err)
		}
	}
}

func SeedAfterMergeMain(t *testing.T, database *store.Store, repo string, commits ...string) {
	t.Helper()
	ctx, pool, now := t.Context(), database.Pool, time.Now()
	if err := delivery.RecordDefaultBranch(ctx, pool, repo, "main", now, "pull_request"); err != nil {
		t.Fatal(err)
	}
	for _, commit := range commits {
		if err := delivery.RecordCommitOnBranch(ctx, pool, repo, "main", commit, true, "", now); err != nil {
			t.Fatal(err)
		}
	}
}

type PullHeads struct {
	mu    sync.Mutex
	heads map[string]string
}

func (p *PullHeads) Recording(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if len(path) < 5 || path[0] != "repos" ||
			!(len(path) == 6 && path[3] == "commits" && path[5] == "pulls" || len(path) == 5 && path[3] == "pulls") {
			next.ServeHTTP(w, r)
			return
		}
		answer := &recordedPullAnswer{ResponseWriter: w}
		next.ServeHTTP(answer, r)
		p.learn(path[1]+"/"+path[2], answer.body)
	})
}

type recordedPullAnswer struct {
	http.ResponseWriter
	body []byte
}

func (r *recordedPullAnswer) Write(body []byte) (int, error) {
	r.body = append(r.body, body...)
	return r.ResponseWriter.Write(body)
}

func (p *PullHeads) learn(repo string, body []byte) {
	type named struct {
		Number int `json:"number"`
		Head   struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	var pulls []named
	if json.Unmarshal(body, &pulls) != nil {
		var one named
		if json.Unmarshal(body, &one) != nil {
			return
		}
		pulls = []named{one}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, pull := range pulls {
		if pull.Number == 0 || pull.Head.SHA == "" {
			continue
		}
		if p.heads == nil {
			p.heads = map[string]string{}
		}
		p.heads[fmt.Sprintf("%s#%d", strings.ToLower(repo), pull.Number)] = pull.Head.SHA
	}
}

func (p *PullHeads) CommitList(repo, number string) string {
	p.mu.Lock()
	head := p.heads[strings.ToLower(repo)+"#"+number]
	p.mu.Unlock()
	if head == "" {
		return `[]`
	}
	return CommitListAt(head)
}

func CommitListAt(head string) string {
	return fmt.Sprintf(`[{"sha":%q,"commit":{"message":"Go on with the work"}}]`, head)
}
