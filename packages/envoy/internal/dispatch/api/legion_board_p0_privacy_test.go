package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestTheNumberOfP0HoldersTellsOfNoHiddenOne reads INFRA's board before and after an issue of VAULT, a private project, takes a
// slot as P0. For a reader who does not see VAULT the whole header stays as it was: its number of P0 holders counts those that
// they see, an issue of another project among them, and is not merely left out once a holder is hidden. INFRA's admission block
// stays as it was too. The same holds after an issue that they see was raised to P0 and before the daemon has read that. The hidden
// issue then gives the slot back. For that reader neither move adds a row to the observations or
// counts in their total, on any page and in a window that starts between; a move of an issue that they see does. alice, who sees
// VAULT, reads every report, the daemon's own number and the time of its last report.
func TestTheNumberOfP0HoldersTellsOfNoHiddenOne(t *testing.T) {
	t.Parallel()
	const member = "carol@example.com"
	handler, database, deps := newTestServer(t, testServerOptions{})
	seedLegionProjects(t, handler, "INFRA", "OTHER", "VAULT")
	nameLegionDaemon(t, handler, "INFRA", "http://legion-infra.internal:13370")
	accessWrite(t, database, "make VAULT private", func(tx pgx.Tx) error {
		by := model.Actor{Kind: "user", ID: "alice"}
		if _, _, err := access.SetOwner(t.Context(), tx, deps.Events, "VAULT", by.ID, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, "VAULT", model.ProjectPrivate, by, noWaitRestriction)
		return err
	})
	seedMember(t, database, deps, member, "full", "")
	seedMember(t, database, deps, boardMember, "restricted", "INFRA")

	now := time.Now().UTC().Truncate(time.Second)
	seen := []string{
		seedLegionIssue(t, database, "INFRA", 1, "A P0 issue", "a", new(0), ""),
		seedLegionIssue(t, database, "INFRA", 2, "A P1 issue", "b", new(1), ""),
		seedLegionIssue(t, database, "OTHER", 1, "A P0 issue of another project", "a", new(0), ""),
	}
	hidden := seedLegionIssue(t, database, "VAULT", 1, "A hidden P0 issue", "a", new(0), "")
	report := func(at time.Time, p0 int, active ...string) {
		t.Helper()
		value, err := json.Marshal(map[string]any{"cap": 2, "p0Holders": p0, "active": active})
		if err != nil {
			t.Fatal(err)
		}
		seedLegionObservation(t, database, "INFRA", legion.AdmissionKey, legion.FieldAdmission, string(value), at)
	}
	for _, key := range append(slices.Clone(seen), hidden) {
		seedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"`+legion.PhaseImplementing+`"`, now.Add(-4*time.Hour))
	}
	seedLegionRead(t, database, "INFRA", now.Add(-time.Minute), "")

	header := func(login string) (string, legionBoardHeader) {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/INFRA/legion/board", nil, login)
		requireTaken(t, login+"'s read of INFRA's board", response, http.StatusOK)
		answer := decodeBody[struct {
			Header json.RawMessage `json:"header"`
		}](t, response)
		var decoded legionBoardHeader
		if err := json.Unmarshal(answer.Header, &decoded); err != nil {
			t.Fatal(err)
		}
		return string(answer.Header), decoded
	}
	block := func(login string) (string, legion.AdmissionBlock) {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/legion/admission-blocks", nil, login)
		requireTaken(t, login+"'s read of the admission blocks", response, http.StatusOK)
		for _, project := range decodeBody[legionAdmissionBlocksResponse](t, response).Projects {
			if project.Project != "INFRA" || project.Admission == nil {
				continue
			}
			text, err := json.Marshal(project)
			if err != nil {
				t.Fatal(err)
			}
			return string(text), project
		}
		t.Fatalf("%s reads no admission block of INFRA: %s", login, response.Body)
		return "", legion.AdmissionBlock{}
	}
	requireDaemonsNumber := func(at time.Time, p0 int) {
		t.Helper()
		if text, decoded := header("alice"); decoded.P0Holders == nil || *decoded.P0Holders != p0 {
			t.Errorf("alice's header is %s, want the daemon's %d P0 holders", text, p0)
		}
		text, told := block("alice")
		if told.Admission.P0Holders == nil || *told.Admission.P0Holders != p0 || told.ObservedAt == nil || !told.ObservedAt.Equal(at) {
			t.Errorf("alice's admission block is %s, want the daemon's %d P0 holders, observed at %s", text, p0, at)
		}
	}
	readers := []struct {
		login     string
		p0, slots int
	}{{member, 2, 3}, {boardMember, 1, 2}}

	report(now.Add(-3*time.Hour), 2, seen...)
	before, blockBefore := map[string]string{}, map[string]string{}
	for _, reader := range readers {
		text, decoded := header(reader.login)
		if decoded.P0Holders == nil || *decoded.P0Holders != reader.p0 || decoded.SlotsInUse != reader.slots {
			t.Errorf("%s's header is %s, want %d P0 holders of %d in a slot", reader.login, text, reader.p0, reader.slots)
		}
		before[reader.login] = text
		admission, told := block(reader.login)
		if told.Admission.P0Holders == nil || *told.Admission.P0Holders != reader.p0 {
			t.Errorf("%s's admission block is %s, want %d P0 holders", reader.login, admission, reader.p0)
		}
		blockBefore[reader.login] = admission
	}
	requireDaemonsNumber(now.Add(-3*time.Hour), 2)

	report(now.Add(-2*time.Hour), 3, append(slices.Clone(seen), hidden)...)
	for _, reader := range readers {
		if text, _ := header(reader.login); text != before[reader.login] {
			t.Errorf("%s's header tells of a hidden holder: %s, want it as before, %s", reader.login, text, before[reader.login])
		}
		if admission, _ := block(reader.login); admission != blockBefore[reader.login] {
			t.Errorf("%s's admission block tells of a hidden holder: %s, want it as before, %s", reader.login, admission, blockBefore[reader.login])
		}
	}
	requireDaemonsNumber(now.Add(-2*time.Hour), 3)
	if admission, _ := block("alice"); !strings.Contains(admission, hidden) {
		t.Errorf("alice's admission block is %s, want %s among its holders", admission, hidden)
	}

	seedLegionObservation(t, database, "INFRA", seen[0], legion.FieldPhase, `"reviewing"`, now.Add(-150*time.Minute))
	requireTaken(t, "raise an issue in a slot to P0", dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+seen[1], map[string]any{"priority": 0}, "alice"),
		http.StatusOK)
	raised, blockRaised := map[string]string{}, map[string]string{}
	for _, reader := range readers {
		text, decoded := header(reader.login)
		admission, told := block(reader.login)
		if decoded.P0Holders == nil || *decoded.P0Holders != reader.p0+1 || told.Admission.P0Holders == nil || *told.Admission.P0Holders != reader.p0+1 {
			t.Errorf("%s reads %s and %s once another holder is P0, want %d P0 holders", reader.login, text, admission, reader.p0+1)
		}
		raised[reader.login], blockRaised[reader.login] = text, admission
	}
	report(now.Add(-time.Hour), 2, seen...)
	for _, reader := range readers {
		if text, _ := header(reader.login); text != raised[reader.login] {
			t.Errorf("%s's header tells that a hidden holder left before the daemon read the new priority: %s, want %s", reader.login, text, raised[reader.login])
		}
		if admission, _ := block(reader.login); admission != blockRaised[reader.login] {
			t.Errorf("%s's admission block tells that a hidden holder left before the daemon read the new priority: %s, want %s", reader.login, admission, blockRaised[reader.login])
		}
	}
	requireDaemonsNumber(now.Add(-time.Hour), 2)
	report(now.Add(-30*time.Minute), 1, seen[1:]...)
	outside := []string{member, boardMember}
	for _, read := range []struct {
		what    string
		readers []string
		from    time.Duration
		query   url.Values
		total   int
		want    []time.Duration
	}{
		{"the daemon's reports", outside, 5 * time.Hour, url.Values{"field": {legion.FieldAdmission}}, 2, []time.Duration{3 * time.Hour, 30 * time.Minute}},
		{"the daemon's reports", []string{"alice"}, 5 * time.Hour, url.Values{"field": {legion.FieldAdmission}}, 4,
			[]time.Duration{3 * time.Hour, 2 * time.Hour, time.Hour, 30 * time.Minute}},
		{"the reports since before the hidden issue took its slot", outside, 140 * time.Minute, url.Values{}, 1, []time.Duration{30 * time.Minute}},
		{"the reports since before the hidden issue took its slot", []string{"alice"}, 140 * time.Minute, url.Values{}, 3,
			[]time.Duration{2 * time.Hour, time.Hour, 30 * time.Minute}},
		{"every change, first page", outside, 200 * time.Minute, url.Values{"limit": {"2"}}, 3, []time.Duration{3 * time.Hour, 150 * time.Minute}},
		{"every change, second page", outside, 200 * time.Minute, url.Values{"limit": {"2"}, "offset": {"2"}}, 3, []time.Duration{30 * time.Minute}},
	} {
		read.query.Set("from", now.Add(-read.from).Format(time.RFC3339))
		read.query.Set("to", now.Format(time.RFC3339))
		for _, login := range read.readers {
			response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/INFRA/legion/observations?"+read.query.Encode(), nil, login)
			requireTaken(t, login+"'s read of "+read.what, response, http.StatusOK)
			answer := decodeBody[page[legionObservationItem]](t, response)
			var got []time.Duration
			for _, item := range answer.Items {
				got = append(got, now.Sub(item.ObservedAt))
				if item.Field == legion.FieldAdmission && strings.Contains(string(item.Value), "p0Holders") != (login == "alice") {
					t.Errorf("%s reads the report %s: its P0 number is for a reader of every project alone", login, item.Value)
				}
			}
			if !slices.Equal(got, read.want) || answer.Total != read.total {
				t.Errorf("%s reads %s from %v ago and total %d, want %v and %d", login, read.what, got, answer.Total, read.want, read.total)
			}
		}
	}
}
