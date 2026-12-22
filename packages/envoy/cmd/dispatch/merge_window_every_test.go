package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The boot's evaluator (mergeWindowEvaluator) loads, for a repository whose merge bot mode is not
// off, every open pull request that is not a draft, approved or not, since the window judges each
// one there (spec R12); a repository whose mode is off keeps only those with approval evidence. It
// fails where the boot's Load reads every repository as one whose bot is off.
func TestTheBootsEvaluatorLoadsEveryOpenPullRequestOfABotRepository(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		mode string
		want []int
	}{
		{mergebot.ModeOff, nil},
		{mergebot.ModePrint, []int{1}},
		{mergebot.ModeStage, []int{1}},
		{mergebot.ModeLand, []int{1}},
	} {
		t.Run(row.mode, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			h := mergewindowtest.NewHarness(t, database)
			h.Issue("ACME-1", "ACME", 2, "M")
			h.Open(1, "ACME-1", strings.Repeat("1", 40), "b1", "main")
			h.GitHub.Edit(1, func(p *mergewindowtest.Pull) { p.Mergeable = mergewindow.MergeableYes })
			h.Reconcile()
			boot := bootConfig{MergeBotModes: mergebot.Modes{mergewindowtest.Repo: row.mode}}
			repos := []string{mergewindowtest.Repo}
			bot := newMergeBot(boot, database.Pool, nil, api.Deps{Store: database}, nil, mergeBotWriter{})
			evaluator := mergeWindowEvaluator(boot, database.Pool, nil, repos, bot, delivery.NewAttributor(), nil)
			s, err := evaluator.Load(t.Context(), mergewindowtest.Repo, h.Clock.Now())
			if err != nil {
				t.Fatal(err)
			}
			var got []int
			for _, p := range s.PullRequests {
				got = append(got, p.Number)
			}
			if !slices.Equal(got, row.want) {
				t.Fatalf("mode %s: the boot's snapshot holds %v; want %v", row.mode, got, row.want)
			}
		})
	}
}
