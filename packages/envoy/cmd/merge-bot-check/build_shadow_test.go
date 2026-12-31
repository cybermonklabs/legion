package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Passing controls: each world is read live through the stand-ins and replayed from its
// recording, and both pass.
func TestBuildShadowPasses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		world func(*testing.T) *shadowWorld
		want  []string
	}{
		{"a-first-run-passed-and-no-second-run", newShadowWorld, []string{
			"group e05a272a-0909-5a1f-8bbb-000000000001 holds 2 of size 2",
			"staging 01a2a77e-4500-7000-8000-000000000001: the bot gave passed (outcome passed, verdict passed)",
			"staging 01a2a77e-4600-7000-8000-000000000002: the second run runs exactly its target set //c:c_test",
			"comment c-1 on INFRA-7964, written at 2026-12-24T10:30:00Z before the planted group 01a2a77e-4600-7000-8000-000000000002 started at 2026-12-24T11:00:00Z, names #104 and //c:c_test",
			"the train's full run gives passed: new failures none",
		}},
		{"b-second-run-runs-the-new-failure-alone", newShadowWorldB, []string{
			"staging 01a2a77e-4500-7000-8000-000000000001: the second run runs exactly its target set //a:a_test",
			"//a:a_test: first run failed, second run failed, train failed, base match no",
			"//b:b_test: first run failed, second run not run, train failed, base match yes",
			"staging 01a2a77e-4500-7000-8000-000000000001: the bot gave failed (outcome failed, verdict leaves)",
			"the train's full run gives failed: new failures //a:a_test",
		}},
		{"c-two-runs-of-main-at-the-base-give-no-base-records", newShadowWorldC, []string{
			"staging 01a2a77e-4500-7000-8000-000000000001: Dispatch lists 2 accepted runs of main at the base " + sha("b0b0") +
				"; like the bot, which takes exactly one, the check reads no failure records at the base",
			"staging 01a2a77e-4500-7000-8000-000000000001: the second run runs exactly its target set //a:a_test, //b:b_test",
			"the train's full run gives failed: new failures //a:a_test, //b:b_test",
		}},
		{"d-a-first-run-that-fails-on-the-base-alone-lands", newShadowWorldD, []string{
			"staging 01a2a77e-4500-7000-8000-000000000001: the bot gave passed (outcome failed, verdict lands)",
			"the train's full run gives passed: new failures none",
		}},
		{"e-a-second-run-with-no-result-then-a-run-again-that-passes", func(t *testing.T) *shadowWorld {
			w := newShadowWorldB(t)
			w.resetPushes(shadowGroupStaging)
			w.push(shadowGroupStaging, 1, "first", nil, 0, map[string]string{shadowA: "FAILED", shadowB: "FAILED"}, map[string][]string{shadowA: {"new-a"}, shadowB: {"base-b"}})
			w.noResult(shadowGroupStaging, 2, "second_run", []string{shadowA}, 1)
			w.push(shadowGroupStaging, 3, "runs_again", []string{shadowA}, 1, nil, nil)
			s := w.staging(shadowGroupStaging)
			s.Verdict, s.Left = "passed", []dispatchStagingLeft{}
			w.train = nil
			w.trainRun(map[string]string{shadowB: "FAILED"}, map[string]string{shadowB: "base-b"})
			return w
		}, []string{
			"staging 01a2a77e-4500-7000-8000-000000000001: the second run runs exactly its target set //a:a_test",
			"//a:a_test: first run failed, second run passed, train passed, base match no",
			"staging 01a2a77e-4500-7000-8000-000000000001: the bot gave passed (outcome passed, verdict passed)",
		}},
		{"f-a-second-run-with-no-result-then-an-outside-cancel-push-that-passes", func(t *testing.T) *shadowWorld {
			w := newShadowWorldB(t)
			w.resetPushes(shadowGroupStaging)
			w.push(shadowGroupStaging, 1, "first", nil, 0, map[string]string{shadowA: "FAILED", shadowB: "FAILED"}, map[string][]string{shadowA: {"new-a"}, shadowB: {"base-b"}})
			w.noResult(shadowGroupStaging, 2, "second_run", []string{shadowA}, 1)
			w.push(shadowGroupStaging, 3, "outside_cancel", []string{shadowA}, 1, nil, nil)
			s := w.staging(shadowGroupStaging)
			s.Verdict, s.Left = "passed", []dispatchStagingLeft{}
			w.train = nil
			w.trainRun(map[string]string{shadowB: "FAILED"}, map[string]string{shadowB: "base-b"})
			return w
		}, []string{
			"staging 01a2a77e-4500-7000-8000-000000000001: the second run runs exactly its target set //a:a_test",
			"//a:a_test: first run failed, second run passed, train passed, base match no",
		}},
		// A second run is a push that names targets, whatever its reason.
		{"a-second-run-whose-reason-is-retry", func(t *testing.T) *shadowWorld {
			w := newShadowWorldB(t)
			w.staging(shadowGroupStaging).Pushes[1].Reason = "retry"
			return w
		}, []string{"staging 01a2a77e-4500-7000-8000-000000000001: the second run runs exactly its target set //a:a_test"}},
		// The train's records of a sharded test come from each shard's final test.log.
		{"a-failed-shard-whose-records-match-the-base", func(t *testing.T) *shadowWorld {
			w := newShadowWorldD(t)
			w.train[0].logs[shadowB] = []shadowTrainLog{{path: "shard_1_of_2/test.log", text: "base-b", status: "FAILED", run: 1, shard: 1, attempt: 1}}
			return w
		}, []string{"the train's full run gives passed: new failures none"}},
		// failed_targets.sh keeps the logs of FAILED results alone: a passing shard's log adds no record.
		{"a-passing-shard-with-a-log-adds-no-record", func(t *testing.T) *shadowWorld {
			w := newShadowWorldD(t)
			w.train[0].logs[shadowB] = []shadowTrainLog{
				{path: "shard_1_of_2/test.log", text: "base-b", status: "FAILED", run: 1, shard: 1, attempt: 1},
				{path: "shard_2_of_2/test.log", text: "a passing shard's output", status: "PASSED", run: 1, shard: 2, attempt: 1},
			}
			return w
		}, []string{"the train's full run gives passed: new failures none"}},
		// The bot takes a part with no test target, which Bazel ends with exit 4, as passed.
		{"a-build-only-part-that-exits-4", func(t *testing.T) *shadowWorld {
			w := newShadowWorld(t)
			w.buildOnlyPart(shadowGroupStaging, 1)
			return w
		}, []string{"staging 01a2a77e-4500-7000-8000-000000000001: the bot gave passed (outcome passed, verdict passed)"}},
		// The bot counts FLAKY as failed in a part that exits 3, and a FLAKY never matches the
		// base, which needs FAILED: //b:b_test stays in the set beside //a:a_test.
		{"a-flaky-test-in-a-failed-part-is-in-the-set", func(t *testing.T) *shadowWorld {
			w := newShadowWorldB(t)
			w.resetPushes(shadowGroupStaging)
			w.push(shadowGroupStaging, 1, "first", nil, 0, map[string]string{shadowA: "FAILED", shadowB: "FLAKY"}, map[string][]string{shadowA: {"new-a"}, shadowB: {"base-b"}})
			w.push(shadowGroupStaging, 2, "second_run", []string{shadowA, shadowB}, 1, map[string]string{shadowA: "FAILED"}, map[string][]string{shadowA: {"new-a"}})
			return w
		}, []string{"staging 01a2a77e-4500-7000-8000-000000000001: the second run runs exactly its target set //a:a_test, //b:b_test"}},
		// A label at the end of a sentence, before its full stop, is named.
		{"a-comment-that-ends-with-the-test", func(t *testing.T) *shadowWorld {
			w := newShadowWorld(t)
			w.comments[0].Body = "Planted break for the rehearsal: #104 breaks //c:c_test."
			return w
		}, []string{"comment c-1 on INFRA-7964, written at 2026-12-24T10:30:00Z before the planted group 01a2a77e-4600-7000-8000-000000000002 started at 2026-12-24T11:00:00Z, names #104 and //c:c_test"}},
		// A member in brackets is named.
		{"a-comment-that-names-the-member-in-parentheses", func(t *testing.T) *shadowWorld {
			w := newShadowWorld(t)
			w.comments[0].Body = "Planted break for the rehearsal: (#104) makes //c:c_test fail."
			return w
		}, []string{"comment c-1 on INFRA-7964, written at 2026-12-24T10:30:00Z before the planted group 01a2a77e-4600-7000-8000-000000000002 started at 2026-12-24T11:00:00Z, names #104 and //c:c_test"}},
		// A label in backticks is named.
		{"a-comment-that-quotes-the-test-in-backticks", func(t *testing.T) *shadowWorld {
			w := newShadowWorld(t)
			w.comments[0].Body = "Planted break for the rehearsal: #104 makes `//c:c_test` fail."
			return w
		}, []string{"comment c-1 on INFRA-7964, written at 2026-12-24T10:30:00Z before the planted group 01a2a77e-4600-7000-8000-000000000002 started at 2026-12-24T11:00:00Z, names #104 and //c:c_test"}},
		// Main's run at the base is read from the day of the base commit, here 15 days before the
		// read, outside the 14 days whose stagings the check scans for --group and --planted.
		{"a-base-run-whose-landing-staging-is-15-days-before-the-read", func(t *testing.T) *shadowWorld {
			w := newShadowWorldB(t)
			land := w.staging(shadowLandStaging)
			land.StartedAt = shadowTime("2026-12-12T09:00:00Z")
			ended := shadowTime("2026-12-12T10:00:00Z")
			land.EndedAt = &ended
			w.baseDates[shadowBaseCommit] = shadowTime("2026-12-12T09:30:00Z")
			return w
		}, []string{"staging 01a2a77e-4500-7000-8000-000000000001: the second run runs exactly its target set //a:a_test"}},
		{"a-group-that-holds-every-ready-pull-request", func(t *testing.T) *shadowWorld {
			w := newShadowWorld(t)
			w.groupSizes[shadowGroupID] = 3
			return w
		}, []string{"group e05a272a-0909-5a1f-8bbb-000000000001 holds 2 members, every ready pull request, below its size 3"}},
		{"a-staging-on-the-fourteenth-day", func(t *testing.T) *shadowWorld {
			w := newShadowWorld(t)
			w.staging(shadowGroupStaging).StartedAt = shadowTime("2026-12-13T10:00:00Z")
			w.groupOf(shadowGroupID).PassAt = shadowTime("2026-12-13T09:59:00Z")
			return w
		}, []string{"group e05a272a-0909-5a1f-8bbb-000000000001 holds 2 of size 2"}},
		{"a-comment-edited-before-the-start", func(t *testing.T) *shadowWorld {
			w := newShadowWorld(t)
			w.comments[0].EditedAt = new(shadowTime("2026-12-24T10:45:00Z"))
			return w
		}, []string{"comment c-1 on INFRA-7964, written at 2026-12-24T10:30:00Z before the planted group 01a2a77e-4600-7000-8000-000000000002 started at 2026-12-24T11:00:00Z, names #104 and //c:c_test"}},
		{"a-comment-on-the-second-page", func(t *testing.T) *shadowWorld {
			w := newShadowWorld(t)
			planted := w.comments[0]
			w.comments = nil
			for i := range 250 {
				w.comments = append(w.comments, w.comment("other-"+strconv.Itoa(i), "2026-12-24T09:00:00Z", "a note on the rehearsal"))
			}
			w.comments = append(w.comments, planted)
			return w
		}, []string{"comment c-1 on INFRA-7964, written at 2026-12-24T10:30:00Z before the planted group 01a2a77e-4600-7000-8000-000000000002 started at 2026-12-24T11:00:00Z, names #104 and //c:c_test"}},
		{"a-merge-bot-post-for-another-group-at-a-member-head", func(t *testing.T) *shadowWorld {
			w := newShadowWorld(t)
			w.journal = append(w.journal, dispatchJournalEntry{ID: 5, Staging: shadowLandStaging, Action: "success_posted", MainBefore: sha("c0c0"), Layers: []dispatchJournalLayer{},
				IntendedAt: shadowTime("2026-12-24T10:21:00Z")})
			external := "merge-bot-merge-5"
			w.checks[sha("a1a1")] = []shadowCheckRun{{ID: 9, Name: "merge-bot", HeadSHA: sha("a1a1"), StartedAt: shadowTime("2026-12-24T10:21:00Z"), ExternalID: &external}}
			return w
		}, []string{"PASS: build-shadow"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			text := checkShadowWorld(t, tc.world(t), fixtureCase{tc.name, 0, "PASS: build-shadow"}, nil)
			for _, want := range tc.want {
				if !strings.Contains(text, want+"\n") {
					t.Errorf("the output holds no line %q:\n%s", want, text)
				}
			}
		})
	}
}

// The live read lists Dispatch's stagings for the 14 UTC days that end on the day of the read,
// the groups of each staging's start day and the day before, and the merge journal from the day
// before the earlier start through the day of the read.
func TestBuildShadowLiveReadsItsDays(t *testing.T) {
	t.Parallel()
	w := newShadowWorld(t)
	code, text, record, served := w.live(t)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, text)
	}
	day := func(path, date string) string { return path + "?day=" + date + "&repo=acme%2Fwidgets" }
	var want []string
	for _, date := range []string{"2026-12-13", "2026-12-19", "2026-12-26"} {
		want = append(want, day("/api/v2/merge-bot/staging", date))
	}
	for _, date := range []string{"2026-12-23", "2026-12-24", "2026-12-26"} {
		want = append(want, day("/api/v2/merge-bot/journal", date))
	}
	want = append(want, day("/api/v2/merge-bot/groups", "2026-12-23"), day("/api/v2/merge-bot/groups", "2026-12-24"),
		"/api/v2/issues/INFRA-7964/comments?limit=200&offset=0",
		"/repos/acme/widgets/actions/runs?created=2026-12-24T10%3A00%3A00Z..2026-12-26T11%3A59%3A59Z&page=1&per_page=100")
	for _, read := range want {
		if !slices.Contains(served.reads, read) {
			t.Errorf("no read of %s: %q", read, served.reads)
		}
	}
	ended := func(date string) string {
		return "/api/v2/merge-bot/staging?by=ended&day=" + date + "&repo=acme%2Fwidgets"
	}
	for _, read := range []string{"/repos/acme/widgets/commits/" + shadowBaseCommit + "?", ended("2026-12-23"), ended("2026-12-26")} {
		if !slices.Contains(served.reads, read) {
			t.Errorf("no read of %s, the base commit's date and the stagings that ended from it through the read: %q", read, served.reads)
		}
	}
	for _, read := range []string{day("/api/v2/merge-bot/staging", "2026-12-12"), day("/api/v2/merge-bot/journal", "2026-12-22"), ended("2026-12-22")} {
		if slices.Contains(served.reads, read) {
			t.Errorf("a read of %s, outside the days the check reads", read)
		}
	}
	b, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	var recorded struct {
		ReadAt      string   `json:"read_at"`
		StagingDays []string `json:"staging_days"`
	}
	if err := json.Unmarshal(b, &recorded); err != nil {
		t.Fatal(err)
	}
	if recorded.ReadAt != "2026-12-26T12:00:00Z" || len(recorded.StagingDays) != 14 || recorded.StagingDays[0] != "2026-12-26" || recorded.StagingDays[13] != "2026-12-13" {
		t.Errorf("the record holds read_at %q and staging days %q, want 2026-12-26T12:00:00Z and the 14 days from 2026-12-26 back to 2026-12-13", recorded.ReadAt, recorded.StagingDays)
	}
	if creates := slices.DeleteFunc(slices.Clone(served.stub.calls), func(call string) bool { return !strings.HasPrefix(call, "gcloud logging read") }); len(creates) != 3 {
		t.Errorf("%d audit reads, want one for each of the three pushes: %q", len(creates), creates)
	}
}

// A recording whose evidence was not read never passes.
func TestBuildShadowRecordThatReadNothingIsUnknown(t *testing.T) {
	t.Parallel()
	_, _, record, _ := newShadowWorld(t).live(t)
	b, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, key string
		value     any
		want      string
	}{
		{"no stagings", "stagings", nil, "UNKNOWN: the record holds no read of the bot's stagings"},
		{"no train part", "train", []any{}, "UNKNOWN: no train run was read"},
		{"no comments", "comments", nil, "UNKNOWN: the comments of INFRA-7964 were not read"},
		{"no groups", "groups", nil, "UNKNOWN: Dispatch's groups were not read"},
		{"no journal", "journal", nil, "UNKNOWN: the bot's merge journal was not read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var r map[string]any
			if err := json.Unmarshal(b, &r); err != nil {
				t.Fatal(err)
			}
			r[tc.key] = tc.value
			code, text := replayRecord(t, "build-shadow", r)
			checkResult(t, fixtureCase{tc.name, 3, tc.want}, code, text)
		})
	}
}

func TestBuildShadowUnreadableRecordIsUnknown(t *testing.T) {
	t.Parallel()
	for name, content := range map[string]string{"not JSON": "{", "a list": "[]"} {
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
	_, _, record, _ := newShadowWorld(t).live(t)
	const other = "0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f"
	for _, tc := range []struct {
		name  string
		flags []string
		code  int
		want  string
	}{
		{"same group", []string{"--group", shadowGroupCommit}, 0, "PASS: build-shadow"},
		{"another group", []string{"--group", other}, 3, `--group "` + other + `" differs from the recorded group`},
		{"another planted group", []string{"--planted", other}, 3, `--planted "` + other + `" differs from the recorded planted`},
		{"another repository", []string{"--repo", "other/repo"}, 3, `--repo="other/repo" differs from recorded "acme/widgets"`},
		{"another principal", []string{"--principal", "other@example.com"}, 3, `--principal "other@example.com" differs from the recorded principal`},
		{"another objects source", []string{"--objects", "gs://other-bucket/out/legion/"}, 3, `--objects "gs://other-bucket/out/legion/" differs from the recorded objects`},
		{"a train run", []string{"--train-run", shadowTrainRun}, 2, "--train-run applies to a live run, not to --from-file"},
		{"a query directory", []string{"--query-dir", "queries"}, 2, "--query-dir applies to a live run, not to --from-file"},
		{"an issue", []string{"--issue", "INFRA-1"}, 2, "--issue applies to a live run, not to --from-file"},
		{"an invalid group", []string{"--group", "main"}, 2, "--group must be a 40-hex staging commit"},
		{"the v155 window", []string{"--since", "2026-12-24T09:00:00Z"}, 2, "flag provided but not defined: -since"},
		{"the v155 session file", []string{"--session", "s.json"}, 2, "flag provided but not defined: -session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), append([]string{"build-shadow", "--from-file", record}, tc.flags...), &stdout, &stderr)
			if text := stdout.String() + stderr.String(); code != tc.code || !strings.Contains(text, tc.want) {
				t.Errorf("exit %d with %q, want %d naming %q", code, text, tc.code, tc.want)
			}
		})
	}
}

func TestBuildShadowLiveArguments(t *testing.T) {
	t.Parallel()
	const other = "0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f"
	manager := []string{"--cluster", "build-cluster", "--project", "build-project", "--namespace", "builds-ns", "--principal", shadowPrincipal}
	line := func(drop string, extra ...string) []string {
		args := []string{"build-shadow", "--repo", "acme/widgets"}
		for _, pair := range [][2]string{{"--group", shadowGroupCommit}, {"--planted", shadowPlantedCommit}, {"--train-run", shadowTrainRun}, {"--objects", stubObjects}, {"--query-dir", "q"}} {
			if pair[0] != drop {
				args = append(args, pair[0], pair[1])
			}
		}
		if drop != "manager" {
			args = append(args, manager...)
		}
		return append(args, extra...)
	}
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"the v155 run line", []string{"build-shadow", "--repo", "cybermonklabs/legion", "--since", "2026-12-24T09:00:00Z", "--until", "2026-12-24T12:00:00Z"}, "flag provided but not defined: -since"},
		{"no group", line("--group"), "--group must be a 40-hex staging commit: the staging commit of the group of the largest size"},
		{"no planted group", line("--planted"), "--planted must be a 40-hex staging commit: the staging commit of the group with the planted break"},
		{"a short group", line("--group", "--group", "5a5a5a5"), "--group must be a 40-hex staging commit"},
		{"one commit twice", line("--planted", "--planted", shadowGroupCommit), "--group and --planted must name two different staging commits"},
		{"no train run", line("--train-run"), "build-shadow requires --train-run, the gs:// URL of a run-record.json of the train's full run"},
		{"a train run that is no gs:// URL", line("", "--train-run", "https://example.com/run-record.json"), "--train-run must be the gs:// URL of a run-record.json"},
		{"one train run twice", line("", "--train-run", shadowTrainRun), "--train-run names gs://train-runs/out/legion/run-1/run-record.json twice"},
		{"no objects source", line("--objects"), "--objects must be the gs:// prefix of the Jobs' objects"},
		{"no query directory", line("--query-dir"), "build-shadow requires --query-dir"},
		{"no build manager", line("manager"), "build-shadow requires --principal"},
		{"an invalid issue", line("", "--issue", "infra 7964"), "--issue must name a Dispatch issue, such as INFRA-7964"},
		{"an invalid prefix", line("", "--ref-prefix", "refs/heads/x/"), "--ref-prefix must name the build tester branch prefix"},
		{"another group that is not hex", line("--group", "--group", strings.Repeat("g", 40)), "--group must be a 40-hex staging commit"},
		{"a planted commit in capitals", line("--planted", "--planted", strings.ToUpper(other)), "--planted must be a 40-hex staging commit"},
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

func TestBuildShadowHelpGivesPurposeEvidenceRulesAndExits(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"build-shadow", "--help"}, &stdout, &stderr); code != 0 {
		t.Fatalf("help exit = %d: %s%s", code, &stdout, &stderr)
	}
	text := stdout.String() + stderr.String()
	for _, want := range []string{
		"the train's full run", "planted break", "Evidence:", "Rules:", "second run", "target set", "failure records", "named_of", "run-record.json", "artifacts",
		"comment", "INFRA-7964", "14 UTC days", "largest size", "every ready pull request", "Exit status: 0 PASS, 1 FAIL, 2 invalid arguments, 3 UNKNOWN",
		"-group", "-planted", "-train-run", "-issue", "-objects", "-query-dir", "-ref-prefix", "-principal", "-cluster", "-project", "-namespace",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("help omits %q:\n%s", want, text)
		}
	}
	for _, gone := range []string{"-since", "-until", "-session", "-record-issue", "-record-artifact", "merged_stack"} {
		if strings.Contains(text, gone) {
			t.Errorf("help still names %q:\n%s", gone, text)
		}
	}
	stdout.Reset()
	stderr.Reset()
	if code := run(t.Context(), []string{"--help"}, &stdout, &stderr); code != 0 || !strings.Contains(stderr.String(), "  build-shadow   Checks the bot's rehearsal on the build service") {
		t.Errorf("top-level help (exit %d) lists no build-shadow purpose: %s", code, &stderr)
	}
}

// Spec R3: build-shadow's code names no bucket, workflow, identity or operator: each location
// comes from a flag. The control is a planted literal of each kind, which the scan must find. An
// import path names a Go module, not a location the check reads, so the scan leaves the import
// block out; a second control shows it still finds a literal after that block.
func TestBuildShadowCodeNamesNoLocation(t *testing.T) {
	t.Parallel()
	forbidden := []string{"gs://theorem", "gs://build", ".iam.gserviceaccount.com", ".github/workflows/", "cybermonklabs", "sjawhar"}
	scan := func(text string) []string {
		var found []string
		for _, f := range forbidden {
			if strings.Contains(text, f) {
				found = append(found, f)
			}
		}
		return found
	}
	withoutImports := func(source string) string {
		start := strings.Index(source, "\nimport (\n")
		if start < 0 {
			return source
		}
		end := strings.Index(source[start:], "\n)\n")
		if end < 0 {
			return source
		}
		return source[:start] + source[start+end+len("\n)\n"):]
	}
	if found := scan("gs://theorem-build-io/out/ gs://build-objects/ dispatch@x.iam.gserviceaccount.com .github/workflows/ci.yaml cybermonklabs/legion sjawhar"); len(found) != len(forbidden) {
		t.Fatalf("the scan finds %q of the planted literals, want all of %q", found, forbidden)
	}
	const imported = "package main\n\nimport (\n\t\"github.com/sjawhar/envoy/clock\"\n)\n\n"
	if found := scan(withoutImports(imported + "const who = \"sjawhar\"\n")); !slices.Equal(found, []string{"sjawhar"}) {
		t.Fatalf("the scan finds %q in a literal after the import block, want [sjawhar]", found)
	}
	if found := scan(withoutImports(imported + "const who = \"\"\n")); len(found) != 0 {
		t.Fatalf("the scan finds %q in an import path", found)
	}
	files, err := filepath.Glob("build_shadow*.go")
	if err != nil {
		t.Fatal(err)
	}
	files = slices.DeleteFunc(files, func(name string) bool { return strings.HasSuffix(name, "_test.go") })
	if len(files) == 0 {
		t.Fatal("UNKNOWN: the scan read no build_shadow source")
	}
	for _, name := range files {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if found := scan(withoutImports(string(b))); len(found) > 0 {
			t.Errorf("%s names %q", name, found)
		}
	}
}
