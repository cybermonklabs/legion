package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// nextBaseHead is the head of the default branch an issue's branch is created at, and nextOther a
// commit a branch GitHub already has may stand at.
var (
	nextBaseHead = strings.Repeat("2", 40)
	nextOther    = strings.Repeat("4", 40)
)

// nextBranch is the branch of LEGION-208.
const nextBranch = "legion/LEGION-208"

// nextBranchGitHub is acme/widgets's REST API as an issue's branch row calls it: each branch of
// refs by its exact name, and a create that adds a branch GitHub does not have and refuses one it
// has with GitHub's "Reference already exists" 422. Every create is recorded; any other request
// fails the test. answer, where set, answers first: a request it answers (ok) gets its status and
// body and nothing else, and is counted in answered.
type nextBranchGitHub struct {
	url      string
	mu       sync.Mutex
	refs     map[string]string
	creates  []map[string]string
	answer   func(r *http.Request) (status int, body string, ok bool)
	answered int
}

func newNextBranchGitHub(t *testing.T, refs map[string]string) *nextBranchGitHub {
	t.Helper()
	g := &nextBranchGitHub{refs: refs}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.answer != nil {
			if status, body, ok := g.answer(r); ok {
				g.answered++
				w.WriteHeader(status)
				_, _ = w.Write([]byte(body))
				return
			}
		}
		read, isRead := strings.CutPrefix(r.URL.Path, "/repos/acme/widgets/git/ref/heads/")
		switch {
		case r.Method == http.MethodGet && isRead:
			commit, found := g.refs[read]
			if !found {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"Not Found","status":"404"}`))
				return
			}
			_, _ = w.Write([]byte(`{"ref":"refs/heads/` + read + `","object":{"sha":"` + commit + `","type":"commit"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widgets/git/refs":
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode the create: %v", err)
			}
			name := strings.TrimPrefix(body["ref"], "refs/heads/")
			if _, exists := g.refs[name]; exists {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"message":"Reference already exists","status":"422"}`))
				return
			}
			g.creates = append(g.creates, body)
			g.refs[name] = body["sha"]
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{}`))
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	return g
}

// writes is every create GitHub answered, and where the branch stands now.
func (g *nextBranchGitHub) writes() (creates []map[string]string, tip string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]map[string]string(nil), g.creates...), g.refs[nextBranch]
}

// nextBranchRig is an outbox over a fresh database that holds LEGION-208 at generation 2, a root on
// acme/widgets whose recorded default branch is main, with GitHub answered by github.
type nextBranchRig struct {
	t      *testing.T
	pool   *store.Pool
	runner *outbox
	github *nextBranchGitHub
}

func newNextBranchRig(t *testing.T, refs map[string]string) *nextBranchRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	github := newNextBranchGitHub(t, refs)
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Admitted, Generation: 2, Status: "in_progress", Rank: "U"})
	return &nextBranchRig{t: t, pool: pool, github: github, runner: &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION",
		records: records, tokens: roleTokens{}, project: "legion", githubAPI: github.url, now: time.Now}}
}

// run executes one branch row of generation 2.
func (r *nextBranchRig) run() {
	r.t.Helper()
	if err := r.runner.execute(context.Background(), mustOutboxRow(r.t, "LEGION-208", record.IssueBranch{Generation: 2}, time.Now())); err != nil {
		r.t.Fatalf("execute the branch row: %v", err)
	}
}

// told is the kind and the reason of every notice the rows queued for LEGION-208.
func (r *nextBranchRig) told() [][2]string {
	r.t.Helper()
	rows, err := r.pool.Query(context.Background(), `select payload->>'kind', payload->>'reason' from outbox where issue = $1 and kind = $2 order by id`,
		"LEGION-208", string(record.OutboxKindNotice))
	if err != nil {
		r.t.Fatalf("read the notices: %v", err)
	}
	defer rows.Close()
	var notices [][2]string
	for rows.Next() {
		var notice [2]string
		if err := rows.Scan(&notice[0], &notice[1]); err != nil {
			r.t.Fatalf("read a notice: %v", err)
		}
		notices = append(notices, notice)
	}
	return notices
}

// A branch row creates the issue's branch at the recorded default branch, and a second row finds
// the branch GitHub has and leaves it: GitHub answers "Reference already exists", no second write
// is made, and nobody is told.
func TestABranchRowCreatesTheBranchAtTheDefaultBranch(t *testing.T) {
	t.Parallel()
	r := newNextBranchRig(t, map[string]string{"main": nextBaseHead})
	r.run()
	creates, tip := r.github.writes()
	if len(creates) != 1 || creates[0]["ref"] != "refs/heads/"+nextBranch || creates[0]["sha"] != nextBaseHead || tip != nextBaseHead {
		t.Fatalf("creates %v, the branch at %s; want one create at the default branch's head %s", creates, tip, nextBaseHead)
	}
	r.run()
	if creates, _ := r.github.writes(); len(creates) != 1 {
		t.Fatalf("creates %v after a second row; want the branch GitHub has left as it is", creates)
	}
	if told := r.told(); len(told) != 0 {
		t.Fatalf("told %v, want nobody", told)
	}
}

// A refusal of the branch's create stands until a create of that branch GitHub takes: a create
// GitHub takes clears it, and a create that wrote nothing — a branch GitHub already has, which it
// answers "Reference already exists" and takes no write of — leaves it. Cleared after every row,
// `legion state` stopped naming a refusal no create had answered, as the state's own words promise
// ("no refusal of a branch Legion wrote since"). The control is the create, which clears it.
func TestOnlyACreateGitHubTakesClearsTheBranchRefusal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		refs   map[string]string
		clears bool
	}{
		{name: "a create of a branch GitHub has", refs: map[string]string{"main": nextBaseHead, nextBranch: nextOther}},
		{name: "control: created", refs: map[string]string{"main": nextBaseHead}, clears: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newNextBranchRig(t, tc.refs)
			refusal := record.BranchRefusal{Issue: "LEGION-208", Generation: 2, Row: 9, Write: record.BranchWriteCreate,
				Kind: "forbidden", Reason: "the App cannot create a branch", RefusedAt: time.Now().UTC()}
			if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := r.runner.records.RefuseBranch(ctx, tx, refusal)
				return err
			}); err != nil {
				t.Fatalf("record the earlier refusal: %v", err)
			}
			r.run()
			var left int
			if err := r.pool.QueryRow(context.Background(), `select count(*) from branch_refusals where issue = $1`, "LEGION-208").Scan(&left); err != nil {
				t.Fatalf("count the refusals: %v", err)
			}
			if want := map[bool]int{true: 0, false: 1}[tc.clears]; left != want {
				t.Fatalf("refusals of LEGION-208 after the row = %d, want %d", left, want)
			}
		})
	}
}
