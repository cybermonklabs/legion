package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/goingtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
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

func TestShortCardWithholdsFirstTextWhenItsPromptSourceBecomesPrivate(t *testing.T) {
	t.Parallel()
	const marker = "The vault migration is scheduled for Tuesday."
	held := make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	answerer, provider := newGoingModelAnswerer(t, goingtest.Reply{
		// The source can influence prose without ever producing an item frame.
		Final: &goingtest.Final{Answer: marker},
		Chunk: 1, HoldAfter: 1, Hold: held,
	})
	f := seedProjectAccessWithAnswerer(t, true, answerer)
	defer release()
	setVaultVisibility(t, f, model.ProjectPublic)
	key := strings.TrimPrefix(f.items["VAULT"][0], "issue ")
	wantStatus(t, "source before revocation", dispatchRequest(t, f.handler, http.MethodGet, "/api/v1/issues/"+key, nil, "bob"), http.StatusOK)
	run := startWindowCard(t, f.handler, "bob", "What is the schedule on "+key+"?")
	testwait.Eventually(t, "the provider to receive the complete prompt", func() bool { return provider.Calls() == 1 })
	var prompt string
	for _, message := range provider.Requests()[0].Messages {
		if message.Role == "user" {
			prompt = message.Content
		}
	}
	if !strings.Contains(prompt, "\nid: "+key+"\ntitle: ") {
		t.Fatal("the provider prompt did not contain the issue whose access changes")
	}
	setVaultVisibility(t, f, model.ProjectPrivate)
	wantStatus(t, "source after revocation", dispatchRequest(t, f.handler, http.MethodGet, "/api/v1/issues/"+key, nil, "bob"), http.StatusNotFound)
	frames, _, err := f.served.readGoingStream(t.Context(), run.ID, 0)
	if err != nil || len(frames) != 0 {
		t.Fatalf("before releasing the provider: %d persisted frames, error %v", len(frames), err)
	}
	host := httptest.NewServer(f.handler)
	defer host.Close()
	stream := openLiveGoingStream(t, host, run.ID, "bob")
	release()
	got := stream.rest(t)
	if len(got) != 1 || got[0].name != "error" || !strings.Contains(got[0].data, "ANSWER_WITHDRAWN") {
		t.Fatalf("live card disclosed frames after prompt source revocation: %v", goingFrameNames(got))
	}
}
