package core_test

import "github.com/sjawhar/envoy/infra/core"

// The callout goldens' keys: the auth service's user, the account whose seed signs its answers,
// and the curve key its answers are sealed to. Public keys only; their seeds were discarded.
const (
	authServiceKey = "UD5BKU3BU7COAOUCXHGXWOSLNVLL4TEXCWPJHDUQE4C47ZNOYFOZVKUN"
	calloutIssuer  = "AB2TCXFBYSIN24KFPVJARBN5CHCL4ZCV5SBWSONTZ2WYXS3XTAEK6S3G"
	calloutXKey    = "XBVCTZK3PV5Y7TBIVYTDZBP3O2YGHUUL7MMENN4DTZIREJCPGLTAF6EL"
)

func authService() core.User {
	return core.User{
		Name:      "example-auth",
		NKey:      authServiceKey,
		Publish:   &core.Rules{Allow: []string{"$SYS._INBOX.>"}},
		Subscribe: &core.Rules{Allow: []string{"$SYS.REQ.USER.AUTH"}},
		HasSeed:   true,
	}
}

// withCallout is hubShaped with the auth service's user and the callout: every static user of
// today's hub stays, so the hub serves them as before while the service admits every other client.
func withCallout() core.Authorization {
	a := hubShaped()
	a.Users = append(a.Users, authService())
	a.Callout = &core.AuthCallout{Issuer: calloutIssuer, XKey: calloutXKey, ServiceUser: "example-auth"}
	return a
}

// privateOnly is the one authorization R12 lets hold a private project: the auth service's user
// alone, with NATS's own auth-callout grant, so every client connects through the service, and no
// user stands for a client presenting no credential.
func privateOnly() core.Authorization {
	return core.Authorization{
		Users:           []core.User{authService()},
		Callout:         &core.AuthCallout{Issuer: calloutIssuer, XKey: calloutXKey, ServiceUser: "example-auth"},
		PrivateProjects: true,
	}
}

// hubShaped is an authorization in the shape a hub renders (gcp authorization): keyed users with a
// seed for the hub's own listener, Dispatch and a daemon, a pending user, and a session user with
// no seed whom a client presenting no credential becomes. Its keys are public keys only; their
// seeds were discarded when they were made.
func hubShaped() core.Authorization {
	return core.Authorization{
		Users: []core.User{
			{
				Name:    "example-hub",
				NKey:    "UCVLUXHFBITELHZUNIQG35K5PGQJIP6RX4LUG32L5I22JL7VGXKJQ4BV",
				Publish: &core.Rules{Allow: []string{"notifications.>", "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS"}, Deny: []string{"notifications.envoy.deliver.>"}},
				Subscribe: &core.Rules{Allow: []string{
					"_INBOX.>", "notifications.role.> notifications-role", "notifications.café.>",
				}},
				HasSeed: true,
			},
			{
				Name:      "example-dispatch",
				NKey:      "UAUK2YFQ7SM5YNV4VH6NPEKN3UZVY43S4JUE5767FR4CX76R7E7JTWYJ",
				Publish:   &core.Rules{Allow: []string{"notifications.dispatch.>", "$JS.API.>"}},
				Subscribe: &core.Rules{Allow: []string{"_INBOX.>"}},
				HasSeed:   true,
			},
			{
				Name:      "example-daemon",
				NKey:      "UBHS7ZOUV24G5LDHYM4H4PBRLBEYK62JIFJVBMFBRCY63D3XC45MCRKF",
				Publish:   &core.Rules{Allow: []string{"$JS.API.CONSUMER.>", "$JS.ACK.ENVOY_NOTIFICATIONS.>"}},
				Subscribe: &core.Rules{Allow: []string{"_INBOX.>"}},
				HasSeed:   true,
			},
			{Name: "example-pending", HasSeed: true},
			{
				Name:      "example-sessions",
				NKey:      "UAZUULVPMGDGSEXFS26DBYEAMLBGWFX6HKOCQGIWTDBZARXTK3VRF5W5",
				Publish:   &core.Rules{Allow: []string{"notifications.agent.>"}},
				Subscribe: &core.Rules{Allow: []string{"_INBOX.>", "notifications.envoy.deliver.*"}},
			},
		},
		NoAuthUser: "example-sessions",
	}
}
