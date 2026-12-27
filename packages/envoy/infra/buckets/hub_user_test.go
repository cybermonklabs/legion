package buckets

import (
	"reflect"
	"strings"
	"testing"

	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/infra/core"
)

func publicKey(t *testing.T, create func() (nkeys.KeyPair, error)) string {
	t.Helper()
	pair, err := create()
	if err != nil {
		t.Fatal(err)
	}
	key, err := pair.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func TestHubUserHoldsTheGrantAloneAndTheCalloutSkipsIt(t *testing.T) {
	t.Parallel()
	key := publicKey(t, nkeys.CreateUser)
	user := HubUser(key)
	publish, subscribe := Grant()
	if user.Name != "buckets" || user.NKey != key {
		t.Fatalf("the hub user is %q with %q, want buckets with %q", user.Name, user.NKey, key)
	}
	if !reflect.DeepEqual(user.Publish, &core.Rules{Allow: publish}) {
		t.Fatalf("the hub user publishes %+v, want exactly what buckets create needs, %v", user.Publish, publish)
	}
	if !reflect.DeepEqual(user.Subscribe, &core.Rules{Allow: subscribe}) {
		t.Fatalf("the hub user subscribes %+v, want exactly buckets create's inbox, %v", user.Subscribe, subscribe)
	}

	authorization := core.Authorization{
		Users: []core.User{{
			Name:      "auth-service",
			NKey:      publicKey(t, nkeys.CreateUser),
			Publish:   &core.Rules{Allow: []string{"$SYS._INBOX.>"}},
			Subscribe: &core.Rules{Allow: []string{"$SYS.REQ.USER.AUTH"}},
		}, user},
		Callout: &core.AuthCallout{Issuer: publicKey(t, nkeys.CreateAccount), XKey: publicKey(t, nkeys.CreateCurveKeys), ServiceUser: "auth-service"},
	}
	config, err := authorization.ServerConfig(nil)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(config, "\n")
	var rendered, authUsers string
	for i, line := range lines {
		if line == "    # buckets" && i+1 < len(lines) {
			rendered = lines[i+1]
		}
		if strings.HasPrefix(line, "    auth_users: ") {
			authUsers = line
		}
	}
	if !strings.Contains(rendered, `"nkey": "`+key+`"`) || strings.Contains(rendered, `"deny"`) {
		t.Fatalf("the hub's configuration renders the buckets user as %q:\n%s", rendered, config)
	}
	for _, subject := range append(append([]string{}, publish...), subscribe...) {
		if !strings.Contains(rendered, `"`+subject+`"`) {
			t.Errorf("the rendered buckets user lacks %s: %s", subject, rendered)
		}
	}
	if !strings.Contains(authUsers, `"`+key+`"`) {
		t.Fatalf("auth_users is %q without the buckets user: the callout would judge it, and its static grant would stand for nothing", authUsers)
	}
}
