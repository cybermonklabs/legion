package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestEveryBuilderRecordsExactlyTheNewsItsTextNames(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	root := r.member(reconcileRoot, "", phase.Reviewing)
	child := r.member(reconcileChild, reconcileRoot, phase.Implementing)
	r.told(reconcileRoot, record.AudienceHolder, 4)
	r.told(reconcileChild, record.AudienceHolder, 4)
	r.told(reconcileRoot, record.AudienceArchitect, 3)
	r.owesOpening(reconcileChild, record.AudienceHolder)
	r.record(record.VersionPair{ArtifactID: reconcileDoc, From: 4, To: 5}, "")
	r.record(record.VersionPair{ArtifactID: reconcileDoc, From: 3, To: 5}, "")
	childToken := r.holder(reconcileChild, claim.RoleImplementer, supervise.StateIdle, 1)
	rootToken := mustClaimToken(t, reconcileRoot, claim.RoleArchitect)
	steps := config.DesignGateRootIssues.Steps()

	start := func(issue record.Issue, token claim.Token, request record.SuperviseRequest) startNews {
		t.Helper()
		started, err := r.runner.newsForStart(r.ctx, issue, request, token)
		if err != nil {
			t.Fatalf("compute the news of %s's start: %v", issue.Key, err)
		}
		return started
	}
	entry := start(child, childToken, record.SuperviseRequest{Op: "start", Tree: reconcileRoot, Role: claim.RoleImplementer,
		Phase: phase.Implementing, Generation: 1, Entry: 2, Task: "Implement the plan. Issue: LEGION-601. Phase: implementing."})
	alone := start(child, childToken, record.SuperviseRequest{Op: "start", Tree: reconcileRoot, Role: claim.RoleImplementer,
		Phase: phase.Implementing, Generation: 1, News: true})

	architect := start(root, rootToken, record.SuperviseRequest{Op: "start", Tree: reconcileRoot, Role: claim.RoleArchitect,
		Generation: 1, Entry: 1, Task: "Take the tree up."})

	for _, built := range []struct {
		name  string
		token claim.Token
		task  string
		news  []byte
	}{
		{"a phase entry's start", childToken, entry.task, entry.news},
		{"a start queued for news alone", childToken, alone.task, alone.news},
		{"the root architect's entry start", rootToken, architect.task, architect.news},
	} {
		t.Run(built.name, func(t *testing.T) {
			wantTextNamesExactly(t, built.task, built.news)
			var recorded record.DeliveryNews
			if err := json.Unmarshal(built.news, &recorded); err != nil {
				t.Fatalf("decode the recorded news %s: %v", built.news, err)
			}
			var again renderedNews
			r.inTx(func(tx pgx.Tx) (err error) {
				again, err = renderNews(r.ctx, tx, r.records, steps, built.token, recorded, nil, false, time.Now)
				return err
			})
			if again.task != built.task || !bytes.Equal(again.news, built.news) {
				t.Fatalf("rendering the recorded news again gives %q carrying %s, want the builder's own text %q and news %s",
					again.task, again.news, built.task, built.news)
			}
		})
	}
}

func wantTextNamesExactly(t *testing.T, text string, encoded []byte) {
	t.Helper()
	if len(encoded) == 0 {
		t.Fatalf("the task %q carries no news, want news", text)
	}
	var news record.DeliveryNews
	if err := json.Unmarshal(encoded, &news); err != nil {
		t.Fatalf("decode the news %s: %v", encoded, err)
	}
	if !strings.HasPrefix(text, news.Task) {
		t.Fatalf("the task %q does not open with the start's own text the news carries, %q", text, news.Task)
	}
	told := text[len(news.Task):]
	var pairs []string
	for _, item := range news.Items {
		if item.From == nil {
			t.Fatalf("the news %s carries an item with no earlier version, which this case never owes", encoded)
		}
		pair := fmt.Sprintf("version %d, since version %d, which", item.To, *item.From)
		if !strings.Contains(told, pair) {
			t.Fatalf("the task %q does not tell %+v, which the news it carries names", text, item)
		}
		pairs = append(pairs, pair)
	}
	if got, want := strings.Count(told, ", which you last took")+strings.Count(told, ", which your phase last took"), len(pairs); got != want {
		t.Fatalf("the task %q tells %d items by their pair, want the %d the news carries", text, got, want)
	}
	opened := false
	for _, opening := range news.Openings {
		opened = opened || !opening.Closed
	}
	if saysOpened := strings.Contains(told, "opened:"); saysOpened != opened {
		t.Fatalf("the task %q says the gate opened: %t, want %t, as the openings it carries say (%+v)",
			text, saysOpened, opened, news.Openings)
	}
}

// newsForStart reads the news of a start in a transaction of its own.
func (r *outbox) newsForStart(ctx context.Context, issue record.Issue, payload record.SuperviseRequest, token claim.Token) (news startNews, err error) {
	err = store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) (err error) {
		news, err = r.newsOfStart(ctx, tx, issue, payload, token)
		return err
	})
	return news, err
}
