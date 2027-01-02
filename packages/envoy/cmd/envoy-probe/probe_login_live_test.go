package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/cmd/envoy-probe/probe"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/testnatscallout"
)

const probeAccount = "system:serviceaccount:example-ns:example-probe"

// The probe signs in at a server whose logins the auth service decides, as its session with the broker's token
// and as a service with the token of its service account. A service account that the auth service does not know is
// refused, and the session is admitted beside it.
func TestTheProbeSignsInAsASessionAndAsAService(t *testing.T) {
	t.Parallel()
	trades := ciphertokentest.NewTradeBroker(t, clock.Real())
	hub := testnatscallout.Start(t, "probe/-/*="+probeAccount, readServiceToken, func(_ testing.TB, deps *natscallout.Deps) { deps.Introspect = trades.Introspect })
	for _, row := range []struct{ slug, account, service string }{
		{"own", probeAccount, probe.LoginAdmitted},
		{"another", "system:serviceaccount:example-ns:another", probe.LoginRefused},
	} {
		t.Run(row.slug, func(t *testing.T) {
			t.Parallel()
			session := "ses_probe_login_" + row.slug
			p := startProbe(t, probeOptions{
				binary: probeBinary(t, false), listenerURL: "http://" + testport.Refused(t), natsURL: hub.URL(),
				session: session, sender: session + "_sender", role: "probe-login-" + row.slug,
				env: append(tradesWith(t, trades.Server.URL), probe.LoginNATSURLsSetting+"="+hub.URL(),
					probe.ServiceTokenFileSetting+"="+writeFile(t, "service-token", serviceToken(t, row.account))),
			})
			server := strings.TrimPrefix(hub.URL(), "nats://")
			for kind, want := range map[string]string{probe.LoginSession: probe.LoginAdmitted, probe.LoginService: row.service} {
				said := p.await(t, "the "+kind+"'s login", func(l probeLine) bool { return l.Event == "login" && l.Kind == kind })
				if said.Server != server || said.Result != want {
					t.Errorf("the %s's login is %+v, want it %s at %s", kind, said, want, server)
				}
				require(t, p.scrape(t), fmt.Sprintf(`%s{server=%q,kind=%q,result=%q}`, probe.LoginsMetric, server, kind, want), 1)
			}
		})
	}
}
