//go:build testhooks

package routes_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/requestkit"
	"github.com/cybermonklabs/legion/dispatch/internal/apptest/callerfixture"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

type walkOfACase struct {
	testing.TB
	said string
}

func (*walkOfACase) Helper() {}

func (walk *walkOfACase) Fatal(args ...any) { walk.said = fmt.Sprint(args...) }

type madeUpListQuery struct {
	IDs   []string `query:"ids,comma"`
	Issue *string  `query:"issue"`
}

func madeUpList(by core.CaseChoice) core.ApiRouteForTest {
	return requestkit.MountRowForTest(core.RouteRowForTest{
		Method: http.MethodGet, Pattern: "/_test/made-up-lists", Versions: core.OnlyV2ForAPI, Query: madeUpListQuery{}, By: by,
		Cases: core.Cases{
			"ids": {Entry: core.RouteRowForTest{Method: http.MethodGet, Pattern: "/_test/made-up-lists/batch", Versions: core.OnlyV2ForAPI,
				Query: struct {
					IDs []string `query:"ids,comma"`
				}{}}},
			"issue": {Path: map[string]string{"key": "issue", "part": "part"},
				Entry: core.RouteRowForTest{Method: http.MethodGet, Pattern: "/_test/issues/{key}/made-up-lists/{part}", Versions: core.OnlyV2ForAPI}},
		},
	})[0]
}

// A walk over the cases of an address asks each of them by name. A request whose words choose another
// case, or none, fails the walk, also where a function of the route's own reads the words.
func TestAWalksRequestReachesTheCaseThatTheWalkNames(t *testing.T) {
	t.Parallel()
	const address = "/api/v2/_test/made-up-lists"
	owners := []string{"ids", "issue"}
	pick := func(_ *http.Request, sent *core.CaseFields, _ func() (model.Viewer, error)) (string, error) {
		for _, owner := range owners {
			if sent.Has(owner) {
				return owner, nil
			}
		}
		return "", core.RefuseNoCase(sent, owners)
	}
	words := core.CaseChoice{Fields: owners, Names: owners, Pick: pick}
	lookUp := core.CaseChoice{Fields: owners, Names: owners, Pick: func(r *http.Request, sent *core.CaseFields, viewer func() (model.Viewer, error)) (string, error) {
		if _, err := viewer(); err != nil {
			return "", err
		}
		return pick(r, sent, viewer)
	}}
	finds := func(fields ...string) core.CaseChoice {
		return core.CaseChoice{Fields: fields, Names: owners, Finds: []string{"issue"}, Pick: func(*http.Request, *core.CaseFields, func() (model.Viewer, error)) (string, error) {
			t.Error("the walk made a look-up that the row states in Finds")
			return "", nil
		}}
	}
	for _, row := range []struct {
		name   string
		by     core.CaseChoice
		query  string
		opens  string
		closes string
	}{
		{name: "words that choose the case", by: words, query: "?issue=TEST-1"},
		{name: "words that choose none", by: words, opens: "GET " + address + " reaches no case of " + address + " (", closes: "), and the walk asks for issue"},
		{name: "words that choose another", by: words, query: "?ids=7",
			opens: "GET " + address + "?ids=7 is for the case \"ids\" of " + address, closes: ", and the walk asks for issue"},
		{name: "a parameter that chooses another", by: core.CaseChoice{Sent: owners}, query: "?ids=7",
			opens: "GET " + address + "?ids=7 is for the case \"ids\" of " + address, closes: ", and the walk asks for issue"},
		{name: "a look-up by what the caller sees", by: lookUp},
		{name: "a look-up by a field that is sent", by: finds("ids", "part"), query: "?ids=7"},
		{name: "a look-up by nothing", by: finds("ids"), opens: "GET " + address + " sends none of ids, by which " + address + " finds the issue of its case issue",
			closes: ": state one in a row of testserver.AddressValues"},
		{name: "a look-up with no more than the Path gives", by: finds("ids", "part"), query: "?part=1",
			opens:  "GET " + address + "?part=1 sends none of ids, by which " + address + " finds the issue of its case issue",
			closes: ": state one in a row of testserver.AddressValues"},
		{name: "a look-up by what the Path gives", by: finds("part"), query: "?part=1"},
		{name: "a look-up by what the Path gives, not sent", by: finds("part"), opens: "GET " + address + " sends none of part, by which " + address + " finds the issue of its case issue",
			closes: ": state one in a row of testserver.AddressValues"},
	} {
		t.Run(row.name, func(t *testing.T) {
			served := madeUpList(row.by)
			at := slices.IndexFunc(served.Entries, func(entry core.CaseEntry) bool { return entry.Name == "issue" })
			walk := &walkOfACase{TB: t}
			testserver.RequireCase(walk, served, served.Entries[at], testserver.Asked{Method: http.MethodGet, Target: address + row.query})
			if row.opens == "" && walk.said != "" || !strings.HasPrefix(walk.said, row.opens) || !strings.HasSuffix(walk.said, row.closes) {
				t.Errorf("the walk says %q, want it to open %q and to close %q", walk.said, row.opens, row.closes)
			}
		})
	}
}

// The address of an entry names no id where its own parameter does. A walk that asks for the entry
// with no query then names an id that nothing has, since without one the request is for no case.
func TestAWalkNamesAnIDForTheCaseThatAParameterChooses(t *testing.T) {
	t.Parallel()
	owners := []string{"ids", "issue"}
	for name, by := range map[string]core.CaseChoice{
		"the parameter that is sent": {Sent: owners},
		"a function of the route's own": {Fields: owners, Names: owners, Pick: func(_ *http.Request, sent *core.CaseFields, _ func() (model.Viewer, error)) (string, error) {
			for _, owner := range owners {
				if sent.Has(owner) {
					return owner, nil
				}
			}
			return "", core.RefuseNoCase(sent, owners)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			table := []core.ApiRouteForTest{madeUpList(by)}
			at := slices.IndexFunc(table[0].Entries, func(entry core.CaseEntry) bool { return entry.Name == "ids" })
			for query, want := range map[string]string{"": "?ids=" + apitest.RouteProbePath("{id}"), "?ids=7": "?ids=7"} {
				asked := testserver.AtPublicAddress(t, table, table[0].Entries[at].Route, "/api/v2/_test/made-up-lists/batch"+query, nil)
				if asked.Target != "/api/v2/_test/made-up-lists"+want {
					t.Errorf("the request for the entry with the query %q goes to %s, want the query %q", query, asked.Target, want)
				}
			}
		})
	}
}

// A test that gives the handlers of a route another server gives them to each case too, whose route has
// no handler of its own. The case then answers there, on the request as that test changes it.
func TestAnotherServerAnswersEachCaseOfAnAddress(t *testing.T) {
	t.Parallel()
	on := func(server string) core.ApiRouteForTest {
		entry := func(name string) core.Case {
			return core.Case{Entry: core.RouteRowForTest{Method: http.MethodGet, Pattern: "/_test/made-up-orders/" + name, Versions: core.OnlyV2ForAPI,
				Handler: func(w http.ResponseWriter, r *http.Request) {
					_, _ = fmt.Fprintf(w, "%s %s as %s", server, name, r.Header.Get("Made-Up-Reader"))
				}}}
		}
		route := requestkit.MountRowForTest(core.RouteRowForTest{Method: http.MethodGet, Pattern: "/_test/made-up-orders", Versions: core.OnlyV2ForAPI,
			By: core.CaseChoice{Value: "order"}, Cases: core.Cases{"rank": entry("rank"), "time": entry("time")}})[0]
		for at := range route.Entries {
			name := route.Entries[at].Name
			route.Entries[at].Route.AuthorizeRequestKey = func(_ http.ResponseWriter, r *http.Request) bool {
				return server == "the other" && r.Header.Get("Made-Up-Reader") == "alice"
			}
			route.Entries[at].Route.AuthorizeStoredSuccess = func(_ http.ResponseWriter, r *http.Request, stored []byte) ([]byte, bool) {
				return fmt.Appendf(stored, " to %s by %s %s", r.Header.Get("Made-Up-Reader"), server, name), true
			}
		}
		return route
	}
	served := on("its own")
	answered := testserver.AnsweredBy(served, on("the other"), func(r *http.Request) *http.Request {
		r = r.Clone(r.Context())
		r.Header.Set("Made-Up-Reader", "alice")
		return r
	})
	if len(answered.Entries) != 2 {
		t.Fatalf("the address has the cases %v, want both", answered.Entries)
	}
	for at, entry := range answered.Entries {
		request, answer := httptest.NewRequest(http.MethodGet, "/", nil), httptest.NewRecorder()
		entry.Route.Handler(answer, request)
		if want := "the other " + entry.Name + " as alice"; answer.Body.String() != want {
			t.Errorf("the case %s answers %q, want %q", entry.Name, answer.Body, want)
		}
		if !entry.Route.AuthorizeRequestKey(answer, request) {
			t.Errorf("the key of a request for the case %s is judged by its own server, or without the change of the request", entry.Name)
		}
		if kept, _ := entry.Route.AuthorizeStoredSuccess(answer, request, []byte("kept")); string(kept) != "kept to alice by the other "+entry.Name {
			t.Errorf("the kept answer of the case %s is %q, want it judged by the other server for alice", entry.Name, kept)
		}
		own := httptest.NewRecorder()
		served.Entries[at].Route.Handler(own, request)
		if want := "its own " + entry.Name + " as "; own.Body.String() != want {
			t.Errorf("the case %s of the table that was given answers %q, want %q as before", entry.Name, own.Body, want)
		}
	}
}

type madeUpPartsQuery struct {
	Include string `query:"include"`
}

// Where the value of a field chooses the case, a walk that asks for an entry sends the entry's name
// in that field: in the query where the route declares it there, and in the body elsewhere. So does
// the walk of the callers, which sends a body that is no JSON as it is. A request that names another
// case itself fails the walk.
func TestAWalkSendsTheNameOfTheCaseThatAValueChooses(t *testing.T) {
	t.Parallel()
	const address = "/api/v2/_test/made-up-parts"
	choose := func(field string) core.CaseChoice {
		return core.CaseChoice{Fields: []string{field}, Names: []string{"whole", "part"}, Pick: func(_ *http.Request, sent *core.CaseFields, _ func() (model.Viewer, error)) (string, error) {
			return cmp.Or(sent.Text(field), "whole"), nil
		}}
	}
	for name, row := range map[string]struct {
		method, field string
		query         any
		body, want    any
		target        string
	}{
		"a value of the query": {method: http.MethodGet, field: "include", query: madeUpPartsQuery{}, target: address + "?include=part"},
		"a value of the body": {method: http.MethodPut, field: "state", body: map[string]any{"kept": "x"},
			want: map[string]any{"kept": "x", "state": "part"}, target: address},
	} {
		t.Run(name, func(t *testing.T) {
			entry := func(name string) core.Case {
				return core.Case{Entry: core.RouteRowForTest{Method: row.method, Pattern: "/_test/made-up-parts/" + name, Versions: core.OnlyV2ForAPI}}
			}
			table := requestkit.MountRowForTest(core.RouteRowForTest{
				Method: row.method, Pattern: "/_test/made-up-parts", Versions: core.OnlyV2ForAPI, Query: row.query, By: choose(row.field),
				Cases: core.Cases{"whole": entry("whole"), "part": entry("part")},
			})
			at := slices.IndexFunc(table[0].Entries, func(entry core.CaseEntry) bool { return entry.Name == "part" })
			asked := testserver.AtPublicAddress(t, table, table[0].Entries[at].Route, address+"/part", row.body)
			if asked.Target != row.target || !reflect.DeepEqual(asked.Body, row.want) {
				t.Errorf("the walk asks %s with the body %v, want %s with %v", asked.Target, asked.Body, row.target, row.want)
			}
			send := callerfixture.CallerSend{Method: row.method, Target: address + "/part", Body: row.body, At: &callerfixture.MountedCase{Route: table[0], Entry: table[0].Entries[at]}}
			if sent := send.AtItsCase(t); sent.Target != row.target || !reflect.DeepEqual(sent.Body, row.want) {
				t.Errorf("the walk of the callers asks %s with the body %v, want %s with %v", sent.Target, sent.Body, row.target, row.want)
			}
			send.Raw = []byte("{")
			if sent := send.AtItsCase(t); sent.Target != row.target || string(sent.Raw) != "{" {
				t.Errorf("the walk of the callers asks %s with the body %s, want %s with the body that is no JSON", sent.Target, sent.Raw, row.target)
			}
			walk, target, body := &walkOfACase{TB: t}, address+"/part", row.body
			if row.query != nil {
				target += "?" + row.field + "=whole"
			} else {
				body = map[string]any{row.field: "whole"}
			}
			testserver.AtPublicAddress(walk, table, table[0].Entries[at].Route, target, body)
			if !strings.HasSuffix(walk.said, ", and the walk asks for part") {
				t.Errorf("a request that names the case whole itself: the walk says %q, want it to fail", walk.said)
			}
		})
	}
}

// A path value of an entry that the route reads in the body is sent there as its type asks: where the
// body has a whole number, the server refuses the digits as a text. The choice reads them as a text.
func TestAWalkSendsAWholeNumberOfTheBodyAsANumber(t *testing.T) {
	t.Parallel()
	entry := func(name string) core.Case {
		return core.Case{Path: map[string]string{"key": "issue", "attempt": "attempt"},
			Entry: core.RouteRowForTest{Method: http.MethodPatch, Pattern: "/issues/{key}/made-up-turns/{attempt}/" + name, Versions: core.OnlyV2ForAPI}}
	}
	table := requestkit.MountRowForTest(core.RouteRowForTest{
		Method: http.MethodPatch, Pattern: "/made-up-turns", Versions: core.OnlyV2ForAPI,
		Body: core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: struct {
			Issue   string `json:"issue"`
			Attempt *int   `json:"attempt"`
		}{}},
		By: core.CaseChoice{Fields: []string{"attempt"}, Names: []string{"first", "later"}, Pick: func(_ *http.Request, sent *core.CaseFields, _ func() (model.Viewer, error)) (string, error) {
			if sent.Text("attempt") == "1" {
				return "first", nil
			}
			return "later", nil
		}},
		Cases: core.Cases{"first": entry("first"), "later": entry("later")},
	})
	for at, attempt := range []string{"1", "12"} {
		route := table[0].Entries[at].Route
		asked := testserver.AtPublicAddress(t, table, route, strings.NewReplacer("{key}", "7", "{attempt}", attempt).Replace(route.Pattern), nil)
		if body, err := json.Marshal(asked.Body); err != nil || string(body) != `{"attempt":`+attempt+`,"issue":"7"}` {
			t.Errorf("the walk sends the body %s (%v) for the attempt %s, want the attempt as a number and the issue as a text", body, err, attempt)
		}
	}
}

var _ = apitest.AddRows(testserver.AddressValues, "AddressValues", map[string]func(map[string]string) map[string]string{
	"PATCH /api/v2/made-up-deliveries/{id}": func(entry map[string]string) map[string]string {
		return map[string]string{"id": entry["id"] + "~" + entry["session_id"]}
	},
	"PATCH /api/v2/made-up-receipts": func(entry map[string]string) map[string]string {
		return map[string]string{"receipt": "of " + entry["id"]}
	},
})

// Where a choice takes the id of the address apart into the values of its entry, or finds them by a
// member of the body, the Path of the case gives the walk nothing to send. The value comes from the
// address's row of AddressValues, and without one the walk fails before it sends the name of the
// wildcard as an id.
func TestAWalkTakesTheIDThatNoPathGivesFromItsRow(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, pattern, target, says string
		members                     map[string]any
	}{
		{name: "with a row", pattern: "/made-up-deliveries/{id}", target: "/api/v2/made-up-deliveries/7~s1"},
		{name: "with a row for a member of the body", pattern: "/made-up-receipts", target: "/api/v2/made-up-receipts", members: map[string]any{"receipt": "of 7"}},
		{name: "without one", pattern: "/made-up-receipts/{id}",
			says: "the Path of the case comment gives no {id} of PATCH /api/v2/made-up-receipts/{id}: state it in a row of testserver.AddressValues"},
	} {
		t.Run(row.name, func(t *testing.T) {
			served := requestkit.MountRowForTest(core.RouteRowForTest{
				Method: http.MethodPatch, Pattern: row.pattern, Versions: core.OnlyV2ForAPI,
				By: core.CaseChoice{Fields: []string{"id"}, Names: []string{"comment"}, Finds: []string{"comment", "session"},
					Pick: func(*http.Request, *core.CaseFields, func() (model.Viewer, error)) (string, error) {
						return "comment", nil
					}},
				Cases: core.Cases{"comment": {Path: map[string]string{"id": "comment", "session_id": "session"},
					Entry: core.RouteRowForTest{Method: http.MethodPatch, Pattern: "/comments/{id}/made-up-deliveries/{session_id}", Versions: core.OnlyV2ForAPI}}},
			})[0]
			walk := &walkOfACase{TB: t}
			asked, members := testserver.AtCase(walk, served, served.Entries[0], "/api/v2/comments/7/made-up-deliveries/s1")
			if walk.said != row.says || asked.Target != row.target || !maps.Equal(members, row.members) {
				t.Errorf("the walk says %q and asks %q with %v, want it to say %q and to ask %q with %v", walk.said, asked.Target, members, row.says, row.target, row.members)
			}
		})
	}
}

// A test that borrows a row of the product names it by its own address. It finds the row also where
// only a case of another address holds it, and one with an address of its own before that.
func TestABorrowedRowIsFoundAmongTheEntriesOfCases(t *testing.T) {
	t.Parallel()
	builders := []func(*core.Server) core.RouteRow{
		func(*core.Server) core.RouteRow { return faultPosts() },
		func(*core.Server) core.RouteRow {
			row := faultEntry(http.MethodPost, "/issues/{key}/made-up-votes", faultVote{})
			row.Description = "The row of the address."
			return row
		},
	}
	for pattern, want := range map[string]string{
		"/issues/{key}/made-up-notes": testserver.MadeUpRow().Description,
		"/issues/{key}/made-up-votes": "The row of the address.",
	} {
		row := testserver.RowAmong(&core.Server{}, builders, http.MethodPost, pattern)
		if row.Method != http.MethodPost || row.Pattern != pattern || row.Description != want {
			t.Errorf("the row of POST %s is %s %s, %q, want the one that says %q", pattern, row.Method, row.Pattern, row.Description, want)
		}
	}
	defer func() {
		if said := recover(); said != "no row states GET /issues/{key}/made-up-notes" {
			t.Errorf("a row that neither an address nor a case holds: the search says %v, want it to name the row", said)
		}
	}()
	testserver.RowAmong(&core.Server{}, builders, http.MethodGet, "/issues/{key}/made-up-notes")
}
