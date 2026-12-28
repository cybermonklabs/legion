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
// among those of every project gives the same number and names no hidden issue. The daemon's reports of
// both moments read alike to them too. alice, who sees VAULT, gets the daemon's own number each time.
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
		_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, "VAULT", model.ProjectPrivate, by)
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
	block := func(login string) (string, *int) {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/legion/admission-blocks", nil, login)
		requireTaken(t, login+"'s read of the admission blocks", response, http.StatusOK)
		for _, project := range decodeBody[legionAdmissionBlocksResponse](t, response).Projects {
			if project.Project != "INFRA" || project.Admission == nil {
				continue
			}
			text, err := json.Marshal(project.Admission)
			if err != nil {
				t.Fatal(err)
			}
			return string(text), project.Admission.P0Holders
		}
		t.Fatalf("%s reads no admission block of INFRA: %s", login, response.Body)
		return "", nil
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
		admission, holders := block(reader.login)
		if holders == nil || *holders != reader.p0 {
			t.Errorf("%s's admission block is %s, want %d P0 holders", reader.login, admission, reader.p0)
		}
		blockBefore[reader.login] = admission
	}
	if text, decoded := header("alice"); decoded.P0Holders == nil || *decoded.P0Holders != 2 {
		t.Errorf("alice's header is %s, want the daemon's 2 P0 holders", text)
	}
	if admission, holders := block("alice"); holders == nil || *holders != 2 {
		t.Errorf("alice's admission block is %s, want the daemon's 2 P0 holders", admission)
	}

	report(now.Add(-2*time.Hour), 3, append(slices.Clone(seen), hidden)...)
	for _, reader := range readers {
		if text, _ := header(reader.login); text != before[reader.login] {
			t.Errorf("%s's header tells of a hidden holder: %s, want it as before, %s", reader.login, text, before[reader.login])
		}
		if admission, _ := block(reader.login); admission != blockBefore[reader.login] {
			t.Errorf("%s's admission block tells of a hidden holder: %s, want it as before, %s", reader.login, admission, blockBefore[reader.login])
		}
	}
	if text, decoded := header("alice"); decoded.P0Holders == nil || *decoded.P0Holders != 3 {
		t.Errorf("alice's header is %s, want the daemon's 3 P0 holders", text)
	}
	if admission, holders := block("alice"); holders == nil || *holders != 3 || !strings.Contains(admission, hidden) {
		t.Errorf("alice's admission block is %s, want the daemon's 3 P0 holders and %s", admission, hidden)
	}

	window := url.Values{"field": {legion.FieldAdmission}, "from": {now.Add(-5 * time.Hour).Format(time.RFC3339)}, "to": {now.Format(time.RFC3339)}}
	for _, login := range []string{member, boardMember, "alice"} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/INFRA/legion/observations?"+window.Encode(), nil, login)
		requireTaken(t, login+"'s read of the daemon's reports", response, http.StatusOK)
		reports := decodeBody[page[legionObservationItem]](t, response).Items
		if len(reports) != 2 {
			t.Fatalf("%s reads %d reports, want 2: %s", login, len(reports), response.Body)
		}
		first, second := string(reports[0].Value), string(reports[1].Value)
		if login == "alice" {
			if !strings.Contains(first, `"p0Holders":2`) || !strings.Contains(second, `"p0Holders":3`) {
				t.Errorf("alice reads %s and %s, want the daemon's numbers 2 and 3", first, second)
			}
		} else if first != second || strings.Contains(first, "p0Holders") {
			t.Errorf("%s can tell the report with a hidden holder, %s, from the one without, %s", login, second, first)
		}
	}
}
