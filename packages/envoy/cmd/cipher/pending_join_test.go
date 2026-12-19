// packages/envoy/cmd/cipher/pending_join_test.go
//
// The use form beside a request already pending that holds one of its names. The command rows run
// the built binary against heldBroker, which refuses the first ask REQUEST_PENDING as the broker
// does (requests.Machine.Create), with a box's key dir as the signer: a box keeps no note of its
// requests, so the command finds the request in the refusal alone. Against the real broker, with
// the notes a sign-in keeps, pending_join_linux_test.go.
package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/redact"
)

// heldRequestID is the request heldBroker refuses the first ask over, and heldRefusal the broker's
// sentence for that refusal.
const (
	heldRequestID = "5c2f9a8e-1d3b-4c6a-9e7f-0a1b2c3d4e5f"
	heldRefusal   = "a request for one or more of these secrets is already pending: request " + heldRequestID + " is still pending"
)

// heldBroker answers the first POST /v1/requests 409 REQUEST_PENDING with refusal, and every
// later one with a request of the command's own, req-own, granted at once by grant-own. Its reads
// of heldRequestID answer pending, then each state of states in turn, the last of them again
// for every read after it; a granted read names grant-held. Each grant releases HELD_ME, a value
// that names the grant. It records each call it takes, by method and path.
type heldBroker struct {
	*httptest.Server
	mu    sync.Mutex
	calls []string
}

func newHeldBroker(t *testing.T, refusal string, states ...string) *heldBroker {
	t.Helper()
	b := &heldBroker{}
	asks, reads := 0, 0
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/requests", func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		asks++
		first := asks == 1
		b.mu.Unlock()
		if first {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			writeJSON(w, map[string]string{"code": "REQUEST_PENDING", "error": refusal})
			return
		}
		writeJSON(w, map[string]any{
			"request_id": "req-own", "state": "granted", "grant_id": "grant-own", "record_id": nil, "approver": nil,
			"secrets": []map[string]string{{"name": "HELD_ME", "decision": "automatic"}},
		})
	})
	mux.HandleFunc("GET /v1/requests/"+heldRequestID, func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		reads++
		state := "pending"
		if reads > 1 && len(states) > 0 {
			state = states[min(reads-1, len(states))-1]
		}
		b.mu.Unlock()
		var grantID any
		if state == "granted" {
			grantID = "grant-held"
		}
		writeJSON(w, map[string]any{"state": state, "grant_id": grantID, "record_id": "rec-held", "approver": "ada@example.com"})
	})
	for _, grant := range []string{"grant-own", "grant-held"} {
		mux.HandleFunc("POST /v1/grants/"+grant+"/values", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, map[string]any{"values": map[string]string{"HELD_ME": grant + "-value"}, "expires_at": time.Now().Add(time.Hour)})
		})
	}
	mux.HandleFunc("GET /v1/settings", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, fakeSettings)
	})
	b.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/settings" {
			b.mu.Lock()
			b.calls = append(b.calls, r.Method+" "+r.URL.Path)
			b.mu.Unlock()
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(b.Close)
	return b
}

// took is every call the broker took, settings reads aside, in order.
func (b *heldBroker) took() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.calls)
}

// TestAUseCommandRefusedOverAPendingRequestWaitsForItAndAsksNoMore: an ask the broker refuses
// REQUEST_PENDING over a request whose sentence names it is not asked again while that request
// waits. With --wait 0s the command exits 75 naming the request and the command that reads it. A
// longer wait reads the request, and only once it is decided asks for its own: the command knows
// nothing of what that request asked for, so its grant, which may release other names or another
// target, is never released here, and its denial is not taken as the command's. A refusal whose
// sentence names no request is refused as it came.
func TestAUseCommandRefusedOverAPendingRequestWaitsForItAndAsksNoMore(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	const (
		ask     = "POST /v1/requests"
		read    = "GET /v1/requests/" + heldRequestID
		ownRuns = "POST /v1/grants/grant-own/values"
	)
	for _, row := range []struct {
		name    string
		refusal string
		wait    string
		states  []string
		exit    int
		calls   []string
		says    []string
	}{
		{
			name: "--wait 0s", refusal: heldRefusal, wait: "0s", exit: exitPending,
			calls: []string{ask, read},
			says: []string{
				"request " + heldRequestID + " to ", " holds one or more of these secrets and is waiting for approval",
				"is still waiting for approval; nothing was asked and nothing was run. Check it with: agent-secrets status " + heldRequestID + "\n",
			},
		},
		{
			name: "granted while it waits", refusal: heldRefusal, wait: "1m", states: []string{"granted"}, exit: 0,
			calls: []string{ask, read, read, ask, ownRuns},
			says:  []string{"request " + heldRequestID + " to ", " was granted; asking for these secrets now\n"},
		},
		{
			name: "denied while it waits", refusal: heldRefusal, wait: "1m", states: []string{"denied"}, exit: 0,
			calls: []string{ask, read, read, ask, ownRuns},
			says:  []string{" was denied; asking for these secrets now\n"},
		},
		{
			name:    "a refusal that names no request",
			refusal: "a request for one or more of these secrets is already pending", wait: "1m", exit: 1,
			calls: []string{ask},
			says:  []string{"already pending (REQUEST_PENDING); asked "},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			broker := newHeldBroker(t, row.refusal, row.states...)
			stdout, stderr, exit := runAgentSecrets(t, binary, broker.URL, keyDir, nil,
				"HELD_ME", "--reason", "read the invoices", "--wait", row.wait, "--", "sh", "-c", `test "$HELD_ME" = grant-own-value && echo ran-the-child`)
			ran := strings.Contains(stdout, "ran-the-child")
			if exit != row.exit || ran != (row.exit == 0) {
				t.Fatalf("exit %d, child ran %t; want exit %d, child ran %t: stdout=%q stderr=%q", exit, ran, row.exit, row.exit == 0, stdout, stderr)
			}
			if got := broker.took(); !slices.Equal(got, row.calls) {
				t.Errorf("the broker took %q, want %q: stderr=%q", got, row.calls, stderr)
			}
			for _, want := range row.says {
				if !strings.Contains(stderr, want) {
					t.Errorf("stderr = %q, want it to carry %q", stderr, want)
				}
			}
			if row.exit != 1 && strings.Contains(stderr, "(REQUEST_PENDING)") {
				t.Errorf("stderr = %q: a refusal the command waited out is said as a refusal", stderr)
			}
		})
	}
}

// TestAPendingNoteBlocksAndServesAsTheBrokerJoins pins what a note of a pending request says of
// an ask (pendingNote): a request that asked for names blocks every ask holding one of them, and
// serves only an ask for exactly its names and target, as the broker joins an ask to it; a request
// only an ask was refused over blocks every ask holding all of that ask's names, and serves none;
// a note of the id alone, which an agent-secrets of an earlier release writes, blocks nothing.
func TestAPendingNoteBlocksAndServesAsTheBrokerJoins(t *testing.T) {
	t.Parallel()
	asked := askedNote(noteSource{}, []string{"B", "A"}, nil)
	targeted := askedNote(noteSource{}, []string{"GITHUB_X"}, []string{"example-org"})
	refused := blockedNote(noteSource{}, []string{"C", "A"})
	for _, row := range []struct {
		name             string
		note             pendingNote
		names, locations []string
		blocks, serves   bool
	}{
		{"its names, in another order", asked, []string{"A", "B"}, nil, true, true},
		{"one of its names", asked, []string{"A"}, nil, true, false},
		{"its names and one more", asked, []string{"A", "B", "C"}, nil, true, false},
		{"none of its names", asked, []string{"C"}, nil, false, false},
		{"its names for a target", asked, []string{"A", "B"}, []string{"example-org"}, true, false},
		{"its name and target", targeted, []string{"GITHUB_X"}, []string{"example-org"}, true, true},
		{"its name for another target", targeted, []string{"GITHUB_X"}, []string{"other-org"}, true, false},
		{"its name for no target", targeted, []string{"GITHUB_X"}, nil, true, false},
		{"the refused ask's names", refused, []string{"A", "C"}, nil, true, false},
		{"the refused ask's names and one more", refused, []string{"A", "B", "C"}, nil, true, false},
		{"one of the refused ask's names", refused, []string{"A"}, nil, false, false},
		{"a note of the id alone", pendingNote{}, []string{"A"}, nil, false, false},
	} {
		if got := row.note.blocks(row.names); got != row.blocks {
			t.Errorf("%s: %+v blocks %q = %t, want %t", row.name, row.note, row.names, got, row.blocks)
		}
		if got := row.note.serves(row.names, row.locations); got != row.serves {
			t.Errorf("%s: %+v serves %q %q = %t, want %t", row.name, row.note, row.names, row.locations, got, row.serves)
		}
	}
}

// TestANoteNamesTheEnrollmentAndBrokerItWasAskedAt pins sourceOf, which a command compares with
// each note's source before it reads the note: two enrollments, as a person's new sign-in makes,
// and two broker addresses, as a broker's move to another public URL makes, each give another
// source, and the broker's address is in it only as its SHA-256, never as text.
func TestANoteNamesTheEnrollmentAndBrokerItWasAskedAt(t *testing.T) {
	t.Parallel()
	broker := newClient(cipheraddr.New("https://broker.example"))
	moved := newClient(cipheraddr.New("https://broker-moved.example"))
	first, next := &fileSigner{enrollmentID: "enr-first"}, &fileSigner{enrollmentID: "enr-next"}
	source := sourceOf(broker, first)
	if again := sourceOf(broker, &fileSigner{enrollmentID: "enr-first"}); again != source {
		t.Errorf("one enrollment at one broker gives %+v, then %+v; want one source", source, again)
	}
	if other := sourceOf(broker, next); other == source || other.Broker != source.Broker {
		t.Errorf("another enrollment at the same broker gives %+v beside %+v; want another enrollment and the same broker", other, source)
	}
	if other := sourceOf(moved, first); other == source || other.Enrollment != source.Enrollment {
		t.Errorf("the same enrollment at another broker address gives %+v beside %+v; want the same enrollment and another broker", other, source)
	}
	if source.Enrollment != "enr-first" || len(source.Broker) != 64 || strings.Contains(source.Broker, "broker.example") {
		t.Errorf("source = %+v; want the enrollment and the address's SHA-256 in hex alone", source)
	}
}

// TestTheRequestAPendingRefusalNames pins pendingRequestOf: the id a 409 REQUEST_PENDING's
// sentence names, in the broker's words and with more words after them, and none for another
// refusal or a sentence that names no request of the broker's shape.
func TestTheRequestAPendingRefusalNames(t *testing.T) {
	t.Parallel()
	refusal := func(status int, code, said string) error {
		return newAPIError(status, redact.NewRemoteText(code), redact.NewRemoteText(said), redact.RemoteText{}, false)
	}
	for _, row := range []struct {
		name string
		err  error
		want string
	}{
		{"the broker's sentence", refusal(http.StatusConflict, "REQUEST_PENDING", heldRefusal), heldRequestID},
		{"with more words after it", refusal(http.StatusConflict, "REQUEST_PENDING", heldRefusal+`; it was made by session session-a for "read the invoices"`), heldRequestID},
		{"wrapped", fmt.Errorf("ask: %w", refusal(http.StatusConflict, "REQUEST_PENDING", heldRefusal)), heldRequestID},
		{"no request named", refusal(http.StatusConflict, "REQUEST_PENDING", "a request for one or more of these secrets is already pending"), ""},
		{"not of the broker's shape", refusal(http.StatusConflict, "REQUEST_PENDING", "request req-1 is still pending"), ""},
		{"another code", refusal(http.StatusConflict, "SUCCESSOR_NOT_LATER", heldRefusal), ""},
		{"another status", refusal(http.StatusBadRequest, "REQUEST_PENDING", heldRefusal), ""},
		{"no answer", errors.New(heldRefusal), ""},
	} {
		got, ok := pendingRequestOf(row.err)
		if got != row.want || ok != (row.want != "") {
			t.Errorf("%s: pendingRequestOf = %q, %t; want %q", row.name, got, ok, row.want)
		}
	}
}
