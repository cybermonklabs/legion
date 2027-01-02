package api

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logtest"
)

func mergeRefreshParityPair(t *testing.T) *parityPair {
	t.Helper()
	return newParityPair(t, fixtureAppPEM(t))
}

func (s parityScript) answersDetail(number int, detail string) {
	s.pair.each(func(stack *parityStack) {
		stack.github.mu.Lock()
		defer stack.github.mu.Unlock()
		if stack.github.details == nil {
			stack.github.details = map[int]string{}
		}
		stack.github.details[number] = detail
	})
}

func TestAnUnreadableMergeRefreshKeepsTheRequestsLearnedHead(t *testing.T) {
	t.Parallel()
	pair := mergeRefreshParityPair(t)
	issue := pair.issue(t, "RRA", parityAfterMergeCheck+"\n"+parityBeforeMergeCheck)
	learned := pair.clock.now().Add(-time.Hour)
	pair.each(func(stack *parityStack) {
		storeParityHead(t, stack.rig.database, 91, newHeadCommit, issue, learned)
		if _, err := stack.rig.database.Pool.Exec(context.Background(), `
			update pull_request_heads set event_at = null where repo = $1 and number = 91
		`, parityRepo); err != nil {
			t.Fatalf("make the old open row eventless: %v", err)
		}
	})
	pair.record(t, issue, "k1", headCommit)
	pair.github.answersPulls(func(sha string) string {
		if sha != headCommit {
			return `[]`
		}
		return fmt.Sprintf(`[{"number":91,"title":%q,"body":"","html_url":"https://github.com/%s/pull/91",
			"state":"closed","merged":true,"merged_at":null,"merge_commit_sha":null,
			"head":{"ref":"legion/work","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main"}}]`,
			issue+" the work", parityRepo, headCommit, parityRepo)
	})
	read := pair.read(t, issue, "learn the merge, then refresh its unreadable detail")
	read.calls(t, parityPull, 1)
	before := checkOf(t, read.writer, "k1")
	if len(before.ComparedWith) != 1 || before.ComparedWith[0].Commit != headCommit || !before.ComparedWith[0].Merged {
		t.Fatalf("the writer's current head is %+v, want the newly learned merged head %s", before.ComparedWith, headCommit)
	}
}

func TestMergeRefreshReattributionChangesBothSubjectsAndCI(t *testing.T) {
	t.Parallel()
	pair := mergeRefreshParityPair(t)
	issue := pair.issue(t, "RRB", ciCheckBlock("c1", ciCheckKept))
	other := pair.issue(t, "RRC", parityBeforeMergeCheck)
	learned := pair.clock.now().Add(-2 * time.Hour)
	pair.each(func(stack *parityStack) {
		for number, sha := range map[int]string{5: headCommit, 6: newHeadCommit} {
			storeParityHead(t, stack.rig.database, number, sha, issue, learned)
		}
		if _, err := stack.rig.database.Pool.Exec(context.Background(), `
			update pull_request_heads set state = 'merged', merged_at = null, event_at = null,
				attribution_rule = 0 where repo = $1 and number in (5, 6)
		`, parityRepo); err != nil {
			t.Fatalf("store two legacy merged rows needing a rule refresh: %v", err)
		}
	})
	detail := func(number int, sha, titledIssue, merge string, at time.Time) string {
		return fmt.Sprintf(`{"number":%d,"title":%q,"body":"","html_url":"https://github.com/%s/pull/%d",
			"state":"closed","merged":true,"merged_at":%q,"merge_commit_sha":%q,
			"head":{"ref":"legion/work","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main"}}`,
			number, titledIssue+" the work", parityRepo, number, at.Format(time.RFC3339), merge, sha, parityRepo)
	}
	pair.github.answersDetail(5, detail(5, headCommit, issue, mergeCommit, learned.Add(time.Minute)))
	pair.github.answersDetail(6, detail(6, newHeadCommit, other, baseMergeCommit, learned.Add(time.Hour)))
	pair.github.deliversRuns(headCommit, completedRun(11, ciCheckRun, "success"))
	read := pair.read(t, issue, "refresh both legacy merges before choosing a CI subject")
	read.calls(t, parityPull, 2)
	check := checkOf(t, read.writer, "c1")
	if len(check.ComparedWith) != 1 || check.ComparedWith[0].PullRequest == nil || *check.ComparedWith[0].PullRequest != 5 {
		t.Fatalf("comparison retained a reattributed merge: %+v; want only pull request 5", check.ComparedWith)
	}
	if len(check.PassStands.Subjects) != 1 || check.PassStands.Subjects[0].Basis.PullRequest == nil ||
		*check.PassStands.Subjects[0].Basis.PullRequest != 5 || check.PassStands.Answer != model.PassStandsYes {
		t.Fatalf("subjects and successful CI disagree after reattribution: %+v; want a standing pass at pull request 5", check.PassStands)
	}
}

func TestAMergeFailureAttachesOnlyToTheChecksItCanChange(t *testing.T) {
	t.Parallel()
	logged := &logtest.Buffer{}
	rig := newDiscoveryRig(t, fixtureAppPEM(t), "MR6F", func(o *testServerOptions) {
		o.logger = slog.New(slog.NewJSONHandler(logged, nil))
	})
	rig.upload(t, parityBeforeMergeCheck+"\n"+parityAfterMergeCheck)
	now := rig.clock.now()
	storeParityHead(t, rig.stack.rig.database, 62, headCommit, rig.issue, now.Add(-time.Hour))
	writeKnownMergeOnBase(t, rig.stack.rig.database, parityRepo, 60, secondUnheadedCommit, rig.issue, "main", "")
	writeKnownMergeOnBase(t, rig.stack.rig.database, parityRepo, 61, newHeadCommit, rig.issue, "main", "")
	if _, err := rig.stack.rig.database.Pool.Exec(t.Context(), `
		update pull_request_heads set merged_at = case number when 60 then $2::timestamptz else $3::timestamptz end
		where repo = $1 and number in (60, 61)
	`, parityRepo, now.Add(-2*time.Hour), now.Add(-time.Hour)); err != nil {
		t.Fatalf("set distinct merge times for pull requests 60 and 61: %v", err)
	}
	rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)
	rig.github.answer(parityPull+" of "+parityRepo, discoveryBadGateway)

	read, _ := rig.read(t, discoveryWriter, "after-merge refresh failure beside an unrelated before-merge discovery failure")
	if m1 := checkOf(t, read, "m1"); m1.PassStands.Answer != model.PassStandsUnknown {
		t.Fatalf("m1 pass_stands = %+v, want unknown", m1.PassStands)
	}
	if k1 := checkOf(t, read, "k1"); k1.PassStands.Answer != model.PassStandsUnknown {
		t.Fatalf("k1 pass_stands = %+v, want unknown", k1.PassStands)
	}
	var saw61, saw60 bool
	for _, line := range logtest.JSONLines(t, logged.String()) {
		if line["msg"] != resultsCauseMessage || line["dependency"] != dependencyPull {
			continue
		}
		number, _ := line["number"].(float64)
		switch number {
		case 61:
			saw61 = true
			if checks := causeChecks(line); !slices.Equal(checks, []string{"m1"}) {
				t.Errorf("pull 61 merge failure attached to checks %v, want only [m1]", checks)
			}
		case 60:
			saw60 = true
		}
	}
	if !saw61 {
		t.Errorf("no cause line recorded the failed refresh of newest merged pull request 61:\n%s", logged.String())
	}
	if saw60 {
		t.Errorf("cause lines named older unfollowed merged pull request 60:\n%s", logged.String())
	}
}
