package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// TestCandidateReleaseCLIBuildAndRun exercises the real legion-sim binary across
// pre-first-part candidate release records, named in-part admission policies,
// recorded runs, missing rank-state refusal, retained rank-decision run, and
// unknown/disagreeing build refusals.
func TestCandidateReleaseCLIBuildAndRun(t *testing.T) {
	t.Parallel()
	binary := buildLegionSim(t)

	writeRawFixture := func(t *testing.T, partRule, partCommit string) string {
		t.Helper()
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "events"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, "carried"), 0o755); err != nil {
			t.Fatal(err)
		}
		logLines := []string{
			// Native slot evidence establishes work at the reach. Its later release must
			// not erase that anchor or bypass build-specific inference for the step.
			`{"time":"2001-03-05T09:00:00Z","level":"INFO","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`,
			`{"time":"2001-03-05T09:05:00Z","level":"INFO","msg":"admission: slot released","issue":"ACME-1","slots":0,"cap":4}`,
			`{"time":"2001-03-05T09:30:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"admitted","to":"step","trigger":"gate_opened","status":"in_progress"}`,
			`{"time":"2001-03-05T09:40:00Z","level":"INFO","msg":"supervise: a turn started","claim":"legion-acme-acme-1-implementer","generation":1}`,
			`{"time":"2001-03-05T09:50:00Z","level":"INFO","msg":"supervise: a turn ended","claim":"legion-acme-acme-1-implementer","generation":1}`,
			`{"time":"2001-03-05T10:30:00Z","level":"INFO","msg":"legion daemon started","project":"ACME","admissionCap":4}`,
			`{"time":"2001-03-05T10:45:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"step","to":"accepting","trigger":"review_approved","status":"in_progress"}`,
			`{"time":"2001-03-05T11:00:00Z","level":"INFO","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-1","status":"done"}`,
		}
		logBytes := []byte(strings.Join(logLines, "\n") + "\n")
		evBytes := []byte(`{"id":1,"seq":1,"issue_key":"ACME-1","project":"ACME","type":"issue.created","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T07:00:00Z","payload":{"status":"todo","parent":"","labels":["legion"],"changed":["status","labels"]}}` + "\n")
		gateBytes := []byte(`{"sourceSha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","line":{"time":"2001-03-05T08:00:00Z","msg":"workflow: design gate registered","issue":"ACME-1","artifact":"art-spec","version":1,"open":true,"changes_requested":false,"step":"spec","gated_steps":["spec"]}}` + "\n")
		if err := os.WriteFile(filepath.Join(dir, "log.jsonl"), logBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "events", "ACME-1.jsonl"), evBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "carried", "gates.jsonl"), gateBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		shaHex := func(b []byte) string {
			s := sha256.Sum256(b)
			return hex.EncodeToString(s[:])
		}
		manifest := fmt.Sprintf(`{"format":1,"project":"ACME","from":"2001-03-05T10:00:00Z","to":"2001-03-05T12:00:00Z","before":"1h","tickInterval":"5m","parts":[{"start":"2001-03-05T10:30:00Z","release":%q,"commit":%q,"rule":%q}],"files":{"log.jsonl":%q,"events/ACME-1.jsonl":%q,"carried/gates.jsonl":%q}}`,
			partRule, partCommit, partRule, shaHex(logBytes), shaHex(evBytes), shaHex(gateBytes))
		if err := os.WriteFile(filepath.Join(dir, "raw.json"), []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	writeRecord := func(t *testing.T, commits ...string) (string, string) {
		t.Helper()
		builds := make([]string, len(commits))
		for i, c := range commits {
			builds[i] = fmt.Sprintf(`{"commit":%q}`, c)
		}
		body := []byte(fmt.Sprintf(`{"spans":[{"from":"2001-03-05T06:00:00Z","to":"2001-03-05T10:30:00Z","daemon":"running","builds":[%s],"evidence":["neutral test record"]}]}`, strings.Join(builds, ",")))
		path := filepath.Join(t.TempDir(), "releases.json")
		if err := os.WriteFile(path, body, 0o644); err != nil {
			t.Fatal(err)
		}
		s := sha256.Sum256(body)
		return path, hex.EncodeToString(s[:])
	}

	const (
		c39  = "0101acdfdd582af9e4ff787b145b7335effe893a"
		c108 = "9d1aabcf25c5a5a043e67941ccbccdbbfd6d53fb"
	)

	// 1. Pre-first-part 9d1aabcf + in-part legion-v26.108.2 builds cleanly and runs under legion-v26.108.2.
	rawDir := writeRawFixture(t, "legion-v26.108.2", c108)
	recPath, recSHA := writeRecord(t, c108)
	winPath := filepath.Join(t.TempDir(), "window.json.gz")
	runLegionSim(t, binary, "build", "--raw", rawDir, "--out", winPath, "--release-record", recPath, "--release-record-sha256", recSHA)

	w, _, err := window.Read(winPath, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(w.Unreadable) != 0 {
		t.Fatalf("clean 9d1aabcf build had unreadable inputs: %+v", w.Unreadable)
	}
	reach := w.From.Add(-time.Hour)
	timeline := w.Issues["ACME-1"].Timeline
	if !slices.ContainsFunc(timeline.Slots, func(s window.SlotSpan) bool {
		return !s.Inferred && !s.Unknown && s.Start.Equal(reach) && s.End.Equal(reach.Add(5*time.Minute))
	}) {
		t.Fatalf("initial native slot evidence was lost: %+v", timeline.Slots)
	}
	if !slices.ContainsFunc(timeline.Segments, func(s window.WorkSegment) bool {
		return s.Phase == "admitted" && s.Start.Equal(reach)
	}) || !slices.ContainsFunc(timeline.Segments, func(s window.WorkSegment) bool {
		return s.Phase == "step" && s.Start.Equal(reach.Add(30*time.Minute)) && s.Start.Before(w.Parts[0].From)
	}) {
		t.Fatalf("want native initial admitted work and pre-first-part step work: %+v", timeline.Segments)
	}
	runOut := runLegionSim(t, binary, "run", "--window", winPath, "--admission", "legion-v26.108.2", "--merge", "recorded", "--priority", "priority-first", "--seed", "1", "--json")
	var report sim.Report
	if err := json.Unmarshal([]byte(runOut), &report); err != nil {
		t.Fatalf("decode run JSON: %v\n%s", err, runOut)
	}
	if report.Rules[sim.Admission] != "legion-v26.108.2" {
		t.Fatalf("report admission rule = %q, want legion-v26.108.2", report.Rules[sim.Admission])
	}

	// 2. Running legion-v26.134.1 without retained rank state fails cleanly (no priority-first fallback),
	// and succeeds when a neutral retained rank decision is supplied.
	noRankWin := filepath.Join(t.TempDir(), "norank.json.gz")
	wNoRank := w
	wNoRank.Issues = map[string]*window.Issue{
		"ACME-1": w.Issues["ACME-1"],
		"ACME-2": {
			Key:     "ACME-2",
			Project: "ACME",
			Status:  []window.StatusAt{{At: w.From, Status: "todo"}},
			Labels:  []window.LabelsAt{{At: w.From, Labels: []string{"legion"}}},
			Timeline: window.IssueTimeline{
				Segments: []window.WorkSegment{{Phase: "planning", Start: w.From, End: w.To, EndedBy: "move"}},
				Leaves:   []window.Leave{{At: w.To, Status: "done"}},
			},
		},
	}
	if _, _, err := window.Write(noRankWin, wNoRank); err != nil {
		t.Fatal(err)
	}
	failOut, code := runLegionSimFailing(t, binary, "run", "--window", noRankWin, "--admission", "legion-v26.134.1", "--merge", "recorded", "--priority", "priority-first", "--seed", "1")
	if code == 0 || !strings.Contains(failOut, "missing-rank-state") {
		t.Fatalf("legion-v26.134.1 without RankReads exited %d with %q; want non-zero missing-rank-state", code, failOut)
	}

	withRankWin := filepath.Join(t.TempDir(), "withrank.json.gz")
	wWithRank := wNoRank
	wWithRank.RankReads = []window.RankRead{{
		From: w.From, Evidence: "neutral retained rank decision",
		Decision: &window.RankDecision{
			Project:     "ACME",
			Setting:     "priority_first",
			Bands:       []window.RankBand{{Band: "none", Starting: []string{"ACME-2"}}},
			First:       "ACME-2",
			Holders:     []window.RankHolder{{Issue: "ACME-1", BelowFirst: false}},
			Waiting:     []string{"ACME-2"},
			ReadAt:      w.From,
			RequestedAt: w.From,
		},
	}}
	if _, _, err := window.Write(withRankWin, wWithRank); err != nil {
		t.Fatal(err)
	}
	rankOut := runLegionSim(t, binary, "run", "--window", withRankWin, "--admission", "legion-v26.134.1", "--merge", "recorded", "--priority", "priority-first", "--seed", "1", "--json")
	var rankReport sim.Report
	if err := json.Unmarshal([]byte(rankOut), &rankReport); err != nil {
		t.Fatalf("decode rank run JSON: %v\n%s", err, rankOut)
	}
	if !slices.Contains(rankReport.RecordedChoices, sim.RecordedChoice{Choice: "rankSource", Value: "dispatch-decision"}) {
		t.Fatalf("rank run RecordedChoices = %+v; want rankSource=dispatch-decision", rankReport.RecordedChoices)
	}

	// 3. Unknown build and disagreeing candidates [0101acdf, 9d1aabcf] on step record explicit unreadable inputs.
	for _, row := range []struct {
		name    string
		commits []string
		want    string
	}{
		{name: "unknown build", commits: []string{strings.Repeat("e", 40)}, want: "unread candidate build"},
		{name: "disagreeing candidates on step", commits: []string{c39, c108}, want: "has no step phase"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rp, rs := writeRecord(t, row.commits...)
			out := filepath.Join(t.TempDir(), "out.json.gz")
			runLegionSim(t, binary, "build", "--raw", rawDir, "--out", out, "--release-record", rp, "--release-record-sha256", rs)
			built, _, err := window.Read(out, "")
			if err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(built.Unreadable, func(u window.UnreadableInput) bool {
				return strings.Contains(u.Reason+" "+u.Detail, row.want)
			}) {
				t.Fatalf("%s unreadable = %+v; want substring %q", row.name, built.Unreadable, row.want)
			}
		})
	}
}
