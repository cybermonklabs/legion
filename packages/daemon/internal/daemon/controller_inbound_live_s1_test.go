//go:build e2e

package daemon

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func init() {
	controllerInboundScenarios["keep-person-contact"] = func(t *testing.T) {
		r := startControllerInboundRig(t, controllerInboundScript, "INBOUNDA", nil)
		r.keepPersonContact()
	}
}

func (r *controllerInboundRig) keepPersonContact() {
	session := r.controllerSession()
	observer := r.observe(r.controller)
	comments := "/api/v2/issues/" + r.rootIssue + "/comments"
	direct := "/api/v2/agents/" + session + "/messages"
	prefix := "inbound-keep-" + randomSuffix(r.t) + "-"
	markers := []string{prefix + "direct", prefix + "mention", prefix + "reply"}
	wrong := prefix + "invalid-mode"

	r.step("reject-invalid-direct-delivery", func() {
		r.person.request(r.t, http.MethodPost, direct,
			map[string]string{"body": wrong, "delivery": "not-a-mode"}, http.StatusBadRequest, nil)
	})
	r.step("person-direct-message", func() {
		r.awaitInboundIdle(r.controller)
		r.person.request(r.t, http.MethodPost, direct,
			map[string]string{"body": markers[0], "delivery": "steer"}, http.StatusCreated, nil)
		observer.await(r.t, controllerInboundTurnWith(markers[0]))
	})
	r.step("person-comment-mention", func() {
		r.awaitInboundIdle(r.controller)
		r.person.request(r.t, http.MethodPost, comments, map[string]any{
			"body": markers[1], "mentions": []map[string]string{{"target": "role:" + string(r.controller)}},
		}, http.StatusCreated, nil)
		observer.await(r.t, controllerInboundTurnWith(markers[1]))
	})
	r.step("person-reply-to-controller-thread", func() {
		var thread struct {
			ID     string `json:"id"`
			Author struct {
				Kind string `json:"kind"`
				ID   string `json:"id"`
			} `json:"author"`
		}
		r.agent(session).request(r.t, http.MethodPost, comments,
			map[string]string{"body": prefix + "thread-root"}, http.StatusCreated, &thread)
		if thread.ID == "" || thread.Author.Kind != "session" || thread.Author.ID != session {
			r.fails("thread-author", "Dispatch thread %q author = %+v, want controller session %s", thread.ID, thread.Author, session)
		}
		r.awaitInboundIdle(r.controller)
		r.person.request(r.t, http.MethodPost, comments,
			map[string]string{"body": markers[2], "reply_to": thread.ID}, http.StatusCreated, nil)
		observer.await(r.t, controllerInboundTurnWith(markers[2]))
	})
	r.step("keep-copies-are-not-repeated", func() {
		var assertion, detail string
		if testwait.Holds(6*time.Second, 100*time.Millisecond, func() bool {
			inputs := observer.snapshot(r.t)
			for _, input := range inputs {
				if strings.Contains(input.Text, wrong) {
					assertion = "invalid-delivery"
					detail = fmt.Sprintf("the rejected request reached %s", session)
					return true
				}
			}
			for _, marker := range markers {
				copies, turns := 0, 0
				for _, input := range inputs {
					if strings.Contains(input.Text, marker) {
						copies++
						if input.StartedTurn {
							turns++
						}
					}
				}
				if copies != 1 || turns != 1 {
					assertion = "one-input"
					detail = fmt.Sprintf("%s received %d copies and %d answered inputs for %q, want 1 of each", session, copies, turns, marker)
					return true
				}
			}
			return false
		}) {
			r.fails(assertion, "%s", detail)
		}
	})
}

func controllerInboundTurnWith(marker string) func(controllerInboundInput) bool {
	return func(input controllerInboundInput) bool {
		return input.StartedTurn && strings.Contains(input.Text, marker)
	}
}
