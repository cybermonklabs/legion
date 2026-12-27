//go:build twobuild

package main

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/listenertest"
	envoystore "github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	copiesSecondMachine = "form-copies-second"
	copiesEdgeMachine   = "form-copies-edge"
)

func TestFormCopiesThroughASecondListener(t *testing.T) {
	runCopiesRows(t, []copiesRow{
		{name: "FC10/the listener stops between the list and the claim", run: func(c *copiesCase) {
			claimIsCut(c, func(second *listenertest.Listener, proxy *testnats.Proxy, claim func() <-chan struct{}, s, s0 *copiesSession, role string) {
				written := proxy.Withhold("$KV."+bus.RoleClaimBucket+"."+envoystore.RoleClaimKeyOf(role), "")
				answered := claim()
				testwait.Receive(c.t, "the listener to write the claim", written.Held())
				testwait.Until(c.t, "the list of the sessions that S replaced to name S0", func() ([]string, bool) {
					replaced := c.successors(s).Replaced
					return replaced, slices.Contains(replaced, s0.id)
				})
				second.Signal(c.t, syscall.SIGKILL)
				second.WaitExit(c.t, "SIGKILL")
				testwait.Receive(c.t, "the claim's request to end with its listener", answered)
			})
		}},
		{name: "FC10/the store of the list is refused once", run: func(c *copiesCase) {
			claimIsCut(c, func(_ *listenertest.Listener, proxy *testnats.Proxy, claim func() <-chan struct{}, _, _ *copiesSession, _ string) {
				lists := c.holdCopiesOf(c.t, proxy, "", `"replaced"`)
				answered := claim()
				list := lists.next()
				lists.rule.Release()
				lists.answer(list, copyRefusal)
				testwait.Receive(c.t, "the listener to answer the claim", answered)
			})
		}},
		{name: "FC27d", hosts: onTheOlderHost, run: func(c *copiesCase) {
			proxy := testnats.StartProxy(c.t, c.natsURL)
			second := c.startListener(c.t, proxy.URL(), copiesSecondMachine)
			s := c.unstarted("S")
			s.listener = second
			s.start()
			c.claims(s)
			btw := c.sending(s.target(), "btw", 1, sendLost)
			acks := proxy.Withhold("", "+ACK")
			post := c.comment("btw", s.target())
			s.sees("btw@S#1")
			testwait.Receive(c.t, "the listener to acknowledge the card", acks.Held())
			second.Signal(c.t, syscall.SIGKILL)
			second.WaitExit(c.t, "SIGKILL")
			c.endsUnanswered(btw, post, 1)
			s.listener = c.listener
			s.startsAgain()
			s.expect("btw comes again, and its copy")
			s.requireHandedAgain()
		}},
		{name: "FC28b", hosts: onTheOlderHost, run: func(c *copiesCase) {
			s := c.claimant("S")
			steer := c.sending(s.target(), "steer", 1, sendHeld)
			post := c.comment("steer", s.target())
			c.endsUnanswered(steer, post, 1)
			s.expect("the claimant's copy", "copy created [steer@S#1]")
			c.registersAtAnEdge(s)
			steer.landHeld(c.t)
			s.expect("the steer through an edge listener")
		}},
	})
}

type claimCut func(second *listenertest.Listener, proxy *testnats.Proxy, claim func() <-chan struct{}, s, s0 *copiesSession, role string)

func claimIsCut(c *copiesCase, cut claimCut) {
	c.t.Helper()
	s0 := c.claimant("S0")
	s0.stop()
	steer := c.sending(s0.target(), "steer", 1, sendLost)
	post := c.comment("steer", s0.target())
	c.endsUnanswered(steer, post, 1)
	s, role := c.session("S"), c.issueRole("X")
	proxy := testnats.StartProxy(c.t, c.natsURL)
	second := c.startListener(c.t, proxy.URL(), copiesSecondMachine)
	cut(second, proxy, func() <-chan struct{} { return c.claimsWithoutAnAnswer(second, roleClaim(s, role, s0)) }, s, s0, role)
	if holder := c.holderOf(role); holder == s.id {
		if successors := c.successors(s0).Successors; !slices.Contains(successors, s.id) {
			c.t.Errorf("the claim of S is written while the successor lookup of S0 names %q, want S among them", successors)
		}
	}
	s.takesFrom(role, s0)
	s.expectOn("S claims again", []string{"steer@S0#1", "copy created [steer@S0#1]"}, []string{"steer@S0#1"})
}

func (c *copiesCase) claimsWithoutAnAnswer(listener *listenertest.Listener, claim map[string]any) <-chan struct{} {
	c.t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(c.t), http.MethodPost, listener.URL+"/v1/roles/set", strings.NewReader(jsonBody(c.t, claim)))
	if err != nil {
		c.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+c.bearer)
	answered := make(chan struct{})
	go func() {
		defer close(answered)
		if response, err := dispatchTestClient.Do(request); err == nil {
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
		}
	}()
	c.t.Cleanup(func() { <-answered })
	return answered
}

func (c *copiesCase) holderOf(role string) string {
	c.t.Helper()
	status, answer := c.atListener(c.t, c.listener, http.MethodGet, "/v1/roles/"+role, map[string]any{})
	if status == http.StatusNotFound {
		return ""
	}
	var held listenerwire.RoleHolder
	if err := json.Unmarshal(answer, &held); err != nil || status != http.StatusOK {
		c.t.Fatalf("the holder of %s: %d %s", c.names["role:"+role], status, answer)
	}
	return held.Holder
}

func (c *copiesCase) successors(s *copiesSession) listenerwire.SessionSuccessors {
	c.t.Helper()
	status, answer := c.atListener(c.t, c.listener, http.MethodGet, "/v1/sessions/"+s.id+"/successors", map[string]any{})
	var read listenerwire.SessionSuccessors
	if err := json.Unmarshal(answer, &read); err != nil || status != http.StatusOK {
		c.t.Fatalf("the successors of %s: %d %s, want 200", s.label, status, answer)
	}
	return read
}

func (s *copiesSession) requireHandedAgain() {
	s.c.t.Helper()
	handed := map[uint64]int{}
	for _, event := range s.c.olderHostRuns(map[string]any{"op": "read", "session": s.id, "from": 0}) {
		if event.Kind == "handed" {
			handed[event.Seq]++
		}
	}
	for _, times := range handed {
		if times > 1 {
			return
		}
	}
	s.c.t.Errorf("%s's program was handed each frame once, want the unacknowledged one again: %v", s.label, handed)
}

func (c *copiesCase) registersAtAnEdge(s *copiesSession) {
	c.t.Helper()
	broker, caller := ciphertokentest.NewStubBroker(c.t), ciphertokentest.NewCaller(c.t)
	broker.Repositories(c.project)
	edge := listenertest.Start(c.t, listenertest.Options{
		Binary: c.binary, NATSURL: c.natsURL, MachineID: copiesEdgeMachine, PublicURL: true,
		Env: []string{
			"ENVOY_EDGE_PROJECTS=" + c.project,
			"ENVOY_AGENT_SECRETS_URL=" + broker.Server.URL,
			"ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + writeFile(c.t, "edge-at-broker", "edge-account-token"),
			"ENVOY_DISPATCH_URL=" + c.reports.server.URL,
			"ENVOY_DISPATCH_ACCOUNT_TOKEN_FILE=" + writeFile(c.t, "edge-at-dispatch", c.identity(c.t, copiesListenerSubject, copiesAtDispatch)),
		},
	})
	awaitCopiesListener(c.t, edge)
	token := "access-token-of-" + s.id
	broker.Says(token, ciphertoken.Introspection{
		Active: true, Session: s.id, Person: "reader@example.com", ProjectScope: ciphertoken.ProjectScopePerson,
		ValidFor: new(int64(60)), ClientID: ciphertoken.ExchangeClientID, Thumbprint: caller.JKT(), Projects: []string{c.project},
	})
	s.starts++
	url := edge.URL + "/v1/interests/subscribe"
	signed := caller.Signed(c.t, http.MethodPost, url, token)
	request, err := http.NewRequestWithContext(testwait.Context(c.t), http.MethodPost, url, strings.NewReader(jsonBody(c.t, s.registration())))
	if err != nil {
		c.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", signed.Header.Get("Authorization"))
	request.Header.Set("DPoP", signed.Header.Get("DPoP"))
	response, err := dispatchTestClient.Do(request)
	if err != nil {
		c.t.Fatalf("register %s at the edge listener: %v", s.label, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		c.t.Fatalf("the registration of %s at the edge listener answered %d %s (%v), want 200:\n%s",
			s.label, response.StatusCode, answer, err, edge.Output.String())
	}
	testwait.Until(c.t, "the listeners to name the edge as "+s.label+"'s", func() (string, bool) {
		status, body := c.atListener(c.t, c.listener, http.MethodGet, "/v1/sessions", map[string]any{})
		var listed []listenerwire.SessionInfo
		if status != http.StatusOK || json.Unmarshal(body, &listed) != nil {
			return string(body), false
		}
		at := slices.IndexFunc(listed, func(one listenerwire.SessionInfo) bool { return one.SessionID == s.id })
		return string(body), at >= 0 && listed[at].MachineID == copiesEdgeMachine
	})
}
