package main

import (
	"bytes"
	"strconv"
	"testing"
)

func TestWriterReplayIdentity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		fixture string
		check   string
	}{
		{"interval-pass", "merge-bot"},
		{"non-legion-pass", "queue approval"},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			t.Parallel()
			for _, control := range []struct {
				name string
				edit func(*writerRecord)
				code int
				text string
			}{
				{"recorded-identity", func(*writerRecord) {}, 0, "under " + tc.check + " success"},
				{"no-standing-success", func(r *writerRecord) { r.Checks[sha("a107")] = []writerCheckRun{} }, 1, "no " + tc.check + " success"},
				{"other-app-success", func(r *writerRecord) { r.Checks[sha("a107")][0].App.ID = 404 }, 1, "no " + tc.check + " success"},
				{"other-check-success", func(r *writerRecord) { r.Checks[sha("a107")][0].Name = "alternate approval" }, 1, "no " + tc.check + " success"},
				{"historical-identity-missing", func(r *writerRecord) { r.Target = nil }, 3, "writer target was not recorded"},
			} {
				t.Run(control.name, func(t *testing.T) {
					t.Parallel()
					r := readFixture[writerRecord](t, "writer", tc.fixture)
					control.edit(&r)
					code, text := runWriter(t, r)
					checkResult(t, fixtureCase{control.name, control.code, control.text}, code, text)
				})
			}
		})
	}
}

func TestWriterRejectsIdentityOverrideOnReplay(t *testing.T) {
	t.Parallel()
	r := readFixture[writerRecord](t, "writer", "non-legion-pass")
	code, text := runWriter(t, r, "--merge-bot-app-id", "5341240")
	checkResult(t, fixtureCase{"different App", 3, "--merge-bot-app-id"}, code, text)
}

func TestWriterReplayRejectsADifferentRef(t *testing.T) {
	t.Parallel()
	r := readFixture[writerRecord](t, "writer", "day-pass")
	code, text := runWriter(t, r, "--main-ref=HEAD@{10 minutes ago}")
	t.Logf("exit %d: %s", code, text)
	checkResult(t, fixtureCase{"different ref", 3, `UNKNOWN: --main-ref="HEAD@{10 minutes ago}" differs from recorded "origin/main"`}, code, text)
}

func TestWriterLiveRequiresIdentity(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"writer", "--repo", "example/gadgets", "--day", "2026-12-22"}, &stdout, &stderr)
	checkResult(t, fixtureCase{"missing live identity", 2, "--ruleset-id"}, code, stdout.String()+stderr.String())
}

// TestWriterLegacyDayReplay replays a record from before the writer target was recorded: the day
// fixture with its target taken out. The flags must supply the operator, and name themselves when
// they do not.
func TestWriterLegacyDayReplay(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		flags []string
		code  int
		text  string
	}{
		{"flags supply the target", writerTargetFlags(legionWriter), 0, legionWriter.Branch + ": 3 commits on 2026-12-22"},
		{"no flags", nil, 3, "the record holds no writer target, so its replay needs --branch, --ruleset-id, --merge-bot-app-id, --merge-bot-check, --bot-login and --bot-user-id"},
		{"flags stop at the ruleset", []string{"--branch", legionWriter.Branch, "--ruleset-id", strconv.FormatInt(legionWriter.RulesetID, 10)}, 3, "--merge-bot-app-id must be a positive GitHub App ID"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := readFixture[writerRecord](t, "writer", "day-pass")
			r.Target = nil
			code, text := runWriter(t, r, tc.flags...)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.text}, code, text)
		})
	}
}
