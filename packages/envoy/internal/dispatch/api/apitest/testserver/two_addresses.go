//go:build testhooks

package testserver

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// AddressRig sends the same requests to two addresses of one thing and says what each of them did. Its server holds
// the project TEST, which names the restricted member apitest.AccessRestricted and not the restricted member
// apitest.UnlistedPerson.
type AddressRig struct {
	Handler  http.Handler
	Database *store.Store
	Files    *filestest.Memory
	Deps     core.Deps
	logged   *apitest.LogBuffer
	contract *TourContract
}

// AddressStep is one request of a walk and the answer that it must get at each address.
type AddressStep struct {
	What   string
	Status int
	Code   string
	Send   func(path string) *httptest.ResponseRecorder
}

func NewAddressRig(t *testing.T) *AddressRig {
	t.Helper()
	logged, logger := apitest.ServerLog()
	stored := filestest.NewMemory()
	handler, database, deps := NewTestServer(t, TestServerOptions{Settle: apitest.PastTheRun, Logger: logger, Files: stored})
	apitest.CreateTestProject(t, handler, "TEST")
	SeedMember(t, database, deps, apitest.AccessRestricted, "restricted", "TEST")
	SeedMember(t, database, deps, apitest.UnlistedPerson, "restricted", "")
	return &AddressRig{Handler: handler, Database: database, Files: stored, Deps: deps, logged: logged, contract: NewTourContract(t)}
}

// Walk sends steps to path, which must be an address of route, and answers what a caller sees of them: each answer, and
// then each event that they wrote. It holds each answer to route's contract and to the step, and wants one line of the
// access log that names route. names gives what differs between two walks one word.
func (rig *AddressRig) Walk(t *testing.T, route, path string, names *strings.Replacer, steps []AddressStep) []string {
	t.Helper()
	row := TableRoute(t, route)
	var last int64
	if err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from events`).Scan(&last); err != nil {
		t.Fatalf("read the last event: %v", err)
	}
	var seen []string
	for _, step := range steps {
		before := len(apitest.AccessLines(t, rig.logged))
		answer := step.Send(path)
		lines := apitest.AccessLines(t, rig.logged)[before:]
		if code := apitest.GateRefusalOf(answer).Code; answer.Code != step.Status || code != step.Code {
			t.Fatalf("%s at %s: status=%d body=%s, want %d %s", step.What, path, answer.Code, answer.Body.String(), step.Status, step.Code)
		}
		_, pattern, _ := strings.Cut(route, " ")
		if len(lines) != 1 || accesslogtest.Field(lines[0], "route") != pattern {
			t.Fatalf("%s at %s wrote the access-log lines %q, want one that names %s", step.What, path, lines, pattern)
		}
		rig.contract.HoldStatusOrDefault(t, row, answer)
		logged := fmt.Sprintf("caller_kind=%s credential=%s upload_source=%s", accesslogtest.Field(lines[0], "caller_kind"),
			accesslogtest.Field(lines[0], "credential"), accesslogtest.Field(lines[0], "upload_source"))
		seen = append(seen, step.What+": "+apitest.AnswerText(answer, names)+"\n"+logged)
	}
	return append(seen, rig.eventsAfter(t, last, names)...)
}

func (rig *AddressRig) eventsAfter(t *testing.T, last int64, names *strings.Replacer) []string {
	t.Helper()
	rows, err := rig.Database.Pool.Query(t.Context(), `
		select type || ' by ' || (actor ->> 'kind') || ' ' || (actor ->> 'id') || ': ' || payload::text from events where id > $1 order by id`, last)
	if err != nil {
		t.Fatalf("read the events of the walk: %v", err)
	}
	defer rows.Close()
	var events []string
	for rows.Next() {
		var event string
		if err := rows.Scan(&event); err != nil {
			t.Fatalf("read an event of the walk: %v", err)
		}
		events = append(events, apitest.WithoutIDsAndTimes(event, names))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the events of the walk: %v", err)
	}
	return events
}

// RequireAlike fails where the walk at the final address saw or wrote something else than the walk at the address it
// replaces.
func RequireAlike(t *testing.T, replaced, final []string) {
	t.Helper()
	for at := range max(len(replaced), len(final)) {
		var was, is string
		if at < len(replaced) {
			was = replaced[at]
		}
		if at < len(final) {
			is = final[at]
		}
		if was != is {
			t.Errorf("at the final address:\n%s\nwant, as at the address it replaces:\n%s", is, was)
		}
	}
}
