package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestShortCardDoesNotReplayRevokedCitations(t *testing.T) {
	t.Parallel()
	f := seedProjectAccess(t, true)
	setVaultVisibility(t, f, model.ProjectPublic)
	key := strings.TrimPrefix(f.items["VAULT"][0], "issue ")
	publicKey := strings.TrimPrefix(f.items["OPEN"][0], "issue ")
	ctx := t.Context()
	put := func(key, marker string) string {
		t.Helper()
		asked, err := f.served.recordGoingRequest(ctx, model.Actor{Kind: "user", ID: "bob"}, "", "Where is it?")
		if err != nil {
			t.Fatal(err)
		}
		for _, event := range []going.Event{going.Text(marker), going.Item(going.Hit{Kind: "issue", ID: key, Title: marker, Href: "/issues/" + key})} {
			if _, err := appendGoingEvent(ctx, f.database.Pool, asked.ID, event); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := endGoingRun(ctx, f.database.Pool, asked.ID, going.End(3, 1)); err != nil {
			t.Fatal(err)
		}
		return asked.ID
	}
	private := put(key, "vault answer marker")
	public := put(publicKey, "public answer marker")
	read := func(id string) string {
		t.Helper()
		return wantStatus(t, "read a completed card", dispatchRequest(t, f.handler, http.MethodGet,
			"/api/v2/going-requests/"+id+"/stream", nil, "bob"), http.StatusOK).Body.String()
	}
	wantStatus(t, "source before revocation", dispatchRequest(t, f.handler, http.MethodGet, "/api/v1/issues/"+key, nil, "bob"), http.StatusOK)
	if body := read(private); !strings.Contains(body, key) || !strings.Contains(body, "vault answer marker") {
		t.Fatalf("original public card did not contain its citation: %s", body)
	}
	setVaultVisibility(t, f, model.ProjectPrivate)
	wantStatus(t, "source after revocation", dispatchRequest(t, f.handler, http.MethodGet, "/api/v1/issues/"+key, nil, "bob"), http.StatusNotFound)
	if body := read(private); strings.Contains(body, key) || strings.Contains(body, "vault answer marker") || !strings.Contains(body, "ANSWER_WITHDRAWN") {
		t.Fatalf("card replay did not withdraw its newly private citation and answer: %s", body)
	}
	if body := read(public); !strings.Contains(body, publicKey) || !strings.Contains(body, "public answer marker") {
		t.Fatalf("unrelated public card was also withdrawn: %s", body)
	}
}
