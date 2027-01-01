package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/testexec"
)

func jobMinutesBQ(t *testing.T, loads, jobs string, exit int) (dir, log string) {
	t.Helper()
	dir = t.TempDir()
	log = filepath.Join(dir, "bq.log")
	for name, body := range map[string]string{"loads.json": loads, "jobs.json": jobs} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> '" + log + "'\ncase \"$*\" in\n" +
		"*ci_time_loads*) cat '" + filepath.Join(dir, "loads.json") + "' ;;\n" +
		"*ci_job_times*) cat '" + filepath.Join(dir, "jobs.json") + "' ;;\n" +
		"*) echo 'unexpected query' >&2; exit 9 ;;\nesac\n"
	if exit != 0 {
		script = "#!/bin/sh\nprintf '%s\\n' \"$@\" >> '" + log + "'\necho 'BigQuery error in query operation: Access Denied' >&2\nexit 1\n"
	}
	if err := testexec.WriteFile(filepath.Join(dir, "bq"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return dir, log
}

func runJobMinutes(t *testing.T, bin string, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	if _, err := exec.LookPath("jq"); err != nil {
		t.Fatalf("job-minutes.sh runs jq, which is not on PATH: %v", err)
	}
	cmd := exec.Command("bash", append([]string{"job-minutes.sh"}, args...)...)
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	code = 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return out.String(), errOut.String(), code
}

func TestJobMinutesScriptWritesGoalsFile(t *testing.T) {
	t.Parallel()
	var loads []string
	for day := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC); day.Before(time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)); day = day.AddDate(0, 0, 1) {
		complete, reason := "true", ""
		if day.Day() == 7 {
			complete, reason = "false", "37 runs left unread (the run had not completed)"
		}
		loads = append(loads, `{"day":"`+day.Format(time.DateOnly)+`","complete":"`+complete+`","reason":"`+reason+`"}`)
	}
	jobs := `[{"name":"the week before","runs":"1200","job_minutes":"34000"},{"name":"the window","runs":"1500","job_minutes":"41000"}]`
	bin, log := jobMinutesBQ(t, "["+strings.Join(loads, ",")+"]", jobs, 0)
	stdout, stderr, code := runJobMinutes(t, bin, "--repo", "example/widgets", "--workflow", ".github/workflows/verify.yml",
		"--dataset", "acme-spend.agent_spend", "--from", "2026-12-10T00:00:00Z", "--days", "7")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	var doc goalJobMinutesDoc
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatalf("stdout is not goal's file: %v\n%s", err, stdout)
	}
	if doc.Repo != "example/widgets" || len(doc.Windows) != 2 {
		t.Fatalf("file %+v; want example/widgets's two windows", doc)
	}
	before, window := doc.Windows[0], doc.Windows[1]
	if before.Name != "the week before" || !before.From.Equal(time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)) || !before.To.Equal(time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)) ||
		window.Name != "the window" || !window.From.Equal(time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)) || !window.To.Equal(time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("windows %+v and %+v; want the week before from 2026-12-03 and the window from 2026-12-10, 7 days each", before, window)
	}
	if before.Runs == nil || *before.Runs != 1200 || before.JobMinutes == nil || *before.JobMinutes != 34000 || window.Runs == nil || *window.Runs != 1500 || window.JobMinutes == nil || *window.JobMinutes != 41000 {
		t.Fatalf("figures %+v and %+v; want 1200 runs of 34000 job-minutes and 1500 of 41000", before, window)
	}
	if len(before.Days) != 7 || len(window.Days) != 7 ||
		before.Days[0] != (goalJobMinutesDay{Day: "2026-12-03", Reason: "no load recorded"}) ||
		before.Days[4] != (goalJobMinutesDay{Day: "2026-12-07", Reason: "37 runs left unread (the run had not completed)"}) ||
		before.Days[1] != (goalJobMinutesDay{Day: "2026-12-04", Complete: true}) || window.Days[6] != (goalJobMinutesDay{Day: "2026-12-16", Complete: true}) {
		t.Fatalf("days %+v and %+v; want 2026-12-03 to 12-09 and 12-10 to 12-16, 12-03 with no load and 12-07 not whole", before.Days, window.Days)
	}
	logged, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"--use_legacy_sql=false", "--format=json", "--parameter=before:TIMESTAMP:2026-12-03T00:00:00Z", "--parameter=from:TIMESTAMP:2026-12-10T00:00:00Z", "--parameter=to:TIMESTAMP:2026-12-17T00:00:00Z",
		"--parameter=owner::example", "--parameter=repo::widgets", "--parameter=workflow::.github/workflows/verify.yml",
		"AND ran AND NOT copy", "workflow_path = @workflow", "`acme-spend.agent_spend.ci_job_times`", "`acme-spend.agent_spend.ci_time_loads`"} {
		if !strings.Contains(string(logged), want) {
			t.Errorf("bq was not called with %q:\n%s", want, logged)
		}
	}
	r := &goalRecord{Repo: "example/widgets", From: time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC), Days: 7, JobMinutes: json.RawMessage(stdout)}
	if got := goalJobMinutes(r, "the window", r.From, r.end()); got != "41000 over 1500 runs" {
		t.Errorf("goal reads the window's job-minutes as %q", got)
	}
	if got := goalJobMinutes(r, "the week before", r.From.Add(-goalWeek), r.From); !strings.Contains(got, "2026-12-03 is not loaded whole: no load recorded") {
		t.Errorf("goal reads the week before's job-minutes as %q", got)
	}
}

func TestJobMinutesScriptRefusesWhatItCannotRead(t *testing.T) {
	t.Parallel()
	loads := `[{"day":"2026-12-10","complete":"true","reason":""}]`
	bin, _ := jobMinutesBQ(t, loads, `[{"name":"the window","runs":"3","job_minutes":"90"}]`, 0)
	repository := []string{"--repo", "example/widgets", "--workflow", ".github/workflows/verify.yml"}
	window := []string{"--dataset", "acme-spend.agent_spend", "--from", "2026-12-10T00:00:00Z", "--days", "1"}
	stdout, stderr, code := runJobMinutes(t, bin, append(repository, window...)...)
	var doc goalJobMinutesDoc
	if err := json.Unmarshal([]byte(stdout), &doc); code != 0 || err != nil || len(doc.Windows) != 2 || doc.Windows[0].Runs == nil || *doc.Windows[0].Runs != 0 {
		t.Errorf("a week before with no rows: exit %d, %s%s; want 0 runs for it", code, stdout, stderr)
	}
	failing, _ := jobMinutesBQ(t, loads, `[]`, 1)
	if stdout, stderr, code := runJobMinutes(t, failing, append(repository, window...)...); code == 0 || stdout != "" || !strings.Contains(stderr, "Access Denied") {
		t.Errorf("a failing bq: exit %d, stdout %q, stderr %q; want the query error and nothing written", code, stdout, stderr)
	}
	for _, selection := range [][]string{nil, repository[:2], repository[2:]} {
		if stdout, stderr, code := runJobMinutes(t, bin, append(selection, window...)...); code != 2 || stdout != "" {
			t.Errorf("missing repository or workflow %q: exit %d, stdout %q, stderr %q", selection, code, stdout, stderr)
		}
	}
	for _, args := range [][]string{
		{"--from", "2026-12-10T00:00:00Z", "--days", "1"},
		{"--dataset", "acme-spend.agent_spend`; DROP", "--from", "2026-12-10T00:00:00Z", "--days", "1"},
		{"--dataset", "acme-spend.agent_spend", "--days", "1"},
		{"--dataset", "acme-spend.agent_spend", "--from", "2026-12-10T00:00:00Z"},
		{"--dataset", "acme-spend.agent_spend", "--from", "yesterday at noon", "--days", "1"},
		{"--dataset", "acme-spend.agent_spend", "--from", "2026-12-10T00:00:00Z", "--days", "0"},
		{"--dataset", "acme-spend.agent_spend", "--from", "2026-12-10T00:00:00Z", "--days", "7x"},
	} {
		if stdout, stderr, code := runJobMinutes(t, bin, append(repository, args...)...); code == 0 || stdout != "" {
			t.Errorf("args %q: exit %d, stdout %q, stderr %q; want a non-zero exit and nothing written", args, code, stdout, stderr)
		}
	}
}
