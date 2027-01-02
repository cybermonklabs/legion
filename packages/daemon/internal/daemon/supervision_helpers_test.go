package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func pauseIssueRecord() record.Issue {
	return record.Issue{Key: pauseIssue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: pauseIssue, Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 5}
}

type recordSpecs struct {
	read func(ctx context.Context, key string) (*record.Issue, error)
}

func (s recordSpecs) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	recorded, err := s.read(ctx, c.Issue)
	if err != nil {
		return runtime.SpawnSpec{}, fmt.Errorf("the record of %s: %w", c.Issue, err)
	}
	if recorded == nil {
		return runtime.SpawnSpec{}, nil
	}
	repo, err := recorded.Repository()
	if err != nil {
		return runtime.SpawnSpec{}, err
	}
	return runtime.SpawnSpec{Repository: repo, DefaultBranch: recorded.DefaultBranch}, nil
}

func tokensOf(claims []supervise.Claim) []claim.Token {
	tokens := make([]claim.Token, 0, len(claims))
	for _, c := range claims {
		tokens = append(tokens, c.Token)
	}
	return tokens
}

type orderPause struct{ id atomic.Int64 }

func (p *orderPause) Paused() (int64, bool) {
	id := p.id.Load()
	return id, id != 0
}

type pausingHandler struct {
	slog.Handler
	msg              string
	reached, release chan struct{}
	once             *sync.Once
}

func (h *pausingHandler) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == h.msg {
		h.once.Do(func() {
			close(h.reached)
			<-h.release
		})
	}
	return h.Handler.Handle(ctx, r)
}

func (h *pausingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &pausingHandler{Handler: h.Handler.WithAttrs(attrs), msg: h.msg, reached: h.reached, release: h.release, once: h.once}
}

func (h *pausingHandler) WithGroup(name string) slog.Handler {
	return &pausingHandler{Handler: h.Handler.WithGroup(name), msg: h.msg, reached: h.reached, release: h.release, once: h.once}
}

func contractEntryNumber(t *testing.T, slug string) int {
	t.Helper()
	for _, entry := range api.NumberedEntries() {
		if entry.Slug == slug {
			return entry.Number
		}
	}
	t.Fatalf("this build registers no contract entry %s", slug)
	return 0
}

func onClaudeCode(claim.Role) runtime.Backend { return runtime.BackendClaude }

func everyRoleOnClaudeCode(claim.Role) string { return shimwire.AgentProgramClaudeCode }

func liveClaimsOf(t *testing.T, st *store.Store, project string) []supervise.Claim {
	t.Helper()
	claims, err := st.LiveClaims(t.Context(), project)
	if err != nil {
		t.Fatalf("read the live claims: %v", err)
	}
	return claims
}
