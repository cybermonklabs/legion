package main

import (
	"cmp"
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/graphstore"
	"github.com/cybermonklabs/legion/dispatch/poolguard"
)

func graphCopyWaitsOf(boot bootConfig) graphstore.StoreCopyWaits {
	return graphstore.StoreCopyWaits{
		First:      cmp.Or(boot.TableCopyInterval, 30*time.Second),
		Busy:       cmp.Or(boot.TableCopyInterval, 2*time.Second),
		Failed:     cmp.Or(boot.TableCopyInterval, time.Minute),
		Difference: cmp.Or(boot.TableCopyInterval, time.Hour),
		Older:      cmp.Or(boot.TableCopyInterval, 5*time.Second),
	}
}

func (startup *startupState) startGraphCopy() {
	startup.startTableCopy(jobGraphCopy, func() {
		graphstore.CopyStores(poolguard.WithTransactionTracking(startup.ctx), startup.database.Pool, graphCopyWaitsOf(startup.boot), slog.Default())
	})
}
