package access

import (
	"context"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// EveryReaderOf is a viewer that sees only what every reader of project sees, for a text that is stored once for all of
// them. As long as nobody is a limited member, that is what a full member sees who is in no other private project. After
// that it is what a limited member of this project alone sees.
func EveryReaderOf(ctx context.Context, q store.Queryer, project string) (model.Viewer, error) {
	var limited bool
	err := store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) error {
		return q.QueryRow(ctx, `select `+AnyLimitedMemberSQL).Scan(&limited)
	})
	if err != nil {
		return model.Viewer{}, fmt.Errorf("read whether a member is limited: %w", err)
	}
	if limited {
		return model.Viewer{Sees: []string{project}, Restricted: true, AnyPrivate: true}, nil
	}
	reader, err := RecordedViewer(ctx, q, model.Actor{})
	if !slices.Contains(reader.Sees, project) {
		reader.Sees = append(reader.Sees, project)
	}
	return reader, err
}
