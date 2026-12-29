package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

type cipherMailRig struct {
	*privateRig
	clock    *clocktest.Fake
	dispatch *projectaccesstest.Server
	provider *oauth.Provider
}

const mailPerson = "member@example.com"

func newCipherMailRig(t *testing.T) *cipherMailRig {
	t.Helper()
	clk := clocktest.New(time.Now().Truncate(time.Millisecond))
	rig := newPrivateRigWith(t, privateRigOptions{now: clk.Now, nakDelay: 20 * time.Millisecond})
	dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		"PRIV": {Visibility: "private", Owner: mailPerson},
	}, map[string]string{mailPerson: projectaccess.MemberFull})
	access := projectaccess.New(dispatch.URL, dispatch.Account, nil)
	access.UseClock(clk.Now)
	st := storetest.Open(t)
	access.Keep(st, nil, nil)
	tokens := oauthstore.New(st.Pool)
	if _, err := tokens.Secret(t.Context()); err != nil {
		t.Fatal(err)
	}
	provider, err := oauth.New(oauth.Config{
		DeviceLifetime: time.Minute, RefreshLifetime: time.Hour, AccessLifetime: time.Hour,
		ProofSkew: time.Minute, IntrospectionNow: clk.Now,
		Exchange: oauth.ExchangeConfig{Projects: access},
	}, tokens)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != ciphertoken.IntrospectPath {
			http.NotFound(w, r)
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		ctx := r.Context()
		if r.PostForm.Get(oauthwire.FormMailProjects) == oauthwire.FormMailProjectsCurrent {
			ctx = oauth.WithMailProjects(ctx)
		}
		answer, err := provider.IntrospectAs(ctx, r.PostForm.Get("token"), identity.Account{})
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(answer)
	}))
	t.Cleanup(server.Close)
	rig.brokers = listenerBrokerTokensOver(t, server.URL, &spentProofsInMemory{}, func(o *ciphertoken.Options) {
		o.AsksCurrentProjects, o.Now = true, clk.Now
	})
	rig.rebuildRoutes()
	rig.makePrivate(t, "PRIV")
	return &cipherMailRig{privateRig: rig, clock: clk, dispatch: dispatch, provider: provider}
}

func (r *cipherMailRig) mint(t *testing.T, sessionID string, person bool) string {
	t.Helper()
	claims := oauthwire.Claims{Session: sessionID, ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{"PRIV"}}
	principal := mailPerson
	if person {
		claims.Person = mailPerson
	} else {
		claims.Service = jobService
		principal = jobService
	}
	token, err := r.provider.MintGrantToken(t.Context(), oauthstore.MintedGrant{
		ID: sessionID, Session: sessionID, Principal: principal, Subject: principal,
		ExpiresAt: time.Now().Add(time.Hour), Claims: claims,
	}, r.caller.JKT())
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func (r *cipherMailRig) at(t *testing.T, at time.Time) {
	t.Helper()
	r.harness.sessionClock.StepWall(at.Sub(r.clock.Now()))
	r.clock.Set(at)
	r.read(t)
}

func (r *cipherMailRig) register(t *testing.T, sessionID, token string) {
	t.Helper()
	requireStatus(t, r.subscribe(t, token, sessionID, issueWild), http.StatusOK, "registration through Cipher")
}

func (r *cipherMailRig) quote(t *testing.T) (contracts.Envelope, uint64) {
	t.Helper()
	item := listenerTestEnvelope(infraEvent, fmt.Sprintf("mail-quote-%d", r.clock.Now().UnixNano()))
	item.Source = "dispatch"
	item.Payload = `{"type":"comment.created","project":"INFRA","issue_key":"INFRA-1","actor":{"kind":"user","id":"author@example.com"},"payload":{"id":"1","body":"Public reply","reply_block_projects":["PRIV"],"reply_block":{"node":"comment/2#b2","text":"Private words","quote":"words","block_id":"b2"}}}`
	ack, err := r.harness.client.JS().Publish(infraEvent, marshalListenerEnvelope(t, item))
	if err != nil {
		t.Fatal(err)
	}
	return item, ack.Sequence
}

func TestCipherRemovalStopsRegisteredSilentAndRoleOnlyMail(t *testing.T) {
	t.Parallel()
	for _, outage := range []bool{false, true} {
		t.Run(fmt.Sprintf("Dispatch unavailable %t", outage), func(t *testing.T) {
			t.Parallel()
			r := newCipherMailRig(t)
			base := r.clock.Now()
			ids := []string{"ses_mail_registering", "ses_mail_silent", "ses_mail_claiming"}
			tokens := make([]string, len(ids))
			stands := make([]*sessionStandIn, len(ids))
			for i, id := range ids {
				tokens[i] = r.mint(t, id, true)
				stands[i] = startSessionStandIn(t, r.url, id, answerDone)
				r.register(t, id, tokens[i])
			}
			initial, _ := r.storeEvent(t, privEvent)
			marker, _ := r.storeEvent(t, infraEvent)
			for _, stand := range stands {
				requireFrames(t, stand.receive(t, 2), initial, marker)
			}
			r.dispatch.SetRow("PRIV", projectaccesstest.Row{Visibility: "private", Owner: "other@example.com"})
			r.dispatch.SetProjectsDown(outage)
			for step := 1; step <= 20; step++ {
				r.at(t, base.Add(time.Duration(step)*30*time.Second))
				if step%3 == 0 {
					r.register(t, ids[0], tokens[0])
				}
				if step%2 == 0 {
					requireStatus(t, r.claimAs(t, tokens[2], ids[2], "mail-reviewer"), http.StatusOK, "role-only refresh through Cipher")
				}
			}
			for _, i := range []int{0, 2} {
				entry := leaderEntry(t, r.privateRig, ids[i])
				if entry.CredentialAt <= base.Add(8*time.Minute).UnixMilli() {
					t.Fatalf("the registration or role claim did not refresh %s's credential time: %d", ids[i], entry.CredentialAt)
				}
				if outage && entry.ProjectsCheckedAt != base.UnixMilli() {
					t.Errorf("outage role or registration moved %s's original time to %d", ids[i], entry.ProjectsCheckedAt)
				}
				if !outage && (len(entry.Projects) != 0 || entry.ProjectsCheckedAt <= base.UnixMilli()) {
					t.Errorf("explicit refusal left %s with %+v", ids[i], entry)
				}
			}
			_, privateSeq := r.storeEvent(t, privEvent)
			quote, _ := r.quote(t)
			public, publicSeq := r.storeEvent(t, infraEvent)
			for i, stand := range stands {
				if outage || i == 1 {
					stand.noneBefore(t, public)
					testwait.Until(t, "expired mail and its quote to remain unacknowledged", func() (*natsgo.ConsumerInfo, bool) {
						info := consumerInfo(t, r.privateRig, ids[i])
						return info, info.AckFloor.Stream < privateSeq && info.NumAckPending >= 2 && info.Delivered.Stream >= publicSeq
					})
				} else {
					frames := stand.receive(t, 2)
					requireFrames(t, frames, quote, public)
					if strings.Contains(frames[0].item.Payload, "Private words") || strings.Contains(frames[0].item.Payload, `"quote"`) || !strings.Contains(frames[0].item.Payload, "Public reply") {
						t.Fatalf("fresh refusal delivered private reply text: %s", frames[0].item.Payload)
					}
				}
			}
		})
	}
}

func TestCipherOutageKeepsTopicsRolesAndWaitingMailUntilRegistration(t *testing.T) {
	t.Parallel()
	r := newCipherMailRig(t)
	base := r.clock.Now()
	ids := []string{"ses_mail_outage_registering", "ses_mail_outage_late"}
	tokens := make([]string, len(ids))
	stands := make([]*sessionStandIn, len(ids))
	for i, id := range ids {
		tokens[i] = r.mint(t, id, true)
		stands[i] = startSessionStandIn(t, r.url, id, answerDone)
		r.register(t, id, tokens[i])
		requireStatus(t, r.claimAs(t, tokens[i], id, fmt.Sprintf("mail-outage-%d", i)), http.StatusOK, "initial role claim")
	}
	r.dispatch.SetProjectsDown(true)
	for step := 1; step <= 10; step++ {
		r.at(t, base.Add(time.Duration(step)*90*time.Second))
		r.register(t, ids[0], tokens[0])
		if step == 8 {
			r.register(t, ids[1], tokens[1])
		}
	}
	acks := watchAcks(t, r.url)
	waiting, waitingSeq := r.storeEvent(t, privEvent)
	quote, _ := r.quote(t)
	public, publicSeq := r.storeEvent(t, infraEvent)
	for i, stand := range stands {
		consumer := consumerInfo(t, r.privateRig, ids[i]).Name
		if answer := acks.answer(t, consumer, waitingSeq, 1); !answer.waited(20 * time.Millisecond) {
			t.Fatalf("outage mail terminal answer for %s = %s; want a NAK asking the server to wait %s", ids[i], answer, 20*time.Millisecond)
		}
		stand.noneBefore(t, public)
		testwait.Until(t, "outage mail to remain pending", func() (*natsgo.ConsumerInfo, bool) {
			info := consumerInfo(t, r.privateRig, ids[i])
			return info, info.AckFloor.Stream < waitingSeq && info.NumAckPending >= 2 && info.Delivered.Stream >= publicSeq
		})
	}
	r.dispatch.SetProjectsDown(false)
	r.at(t, base.Add(15*time.Minute+10*time.Second))
	for i, id := range ids {
		r.register(t, id, tokens[i])
		frames := stands[i].receive(t, 2)
		got := []string{frames[0].item.EventID, frames[1].item.EventID}
		slices.Sort(got)
		want := []string{waiting.EventID, quote.EventID}
		slices.Sort(want)
		if !slices.Equal(got, want) || !strings.Contains(frames[0].item.Payload+frames[1].item.Payload, "Private words") {
			t.Fatalf("recovered mail = %v, want both waiting frames with the member's quote", got)
		}
		claim, err := r.deps.registry.RoleClaim(t.Context(), fmt.Sprintf("mail-outage-%d", i))
		if err != nil || claim.HolderSessionID != id {
			t.Fatalf("outage lost %s's role: %+v, %v", id, claim, err)
		}
		row, err := r.deps.registry.Get(t.Context(), id)
		if err != nil || !slices.Contains(row.Topics, issueWild) {
			t.Fatalf("outage lost %s's wildcard: %+v, %v", id, row, err)
		}
		testwait.Until(t, "recovered mail to be acknowledged", func() (*natsgo.ConsumerInfo, bool) {
			info := consumerInfo(t, r.privateRig, id)
			return info, info.AckFloor.Stream >= publicSeq && info.NumAckPending == 0
		})
		marker, _ := r.storeEvent(t, contracts.LegacyAgentSubject(id))
		stands[i].noneBefore(t, marker)
	}
}

func TestCipherPersonlessRegistrationKeepsItsProjectAfterElevenMinutes(t *testing.T) {
	t.Parallel()
	r := newCipherMailRig(t)
	const id = "ses_mail_job_eleven_minutes"
	token := r.mint(t, id, false)
	stand := startSessionStandIn(t, r.url, id, answerDone)
	r.register(t, id, token)
	first := leaderEntry(t, r.privateRig, id).ProjectsCheckedAt
	r.dispatch.SetDown(true)
	r.at(t, r.clock.Now().Add(11*time.Minute))
	r.register(t, id, token)
	entry := leaderEntry(t, r.privateRig, id)
	if entry.ProjectsCheckedAt <= first || !slices.Equal(entry.Projects, []string{"PRIV"}) {
		t.Fatalf("personless registration after eleven minutes = %+v", entry)
	}
	item, _ := r.storeEvent(t, privEvent)
	requireFrames(t, stand.receive(t, 1), item)
}

func TestLegacyMailWaitsUntilARoleClaimSuppliesACheck(t *testing.T) {
	t.Parallel()
	for _, ownToken := range []bool{false, true} {
		t.Run(fmt.Sprintf("claims with its own token %t", ownToken), func(t *testing.T) {
			t.Parallel()
			r := newCipherMailRig(t)
			const id = "ses_mail_legacy_claiming"
			token := r.mint(t, id, true)
			stand := startSessionStandIn(t, r.url, id, answerDone)
			r.register(t, id, token)
			legacy := leaderEntry(t, r.privateRig, id)
			legacy.ProjectsCheckedAt = 0
			if err := r.deps.sessions.Put(id, legacy); err != nil {
				t.Fatal(err)
			}
			testwait.Eventually(t, "the registry's copy of the legacy entry", func() bool {
				entry, err := r.deps.sessions.Get(id)
				return err == nil && entry.ProjectsCheckedAt == 0
			})
			r.dispatch.SetRow("PRIV", projectaccesstest.Row{Visibility: "private", Owner: "other@example.com"})
			r.dispatch.SetProjectsDown(!ownToken)
			for minute := 0; minute <= 10; minute++ {
				if minute > 0 {
					r.at(t, r.clock.Now().Add(time.Minute))
					claim := func() *httptest.ResponseRecorder {
						if ownToken {
							return r.claimAs(t, token, id, "legacy-reviewer")
						}
						return r.callShared(t, http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":"legacy-reviewer"}`, id))
					}
					requireStatus(t, claim(), http.StatusOK, "the legacy entry's role claim")
					entry := leaderEntry(t, r.privateRig, id)
					if ownToken && (len(entry.Projects) != 0 || entry.ProjectsCheckedAt == 0) {
						t.Fatalf("the token's claim after Dispatch's refusal left %+v, want no project and a check time", entry)
					}
					if !ownToken && entry.ProjectsCheckedAt != 0 {
						t.Fatalf("a role claim created legacy mail time %d", entry.ProjectsCheckedAt)
					}
				}
				_, privateSeq := r.storeEvent(t, privEvent)
				marker, markerSeq := r.storeEvent(t, infraEvent)
				stand.noneBefore(t, marker)
				if ownToken {
					continue
				}
				testwait.Until(t, "the legacy entry's private mail to stay unacknowledged", func() (*natsgo.ConsumerInfo, bool) {
					info := consumerInfo(t, r.privateRig, id)
					return info, info.AckFloor.Stream < privateSeq && info.NumAckPending >= 1 && info.Delivered.Stream >= markerSeq
				})
			}
		})
	}
}
