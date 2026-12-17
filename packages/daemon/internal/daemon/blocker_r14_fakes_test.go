package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The Dispatch, GitHub and token stand-ins of TestR14Cases' rig (blocker_r14_rig_test.go).

// r14Board is tickDispatch counting event-log reads by key.
type r14Board struct {
	*tickDispatch
	reads map[string]int
}

func (b *r14Board) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	b.mu.Lock()
	b.reads[key]++
	b.mu.Unlock()
	return b.tickDispatch.EventsAfter(ctx, key, after)
}

// EventsPage counts a paged read of the log as EventsAfter counts a whole one: a blocker's history
// is read a page at a time (workflowRuntime.blockerEvents).
func (b *r14Board) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	events, err := b.EventsAfter(ctx, key, after)
	if err != nil {
		return dispatch.EventPage{}, err
	}
	return onePage(events, after)
}

// r14Pull is one pull request on GitHub; fail is the status every read of it answers, 0 for none; mergeState is GitHub's merge state of an issue's own pull request, "" for a blocker's.
// headRepo is the repository its head branch lives in, a fork's, "" for repo itself.
type r14Pull struct {
	number                  int
	repo, branch, base      string
	headRepo                string
	blocker                 string
	state                   string
	created, merged, closed time.Time
	updated                 time.Time
	events                  []record.BlockerPREvent
	fail                    int
	mergeState              string
}

func (p *r14Pull) dispatchState() string {
	switch p.state {
	case "merged":
		return "merged"
	case "closed":
		return "closed"
	default:
		return "open"
	}
}

func (p *r14Pull) answer() githubrest.PullRequest {
	var pull githubrest.PullRequest
	pull.Number, pull.HTMLURL = p.number, fmt.Sprintf("https://github.com/%s/pull/%d", p.repo, p.number)
	pull.Base.Ref, pull.Base.Repo = p.base, &githubrest.Repo{FullName: p.repo}
	head := p.repo
	if p.headRepo != "" {
		head = p.headRepo
	}
	pull.Head.Ref, pull.Head.SHA, pull.Head.Repo = p.branch, fmt.Sprintf("head-%d", p.number), &githubrest.Repo{FullName: head}
	pull.CreatedAt, pull.UpdatedAt, pull.State = p.created, p.updated, "open"
	switch p.state {
	case "merged":
		merged := p.merged
		pull.State, pull.Merged, pull.MergedAt, pull.ClosedAt, pull.MergeCommitSHA = "closed", true, &merged, &merged, fmt.Sprintf("merge-%d", p.number)
	case "closed":
		closed := p.closed
		pull.State, pull.ClosedAt = "closed", &closed
	}
	return pull
}

// mergeAnswer is the open pull request with its merge state, in the shape the daemon's merge-state read decodes.
func (p *r14Pull) mergeAnswer() githubPullRequest {
	rest := p.answer()
	mergeable := true
	var pull githubPullRequest
	pull.Number, pull.State, pull.HTMLURL, pull.UpdatedAt = rest.Number, rest.State, rest.HTMLURL, rest.UpdatedAt
	pull.Base.Ref, pull.Base.Repo, pull.Head.Ref, pull.Head.SHA = rest.Base.Ref, rest.Base.Repo, rest.Head.Ref, rest.Head.SHA
	pull.Mergeable, pull.MergeableState, pull.RequestedReviewers, pull.RequestedTeams = &mergeable, p.mergeState, []struct{}{}, []struct{}{}
	return pull
}

// r14GitHub serves other/repo (default trunk) and acme/widgets (default main) and their pull requests.
type r14GitHub struct {
	mu    sync.Mutex
	pulls map[int]*r14Pull
	reads map[int]int
}

func (g *r14GitHub) pull(number int) *r14Pull {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.pulls[number]
}

func (g *r14GitHub) add(pull *r14Pull) *r14Pull {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls[pull.number] = pull
	return pull
}

func (g *r14GitHub) open(number int, at time.Time) (*r14Pull, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	pull := g.pulls[number]
	reopened := pull.state == "closed"
	if pull.created.IsZero() {
		pull.created = at
	}
	if reopened {
		pull.events = append(pull.events, record.BlockerPREvent{Type: "reopened", At: at})
	}
	pull.state, pull.updated = "open", at
	return pull, reopened
}

func (g *r14GitHub) merge(number int, base string, at time.Time) *r14Pull {
	g.mu.Lock()
	defer g.mu.Unlock()
	pull := g.pulls[number]
	pull.state, pull.base, pull.merged, pull.closed, pull.updated = "merged", base, at, at, at
	pull.events = append(pull.events, record.BlockerPREvent{Type: "merged", At: at}, record.BlockerPREvent{Type: "closed", At: at})
	return pull
}

func (g *r14GitHub) close(number int, at time.Time) *r14Pull {
	g.mu.Lock()
	defer g.mu.Unlock()
	pull := g.pulls[number]
	pull.state, pull.closed, pull.updated = "closed", at, at
	pull.events = append(pull.events, record.BlockerPREvent{Type: "closed", At: at})
	return pull
}

func (g *r14GitHub) fail(number, status int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls[number].fail = status
}

func (g *r14GitHub) readsOf(number int) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.reads[number]
}

func (g *r14GitHub) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	parts := strings.Split(strings.TrimPrefix(req.URL.Path, "/repos/"), "/")
	if len(parts) < 2 {
		http.NotFound(w, req)
		return
	}
	repo := parts[0] + "/" + parts[1]
	if len(parts) == 2 {
		branch := map[string]string{"other/repo": "trunk", "acme/widgets": "main"}[repo]
		if branch == "" {
			http.NotFound(w, req)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"full_name": repo, "default_branch": branch})
		return
	}
	if len(parts) < 4 {
		http.NotFound(w, req)
		return
	}
	if len(parts) == 5 && parts[2] == "collaborators" && parts[4] == "permission" {
		_ = json.NewEncoder(w).Encode(map[string]any{"permission": "write", "user": map[string]string{"login": parts[3]}})
		return
	}
	number, err := strconv.Atoi(parts[3])
	if err != nil {
		http.NotFound(w, req)
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	pull := g.pulls[number]
	if parts[2] == "pulls" && len(parts) == 4 {
		g.reads[number]++
	}
	if pull == nil || pull.repo != repo || pull.created.IsZero() {
		http.NotFound(w, req)
		return
	}
	if pull.fail != 0 {
		http.Error(w, http.StatusText(pull.fail), pull.fail)
		return
	}
	switch {
	case parts[2] == "pulls" && len(parts) == 4:
		if pull.mergeState != "" {
			_ = json.NewEncoder(w).Encode(pull.mergeAnswer())
			return
		}
		_ = json.NewEncoder(w).Encode(pull.answer())
	case parts[2] == "issues" && len(parts) == 5 && parts[4] == "events":
		events := pull.events
		if events == nil {
			events = []record.BlockerPREvent{}
		}
		_ = json.NewEncoder(w).Encode(events)
	default:
		http.NotFound(w, req)
	}
}

// r14Tokens answers appauth.ErrNotInstalled for the owners it refuses.
type r14Tokens struct {
	mu      sync.Mutex
	missing map[string]bool
}

func (k *r14Tokens) refuse(owner string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.missing[owner] = true
}

func (k *r14Tokens) Token(_ context.Context, role appauth.AppRole, owner string, _ []string) (appauth.Lease, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.missing[owner] {
		return appauth.Lease{}, fmt.Errorf("mint the %s App's token for %s: %w", role, owner, appauth.ErrNotInstalled)
	}
	return appauth.Lease{Token: string(role) + "-token-for-" + owner, ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func (k *r14Tokens) ReadToken(ctx context.Context, role appauth.AppRole, owner string, repositories []string) (appauth.Lease, error) {
	return k.Token(ctx, role, owner, repositories)
}
