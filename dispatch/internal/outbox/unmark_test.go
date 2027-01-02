package outbox

import (
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

func unmark(t *testing.T, database *store.Store, eventID int64) {
	t.Helper()
	storetest.ForgetRecipients(t, database, eventID)
}
