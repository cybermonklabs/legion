//go:build unix && testhooks

package envoybus_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/privateprojects"
)

func TestSixtyLostEntriesRepairARestoreWhileOneProjectStaysLocked(t *testing.T) {
	t.Parallel()
	testSixtyLostEntries(t, func(writer *privateprojects.Writer) {
		writer.SetLockWaitForTest(500 * time.Millisecond)
	})
}
