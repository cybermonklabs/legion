package daemon

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Until Dispatch answers, a failed review history identifies neither the first approval nor an
// affected task. A subsequent read replaces that explanation with the actual approved version.
func TestAnUnreadableReviewHistoryIsReadAgainOnceDispatchAnswers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		before int
		says   string
	}{
		{name: "an earlier approval", before: 3, says: "version 5, since version 3, which you last took"},
		{name: "no earlier approval", before: 0, says: "the first approved version"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newNewsReconcileRig(t)
			root := r.member(reconcileRoot, "", phase.Reviewing)
			r.told(reconcileRoot, record.AudienceHolder, 5)
			r.told(reconcileRoot, record.AudienceArchitect, -1)
			r.client.before = func(string, int) (int, error) { return 0, errors.New("dispatch: 502 BAD_GATEWAY") }
			for attempts := range designChangesAttempts {
				err := r.reconcile(attempts)
				if attempts < designChangesAttempts-1 && err == nil || attempts == designChangesAttempts-1 && err != nil {
					t.Fatalf("history attempt %d returned %v; retry only before the last attempt", attempts+1, err)
				}
			}
			token := mustClaimToken(t, reconcileRoot, claim.RoleArchitect)
			request := record.SuperviseRequest{Op: "start", Role: claim.RoleArchitect, News: true}
			first, err := r.runner.newsForStart(r.ctx, root, request, token)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(first.task, "502 BAD_GATEWAY") || strings.Contains(first.task, "the first approved version") {
				t.Fatalf("owner's task = %q, want the unread history rather than an invented first approval", first.task)
			}

			r.client.before = func(artifact string, to int) (int, error) {
				if artifact != reconcileDoc || to != 5 {
					t.Fatalf("history request = %q at %d, want the trusted spec at version 5", artifact, to)
				}
				return tc.before, nil
			}
			if err := r.reconcile(0); err != nil {
				t.Fatal(err)
			}
			second, err := r.runner.newsForStart(r.ctx, root, request, token)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(second.task, tc.says) || strings.Contains(second.task, "502 BAD_GATEWAY") {
				t.Fatalf("owner's task after recovery = %q, want %q and no stale error", second.task, tc.says)
			}
			items := decodedItems(t, second.news)
			if len(items) != 1 || items[0].From == nil || *items[0].From != tc.before {
				t.Fatalf("owner's recovered items = %+v, want the spec comparison from version %d", items, tc.before)
			}
		})
	}
}
