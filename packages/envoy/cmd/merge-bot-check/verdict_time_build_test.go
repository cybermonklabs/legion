package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

func verdictRecordWithBuildDeparture(t *testing.T, built *time.Time) verdictTimeRecord {
	t.Helper()
	r := verdictRecordWithManifest(t, "pass")
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"stagings_started", "stagings_ended"} {
		for _, s := range raw[key].([]any) {
			staging := s.(map[string]any)
			staging["left"] = []any{map[string]any{"number": 13, "head": "h13a", "reason": "conflict"}}
			if built != nil {
				staging["built_at"] = built.Format(time.RFC3339Nano)
			}
		}
	}
	if data, err = json.Marshal(raw); err != nil {
		t.Fatal(err)
	}
	var out verdictTimeRecord
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// A member that the build of its staging left out started in the staging's group and ended in it
// at the build. Both are events that can change its verdict, so the check times both, and a
// captured one missing from its timing inputs fails it.
func TestVerdictTimeTimesTheGroupOfAMemberTheBuildLeftOut(t *testing.T) {
	t.Parallel()
	built := verdictDayAt("17:00").Add(time.Second)
	staging := "0193a6f0-0000-7000-8000-000000000001"
	r := verdictRecordWithBuildDeparture(t, &built)
	for _, e := range []struct {
		kind    string
		at      time.Time
		decided time.Duration
	}{
		{"group_started", verdictDayAt("17:00"), 2 * time.Second},
		{"group_ended", built, 3 * time.Second},
	} {
		decided := e.at.Add(e.decided)
		r.Decisions = append(r.Decisions, journalRow{Number: 13, Head: "h13a", Kind: e.kind, Source: "dispatch", SourceID: staging, EventAt: e.at, DecidedAt: &decided})
		r.SourceManifest = append(r.SourceManifest, verdictManifestEvent{Source: "dispatch", Kind: e.kind, SourceID: staging, Number: 13, Head: "h13a", At: e.at})
	}
	out := checkVerdictTime(&r, options{})
	if len(out.unknown) != 0 || len(out.failures) != 0 {
		t.Fatalf("a build departure's group events: failures %v, unknown %v; want a pass", out.failures, out.unknown)
	}

	late := r
	late.Decisions = slices.DeleteFunc(slices.Clone(r.Decisions), func(row journalRow) bool { return row.Number == 13 && row.Kind == "group_ended" })
	out = checkVerdictTime(&late, options{})
	if !slices.ContainsFunc(out.failures, func(f string) bool { return strings.Contains(f, "no journal row for dispatch group_ended of #13") }) {
		t.Fatalf("a build departure with no group_ended row: failures %v, unknown %v; want its missing row", out.failures, out.unknown)
	}
}

// A staging that reports a build departure but no build time leaves the time of that departure's
// group end unread, which fails the check as any unread time does.
func TestVerdictTimeFailsABuildDepartureWithNoBuildTime(t *testing.T) {
	t.Parallel()
	r := verdictRecordWithBuildDeparture(t, nil)
	out := checkVerdictTime(&r, options{})
	const want = "the time of the build of group 0193a6f0-0000-7000-8000-000000000001 cannot be read"
	if !slices.Contains(out.failures, want) {
		t.Fatalf("a build departure with no build time: failures %v, unknown %v; want %q", out.failures, out.unknown, want)
	}
}

// A staging that started the day before and has not ended is in neither the stagings by start
// day nor those by end day. Its build on the day ends the group of each member it left out, so the
// check reads it from the stagings by build day and times that group end.
func TestVerdictTimeTimesTheGroupEndOfAnOvernightBuild(t *testing.T) {
	t.Parallel()
	built := verdictDayAt("01:00")
	staging := "0193a6f0-0000-7000-8000-0000000000b1"
	r := verdictRecordWithManifest(t, "pass")
	r.StagingsBuilt = append(r.StagingsBuilt, stagingSpan{ID: staging, StartedAt: verdictDayAt("00:00").Add(-2 * time.Hour), BuiltAt: &built,
		Members: []pullHead{{Number: 12, Head: "h12a"}}, Left: []pullHead{{Number: 13, Head: "h13a"}}})
	decided := built.Add(3 * time.Second)
	r.Decisions = append(r.Decisions, journalRow{Number: 13, Head: "h13a", Kind: "group_ended", Source: "dispatch", SourceID: staging, EventAt: built, DecidedAt: &decided})
	r.SourceManifest = append(r.SourceManifest, verdictManifestEvent{Source: "dispatch", Kind: "group_ended", SourceID: staging, Number: 13, Head: "h13a", At: built})
	out := checkVerdictTime(&r, options{})
	if len(out.unknown) != 0 || len(out.failures) != 0 {
		t.Fatalf("the group end of an overnight build: failures %v, unknown %v; want a pass", out.failures, out.unknown)
	}

	late := r
	late.Decisions = slices.DeleteFunc(slices.Clone(r.Decisions), func(row journalRow) bool { return row.SourceID == staging })
	out = checkVerdictTime(&late, options{})
	if !slices.ContainsFunc(out.failures, func(f string) bool { return strings.Contains(f, "no journal row for dispatch group_ended of #13") }) {
		t.Fatalf("an overnight build with no group_ended row: failures %v, unknown %v; want its missing row", out.failures, out.unknown)
	}

	unread := r
	unread.StagingsBuilt = nil
	out = checkVerdictTime(&unread, options{})
	if !slices.ContainsFunc(out.failures, func(f string) bool { return strings.Contains(f, "stagings by build day unread") }) {
		t.Fatalf("a record with no read of the stagings by build day: failures %v, unknown %v; want that read named", out.failures, out.unknown)
	}
}
