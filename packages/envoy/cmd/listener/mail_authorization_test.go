//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type mailAuthorizationRecord struct {
	Revision uint64
	Value    string
	Missing  bool
}

func mailAuthorizationState(t *testing.T, rig *privateRig, id string) map[string]mailAuthorizationRecord {
	t.Helper()
	state := make(map[string]mailAuthorizationRecord)
	for _, bucket := range []string{bus.SessionBucket, bus.InterestBucket, bus.KnownSessionBucket} {
		kv, err := rig.harness.client.JS().KeyValue(bucket)
		if errors.Is(err, nats.ErrBucketNotFound) {
			state[bucket] = mailAuthorizationRecord{Missing: true}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		row, err := kv.Get(id)
		if errors.Is(err, nats.ErrKeyNotFound) {
			state[bucket] = mailAuthorizationRecord{Missing: true}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		state[bucket] = mailAuthorizationRecord{Revision: row.Revision(), Value: string(row.Value())}
	}
	return state
}

func mailAuthorizationFilters(t *testing.T, rig *privateRig, id string) []string {
	t.Helper()
	info, err := rig.deps.consumers.consumers.Info(testwait.Context(t), id)
	if err != nil {
		t.Fatal(err)
	}
	return append(slices.Clone(info.Config.FilterSubjects), info.Config.FilterSubject)
}

func mailAuthorizationClaimant(t *testing.T, rig *privateRig, projects ...string) (string, listenerwire.SubscribeResponse) {
	t.Helper()
	token := rig.personToken(privOwner, projects...)
	body := fmt.Sprintf(`{"session_id":%q,"title":"private claimant title","dir":"/private/claimant","topics":[%q,"notifications.team.authorization"],"delivery":{"consumer":true,"epoch":"epoch-1"}}`, privOwner, privTopic)
	registration := rig.call(t, http.MethodPost, token, subscribeRoute, body)
	requireStatus(t, registration, http.StatusOK, "register the claimant")
	var answer listenerwire.SubscribeResponse
	if err := json.Unmarshal(registration.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	requireStatus(t, rig.claimAs(t, token, privOwner, privRole), http.StatusOK, "claim the private role")
	return token, answer
}

func TestAPublicRoleClaimCannotRefreshAHiddenClaimant(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/v1/roles/set", "/v1/roles/set-if-holder"} {
		for _, unknown := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/unknown=%t", path, unknown), func(t *testing.T) {
				t.Parallel()
				rig := newPrivateRig(t)
				mailAuthorizationClaimant(t, rig, "PRIV")
				rig.makePrivate(t, "PRIV")
				if unknown {
					rig.private.view.Store(nil)
				}
				body := fmt.Sprintf(`{"session_id":%q,"role":"authorization-lead"}`, privOwner)
				for name, call := range rig.services(t) {
					before := mailAuthorizationState(t, rig, privOwner)
					filters := mailAuthorizationFilters(t, rig, privOwner)
					answer := call(http.MethodPost, path, body)
					if unknown {
						requirePrivateProjectsUnknown(t, answer, name+" claiming with an unknown private list")
					} else {
						requireStatus(t, answer, http.StatusNotFound, name+" claiming for a hidden session")
					}
					if after := mailAuthorizationState(t, rig, privOwner); !reflect.DeepEqual(after, before) {
						t.Errorf("%s changed the hidden claimant's entry, interests or known record: before %+v, after %+v", name, before, after)
					}
					if after := mailAuthorizationFilters(t, rig, privOwner); !slices.Equal(after, filters) {
						t.Errorf("%s changed the hidden claimant's consumer: %v -> %v", name, filters, after)
					}
					if holder := rig.holder(t, "authorization-lead"); holder != "" {
						t.Errorf("%s gave the public role to %s", name, holder)
					}
				}
			})
		}
	}
}

func TestAPublicRoleClaimFiltersItsMergedInterestsAndRefreshesItsOwnScope(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/v1/roles/set", "/v1/roles/set-if-holder"} {
		for _, mixed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/mixed=%t", path, mixed), func(t *testing.T) {
				t.Parallel()
				rig := newPrivateRig(t)
				projects := []string{"PRIV"}
				if mixed {
					projects = append(projects, "PUB")
				}
				mailAuthorizationClaimant(t, rig, projects...)
				rig.makePrivate(t, "PRIV")
				body := fmt.Sprintf(`{"session_id":%q,"role":"authorization-lead"}`, privOwner)
				if mixed {
					answer := rig.callShared(t, http.MethodPost, path, body)
					requireStatus(t, answer, http.StatusOK, "a visible mixed-scope claimant")
					if strings.Contains(answer.Body.String(), "PRIV") || strings.Contains(answer.Body.String(), privRole) {
						t.Errorf("the public role answer exposes private interests: %s", answer.Body.String())
					}
				}
				reduced := "authorization-reduced-scope"
				claims := sessionAnswer(privOwner, "outside@example.com", rig.caller.JKT())
				claims.Projects = []string{}
				checked := claims.ProjectsCheckedAt
				rig.broker.Says(reduced, claims)
				answer := rig.call(t, http.MethodPost, reduced, path, body)
				requireStatus(t, answer, http.StatusOK, "the claimant's own public claim after losing every project")
				var result roleSetResponse
				if err := json.Unmarshal(answer.Body.Bytes(), &result); err != nil {
					t.Fatal(err)
				}
				if strings.Contains(answer.Body.String(), "PRIV") || strings.Contains(answer.Body.String(), privRole) || !slices.Contains(result.Topics, "notifications.team.authorization") {
					t.Errorf("the role answer did not filter the merged interests: %s", answer.Body.String())
				}
				entry, found, err := rig.deps.sessions.StoredByWriter(testwait.Context(t), privOwner)
				if err != nil || !found || !entry.BrokerToken || len(entry.Projects) != 0 || entry.ProjectsCheckedAt != checked {
					t.Errorf("the landed own claim did not record the empty effective scope and its original check: %+v, %t, %v", entry, found, err)
				}
				if holder := rig.holder(t, "authorization-lead"); holder != privOwner {
					t.Errorf("the own public claim holds %q, want %s", holder, privOwner)
				}
				dispatch := rig.callDispatch(t, http.MethodPost, path, body)
				requireStatus(t, dispatch, http.StatusOK, "Dispatch's public claim")
				if !strings.Contains(dispatch.Body.String(), privRole) {
					t.Errorf("Dispatch lost the private interest in its answer: %s", dispatch.Body.String())
				}
			})
		}
	}
}

func TestARefusedPrivateRegistrationChecksContinuityBeforeCleanup(t *testing.T) {
	t.Parallel()
	for _, missing := range []string{"", "interest", "known", "damaged-known"} {
		t.Run("missing="+missing, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			mailAuthorizationClaimant(t, rig, "PRIV")
			rig.makePrivate(t, "PRIV")
			if missing != "" {
				bucket := bus.InterestBucket
				if missing != "interest" {
					bucket = bus.KnownSessionBucket
				}
				kv, err := rig.harness.client.JS().KeyValue(bucket)
				if err != nil {
					t.Fatal(err)
				}
				if missing == "damaged-known" {
					if _, err := kv.Put(privOwner, []byte(`{"key_thumbprint":`)); err != nil {
						t.Fatal(err)
					}
				} else if err := kv.Delete(privOwner); err != nil {
					t.Fatal(err)
				}
			}
			body := consumerRegistration(privOwner, "epoch-1", privTopic)
			calls := rig.services(t)
			stranger := ciphertokentest.NewCaller(t)
			claims := sessionAnswer(privOwner, "another@example.com", stranger.JKT())
			claims.Projects = []string{}
			rig.broker.Says("authorization-other-key", claims)
			if missing == "" || missing == "interest" {
				calls["another key and person naming the same session"] = func(method, path, body string) *httptest.ResponseRecorder {
					answer := httptest.NewRecorder()
					rig.handler.ServeHTTP(answer, brokerTokenRequest(t, stranger, method, path, "authorization-other-key", body))
					return answer
				}
			}
			for name, call := range calls {
				before := mailAuthorizationState(t, rig, privOwner)
				filters := mailAuthorizationFilters(t, rig, privOwner)
				answer := call(http.MethodPost, subscribeRoute, body)
				requireStatus(t, answer, http.StatusForbidden, name)
				if holder := rig.holder(t, privRole); holder != privOwner {
					t.Errorf("%s released the private role: holder %q", name, holder)
				}
				if after := mailAuthorizationState(t, rig, privOwner); !reflect.DeepEqual(after, before) {
					t.Errorf("%s changed stored session state: before %+v, after %+v", name, before, after)
				}
				if after := mailAuthorizationFilters(t, rig, privOwner); !slices.Equal(after, filters) {
					t.Errorf("%s changed the consumer filter: %v -> %v", name, filters, after)
				}
			}
		})
	}
}

func TestAnUnreadKnownRecordCannotAuthorizePrivateCleanup(t *testing.T) {
	t.Parallel()
	for _, unopened := range []bool{false, true} {
		for _, explicit := range []bool{false, true} {
			t.Run(fmt.Sprintf("unopened=%t/explicit=%t", unopened, explicit), func(t *testing.T) {
				t.Parallel()
				rig := newPrivateRig(t)
				mailAuthorizationClaimant(t, rig, "PRIV")
				rig.makePrivate(t, "PRIV")
				if unopened {
					if err := rig.harness.client.JS().DeleteKeyValue(bus.KnownSessionBucket); err != nil {
						t.Fatal(err)
					}
				} else {
					reads := &knownLeaderReads{}
					rig.deps.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now, session.WithKnownSessionBucketWrap(reads.wrap))
					reads.open(t, rig.url)
					reads.arm(privOwner, func(context.Context, int) error { return errors.New("known leader read failed") }, nil)
					rig.rebuildRoutes()
				}
				before := mailAuthorizationState(t, rig, privOwner)
				filters := mailAuthorizationFilters(t, rig, privOwner)
				topics := []string{"notifications.team.authorization"}
				if explicit {
					topics = []string{privTopic}
				}
				answer := rig.callShared(t, http.MethodPost, subscribeRoute, consumerRegistration(privOwner, "epoch-1", topics...))
				requireStatus(t, answer, http.StatusServiceUnavailable, "cleanup with unread registration authority")
				if answer.Header().Get("Retry-After") != "1" {
					t.Errorf("the unread authority answer has Retry-After %q", answer.Header().Get("Retry-After"))
				}
				if after := mailAuthorizationState(t, rig, privOwner); !reflect.DeepEqual(after, before) {
					t.Errorf("the unread record permitted mutation: before %+v, after %+v", before, after)
				}
				if holder := rig.holder(t, privRole); holder != privOwner {
					t.Errorf("the unread record permitted private role release: %q", holder)
				}
				if after := mailAuthorizationFilters(t, rig, privOwner); !slices.Equal(after, filters) {
					t.Errorf("the unread record permitted a consumer change: %v -> %v", filters, after)
				}
			})
		}
	}
}

func TestAnAuthorizedPrivateRefusalPreservesPublicFollowsAndCanRegisterAgain(t *testing.T) {
	t.Parallel()
	for _, proof := range []bool{false, true} {
		t.Run(fmt.Sprintf("replacement-with-proof=%t", proof), func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			_, prior := mailAuthorizationClaimant(t, rig, "PRIV")
			caller := rig.caller
			if proof {
				caller = ciphertokentest.NewCaller(t)
			}
			claims := sessionAnswer(privOwner, "outside@example.com", caller.JKT())
			if proof {
				claims = serviceAnswer(privOwner, "authorization-replacement", caller.JKT())
			}
			claims.Projects = []string{}
			rig.broker.Says("authorization-narrowed-owner", claims)
			rig.makePrivate(t, "PRIV")
			register := func(topics []string) *httptest.ResponseRecorder {
				body := map[string]any{"session_id": privOwner, "topics": topics, "delivery": map[string]any{"consumer": true, "epoch": "epoch-1"}}
				if proof {
					body["registration_proof"] = prior.RegistrationProof
				}
				data, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				answer := httptest.NewRecorder()
				rig.handler.ServeHTTP(answer, brokerTokenRequest(t, caller, http.MethodPost, subscribeRoute, "authorization-narrowed-owner", string(data)))
				return answer
			}
			if proof && prior.RegistrationProof == "" {
				t.Fatal("the registration issued no proof")
			}
			requireStatus(t, register([]string{privTopic}), http.StatusForbidden, "the authorized private-topic refusal")
			row, _, err := rig.deps.registry.FromLeader(testwait.Context(t), privOwner)
			if err != nil || slices.Contains(row.Topics, privTopic) || !slices.Contains(row.Topics, "notifications.team.authorization") {
				t.Errorf("the authorized cleanup did not preserve public interests: %+v, %v", row, err)
			}
			if holder := rig.holder(t, privRole); holder != "" {
				t.Errorf("the narrowed owner retained the private role: %q", holder)
			}
			requireStatus(t, register([]string{"notifications.team.authorization"}), http.StatusOK, "the authorized registration after dropping the refused topic")
		})
	}
}

func TestPublicMailDoesNotReturnAnotherSessionsPrivateSenderMetadata(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"publish", "send", "role", "handoff"} {
		t.Run(route, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			owner, _ := mailAuthorizationClaimant(t, rig, "PRIV")
			requireStatus(t, rig.callDispatch(t, http.MethodPost, subscribeRoute, consumerRegistration("ses_authorization_recipient", "epoch-1")), http.StatusOK, "register the public recipient")
			const publicRole = "authorization-public-role"
			requireStatus(t, rig.callDispatch(t, http.MethodPost, "/v1/roles/set", `{"session_id":"ses_authorization_recipient","role":"`+publicRole+`"}`), http.StatusOK, "claim the public destination role")
			if route == "handoff" {
				agent := legionAgentEntry("ses_authorization_handoff", "PUB-31", "implementer")
				agents := withLegionAgent(t, rig.deps, agent)
				stateAnswering(t, agents, agent.LegionProject, true)
				rig.rebuildRoutes()
			}
			rig.makePrivate(t, "PRIV")
			path := publishRoute
			body := map[string]any{"topic": "notifications.team.authorization", "source_session": privOwner, "message": "public words", "idempotency_key": "authorization-" + route}
			switch route {
			case "send", "handoff":
				path = sendRoute
				delete(body, "topic")
				body["target_session"] = "ses_authorization_recipient"
				if route == "handoff" {
					body["target_session"] = "ses_authorization_handoff"
				}
			case "role":
				body["topic"] = contracts.RoleTopicPrefix + publicRole
				body["connected_only"] = false
			}
			data, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			member := rig.call(t, http.MethodPost, owner, path, string(data))
			if member.Code != http.StatusOK && member.Code != http.StatusAccepted {
				t.Fatalf("the member's public mail: %d %s", member.Code, member.Body.String())
			}
			if !strings.Contains(member.Body.String(), privRole) || !strings.Contains(member.Body.String(), "private claimant title") {
				t.Fatalf("the member's stamp lacks its private metadata: %s", member.Body.String())
			}
			for _, unknown := range []bool{false, true} {
				if unknown && route == "handoff" {
					continue
				}
				if unknown {
					rig.private.view.Store(nil)
				}
				for name, call := range rig.services(t) {
					for _, duplicate := range []bool{false, true} {
						request := strings.ReplaceAll(string(data), "public words", "outsider words")
						if !duplicate {
							request = strings.ReplaceAll(request, "authorization-"+route, fmt.Sprintf("authorization-fresh-%s-%s-%t", route, strings.ReplaceAll(name, " ", "-"), unknown))
						}
						answer := call(http.MethodPost, path, request)
						if answer.Code != http.StatusOK && answer.Code != http.StatusAccepted {
							t.Fatalf("%s unknown=%t duplicate=%t: %d %s", name, unknown, duplicate, answer.Code, answer.Body.String())
						}
						for _, hidden := range []string{privRole, "private claimant title", "/private/claimant", "public words"} {
							if strings.Contains(answer.Body.String(), hidden) {
								t.Errorf("%s unknown=%t duplicate=%t returned %q: %s", name, unknown, duplicate, hidden, answer.Body.String())
							}
						}
					}
				}
			}
			control := rig.callDispatch(t, http.MethodPost, path, string(data))
			if control.Code != http.StatusOK && control.Code != http.StatusAccepted || !strings.Contains(control.Body.String(), privRole) {
				t.Errorf("Dispatch lost access to the stored sender metadata: %d %s", control.Code, control.Body.String())
			}
		})
	}
}

func TestAnUnknownReplyQuoteWaitsForTheOriginalProjectCheck(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	payload := comment("PUB-1", "public reply")
	payload.ReplyBlock = &model.ReplyBlock{
		Node: "comment/11111111-1111-4111-8111-111111111111#quoted", BlockID: "quoted",
		Text: "private quote", Quote: new("private quote"),
	}
	data := routed(t, issueEvent("PUB", "comment.created", payload), contracts.LegacyAgentSubject(privOwner), "")
	if strings.Contains(string(data), "reply_block_projects") {
		t.Fatal("the legacy reply unexpectedly names its quote's projects")
	}
	for _, row := range []struct {
		name     string
		checked  int64
		projects []string
		unknown  bool
		want     frameAction
		quote    bool
	}{
		{"missing check", 0, []string{"PUB", "PRIV"}, false, frameGiveBack, false},
		{"expired check", time.Now().Add(-10 * time.Minute).UnixMilli(), []string{"PUB", "PRIV"}, false, frameGiveBack, false},
		{"unknown private list", time.Now().UnixMilli(), []string{"PUB"}, true, frameGiveBack, false},
		{"fresh narrowed scope", time.Now().UnixMilli(), []string{"PUB"}, false, framePass, false},
		{"fresh member", time.Now().UnixMilli(), []string{"PUB", "PRIV"}, false, framePass, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			if err := rig.deps.sessions.Put(privOwner, session.SessionEntry{MachineID: "test-machine", Projects: row.projects, BrokerToken: true, ProjectsCheckedAt: row.checked}); err != nil {
				t.Fatal(err)
			}
			private := listedCopy("PRIV")
			if row.unknown {
				private.view.Store(nil)
			}
			relays := &sessionRelays{sessions: rig.deps.sessions, private: private}
			verdict := relays.privateWithholds(privOwner, bus.SessionMessage{Subject: contracts.LegacyAgentSubject(privOwner), Data: data})
			if verdict.action != row.want {
				t.Fatalf("the public reply has action %d (%q), want %d", verdict.action, verdict.reason, row.want)
			}
			if row.want == framePass {
				shown := string(verdict.data(data))
				if !strings.Contains(shown, "public reply") || strings.Contains(shown, "private quote") != row.quote {
					t.Errorf("the public reply's projection is %s", shown)
				}
			}
		})
	}
}

func TestAnOwnPublicRoleClaimOmitsUnjudgedTopicsAfterItLands(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/v1/roles/set", "/v1/roles/set-if-holder"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			mailAuthorizationClaimant(t, rig, "PRIV")
			rig.makePrivate(t, "PRIV")
			rig.private.view.Store(nil)
			claims := sessionAnswer(privOwner, "outside@example.com", rig.caller.JKT())
			claims.Projects = []string{}
			rig.broker.Says("authorization-unknown-list-owner", claims)
			answer := rig.call(t, http.MethodPost, "authorization-unknown-list-owner", path, fmt.Sprintf(`{"session_id":%q,"role":"authorization-lead"}`, privOwner))
			requireStatus(t, answer, http.StatusOK, "the owner's public role claim with an unknown private list")
			var result roleSetResponse
			if err := json.Unmarshal(answer.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(answer.Body.String(), "PRIV") || strings.Contains(answer.Body.String(), privRole) || !slices.Contains(result.Topics, "notifications.team.authorization") {
				t.Errorf("the landed public claim did not omit only unjudged topics: %s", answer.Body.String())
			}
			if holder := rig.holder(t, "authorization-lead"); holder != privOwner {
				t.Errorf("the public claim holds %q, want %s", holder, privOwner)
			}
		})
	}
}

func TestAKnownStoreOutageStillAdmitsAPublicRegistrationThatLosesNoPrivateScope(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	const id = "ses_authorization_public"
	body := consumerRegistration(id, "epoch-1", "notifications.team.authorization")
	requireStatus(t, rig.callShared(t, http.MethodPost, subscribeRoute, body), http.StatusOK, "register a public session")
	rig.makePrivate(t, "PRIV")
	if err := rig.harness.client.JS().DeleteKeyValue(bus.KnownSessionBucket); err != nil {
		t.Fatal(err)
	}
	requireStatus(t, rig.callShared(t, http.MethodPost, subscribeRoute, body), http.StatusOK, "repeat a public registration while the known store is unavailable")
}

func TestAHiddenSenderHasTheSameBareStampAsAnUnknownSender(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	mailAuthorizationClaimant(t, rig, "PRIV")
	rig.makePrivate(t, "PRIV")
	for _, id := range []string{privOwner, "ses_authorization_unknown"} {
		answer := rig.callShared(t, http.MethodPost, publishRoute, fmt.Sprintf(`{"topic":"notifications.team.authorization","source_session":%q,"message":"public words"}`, id))
		requireStatus(t, answer, http.StatusOK, "publish from "+id)
		var item listenerwire.PublishResponse
		if err := json.Unmarshal(answer.Body.Bytes(), &item); err != nil {
			t.Fatal(err)
		}
		if want := (&contracts.EnvelopeSender{SessionID: id}); !reflect.DeepEqual(item.Sender, want) {
			t.Errorf("%s has sender %+v, want %+v", id, item.Sender, want)
		}
	}
}

func TestAnOwnedSubagentRepeatKeepsItsStoredCopy(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	owner, _ := mailAuthorizationClaimant(t, rig, "PRIV")
	alias := taskSubagentOf(privOwner)
	requireStatus(t, rig.subscribe(t, owner, privOwner, privTopic, contracts.LegacyAgentSubject(alias)), http.StatusOK, "register the owner's subagent")
	requireStatus(t, rig.callDispatch(t, http.MethodPost, subscribeRoute, consumerRegistration("ses_authorization_recipient", "epoch-1")), http.StatusOK, "register the recipient")
	rig.makePrivate(t, "PRIV")
	rig.makePrivate(t, "OTHER")
	var first contracts.Envelope
	for i, words := range []string{"the original words", "replacement words"} {
		answer := rig.call(t, http.MethodPost, owner, sendRoute, fmt.Sprintf(`{"target_session":"ses_authorization_recipient","source_session":%q,"message":%q,"idempotency_key":"authorization-alias-repeat"}`, alias, words))
		requireStatus(t, answer, http.StatusOK, "send by the owner's subagent")
		var response listenerwire.SendResponse
		if err := json.Unmarshal(answer.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = response.Envelope
		} else if !response.Duplicate || response.EventID != first.EventID || response.PayloadSummary != first.PayloadSummary {
			t.Errorf("the owner's repeat did not return its stored copy: %s", answer.Body.String())
		}
	}
}

type authorizationMutation struct {
	name   string
	method string
	path   func(string) string
	body   func(string) string
	status int
}

func authorizationMutations() []authorizationMutation {
	return []authorizationMutation{
		{"unsubscribe", http.MethodPost, func(string) string { return "/v1/interests/unsubscribe" }, func(id string) string {
			return fmt.Sprintf(`{"session_id":%q,"topics":["notifications.team.authorization"]}`, id)
		}, http.StatusOK},
		{"delete interests", http.MethodDelete, func(id string) string { return "/v1/interests/" + id }, func(string) string { return "" }, http.StatusNoContent},
		{"delete session", http.MethodDelete, func(id string) string { return "/v1/sessions/" + id }, func(string) string { return "" }, http.StatusOK},
		{"conditional delete session", http.MethodDelete, func(id string) string { return "/v1/sessions/" + id + "?client_instance_id=authorization" }, func(string) string { return "" }, http.StatusOK},
	}
}

func TestASessionMutationTreatsAHiddenSessionAsUnknown(t *testing.T) {
	t.Parallel()
	for _, mutation := range authorizationMutations() {
		t.Run(mutation.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			mailAuthorizationClaimant(t, rig, "PRIV")
			rig.makePrivate(t, "PRIV")
			for name, call := range rig.services(t) {
				before := mailAuthorizationState(t, rig, privOwner)
				filters := mailAuthorizationFilters(t, rig, privOwner)
				unknown := call(mutation.method, mutation.path("ses_authorization_unknown"), mutation.body("ses_authorization_unknown"))
				hidden := call(mutation.method, mutation.path(privOwner), mutation.body(privOwner))
				requireStatus(t, unknown, mutation.status, name+" acting on an unknown session")
				if hidden.Code != unknown.Code || hidden.Body.String() != unknown.Body.String() {
					t.Errorf("%s gets hidden %d %s, unknown %d %s", name, hidden.Code, hidden.Body.String(), unknown.Code, unknown.Body.String())
				}
				if after := mailAuthorizationState(t, rig, privOwner); !reflect.DeepEqual(after, before) {
					t.Errorf("%s changed the hidden session: before %+v, after %+v", name, before, after)
				}
				if after := mailAuthorizationFilters(t, rig, privOwner); !slices.Equal(after, filters) {
					t.Errorf("%s changed the hidden consumer: %v -> %v", name, filters, after)
				}
				if holder := rig.holder(t, privRole); holder != privOwner {
					t.Errorf("%s released the hidden session's private role: %q", name, holder)
				}
			}
		})
	}
}

func TestASessionMutationChecksAVisibleBoundCallersContinuity(t *testing.T) {
	t.Parallel()
	for _, mutation := range authorizationMutations() {
		t.Run(mutation.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			owner, _ := mailAuthorizationClaimant(t, rig, "PUB")
			rig.makePrivate(t, "PRIV")
			stranger := ciphertokentest.NewCaller(t)
			claims := sessionAnswer(privOwner, "another@example.com", stranger.JKT())
			claims.Projects = []string{"PUB"}
			rig.broker.Says("authorization-visible-other-key", claims)
			before := mailAuthorizationState(t, rig, privOwner)
			filters := mailAuthorizationFilters(t, rig, privOwner)
			answer := httptest.NewRecorder()
			rig.handler.ServeHTTP(answer, brokerTokenRequest(t, stranger, mutation.method, mutation.path(privOwner), "authorization-visible-other-key", mutation.body(privOwner)))
			requireStatus(t, answer, http.StatusForbidden, "another key and person naming the visible session")
			if after := mailAuthorizationState(t, rig, privOwner); !reflect.DeepEqual(after, before) {
				t.Errorf("another key changed the visible session: before %+v, after %+v", before, after)
			}
			if after := mailAuthorizationFilters(t, rig, privOwner); !slices.Equal(after, filters) {
				t.Errorf("another key changed the visible consumer: %v -> %v", filters, after)
			}
			requireStatus(t, rig.call(t, mutation.method, owner, mutation.path(privOwner), mutation.body(privOwner)), mutation.status, "the registered owner's mutation")
		})
	}
}

func TestASharedKeyCanStillAdministerAVisibleSession(t *testing.T) {
	t.Parallel()
	for _, mutation := range authorizationMutations() {
		t.Run(mutation.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			mailAuthorizationClaimant(t, rig, "PUB")
			rig.makePrivate(t, "PRIV")
			answer := rig.callShared(t, mutation.method, mutation.path(privOwner), mutation.body(privOwner))
			requireStatus(t, answer, mutation.status, "the shared administrator's visible-session mutation")
			if mutation.name == "unsubscribe" {
				if !strings.Contains(answer.Body.String(), "notifications.team.authorization") {
					t.Errorf("the visible session was not unsubscribed: %s", answer.Body.String())
				}
			} else if mutation.name == "delete interests" {
				if holder := rig.holder(t, privRole); holder != "" {
					t.Errorf("the visible session's administrator did not release the private role: %q", holder)
				}
			} else if mutation.name == "delete session" {
				if _, found, err := rig.deps.sessions.StoredByWriter(testwait.Context(t), privOwner); err != nil || found {
					t.Errorf("the visible session was not deleted: found %t, %v", found, err)
				}
			}
		})
	}
}

func TestAPublicRoleClaimChecksAVisibleBoundCallersContinuity(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/v1/roles/set", "/v1/roles/set-if-holder"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			mailAuthorizationClaimant(t, rig, "PUB")
			stranger := ciphertokentest.NewCaller(t)
			claims := sessionAnswer(privOwner, "another@example.com", stranger.JKT())
			claims.Projects = []string{"PUB"}
			rig.broker.Says("authorization-role-other-key", claims)
			before := mailAuthorizationState(t, rig, privOwner)
			filters := mailAuthorizationFilters(t, rig, privOwner)
			answer := httptest.NewRecorder()
			rig.handler.ServeHTTP(answer, brokerTokenRequest(t, stranger, http.MethodPost, path, "authorization-role-other-key", fmt.Sprintf(`{"session_id":%q,"role":"authorization-lead"}`, privOwner)))
			requireStatus(t, answer, http.StatusForbidden, "another key and person claiming as the visible session")
			if after := mailAuthorizationState(t, rig, privOwner); !reflect.DeepEqual(after, before) {
				t.Errorf("the unproved claim changed the visible session: before %+v, after %+v", before, after)
			}
			if after := mailAuthorizationFilters(t, rig, privOwner); !slices.Equal(after, filters) {
				t.Errorf("the unproved claim changed the visible consumer: %v -> %v", filters, after)
			}
			if holder := rig.holder(t, "authorization-lead"); holder != "" {
				t.Errorf("the unproved claim took the public role: %q", holder)
			}
		})
	}
}

func TestAPublicRegistrationCannotReplaceABrokerEntryWithoutItsKnownRecord(t *testing.T) {
	t.Parallel()
	for _, damaged := range []bool{false, true} {
		t.Run(fmt.Sprintf("damaged=%t", damaged), func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			mailAuthorizationClaimant(t, rig, "PRIV")
			rig.makePrivate(t, "PRIV")
			kv, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
			if err != nil {
				t.Fatal(err)
			}
			if damaged {
				if _, err := kv.Put(privOwner, []byte(`{"key_thumbprint":`)); err != nil {
					t.Fatal(err)
				}
			} else if err := kv.Delete(privOwner); err != nil {
				t.Fatal(err)
			}
			before := mailAuthorizationState(t, rig, privOwner)
			filters := mailAuthorizationFilters(t, rig, privOwner)
			answer := rig.callShared(t, http.MethodPost, subscribeRoute, consumerRegistration(privOwner, "epoch-1", "notifications.team.authorization"))
			requireStatus(t, answer, http.StatusForbidden, "replace a broker entry whose known record is missing or damaged")
			if after := mailAuthorizationState(t, rig, privOwner); !reflect.DeepEqual(after, before) {
				t.Errorf("the public registration changed the broker session: before %+v, after %+v", before, after)
			}
			if after := mailAuthorizationFilters(t, rig, privOwner); !slices.Equal(after, filters) {
				t.Errorf("the public registration changed the consumer: %v -> %v", filters, after)
			}
			if holder := rig.holder(t, privRole); holder != privOwner {
				t.Errorf("the public registration released the private role: %q", holder)
			}
		})
	}
}
