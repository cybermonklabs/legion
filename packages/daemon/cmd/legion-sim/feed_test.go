package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

var feedFixture = filepath.Join("..", "..", "internal", "sim", "testdata", "windows", "merge-window.json")

func readFeedExport(t *testing.T, path string) (feedExport, []byte) {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var exported feedExport
	if err := json.Unmarshal(body, &exported); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("output permissions = %o, want 600", info.Mode().Perm())
	}
	return exported, body
}

func TestLegionSimFeedExportsPrivateMomentsAndFacts(t *testing.T) {
	t.Parallel()
	binary := buildLegionSim(t)
	dir := t.TempDir()
	inputSHA, _, err := window.SHA256(feedFixture)
	if err != nil {
		t.Fatal(err)
	}
	momentsPath := filepath.Join(dir, "moments.json")
	receipt := runLegionSim(t, binary, "feed", "--window", feedFixture, "--sha256", inputSHA, "--moments", "--out", momentsPath)
	exported, _ := readFeedExport(t, momentsPath)
	wantClocks := []string{"10:00:00", "10:25:00", "10:35:00", "11:10:00", "11:15:00", "11:20:00", "11:25:00"}
	var clocks []string
	for _, at := range exported.Moments {
		clocks = append(clocks, at.Format("15:04:05"))
	}
	if exported.Mode != "moments" || !slices.Equal(clocks, wantClocks) || len(exported.Views) != 0 || len(exported.Missing) == 0 || exported.WindowSHA256 != inputSHA || exported.WindowFormat != window.Format {
		t.Fatalf("moment export = %+v", exported)
	}
	if !slices.Equal(exported.Repositories, []string{"acme/repo-1"}) || exported.From == nil || exported.To == nil {
		t.Fatalf("moment selection = %+v", exported)
	}
	digest, _, err := window.SHA256(momentsPath)
	if err != nil {
		t.Fatal(err)
	}
	wantReceipt := fmt.Sprintf("feed moments: %d; out: %s; sha256: %s\n", len(wantClocks), momentsPath, digest)
	if receipt != wantReceipt {
		t.Fatalf("receipt = %q; want %q", receipt, wantReceipt)
	}
	atPath := filepath.Join(dir, "at.json")
	receipt = runLegionSim(t, binary, "feed", "--window", feedFixture, "--repository", "acme/repo-1", "--at", "2001-03-05T12:15:00+01:00", "--out", atPath)
	exported, first := readFeedExport(t, atPath)
	if exported.Mode != "at" || len(exported.Moments) != 0 || len(exported.Views) != 1 || exported.At == nil || exported.At.Format(time.RFC3339) != "2001-03-05T11:15:00Z" {
		t.Fatalf("at export = %+v", exported)
	}
	v := exported.Views[0]
	if len(v.PullRequests) != 2 || v.PullRequests[1].HeadSHA != "h0000004" || v.PullRequests[0].Queue.Member == nil || !*v.PullRequests[0].Queue.Member || len(v.MergeGroups) != 2 || len(v.Missing) == 0 {
		t.Fatalf("facts = %+v", v)
	}
	if strings.Contains(receipt, "h0000004") || strings.Contains(receipt, "acme/repo-1") || strings.Contains(receipt, "person-1") || strings.Contains(receipt, "ACME-1") {
		t.Fatalf("receipt exposed facts: %q", receipt)
	}
	secondPath := filepath.Join(dir, "at-again.json")
	runLegionSim(t, binary, "feed", "--window", feedFixture, "--at", "2001-03-05T11:15:00Z", "--out", secondPath)
	_, second := readFeedExport(t, secondPath)
	if !bytes.Equal(first, second) {
		t.Fatal("same request did not produce identical JSON")
	}
}

func TestLegionSimFeedSelectsTwoRepositories(t *testing.T) {
	t.Parallel()
	w, _, err := window.Read(feedFixture, "")
	if err != nil {
		t.Fatal(err)
	}
	w.Repositories["acme/repo-2"] = &window.Repository{BaseBranch: "main", BaseCommits: []window.BaseCommit{{Branch: "main", SHA: "second-base", At: w.From}}}
	w.Repositories["acme/repo-3"] = &window.Repository{BaseBranch: "main"}
	dir := t.TempDir()
	input := filepath.Join(dir, "window.json.gz")
	if _, _, err := window.Write(input, w); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "at.json")
	runLegionSim(t, buildLegionSim(t), "feed", "--window", input,
		"--repository", "acme/repo-2", "--repository", "acme/repo-1", "--repository", "acme/repo-2",
		"--at", "2001-03-05T11:15:00Z", "--out", out)
	exported, _ := readFeedExport(t, out)
	if len(exported.Views) != 2 || exported.Views[0].Repo != "acme/repo-1" || exported.Views[1].Repo != "acme/repo-2" || exported.Views[1].BaseSHA != "second-base" {
		t.Fatalf("selected views = %+v", exported.Views)
	}
}

func TestLegionSimFeedRefusesInvalidRequests(t *testing.T) {
	t.Parallel()
	binary := buildLegionSim(t)
	for _, row := range []struct {
		name string
		args []string
		code int
		says []string
	}{
		{"missing window", []string{"--moments"}, 2, []string{"--window"}},
		{"no mode", []string{"--window", feedFixture}, 2, []string{"--at", "--moments"}},
		{"both modes", []string{"--window", feedFixture, "--moments", "--at", "2001-03-05T11:15:00Z"}, 2, []string{"--at", "--moments"}},
		{"invalid time", []string{"--window", feedFixture, "--at", "not-a-time"}, 2, []string{"--at"}},
		{"empty time", []string{"--window", feedFixture, "--at", ""}, 2, []string{"--at"}},
		{"outside reach", []string{"--window", feedFixture, "--at", "2001-03-05T09:59:59Z"}, 2, []string{"outside input reach"}},
		{"unknown repository", []string{"--window", feedFixture, "--moments", "--repository", "acme/unknown"}, 2, []string{"acme/unknown"}},
		{"invalid hash", []string{"--window", feedFixture, "--moments", "--sha256", "not-a-hash"}, 1, []string{"sha256"}},
		{"wrong hash", []string{"--window", feedFixture, "--moments", "--sha256", strings.Repeat("0", 64)}, 1, []string{"sha256"}},
		{"missing input", []string{"--window", filepath.Join(t.TempDir(), "absent.json"), "--moments"}, 1, []string{"window: open"}},
		{"unexpected argument", []string{"--window", feedFixture, "--moments", "extra"}, 2, []string{"extra"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			outPath := filepath.Join(t.TempDir(), "out.json")
			args := append([]string{"feed", "--out", outPath}, row.args...)
			out, code := runLegionSimFailing(t, binary, args...)
			if code != row.code {
				t.Errorf("exit %d: %s; want %d", code, out, row.code)
			}
			for _, says := range row.says {
				if !strings.Contains(out, says) {
					t.Errorf("exit %d: %s; want naming %q", code, out, says)
				}
			}
			if _, err := os.Stat(outPath); !os.IsNotExist(err) {
				t.Errorf("failed request left an output: %v", err)
			}
		})
	}
	out, code := runLegionSimFailing(t, binary, "feed", "--window", feedFixture, "--moments")
	if code != 2 || !strings.Contains(out, "--out") {
		t.Fatalf("missing output: exit %d: %s", code, out)
	}
}

func TestLegionSimFeedNeverOverwritesAnExistingOutput(t *testing.T) {
	t.Parallel()
	binary := buildLegionSim(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "existing.json")
	original := []byte("private existing bytes\n")
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	for _, output := range []string{path, link, dir} {
		out, code := runLegionSimFailing(t, binary, "feed", "--window", feedFixture, "--moments", "--out", output)
		if code != 1 {
			t.Fatalf("existing output %s: exit %d: %s", output, code, out)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, original) {
		t.Fatalf("existing file changed: %q, %v", got, err)
	}
	info, err := os.Lstat(link)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("symlink changed: %v, %v", info, err)
	}
}

func TestLegionSimFeedExportsRecordedFactsWithoutTheirUnsupportedEntries(t *testing.T) {
	t.Parallel()
	binary := buildLegionSim(t)
	path := filepath.Join(t.TempDir(), "recorded.json")
	fixture := filepath.Join("..", "..", "internal", "sim", "testdata", "windows", "recorded-facts.json")
	runLegionSim(t, binary, "feed", "--window", fixture, "--at", "2001-03-05T11:00:00Z", "--out", path)
	exported, _ := readFeedExport(t, path)
	if len(exported.Views) != 1 || len(exported.Views[0].PullRequests) != 2 {
		t.Fatalf("recorded export: %+v", exported)
	}
	v := exported.Views[0]
	p := v.PullRequests[0]
	if p.Draft == nil || *p.Draft || p.HeadRef != "legion/ACME-1" || p.BaseRef != "main" || !p.StackKnown ||
		p.ChecksHead == "" || len(p.CheckRuns) != 1 || len(p.Statuses) != 1 || len(p.ReviewerPermissions) != 1 ||
		!slices.Equal(v.RequiredChecks["main"], []string{"unit", "deploy"}) ||
		v.PullRequests[1].Issue == nil || v.PullRequests[1].Issue.Key != "OTHERA-1" {
		t.Fatalf("recorded fields did not reach the command export: %+v", v)
	}
	for _, missing := range slices.Concat(exported.Missing, v.Missing, p.Missing) {
		switch missing.Field {
		case "draft_head_ref_base_ref_stack_course", "draft_course", "head_ref", "base_ref_course", "stack_course",
			"reviewer_permission", "required_check_context_results", "workflow_status_course", "required_check_contexts_course",
			"other_project_attribution_rank":
			t.Errorf("export still declares supplied %s unsupported", missing.Field)
		}
	}
}
