package projection

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func lineEntry(part record.LinePart, kind record.LineKind, place int, holds bool, tree string) record.LineEntry {
	return record.LineEntry{Issue: record.Issue{Key: "LEGION-1", Tree: tree, Rank: "N", Priority: record.P1},
		Kind: kind, Band: "P1", Priority: record.P1, Part: part, PartPlace: place, Holds: holds}
}

func TestWaitingLineReasonNamesTheMembersPlaceInWords(t *testing.T) {
	cameBack := time.Date(2026, 11, 10, 15, 11, 32, 0, time.UTC)
	answeredAt := time.Date(2026, 11, 10, 17, 8, 0, 0, time.UTC)
	since := func(entry record.LineEntry, at time.Time) record.LineEntry {
		entry.Since = at
		return entry
	}
	for _, tc := range []struct {
		name           string
		entry          record.LineEntry
		partLength     int
		returnedLength int
		want           string
	}{
		{
			name:           "an owed start in the returned part",
			entry:          since(lineEntry(record.PartReturned, record.LineReturning, 2, false, "LEGION-10"), cameBack),
			partLength:     7,
			returnedLength: 7,
			want: "Its work came back at 2026-11-10T15:11:32Z. It waits at P1, its own priority. It is 2nd of 7 issues at P1 whose work came back, " +
				"and they take the free slots before the issues at P1 that have not started.",
		},
		{
			name:           "an answered root in the returned part",
			entry:          since(lineEntry(record.PartReturned, record.LineAnswered, 3, false, "LEGION-10"), answeredAt),
			partLength:     7,
			returnedLength: 7,
			want: "A person answered it, and its work came back at 2026-11-10T17:08:00Z. " +
				"It waits at P1, its own priority. It is 3rd of 7 issues at P1 whose work came back, and they take the free slots before the issues at P1 that have not started.",
		},
		{
			name:           "a tree root's own first phase in the returned part",
			entry:          since(lineEntry(record.PartReturned, record.LineFirstPhase, 1, false, "LEGION-10"), cameBack),
			partLength:     7,
			returnedLength: 7,
			want: "Its first phase starts at 2026-11-10T15:11:32Z. It waits at P1, its own priority. It is 1st of 7 issues at P1 whose work came back, " +
				"and they take the free slots before the issues at P1 that have not started.",
		},
		{
			name:           "a queued root in the starting part",
			entry:          lineEntry(record.PartStarting, record.LineQueuedRoot, 4, false, "LEGION-20"),
			partLength:     18,
			returnedLength: 7,
			want: "It has not started. It waits at P1, its own priority. It is 4th of 18 issues at P1 that have not started, in Dispatch's delivery rank, " +
				"and 7 issues at P1 whose work came back stand ahead of all of them.",
		},
		{
			name: "a started issue waiting on another issue in the returned part",
			entry: func() record.LineEntry {
				entry := since(lineEntry(record.PartReturned, record.LineWaitingOnIssue, 2, false, "LEGION-10"), cameBack)
				entry.Waits = []string{"LEGION-7", "LEGION-8"}
				return entry
			}(),
			partLength:     3,
			returnedLength: 3,
			want: "It gave its admission slot back to wait on LEGION-7, LEGION-8 at 2026-11-10T15:11:32Z. " +
				"It waits at P1, its own priority. It is 2nd of 3 issues at P1 whose work came back. The promotion passes over it while that wait lasts, " +
				"and after the wait it takes a free slot again by itself.",
		},
		{
			name:           "a started issue whose wait on another issue has ended",
			entry:          since(lineEntry(record.PartReturned, record.LineWaitingOnIssue, 1, false, "LEGION-10"), cameBack),
			partLength:     1,
			returnedLength: 1,
			want: "It gave its admission slot back to wait on another issue at 2026-11-10T15:11:32Z, and that wait has ended. " +
				"It waits at P1, its own priority. It is 1st of 1 issue at P1 whose work came back, and it takes the free slots before the issues at P1 that have not started.",
		},
		{
			name:           "an answered holder of the returned part",
			entry:          since(lineEntry(record.PartReturned, record.LineAnswered, 1, true, "LEGION-10"), answeredAt),
			partLength:     7,
			returnedLength: 7,
			want: "A person answered it, and its work came back at 2026-11-10T17:08:00Z. " +
				"It waits at P1, its own priority. It is 1st of 7 issues at P1 whose work came back. It already holds its admission slot, " +
				"so it resumes at the next pass whatever the cap says.",
		},
		{
			name:           "a queued root holding a slot",
			entry:          lineEntry(record.PartStarting, record.LineQueuedRoot, 4, true, "LEGION-20"),
			partLength:     18,
			returnedLength: 7,
			want: "It has not started. It waits at P1, its own priority. It is 4th of 18 issues at P1 that have not started, in Dispatch's delivery rank. " +
				"It already holds its admission slot, so it resumes at the next pass whatever the cap says.",
		},
		{
			name:           "the eleventh of its part",
			entry:          since(lineEntry(record.PartReturned, record.LineReturning, 11, false, "LEGION-10"), cameBack),
			partLength:     13,
			returnedLength: 13,
			want: "Its work came back at 2026-11-10T15:11:32Z. It waits at P1, its own priority. It is 11th of 13 issues at P1 whose work came back, " +
				"and they take the free slots before the issues at P1 that have not started.",
		},
		{
			name:           "the twelfth of its part",
			entry:          lineEntry(record.PartStarting, record.LineQueuedRoot, 12, false, "LEGION-20"),
			partLength:     21,
			returnedLength: 2,
			want: "It has not started. It waits at P1, its own priority. It is 12th of 21 issues at P1 that have not started, in Dispatch's delivery rank, " +
				"and 2 issues at P1 whose work came back stand ahead of all of them.",
		},
		{
			name:           "the one issue of the returned part",
			entry:          since(lineEntry(record.PartReturned, record.LineReturning, 1, false, "LEGION-10"), cameBack),
			partLength:     1,
			returnedLength: 1,
			want: "Its work came back at 2026-11-10T15:11:32Z. It waits at P1, its own priority. It is 1st of 1 issue at P1 whose work came back, " +
				"and it takes the free slots before the issues at P1 that have not started.",
		},
		{
			name:           "the one issue of the starting part, behind one issue whose work came back",
			entry:          lineEntry(record.PartStarting, record.LineQueuedRoot, 1, false, "LEGION-20"),
			partLength:     1,
			returnedLength: 1,
			want: "It has not started. It waits at P1, its own priority. It is 1st of 1 issue at P1 that has not started, in Dispatch's delivery rank, " +
				"and 1 issue at P1 whose work came back stands ahead of all of them.",
		},
		{
			name:           "a starting member with the returned part empty",
			entry:          lineEntry(record.PartStarting, record.LineQueuedRoot, 4, false, "LEGION-20"),
			partLength:     18,
			returnedLength: 0,
			want:           "It has not started. It waits at P1, its own priority. It is 4th of 18 issues at P1 that have not started, in Dispatch's delivery rank.",
		},
		{
			name:           "an owed start with no moment",
			entry:          lineEntry(record.PartReturned, record.LineReturning, 2, false, "LEGION-10"),
			partLength:     7,
			returnedLength: 7,
			want:           "Its work came back. It waits at P1, its own priority. It is 2nd of 7 issues at P1 whose work came back, and they take the free slots before the issues at P1 that have not started.",
		},
		{
			name:           "an answered root with no moment",
			entry:          lineEntry(record.PartReturned, record.LineAnswered, 3, false, "LEGION-10"),
			partLength:     7,
			returnedLength: 7,
			want: "A person answered it, and its work came back. It waits at P1, its own priority. It is 3rd of 7 issues at P1 whose work came back, " +
				"and they take the free slots before the issues at P1 that have not started.",
		},
		{
			name:           "a tree root's own first phase with no moment",
			entry:          lineEntry(record.PartReturned, record.LineFirstPhase, 1, false, "LEGION-10"),
			partLength:     7,
			returnedLength: 7,
			want: "Its first phase starts. It waits at P1, its own priority. It is 1st of 7 issues at P1 whose work came back, " +
				"and they take the free slots before the issues at P1 that have not started.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := waitingLineReason(tc.entry, tc.partLength, tc.returnedLength); got != tc.want {
				t.Fatalf("waitingLineReason = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestWaitingLineReasonCountsNothingBeyondItsOwnEntry(t *testing.T) {
	cameBack := time.Date(2026, 11, 10, 15, 11, 32, 0, time.UTC)
	returned := record.LineEntry{Issue: record.Issue{Key: "LEGION-12", Tree: "LEGION-10", Rank: "O", Priority: record.P1},
		Kind: record.LineReturning, Band: "P1", Priority: record.P1, Part: record.PartReturned, PartPlace: 2, Since: cameBack}
	starting := record.LineEntry{Issue: record.Issue{Key: "LEGION-11", Tree: "LEGION-10", Rank: "N", Priority: record.P1},
		Kind: record.LineFirstPhase, Band: "P1", Priority: record.P1, Part: record.PartStarting, PartPlace: 1}
	if got, want := waitingLineReason(returned, 3, 2), "Its work came back at 2026-11-10T15:11:32Z. "+
		"It waits at P1, its own priority. It is 2nd of 3 issues at P1 whose work came back, and they take the free slots before the issues at P1 that have not started."; got != want {
		t.Fatalf("the returned member's reason = %q, want %q", got, want)
	}
	if got, want := waitingLineReason(starting, 2, 3), "It has not started. It waits at P1, its own priority. It is 1st of 2 issues at P1 that have not started, "+
		"in Dispatch's delivery rank, and 3 issues at P1 whose work came back stand ahead of all of them."; got != want {
		t.Fatalf("the starting member's reason = %q, want %q", got, want)
	}
	moved := returned
	moved.PartPlace = 3
	if got := waitingLineReason(moved, 4, 2); !strings.Contains(got, "It waits at P1, its own priority. It is 3rd of 4 issues at P1 whose work came back") {
		t.Fatalf("the moved member's reason = %q, want its own place of its own part", got)
	}
	behind := starting
	behind.PartPlace = 2
	if got := waitingLineReason(behind, 5, 1); !strings.Contains(got, "It waits at P1, its own priority. It is 2nd of 5 issues at P1 that have not started") ||
		!strings.Contains(got, "and 1 issue at P1 whose work came back stands ahead of all of them.") {
		t.Fatalf("the moved member's reason = %q, want its own place and the one issue ahead of its part", got)
	}
	for place, want := range map[int]string{
		21: "21st", 22: "22nd", 23: "23rd", 101: "101st", 111: "111th", 112: "112th", 113: "113th",
	} {
		if got := englishOrdinal(place); got != want {
			t.Errorf("englishOrdinal(%d) = %q, want %q", place, got, want)
		}
	}
}
