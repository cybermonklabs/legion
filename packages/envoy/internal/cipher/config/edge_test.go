package config

import (
	"slices"
	"strings"
	"testing"
)

func edgeEnv() map[string]string {
	e := validEnv()
	e["BROKER_EDGE_LISTEN_ADDR"] = "0.0.0.0:13383"
	e["BROKER_EDGE_URL"] = "https://secrets.edge.example"
	e["BROKER_EDGE_MACHINE_LOGIN_URL"] = "https://dispatch.edge.example/credentials/machine"
	return e
}

// If this test fails because it is brittle, delete it.
func TestTheEdgeAddressSharesNoPortWithTheBrokersOtherListeners(t *testing.T) {
	for _, row := range []struct {
		name, edge string
		set        map[string]string
		other      string
	}{
		{name: "the default metrics address", edge: "0.0.0.0:13382", other: "BROKER_METRICS_LISTEN_ADDR"},
		{name: "the default API address", edge: "0.0.0.0:13380", other: "BROKER_LISTEN_ADDR"},
		{name: "the default airlock address", edge: "0.0.0.0:13381", other: "BROKER_AIRLOCK_LISTEN_ADDR"},
		{name: "an airlock TLS address the deployment names", edge: "0.0.0.0:8443", set: map[string]string{"BROKER_AIRLOCK_TLS_LISTEN_ADDR": "0.0.0.0:8443"}, other: "BROKER_AIRLOCK_TLS_LISTEN_ADDR"},
		{name: "a metrics address the deployment names", edge: ":13390", set: map[string]string{"BROKER_METRICS_LISTEN_ADDR": "0.0.0.0:13390"}, other: "BROKER_METRICS_LISTEN_ADDR"},
		{name: "an API address the deployment names", edge: "127.0.0.1:8080", set: map[string]string{"BROKER_LISTEN_ADDR": "0.0.0.0:8080"}, other: "BROKER_LISTEN_ADDR"},
		{name: "the default metrics port written with a leading zero", edge: "0.0.0.0:013382", other: "BROKER_METRICS_LISTEN_ADDR"},
		{name: "the default metrics port with a leading zero beside another host", edge: "10.0.0.5:013382", other: "BROKER_METRICS_LISTEN_ADDR"},
		{name: "an API port the deployment writes with leading zeros", edge: "0.0.0.0:8080", set: map[string]string{"BROKER_LISTEN_ADDR": "0.0.0.0:008080"}, other: "BROKER_LISTEN_ADDR"},
	} {
		t.Run(row.name, func(t *testing.T) {
			e := edgeEnv()
			e["BROKER_EDGE_LISTEN_ADDR"] = row.edge
			for name, value := range row.set {
				e[name] = value
			}
			_, err := Load(env(e))
			if err == nil || !strings.Contains(err.Error(), "BROKER_EDGE_LISTEN_ADDR") || !strings.Contains(err.Error(), row.other) {
				t.Fatalf("Load(BROKER_EDGE_LISTEN_ADDR=%s) = %v, want a refusal naming BROKER_EDGE_LISTEN_ADDR and %s", row.edge, err, row.other)
			}
		})
	}
	cfg, err := Load(env(edgeEnv()))
	if err != nil || cfg.EdgeListenAddr != "0.0.0.0:13383" {
		t.Fatalf("Load(BROKER_EDGE_LISTEN_ADDR=0.0.0.0:13383) = (%q, %v), want the edge on 0.0.0.0:13383", cfg.EdgeListenAddr, err)
	}
	for _, zero := range []string{"0", "00"} {
		e := edgeEnv()
		e["BROKER_LISTEN_ADDR"], e["BROKER_METRICS_LISTEN_ADDR"], e["BROKER_EDGE_LISTEN_ADDR"] = "127.0.0.1:"+zero, "127.0.0.1:"+zero, "127.0.0.1:"+zero
		if _, err := Load(env(e)); err != nil {
			t.Fatalf("Load with every listener on port %s = %v, want it to load", zero, err)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheEdgeSettingsAreAllThreeOrNone(t *testing.T) {
	settings := []string{"BROKER_EDGE_LISTEN_ADDR", "BROKER_EDGE_URL", "BROKER_EDGE_MACHINE_LOGIN_URL"}
	for _, missing := range settings {
		e := edgeEnv()
		delete(e, missing)
		_, err := Load(env(e))
		if err == nil || !strings.Contains(err.Error(), "missing "+missing) {
			t.Errorf("Load without %s = %v, want a refusal naming it missing", missing, err)
		}
	}
	for _, set := range settings {
		e := validEnv()
		e[set] = edgeEnv()[set]
		_, err := Load(env(e))
		if err == nil {
			t.Errorf("Load with %s alone loaded, want a refusal naming the other two", set)
			continue
		}
		for _, other := range settings {
			if other != set && !strings.Contains(err.Error(), other) {
				t.Errorf("Load with %s alone = %v, want it to name %s missing", set, err, other)
			}
		}
	}
	cfg, err := Load(env(validEnv()))
	if err != nil || cfg.EdgeListenAddr != "" || cfg.EdgeURL != "" || cfg.EdgeMachineLoginURL != "" {
		t.Fatalf("Load with no edge setting = (%+v, %v), want a broker with no edge", cfg, err)
	}
	cfg, err = Load(env(edgeEnv()))
	if err != nil || cfg.EdgeURL != "https://secrets.edge.example" || cfg.EdgeMachineLoginURL != "https://dispatch.edge.example/credentials/machine" {
		t.Fatalf("Load with the edge = (%q, %q, %v), want both URLs as given", cfg.EdgeURL, cfg.EdgeMachineLoginURL, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheEdgeSettingsAreHeldToTheirForm(t *testing.T) {
	for _, row := range []struct {
		name    string
		set     map[string]string
		unset   []string
		refusal string
	}{
		{name: "an edge URL with a path", set: map[string]string{"BROKER_EDGE_URL": "https://secrets.edge.example/v1"}, refusal: "BROKER_EDGE_URL"},
		{name: "an edge URL with no scheme", set: map[string]string{"BROKER_EDGE_URL": "secrets.edge.example"}, refusal: "BROKER_EDGE_URL"},
		{name: "an edge URL of another scheme", set: map[string]string{"BROKER_EDGE_URL": "ftp://secrets.edge.example"}, refusal: "BROKER_EDGE_URL"},
		{name: "the public URL as the edge URL", set: map[string]string{"BROKER_EDGE_URL": "https://secrets.internal.example"}, refusal: "BROKER_PUBLIC_URL"},
		{name: "the public URL with its default port as the edge URL", set: map[string]string{"BROKER_EDGE_URL": "https://secrets.internal.example:443"}, refusal: "BROKER_PUBLIC_URL"},
		{name: "the public URL in capitals with its default port as the edge URL", set: map[string]string{"BROKER_EDGE_URL": "HTTPS://SECRETS.INTERNAL.EXAMPLE:443"}, refusal: "BROKER_PUBLIC_URL"},
		{name: "a public URL naming the edge URL's default port", set: map[string]string{"BROKER_PUBLIC_URL": "https://secrets.edge.example:443"}, refusal: "BROKER_PUBLIC_URL"},
		{name: "an http public URL and its default port as the edge URL", set: map[string]string{"BROKER_PUBLIC_URL": "http://secrets.internal.example", "BROKER_EDGE_URL": "http://secrets.internal.example:80"}, refusal: "BROKER_PUBLIC_URL"},
		{name: "a relative edge page", set: map[string]string{"BROKER_EDGE_MACHINE_LOGIN_URL": "/credentials/machine"}, refusal: "BROKER_EDGE_MACHINE_LOGIN_URL"},
		{name: "an edge address with no port", set: map[string]string{"BROKER_EDGE_LISTEN_ADDR": "0.0.0.0"}, refusal: "BROKER_EDGE_LISTEN_ADDR"},
		{name: "an edge port with a sign", set: map[string]string{"BROKER_EDGE_LISTEN_ADDR": "0.0.0.0:+13383"}, refusal: "BROKER_EDGE_LISTEN_ADDR"},
		{name: "an edge port named as a service", set: map[string]string{"BROKER_EDGE_LISTEN_ADDR": "0.0.0.0:https"}, refusal: "BROKER_EDGE_LISTEN_ADDR"},
		{name: "an edge port past 65535", set: map[string]string{"BROKER_EDGE_LISTEN_ADDR": "0.0.0.0:78919"}, refusal: "BROKER_EDGE_LISTEN_ADDR"},
		{name: "no device grant", unset: []string{"BROKER_MACHINE_LOGIN_URL"}, refusal: "BROKER_MACHINE_LOGIN_URL"},
		{name: "sign-in off", set: map[string]string{"BROKER_SIGNIN": "off"}, unset: signInSettings, refusal: "BROKER_SIGNIN_DOMAIN"},
	} {
		t.Run(row.name, func(t *testing.T) {
			e := edgeEnv()
			for _, name := range row.unset {
				delete(e, name)
			}
			for name, value := range row.set {
				e[name] = value
			}
			_, err := Load(env(e))
			if err == nil || !strings.Contains(err.Error(), row.refusal) {
				t.Fatalf("Load with %s = %v, want a refusal naming %s", row.name, err, row.refusal)
			}
		})
	}
	for _, edgeURL := range []string{"https://secrets.internal.example:8443", "http://secrets.internal.example"} {
		e := edgeEnv()
		e["BROKER_EDGE_URL"] = edgeURL
		if _, err := Load(env(e)); err != nil {
			t.Errorf("Load(BROKER_EDGE_URL=%s) beside BROKER_PUBLIC_URL=https://secrets.internal.example = %v, want it to load: it is another origin", edgeURL, err)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheEdgeReadsTheWorkspaceDomains(t *testing.T) {
	e := edgeEnv()
	e["BROKER_SIGNIN_WORKSPACE_DOMAINS"] = " second.example, bücher.example ,third.example "
	cfg, err := Load(env(e))
	if want := []string{"second.example", "xn--bcher-kva.example", "third.example"}; err != nil || !slices.Equal(cfg.SignInWorkspaceDomains, want) {
		t.Fatalf("Load(BROKER_SIGNIN_WORKSPACE_DOMAINS) = (%q, %v), want %q", cfg.SignInWorkspaceDomains, err, want)
	}
	for _, row := range []struct{ value, refusal string }{
		{"second.example,,third.example", "entry 2 of 3 is empty"},
		{"Second.example", "entry 1 of 1"},
		{"second..example", "entry 1 of 1"},
		{"second.example," + strings.Repeat(strings.Repeat("a", 63)+".", 4) + "com", "entry 2 of 2 must be a lowercase domain name such as example.com; got a value of 259 characters"},
	} {
		e := edgeEnv()
		e["BROKER_SIGNIN_WORKSPACE_DOMAINS"] = row.value
		if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_SIGNIN_WORKSPACE_DOMAINS") || !strings.Contains(err.Error(), row.refusal) {
			t.Errorf("Load(BROKER_SIGNIN_WORKSPACE_DOMAINS=%q) = %v, want a refusal naming the setting and %q", row.value, err, row.refusal)
		}
	}
	off := signInOffEnv()
	off["BROKER_SIGNIN_WORKSPACE_DOMAINS"] = "second.example"
	if _, err := Load(env(off)); err == nil || !strings.Contains(err.Error(), "BROKER_SIGNIN_WORKSPACE_DOMAINS") {
		t.Fatalf("Load(BROKER_SIGNIN=off, BROKER_SIGNIN_WORKSPACE_DOMAINS) = %v, want a refusal naming it", err)
	}
}

func TestTheMainDomainIsConvertedAsItIsWritten(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, written, want string }{
		{"small-letters", "example.com", "example.com"},
		{"capitals", "Example.COM", "example.com"},
		{"international-capitals", "BÜCHER.example", "xn--bcher-kva.example"},
		{"dotted-capital-i", "exİt.example", "xn--exit-swc.example"},
		{"refused-by-the-conversion", "xn--Example-.com", "xn--example-.com"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := validEnv()
			e["BROKER_SIGNIN_DOMAIN"], e["BROKER_SIGNIN_WORKSPACE_DOMAINS"] = row.written, "second.example"
			cfg, err := Load(env(e))
			if err != nil {
				t.Fatal(err)
			}
			if got, want := cfg.WorkspaceDomains(), []string{row.want, "second.example"}; !slices.Equal(got, want) {
				t.Fatalf("the domains of BROKER_SIGNIN_DOMAIN=%s are %q, want %q", row.written, got, want)
			}
		})
	}
}
