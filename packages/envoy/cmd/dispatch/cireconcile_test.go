package main

import (
	"encoding/json"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/checknames"
	"github.com/cybermonklabs/legion/packages/envoy/cirecord"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
)

func TestWiredCIRecordReadersSeparateTheSettlersLookupFromMergeWindow(t *testing.T) {
	t.Parallel()
	_, natsURL := testnats.Start(t)
	listener := makeCIStateBucket(t, natsURL)
	t.Cleanup(listener.StopWatch)
	client := connectDispatchPublisher(t, natsURL, natsURL)
	window, settler := ciRecordReaders(client, cirecord.WithReaderClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
	for _, row := range []struct {
		name                    string
		storedOwner, storedRepo string
		askedOwner, askedRepo   string
		number                  string
	}{
		{name: "a spelling that differs in case alone", storedOwner: "Acme", storedRepo: "Widgets", askedOwner: "acme", askedRepo: "widgets", number: "70"},
	} {
		t.Run(row.name, func(t *testing.T) {
			sha := fmt.Sprintf("%040s", row.number)
			if _, err := listener.Record(testnats.Context(t), contracts.CIObservation{
				Owner: row.storedOwner, Repo: row.storedRepo, Number: row.number, SHA: sha, CheckName: "acme-unit",
				CheckRunID: 901, URL: "https://github.com/" + row.storedOwner + "/" + row.storedRepo + "/runs/901",
				Status: "completed", Conclusion: "success", ObservedAt: time.Now().UTC().Format(time.RFC3339),
			}); err != nil {
				t.Fatalf("record acme-unit's run under %s/%s#%s as the webhook does: %v", row.storedOwner, row.storedRepo, row.number, err)
			}
			state, held, err := settler.Head(testnats.Context(t), row.askedOwner, row.askedRepo, row.number, sha)
			check, ran := state.Checks["acme-unit"]
			if err != nil || !held || !ran || check.Status != "completed" || check.Conclusion != "success" {
				t.Fatalf("the settler's reader asked under %s/%s#%s answered held %t, acme-unit %+v (ran %t), error %v; "+
					"want the success recorded under %s/%s", row.askedOwner, row.askedRepo, row.number, held, check, ran, err,
					row.storedOwner, row.storedRepo)
			}
			if _, held, err := window.Head(testnats.Context(t), row.askedOwner, row.askedRepo, row.number, sha); held || err != nil {
				t.Fatalf("the merge window's reader asked under %s/%s#%s answered held %t, error %v; want no record, as it "+
					"reads the one key that name builds", row.askedOwner, row.askedRepo, row.number, held, err)
			}
		})
	}
}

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
		time.Minute, &registeredInstance{}, nil, nil, newCIVerifyWatch(), clocktest.TimeoutsAtGiveUp(t, clock.Real()))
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
