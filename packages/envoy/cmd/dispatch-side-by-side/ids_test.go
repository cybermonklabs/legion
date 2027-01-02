package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/continuation"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside/comparison"
)

// A side keeps a list of its own for the recorder's, so a request for a later page must name that side's
// token, or the side would refuse a page the recorder read. A drive that changed the token's place or its
// expiry sends that change of the side's own.
func TestALaterPageIsAskedForByTheSidesOwnToken(t *testing.T) {
	t.Parallel()
	expires := time.Date(2026, 12, 30, 3, 0, 0, 0, time.UTC)
	target := func(id uuid.UUID, place uint32, expires time.Time) string {
		return "/api/v2/issues?limit=1&page_token=" + continuation.Token{ID: id, Place: place, Expires: expires}.Encode()
	}
	answered := func(target string) http.Header { return http.Header{"Link": {"<" + target + `>; rel="next"`}} }
	recorded, own, unknown, later := uuid.New(), uuid.New(), uuid.New(), expires.Add(time.Minute)
	side := newSide(comparison.Head)
	side.learn(&sidebyside.Answer{Status: http.StatusOK, Header: answered(target(recorded, 1, expires)), Body: []byte("[]")},
		comparison.Answer{Status: http.StatusOK, Header: answered(target(own, 1, later)), Body: []byte("[]")})
	for name, tc := range map[string]struct{ sent, want string }{
		"the page after it":        {target(recorded, 1, expires), target(own, 1, later)},
		"another place":            {target(recorded, 7, expires), target(own, 7, later)},
		"another expiry":           {target(recorded, 1, expires.Add(-time.Hour)), target(own, 1, later.Add(-time.Hour))},
		"a list no answer showed":  {target(unknown, 1, expires), target(unknown, 1, expires)},
		"the list itself, by name": {"/lists/" + recorded.String(), "/lists/" + own.String()},
	} {
		if got := side.rewrite(sidebyside.Request{Target: tc.sent}).Target; got != tc.want {
			t.Errorf("%s: asked for as %s, want %s", name, got, tc.want)
		}
	}
}

const nodesSchema = `create table nodes (id text primary key); create table links (id int primary key, node text not null references nodes (id))`

func nodesServer(t *testing.T, answered func(sent string) string) *stub {
	t.Helper()
	s := newStub(t, nodesSchema)
	s.mux.HandleFunc("GET /nodes/{id}", func(w http.ResponseWriter, r *http.Request) {
		s.answers(w, r, http.StatusOK, `select convert_to(json_build_object('id', $1::text)::text, 'UTF8')`, answered(r.PathValue("id")))
	})
	return s
}

func linkedNode(id, sent string) []sidebyside.Request {
	return []sidebyside.Request{
		{World: "nodes", Mount: "GET /nodes/{id}", Setup: 1, Replay: []sidebyside.Change{{Table: "nodes", Op: "INSERT", New: json.RawMessage(`{"id":"` + id + `"}`), Depth: 1}}},
		{World: "nodes", Mount: "GET /nodes/{id}", Method: http.MethodGet, Target: "/nodes/" + sent, Answer: &sidebyside.Answer{Status: http.StatusOK, Body: []byte(`{"id":"` + id + `"}`)}},
		{World: "nodes", Mount: "GET /nodes/{id}", Setup: 1, Replay: []sidebyside.Change{{Table: "links", Op: "INSERT", New: json.RawMessage(`{"id":1,"node":"` + id + `"}`), Depth: 1}}},
		{World: "nodes", Mount: "GET /nodes/{id}", Method: http.MethodGet, Target: "/nodes/" + id, Answer: &sidebyside.Answer{Status: http.StatusOK, Body: []byte(`{"id":"` + id + `"}`)}},
	}
}

// A build that answers an id in the form it was sent is found by its answer. A text column holds the id in
// one form alone, so a later Setup must write the form that the side's own row has.
func TestAnIDInAnotherFormIsWrittenByNoLaterSetup(t *testing.T) {
	t.Parallel()
	id := uuid.NewString()
	for name, sent := range map[string]string{"in upper case": strings.ToUpper(id), "with no dashes": strings.ReplaceAll(id, "-", "")} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			head := nodesServer(t, func(sent string) string { return sent })
			log := sendTo(t, nodesServer(t, func(string) string { return id }), head, linkedNode(id, sent)...)
			if log.Stopped != nil {
				t.Fatalf("the world stopped: %+v, want each request sent", log.Stopped)
			}
			namedOnly(t, log.Differences, "body /id")
			if log.Differences[0].Request != 1 {
				t.Errorf("the difference is charged to request %d, want 1, the one sent in another form", log.Differences[0].Request)
			}
			var linked int
			if err := head.pool.QueryRow(t.Context(), `select count(*) from links where node = $1`, id).Scan(&linked); err != nil || linked != 1 {
				t.Errorf("%d links name the head's own node (%v), want 1", linked, err)
			}
		})
	}
}

// A store writes no zero at the end of a time's fraction, so the side's own time can hold another number of digits
// than the recorder's. A request that names the recorder's time must still name the side's own.
func TestATimeWithAnotherNumberOfDigitsIsLearned(t *testing.T) {
	t.Parallel()
	const recorded, own = "2026-12-27T10:00:57.247205Z", "2026-12-27T10:00:15.76964Z"
	side := newSide(comparison.Head)
	side.learn(&sidebyside.Answer{Status: http.StatusOK, Body: []byte(`{"made":"` + recorded + `"}`)},
		comparison.Answer{Status: http.StatusOK, Body: []byte(`{"made":"` + own + `"}`)})
	if got, want := side.rewrite(sidebyside.Request{Target: "/notes?before=" + recorded}).Target, "/notes?before="+own; got != want {
		t.Errorf("the request names %s, want %s", got, want)
	}
}

// An id of no row looks like a side's own id, so the run learns it, and only the store can refuse it. The world
// ends there, and the report holds the answer that gave the id.
func TestASetupsWriteThatTheStoreRefusesEndsItsWorldWithAReport(t *testing.T) {
	t.Parallel()
	id := uuid.NewString()
	own := func(string) string { return id }
	ofNoRow := func(string) string { return uuid.NewString() }
	for name, tc := range map[string]struct {
		base, head func(string) string
		refused    []string
		where      []string
		exit       int
		says       string
	}{
		"of the head":   {own, ofNoRow, []string{"head"}, []string{"body /id", "Setup"}, 1, "where the store of the head refused a write of its Setup: 1 of its 4 lines were not sent."},
		"of the base":   {ofNoRow, own, []string{"base"}, []string{"body /id", "Setup"}, 1, "where the store of the base refused a write of its Setup: 1 of its 4 lines were not sent."},
		"of both sides": {ofNoRow, ofNoRow, []string{"base", "head"}, nil, 2, "where the store of the base and that of the head refused a write of its Setup: 1 of its 4 lines were not sent."},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			log := sendTo(t, nodesServer(t, tc.base), nodesServer(t, tc.head), linkedNode(id, id)...)
			if log.Stopped == nil || log.Stopped.Request != 2 || !slices.Equal(log.Stopped.Refused, tc.refused) || len(log.Stopped.Never) != 0 {
				t.Fatalf("stopped %+v, want the world ended at request 2 by the store of %q", log.Stopped, tc.refused)
			}
			if tc.where != nil {
				namedOnly(t, log.Differences, tc.where...)
			}
			last := log.Differences[len(log.Differences)-1]
			for side, does := range map[string]string{"base": last.Base, "head": last.Head} {
				if refused := strings.Contains(does, "foreign key") && strings.Contains(does, `is not present in table "nodes"`); refused != slices.Contains(tc.refused, side) || !refused && does != "written" {
					t.Errorf("the %s: %q, want the store's own words where it refused, and else written", side, does)
				}
			}
			found := newReport(nil, nil, joinRuns([]worldRun{{name: "nodes", log: log}}).log, scope{})
			if exit, why := found.verdict(); exit != tc.exit || !strings.Contains(why, "1 worlds stopped") {
				t.Errorf("exit %d (%s), want %d and the world named", exit, why, tc.exit)
			}
			if summary := found.markdown(); !strings.Contains(summary, "The world nodes stopped at request 2, "+tc.says) {
				t.Errorf("the report does not say where the world stopped:\n%s", summary)
			}
		})
	}
}

// A fault of the run itself, such as a table the side lacks, is no answer of the build, so it must not read as one.
func TestOnlyARowTheStoreRefusesIsARefusal(t *testing.T) {
	t.Parallel()
	for code, want := range map[string]bool{
		pgerrcode.ForeignKeyViolation: true, pgerrcode.InvalidTextRepresentation: true, pgerrcode.RaiseException: true,
		pgerrcode.UndefinedTable: false, pgerrcode.QueryCanceled: false, pgerrcode.AdminShutdown: false,
	} {
		if got := refusalOf(fmt.Errorf("replay: %w", &pgconn.PgError{Code: code})) != ""; got != want {
			t.Errorf("SQLSTATE %s is a refusal: %v, want %v", code, got, want)
		}
	}
	if got := refusalOf(errors.New("the connection is closed")); got != "" {
		t.Errorf("an error that is not the store's is the refusal %q, want none", got)
	}
	if got := refusalOf(nil); got != "" {
		t.Errorf("no error is the refusal %q, want none", got)
	}
}

// A question map's tag is sealed under a random nonce, so a conditional read must name the tag that the side
// itself gave: it knows no other, and would answer 200 where the recorder answered 304.
func TestAConditionalReadOfAQuestionMapNamesTheTagTheSideGave(t *testing.T) {
	t.Parallel()
	const recorded, own, weak = `"qm3.cmVjb3JkZWQ"`, `"qm3.b3du"`, `W/"0"`
	side := newSide(comparison.Head)
	side.learn(&sidebyside.Answer{Status: http.StatusOK, Header: http.Header{"Etag": {recorded}}, Body: []byte("{}")},
		comparison.Answer{Status: http.StatusOK, Header: http.Header{"Etag": {own}}, Body: []byte("{}")})
	for sent, want := range map[string]string{recorded: own, weak: weak} {
		if got := side.rewrite(sidebyside.Request{Header: http.Header{"If-None-Match": {sent}}}).Header.Get("If-None-Match"); got != want {
			t.Errorf("the read names %s for %s, want %s", got, sent, want)
		}
	}
}

// A delegation-only token's refusal names whichever member it met first, so each side's may name another member of
// the body it was sent, and no other text.
func TestADelegationsRefusalMayNameAnyMemberOfTheBodyItWasSent(t *testing.T) {
	t.Parallel()
	refused := func(member, after string) served {
		got := jsonAnswer(http.StatusForbidden, `{"code":"DELEGATION_ONLY_TOKEN","error":"this credential is a delegation-only token; member \"`+member+`\" is not a text or placement field of this operation`+after+`"}`)
		return served{sent: sidebyside.Request{Body: []byte(`{"body":"A message.","delivery":"btw","target":"session:one"}`)}, answer: got}
	}
	for name, tc := range map[string]struct {
		head served
		want []string
	}{
		"another member of the body":   {refused("delivery", ""), nil},
		"a member the body lacks":      {refused("author", ""), []string{"body /error"}},
		"another text after the name":  {refused("delivery", ", ever"), []string{"body /error"}},
		"a refusal of another kind":    {served{sent: refused("target", "").sent, answer: jsonAnswer(http.StatusForbidden, `{"code":"DELEGATION_ONLY_TOKEN","error":"no"}`)}, []string{"body /error"}},
		"the same refusal by its code": {served{sent: refused("target", "").sent, answer: jsonAnswer(http.StatusForbidden, `{"code":"FORBIDDEN","error":"no"}`)}, []string{"body /code", "body /error"}},
	} {
		got, err := onePlainRequest().answers(delegationOnly, refused("target", ""), tc.head)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		t.Log(name)
		namedOnly(t, got, tc.want...)
	}
	got, err := onePlainRequest().answers("cookie", refused("target", ""), refused("delivery", ""))
	if err != nil {
		t.Fatal(err)
	}
	namedOnly(t, got, "body /error")
	moved := func(member string) served {
		side := refused(member, "")
		side.answer.Body = bytes.Replace(side.answer.Body, []byte(delegationOnlyCode), []byte("ANOTHER_REFUSAL"), 1)
		return side
	}
	if got, err = onePlainRequest().answers(delegationOnly, moved("target"), moved("delivery")); err != nil {
		t.Fatal(err)
	}
	namedOnly(t, got, "body /error")
}
