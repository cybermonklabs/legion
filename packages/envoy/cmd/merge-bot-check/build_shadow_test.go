package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const (
	shadowPassed = "01a2a77e-4500-7000-8000-000000000001"
	shadowFailed = "01a2a77e-4600-7000-8000-000000000002"
	shadowGitHub = "01a2a77e-4700-7000-8000-000000000003"
	shadowAbsent = "01a2a77e-4900-7000-8000-000000000009"
)

// Each case is build-shadow's record from shadowRecord with one planted fault. The window holds
// the two stage-mode groups of pass.json on the build service: 01…01 passed (members #101 and
// #102; parts 0 and 1 test //a, //b and //c), and 01…02 failed (members #103 and #104), with the
// verdict leaves and #104 gone for its own failure, beside the copies shadowRecord adds. A group
// the GitHub tester ran, 01…03, is in the window too. The session's record counts 01…01 as a
// passed group and 01…02 as a failed group whose cause it judges as leaves #104, and links #12 of
// acme/stack-test, the top layer of a stack that the bot's merge call 7 merged.
func TestBuildShadowFromFile(t *testing.T) {
	t.Parallel()
	const other = "0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f"
	window := "from 2026-12-24T09:00:00Z to 2026-12-24T12:00:00Z"
	journalRow := func(id int, staging, action string) map[string]any {
		return map[string]any{
			"id": id, "staging": staging, "action": action, "main_before": sha("c0c0"), "layers": []any{},
			"refused_kind": "", "refused_reason": "", "intended_at": "2026-12-24T10:21:00Z",
			"posted_at": "2026-12-24T10:21:01Z", "confirmed_at": nil, "refused_at": nil, "failure_posted_at": nil,
		}
	}
	checkRun := func(id int, head, started, external string) map[string]any {
		return map[string]any{"id": id, "name": "merge-bot", "head_sha": sha(head), "started_at": started, "external_id": external, "app": map[string]any{"id": 42}}
	}
	several := severalLines{
		"test-target-left-out":                                {3, "the left-out test also leaves its target report without evidence, so the report claims a result and output"},
		"merge-bot-check-run-of-a-stage-groups-journal-entry": {2, "the journal entry for the stage group is a fault of its own"},
	}
	for _, tc := range []struct {
		name  string
		edit  func(map[string]any)
		code  int
		fault string
	}{
		{"pass", nil, 0, "PASS: build-shadow"},
		{"pass-with-the-prefix-of-the-journal", func(r map[string]any) { stackSet(r, "", "ref_prefix") }, 0,
			"the test-branch prefix checks/staged-build/ comes from the journal's push refs"},
		{"pass-with-another-stagings-journal-entry", func(r map[string]any) {
			recordAppend(r, journalRow(3, "01a2a77e-4800-7000-8000-000000000004", "success_posted"), "journal")
		}, 0, "PASS: build-shadow"},
		{"pass-with-a-merge-bot-post-after-the-cutover", func(r map[string]any) {
			stackSet(r, []any{map[string]any{"id": 9, "name": "merge-bot", "head_sha": sha("a1a1"), "started_at": "2026-12-24T12:30:00Z", "app": map[string]any{"id": 42}}},
				"merge_bot_checks", sha("a1a1"))
		}, 0, "PASS: build-shadow"},

		// A failed group with no judgment of its cause, or with a wrong cause.
		{"failed-group-not-judged", func(r map[string]any) {
			recordDelete(r, "cause", "session", "groups", 1, "stagings", 0)
			recordDelete(r, "cause_members", "session", "groups", 1, "stagings", 0)
		}, 1, "the session's record judges no cause of failed group " + shadowFailed},
		{"failed-group-with-empty-cause", func(r map[string]any) { stackSet(r, "", "session", "groups", 1, "stagings", 0, "cause") }, 1,
			"the session's record judges no cause of failed group " + shadowFailed},
		{"failed-group-wrong-verdict", func(r map[string]any) {
			stackSet(r, "splits", "session", "groups", 1, "stagings", 0, "cause")
			recordDelete(r, "cause_members", "session", "groups", 1, "stagings", 0)
		}, 1, "the session's record judges the cause of failed group " + shadowFailed + " as splits, but the journal gives leaves #104"},
		{"failed-group-wrong-member", func(r map[string]any) {
			stackSet(r, []any{103}, "session", "groups", 1, "stagings", 0, "cause_members")
		}, 1,
			"the session's record judges the cause of failed group " + shadowFailed + " as leaves #103, but the journal gives leaves #104"},
		{"failed-group-without-verdict", func(r map[string]any) { stackSet(r, "", "stagings", 2, "verdict") }, 3,
			"the journal holds no verdict of failed group " + shadowFailed + ", so its judged cause cannot be compared"},

		// No link to the merged stack of the test repository.
		{"no-stack-link", func(r map[string]any) { stackSet(r, "", "session", "merged_stack") }, 1,
			"the session's record links no stack that the bot merged in a test repository"},
		{"stack-link-absent", func(r map[string]any) { recordDelete(r, "merged_stack", "session") }, 1,
			"the session's record links no stack that the bot merged in a test repository"},
		{"stack-link-names-no-pull-request", func(r map[string]any) { stackSet(r, "https://github.com/acme/stack-test", "session", "merged_stack") }, 1,
			`the session's record links "https://github.com/acme/stack-test", which names no pull request of a test repository`},
		{"stack-link-in-the-build-repository", func(r map[string]any) {
			stackSet(r, "https://github.com/acme/widgets/pull/12", "session", "merged_stack")
		}, 1,
			"the session's record links https://github.com/acme/widgets/pull/12, a pull request of acme/widgets itself, not of a test repository"},
		{"stack-merge-found-done", func(r map[string]any) { stackSet(r, "found_done", "test_stack", "journal", 0, "action") }, 1,
			"the merge journal of acme/stack-test holds no merge call of the bot's own that merged #12's stack"},
		{"stack-merge-refused", func(r map[string]any) { stackSet(r, "2026-12-23T15:00:12Z", "test_stack", "journal", 0, "refused_at") }, 1,
			"the merge journal of acme/stack-test holds no merge call of the bot's own that merged #12's stack"},
		{"stack-without-journal-entry", func(r map[string]any) { stackSet(r, []any{}, "test_stack", "journal") }, 1,
			"the merge journal of acme/stack-test holds no merge call of the bot's own that merged #12's stack"},
		{"stack-merged-alone", func(r map[string]any) { stackDrop(r, 0, "test_stack", "journal", 0, "layers") }, 1,
			"merge call 7 in acme/stack-test merged #12 alone, not a stack"},
		{"stack-layer-not-merged", func(r map[string]any) { stackSet(r, nil, "test_stack", "pulls", 0, "merged_at") }, 1,
			"layer #11 of merge call 7 in acme/stack-test is not merged on GitHub"},
		{"stack-layer-merged-as-another-commit", func(r map[string]any) { stackSet(r, other, "test_stack", "pulls", 0, "merge_commit_sha") }, 1,
			"layer #11 of merge call 7 in acme/stack-test merged as " + other + " on GitHub, not as the journal's " + sha("e1e1")},
		{"stack-layer-out-of-order", func(r map[string]any) { stackSet(r, 2, "test_stack", "pulls", 0, "stack", "position") }, 1,
			"#11 is layer 2 of 2 of GitHub stack 5, not layer 1 of 2 as merge call 7 in acme/stack-test holds"},
		{"stack-unread", func(r map[string]any) { stackSet(r, nil, "test_stack") }, 3,
			"the stack the session's record links (https://github.com/acme/stack-test/pull/12) was not read"},

		// A recorded group that the journal does not hold.
		{"recorded-group-not-in-journal", func(r map[string]any) {
			recordAppend(r, map[string]any{"stagings": []any{map[string]any{"id": shadowAbsent, "commit": sha("5a5a"), "result": "passed"}},
				"members": []any{}, "counted": true}, "session", "groups")
			shadowReaderNames(r)
		}, 1, "the session's record names staging " + shadowAbsent + ", but the journal holds no stage-mode group " + shadowAbsent + " on the build service " + window},

		// A merge call or a merge-bot post for a stage group.
		{"merge-call-for-a-stage-group", func(r map[string]any) { recordAppend(r, journalRow(3, shadowPassed, "merge"), "journal") }, 1,
			"the merge journal holds entry 3, a merge call (action merge), for stage group " + shadowPassed},
		{"merge-bot-post-for-a-stage-group", func(r map[string]any) { recordAppend(r, journalRow(4, shadowFailed, "failure_posted"), "journal") }, 1,
			"the merge journal holds entry 4, a merge-bot post (action failure_posted), for stage group " + shadowFailed},
		{"merge-bot-check-run-at-a-member-head", func(r map[string]any) {
			stackSet(r, []any{map[string]any{"id": 9, "name": "merge-bot", "head_sha": sha("a1a1"), "started_at": "2026-12-24T10:21:00Z", "app": map[string]any{"id": 42}}},
				"merge_bot_checks", sha("a1a1"))
		}, 1, "GitHub holds merge-bot check run 9 of App 42 at #101's head " + sha("a1a1") + ", a member of stage group " + shadowPassed + ", started at 2026-12-24T10:21:00Z, before 2026-12-24T12:00:00Z"},
		{"merge-bot-check-runs-unread", func(r map[string]any) { recordDelete(r, sha("a4a4"), "merge_bot_checks") }, 3,
			"GitHub's merge-bot check runs at #104's head " + sha("a4a4") + " were not read"},
		{"pass-with-another-groups-merge-bot-post-at-a-member-head", func(r map[string]any) {
			recordAppend(r, journalRow(5, "01a2a77e-4800-7000-8000-000000000004", "success_posted"), "journal")
			stackSet(r, []any{checkRun(9, "a1a1", "2026-12-24T10:21:00Z", "merge-bot-merge-5")}, "merge_bot_checks", sha("a1a1"))
		}, 0, "PASS: build-shadow"},
		{"pass-with-a-sweep-post-at-a-member-head", func(r map[string]any) {
			stackSet(r, []any{checkRun(9, "a1a1", "2026-12-24T10:21:00Z", "merge-bot-sweep-101")}, "merge_bot_checks", sha("a1a1"))
		}, 0, "PASS: build-shadow"},
		{"pass-with-a-merge-bot-post-before-the-group", func(r map[string]any) {
			stackSet(r, []any{checkRun(9, "a1a1", "2026-12-24T09:40:00Z", "")}, "merge_bot_checks", sha("a1a1"))
		}, 0, "PASS: build-shadow"},
		{"merge-bot-check-run-of-a-stage-groups-journal-entry", func(r map[string]any) {
			recordAppend(r, journalRow(3, shadowPassed, "success_posted"), "journal")
			stackSet(r, []any{checkRun(9, "a1a1", "2026-12-24T10:21:00Z", "merge-bot-merge-3")}, "merge_bot_checks", sha("a1a1"))
		}, 1, "GitHub holds merge-bot check run 9 of App 42 at #101's head " + sha("a1a1") + ", a member of stage group " + shadowPassed +
			", started at 2026-12-24T10:21:00Z, before 2026-12-24T12:00:00Z: it is the post of merge journal entry 3, for stage group " + shadowPassed},
		{"merge-bot-check-run-of-a-sweep-of-another-member", func(r map[string]any) {
			stackSet(r, []any{checkRun(9, "a1a1", "2026-12-24T10:21:00Z", "merge-bot-sweep-102")}, "merge_bot_checks", sha("a1a1"))
		}, 1, `started at 2026-12-24T10:21:00Z, before 2026-12-24T12:00:00Z, and its external ID "merge-bot-sweep-102" names no merge journal entry of another group and no sweep of #101`},
		{"merge-bot-check-run-of-an-unread-journal-entry", func(r map[string]any) {
			stackSet(r, []any{checkRun(9, "a1a1", "2026-12-24T10:21:00Z", "merge-bot-merge-99")}, "merge_bot_checks", sha("a1a1"))
		}, 3, "GitHub's merge-bot check run 9 at #101's head " + sha("a1a1") + " is the post of merge journal entry 99, which the journal read does not hold, so it cannot be told from a post for stage group " + shadowPassed},

		// A Job that another identity created.
		{"job-of-another-identity", func(r map[string]any) {
			stackSet(r, "someone@example.com", "groups", 0, "evidence", "audit", 1, "principal")
		}, 1,
			"run " + shadowPassed + "/1: Job mbb-01a2a77e-1-k3x9q2-p1 (UID uid-mbb-01a2a77e-1-k3x9q2-p1) was created by someone@example.com, not Dispatch's principal"},
		{"job-of-another-identity-in-the-failed-group", func(r map[string]any) {
			stackSet(r, "someone@example.com", "groups", 1, "evidence", "audit", 0, "principal")
		}, 1, "run " + shadowFailed + "/1: Job mbb-01a2a77e-1-m4n5p6-plan (UID uid-mbb-01a2a77e-1-m4n5p6-plan) was created by someone@example.com"},

		// A part that tested another commit or left out a target.
		{"part-tested-another-commit", func(r map[string]any) { stackSet(r, other, "groups", 0, "evidence", "parts", 0, "bep", "commit") }, 1,
			"run " + shadowPassed + "/1: part mbb-01a2a77e-1-k3x9q2-p1's BEP names commit \"" + other + "\", not the staging commit " + sha("5a5a")},
		{"part-tested-another-base", func(r map[string]any) { stackSet(r, other, "groups", 1, "evidence", "parts", 1, "bep", "base") }, 1,
			"run " + shadowFailed + "/1: part mbb-01a2a77e-1-m4n5p6-p2's BEP names base \"" + other + "\", not the staging's base " + sha("b0b0")},
		{"target-left-out", func(r map[string]any) {
			stackSet(r, []any{"//a:a_test"}, "groups", 0, "evidence", "parts", 0, "bep", "built")
		}, 1,
			"run " + shadowPassed + "/1: no part built //a:lib, a target of //..."},
		{"test-target-left-out", func(r map[string]any) {
			recordDelete(r, "//c:c_test", "groups", 0, "evidence", "parts", 1, "bep", "tests")
			recordDelete(r, "//c:c_test", "groups", 0, "evidence", "parts", 1, "test_xml")
		}, 1, "run " + shadowPassed + "/1: no part tested //c:c_test, a test of //..."},
		{"size-filter", func(r map[string]any) {
			stackSet(r, []any{"small"}, "groups", 1, "evidence", "parts", 0, "bep", "size_filters")
		}, 1,
			"run " + shadowFailed + "/1: part mbb-01a2a77e-1-m4n5p6-p1's Bazel command holds the size filter --test_size_filters=small"},
		{"part-on-another-cache", func(r map[string]any) {
			stackSet(r, "grpcs://other-cache.example", "groups", 1, "evidence", "parts", 0, "bep", "options", "remote_cache")
		}, 1, `the parts name 2 remote caches, "grpcs://cache.example" and "grpcs://other-cache.example", not one shared cache`},
		{"part-with-no-remote-cache", func(r map[string]any) {
			recordDelete(r, "remote_cache", "groups", 0, "evidence", "parts", 1, "bep", "options")
		}, 1,
			"run " + shadowPassed + "/1: part mbb-01a2a77e-1-k3x9q2-p2's Bazel command names no remote cache, so it did not use the shared cache"},
		{"run-outcome-differs-from-parts", func(r map[string]any) { stackSet(r, 3, "groups", 0, "evidence", "parts", 0, "exit") }, 1,
			"run " + shadowPassed + "/1: the journal records passed, but its parts' Bazel exits and BEPs give failed"},

		// A target with no result for a member.
		{"target-without-result-for-a-member", func(r map[string]any) { stackDrop(r, 1, "groups", 0, "batches", 0, "reports", 0, "members") }, 1,
			"run " + shadowPassed + "/1: //a:a_test has no report for member #102 at " + sha("a2a2")},
		{"failed-group-target-without-result-for-a-member", func(r map[string]any) { stackDrop(r, 0, "groups", 1, "batches", 0, "reports", 2, "members") }, 1,
			"run " + shadowFailed + "/1: //c:c_test has no report for member #103 at " + sha("a3a3")},

		// A GitHub Actions run on a test branch of the build service.
		{"actions-run-on-a-test-branch", func(r map[string]any) {
			stackSet(r, []any{map[string]any{"id": 77, "path": ".github/workflows/ci.yaml"}}, "groups", 1, "actions_runs")
		}, 1, "GitHub Actions run 77 (.github/workflows/ci.yaml) ran on checks/staged-build/" + shadowFailed + "/1, a ref of the build-service tester"},

		// Records that cannot be read, or no group, read UNKNOWN.
		{"stagings-unread", func(r map[string]any) { stackSet(r, nil, "stagings") }, 3, "the record holds no read of the bot's stagings"},
		{"journal-unread", func(r map[string]any) { stackSet(r, nil, "journal") }, 3, "the record holds no read of the bot's merge journal"},
		{"session-unread", func(r map[string]any) { stackSet(r, nil, "session") }, 3, "the record holds no read of the merge-bot session's record"},
		{"no-group", func(r map[string]any) { stackSet(r, []any{stackValue(r, "stagings", 0)}, "stagings") }, 3,
			"the bot's journal holds no stage-mode group on the build service " + window},
		{"no-group-in-the-window", func(r map[string]any) { stackSet(r, "2026-12-24T11:30:00Z", "since") }, 3,
			"the bot's journal holds no stage-mode group on the build service from 2026-12-24T11:30:00Z to 2026-12-24T12:00:00Z"},
		{"group-evidence-unread", func(r map[string]any) { stackDrop(r, 0, "groups") }, 3,
			"the evidence of push 1 of stage group " + shadowPassed + " was not read"},
		{"query-unread", func(r map[string]any) { stackSet(r, nil, "groups", 0, "query") }, 3,
			"run " + shadowPassed + "/1: no list of //... at its commit was given (--query-dir)"},
		{"target-reports-unread", func(r map[string]any) { stackSet(r, nil, "groups", 1, "batches") }, 3,
			"run " + shadowFailed + "/1: the target reports at the staging commit " + sha("6b6b") + " were not read"},
		{"audit-unread", func(r map[string]any) { stackSet(r, nil, "groups", 0, "evidence", "audit") }, 3,
			"run " + shadowPassed + "/1: the audit rows of its Jobs were not read"},
		{"window-unnamed", func(r map[string]any) { recordDelete(r, "until") }, 3,
			"the record names no repository, or no window from --since to --until"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := shadowRecord(t, 24)
			if tc.edit != nil {
				tc.edit(r)
			}
			code, text := replayRecord(t, "build-shadow", r)
			checkResult(t, fixtureCase{tc.name, tc.code, tc.fault}, code, text)
			checkVerdictLines(t, fixtureCase{tc.name, tc.code, tc.fault}, text, several)
		})
	}
}

func TestBuildShadowUnreadableRecordIsUnknown(t *testing.T) {
	t.Parallel()
	for name, content := range map[string]string{"not JSON": "{", "a list": "[]", "an empty record": "{}"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "record.json")
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"build-shadow", "--from-file", path}, &stdout, &stderr)
			if code != 3 || !strings.HasPrefix(stderr.String(), "UNKNOWN: ") || strings.Contains(stdout.String(), "PASS") {
				t.Fatalf("exit %d, stdout %q, stderr %q: want 3 and UNKNOWN", code, &stdout, &stderr)
			}
		})
	}
}

func TestBuildShadowReplaySelectors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		flags []string
		code  int
		want  string
	}{
		{"same since", []string{"--since", "2026-12-24T09:00:00Z"}, 0, "PASS: build-shadow"},
		{"same until in another zone", []string{"--until", "2026-12-24T13:00:00+01:00"}, 0, "PASS: build-shadow"},
		{"another since", []string{"--since", "2026-12-24T08:00:00Z"}, 3, `--since "2026-12-24T08:00:00Z" differs from the recorded since`},
		{"another until", []string{"--until", "2026-12-24T13:00:00Z"}, 3, `--until "2026-12-24T13:00:00Z" differs from the recorded until`},
		{"another repository", []string{"--repo", "other/repo"}, 3, `--repo="other/repo" differs from recorded "acme/widgets"`},
		{"another principal", []string{"--principal", "other@example.com"}, 3, `--principal "other@example.com" differs from the recorded principal`},
		{"another prefix", []string{"--ref-prefix", "other/"}, 3, `--ref-prefix "other/" differs from the recorded ref-prefix`},
		{"another objects source", []string{"--objects", "gs://other-bucket/out/legion/"}, 3, `--objects "gs://other-bucket/out/legion/" differs from the recorded objects`},
		{"a session file", []string{"--session", "session.json"}, 2, "--session applies to a live run, not to --from-file"},
		{"a query directory", []string{"--query-dir", "queries"}, 2, "--query-dir applies to a live run, not to --from-file"},
		{"an invalid since", []string{"--since", "yesterday"}, 2, "--since must be an RFC 3339 time"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			code, text := replayRecord(t, "build-shadow", shadowRecord(t, 24), tc.flags...)
			if code != tc.code || !strings.Contains(text, tc.want) {
				t.Errorf("exit %d with %q, want %d naming %q", code, text, tc.code, tc.want)
			}
		})
	}
}

// v155's run line passes --repo, --since and --until. The command takes the test-branch prefix
// from the journal, and refuses the run line until the reader gives what no record it reads holds.
func TestBuildShadowLiveArguments(t *testing.T) {
	t.Parallel()
	runLine := []string{"build-shadow", "--repo", "cybermonklabs/legion", "--since", "2026-12-24T09:00:00Z", "--until", "2026-12-24T12:00:00Z"}
	manager := []string{"--cluster", "build-cluster", "--project", "build-project", "--namespace", "builds-ns", "--principal", "dispatch@example.com"}
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"the v155 run line", runLine, "--objects must be the gs:// prefix of the Jobs' objects"},
		{"no objects source", append(slices.Concat(runLine, manager), "--session", "s.json", "--query-dir", "q"), "--objects must be the gs:// prefix of the Jobs' objects"},
		{"no query directory", append(slices.Concat(runLine, manager), "--session", "s.json", "--objects", stubObjects), "build-shadow requires --query-dir"},
		{"no build manager", append(slices.Clone(runLine), "--session", "s.json", "--objects", stubObjects, "--query-dir", "q"), "build-shadow requires --principal"},
		{"a window that ends at its start", []string{"build-shadow", "--repo", "acme/widgets", "--since", "2026-12-24T09:00:00Z", "--until", "2026-12-24T09:00:00Z"}, "--until must be after --since"},
		{"no since", []string{"build-shadow", "--repo", "acme/widgets", "--until", "2026-12-24T09:00:00Z"}, "--since must be the first staging start of the first stage-mode group at the first release that holds the full-coverage and shared-cache change, RFC 3339"},
		{"an invalid prefix", append(slices.Concat(runLine, manager), "--session", "s.json", "--objects", stubObjects, "--query-dir", "q", "--ref-prefix", "refs/heads/x/"), "--ref-prefix must name the build tester branch prefix"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), tc.args, &stdout, &stderr)
			if code != 2 || !strings.Contains(stderr.String(), tc.want) {
				t.Errorf("exit %d with %q, want 2 naming %q", code, &stderr, tc.want)
			}
		})
	}
}

func TestBuildShadowHelpGivesPurposeEvidenceExitsFlagsAndSessionShape(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"build-shadow", "--help"}, &stdout, &stderr); code != 0 {
		t.Fatalf("help exit = %d: %s%s", code, &stdout, &stderr)
	}
	text := stdout.String() + stderr.String()
	for _, want := range []string{
		"stage-mode groups on the build service", "Evidence:", "Exit status: 0 PASS, 1 FAIL, 2 invalid arguments, 3 UNKNOWN",
		"Session's record", "the merge train's session writes it", "-record-issue", "-record-artifact", "INFRA-7964", "merge-bot-record-json", `"train_merges"`,
		`"groups"`, `"stagings"`, `"id"`, `"commit"`, `"result"`, `"cause"`, `"cause_members"`, `"members"`, `"number"`, `"head"`, `"merged"`, `"merge_commit"`,
		`"parent"`, `"merge_run"`, `"parent_run"`, `"run"`, `"failures"`, `"label"`, `"status"`, `"records"`, `"counted"`, `"reason"`,
		`"planted"`, `"staging"`, `"member"`, `"comment"`, `"merged_stack"`,
		"no_result", "runs_missing", "not_merged_at_tested_head", "other_changes", "planted_fault", "FAILED", "TIMEOUT", "FAILED_TO_BUILD",
		"At least 25 groups count", "UUIDv7", "release", "half_of", "group_id", "smoke window",
		"no run id", "leaves that member's comparison unread", "the planted member the only member that left the group for its own failure",
		"names each staging that the session's record names", "a version ends at",
		"the first staging start of the first stage-mode group at the first release that holds the full-coverage and shared-cache change",
		"-since", "-until", "-session", "-objects", "-query-dir", "-ref-prefix", "-principal", "-cluster", "-project", "-namespace",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("help omits %q:\n%s", want, text)
		}
	}
	for _, gone := range []string{`"passed": [`, `"failed": [`} {
		if strings.Contains(text, gone) {
			t.Errorf("help still gives the v155 key %s:\n%s", gone, text)
		}
	}
	stdout.Reset()
	stderr.Reset()
	if code := run(t.Context(), []string{"--help"}, &stdout, &stderr); code != 0 || !strings.Contains(stderr.String(), "  build-shadow   Checks the bot's stage-mode groups on the build service") {
		t.Errorf("top-level help (exit %d) lists no build-shadow purpose: %s", code, &stderr)
	}
}

type shadowLive struct {
	fixture buildShadowRecord
	stub    *stubRunner
	o       options
	c       *apiClient
	queries string
	mu      sync.Mutex
	reads   []string
	// session is the bytes Dispatch serves as the newest version, 3, of the session's record.
	session []byte
}

// recordedStagingRoute is the staging route's answer that legion#15158's handler gave at 5088277b
// for pass.json's stagings, recorded by a scratch test of that head. The scratch test recorded
// placeholder sizes and digests for the objects; each object of a push takes the size and digest of
// the bytes the stand-in serves for it, as the bot records them. Every other byte is the handler's.
func recordedStagingRoute(t *testing.T, stagings []shadowStaging) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "build-shadow", "staging-route-5088277b.json"))
	if err != nil {
		t.Fatal(err)
	}
	served := map[string]buildObject{}
	for _, s := range stagings {
		for _, p := range s.Pushes {
			if p.Build == nil {
				continue
			}
			for _, job := range p.Build.Jobs {
				for _, o := range job.Objects {
					served[job.Name+" "+o.Name] = o
				}
			}
		}
	}
	type object = map[string]json.RawMessage
	decode := func(raw json.RawMessage, v any) {
		t.Helper()
		if err := json.Unmarshal(raw, v); err != nil {
			t.Fatal(err)
		}
	}
	var answer object
	var answerStagings []object
	decode(raw, &answer)
	decode(answer["stagings"], &answerStagings)
	objects := 0
	for _, s := range answerStagings {
		var pushes []object
		decode(s["pushes"], &pushes)
		for _, p := range pushes {
			if p["build"] == nil {
				continue
			}
			var build object
			var jobs []object
			decode(p["build"], &build)
			decode(build["jobs"], &jobs)
			for _, job := range jobs {
				var name string
				var list []object
				decode(job["name"], &name)
				decode(job["objects"], &list)
				for _, o := range list {
					var objectName string
					decode(o["name"], &objectName)
					stored, ok := served[name+" "+objectName]
					if !ok {
						t.Fatalf("the recorded answer names object %s of Job %s, which pass.json does not hold", objectName, name)
					}
					o["size"], o["sha256"] = mustJSON(t, stored.Size), mustJSON(t, stored.SHA256)
					objects++
				}
				job["objects"] = mustJSON(t, list)
			}
			build["jobs"] = mustJSON(t, jobs)
			p["build"] = mustJSON(t, build)
		}
		s["pushes"] = mustJSON(t, pushes)
	}
	if objects == 0 {
		t.Fatal("the recorded answer holds no object of a push, so this stand-in serves nothing to check")
	}
	answer["stagings"] = mustJSON(t, answerStagings)
	return mustJSON(t, answer)
}

// servedGroups answers Dispatch's groups route for day in the shape of legion#15158's handler at
// 5088277b: each group under the day of the pass that formed it.
func servedGroups(groups []shadowGroupMode, day string) map[string]any {
	served := []map[string]any{}
	for _, g := range groups {
		if g.PassAt.UTC().Format("2006-01-02") != day {
			continue
		}
		served = append(served, map[string]any{"id": g.ID, "pass_at": g.PassAt, "judgement": 7, "base_sha": sha("b0b0"), "members": []any{},
			"size": 2, "left_out": []any{}, "mode": g.Mode, "waits": nil})
	}
	return map[string]any{"groups": served}
}

// newShadowLive serves build-shadow's pass.json through stand-ins for Dispatch, GitHub, the audit
// log, the objects, git and the query files; Dispatch serves the session's record as version 3 of
// artifact merge-bot-record-json of INFRA-7964. answer may serve a read first.
func newShadowLive(t *testing.T, answer func(w http.ResponseWriter, r *http.Request) bool) *shadowLive {
	t.Helper()
	l := &shadowLive{fixture: readFixture[buildShadowRecord](t, "build-shadow", "pass"), stub: &stubRunner{objects: map[string][]byte{}}}
	dir := t.TempDir()
	l.queries = filepath.Join(dir, "queries")
	if err := os.Mkdir(l.queries, 0o700); err != nil {
		t.Fatal(err)
	}
	var audit [][]buildAuditCreate
	batches := map[string][]targetReportBatch{}
	for _, g := range l.fixture.Groups {
		s := l.fixture.Stagings[slices.IndexFunc(l.fixture.Stagings, func(s shadowStaging) bool { return s.ID == g.Staging })]
		push := s.Pushes[slices.IndexFunc(s.Pushes, func(p buildPush) bool { return p.N == g.Push })]
		l.stub.addParts(t, push.Build, g.Evidence.Parts, s.SHA, s.BaseSHA)
		audit = append(audit, g.Evidence.Audit)
		batches[s.SHA] = g.Batches
		scratch := t.TempDir()
		for from, to := range map[string]string{writeQueryFile(t, scratch, g.Query): s.SHA + ".jsonl", writeQueryRun(t, scratch, g.QueryRun): s.SHA + ".json"} {
			if err := os.Rename(from, filepath.Join(l.queries, to)); err != nil {
				t.Fatal(err)
			}
		}
	}
	l.stub.audit = auditEntries(audit...)
	stagings := recordedStagingRoute(t, l.fixture.Stagings)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		l.mu.Lock()
		l.reads = append(l.reads, r.URL.Path+"?"+r.URL.RawQuery)
		l.mu.Unlock()
		if answer != nil && answer(w, r) {
			return
		}
		q := r.URL.Query()
		encode := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		switch path := r.URL.Path; {
		case path == "/api/v2/merge-bot/staging" && q.Get("repo") == "acme/widgets" && q.Get("day") == "2026-12-24":
			_, _ = w.Write(stagings)
		case path == "/api/v2/merge-bot/staging" && q.Get("repo") == "acme/widgets" && q.Get("day") == "2026-12-23":
			_, _ = fmt.Fprint(w, `{"stagings":[]}`)
		case path == "/api/v2/merge-bot/groups" && q.Get("repo") == "acme/widgets":
			l.mu.Lock()
			groups := servedGroups(l.fixture.GroupModes, q.Get("day"))
			l.mu.Unlock()
			encode(groups)
		case path == "/api/v2/merge-bot/journal" && q.Get("repo") == "acme/widgets":
			encode(map[string]any{"entries": []any{}})
		case path == "/api/v2/merge-bot/journal" && q.Get("repo") == "acme/stack-test" && q.Get("day") == "2026-12-23":
			encode(map[string]any{"entries": l.fixture.TestStack.Journal})
		case path == "/api/v2/merge-bot/journal" && q.Get("repo") == "acme/stack-test":
			encode(map[string]any{"entries": []any{}})
		case path == "/api/v2/merge-bot/target-reports" && q.Get("repo") == "acme/widgets" && batches[q.Get("commit")] != nil:
			encode(map[string]any{"batches": batches[q.Get("commit")]})
		case path == "/repos/acme/widgets/actions/runs":
			_, _ = fmt.Fprint(w, `{"total_count":0,"workflow_runs":[]}`)
		case strings.HasPrefix(path, "/repos/acme/widgets/commits/") && strings.HasSuffix(path, "/check-runs") && q.Get("check_name") == "merge-bot":
			_, _ = fmt.Fprint(w, `{"total_count":0,"check_runs":[]}`)
		case strings.HasPrefix(path, "/repos/acme/stack-test/pulls/"):
			i := slices.IndexFunc(l.fixture.TestStack.Pulls, func(p stackPull) bool { return path == fmt.Sprintf("/repos/acme/stack-test/pulls/%d", p.Number) })
			if i < 0 {
				http.NotFound(w, r)
				return
			}
			p := l.fixture.TestStack.Pulls[i]
			encode(map[string]any{"number": p.Number, "node_id": p.NodeID, "created_at": p.CreatedAt, "merged_at": p.MergedAt,
				"merge_commit_sha": p.MergeCommitSHA, "head": map[string]any{"sha": p.Head}, "user": map[string]any{"login": p.Author}, "stack": p.Stack})
		case path == "/api/v1/issues/INFRA-7964":
			l.mu.Lock()
			digest := sha256Hex(string(l.session))
			l.mu.Unlock()
			_, _ = fmt.Fprintf(w, `{"key":"INFRA-7964","artifacts":[{"id":"rec-1","slug":"merge-bot-record-json","kind":"file","versions":[{"number":3,"sha256":%q},{"number":2,"sha256":%q}]}]}`,
				digest, sha256Hex("older"))
		case path == "/api/v1/artifacts/rec-1/versions/3":
			l.mu.Lock()
			_, _ = w.Write(l.session)
			l.mu.Unlock()
		case strings.HasPrefix(path, "/repos/acme/widgets/pulls/"):
			i := slices.IndexFunc(l.fixture.Pulls, func(p shadowPull) bool { return path == fmt.Sprintf("/repos/acme/widgets/pulls/%d", p.Number) })
			if i < 0 {
				http.NotFound(w, r)
				return
			}
			p := l.fixture.Pulls[i]
			encode(map[string]any{"number": p.Number, "state": "closed", "title": "a member", "merged": p.Merged, "merged_at": p.MergedAt,
				"head": map[string]any{"sha": p.Head.SHA, "ref": "feature"}, "merge_commit_sha": p.MergeCommitSHA})
		case strings.HasPrefix(path, "/repos/acme/widgets/git/commits/"):
			i := slices.IndexFunc(l.fixture.Commits, func(c shadowCommit) bool { return path == "/repos/acme/widgets/git/commits/"+c.SHA })
			if i < 0 {
				http.NotFound(w, r)
				return
			}
			c := l.fixture.Commits[i]
			parents := []any{}
			for _, p := range c.Parents {
				parents = append(parents, map[string]any{"sha": p.SHA, "url": "https://api.example/commits/" + p.SHA})
			}
			encode(map[string]any{"sha": c.SHA, "tree": map[string]any{"sha": sha("7e7e")}, "message": "a merge", "parents": parents})
		case path == "/repos/acme/widgets/releases":
			releases := []any{}
			for i, release := range l.fixture.Releases {
				releases = append(releases, map[string]any{"id": 900 + i, "tag_name": release.Tag, "name": release.Tag, "draft": release.Draft,
					"prerelease": false, "published_at": release.PublishedAt})
			}
			encode(releases)
		case path == "/api/v2/comments/"+l.fixture.PlantedComment.ID:
			read := servedComment(*l.fixture.PlantedComment)
			read["replies"] = []any{}
			encode(read)
		case path == "/api/v2/issues/INFRA-7964/comments" && q.Get("limit") == "200" && q.Get("offset") == "0":
			items := []any{servedComment(*l.fixture.PlantedComment)}
			for _, c := range l.fixture.ReaderComments {
				items = append(items, servedComment(c))
			}
			encode(map[string]any{"items": items, "total": len(items), "limit": 200, "offset": 0})
		default:
			t.Errorf("unexpected read %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	// The stand-in serves the test repository's stack on its own host, so the session links it there.
	host := strings.TrimPrefix(server.URL, "http://")
	l.fixture.GitHubHost = host
	l.fixture.Session.MergedStack = "https://" + host + "/acme/stack-test/pull/12"
	l.session = []byte(recordJSON(t, l.fixture.Session))
	l.fixture.SessionSource = &sessionRecordSource{Issue: "INFRA-7964", Artifact: "merge-bot-record-json", Version: 3, SHA256: sha256Hex(string(l.session))}
	l.o = options{
		repo: "acme/widgets", since: "2026-12-24T09:00:00Z", until: "2026-12-24T12:00:00Z", queryDir: l.queries,
		recordIssue: "INFRA-7964", recordArtifact: "merge-bot-record-json",
		objects: stubObjects, refPrefix: "checks/staged-build/", principal: l.fixture.Principal,
		cluster: "build-cluster", project: "build-project", namespace: "builds-ns", command: l.stub.run,
	}
	l.c = &apiClient{http: server.Client(), github: server.URL, dispatch: server.URL}
	return l
}

// servedComment is a Dispatch comment as GET /api/v2/comments/{id} and the issue's comment list
// serve it: Dispatch leaves proven out when it is false.
func servedComment(c shadowComment) map[string]any {
	author := map[string]any{"kind": c.Author.Kind, "id": c.Author.ID}
	if c.Author.Proven {
		author["proven"] = true
	}
	return map[string]any{"id": c.ID, "issue_key": c.IssueKey, "artifact_id": nil, "author": author, "body": c.Body, "anchor": nil,
		"resolved": false, "edited_at": c.EditedAt, "deleted_at": c.DeletedAt, "created_at": c.CreatedAt, "mentions": []any{}}
}

func (l *shadowLive) collect(t *testing.T) (*buildShadowRecord, error) {
	t.Helper()
	var got buildShadowRecord
	err := collectBuildShadow(t.Context(), l.c, l.o, &got)
	return &got, err
}

// The live collector reads Dispatch, GitHub, the audit log, the objects, git and the query files
// through their stand-ins, and gives back the recorded fixture that the from-file cases plant
// faults in. pass.json alone counts one group, so the live read fails on the count alone, and
// --from-file of what it recorded gives the same exit and output.
func TestBuildShadowCollectsLiveEvidence(t *testing.T) {
	l := newShadowLive(t, nil)
	got, err := l.collect(t)
	if err != nil {
		t.Fatalf("collect: %v\ncalls: %q", err, l.stub.calls)
	}
	l.fixture.Objects = stubObjects
	if want, have := recordJSON(t, l.fixture), recordJSON(t, got); want != have {
		t.Fatalf("the live read differs from the recorded fixture:\nwant %s\nhave %s", want, have)
	}
	out := checkBuildShadow(got, l.o)
	if want := []string{"the record holds 1 counted groups; at least 25 must count"}; !slices.Equal(out.failures, want) || len(out.unknown) != 0 {
		t.Fatalf("live read gives failures %q and unknowns %q, want the failures %q alone", out.failures, out.unknown, want)
	}
	var recorded map[string]any
	if err := json.Unmarshal([]byte(recordJSON(t, got)), &recorded); err != nil {
		t.Fatal(err)
	}
	code, text := replayRecord(t, "build-shadow", recorded)
	var live strings.Builder
	for _, line := range out.summary {
		live.WriteString(line + "\n")
	}
	for _, line := range out.failures {
		live.WriteString("FAIL: " + line + "\n")
	}
	if code != 1 || text != live.String() {
		t.Fatalf("--from-file of the live record gives exit %d and\n%s\nwant exit 1 and the live read's output\n%s", code, text, live.String())
	}
	for _, want := range []string{
		"/api/v2/merge-bot/staging?day=2026-12-23&repo=acme%2Fwidgets",
		"/api/v2/merge-bot/groups?day=2026-12-23&repo=acme%2Fwidgets",
		"/api/v2/merge-bot/journal?day=2026-12-23&repo=acme%2Fwidgets",
		"/api/v2/merge-bot/journal?day=2026-12-25&repo=acme%2Fwidgets",
		"/api/v2/merge-bot/journal?day=2026-12-22&repo=acme%2Fstack-test",
		"/repos/acme/widgets/actions/runs?branch=checks%2Fstaged-build%2F" + shadowFailed + "%2F1&page=1&per_page=100",
		"/repos/acme/widgets/commits/" + sha("a4a4") + "/check-runs?check_name=merge-bot&filter=all&page=1&per_page=100",
		"/api/v1/issues/INFRA-7964?",
		"/api/v1/artifacts/rec-1/versions/3?",
		"/repos/acme/widgets/pulls/104?",
		"/repos/acme/widgets/git/commits/" + sha("c103") + "?",
		"/api/v2/comments/" + shadowCommentID + "?",
		"/api/v2/issues/INFRA-7964/comments?limit=200&offset=0",
		"/repos/acme/widgets/releases?page=1&per_page=100",
	} {
		if !slices.Contains(l.reads, want) {
			t.Errorf("no read of %s: %q", want, l.reads)
		}
	}
	if slices.Contains(l.reads, "/repos/acme/widgets/git/commits/"+sha("c104")+"?") {
		t.Errorf("read a merge commit of #104, which the record and GitHub give as not merged: %q", l.reads)
	}
	creates := slices.DeleteFunc(slices.Clone(l.stub.calls), func(call string) bool { return !strings.HasPrefix(call, "gcloud logging read") })
	if len(creates) != 2 {
		t.Fatalf("%d audit reads, want one for each of the two pushes: %q", len(creates), l.stub.calls)
	}
	for _, want := range []string{`resource.labels.cluster_name="build-cluster"`, `"batch/v1/namespaces/builds-ns/jobs/mbb-01a2a77e-1-m4n5p6-p2"`, `timestamp>="2026-12-24T11:00:00Z"`, "--project=build-project"} {
		if !strings.Contains(creates[1], want) {
			t.Errorf("audit read %q lacks %s", creates[1], want)
		}
	}
}

// A record group that names a staging the journal does not hold, with #999, which GitHub does not
// know, FAILs live and from the recording: the collector reads GitHub's pull requests of the
// members the window's stage-mode stagings tested alone, so #999 does not stop the read.
func TestBuildShadowReadsThePullRequestsOfTheWindowsStagingsAlone(t *testing.T) {
	l := newShadowLive(t, nil)
	l.mu.Lock()
	l.fixture.Session.Groups = append(l.fixture.Session.Groups, shadowRecordGroup{
		Stagings: []shadowRecordStaging{{ID: shadowAbsent, Commit: sha("5a5a"), Result: "passed"}},
		Members:  []shadowRecordMember{{Number: 999, Head: sha("9999")}},
		Counted:  true,
	})
	l.fixture.ReaderComments[1].Body += " It names staging " + shadowAbsent + " too."
	l.session = []byte(recordJSON(t, l.fixture.Session))
	l.fixture.SessionSource.SHA256 = sha256Hex(string(l.session))
	l.mu.Unlock()
	got, err := l.collect(t)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	out := checkBuildShadow(got, l.o)
	want := []string{
		"the session's record names staging " + shadowAbsent + ", but the journal holds no stage-mode group " + shadowAbsent +
			" on the build service from 2026-12-24T09:00:00Z to 2026-12-24T12:00:00Z",
		"the record holds 2 counted groups, 1 of them with a fault; at least 25 must count with none",
	}
	if !slices.Equal(out.failures, want) || len(out.unknown) != 0 {
		t.Fatalf("live read gives failures %q and unknowns %q, want the failures %q alone", out.failures, out.unknown, want)
	}
	if slices.Contains(l.reads, "/repos/acme/widgets/pulls/999?") {
		t.Errorf("read #999, which no stage-mode staging of the window tested: %q", l.reads)
	}
	var recorded map[string]any
	if err := json.Unmarshal([]byte(recordJSON(t, got)), &recorded); err != nil {
		t.Fatal(err)
	}
	code, text := replayRecord(t, "build-shadow", recorded)
	var live strings.Builder
	for _, line := range out.summary {
		live.WriteString(line + "\n")
	}
	for _, line := range out.failures {
		live.WriteString("FAIL: " + line + "\n")
	}
	if code != 1 || text != live.String() {
		t.Fatalf("--from-file of the live record gives exit %d and\n%s\nwant exit 1 and the live read's output\n%s", code, text, live.String())
	}
}

// A live read that cannot read the session's record, the stagings, the bot's groups, the audit
// log, a whole GitHub list, a member's pull request, the releases, or the planted fault's or the
// reader's comments gives no record to judge, so the command reads UNKNOWN. A group that Dispatch
// lists twice has no one mode, so the groups are unreadable too.
func TestBuildShadowLiveReadFailuresAreUnknown(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		answer  func(w http.ResponseWriter, r *http.Request) bool
		session string
		failOn  string
		want    string
	}{
		{name: "a session's record with an unknown key", session: `{"groups": [], "judged": true}`, want: "judged is a key the shape does not hold"},
		{name: "a session's record in the v155 shape", session: `{"passed": ["x"]}`, want: "passed is a key the shape does not hold"},
		{name: "a session's record with a group that does not say whether it counts", session: `{"groups": [{"stagings": [], "members": []}]}`,
			want: "groups[0].counted is absent"},
		{name: "a pull request without its merged flag", answer: func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/repos/acme/widgets/pulls/101" {
				return false
			}
			_, _ = fmt.Fprint(w, `{"number":101,"merged_at":null,"head":{"sha":"x"},"merge_commit_sha":null}`)
			return true
		}, want: "GitHub pull request #101: merged is absent"},
		{name: "a release without its tag", answer: func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/repos/acme/widgets/releases" {
				return false
			}
			_, _ = fmt.Fprint(w, `[{"published_at":null,"draft":true}]`)
			return true
		}, want: "rows[0].tag_name is absent"},
		{name: "the planted fault's comment", answer: func(w http.ResponseWriter, r *http.Request) bool {
			if !strings.HasPrefix(r.URL.Path, "/api/v2/comments/") {
				return false
			}
			http.NotFound(w, r)
			return true
		}, want: "the planted fault's comment " + shadowCommentID + " was not read"},
		{name: "a page of the issue's comments that ends before the list", answer: func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/api/v2/issues/INFRA-7964/comments" {
				return false
			}
			_, _ = fmt.Fprint(w, `{"items":[],"total":3,"limit":200,"offset":0}`)
			return true
		}, want: "the page at offset 0 is empty, but the list holds 3"},
		{name: "the audit log", failOn: "logging read", want: "exit status 1"},
		{name: "a staging without its fields", answer: func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/api/v2/merge-bot/staging" {
				return false
			}
			_, _ = fmt.Fprint(w, `{"stagings":[{"id":"x"}]}`)
			return true
		}, want: "Dispatch staging for 2026-12-23"},
		{name: "a partial list of merge-bot check runs", answer: func(w http.ResponseWriter, r *http.Request) bool {
			if !strings.HasSuffix(r.URL.Path, "/check-runs") {
				return false
			}
			_, _ = fmt.Fprint(w, `{"total_count":1,"check_runs":[]}`)
			return true
		}, want: "says 1 where the read enumerated 0"},
		{name: "a group without its mode", answer: func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/api/v2/merge-bot/groups" {
				return false
			}
			_, _ = fmt.Fprint(w, `{"groups":[{"id":"x","pass_at":"2026-12-23T10:00:00Z"}]}`)
			return true
		}, want: "Dispatch groups for 2026-12-23: groups[0].mode is absent"},
		{name: "no list of groups", answer: func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/api/v2/merge-bot/groups" {
				return false
			}
			_, _ = fmt.Fprint(w, `{"groups":null}`)
			return true
		}, want: "Dispatch groups for 2026-12-23: groups is null, and only a pointer takes null"},
		{name: "a group listed on two days", answer: func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/api/v2/merge-bot/groups" {
				return false
			}
			_, _ = fmt.Fprint(w, `{"groups":[{"id":"x","pass_at":"2026-12-23T10:00:00Z","mode":"stage"}]}`)
			return true
		}, want: "Dispatch groups for 2026-12-24 lists group x, which Dispatch groups for 2026-12-23 list too, so its mode is unread"},
		{name: "a group listed twice on one day", answer: func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/api/v2/merge-bot/groups" {
				return false
			}
			_, _ = fmt.Fprint(w, `{"groups":[{"id":"x","pass_at":"2026-12-23T10:00:00Z","mode":"stage"},{"id":"x","pass_at":"2026-12-23T10:00:00Z","mode":"land"}]}`)
			return true
		}, want: "Dispatch groups for 2026-12-23 lists group x twice, so its mode is unread"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			l := newShadowLive(t, tc.answer)
			l.stub.failOn = tc.failOn
			if tc.session != "" {
				l.mu.Lock()
				l.session = []byte(tc.session)
				l.mu.Unlock()
			}
			if _, err := l.collect(t); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("collect gave %v, want an error naming %q", err, tc.want)
			}
		})
	}
}

// The live read takes each group's mode from Dispatch's groups and reads the evidence of
// stage-mode groups alone: a group the bot admitted in land mode gets no read of its evidence, and
// a group with no mode makes the result UNKNOWN.
func TestBuildShadowLiveReadsEachGroupsMode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		group    string
		mode     string
		pushes   []string
		failures []string
		unknown  []string
	}{
		{"failed group admitted in land mode", "e05a272a-0909-5a1f-8bbb-08920930c938", "land", []string{shadowPassed + "/1"}, []string{
			"the session's record names staging " + shadowFailed + ", but the journal holds no stage-mode group " + shadowFailed + " on the build service from 2026-12-24T09:00:00Z to 2026-12-24T12:00:00Z",
			"the record holds 1 counted groups; at least 25 must count",
			"the session's record names staging " + shadowFailed + " as the planted fault's, but the journal holds no stage-mode group " + shadowFailed + " on the build service from 2026-12-24T09:00:00Z to 2026-12-24T12:00:00Z",
		}, nil},
		{"passed group with no mode", "efb01f24-12f8-5876-8e52-3a40fae0143c", "", []string{shadowFailed + "/1"},
			nil, []string{"group efb01f24-12f8-5876-8e52-3a40fae0143c of staging " + shadowPassed + " records no mode, so whether it is a stage-mode group is unread"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			l := newShadowLive(t, nil)
			l.mu.Lock()
			i := slices.IndexFunc(l.fixture.GroupModes, func(g shadowGroupMode) bool { return g.ID == tc.group })
			if i < 0 {
				l.mu.Unlock()
				t.Fatalf("pass.json names no group %s", tc.group)
			}
			l.fixture.GroupModes[i].Mode = tc.mode
			l.mu.Unlock()
			got, err := l.collect(t)
			if err != nil {
				t.Fatalf("collect: %v", err)
			}
			var pushes []string
			for _, g := range got.Groups {
				pushes = append(pushes, fmt.Sprintf("%s/%d", g.Staging, g.Push))
			}
			if !slices.Equal(pushes, tc.pushes) {
				t.Errorf("read the evidence of pushes %q, want %q", pushes, tc.pushes)
			}
			out := checkBuildShadow(got, l.o)
			if !slices.Equal(out.failures, tc.failures) || !slices.Equal(out.unknown, tc.unknown) {
				t.Errorf("failures %q, unknowns %q: want %q and %q", out.failures, out.unknown, tc.failures, tc.unknown)
			}
		})
	}
}

// A staging commit with no query file in --query-dir leaves the list of //... at it unread, so
// only that run's coverage reads UNKNOWN; pass.json alone fails on the count of its groups.
func TestBuildShadowMissingQueryFileIsUnknownForItsRun(t *testing.T) {
	t.Parallel()
	l := newShadowLive(t, nil)
	if err := os.Remove(filepath.Join(l.queries, sha("6b6b")+".jsonl")); err != nil {
		t.Fatal(err)
	}
	got, err := l.collect(t)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	out := checkBuildShadow(got, l.o)
	want := "run " + shadowFailed + "/1: no list of //... at its commit was given (--query-dir)"
	count := "the record holds 1 counted groups; at least 25 must count"
	if !slices.Equal(out.failures, []string{count}) || !slices.Equal(out.unknown, []string{want}) {
		t.Fatalf("failures %q, unknowns %q: want the failure %q and the UNKNOWN %q alone", out.failures, out.unknown, count, want)
	}
}

// The reader's comments are read a page at a time, by offset, until the issue's total, and only
// those that name a version of the record's artifact are kept.
func TestBuildShadowPagesTheIssuesComments(t *testing.T) {
	t.Parallel()
	comment := func(id, body string) map[string]any {
		return map[string]any{"id": id, "issue_key": "INFRA-7964", "created_at": "2026-12-24T11:00:00Z", "edited_at": nil, "deleted_at": nil,
			"author": map[string]any{"kind": "session", "id": shadowReaderSession, "proven": true}, "body": body}
	}
	all := []any{
		comment("01a2a7f0-0000-7000-8000-000000000001", "Planted fault: #104 fails on purpose."),
		comment("01a2a7f0-0000-7000-8000-000000000002", "Read merge-bot-record-json@v2."),
		comment("01a2a7f0-0000-7000-8000-000000000003", "Read other-merge-bot-record-json@v3."),
		comment("01a2a7f0-0000-7000-8000-000000000004", "Read merge-bot-record-json@v3, each comparison."),
	}
	var mu sync.Mutex
	var offsets []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		offset, err := strconv.Atoi(q.Get("offset"))
		if r.URL.Path != "/api/v2/issues/INFRA-7964/comments" || q.Get("limit") != "200" || err != nil || offset < 0 || offset > len(all) {
			t.Errorf("unexpected read %s", r.URL)
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		offsets = append(offsets, q.Get("offset"))
		mu.Unlock()
		// One comment a page, whatever the limit.
		_ = json.NewEncoder(w).Encode(map[string]any{"items": all[offset:min(offset+1, len(all))], "total": len(all), "limit": 200, "offset": offset})
	}))
	t.Cleanup(server.Close)
	c := &apiClient{http: server.Client(), dispatch: server.URL}
	kept, err := c.readerComments(t.Context(), "INFRA-7964", "merge-bot-record-json")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, k := range kept {
		ids = append(ids, k.ID)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"01a2a7f0-0000-7000-8000-000000000002", "01a2a7f0-0000-7000-8000-000000000004"}; !slices.Equal(ids, want) || !slices.Equal(offsets, []string{"0", "1", "2", "3"}) {
		t.Fatalf("kept %q after reading offsets %q, want %q after offsets 0 to 3", ids, offsets, want)
	}
}
