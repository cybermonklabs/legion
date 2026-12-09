package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func newTellerCase(t *testing.T, mode string) (*MergeBotTeller, *store.Store, mergebot.StagingLeft) {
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
	if ok, err := s.EndStaging(ctx, staging.Repo, staging.ID, 0, 0, mergebot.StagingConflict, []mergebot.StagingLeft{left}, nil); err != nil || !ok {
		t.Fatalf("end: %t %v", ok, err)
	}
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Events: broker})
	t.Cleanup(func() { _ = documents.Shutdown(context.Background()) })
	return NewMergeBotTeller(Deps{Store: database, Docs: documents, Events: broker}), database, left
}

func TestMergeBotTellerExplainsEachDepartureWithoutPrivateRankText(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, mode, reason, test, explanation, evidence string
		run                                             int64
	}{
		{"conflict", mergebot.ModeStage, mergebot.LeftConflict, "pkg/x.go", "Reason: it conflicts with main and the pull requests before it in the staging.", "Run: none (no commit was built)\nFiles: pkg/x.go", 0},
		{"cancelled", mergebot.ModeStage, mergebot.LeftCancelledThrice, "shard (x86-64-3)", "Reason: the work named under Failed test was cancelled 3 times.", "Run: https://github.com/acme/widgets/actions/runs/401\nFailed test: shard (x86-64-3)", 401},
		{"land", mergebot.ModeLand, mergebot.LeftOwnFailure, "//pkg:x_test", "Reason: the failed test reads a file that this pull request changes.", "Run: https://github.com/acme/widgets/actions/runs/402\nFailed test: //pkg:x_test", 402},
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
