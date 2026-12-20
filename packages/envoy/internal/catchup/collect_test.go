//go:build natslive

package catchup

import (
	"testing"
	"time"
)

// A retirement is dated by its record, or, once a pass proves ENVOY_NOTIFICATIONS no longer holds
// it, by one of two readings: the head key's own last message older than the deletion age, or the
// stream's first sequence above restored_through + 1 of its latest restore, restored_through
// counting as 0 with no recovery record. A record the pass neither found nor proved gone, which a
// read may have answered "no message" for, dates it by the first reading alone. Otherwise the head
// waits. One row for each line of the state table "how a pass dates a retirement in force".
func TestARetirementIsDatedByItsRecordOrByOneOfTwoReadings(t *testing.T) {
	const deleteAge = 72 * time.Hour
	now := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	young, old := now.Add(-71*time.Hour), now.Add(-73*time.Hour)
	for _, row := range []struct {
		name   string
		dating retirementDating
		passed bool
	}{
		{"record held, stored 72 hours ago or less", retirementDating{record: now.Add(-deleteAge), headWritten: old, firstSeq: 500, restoredThrough: 10}, false},
		{"record held, stored more than 72 hours ago", retirementDating{record: old, headWritten: young, firstSeq: 1, restoredThrough: 10}, true},
		{"record gone, head key's last message more than 72 hours old", retirementDating{gone: true, headWritten: old, firstSeq: 1, restoredThrough: 10}, true},
		{"record gone, head key's last message exactly 72 hours old", retirementDating{gone: true, headWritten: now.Add(-deleteAge), firstSeq: 1, restoredThrough: 10}, false},
		{"record gone, head key young, first sequence above restored_through + 1", retirementDating{gone: true, headWritten: young, firstSeq: 12, restoredThrough: 10}, true},
		{"record gone, head key young, first sequence at restored_through + 1", retirementDating{gone: true, headWritten: young, firstSeq: 11, restoredThrough: 10}, false},
		{"record gone, head key young, first sequence below restored_through + 1", retirementDating{gone: true, headWritten: young, firstSeq: 3, restoredThrough: 10}, false},
		{"record gone, no recovery record, head key young, first sequence above 1", retirementDating{gone: true, headWritten: young, firstSeq: 2}, true},
		{"record gone, no recovery record, head key young, first sequence 1", retirementDating{gone: true, headWritten: young, firstSeq: 1}, false},
		{"record not found, head key's last message more than 72 hours old", retirementDating{headWritten: old, firstSeq: 12, restoredThrough: 10}, true},
		{"record not found, head key young, first sequence above restored_through + 1", retirementDating{headWritten: young, firstSeq: 12, restoredThrough: 10}, false},
		{"record not found, no recovery record, head key young, first sequence above 1", retirementDating{headWritten: young, firstSeq: 2}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			if passed := row.dating.passed(now, deleteAge); passed != row.passed {
				t.Errorf("%+v passed = %v, want %v", row.dating, passed, row.passed)
			}
		})
	}
}
