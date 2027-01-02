//go:build testhooks

package issuekit

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

// What the tests of asks alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func NewReasoningPointerForTest(f core.ReasoningPointerFieldsForTest) *ReasoningPointer {
	return &ReasoningPointer{Action: f.Action, Issue: f.Issue, Pointer: f.Pointer}
}

func ReasoningNodeAttributesForTest(v *ReasoningNode) *graphstore.Attributes { return &v.Attributes }

func ReasoningNodeIdForTest(v *ReasoningNode) string { return v.Id }

func ReasoningNodeKindForTest(v *ReasoningNode) string { return v.Type.Kind() }

func ReasoningNodeTuplesForTest(v *ReasoningNode) *[]graphstore.Tuple { return &v.Tuples }

func WriteReasoningPointerForTest(ctx context.Context, tx pgx.Tx, write ReasoningPointer) error {
	return WriteReasoningPointer(ctx, tx, graphstore.Writing(ctx, tx), write)
}
