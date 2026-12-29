package workflow

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

const ownPR = "sjawhar/legion#42"

func cleanMergeState(t *testing.T, pool *pgxpool.Pool, repo string, number int) {
	t.Helper()
	if tag, err := pool.Exec(t.Context(), "update pull_requests set merge_state = 'clean' where repo = $1 and number = $2", repo, number); err != nil ||
		tag.RowsAffected() != 1 {
		t.Fatalf("record %s#%d clean: %v (%d rows)", repo, number, err, tag.RowsAffected())
	}
}

func namesBoth(t *testing.T, who, text string) {
	t.Helper()
	own, linked := strings.Index(text, ownPR), strings.Index(text, linkedPR)
	if own < 0 || linked < 0 || linked < own {
		t.Fatalf("the %s's text = %q, want it to name %s, its own pull request, and after it %s, which the issue links", who, text, ownPR, linkedPR)
	}
}

const (
	reviewLinkedHead     = "6990699069906990699069906990699069906990"
	reviewLinkedHeadNext = "6991699169916991699169916991699169916991"
)
