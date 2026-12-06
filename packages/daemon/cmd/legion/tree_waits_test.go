package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestTreeWaits(t *testing.T) {
	t.Parallel()
	binary := buildLegion(t)
	const note = "dispatch://EX-2/comment/ace2045a-ae93-4318-ae9a-e76a567631a1"
	const head = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	for _, row := range []struct {
		name, deps, mergeable, apps, status, want, evidence string
	}{
		{"blocked", `["EX-3"]`, "true", "41", "queued", "recorded_prerequisites_open", "dispatch://EX-3"},
		{"conflict", `[]`, "false", "41", "queued", "confirmed_merge_conflict", "https://github.com/example/project/pull/7"},
		{"required", `[]`, "true", "41", "queued", "required_check_pending", "https://github.com/example/project/actions/runs/5/job/6"},
		{"waiting", `[]`, "true", "41", "waiting", "required_check_pending", ""},
		{"requested", `[]`, "true", "41", "requested", "required_check_pending", ""},
		{"wrong-app", `[]`, "true", "42", "queued", "unknown", ""},
		{"unread-prerequisite", `["EX-4"]`, "false", "41", "queued", "unknown", ""},
		{"ambiguous", `[]`, "true", "41", "queued", "unknown", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := t.TempDir()
			extra := ""
			total := "1"
			if row.name == "ambiguous" {
				total = "2"
				extra = `,{"id":5,"name":"build","head_sha":"` + head + `","status":"completed","app":{"id":41}}`
			}
			clients := map[string]string{
				"dispatch": `#!/bin/sh
[ "$1" = api ] && [ "$2" = --path ] && [ "$#" = 3 ] || exit 3
case "$3" in
  /api/v1/issues/EX-1) echo '{"key":"EX-1","parent":null}' ;;
  /api/v1/issues/EX-2) echo '{"key":"EX-2","parent":"EX-1","title":"Deliver a result","status":"in_progress","blocked_by":` + row.deps + `,"pull_request":{"repo":"example/project","number":7}}' ;;
  /api/v1/issues/EX-3) echo '{"key":"EX-3","status":"testing"}' ;;
  /api/v1/comments/ace2045a-ae93-4318-ae9a-e76a567631a1) echo '{"comment":{"id":"ace2045a-ae93-4318-ae9a-e76a567631a1","issue_key":"EX-2","body":"Deliver a result","deleted_at":null}}' ;;
  *) exit 1 ;;
esac
`,
				"gh": `#!/bin/sh
[ "$1" = api ] && [ "$2" = --method ] && [ "$3" = GET ] && [ -n "$LEGION_GH_DEADLINE" ] || exit 3
case "$4" in
  repos/example/project/pulls/7) echo '{"number":7,"state":"open","merged":false,"html_url":"https://github.com/example/project/pull/7","head":{"sha":"` + head + `"},"base":{"ref":"main","repo":{"full_name":"example/project"}},"mergeable":` + row.mergeable + `,"mergeable_state":"dirty"}' ;;
  repos/example/project/rules/branches/main\?*) echo '[[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"build","integration_id":41}]}}]]' ;;
  repos/example/project/commits/` + head + `/check-runs\?*) echo '[{"total_count":` + total + `,"check_runs":[{"id":4,"name":"build","head_sha":"` + head + `","status":"` + row.status + `","app":{"id":` + row.apps + `},"html_url":"https://github.com/example/project/actions/runs/5/job/6"}` + extra + `]}]' ;;
  *) exit 1 ;;
esac
`,
			}
			for name, script := range clients {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0700); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command(binary, "tree-waits", "EX-1", "EX-2", note)
			cmd.Dir = dir
			cmd.Env = []string{"PATH=" + dir, "HOME=" + dir}
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("tree-waits: %v\n%s", err, stderrOf(err))
			}
			var report struct {
				Wait struct {
					State   string
					Sources []string
				}
			}
			if err := json.Unmarshal(out, &report); err != nil {
				t.Fatalf("decode output: %v\n%s", err, out)
			}
			if report.Wait.State != row.want || row.evidence != "" && !strings.Contains(strings.Join(report.Wait.Sources, "\n"), row.evidence) {
				t.Fatalf("want %s with %q, got %s", row.want, row.evidence, out)
			}
		})
	}
}
