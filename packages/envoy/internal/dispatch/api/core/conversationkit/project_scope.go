package conversationkit

import (
	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
)

// isRowID says that value is an id in a spelling that a query may take as it stands. uuid.Parse
// also takes a URN and any two characters around an id, and PostgreSQL refuses both.
func isRowID(value string) bool {
	_, err := uuid.Parse(value)
	_, stored := access.CanonicalID(value)
	return err == nil && stored
}
