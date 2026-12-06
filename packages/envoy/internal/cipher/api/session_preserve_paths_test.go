package api_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/projectrepos"
)

// TestTheSessionPreservationServiceIsHeldToItsProjectsRepositories keeps the exact required
// identities on real broker HTTP/enrollment/release and proxy surfaces. Dispatch's state/list
// transitions here are stand-in answers, not proof of the producer's transition protocol. The
// parent runs the separate immutable process proofs against the real Dispatch producer.
func TestTheSessionPreservationServiceIsHeldToItsProjectsRepositories(t *testing.T) {
	r := newPreservationRig(t, preservePattern)
	public := r.job(t, preservePublicJob, preserveService)
	private := r.job(t, preservePrivateJob, preserveService)
	reset := func() {
		r.dispatch.SetAdmittedAnswer(0, "")
		r.dispatch.SetAdmitted("ACME", []string{"acme/gadgets", "acme/widgets"})
	}
	cases := []struct {
		name string
		run  func(*testing.T)
	}{
		{"oneAdmittedRepositoryServed", func(t *testing.T) {
			g := r.ask(t, public, preservePush, "acme/widgets")
			r.served(t, public, g, preservePush, nil)
		}},
		{"publicNamespaceJobUsesRestrictedService", func(t *testing.T) {
			g := r.ask(t, public, preservePush, "acme/outside")
			r.refused(t, public, g, "SESSION_PRESERVE_SCOPE", http.StatusForbidden, nil)
		}},
		{"privateNamespaceReturnJobUsesRestrictedService", func(t *testing.T) {
			g := r.ask(t, private, preservePush, "acme/outside")
			r.refused(t, private, g, "SESSION_PRESERVE_SCOPE", http.StatusForbidden, nil)
		}},
		{"formerPrivateRepositoryRefusedAfterReturn", func(t *testing.T) {
			for _, c := range []caller{public, private} {
				g := r.ask(t, c, preservePush, "acme/widgets")
				r.served(t, c, g, preservePush, nil)
				r.dispatch.SetAdmitted("ACME", []string{"acme/gadgets"})
				r.refused(t, c, g, "SESSION_PRESERVE_SCOPE", http.StatusForbidden, nil)
				reset()
			}
		}},
		{"currentPublicRepositoryServedAfterReturn", func(t *testing.T) {
			r.dispatch.SetAdmitted("ACME", []string{"acme/gadgets"})
			for _, c := range []caller{public, private} {
				g := r.ask(t, c, preservePush, "acme/gadgets")
				r.served(t, c, g, preservePush, nil)
			}
		}},
		{"servedThroughClosingAndPrivate", func(t *testing.T) {
			for _, state := range []string{"closing", "private"} {
				r.dispatch.SetRow("ACME", projectaccesstest.Row{Visibility: state, Admitted: []string{"acme/widgets"}})
				g := r.ask(t, public, preservePush, "acme/widgets")
				r.served(t, public, g, preservePush, nil)
			}
		}},
		{"repositoryOfAPendingJoinRefusedUntilItIsAdmitted", func(t *testing.T) {
			r.dispatch.SetRow("ACME", projectaccesstest.Row{Visibility: "private", Resolved: []string{"acme/joining", "acme/widgets"}, Admitted: []string{"acme/widgets"}})
			listed, err := projectrepos.New(r.dispatch.URL, r.dispatch.Account, nil).Repositories(t.Context(), "ACME")
			if err != nil || !slices.Contains(listed, "acme/joining") {
				t.Fatalf("R7 discovery = %q, %v; want the pending join listed", listed, err)
			}
			g := r.ask(t, public, preservePush, "acme/joining")
			for _, state := range []string{"pending", "ready before membership write"} {
				t.Run(state, func(t *testing.T) { r.refused(t, public, g, "SESSION_PRESERVE_SCOPE", http.StatusForbidden, nil) })
			}
			r.dispatch.SetAdmitted("ACME", []string{"acme/joining", "acme/widgets"})
			r.served(t, public, g, preservePush, nil)
		}},
		{"caseVariantOfAnAdmittedRepositoryServed", func(t *testing.T) {
			r.dispatch.SetAdmitted("ACME", []string{"ACME/WIDGETS"})
			g := r.ask(t, public, preservePush, "acme/Widgets")
			r.served(t, public, g, preservePush, nil)
		}},
		{"noTargetRefused", func(t *testing.T) {
			g := r.ask(t, public, preservePush)
			r.refused(t, public, g, "SESSION_PRESERVE_SCOPE", http.StatusForbidden, nil)
		}},
		{"ownerTargetRefused", func(t *testing.T) {
			for _, name := range []string{preservePush, preserveOne} {
				g := r.ask(t, public, name, "acme")
				r.refused(t, public, g, "SESSION_PRESERVE_SCOPE", http.StatusForbidden, nil)
			}
		}},
		{"twoRepositoriesRefused", func(t *testing.T) {
			g := r.ask(t, public, preservePush, "acme/widgets", "acme/gadgets")
			r.refused(t, public, g, "SESSION_PRESERVE_SCOPE", http.StatusForbidden, nil)
		}},
		{"repositoryOutsideTheProjectRefused", func(t *testing.T) {
			for _, target := range []string{"acme/outside", "ada/proofs"} {
				g := r.ask(t, public, preservePush, target)
				r.refused(t, public, g, "SESSION_PRESERVE_SCOPE", http.StatusForbidden, nil)
			}
		}},
		{"anotherProjectsServiceRefusedThisProjectsRepository", func(t *testing.T) {
			c := r.job(t, preserveOtherJob, preserveOtherService)
			g := r.ask(t, c, preservePush, "acme/widgets")
			r.refused(t, c, g, "SESSION_PRESERVE_SCOPE", http.StatusForbidden, nil)
			g = r.ask(t, c, preservePush, "ada/proofs")
			r.served(t, c, g, preservePush, nil)
		}},
		{"installationsSourceRefused", func(t *testing.T) {
			g := r.ask(t, public, preserveStored, "acme")
			r.refused(t, public, g, "SESSION_PRESERVE_SCOPE", http.StatusForbidden, nil)
		}},
		{"nameThatIsNoGitHubProfileRefused", func(t *testing.T) {
			g := r.ask(t, public, "WORKER_TOKEN")
			r.refused(t, public, g, "SESSION_PRESERVE_SCOPE", http.StatusForbidden, nil)
		}},
		{"legacyGithubAppAnswerHeld", func(t *testing.T) {
			g, body := r.legacy(t, public, "widgets")
			before := len(r.mints(t))
			answer := r.served(t, public, g, preserveApp, body)
			if answer.Airlock != nil {
				t.Fatal("legacy answer went through the airlock")
			}
			if minted := r.mints(t)[before:]; len(minted) != 1 || !slices.Equal(minted[0].Repositories, []string{"widgets"}) {
				t.Fatalf("legacy release mint = %+v; want widgets alone", minted)
			}
			r.dispatch.SetAdmitted("ACME", []string{"acme/gadgets"})
			r.refused(t, public, g, "SESSION_PRESERVE_SCOPE", http.StatusForbidden, body)
		}},
		{"airlockReleaseHeld", func(t *testing.T) {
			for _, sibling := range []bool{false, true} {
				t.Run(map[bool]string{false: "own", true: "sibling"}[sibling], func(t *testing.T) {
					reset()
					c := r.job(t, preservePublicJob, preserveService)
					g := r.ask(t, c, preserveProxy, "acme/widgets")
					released := r.served(t, c, g, preserveProxy, nil)
					password := released.Airlock.ProxyPassword
					if sibling {
						other := r.ask(t, c, preserveProxy, "acme/gadgets")
						password = r.served(t, c, other, preserveProxy, nil).Airlock.ProxyPassword
					}
					client := r.proxyClient(t, password)
					slot := preservationSlot(t, released)
					r.dispatch.SetAdmitted("ACME", []string{"acme/gadgets"})
					r.proxyRefused(t, client, slot, "acme/widgets", "GRANT_REFUSED", http.StatusForbidden)
					reset()
					if answer, _ := r.call(t, client, slot, "acme/widgets"); answer.StatusCode != http.StatusOK {
						t.Fatalf("recovered proxy = %d", answer.StatusCode)
					}
				})
			}
		}},
		{"laterReleaseAfterTheAnswerDropsTheRepositoryRefused", func(t *testing.T) {
			g := r.ask(t, private, preservePush, "acme/widgets")
			r.served(t, private, g, preservePush, nil)
			r.dispatch.SetAdmitted("ACME", []string{"acme/gadgets"})
			r.refused(t, private, g, "SESSION_PRESERVE_SCOPE", http.StatusForbidden, nil)
		}},
		{"laterReleaseWhileTheAnswerIsUnreadableRefused", func(t *testing.T) {
			g := r.ask(t, private, preservePush, "acme/widgets")
			r.served(t, private, g, preservePush, nil)
			r.dispatch.SetAdmittedAnswer(http.StatusServiceUnavailable, `{"code":"DATABASE_UNAVAILABLE"}`)
			r.refused(t, private, g, "PROJECT_ACCESS_UNAVAILABLE", http.StatusServiceUnavailable, nil)
			reset()
			r.served(t, private, g, preservePush, nil)
		}},
		{"unreadableAnswerReleasesNothing", func(t *testing.T) {
			g := r.ask(t, public, preservePush, "acme/widgets")
			for _, body := range []string{`{"code":"DATABASE_UNAVAILABLE"}`, `{"project":"ACME","repositories":null}`, `{"project":"OTHER","repositories":["acme/widgets"]}`, `{"project":"ACME","repositories":["acme/widgets"],"repository_ids":[]}`} {
				status := http.StatusOK
				if strings.Contains(body, "DATABASE_UNAVAILABLE") {
					status = http.StatusServiceUnavailable
				}
				r.dispatch.SetAdmittedAnswer(status, body)
				r.refused(t, public, g, "PROJECT_ACCESS_UNAVAILABLE", http.StatusServiceUnavailable, nil)
			}
		}},
		{"mintRequestNamesTheOneRepository", func(t *testing.T) {
			before := len(r.mints(t))
			g := r.ask(t, public, preservePush, "acme/widgets")
			r.served(t, public, g, preservePush, nil)
			minted := r.mints(t)[before:]
			if len(minted) != 1 || minted[0].path != "/app/installations/41/access_tokens" || !slices.Equal(minted[0].Repositories, []string{"widgets"}) {
				t.Fatalf("actual GitHub mint requests = %+v; want installation 41 and exactly [widgets]", minted)
			}
		}},
		{"cachedProxyUseReauthorizesBeforeForwarding", preservationAllowedCache},
		{"cachedProxyUseOfRemovedRepositoryDoesNotForward", func(t *testing.T) {
			for _, sibling := range []bool{false, true} {
				t.Run(map[bool]string{false: "own", true: "sibling"}[sibling], func(t *testing.T) {
					preservationCachedUse(t, sibling, false)
				})
			}
		}},
		{"cachedProxyUseDuringR13OutageDoesNotForward", func(t *testing.T) {
			for _, sibling := range []bool{false, true} {
				t.Run(map[bool]string{false: "own", true: "sibling"}[sibling], func(t *testing.T) {
					preservationCachedUse(t, sibling, true)
				})
			}
		}},
		{"authorizedCachedValueIsReusedWithoutRemint", preservationAllowedCache},
		{"carriedProxyCallSurvivesRemovedRepositoryOnCacheMiss", func(t *testing.T) {
			preservationCarriedCacheMiss(t, false)
		}},
		{"carriedProxyCallSurvivesR13OutageOnCacheMiss", func(t *testing.T) {
			preservationCarriedCacheMiss(t, true)
		}},
		{"otherServicesServedAsOnMain", func(t *testing.T) {
			c := r.job(t, preserveOrdinaryJob, preserveOrdinaryService)
			r.dispatch.SetAdmittedAnswer(http.StatusServiceUnavailable, `{"code":"DATABASE_UNAVAILABLE"}`)
			before := r.dispatch.AdmittedCalls()
			for _, targets := range [][]string{nil, {"acme"}, {"acme/outside"}, {"acme/widgets", "acme/gadgets"}} {
				g := r.ask(t, c, preservePush, targets...)
				r.served(t, c, g, preservePush, nil)
			}
			g := r.ask(t, c, "WORKER_TOKEN")
			r.served(t, c, g, "WORKER_TOKEN", nil)
			g = r.ask(t, c, preserveStored, "acme")
			r.served(t, c, g, preserveStored, nil)
			if got := r.dispatch.AdmittedCalls(); got != before {
				t.Fatalf("ordinary service made %d new R13 reads", got-before)
			}
		}},
		{"malformedPatternRefusedAtLoad", func(t *testing.T) {
			for _, pattern := range []string{"legion-preserve", "legion-{key}-{key}", "legion_{key}", "Legion-{key}"} {
				if _, err := preservationConfig(t, pattern); err == nil || !strings.Contains(err.Error(), "BROKER_SESSION_PRESERVE_SERVICES") {
					t.Fatalf("Load(%q) = %v; want setting refusal", pattern, err)
				}
			}
		}},
		{"unsetSettingServesAsOnMain", func(t *testing.T) {
			unset := newPreservationRig(t, "")
			c := unset.job(t, preservePublicJob, preserveService)
			unset.dispatch.SetAdmittedAnswer(http.StatusServiceUnavailable, `{"code":"DATABASE_UNAVAILABLE"}`)
			for _, targets := range [][]string{nil, {"acme"}, {"acme/outside"}, {"acme/widgets", "acme/gadgets"}} {
				g := unset.ask(t, c, preservePush, targets...)
				unset.served(t, c, g, preservePush, nil)
			}
			if n := unset.dispatch.AdmittedCalls(); n != 0 {
				t.Fatalf("unset preservation setting made %d R13 reads", n)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { reset(); tc.run(t) })
	}
}

// TestPreservationCachedUseAuthorizesEveryUpstreamRequest warms an authorized value, retains its
// grant, token lifetime, connection and policy version, then drops admission or fails R13. The
// refusal must happen before a real upstream request; skipping only cached-use authorization
// therefore fails on forwarding, not a mint/startup/authentication failure. Both own and sibling
// fallback grants are exercised. Recovery reuses the held token rather than minting another one.
func TestPreservationCachedUseAuthorizesEveryUpstreamRequest(t *testing.T) {
	for _, sibling := range []bool{false, true} {
		for _, outage := range []bool{false, true} {
			name := map[bool]string{false: "own", true: "sibling"}[sibling] + "/" + map[bool]string{false: "removed", true: "unreadable"}[outage]
			t.Run(name, func(t *testing.T) { preservationCachedUse(t, sibling, outage) })
		}
	}
}

// preservationCachedUse is the shared real-HTTP warm-use case, including the selected sibling
// grant, held token, policy version and connection assertions. The exact case table calls this
// same body rather than replacing the real request with a fixture acknowledgement.
func preservationCachedUse(t *testing.T, sibling, outage bool) {
	t.Helper()
	r := newPreservationRig(t, preservePattern)
	c := r.job(t, preservePublicJob, preserveService)
	g := r.ask(t, c, preserveProxy, "acme/widgets")
	released := r.served(t, c, g, preserveProxy, nil)
	password := released.Airlock.ProxyPassword
	if sibling {
		other := r.ask(t, c, preserveProxy, "acme/gadgets")
		password = r.served(t, c, other, preserveProxy, nil).Airlock.ProxyPassword
	}
	slot := preservationSlot(t, released)
	client := r.proxyClient(t, password)
	version := r.machine.PolicyVersion()
	if answer, _ := r.call(t, client, slot, "acme/widgets"); answer.StatusCode != http.StatusOK {
		t.Fatalf("warm request = %d", answer.StatusCode)
	}
	minted := len(r.mints(t))
	reads := r.dispatch.AdmittedCalls()
	upstream := len(r.upstream.Requests())
	token := r.upstream.Requests()[upstream-1].Header.Get("Authorization")
	if answer, reused := r.call(t, client, slot, "acme/widgets"); answer.StatusCode != http.StatusOK || !reused {
		t.Fatalf("current-allowed cached request = %d, reused %t", answer.StatusCode, reused)
	}
	if n := len(r.mints(t)); n != minted {
		t.Fatalf("allowed cached use minted %d new tokens", n-minted)
	}
	allowedReads := r.dispatch.AdmittedCalls() - reads
	if r.upstream.Requests()[upstream].Header.Get("Authorization") != token {
		t.Fatal("allowed cached use changed the token")
	}
	if outage {
		r.dispatch.SetAdmittedAnswer(http.StatusServiceUnavailable, `{"code":"DATABASE_UNAVAILABLE"}`)
	} else {
		r.dispatch.SetAdmitted("ACME", []string{"acme/gadgets"})
	}
	before := len(r.upstream.Requests())
	answer, reused := r.call(t, client, slot, "acme/widgets")
	if seen := r.upstream.Requests(); len(seen) != before {
		t.Fatalf("forbidden warm use made %d actual upstream requests with the still-valid token: %+v", len(seen)-before, preservationForwards(seen[before:], token))
	}
	if allowedReads != 1 {
		t.Fatalf("allowed cached use made %d R13 reads; want one", allowedReads)
	}
	want, code := http.StatusForbidden, "GRANT_REFUSED"
	if outage {
		want, code = http.StatusServiceUnavailable, "GRANT_UNREADABLE"
	}
	if answer.StatusCode != want || answer.Header.Get("Cipher-Proxy-Code") != code || !reused {
		t.Fatalf("same-connection cached refusal = %d %v reused %t; want %d %s and same connection", answer.StatusCode, answer.Header, reused, want, code)
	}
	if len(r.mints(t)) != minted || r.machine.PolicyVersion() != version {
		t.Fatal("cached regression changed the mint count or policy version")
	}
	r.live(t, g)
	r.dispatch.SetAdmittedAnswer(0, "")
	r.dispatch.SetAdmitted("ACME", []string{"acme/widgets"})
	if answer, _ := r.call(t, client, slot, "acme/widgets"); answer.StatusCode != http.StatusOK {
		t.Fatalf("retry with same grant = %d", answer.StatusCode)
	}
	if len(r.mints(t)) != minted || r.upstream.Requests()[before].Header.Get("Authorization") != token {
		t.Fatal("recovery did not reuse the still-valid held token")
	}
}

// TestPreservationDoesNotChangeOtherServices covers the ordinary-service value cache during an
// R13 outage: both requests use one token, and neither makes an admitted-repositories read.
func TestPreservationDoesNotChangeOtherServices(t *testing.T) {
	r := newPreservationRig(t, preservePattern)
	c := r.job(t, preserveOrdinaryJob, preserveOrdinaryService)
	g := r.ask(t, c, preserveProxy, "acme/widgets")
	released := r.served(t, c, g, preserveProxy, nil)
	client := r.proxyClient(t, released.Airlock.ProxyPassword)
	slot := preservationSlot(t, released)
	if answer, _ := r.call(t, client, slot, "acme/widgets"); answer.StatusCode != http.StatusOK {
		t.Fatal(answer.StatusCode)
	}
	minted := len(r.mints(t))
	r.dispatch.SetAdmittedAnswer(http.StatusServiceUnavailable, `{"code":"DATABASE_UNAVAILABLE"}`)
	if answer, reused := r.call(t, client, slot, "acme/widgets"); answer.StatusCode != http.StatusOK || !reused {
		t.Fatalf("ordinary cached request = %d reused %t", answer.StatusCode, reused)
	}
	if len(r.mints(t)) != minted || r.dispatch.AdmittedCalls() != 0 {
		t.Fatal("ordinary cached use minted or read R13")
	}
}

// TestPreservationOutageLeavesTheGrantRetryable covers an absent reader as well as a read outage.
func TestPreservationOutageLeavesTheGrantRetryable(t *testing.T) {
	r := newPreservationRig(t, preservePattern)
	c := r.job(t, preservePublicJob, preserveService)
	g := r.ask(t, c, preservePush, "acme/widgets")
	reader := r.machine.Admitted
	r.machine.Admitted = nil
	r.refused(t, c, g, "PROJECT_ACCESS_UNAVAILABLE", http.StatusServiceUnavailable, nil)
	r.machine.Admitted = reader
	r.dispatch.SetAdmittedAnswer(http.StatusServiceUnavailable, `{"code":"DATABASE_UNAVAILABLE"}`)
	r.refused(t, c, g, "PROJECT_ACCESS_UNAVAILABLE", http.StatusServiceUnavailable, nil)
	r.dispatch.SetAdmittedAnswer(0, "")
	r.served(t, c, g, preservePush, nil)
}
