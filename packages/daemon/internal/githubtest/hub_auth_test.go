package githubtest

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
)

func TestHubVerifiesAppJWTAndAttributesReview(t *testing.T) {
	t.Parallel()
	const api = "https://api.github.com"
	h := NewHub(t, HubSpec{Apps: []HubApp{{Slug: "legion-review", ID: 17}, {Slug: "legion-implement", ID: 18}}, Installations: map[string]int64{"acme": 42}})
	g := h.Repository("acme", "widgets", "main")
	h.Repository("acme", "other", "main")
	g.Commit(t, "app-patch", map[string]string{"patch": "new file"}, "Patch")
	client := hubTestClient(t, h)
	jwt := func(slug string) string {
		pem, err := os.ReadFile(h.AppKeyFile(slug))
		if err != nil {
			t.Fatal(err)
		}
		token, err := appauth.GenerateJWT("17", string(pem), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	const grant = `{"repositories":["widgets"],"permissions":{"pull_requests":"write"}}`
	hubCallAs(t, client, jwt("legion-implement"), "POST", api+"/app/installations/42/access_tokens", grant, 401)
	valid := jwt("legion-review")
	hubCallAs(t, client, valid, "GET", api+"/app", "", 200)
	hubCallAs(t, client, valid, "GET", api+"/app/installations/42", "", 200)
	hubCallAs(t, client, valid, "GET", hubTestAPI+"/installation", "", 200)
	hubCallAs(t, client, valid, "GET", api+"/repos/acme/missing/installation", "", 404)
	hubCallAs(t, client, valid, "GET", api+"/repos/ACME/Widgets/installation", "", 200)
	answer := hubCallAs(t, client, valid, "POST", api+"/app/installations/42/access_tokens", grant, 201)
	var lease struct{ Token string }
	if err := json.Unmarshal(answer, &lease); err != nil || !strings.HasPrefix(lease.Token, "ghs_legion-review_") {
		t.Fatalf("unexpected token exchange response: %s (%v)", answer, err)
	}
	scope := hubCallAs(t, client, lease.Token, "GET", api+"/installation/repositories", "", 200)
	if !bytes.Contains(scope, []byte(`"full_name":"acme/widgets"`)) || bytes.Contains(scope, []byte(`"full_name":"acme/other"`)) {
		t.Fatalf("unexpected token scope: %s", scope)
	}
	hubCallAs(t, client, lease.Token, "GET", api+"/repos/acme/other", "", 403)
	hubCallAs(t, client, lease.Token, "POST", hubTestAPI+"/pulls", `{"head":"app-patch","base":"main","title":"APP"}`, 201)
	review := hubCallAs(t, client, lease.Token, "POST", hubTestAPI+"/pulls/1/reviews", `{"event":"REQUEST_CHANGES","body":"Adjust patch"}`, 200)
	if !bytes.Contains(review, []byte(`"state":"CHANGES_REQUESTED"`)) || !bytes.Contains(review, []byte(`"login":"legion-review[bot]"`)) {
		t.Fatalf("unexpected review: %s", review)
	}
	graphql := hubCallAs(t, client, lease.Token, "POST", api+"/graphql", `{"query":"{viewer{login}}"}`, 200)
	if !bytes.Contains(graphql, []byte(`"login":"legion-review[bot]"`)) {
		t.Fatalf("unexpected viewer: %s", graphql)
	}
	if !slices.ContainsFunc(h.Requests(), func(req HubRequest) bool {
		return strings.HasSuffix(req.Path, "/reviews") && req.Actor == "legion-review[bot]" && req.TokenKind == "installation" && req.Status == 200
	}) {
		t.Fatal("successful review has no installation identity in the request log")
	}
}
