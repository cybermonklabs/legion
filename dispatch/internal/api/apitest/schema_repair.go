//go:build testhooks

package apitest

import (
	"context"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/dispatch/internal/docs"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc/pmdoctest/crafted"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

func AppendDeepChain(textLevel int) func(context.Context, *store.Store, string) error {
	return func(ctx context.Context, database *store.Store, artifactID string) error {
		return docs.AppendStoredChangeForTest(ctx, database, artifactID, func(transaction *crdt.Transaction, fragment *crdt.YXmlFragment) error {
			crafted.WriteDeepChain(transaction, fragment, textLevel, "deep")
			return nil
		})
	}
}
