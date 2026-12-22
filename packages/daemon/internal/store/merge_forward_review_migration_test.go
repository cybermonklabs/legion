package store

import (
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

func TestUpgradeDeletesOnlyRetiredMergeForwardReviewRows(t *testing.T) {
	t.Parallel()
	const retireReview = 20261221090457
	ctx := t.Context()
	st := emptyStore(t)
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	previous := slices.DeleteFunc(all, func(m migrations.Migration) bool { return m.Version == retireReview })
	if _, err := st.migrate(ctx, previous); err != nil {
		t.Fatalf("migrate without the review cleanup: %v", err)
	}

	fixtures := []struct {
		name, issue, kind, payload string
		attempts                   int
		lastError                  string
		remove                     bool
	}{
		{name: "queued review", issue: "LEGION-208", kind: "merge_forward", remove: true,
			payload: `{"role":"reviewer","step":"review","head":"c0de","landed":"d00d","base":"main","phase":"testing","pullRequest":42,"why":"required-check-not-green"}`},
		{name: "review waiting to retry in another project", issue: "OTHER-208", kind: "merge_forward", attempts: 3, lastError: "publish failed", remove: true,
			payload: `{"role":"reviewer","step":"review","head":"c0de","landed":"d00d","base":"main","phase":"retro","pullRequest":42,"why":"merge-next"}`},
		{name: "hold", issue: "LEGION-208", kind: "merge_forward",
			payload: `{"role":"tester","step":"hold","head":"c0de","base":"main","phase":"testing","pullRequest":42,"why":"required-check-not-green"}`},
		{name: "landed to the reviewer", issue: "LEGION-208", kind: "merge_forward", attempts: 3, lastError: "publish failed",
			payload: `{"role":"reviewer","step":"landed","head":"c0de","landed":"d00d","base":"main","phase":"reviewing","pullRequest":42}`},
		{name: "ask", issue: "LEGION-208", kind: "merge_forward",
			payload: `{"role":"implementer","step":"ask","head":"c0de","base":"main","phase":"testing","pullRequest":42,"why":"required-check-not-green"}`},
		{name: "withdrawal", issue: "LEGION-208", kind: "merge_forward",
			payload: `{"role":"implementer","step":"withdrawn","head":"c0de","base":"main","phase":"merging","pullRequest":42,"why":"merge-next"}`},
		{name: "review step under a different kind", issue: "LEGION-208", kind: "notice", payload: `{"step":"review"}`},
	}
	before := make([]struct {
		id  int64
		row string
	}, len(fixtures))
	for i, fixture := range fixtures {
		if err := st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, $2, $3, $4, now() + $4::int * interval '1 hour', $5) returning id, to_jsonb(outbox)::text`,
			fixture.kind, fixture.issue, fixture.payload, fixture.attempts, fixture.lastError).Scan(&before[i].id, &before[i].row); err != nil {
			t.Fatalf("insert %s: %v", fixture.name, err)
		}
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("upgrade the store: %v", err)
	}
	for i, fixture := range fixtures {
		var got string
		err := st.Pool().QueryRow(ctx, `select to_jsonb(outbox)::text from outbox where id = $1`, before[i].id).Scan(&got)
		if fixture.remove {
			if !errors.Is(err, pgx.ErrNoRows) {
				t.Errorf("%s: got %s, %v; want the row deleted", fixture.name, got, err)
			}
		} else if err != nil || got != before[i].row {
			t.Errorf("%s: got %s, %v; want the unchanged row %s", fixture.name, got, err, before[i].row)
		}
	}
}
