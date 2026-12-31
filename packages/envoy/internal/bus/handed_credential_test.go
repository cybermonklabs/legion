package bus_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
	"github.com/cybermonklabs/legion/packages/envoy/testnatscallout"
)

func TestAHandedCredentialKeepsTheBusRules(t *testing.T) {
	t.Parallel()
	userSeed, userPublic := testnats.User(t)

	panicOnCredentialEnv := func(t *testing.T) func(string) (string, bool) {
		t.Helper()
		return func(name string) (string, bool) {
			switch name {
			case natscred.NkeySeedFileEnvVar, natscred.NkeySeedEnvVar, natscred.ServiceTokenFileEnvVar, natscred.ServiceGoogleAudienceEnvVar:
				t.Errorf("bus read %s from the environment even though WithProcessCredential was given", name)
				return "unexpected", true
			}
			return "", false
		}
	}

	handed := func(t *testing.T, c natscred.Credential) bus.DialOption {
		t.Helper()
		option, err := bus.WithProcessCredential(c)
		if err != nil {
			t.Fatalf("read the handed credential: %v", err)
		}
		return option
	}

	t.Run("handed empty credential beside env NATS_NKEY_SEED_FILE gives no credential", func(t *testing.T) {
		t.Parallel()
		_, openURL := testnats.Start(t)
		env := panicOnCredentialEnv(t)

		client, err := bus.ConnectOwningStream([]string{openURL}, bus.Answered(t, bus.WithEnvironment(env), handed(t, natscred.Credential{}))...)
		if err != nil {
			t.Fatalf("ConnectOwningStream with handed empty credential: %v", err)
		}
		t.Cleanup(client.Close)
		publishOnce(t, client, "handed-empty-owning")

		reader, err := bus.Connect([]string{openURL}, bus.Answered(t, bus.WithEnvironment(env), handed(t, natscred.Credential{}))...)
		if err != nil {
			t.Fatalf("Connect with handed empty credential: %v", err)
		}
		t.Cleanup(reader.Close)
		publishOnce(t, reader, "handed-empty-connect")

		nc, err := bus.Dial("handed-empty-dial", []string{openURL}, env, handed(t, natscred.Credential{}))
		if err != nil {
			t.Fatalf("Dial with handed empty credential: %v", err)
		}
		t.Cleanup(nc.Close)
		if !nc.IsConnected() {
			t.Fatal("Dial with handed empty credential did not connect")
		}
	})

	t.Run("handed user seed connects as that nkey user", func(t *testing.T) {
		t.Parallel()
		authURL := testnats.StartNkeyAuthorized(t, userPublic)
		env := panicOnCredentialEnv(t)
		cred := natscred.Credential{
			Seed:         userSeed,
			SeedVariable: natscred.NkeySeedFileEnvVar,
		}

		owning, err := bus.ConnectOwningStream([]string{authURL}, bus.Answered(t, bus.WithEnvironment(env), handed(t, cred))...)
		if err != nil {
			t.Fatalf("ConnectOwningStream with handed user seed: %v", err)
		}
		t.Cleanup(owning.Close)
		publishOnce(t, owning, "handed-seed-owning")

		reader, err := bus.Connect([]string{authURL}, bus.Answered(t, bus.WithEnvironment(env), handed(t, cred))...)
		if err != nil {
			t.Fatalf("Connect with handed user seed: %v", err)
		}
		t.Cleanup(reader.Close)
		publishOnce(t, reader, "handed-seed-connect")

		dialled, err := bus.Dial("handed-seed-dial", []string{authURL}, env, handed(t, cred))
		if err != nil {
			t.Fatalf("Dial with handed user seed: %v", err)
		}
		t.Cleanup(dialled.Close)
		if !dialled.IsConnected() {
			t.Fatal("Dial with handed user seed did not connect")
		}
	})

	t.Run("handed service token connects without reading the environment", func(t *testing.T) {
		t.Parallel()
		const account = "system:serviceaccount:example-ns:example-listener"
		issued := time.Now().Truncate(time.Second)
		token, file := testnatscallout.ServiceToken(t, account, issued)
		_, natsURL := testnats.StartConfig(t, fmt.Sprintf("authorization { users = [{ user: %q, password: %q }] }\n", natscred.ServiceUser, token), []string{"-js"}, false)
		env := panicOnCredentialEnv(t)
		cred := natscred.Credential{ServiceTokenFile: file, ServiceTokenFileSet: true}

		owning, err := bus.ConnectOwningStream([]string{natsURL}, bus.Answered(t, bus.WithEnvironment(env), handed(t, cred))...)
		if err != nil {
			t.Fatalf("ConnectOwningStream with handed service token: %v", err)
		}
		t.Cleanup(owning.Close)
		publishOnce(t, owning, "handed-service-owning")

		reader, err := bus.Connect([]string{natsURL}, bus.Answered(t, bus.WithEnvironment(env), handed(t, cred))...)
		if err != nil {
			t.Fatalf("Connect with handed service token: %v", err)
		}
		t.Cleanup(reader.Close)
		publishOnce(t, reader, "handed-service-connect")

		dialled, err := bus.Dial("handed-service-dial", []string{natsURL}, env, handed(t, cred))
		if err != nil {
			t.Fatalf("Dial with handed service token: %v", err)
		}
		t.Cleanup(dialled.Close)
		if err := dialled.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush with handed service token: %v", err)
		}
	})
}
