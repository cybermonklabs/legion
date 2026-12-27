package daemon

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// handoverFacts are the members 20261227215723_issues_handover_facts added to Dispatch's issue
// reads and listings, and that no Dispatch before it serves.
var handoverFacts = []string{"status_seq", "legion_label_seq", "legion_label_by"}

// factsWithheld counts what an older Dispatch's API in front of the scratch Dispatch passed on.
type factsWithheld struct {
	answers, members atomic.Int64
}

// withholdHandoverFacts points the rig's daemon at an older Dispatch's API: each answer of the
// scratch Dispatch as it writes it, less the handover facts wherever they stand. The person's own
// calls in the test go to the scratch Dispatch itself. Against a Dispatch build from before the
// facts there is nothing to withhold, and the answers pass as they are.
func withholdHandoverFacts(t *testing.T, r *personHandoverRig) *factsWithheld {
	t.Helper()
	target, err := url.Parse(r.baseURL)
	if err != nil {
		t.Fatalf("parse the scratch Dispatch's address %q: %v", r.baseURL, err)
	}
	withheld := &factsWithheld{}
	proxy := httputil.NewSingleHostReverseProxy(target)
	direct := proxy.Director
	proxy.Director = func(request *http.Request) {
		direct(request)
		request.Header.Del("Accept-Encoding")
	}
	proxy.ModifyResponse = func(response *http.Response) error {
		withheld.answers.Add(1)
		if !strings.HasPrefix(response.Header.Get("Content-Type"), "application/json") {
			return nil
		}
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil {
			return err
		}
		answer := body
		decoder := json.NewDecoder(bytes.NewReader(body))
		decoder.UseNumber()
		var value any
		if decoder.Decode(&value) == nil && len(bytes.TrimSpace(body[decoder.InputOffset():])) == 0 {
			if members := withholdFacts(value); members > 0 {
				withheld.members.Add(members)
				if answer, err = json.Marshal(value); err != nil {
					return err
				}
			}
		}
		response.Body = io.NopCloser(bytes.NewReader(answer))
		response.ContentLength = int64(len(answer))
		response.Header.Set("Content-Length", strconv.Itoa(len(answer)))
		return nil
	}
	server := httptest.NewServer(proxy)
	t.Cleanup(server.Close)
	// The daemon's broker token proves each call for the origin it calls, the proxy's, which
	// Dispatch accepts only once DISPATCH_PROOF_ORIGINS names it.
	r.scratch.acceptProofsAt(server.URL)
	r.cfg.DispatchURL = server.URL
	return withheld
}

func withholdFacts(value any) int64 {
	var members int64
	switch value := value.(type) {
	case map[string]any:
		for _, name := range handoverFacts {
			if _, ok := value[name]; ok {
				delete(value, name)
				members++
			}
		}
		for _, member := range value {
			members += withholdFacts(member)
		}
	case []any:
		for _, element := range value {
			members += withholdFacts(element)
		}
	}
	return members
}

// A daemon of this release against a Dispatch that serves no handover facts (a release before
// them, or one rolled back to it) takes no person's authority from what it cannot read: a person's
// label on a root in triage, set at its creation or after it, is told to the controller, and the
// daemon writes no todo.
func TestADaemonAgainstADispatchThatServesNoHandoverFactsWritesNoTodoForAPersonsLabel(t *testing.T) {
	t.Parallel()
	r := newPersonHandoverRig(t, 1)
	withheld := withholdHandoverFacts(t, r)
	r.boot()

	createdLabelled := r.create(asPerson, "Rollout filed and handed over at once", map[string]any{"labels": []string{"legion"}})
	labelledLater := r.create(asPerson, "Rollout handed over by hand", nil)
	r.addLabel(labelledLater.Key, asPerson, "legion")
	for _, key := range []string{createdLabelled.Key, labelledLater.Key} {
		testwait.Eventually(t, "the daemon to tell the controller of "+key, func() bool {
			return r.triageNotices(key) >= 1
		})
		if notices := r.triageNotices(key); notices != 1 {
			t.Fatalf("the daemon queued %d triage notices on %s, which a person labelled in triage, against a Dispatch that serves no handover facts; want one", notices, key)
		}
		r.notQueued(key, "triage", 0)
		if todos := r.daemonTodos(key); len(todos) != 0 {
			t.Fatalf("the daemon wrote todo on %s at %v against a Dispatch that serves no handover facts; want none", key, todos)
		}
	}
	if withheld.answers.Load() == 0 {
		t.Fatal("the daemon read nothing through the older Dispatch's API; the test proves nothing about it")
	}
	t.Logf("through %d answers of the older Dispatch's API, %d handover fact members were withheld; the daemon told the controller of %s and %s and wrote no todo",
		withheld.answers.Load(), withheld.members.Load(), createdLabelled.Key, labelledLater.Key)
}
