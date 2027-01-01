package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

const httpMadeAtSource = `
import ("context"; "net/http"; "net/url")
type call struct{ base string }
func (c *call) send(ctx context.Context, path string) int {
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, nil)
	http.DefaultClient.Do(req)
	return 0
}
type Action func(ctx context.Context) int
func claimRequest(request string) func(c *call) Action {
	return func(c *call) Action {
		return func(ctx context.Context) int { return c.send(ctx, "/claims/"+url.PathEscape("t")+"/"+request) }
	}
}
func pair(kind, verb string) func(c *call) Action {
	return func(c *call) Action {
		return func(ctx context.Context) int { return c.send(ctx, "/"+kind+"/"+verb) }
	}
}
func only(verb string) func(c *call) Action {
	return func(c *call) Action {
		return func(ctx context.Context) int { return c.send(ctx, "/only/"+verb) }
	}
}
func commands() []func(c *call) Action {
	return []func(c *call) Action{
		claimRequest("stop"),
		claimRequest("close"),
		claimRequest("stop") /* again */,
		pair("a", "x"),
		pair("b", "y"),
		only("one"),
		only("one") /* again */,
	}
}
`

// A row whose route takes a factory's parameter names the factory calls that pass its value
// (made_at): each such call, and only the calls of the value it sends. Two parameters of one
// factory take the values of one call together. A value every call passes needs no made_at.
func TestHTTPFactoryValueRowSaysWhereItIsMade(t *testing.T) {
	w := fixture(t, "", httpMadeAtSource)
	at := func(needle string) string {
		return fmt.Sprintf("fixture.go:%d example.org/fixture.commands", httpFixtureLineOf(t, httpMadeAtSource, needle))
	}
	stop, stopAgain := at(`claimRequest("stop"),`), at(`claimRequest("stop") /* again */`)
	want := map[string][]string{
		"POST /claims/t/stop":  {stop, stopAgain},
		"POST /claims/t/close": {at(`claimRequest("close")`)},
		"POST /a/x":            {at(`pair("a", "x")`)},
		"POST /b/y":            {at(`pair("b", "y")`)},
		"POST /only/one":       nil,
	}
	got := map[string][]string{}
	var names []string
	for _, r := range w.httpClients(w.routes()) {
		names = append(names, r.Name)
		if len(r.From) != 1 {
			t.Fatalf("%s has %d code ends", r.Name, len(r.From))
		}
		var made []string
		if r.From[0].MadeAt != nil {
			for _, m := range *r.From[0].MadeAt {
				made = append(made, fmt.Sprintf("%s:%d %s", m.File, m.Line, m.Symbol))
			}
		}
		got[r.Name] = made
		text, err := json.Marshal(r.From[0])
		if err != nil {
			t.Fatal(err)
		}
		if has := strings.Contains(string(text), `"made_at":`); has != (want[r.Name] != nil) {
			t.Errorf("%s: the JSON code end has made_at %v, want %v: %s", r.Name, has, want[r.Name] != nil, text)
		}
	}
	slices.Sort(names)
	var wantNames []string
	for name := range want {
		wantNames = append(wantNames, name)
	}
	slices.Sort(wantNames)
	if !slices.Equal(names, wantNames) {
		t.Fatalf("rows %v, want %v (one per value a factory call passes, the two parameters of one call together)", names, wantNames)
	}
	for name, calls := range want {
		if !slices.Equal(got[name], calls) {
			t.Errorf("%s made_at %v, want %v", name, got[name], calls)
		}
	}
}
