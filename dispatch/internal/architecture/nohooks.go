//go:build !testhooks

package architecture

import "github.com/jackc/pgx/v5"

type importerHooks struct{}

func (*importerHooks) runAfterCalledAt() {}

func (*importerHooks) runAfterFlightTaken() {}

func (*importerHooks) runAfterSyncRefusal() {}

func (*importerHooks) runAfterRead(*readClaim, error) {}

func (*importerHooks) runAfterSourcesLocked(pgx.Tx) {}
