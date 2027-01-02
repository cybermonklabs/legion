package main

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
)

func TestCIReconcileWriterKeepsTheWindowsAndTheBotsRunsOutOfTheOtherAppsRuns(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	_, natsURL := testnats.Start(t)
	listener := makeCIStateBucket(t, natsURL)
	t.Cleanup(listener.StopWatch)
	client := connectDispatchPublisher(t, natsURL, natsURL)
	bucket := ciStateBucket(t, natsURL)
	_, pemText := githubtest.Key(t)
	const windowApp = 4242
	app := &auth.AppConfig{ID: windowApp, ClientID: "Iv1.cireconcile", PEM: pemText}
	reconciler, err := ciReconciler(client, database, app, "http://"+testport.Refused(t), ciReconcileVerdictApp,
		nil, nil, newCIVerifyWatch(), clocktest.TimeoutsAtGiveUp(t, clock.Real()))
	if err != nil || reconciler == nil {
		t.Fatalf("build the CI reconciler: %v, %v", reconciler, err)
	}
	writer, err := reconciler.Open()
	if err != nil {
		t.Fatalf("bind the reconciler's CI record writer: %v", err)
	}
	completed := time.Now().UTC().Truncate(time.Second)
	for i, row := range []struct{ name, app string }{
		{checknames.MergeWindowCheck, strconv.Itoa(windowApp)},
		{checknames.MergeBotCheck, strconv.FormatInt(mergewindow.MergeBotApp, 10)},
	} {
		number := strconv.Itoa(i + 1)
		run := func(id uint64, app, conclusion string, at time.Time) contracts.CIObservation {
			return contracts.CIObservation{
				Owner: ciReconcileOwner, Repo: ciReconcileName, Number: number, SHA: ciReconcileHeadSHA,
				AppID: app, CheckName: row.name, CheckRunID: id, Status: "completed", Conclusion: conclusion,
				ObservedAt: at.Format(time.RFC3339), CompletedAt: at.Format(time.RFC3339),
			}
		}
		own := run(100, row.app, "failure", completed)
		foreign := run(101, "15368", "success", completed.Add(time.Minute))
		head := contracts.CIHead{Owner: ciReconcileOwner, Repo: ciReconcileName, Number: number, SHA: ciReconcileHeadSHA}
		if _, err := writer.RecordHeadRuns(t.Context(), head, cirecord.HeadListing{Runs: []contracts.CIObservation{own, foreign}}); err != nil {
			t.Fatalf("record App %s's %s run beside another App's newer run: %v", row.app, row.name, err)
		}
		entry, err := bucket.Get(cirecord.Key(ciReconcileOwner, ciReconcileName, number, ciReconcileHeadSHA))
		if err != nil {
			t.Fatalf("read the record of %s: %v", row.name, err)
		}
		var state cirecord.State
		if err := json.Unmarshal(entry.Value(), &state); err != nil {
			t.Fatalf("decode the record of %s: %v", row.name, err)
		}
		if primary := state.Checks[row.name]; uint64(primary.CheckRunID) != foreign.CheckRunID {
			t.Fatalf("the record's %s check is run %d, want the other App's newer run %d", row.name, primary.CheckRunID, foreign.CheckRunID)
		}
		for filed, held := range state.ChecksByApp[row.name] {
			if filed == row.app || uint64(held.CheckRunID) == own.CheckRunID {
				t.Errorf("the reconciler's writer filed App %s's own %s run %d among the other Apps' runs under App %s: %+v",
					row.app, row.name, own.CheckRunID, filed, state.ChecksByApp)
			}
		}
	}
}
