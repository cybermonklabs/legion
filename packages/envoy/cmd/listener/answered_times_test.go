package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type answeredTimes struct {
	SessionID string `json:"session_id"`
	Holder    string `json:"holder"`
	Error     string `json:"error"`
	LastSeen  *int64 `json:"last_seen"`
	UpdatedAt *int64 `json:"updated_at"`
}

func answeredTime(at *int64) string {
	if at == nil {
		return "no key"
	}
	return strconv.FormatInt(*at, 10)
}

// withoutItsOwnTimes drops the times a publish answer stamps on itself (issued_at, kept_until): they
// can fall in the millisecond of the stop's record without telling that record's time.
func withoutItsOwnTimes(t *testing.T, body []byte) string {
	t.Helper()
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil {
		return string(body)
	}
	delete(fields, "issued_at")
	delete(fields, "kept_until")
	out, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode the answer without its own times: %v", err)
	}
	return string(out)
}

func readAnsweredTimes(t *testing.T, answer *httptest.ResponseRecorder, target string) answeredTimes {
	t.Helper()
	rows := make([]answeredTimes, 1)
	var into any = &rows[0]
	if bytes.HasPrefix(answer.Body.Bytes(), []byte("[")) {
		into = &rows
	}
	if err := json.Unmarshal(answer.Body.Bytes(), into); err != nil {
		t.Fatalf("decode %s: %v", answer.Body.String(), err)
	}
	named := slices.IndexFunc(rows, func(row answeredTimes) bool { return row.SessionID == target || row.Holder == target })
	if named < 0 {
		t.Fatalf("the answer names no %s, so its times are not under test: %s", target, answer.Body.String())
	}
	return rows[named]
}

func storedInterestRow(t *testing.T, rig *privateRig, target string) store.Interest {
	t.Helper()
	row, err := rig.deps.registry.Get(testwait.Context(t), target)
	if err != nil {
		t.Fatalf("read the interest row of %s: %v", target, err)
	}
	return row
}

func TestInterestAndRoleAnswersShowAStoppedPrivateRegistrationsTimesOnlyToACallerNamingItsProject(t *testing.T) {
	t.Parallel()
	const target, role = "ses_snapshot_interest_and_role", "lead-reviewer"
	publish := func(fields string) string {
		return fmt.Sprintf(`{"topic":%q,"message":"for the reviewer","source":"agent","source_session":%q%s}`, contracts.RoleTopicPrefix+role, privIntruder, fields)
	}
	for _, view := range []struct {
		name, method, path, body string
		status                   int
		row                      bool
	}{
		{name: "interest_list", method: http.MethodGet, path: "/v1/interests/", status: http.StatusOK, row: true},
		{name: "interest_row", method: http.MethodGet, path: "/v1/interests/" + target, status: http.StatusOK, row: true},
		{name: "role_lookup", method: http.MethodGet, path: "/v1/roles/" + role, status: http.StatusNotFound},
		{name: "role_publish_refused", method: http.MethodPost, path: publishRoute, body: publish(`,"keep":false`), status: http.StatusNotFound},
		{name: "role_publish_kept", method: http.MethodPost, path: publishRoute, body: publish(""), status: http.StatusAccepted},
	} {
		for _, reader := range []struct {
			name          string
			projects      []string
			unread, shown bool
		}{
			{name: "token_without_PRIV", projects: []string{"INFRA"}},
			{name: "control_token_names_PRIV", projects: []string{"INFRA", "PRIV"}, shown: true},
			{name: "token_names_PUB_while_the_private_list_is_unread", projects: []string{"PUB"}, unread: true},
		} {
			for _, replaced := range []bool{false, true} {
				record := "stops_record_current"
				if replaced {
					record = "public_record_replaced_it"
				}
				t.Run(view.name+"/"+reader.name+"/"+record, func(t *testing.T) {
					t.Parallel()
					rig, blind, _ := newPrivateOutageRig(t)
					token := rig.personToken(privIntruder, reader.projects...)
					requireStatus(t, rig.subscribe(t, token, privIntruder), http.StatusOK, "the reader's registration")
					rig.makePrivate(t, "PRIV")
					privToken := rig.namedToken(target, "PRIV")
					requireStatus(t, rig.subscribe(t, privToken, target), http.StatusOK, "the first registration of "+target+" under PRIV")
					requireStatus(t, rig.claimAs(t, privToken, target, role), http.StatusOK, "the claim of "+role+" by "+target)
					rig.harness.sessionClock.Advance(time.Minute)
					stopped := stopUnderPRIV(t, rig, target)
					written := storedInterestRow(t, rig, target).UpdatedAt
					// The known-session record is the one source of last_seen, judged by that record's
					// projects. While the stop's record under PRIV is current, only a caller naming PRIV
					// is told its time; once a public record replaced it, every caller is answered the
					// public record's time and none the private stop's. The interest row's time stays the
					// private registration's, shown only under PRIV.
					wantSeen := stopped.LastSeen
					if replaced {
						public := publicSnapshot(target, rig.harness.sessionClock.Now().Add(-10*time.Minute).UnixMilli())
						putSnapshotRecord(t, rig, public)
						if stopped.LastSeen == public.LastSeen {
							t.Fatalf("UNKNOWN: the stop's record and the public record both name last_seen %d, so no answer tells them apart", public.LastSeen)
						}
						wantSeen = public.LastSeen
					}
					if written == 0 || stopped.LastSeen == 0 {
						t.Fatalf("the interest row is dated %d and the stop's record %d, want both dated", written, stopped.LastSeen)
					}
					if reader.unread {
						blind()
					}
					answer := rig.call(t, view.method, token, view.path, view.body)
					if !reader.shown && !replaced {
						if strings.Contains(withoutItsOwnTimes(t, answer.Body.Bytes()), fmt.Sprint(stopped.LastSeen)) {
							t.Errorf("%s %s answered the time %d that the stop under PRIV left on the known record to a caller without PRIV: %s", view.method, view.path, stopped.LastSeen, answer.Body.String())
						}
						return
					}
					requireStatus(t, answer, view.status, view.method+" "+view.path)
					got := readAnsweredTimes(t, answer, target)
					var wantUpdated *int64
					if view.row {
						wantUpdated = new(int64(0))
						if reader.shown {
							wantUpdated = &written
						}
					}
					if seen, updated := answeredTime(got.LastSeen), answeredTime(got.UpdatedAt); seen != answeredTime(&wantSeen) || updated != answeredTime(wantUpdated) {
						t.Errorf("%s %s answered last_seen %s and updated_at %s; want %d and %s (the last_seen the stop under PRIV left on the known record: %d, the time of the interest row it wrote: %d): %s",
							view.method, view.path, seen, updated, wantSeen, answeredTime(wantUpdated), stopped.LastSeen, written, answer.Body.String())
					}
					if wantText := fmt.Sprintf("(last seen %d)", wantSeen); view.status == http.StatusNotFound && !strings.Contains(got.Error, wantText) {
						t.Errorf("%s %s answered the error %q; want it to say %q", view.method, view.path, got.Error, wantText)
					}
				})
			}
		}
	}
}

func TestTheAnswerToARoleClaimShowsTheRowsTimeOnlyToACallerFromWhomNothingCanBeHidden(t *testing.T) {
	t.Parallel()
	const target, role = "ses_snapshot_claimed_for", "lead-reviewer"
	for _, route := range []string{"/v1/roles/set", "/v1/roles/set-if-holder"} {
		for _, caller := range []struct {
			name, ownProject string
			shown            bool
		}{
			{name: "the shared bearer"},
			{name: "an identity token"},
			{name: "open loopback"},
			{name: "the session's own token without PRIV", ownProject: "PUB"},
			{name: "control: the session's own token names PRIV", ownProject: "PRIV", shown: true},
		} {
			t.Run(strings.TrimPrefix(route, "/v1/roles/")+"/"+caller.name, func(t *testing.T) {
				t.Parallel()
				rig := newPrivateRig(t)
				ask := rig.services(t)[caller.name]
				rig.makePrivate(t, "PRIV")
				privToken, pubToken := oneRegistrations["PRIV"].token(rig, target), oneRegistrations["PUB"].token(rig, target)
				requireStatus(t, rig.subscribe(t, privToken, target), http.StatusOK, "the registration of "+target+" under PRIV")
				requireStatus(t, rig.claimAs(t, privToken, target, role), http.StatusOK, "the claim of "+role+" by "+target)
				rig.harness.sessionClock.Advance(20 * time.Second)
				requireStatus(t, rig.subscribe(t, pubToken, target), http.StatusOK, "the registration of "+target+" under PUB")
				entry, err := rig.deps.sessions.Get(target)
				written := storedInterestRow(t, rig, target).UpdatedAt
				if err != nil || written == 0 || written == entry.UpdatedAt {
					t.Fatalf("UNKNOWN: the row is dated %d and the registration under PUB %d (%v), want the row dated by the registration under PRIV", written, entry.UpdatedAt, err)
				}
				if caller.ownProject != "" {
					token := map[string]string{"PRIV": privToken, "PUB": pubToken}[caller.ownProject]
					ask = func(method, path, body string) *httptest.ResponseRecorder {
						return rig.call(t, method, token, path, body)
					}
				}
				answer := ask(http.MethodPost, route, fmt.Sprintf(`{"session_id":%q,"role":%q,"client_instance_id":"epoch-1"}`, target, role))
				requireStatus(t, answer, http.StatusOK, "the claim of "+role+" again")
				want := int64(0)
				if caller.shown {
					want = storedInterestRow(t, rig, target).UpdatedAt
				}
				if got := answeredTime(readAnsweredTimes(t, answer, target).UpdatedAt); got != answeredTime(&want) {
					t.Errorf("POST %s answered updated_at %s, want %d (the registration under PRIV dated the row %d): %s", route, got, want, written, answer.Body.String())
				}
			})
		}
	}
}

func TestAKeptPublishJudgesItsHoldersTimeByTheRegistrationItResolved(t *testing.T) {
	t.Parallel()
	const target, role = "ses_snapshot_holder_returns", "lead-reviewer"
	for _, namesPRIV := range []bool{false, true} {
		sender := "token_without_PRIV"
		if namesPRIV {
			sender = "token_names_PRIV"
		}
		t.Run(sender, func(t *testing.T) {
			t.Parallel()
			rig, token := newSnapshotRig(t, namesPRIV)
			privToken, pubToken := oneRegistrations["PRIV"].token(rig, target), oneRegistrations["PUB"].token(rig, target)
			requireStatus(t, rig.subscribe(t, privToken, target), http.StatusOK, "the first registration of "+target+" under PRIV")
			requireStatus(t, rig.claimAs(t, privToken, target, role), http.StatusOK, "the claim of "+role+" by "+target)
			stopped := stopUnderPRIVWith(t, rig, privToken, target)

			keptThenAnswered, goOn := make(chan *httptest.ResponseRecorder, 2), make(chan struct{})
			keeping, release := sync.OnceFunc(func() { keptThenAnswered <- nil }), sync.OnceFunc(func() { close(goOn) })
			t.Cleanup(release)
			keep := rig.deps.delivery.keepPublish
			rig.deps.delivery.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, kept bus.Keep) (bus.StoredAck, error) {
				keeping()
				<-goOn
				return keep(ctx, subject, item, msgID, kept)
			}
			go func() {
				keptThenAnswered <- rig.call(t, http.MethodPost, token, publishRoute, fmt.Sprintf(`{"topic":%q,"message":"for the reviewer","source":"agent","source_session":%q}`, contracts.RoleTopicPrefix+role, privIntruder))
			}()
			if early := testwait.Receive(t, "the publish to keep its message, or to be answered", keptThenAnswered); early != nil {
				t.Fatalf("the publish was answered %d before it kept its message: %s", early.Code, early.Body)
			}

			rig.harness.sessionClock.Advance(time.Second)
			requireStatus(t, rig.subscribe(t, pubToken, target), http.StatusOK, "the return of "+target+" under PUB")
			returned, err := rig.deps.sessions.Get(target)
			if err != nil || returned.UpdatedAt <= stopped.LastSeen {
				t.Fatalf("%s returned as %+v (%v), want a registration later than %d", target, returned, err, stopped.LastSeen)
			}
			requireStatus(t, rig.call(t, http.MethodDelete, pubToken, "/v1/sessions/"+target, ""), http.StatusOK, "the stop of "+target+" under PUB")
			testwait.Eventually(t, "the known-session record to hold the stop under PUB and the registry to answer its last_seen", func() bool {
				record, found := rig.deps.known.Get(target)
				return found && slices.Equal(record.ScopeProjects(), []string{"PUB"}) && record.LastSeen != stopped.LastSeen &&
					rig.deps.sessions.LastSeenEntry(t.Context(), rig.deps.known, target).UpdatedAt == record.LastSeen
			})
			release()

			answer := testwait.Receive(t, "the publish's answer", keptThenAnswered)
			requireStatus(t, answer, http.StatusAccepted, "the kept publish")
			var want *int64
			if namesPRIV {
				want = &stopped.LastSeen
			}
			if got := answeredTime(readAnsweredTimes(t, answer, target).LastSeen); got != answeredTime(want) {
				t.Errorf("the kept publish answered last_seen %s, want %s (the publish resolved the registration under PRIV of %d, and the holder registered under PUB at %d since): %s",
					got, answeredTime(want), stopped.LastSeen, returned.UpdatedAt, answer.Body.String())
			}
		})
	}
}

// A clean stop's time is the last_seen of the known-session record it left; once the public record
// below replaced that record, no caller is told the stop's time, a caller naming PRIV too
// (TestInterestAndRoleAnswersShowAStoppedPrivateRegistrationsTimesOnlyToACallerNamingItsProject
// shows it to that caller while the stop's record is current).
func TestInterestAndRoleAnswersCarryAPrivateRegistrationsTimesNowhereForACallerWhoMayNotSeeThem(t *testing.T) {
	t.Parallel()
	const target, role = "ses_snapshot_times_nowhere", "lead-reviewer"
	for _, row := range []struct {
		state    string
		names    []string
		hidden   bool
		inRow    string
		inAnswer string
	}{
		{state: "two_private_projects", names: []string{"PUB"}},
		{state: "two_private_projects", names: []string{"PUB", "PRIW"}},
		{state: "two_private_projects", names: []string{"PUB", "PRIV"}},
		{state: "two_private_projects", names: []string{"PUB", "PRIV", "PRIW"}, inRow: "updated_at"},
		{state: "the_private_list_is_unread", names: []string{"PUB"}},
		{state: "the_private_list_is_unread", names: []string{"PUB", "PRIV"}},
		{state: "ran_out_without_a_stop", names: []string{"PUB"}, hidden: true},
		{state: "ran_out_without_a_stop", names: []string{"PUB", "PRIV"}, inRow: "last_seen updated_at", inAnswer: "last_seen"},
	} {
		t.Run(row.state+"/names_"+strings.Join(row.names, "_"), func(t *testing.T) {
			t.Parallel()
			rig, blind, _ := newPrivateOutageRig(t)
			reader, priv := rig.personToken(privIntruder, row.names...), rig.namedToken(target, "PRIV")
			requireStatus(t, rig.subscribe(t, reader, privIntruder), http.StatusOK, "the reader's registration")
			rig.makePrivate(t, "PRIV")
			if row.state == "two_private_projects" {
				rig.makePrivate(t, "PRIW")
			}
			requireStatus(t, rig.subscribe(t, priv, target, sharedRegistrationTopic), http.StatusOK, "the registration under PRIV")
			rig.harness.sessionClock.Advance(20 * time.Second)
			requireStatus(t, rig.claimAs(t, priv, target, role), http.StatusOK, "the claim of "+role)
			rig.harness.sessionClock.Advance(20 * time.Second)
			requireStatus(t, rig.subscribe(t, priv, target, sharedRegistrationTopic, sharedRegistrationTopic+"-later"), http.StatusOK, "one more topic under PRIV")
			rig.harness.sessionClock.Advance(20 * time.Second)
			var lastSeen int64
			if row.state == "ran_out_without_a_stop" {
				requireStatus(t, rig.subscribe(t, priv, target), http.StatusOK, "the last heartbeat under PRIV")
				last, err := rig.deps.sessions.Get(target)
				if err != nil {
					t.Fatal(err)
				}
				lastSeen = last.UpdatedAt
				rig.harness.sessionClock.Advance(session.GoneHorizon + time.Minute)
				requireStatus(t, rig.subscribe(t, reader, privIntruder), http.StatusOK, "the reader's heartbeat")
			} else {
				lastSeen = stopUnderPRIV(t, rig, target).LastSeen
			}
			putSnapshotRecord(t, rig, publicSnapshot(target, rig.harness.sessionClock.Now().UnixMilli()))
			written := storedInterestRow(t, rig, target).UpdatedAt
			if written == 0 || lastSeen == 0 || lastSeen == written {
				t.Fatalf("the interest row is dated %d and the registration's last_seen %d, want two times apart", written, lastSeen)
			}
			if row.state == "the_private_list_is_unread" {
				blind()
			}
			interest := http.StatusOK
			if row.hidden {
				interest = http.StatusNotFound
			}
			publish := fmt.Sprintf(`{"topic":%q,"message":"m","source":"agent","source_session":%q`, contracts.RoleTopicPrefix+role, privIntruder)
			for _, view := range []struct {
				method, path, body string
				status             int
				want               string
			}{
				{http.MethodGet, "/v1/interests/", "", http.StatusOK, row.inRow},
				{http.MethodGet, "/v1/interests/" + target, "", interest, row.inRow},
				{http.MethodGet, "/v1/roles/" + role, "", http.StatusNotFound, row.inAnswer},
				{http.MethodPost, publishRoute, publish + `,"keep":false}`, http.StatusNotFound, row.inAnswer},
				{http.MethodPost, publishRoute, publish + `}`, http.StatusAccepted, row.inAnswer},
			} {
				answer := rig.call(t, view.method, reader, view.path, view.body)
				said := fmt.Sprint(answer.Header()) + answer.Body.String()
				var carried []string
				if strings.Contains(said, strconv.FormatInt(lastSeen, 10)) {
					carried = append(carried, "last_seen")
				}
				if strings.Contains(said, strconv.FormatInt(written, 10)) {
					carried = append(carried, "updated_at")
				}
				if got := strings.Join(carried, " "); answer.Code != view.status || got != view.want {
					t.Errorf("%s %s %s answered %d carrying %q, want %d carrying %q (last_seen %d, updated_at %d): %s",
						view.method, view.path, view.body, answer.Code, got, view.status, view.want, lastSeen, written, said)
				}
			}
		})
	}
}

// A stopped session's time that only its known-session record holds is judged by the projects
// that record names: the session registered under PUB, a public project, so every caller is shown
// it, a caller whose token does not name PRIV too, from whom the rule hides a time with no
// recorded projects.
func TestATimeThatOnlyTheKnownRecordHoldsIsJudgedByTheProjectsItNames(t *testing.T) {
	t.Parallel()
	const target, role = "ses_snapshot_bucket_alone", "lead-reviewer"
	for _, namesPRIV := range []bool{false, true} {
		reader := "token_without_PRIV"
		if namesPRIV {
			reader = "control_token_names_PRIV"
		}
		t.Run(reader, func(t *testing.T) {
			t.Parallel()
			rig, token := newSnapshotRig(t, namesPRIV)
			pubToken := oneRegistrations["PUB"].token(rig, target)
			requireStatus(t, rig.subscribe(t, pubToken, target), http.StatusOK, "the registration of "+target+" under PUB")
			requireStatus(t, rig.claimAs(t, pubToken, target, role), http.StatusOK, "the claim of "+role+" by "+target)
			requireStatus(t, rig.call(t, http.MethodDelete, pubToken, "/v1/sessions/"+target, ""), http.StatusOK, "the clean stop of "+target)
			var last session.SessionEntry
			testwait.Eventually(t, "the registry to know the time of the stopped session from its known record alone", func() bool {
				last = rig.deps.sessions.LastSeenEntry(t.Context(), rig.deps.known, target)
				return last.UpdatedAt != 0 && last.MachineID == "" && slices.Equal(last.Projects, []string{"PUB"})
			})
			for _, path := range []string{"/v1/interests/", "/v1/interests/" + target, "/v1/roles/" + role} {
				answer := rig.call(t, http.MethodGet, token, path, "")
				if got := answeredTime(readAnsweredTimes(t, answer, target).LastSeen); got != answeredTime(&last.UpdatedAt) {
					t.Errorf("GET %s answered last_seen %s, want %d (the known record's, under PUB): %s", path, got, last.UpdatedAt, answer.Body.String())
				}
			}
		})
	}
}

func TestAnInterestRowShowsItsTimeOnlyToACallerNamingEveryPrivateProjectThatCanHaveWrittenIt(t *testing.T) {
	t.Parallel()
	const target = "ses_snapshot_row_time"
	for _, view := range []struct{ name, path string }{
		{"interest_list", "/v1/interests/"},
		{"interest_row", "/v1/interests/" + target},
	} {
		for _, reader := range []struct {
			name          string
			projects      []string
			unread, shown bool
		}{
			{name: "token_without_PRIV", projects: []string{"INFRA"}},
			{name: "control_token_names_PRIV", projects: []string{"INFRA", "PRIV"}, shown: true},
			{name: "token_names_PUB_while_the_private_list_is_unread", projects: []string{"PUB"}, unread: true},
		} {
			t.Run(view.name+"/"+reader.name, func(t *testing.T) {
				t.Parallel()
				rig, blind, _ := newPrivateOutageRig(t)
				token := rig.personToken(privIntruder, reader.projects...)
				requireStatus(t, rig.subscribe(t, token, privIntruder), http.StatusOK, "the reader's registration")
				rig.makePrivate(t, "PRIV")
				requireStatus(t, oneRegistrations["PRIV"].register(t, rig, target, sharedRegistrationTopic), http.StatusOK, "the registration under PRIV")
				written := storedInterestRow(t, rig, target).UpdatedAt
				rig.harness.sessionClock.Advance(time.Minute)
				requireStatus(t, oneRegistrations["PUB"].register(t, rig, target, sharedRegistrationTopic), http.StatusOK, "the later registration under PUB")
				entry, err := rig.deps.sessions.Get(target)
				if err != nil {
					t.Fatalf("read the registration of %s under PUB: %v", target, err)
				}
				if kept := storedInterestRow(t, rig, target).UpdatedAt; written == 0 || kept != written || !slices.Equal(entry.Projects, []string{"PUB"}) || entry.UpdatedAt <= written {
					t.Fatalf("the interest row is dated %d, first %d, under a registration of %v at %d; want the row the registration under PRIV wrote, under a later registration of PUB", kept, written, entry.Projects, entry.UpdatedAt)
				}
				if reader.unread {
					blind()
				}
				answer := rig.call(t, http.MethodGet, token, view.path, "")
				requireStatus(t, answer, http.StatusOK, "GET "+view.path)
				got, wantUpdated := readAnsweredTimes(t, answer, target), int64(0)
				if reader.shown {
					wantUpdated = written
				}
				if seen, updated := answeredTime(got.LastSeen), answeredTime(got.UpdatedAt); seen != answeredTime(&entry.UpdatedAt) || updated != answeredTime(&wantUpdated) {
					t.Errorf("GET %s answered last_seen %s and updated_at %s; want the heartbeat %d of the registration under PUB and %d (the registration under PRIV wrote the row at %d): %s",
						view.path, seen, updated, entry.UpdatedAt, wantUpdated, written, answer.Body.String())
				}
			})
		}
	}
}
