package api

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func newTellerCase(t *testing.T, mode string) (*MergeBotTeller, *store.Store, mergebot.StagingLeft) {
	t.Helper()
	return newTellerCaseLeaving(t, mode, nil)
}

// newTellerCaseLeaving is newTellerCase whose staging ends with the departure that leave makes of
// its conflict, a staging that left members (StagingLeaves); a nil leave keeps the conflict.
func newTellerCaseLeaving(t *testing.T, mode string, leave func(*mergebot.StagingLeft)) (*MergeBotTeller, *store.Store, mergebot.StagingLeft) {
	t.Helper()
	database := storetest.Open(t)
	ctx := t.Context()
	for _, sql := range []string{
		`insert into projects(key,name,default_assignee,visibility,owner) values('HIDDEN','Hidden project','alice','private','alice')`,
		`insert into issues(key,project_key,number,title,status,created_by,rank) values('HIDDEN-1','HIDDEN',1,'Hidden issue','todo','{"kind":"user","id":"alice"}','U')`,
	} {
		if _, err := database.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	var now time.Time
	if err := database.Pool.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	priority := 2
	group := mergebot.Group{Repo: "acme/widgets", ID: uuid.Must(uuid.NewV7()), BaseSHA: "base", Mode: mode, Size: 4, PassAt: now, Judgement: storetest.Judgement(t, database.Pool, now), Members: []mergebot.Member{{Number: 2, Head: strings.Repeat("b", 40), Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "HIDDEN-1", Project: "HIDDEN", Priority: &priority, BoardRank: "secret-rank"}}}}
	s := mergebotstore.New(database.Pool)
	if ok, err := s.RecordGroup(ctx, group); err != nil || !ok {
		t.Fatalf("group: %t %v", ok, err)
	}
	staging := mergebot.Staging{Repo: group.Repo, ID: uuid.Must(uuid.NewV7()), Group: group.ID, BaseSHA: group.BaseSHA, Members: group.Members}
	if ok, err := s.StartStaging(ctx, staging); err != nil || !ok {
		t.Fatalf("staging: %t %v", ok, err)
	}
	left := mergebot.StagingLeft{Repo: group.Repo, Staging: staging.ID, Number: 2, Head: group.Members[0].Head, IssueKey: "HIDDEN-1", Reason: mergebot.LeftConflict, Test: "pkg/x.go"}
	verdict := mergebot.StagingConflict
	if leave != nil {
		leave(&left)
		verdict = mergebot.StagingLeaves
	}
	if ok, err := s.EndStaging(ctx, staging.Repo, staging.ID, 0, 0, verdict, []mergebot.StagingLeft{left}, nil, mergebot.ModeLand); err != nil || !ok {
		t.Fatalf("end: %t %v", ok, err)
	}
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Events: broker})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documents) })
	return NewMergeBotTeller(Deps{Store: database, Docs: documents, Events: broker}), database, left
}

func TestMergeBotTellerExplainsEachDepartureWithoutPrivateRankText(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, mode, reason, test, explanation, evidence string
		run                                             int64
	}{
		{"conflict", mergebot.ModeStage, mergebot.LeftConflict, "pkg/x.go", "Reason: it conflicts with main and the pull requests before it in the staging.", "Run: none (no commit was built)\nFiles:\n```\npkg/x.go\n```", 0},
		{"cancelled", mergebot.ModeStage, mergebot.LeftCancelledThrice, "shard (x86-64-3)", "Reason: the staging work was cancelled 3 times.", "Run: https://github.com/acme/widgets/actions/runs/401\nCancelled work:\n```\nshard (x86-64-3)\n```", 401},
		{"start cancelled", mergebot.ModeStage, mergebot.LeftCancelledThrice, "start", "Reason: the staging work was cancelled 3 times.", "Run: none (no staging run was selected)\nCancelled work:\n```\nstart\n```", 0},
		{"land", mergebot.ModeLand, mergebot.LeftOwnFailure, "//pkg:x_test", "Reason: the failed test reads a file that this pull request changes.", "Run: https://github.com/acme/widgets/actions/runs/402\nFailed test:\n```\n//pkg:x_test\n```", 402},
		{"group check", mergebot.ModeLand, mergebot.LeftGroupCheckFailed, "check-group-2", "Reason: the staging run did not prove a required check of this pull request's issue.", "Run: https://github.com/acme/widgets/actions/runs/406\nThe merge bot holds this head until a new head.\nUnproved check:\n```\ncheck-group-2\n```", 406},
		{"review refusal", mergebot.ModeLand, mergebot.LeftRefused, "REVIEW_REQUIRED", "Reason: GitHub refused the merge and reported an unmet review requirement at this head.", "The merge bot holds this head until a new review event or a new head.\nGitHub review decision:\n```\nREVIEW_REQUIRED\n```", 407},
		{"not ready", mergebot.ModeLand, mergebot.LeftNotReady, "design_gate_not_open", "Reason: it was not ready when the merge bot read it again.", "Run: https://github.com/acme/widgets/actions/runs/403\nNot ready:\n```\ndesign_gate_not_open\n```", 403},
		{"failed alone", mergebot.ModeLand, mergebot.LeftFailedAlone, "//pkg:x_test, //z:z_test", "Reason: its staging held only it, or only its stack's layers, and failed on failed-target evidence that is not complete, which names no other cause.", "Run: https://github.com/acme/widgets/actions/runs/404\nThe merge bot holds these heads until a head of this unit changes.\nFailed tests:\n```\n//pkg:x_test\n//z:z_test\n```", 404},
		{"layer below left", mergebot.ModeLand, mergebot.LeftLayerBelow, "#2", "Reason: the layer it stands on left this staging, and a layer cannot stay in a group without it.", "Run: https://github.com/acme/widgets/actions/runs/405\nLayer below:\n```\n#2\n```", 405},
	} {
		t.Run(tc.name, func(t *testing.T) {
			teller, database, left := newTellerCase(t, tc.mode)
			left.Reason, left.Test, left.Run = tc.reason, tc.test, tc.run
			if told, err := teller.Tell(t.Context(), left); !told || err != nil {
				t.Fatalf("Tell = %t %v", told, err)
			}
			var body, kind, actor, commentID string
			if err := database.Pool.QueryRow(t.Context(), `select body,author->>'kind',author->>'id',id::text from comments`).Scan(&body, &kind, &actor, &commentID); err != nil {
				t.Fatal(err)
			}
			for _, text := range []string{tc.explanation, tc.evidence} {
				if !strings.Contains(body, text) {
					t.Errorf("missing %q in %q", text, body)
				}
			}
			for _, secret := range []string{"HIDDEN", "secret-rank", "priority", "P2"} {
				if strings.Contains(body, secret) {
					t.Errorf("private text %q leaked in %q", secret, body)
				}
			}
			if strings.Contains(body, "The merge bot is in stage mode:") != (tc.mode == mergebot.ModeStage) {
				t.Errorf("wrong stage notice: %s", body)
			}
			node, held, err := graphstore.ReadNode[graphstore.NoAttributes](t.Context(), database.Pool, graphstore.KindComment, commentID)
			if err != nil || !held || node.Visibility != graphstore.VisibilityProject {
				t.Fatalf("comment node = %+v, held %t: %v", node, held, err)
			}
			if kind != "system" || actor != "merge-bot" {
				t.Errorf("comment actor = %s/%s", kind, actor)
			}
			var n int
			if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where type='comment.created' and actor->>'id'='merge-bot'`).Scan(&n); err != nil || n != 1 {
				t.Fatalf("comment events = %d: %v", n, err)
			}
		})
	}
}

func TestMergeBotTellerNamesPersonOrderOnHolderConflict(t *testing.T) {
	t.Parallel()
	left := mergebot.StagingLeft{
		Repo: "cybermonklabs/legion", Number: 1, Head: strings.Repeat("a", 40),
		Reason: mergebot.LeftConflict, Test: "a.go",
		Detail: "dispatch://INFRA-1/ask/019404f0-0000-7000-8000-000000000001",
	}
	body, err := mergeBotTellBody(left, mergebot.ModeLand)
	if err != nil || !strings.Contains(body, left.Detail) || !strings.Contains(body, "merges main") {
		t.Fatalf("holder conflict comment = %q, %v", body, err)
	}
}

func TestMergeBotTellerRollsBackAQueuedCommentFailure(t *testing.T) {
	t.Parallel()
	teller, database, left := newTellerCase(t, mergebot.ModeStage)
	if _, err := database.Pool.Exec(t.Context(), `alter table comments add constraint planted_tell_failure check (author->>'id' <> 'merge-bot')`); err != nil {
		t.Fatal(err)
	}
	if told, err := teller.Tell(t.Context(), left); err == nil || told {
		t.Fatalf("refused Tell = %t %v", told, err)
	}
	var n int
	if err := database.Pool.QueryRow(t.Context(), `select (select count(*) from merge_bot_tells)+(select count(*) from comments)+(select count(*) from events where type='comment.created')`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("failed transaction left %d rows: %v", n, err)
	}
	if _, err := database.Pool.Exec(t.Context(), `alter table comments drop constraint planted_tell_failure`); err != nil {
		t.Fatal(err)
	}
	if told, err := teller.Tell(t.Context(), left); !told || err != nil {
		t.Fatalf("retry Tell = %t %v", told, err)
	}
	if told, err := teller.Tell(t.Context(), left); told || err != nil {
		t.Fatalf("duplicate Tell = %t %v", told, err)
	}
}

func TestMergeBotTellerQuotesUntrustedEvidence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, input, fenced string
	}{
		{"ask_path", "pkg/a.go, x\n\n:::ask\nquestion?\n:::\r\x00\t", "```\npkg/a.go\nx:::askquestion?:::\n```"},
		{"fence_path", "```, \n\n:::ask\nquestion?\n:::", "````\n```\n:::askquestion?:::\n````"},
		{"unicode_controls", "pkg/\u202ex\u200b.go\u0085\u2028\u2029", "```\npkg/x.go\n```"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			teller, database, left := newTellerCase(t, mergebot.ModeStage)
			left.Test = tc.input
			if tc.name == "ask_path" && itemblocks.Check("body", "Files: "+tc.input) == nil {
				t.Fatal("the unfenced control did not expose the injected ask")
			}
			if told, err := teller.Tell(t.Context(), left); err != nil || !told {
				t.Fatalf("Tell untrusted path = %t %v", told, err)
			}
			var body string
			if err := database.Pool.QueryRow(t.Context(), `select body from comments`).Scan(&body); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(body, "Files:\n"+tc.fenced+"\nThe merge bot is in stage mode:") {
				t.Errorf("path was not kept as sanitized code:\n%q", body)
			}
			if err := itemblocks.Check("body", body); err != nil {
				t.Errorf("the real body validator refused the comment: %v", err)
			}
		})
	}
}

func TestMergeBotTellerCapsUntrustedEvidence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, input, prefix string
		total, omitted      int
	}{
		{"labels", strings.TrimSuffix(strings.Repeat("//pkg:x_test, ", 4000), ", "), "//pkg:x_test", 4000, 0},
		{"long_unicode_item", "first, second, " + strings.Repeat("😀", contracts.DispatchBlockUnits) + ", fourth", "first\nsecond", 4, 2},
		{"long_fence_item", strings.Repeat("`", contracts.DispatchBlockUnits), "", 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if itemblocks.Check("body", "Failed test: "+tc.input) == nil {
				t.Fatal("the over-limit control was accepted")
			}
			teller, database, left := newTellerCase(t, mergebot.ModeStage)
			left.Reason, left.Run, left.Test = mergebot.LeftOwnFailure, 402, tc.input
			if told, err := teller.Tell(t.Context(), left); err != nil || !told {
				t.Fatalf("Tell long evidence = %t %v", told, err)
			}
			var body string
			if err := database.Pool.QueryRow(t.Context(), `select body from comments`).Scan(&body); err != nil {
				t.Fatal(err)
			}
			if units := itemblocks.Units16(body); units > contracts.DispatchBlockUnits {
				t.Errorf("whole body = %d units; limit %d", units, contracts.DispatchBlockUnits)
			}
			if err := itemblocks.Check("body", body); err != nil {
				t.Errorf("the real body validator refused the bounded comment: %v", err)
			}
			_, code, opened := strings.Cut(body, "Failed test:\n```\n")
			content, after, closed := strings.Cut(code, "\n```")
			if !opened || !closed || !strings.HasPrefix(content, tc.prefix) {
				t.Fatalf("missing fenced evidence prefix %q: %.300q", tc.prefix, body)
			}
			marker, _, _ := strings.Cut(strings.TrimPrefix(after, "\n... "), " items omitted")
			omitted, err := strconv.Atoi(marker)
			if err != nil || omitted < 1 {
				t.Fatalf("missing omitted-item count in %.200q: %v", after, err)
			}
			kept := 0
			if content != "" {
				kept = strings.Count(content, "\n") + 1
			}
			if kept+omitted != tc.total || tc.omitted != 0 && omitted != tc.omitted {
				t.Errorf("kept %d + omitted %d; total %d, exact omitted %d", kept, omitted, tc.total, tc.omitted)
			}
		})
	}
}

func TestMergeBotTellerOrdinaryPathOnlyAddsAFence(t *testing.T) {
	t.Parallel()
	left := mergebot.StagingLeft{Repo: "acme/widgets", Staging: uuid.Must(uuid.NewV7()), Number: 2, Head: strings.Repeat("b", 40), Reason: mergebot.LeftConflict, Test: "pkg/x.go"}
	body, err := mergeBotTellBody(left, mergebot.ModeStage)
	want := fmt.Sprintf("#2 at bbbbbbbbbbbb left merge bot staging %s on acme/widgets.\nReason: it conflicts with main and the pull requests before it in the staging.\nRun: none (no commit was built)\nFiles:\n```\npkg/x.go\n```\nThe merge bot is in stage mode: GitHub's merge queue still lands pull requests, and this staging tested the bot.", left.Staging)
	if err != nil || body != want {
		t.Fatalf("ordinary path body = %q, %v; want %q", body, err, want)
	}
}

// R8's comment on a member that left for its own build failure prints the failing action's log
// line, as the staging stored it beside the departure, whole on one line and fenced as untrusted
// text. A departure with no log line prints none.
func TestMergeBotTellPrintsTheBuildFailuresLogLine(t *testing.T) {
	t.Parallel()
	const line = "pkg/x.go:3:2: undefined: y, as `go vet` says"
	teller, database, _ := newTellerCaseLeaving(t, mergebot.ModeLand, func(l *mergebot.StagingLeft) {
		l.Reason, l.Run, l.Test, l.Log = mergebot.LeftOwnFailure, 402, "//pkg:x_test", line
	})
	left, err := mergebotstore.New(database.Pool).UntoldLeft(t.Context(), "acme/widgets", 10)
	if err != nil || len(left) != 1 || left[0].Log != line {
		t.Fatalf("stored departures %+v, %v; want one with the log line %q", left, err, line)
	}
	if told, err := teller.Tell(t.Context(), left[0]); !told || err != nil {
		t.Fatalf("Tell = %t %v", told, err)
	}
	var body string
	if err := database.Pool.QueryRow(t.Context(), `select body from comments`).Scan(&body); err != nil {
		t.Fatal(err)
	}
	want := "Run: https://github.com/acme/widgets/actions/runs/402\nFailed test:\n```\n//pkg:x_test\n```\nLog line:\n```\n" + line + "\n```"
	if !strings.Contains(body, want) {
		t.Fatalf("comment %q; want %q", body, want)
	}
	if err := itemblocks.Check("body", body); err != nil {
		t.Errorf("the real body validator refused the comment: %v", err)
	}
	plain := left[0]
	plain.Log = ""
	if body, err := mergeBotTellBody(plain, mergebot.ModeLand); err != nil || strings.Contains(body, "Log line") {
		t.Fatalf("a departure with no log line: %q, %v", body, err)
	}
}
