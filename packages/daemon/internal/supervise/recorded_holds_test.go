package supervise

import (
	"slices"
	"testing"
)

func TestASessionFileEndingInDotNamesNoFileName(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		file string
		want []Hold
	}{
		{"/state/sessions/2026-11-17T00-00-00-000Z_ses_x.jsonl/..", []Hold{{HoldSessionID, "ses_x"}}},
		{"/state/sessions/2026-11-17T00-00-00-000Z_ses_x.jsonl/.", []Hold{{HoldSessionID, "ses_x"}}},
		{"/state/sessions/2026-11-17T00-00-00-000Z_ses_x.jsonl", []Hold{
			{HoldSessionID, "ses_x"}, {HoldFileName, "2026-11-17T00-00-00-000Z_ses_x.jsonl"}, {HoldFileID, "ses_x"},
		}},
	} {
		if got := RecordedHolds("ses_x", tc.file); !slices.Equal(got, tc.want) {
			t.Errorf("RecordedHolds(ses_x, %q) = %v, want %v", tc.file, got, tc.want)
		}
	}
}
