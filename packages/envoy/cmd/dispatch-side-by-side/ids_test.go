package main

import (
	"bytes"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/continuation"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside/comparison"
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
