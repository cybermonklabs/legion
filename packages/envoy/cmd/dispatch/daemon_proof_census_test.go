package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveDelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var _ = declareSettingReaderCases(map[string]func(*testing.T){
	"DISPATCH_DAEMON_PROOF_CENSUS": TestDaemonProofCensusRunsOnlyWhenRequested,
})

func TestDaemonProofCensusRunsOnlyWhenRequested(t *testing.T) {
	t.Parallel()
	for _, request := range []string{"", "test-proof-request"} {
		name := request
		if name == "" {
			name = "unset"
		}
		t.Run(name, func(t *testing.T) {
			settings := map[string]string{}
			if request != "" {
				settings["DISPATCH_DAEMON_PROOF_CENSUS"] = request
			}
			boot := resolveWith(t, settings)
			var output bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&output, nil))
			calls := 0
			repos := []string{"acme/widgets"}
			reader := apiMoveDelivery.NewGateReader(core.Deps{}, nil)
			runDaemonProofCensus(t.Context(), boot.DaemonProofCensus, "test-release", repos, logger, func(ctx context.Context) apiMoveDelivery.DaemonProofCensusReport {
				calls++
				return reader.DaemonProofCensus(ctx, repos, nil)
			})
			if request == "" {
				if calls != 0 || output.Len() != 0 {
					t.Fatalf("disabled census ran %d times and logged %q", calls, output.String())
				}
				return
			}
			if calls != 1 {
				t.Fatalf("enabled census ran %d times, want one", calls)
			}
			var summary struct {
				Request  string `json:"census_request"`
				Release  string `json:"release"`
				Status   string `json:"status"`
				Examined int    `json:"examined"`
			}
			if err := json.NewDecoder(&output).Decode(&summary); err != nil {
				t.Fatal(err)
			}
			if summary.Request != request || summary.Status != "incomplete" || summary.Examined != 0 || summary.Release != "test-release" {
				t.Fatalf("database unavailable: summary = %+v", summary)
			}
		})
	}
	const summary = "dispatch: daemon proof census summary"
	t.Run("serving process with no request logs no census", func(t *testing.T) {
		database := storetest.Open(t)
		process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{})
		process.waitHealthy(t)
		process.Terminate(t)
		process.WaitExit(t, "SIGTERM")
		if log := process.Output.String(); strings.Contains(log, summary) {
			t.Fatalf("Dispatch logged a census without a request:\n%s", log)
		}
	})
	t.Run("serving process logs the request once", func(t *testing.T) {
		database := storetest.Open(t)
		process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{
			Env: map[string]string{"DISPATCH_DAEMON_PROOF_CENSUS": "local-census-sample"},
		})
		process.waitHealthy(t)
		if !testwait.Holds(10*time.Second, 10*time.Millisecond, func() bool {
			return strings.Contains(process.Output.String(), summary)
		}) {
			t.Fatalf("serving Dispatch did not log a census summary:\n%s", process.Output.String())
		}
		log := process.Output.String()
		line := ""
		for item := range strings.SplitSeq(log, "\n") {
			if strings.Contains(item, summary) {
				line = item
			}
		}
		var sample map[string]any
		if err := json.Unmarshal([]byte(line), &sample); err != nil {
			t.Fatalf("decode census summary %q: %v", line, err)
		}
		if strings.Count(log, summary) != 1 || sample["census_request"] != "local-census-sample" ||
			sample["status"] != "unknown" || sample["examined"] != float64(0) {
			t.Fatalf("expected one census summary for a process with no configured repositories:\n%s", log)
		}
		t.Log(line)
	})
}

func TestTheCensusTakesAWitnessForEachRepositoryOfItsScope(t *testing.T) {
	t.Parallel()
	const (
		botOff = "acme/native-queue"
		botOn  = "acme/bot-queue"
		other  = "acme/outside-window"
	)
	botHead, nativeHead, draftHead := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "complete"},
		{name: "failed direct read", err: errors.New("open pull request pagination failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repos := []string{botOff, botOn}
			boot := bootConfig{
				DaemonProofCensus: "test-request",
				MergeWindowRepos:  repos,
				MergeBotModes:     mergebot.Modes{botOn: mergebot.ModePrint, other: mergebot.ModePrint},
			}
			every, census := planWindowInventories(boot, repos)
			if !slices.Equal(every, []string{botOn}) {
				t.Fatalf("WithEveryPullRequest repositories = %v, want [%s]", every, botOn)
			}
			if !slices.Equal(repos, []string{botOff, botOn}) {
				t.Fatalf("window repository scope changed to %v", repos)
			}
			at := time.Now()
			botPass := delivery.OpenPullInventory{Repo: botOn, PassAt: at, Heads: map[int]string{42: botHead}, ClaimsOnly: true}
			census.observe(delivery.OpenPullInventory{Repo: other, PassAt: at, Heads: map[int]string{61: "outside-head"}})
			census.observe(delivery.OpenPullInventory{Repo: botOff, PassAt: at, Heads: map[int]string{9: "filtered-head"}})
			census.observe(botPass)
			census.observe(delivery.OpenPullInventory{Repo: botOn, PassAt: at, Heads: map[int]string{42: "later-head"}})

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			directReads := make(chan string, len(repos)+1)
			directAt := at.Add(time.Second)
			witnesses := census.await(ctx, func(_ context.Context, repo string) (delivery.OpenPullInventory, error) {
				directReads <- repo
				return delivery.OpenPullInventory{Repo: repo, PassAt: directAt, Heads: map[int]string{9: nativeHead, 10: draftHead}}, tc.err
			})
			if ctx.Err() != nil {
				t.Fatal("census waited for a witness after the direct read had already returned")
			}
			database := storetest.Open(t)
			if _, err := database.Pool.Exec(t.Context(), `
				insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at, checked_at)
				values ($1, 9, $2, 'feature', 'main', 'open', now(), now()),
				       ($1, 10, $3, 'draft', 'main', 'open', now(), now()),
				       ($4, 42, $5, 'feature', 'main', 'open', now(), now())`,
				botOff, nativeHead, draftHead, botOn, botHead); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(t.Context(), `
				insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
				select repo, number, head_sha, event_at, '', true
				from pull_request_heads where repo = $1 and number = 42`, botOn); err != nil {
				t.Fatal(err)
			}
			report := apiMoveDelivery.NewGateReader(core.Deps{Store: database}, nil).DaemonProofCensus(t.Context(), repos, witnesses)
			wantStatus, wantReason, wantExamined := "complete", "", 3
			if tc.err != nil {
				wantStatus, wantReason, wantExamined = "incomplete", "every_pull_request_pass_missing", 1
			}
			if report.Status != wantStatus || report.Examined != wantExamined || len(report.Repositories) != 2 ||
				report.Repositories[0].Repo != botOff || report.Repositories[0].Status != wantStatus ||
				report.Repositories[0].Reason != wantReason || report.Repositories[1].Repo != botOn ||
				report.Repositories[1].Status != "complete" {
				t.Fatalf("coverage = %+v, want %s with %d examined heads and bot-off reason %q", report, wantStatus, wantExamined, wantReason)
			}
			if tc.err == nil {
				witness := witnesses[botOff]
				if witness.Repo != botOff || !witness.PassAt.Equal(directAt) || !maps.Equal(witness.Heads, map[int]string{9: nativeHead, 10: draftHead}) {
					t.Fatalf("%s: missing the direct open-pull-request witness: %+v", botOff, witness)
				}
			} else if _, found := witnesses[botOff]; found {
				t.Fatalf("%s: a failed direct read supplied a witness: %+v", botOff, witnesses[botOff])
			}
			select {
			case repo := <-directReads:
				if repo != botOff || len(directReads) != 0 {
					t.Fatalf("direct reads started with %s and had %d more calls, want one read of %s", repo, len(directReads), botOff)
				}
			default:
				t.Fatalf("no direct read of %s", botOff)
			}
			if witness := witnesses[botOn]; witness.Repo != botOn || !witness.PassAt.Equal(at) || !maps.Equal(witness.Heads, map[int]string{42: botHead}) {
				t.Fatalf("%s: missing the first completed every-mode witness: %+v", botOn, witness)
			}
			wantCount := 1
			if tc.err == nil {
				wantCount++
			}
			if len(witnesses) != wantCount {
				t.Fatalf("got witnesses %v, want %d without widening scope", witnesses, wantCount)
			}
			select {
			case <-census.done:
			default:
				t.Fatal("the census left reconciliation inventory observation open")
			}
		})
	}
}

func TestTheCensusReadsABotRepositoryDirectlyWhenOnlyRepairPassesRun(t *testing.T) {
	t.Parallel()
	const botOn = "acme/bot-queue"
	boot := bootConfig{
		DaemonProofCensus: "test-request",
		MergeWindowRepos:  []string{botOn},
		MergeBotModes:     mergebot.Modes{botOn: mergebot.ModePrint},
	}
	every, census := planWindowInventories(boot, boot.MergeWindowRepos)
	if !slices.Equal(every, []string{botOn}) {
		t.Fatalf("WithEveryPullRequest repositories = %v, want [%s]", every, botOn)
	}
	if census.passWait != delivery.WindowReconcileInterval {
		t.Fatalf("the census waits %s for a whole read, want one reconcile period %s", census.passWait, delivery.WindowReconcileInterval)
	}
	census.passWait = 50 * time.Millisecond
	head := strings.Repeat("a", 40)
	reads := make(chan string, 2)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	witnesses := census.await(ctx, func(_ context.Context, repo string) (delivery.OpenPullInventory, error) {
		reads <- repo
		return delivery.OpenPullInventory{Repo: repo, PassAt: time.Now(), Heads: map[int]string{42: head}}, nil
	})
	if ctx.Err() != nil {
		t.Fatal("the census waited out its deadline for a whole read that repair passes never publish")
	}
	if len(reads) != 1 {
		t.Fatalf("the census read %d repositories directly, want one read of %s", len(reads), botOn)
	}
	if repo := <-reads; repo != botOn {
		t.Fatalf("the census read %s directly, want %s", repo, botOn)
	}
	witness := witnesses[botOn]
	if witness.Repo != botOn || !witness.ClaimsOnly || !maps.Equal(witness.Heads, map[int]string{42: head}) {
		t.Fatalf("%s: the direct witness = %+v, want its open heads attributed by merge bot claims", botOn, witness)
	}
	census.observe(delivery.OpenPullInventory{Repo: botOn, PassAt: time.Now(), Heads: map[int]string{42: head}, ClaimsOnly: true})
	select {
	case <-census.done:
	default:
		t.Fatal("the census left reconciliation inventory observation open")
	}
}
