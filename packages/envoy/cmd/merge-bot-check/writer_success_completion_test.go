package main

import "testing"

// The merge-bot success that let a pull request merge must have completed at or before the merge.
// #102 merged at 2026-12-22T02:00:05Z on check run 9102, posted at 02:00:01Z. A completion time
// before the run's own start is not a time the run completed at.
func TestWriterRequiresTheSuccessCompletedByTheMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		completed string
		code      int
		line      string
	}{
		{"completed-after-the-merge", "2026-12-22T02:00:09Z", 1,
			"FAIL: #102's merge-bot success (check run 9102) completed at 2026-12-22T02:00:09Z, after its merge at 2026-12-22T02:00:05Z"},
		{"no-completion-time", "", 3,
			"UNKNOWN: #102's merge-bot success (check run 9102) has no completion time, so whether it completed by its merge at 2026-12-22T02:00:05Z is unknown"},
		{"completed-at-the-merge", "2026-12-22T02:00:05Z", 0, "PASS: writer"},
		{"completed-before-it-started", "2026-12-22T02:00:00Z", 3,
			"UNKNOWN: #102's merge-bot success (check run 9102) completed at 2026-12-22T02:00:00Z, before it started at 2026-12-22T02:00:01Z, so when it completed cannot be read"},
		{"completed-as-it-started", "2026-12-22T02:00:01Z", 0, "PASS: writer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := readFixture[writerRecord](t, "writer", "interval-pass")
			gate := &r.Checks[sha("a102")][0]
			if gate.ID != 9102 || gate.Conclusion != "success" {
				t.Fatalf("the fixture's first check run at #102's head is %d (%s), want 9102 (success)", gate.ID, gate.Conclusion)
			}
			gate.CompletedAt = nil
			if tc.completed != "" {
				gate.CompletedAt = atp(tc.completed)
			}
			code, text := runWriter(t, r)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.line}, code, text)
		})
	}
}

// A day of the session's train_merges that is null or no list of times is unreadable, as an absent
// day is; an empty list is a day with no merge of the train.
func TestWriterReadsANullOrNonListTrainDayAsUnreadable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		day  any
		code int
		line string
	}{
		{"null-day", nil, 3, "UNKNOWN: the merge-bot session's record gives null for the train's merges on 2026-12-22, not a list of times"},
		{"text-day", "none", 3, `UNKNOWN: the merge-bot session's record gives "none" for the train's merges on 2026-12-22, not a list of times`},
		{"list-of-no-times", []any{"noon"}, 3, `UNKNOWN: the merge-bot session's record gives ["noon"] for the train's merges on 2026-12-22, not a list of times`},
		{"empty-day", []any{}, 0, "the train's merges on 2026-12-22, from the merge-bot session's record: none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := readFixture[map[string]any](t, "writer", "interval-pass")
			stackSet(r, tc.day, "session", "train_merges", "2026-12-22")
			code, text := replayRecord(t, "writer", r)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.line}, code, text)
			if tc.code != 0 && findings(text) != 1 {
				t.Errorf("%d findings, want only %q: %s", findings(text), tc.line, text)
			}
		})
	}
}
