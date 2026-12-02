package intake

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Dispatch's answer to the daemon's own status write of an issue of another Dispatch project, whose
// events the consumer drops, applies nothing: no handler sees a fact, so nothing records the issue
// and the daemon never admits it. The same answer for an issue of the daemon's own project reaches
// the handlers, and so does one of any project for a daemon given no project
// (claim.KeyOfOwnProject), so the foreign case is not passing for a write that applies nothing at
// all.
func TestAForeignIssuesOwnWriteAppliesNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	for _, tc := range []struct {
		name, project, key string
		applies            bool
	}{
		{name: "an issue of another project", project: "LEGION", key: "OTHER-12"},
		{name: "an issue of the daemon's own project", project: "LEGION", key: "LEGION-12", applies: true},
		{name: "an issue of another project, for a daemon given no project", key: "OTHER-13", applies: true},
	} {
		var seen []DispatchIssue
		recorder := handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
			if issue, ok := fact.(DispatchIssue); ok {
				seen = append(seen, issue)
			}
			return Result{}, nil
		})
		written := dispatch.Issue{Key: tc.key, Title: tc.key, Status: "todo", Labels: []string{"legion"}, HandedOver: true, LastSeq: 8,
			ResolvedRepo: "acme/widgets"}

		refusal, err := ApplyOwnStatusWrite(ctx, pool, "own-write:"+tc.key, tc.project, written, record.StatusWrite{Generation: 1, Entry: 1}, nil, recorder)

		if err != nil || refusal != nil {
			t.Fatalf("%s: the answer's application = %+v, %v; want neither a refusal nor an error", tc.name, refusal, err)
		}
		switch {
		case !tc.applies && len(seen) != 0:
			t.Fatalf("%s: the handlers saw %+v, want nothing applied", tc.name, seen)
		case tc.applies && (len(seen) != 1 || seen[0].Key != tc.key || seen[0].Status != "todo" || seen[0].Seq != 8):
			t.Fatalf("%s: the handlers saw %+v, want the todo of %s at sequence 8 once", tc.name, seen, tc.key)
		}
	}
}
