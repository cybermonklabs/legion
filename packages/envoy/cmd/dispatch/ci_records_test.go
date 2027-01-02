package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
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

func TestCIVerificationReadsWithoutGitHubLoops(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	_, natsURL := testnats.Start(t)
	ci := makeCIStateBucket(t, natsURL)
	t.Cleanup(ci.StopWatch)
	bucket := ciStateBucket(t, natsURL)
	head := cirecord.State{
		Owner: "acme", Repo: "widgets", Number: "17", SHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		VerifiedRev: 18446744073709551615, VerifiedStream: 1795305734588519172,
	}
	encoded, err := json.Marshal(head)
	if err != nil {
		t.Fatalf("encode a CI head record: %v", err)
	}
	if _, err := bucket.Put(cirecord.Key(head.Owner, head.Repo, head.Number, head.SHA), encoded); err != nil {
		t.Fatalf("seed a CI head record: %v", err)
	}
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{NATSURL: natsURL})
	process.waitHealthy(t)
	issue, _ := process.createIssue(t)
	process.call(t, http.MethodPatch, "/api/v2/projects/STOP", `{"default_repository":"acme/widgets"}`, http.StatusOK)
	path := "/api/v2/ci-verification?issue=" + issue +
		"&owner=acme&repo=widgets&number=17&sha=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	body := process.call(t, http.MethodGet, path, "", http.StatusOK)
	var answer map[string]json.RawMessage
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode CI verification %s: %v", body, err)
	}
	if len(answer) != 2 || string(answer["verified_rev"]) != `"18446744073709551615"` ||
		string(answer["verified_stream"]) != `"1795305734588519172"` {
		t.Fatalf("CI verification = %s, want only the exact stored decimal strings", body)
	}
	broken := strings.Repeat("b", 40)
	if _, err := bucket.Put(cirecord.Key(head.Owner, head.Repo, head.Number, broken), []byte("{")); err != nil {
		t.Fatalf("seed a CI head record that does not decode: %v", err)
	}
	for _, row := range []struct {
		sha    string
		status int
		code   string
	}{
		{broken, http.StatusInternalServerError, "INTERNAL"},
		{strings.Repeat("c", 40), http.StatusNotFound, "NOT_FOUND"},
	} {
		path := "/api/v2/ci-verification?issue=" + issue + "&owner=acme&repo=widgets&number=17&sha=" + row.sha
		body := process.call(t, http.MethodGet, path, "", row.status)
		var refusal struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(body, &refusal); err != nil || refusal.Code != row.code {
			t.Fatalf("CI verification of head %s = %s, want %d %s", row.sha, body, row.status, row.code)
		}
	}
}
