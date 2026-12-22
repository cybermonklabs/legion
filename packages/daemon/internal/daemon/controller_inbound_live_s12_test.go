//go:build e2e

package daemon

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func init() {
	controllerInboundScenarios["retire-automatic-copies"] = func(t *testing.T) {
		const project = "INBOUNDS12"
		topicPrefix := "notifications.dispatch.issue." + project + "."
		r := startControllerInboundRig(t, controllerInboundScript, project, nil, topicPrefix+"*.comment.created")
		r.checkAutomaticControllerCopies(topicPrefix)
	}
}

func (r *controllerInboundRig) checkAutomaticControllerCopies(topicPrefix string) {
	t := r.t
	controller := r.controllerSession()
	architect := r.inboundRoleSession(r.architect)
	controllerInput := r.observe(r.controller)
	architectInput := r.observe(r.architect)
	prefix := "inbound-s12-" + randomSuffix(t) + "-"
	routed, followed, ambient, credit := prefix+"route", prefix+"ask-answer", prefix+"issue-topic", prefix+"credit"

	db, err := pgxpool.New(t.Context(), r.scratch.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	settled := func(issue, kind, item string) string {
		t.Helper()
		var id int64
		r.await("Dispatch to settle "+kind+" for "+item, paneReady, func() bool {
			err := db.QueryRow(t.Context(), `
				select coalesce(max(id), 0) from events
				where issue_key = $1 and type = $2 and payload->>'id' = $3 and published_at is not null
			`, issue, kind, item).Scan(&id)
			if err != nil {
				t.Fatal(err)
			}
			return id != 0
		})
		return "dispatch-" + strconv.FormatInt(id, 10)
	}

	comment := func(issue, body string) {
		var post struct{ ID string }
		r.person.request(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments",
			map[string]string{"body": body}, http.StatusCreated, &post)
		if post.ID == "" {
			t.Fatal("Dispatch created a probe comment without an ID")
		}
		eventID := settled(issue, "comment.created", post.ID)
		r.await("Dispatch to publish the ordinary comment for "+issue, paneReady, func() bool {
			return slices.ContainsFunc(r.nats.storedOn(topicPrefix+issue+".comment.created"), func(msg storedMessage) bool {
				return rigEventID(msg.data) == eventID
			})
		})
	}
	create := func(client controllerInboundClient, title string, parent string) string {
		var issue struct{ Key string }
		body := map[string]string{"project": r.cfg.Project, "title": title}
		if parent != "" {
			body["parent"] = parent
		}
		client.request(t, http.MethodPost, "/api/v2/issues", body, http.StatusCreated, &issue)
		if issue.Key == "" {
			t.Fatal("Dispatch filed a test issue without a key")
		}
		return issue.Key
	}

	root := "/api/v2/issues/" + r.rootIssue
	r.person.request(t, http.MethodPatch, root, map[string]string{"route": "role:" + string(r.controller)}, http.StatusOK, nil)
	comment(r.rootIssue, routed)
	r.person.request(t, http.MethodPatch, root, map[string]any{"route": nil}, http.StatusOK, nil)

	var ask struct{ ID string }
	r.agent(architect).request(t, http.MethodPost, root+"/asks", map[string]string{
		"question": prefix + "question", "asked_of": controllerInboundPerson,
	}, http.StatusCreated, &ask)
	if ask.ID == "" {
		t.Fatal("Dispatch opened a test ask without an ID")
	}
	askPath := "/api/v1/asks/" + ask.ID
	r.person.request(t, http.MethodPut, askPath+"/followers/"+controller, nil, http.StatusNoContent, nil)
	r.person.request(t, http.MethodPost, askPath+"/answer", map[string]any{
		"text": followed, "expected_edited_at": nil,
	}, http.StatusOK, nil)
	settled(r.rootIssue, "ask.answered", ask.ID)
	architectInput.await(t, func(input controllerInboundInput) bool {
		return strings.Contains(input.Text, followed)
	})

	comment(create(r.person, prefix+"Ordinary follow", ""), ambient)
	credited := create(r.agent(controller), prefix+"Controller credit", r.rootIssue)
	r.await("Dispatch to record the root architect for the credit copy", paneReady, func() bool {
		var roles struct {
			Holders []struct{ Role, Session string }
		}
		r.person.request(t, http.MethodGet, root+"/role-holder-set", nil, http.StatusOK, &roles)
		return slices.ContainsFunc(roles.Holders, func(holder struct{ Role, Session string }) bool {
			return holder.Role == "architect" && holder.Session == architect
		})
	})
	comment(credited, credit)
	architectInput.await(t, func(input controllerInboundInput) bool {
		return strings.Contains(input.Text, credit)
	})

	// This later send proves the observed controller can still receive and answer.
	canary := prefix + "deliberate"
	r.person.request(t, http.MethodPost, "/api/v2/agents/"+controller+"/messages",
		map[string]string{"body": canary, "delivery": "steer"}, http.StatusCreated, nil)
	controllerInput.await(t, controllerInboundTurnWith(canary))
	inputs := controllerInput.snapshot(t)
	stored := r.storedFor(controller)
	for _, marker := range []string{routed, followed, ambient, credit} {
		if slices.ContainsFunc(inputs, func(input controllerInboundInput) bool { return strings.Contains(input.Text, marker) }) ||
			slices.ContainsFunc(stored, func(msg storedMessage) bool { return strings.Contains(string(msg.data), marker) }) {
			t.Errorf("controller %s received automatic copy %q", controller, marker)
		}
	}
}
