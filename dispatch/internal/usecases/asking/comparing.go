package asking

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/asks/compare"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/refs"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

// Compared is what the writer of a new ask says of the comparison before it, as compare.Tie has it.
type Compared struct {
	ID            string
	Force, Unread bool
}

// Compare compares, under id, an ask that who is about to open, and opens nothing. Its time runs from
// started. viewer is what who may see then, viewerNow is compare.New's, and lifetime is the server's.
func (a *Asks) Compare(
	ctx, lifetime context.Context, id string, started time.Time, ask NewAsk, who model.Actor,
	viewer model.Viewer, viewerNow func(ctx context.Context) (now model.Viewer, refusal, err error),
) (compare.Verdict, error) {
	project, err := a.Reads.OwnerProject(ctx, ask.Owner.IssueKey, ask.Owner.ArtifactID)
	if err != nil {
		return compare.Verdict{}, err
	}
	comparisons := a.Server.Comparisons(id)
	var parent *string
	if key := ask.Owner.IssueKey; key != nil {
		ancestors, err := refs.IssueAncestors(ctx, comparisons.Pool, *key)
		if err != nil {
			return compare.Verdict{}, err
		}
		if len(ancestors) > 0 {
			parent = &ancestors[0]
		}
	}
	return comparisons.Compare(ctx, lifetime, compare.New{
		ID: id, Started: started, Who: who, Project: project, IssueKey: ask.Owner.IssueKey, ArtifactID: ask.Owner.ArtifactID, Parent: parent,
		Question: ask.Question, Options: ask.Options, AskedOf: ask.AskedOf,
		Viewer: viewer, ViewerNow: viewerNow,
	})
}

func (a *Asks) tieComparison(ctx context.Context, tx store.Tx, ask NewAsk, askID string, who model.Actor) *compare.Tied {
	comparisons := a.Server.Comparisons(ask.Compared.ID)
	tied, err := comparisons.TieToAsk(ctx, tx, compare.Tie{
		Comparison: ask.Compared.ID, Force: ask.Compared.Force, Unread: ask.Compared.Unread, Ask: askID, Who: who,
		IssueKey: ask.Owner.IssueKey, ArtifactID: ask.Owner.ArtifactID, AskedOf: ask.AskedOf,
		Project: func(ctx context.Context, tx store.Tx) (string, error) {
			return a.Reads.In(tx).OwnerProject(ctx, ask.Owner.IssueKey, ask.Owner.ArtifactID)
		},
	})
	if err != nil {
		comparisons.Log.WarnContext(ctx, "dispatch: could not tie an ask comparison to its question", "ask", askID, "error", err)
		return nil
	}
	return tied
}
