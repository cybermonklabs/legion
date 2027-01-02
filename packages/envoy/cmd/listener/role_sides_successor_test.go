//go:build testhooks

package main

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

func TestASuccessorGetsItsPredecessorsDirectMailAndNoCopyOfARoleOfTheService(t *testing.T) {
	t.Parallel()
	const (
		second = "INFRA.second"
		writer = "ses_sides_writer"
	)
	rig := newSidesRig(t, onListener(sidesSmall), onListener())
	first := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	sender := rig.register(t, writer, "epoch-1", "INFRA")
	for _, role := range []string{sidesRole, second, sidesSmall} {
		rig.takes(t, first, sidesHolder, role)
		requireStatus(t, rig.publish(t, sender, writer, role, "for-"+role), http.StatusOK, "a send to "+role)
	}
	requireStatus(t, rig.claimRole(t, sender, "/v1/messages/send", map[string]any{
		"target_session": sidesHolder, "source_session": writer, "message": "for the predecessor itself",
	}), http.StatusOK, "a direct message")
	links, err := rig.harness.client.JS().StreamInfo("KV_" + bus.RoleSuccessionBucket)
	if err != nil {
		t.Fatal(err)
	}

	rig.serve(t, onListener(sidesSmall), placedAt(onService(), rolelease.Place{Number: rig.lastInLog(t), At: time.Now()}))
	next := rig.register(t, sidesOther, "epoch-1", "INFRA")
	requireStatus(t, rig.claimRole(t, first, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": sidesRole}), http.StatusOK, "the predecessor's claim at the service")
	requireStatus(t, rig.claimRole(t, next, "/v1/roles/set", map[string]any{
		"session_id": sidesOther, "role": sidesRole, "previous_session_id": sidesHolder,
	}), http.StatusOK, "the successor's claim")
	if err := rig.deps.sessions.Delete(testwait.Context(t), sidesHolder); err != nil {
		t.Fatalf("end the predecessor: %v", err)
	}

	mail := func() (copies int) {
		for _, item := range rig.storedFor(t, sidesOther) {
			if strings.Contains(item.PayloadSummary, "for the predecessor itself") {
				copies++
			}
		}
		return copies
	}
	testwait.Until(t, "the hand-over to copy the predecessor's direct mail", func() (string, bool) {
		records, err := rig.harness.client.TakeoverRecords(testwait.Context(t), sidesRole)
		if err != nil {
			t.Fatal(err)
		}
		more, err := runTakeoverPasses(testwait.Context(t), *rig.deps.delivery, records)
		return fmt.Sprintf("%d records %+v, more %t: %v", len(records), records, more, err), mail() > 0
	})
	if copies := mail(); copies != 1 {
		t.Errorf("the successor has %d copies of its predecessor's direct mail, want one", copies)
	}
	for role, want := range map[string]bool{sidesRole: false, second: false, sidesSmall: true} {
		_, err := rig.harness.client.LastStoredMessage(testwait.Context(t), bus.KeptRoleSubject(role))
		if err != nil && !errors.Is(err, natsgo.ErrMsgNotFound) {
			t.Fatal(err)
		}
		if kept := err == nil; kept != want {
			t.Errorf("a copy of the message to %s lies in its kept lane: %t, want %t", role, kept, want)
		}
	}
	for _, item := range rig.storedFor(t, writer) {
		t.Errorf("the sender is told %q", item.PayloadSummary)
	}
	if after, err := rig.harness.client.JS().StreamInfo("KV_" + bus.RoleSuccessionBucket); err != nil || after.State.LastSeq <= links.State.LastSeq {
		t.Errorf("the service wrote no link between the two sessions: %v", err)
	}
	if t.Failed() {
		t.Log(fmt.Sprintf("the role service: %s", rig.serviceLogs), contracts.LegacyAgentSubject(sidesOther))
	}
}

func markGroupsUnwritten(t *testing.T, admin *natsgo.Conn, unwritten bool) {
	t.Helper()
	js, err := admin.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	stored, err := js.StreamInfo("KV_" + bus.RoleGroupsBucket)
	if err != nil {
		t.Fatal(err)
	}
	config := stored.Config
	config.Metadata = maps.Clone(config.Metadata)
	if delete(config.Metadata, topology.RoleGroupKeysMetadataKey); unwritten {
		config.Metadata[topology.RoleGroupKeysMetadataKey] = topology.RoleGroupKeysUnwritten
	}
	if _, err := js.UpdateStream(&config); err != nil {
		t.Fatal(err)
	}
}

func TestWhoReplacedASessionIsJoinedFromTheListenersRecordsAndTheRoleServicesLinks(t *testing.T) {
	t.Parallel()
	const (
		second  = "ses_sides_second"
		unknown = "ses_sides_on_the_new_path_alone"
		branch  = "ses_sides_branch"
		left    = "ses_sides_of_another_principal"
		last    = "ses_sides_last"
		another = "INFRA.another"
		third   = "INFRA.third"
	)
	rig := newLateSidesRig(t, straight, func(admin *natsgo.Conn) { markGroupsUnwritten(t, admin, true) })
	rolestoretest.WriterBack(t, rig.admin, time.Hour)
	first := rig.registerAs(t, sidesHolder, sidesPerson, native.TokenMemberFull, "INFRA")
	for _, sessionID := range []string{second, branch, last} {
		rig.registerAs(t, sessionID, sidesPerson, native.TokenMemberFull, "INFRA")
	}
	replacedAtTheListener := func(role, replaced, successor string) {
		t.Helper()
		writeHandoverRecords(t, rig.harness.client, bus.HandoverSubject(role, replaced, successor))
	}
	replacedAtTheService := func(role, replaced, successor string) {
		t.Helper()
		scope := namedScope(sidesPerson, "INFRA")
		for _, claim := range []struct{ session, previous string }{{replaced, ""}, {successor, replaced}} {
			presence, noPresence := native.EncodePresence(native.Presence{SessionID: claim.session, ClientInstanceID: "epoch-1"})
			key, noKey := native.PresenceKey(claim.session, "epoch-1")
			if err := errors.Join(noPresence, noKey); err != nil {
				t.Fatal(err)
			}
			rolestoretest.Put(t, rig.admin, native.PresenceBucket, key, presence)
			if answer := rig.claimsItself(t, claim.session, role, scope, native.RoleClaimModeHard, claim.previous); answer.Result != native.RoleClaimResultHeld {
				t.Fatalf("%s claims %s: %+v", claim.session, role, answer)
			}
		}
		if !rig.linked(t, successor, replaced) {
			t.Fatalf("the service wrote no link from %s to %s", successor, replaced)
		}
	}
	names := func(when string, want ...string) {
		t.Helper()
		_, answered, err := successorsForDispatch(testwait.Context(t), rig.deps, rig.harness.config.logger, listenerwire.SessionsSuccessorsRequest{RequestID: "request-1", SessionID: sidesHolder})
		if err != nil {
			t.Fatalf("%s: %v\n%s", when, err, rig.serviceLogs)
		}
		got := answered.(listenerwire.SessionsSuccessorsAnswer).Successors
		slices.Sort(want)
		if !slices.Equal(got.Successors, want) || got.Principal == "" || got.ReadPending {
			t.Errorf("%s: %+v, want %v with their principal", when, got, want)
		}
	}
	saysThatItDoesNotKnow := func(when string) {
		t.Helper()
		if _, answered, err := successorsForDispatch(testwait.Context(t), rig.deps, rig.harness.config.logger, listenerwire.SessionsSuccessorsRequest{RequestID: "request-2", SessionID: sidesHolder}); !errors.Is(err, errLinksUnread) {
			t.Errorf("%s the listener answers Dispatch %+v (%v), want that it does not know", when, answered, err)
		}
		requireStatus(t, rig.call(t, http.MethodGet, first, "/v1/sessions/"+sidesHolder+"/successors", ""), http.StatusServiceUnavailable, when)
	}

	replacedAtTheListener(sidesSmall, sidesHolder, second)
	names("before anybody wrote who serves a group, and with no role service", second)

	markGroupsUnwritten(t, rig.admin, false)
	rig.serve(t, onListener(sidesSmall), onService())
	saysThatItDoesNotKnow("while no role service runs")
	rig.startService(t)
	names("once the service runs and has no link", second)

	replacedAtTheService(sidesRole, second, unknown)
	replacedAtTheService(another, second, branch)
	replacedAtTheService(third, branch, left)
	recordKnown(t, rig.deps.known, session.KnownSession{SessionID: left, Principal: sidesAnother})
	replacedAtTheListener("INFRA.fourth", unknown, last)
	names("with a chain that changes sides two times and parts once", second, unknown, branch, last)

	service := rig.deps.sides.service
	edge, err := newRoleService(service.conn, "test-machine", []string{"INFRA"})
	if err != nil {
		t.Fatal(err)
	}
	rig.deps.sides.service = edge
	names("at a listener of some projects alone", second)
	rig.deps.sides.service = service

	const onThePath, heir, grandheir = "ses_sides_began_on_the_new_path", "ses_sides_heir_of_it", "ses_sides_grandheir_of_it"
	replacedAtTheService("INFRA.fifth", onThePath, heir)
	replacedAtTheService("INFRA.sixth", heir, grandheir)
	namesForOneOfTheNewPath := func(when, principal string) {
		t.Helper()
		_, answered, err := successorsForDispatch(testwait.Context(t), rig.deps, rig.harness.config.logger, listenerwire.SessionsSuccessorsRequest{RequestID: "request-3", SessionID: onThePath})
		if err != nil {
			t.Fatalf("%s: %v\n%s", when, err, rig.serviceLogs)
		}
		if got := answered.(listenerwire.SessionsSuccessorsAnswer).Successors; !slices.Equal(got.Successors, []string{grandheir, heir}) || got.Principal != principal {
			t.Errorf("%s: %+v, want %s and %s for %q", when, got, grandheir, heir, principal)
		}
	}
	namesForOneOfTheNewPath("for a session that the listener has neither a record nor a list of", "")
	rights, verified := listRights(t, oauthwire.Introspection{Person: sidesPerson, ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{"INFRA"}})
	newListLane(t, rig.url, rig.harness.client.JS()).stores(t, onThePath, ownList(rights))
	namesForOneOfTheNewPath("for a session that has a list and never registered with a listener", verified)

	rig.stopService(t)
	saysThatItDoesNotKnow("while the role service does not answer")
	rig.startService(t)
	names("once it answers again", second, unknown, branch, last)
	rig.loseKeys()
	saysThatItDoesNotKnow("while the listener cannot read who serves a group")
}
