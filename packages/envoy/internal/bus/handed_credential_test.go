package bus_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/testnatscallout"
)

func TestAHandedCredentialKeepsTheBusRules(t *testing.T) {
	t.Parallel()
	userSeed, userPublic := testnats.User(t)
	account, err := nkeys.CreateAccount()
	if err != nil {
		t.Fatalf("create account key: %v", err)
	}
	accountSeedBytes, err := account.Seed()
	if err != nil {
		t.Fatalf("account seed: %v", err)
	}
	accountSeed := string(accountSeedBytes)
	tokenFile := seedFile(t, "a.b.c\n")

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

	refusalRows := []struct {
		name   string
		cred   natscred.Credential
		want   []string
		forbid []string
	}{
		{
			name: "handed seed from file beside NATS_SERVICE_TOKEN_FILE",
			cred: natscred.Credential{
				Seed:                userSeed,
				SeedVariable:        natscred.NkeySeedFileEnvVar,
				SeedSet:             true,
				ServiceTokenFile:    tokenFile,
				ServiceTokenFileSet: true,
			},
			want:   []string{natscred.ServiceTokenFileEnvVar, natscred.NkeySeedFileEnvVar, "are both set"},
			forbid: []string{userSeed, tokenFile},
		},
		{
			name: "handed bare seed beside NATS_SERVICE_TOKEN_FILE",
			cred: natscred.Credential{
				Seed:                userSeed,
				SeedVariable:        natscred.NkeySeedEnvVar,
				SeedSet:             true,
				ServiceTokenFile:    tokenFile,
				ServiceTokenFileSet: true,
			},
			want:   []string{natscred.ServiceTokenFileEnvVar, natscred.NkeySeedEnvVar, "are both set"},
			forbid: []string{userSeed, tokenFile},
		},
		{
			name: "handed seed beside NATS_SERVICE_GOOGLE_AUDIENCE",
			cred: natscred.Credential{
				Seed:                     userSeed,
				SeedVariable:             natscred.NkeySeedFileEnvVar,
				SeedSet:                  true,
				ServiceGoogleAudience:    "envoy-nats",
				ServiceGoogleAudienceSet: true,
			},
			want:   []string{natscred.ServiceGoogleAudienceEnvVar, natscred.NkeySeedFileEnvVar, "are both set"},
			forbid: []string{userSeed},
		},
		{
			name: "both service variables",
			cred: natscred.Credential{
				ServiceTokenFile:         tokenFile,
				ServiceTokenFileSet:      true,
				ServiceGoogleAudience:    "envoy-nats",
				ServiceGoogleAudienceSet: true,
			},
			want:   []string{natscred.ServiceTokenFileEnvVar, natscred.ServiceGoogleAudienceEnvVar, "are both set"},
			forbid: []string{tokenFile},
		},
		{
			name: "invalid seed from NATS_NKEY_SEED_FILE names variable alone with no path",
			cred: natscred.Credential{
				Seed:         "not-a-valid-seed",
				SeedVariable: natscred.NkeySeedFileEnvVar,
				SeedSet:      true,
			},
			want:   []string{natscred.NkeySeedFileEnvVar + " does not hold a valid nkey seed"},
			forbid: []string{"(", ")", "not-a-valid-seed"},
		},
		{
			name: "invalid seed from NATS_NKEY_SEED names variable alone",
			cred: natscred.Credential{
				Seed:         "hunter2",
				SeedVariable: natscred.NkeySeedEnvVar,
				SeedSet:      true,
			},
			want:   []string{natscred.NkeySeedEnvVar + " does not hold a valid nkey seed"},
			forbid: []string{"hunter2"},
		},
		{
			name: "non-user seed from NATS_NKEY_SEED_FILE names variable alone with no path",
			cred: natscred.Credential{
				Seed:         accountSeed,
				SeedVariable: natscred.NkeySeedFileEnvVar,
				SeedSet:      true,
			},
			want:   []string{natscred.NkeySeedFileEnvVar + " holds an nkey seed that is not a user's"},
			forbid: []string{accountSeed, "/"},
		},
		{
			name: "empty service token file",
			cred: natscred.Credential{
				ServiceTokenFile:    "",
				ServiceTokenFileSet: true,
			},
			want: []string{natscred.ServiceTokenFileEnvVar + " is set but empty"},
		},
		{
			name: "service token file of white space alone, read as a path as the environment's is",
			cred: natscred.Credential{
				ServiceTokenFile:    "  ",
				ServiceTokenFileSet: true,
			},
			want: []string{natscred.ServiceTokenFileEnvVar, "could not be read", "no such file or directory"},
		},
		{
			name: "missing service token file",
			cred: natscred.Credential{
				ServiceTokenFile:    filepath.Join(t.TempDir(), "missing-token"),
				ServiceTokenFileSet: true,
			},
			want:   []string{natscred.ServiceTokenFileEnvVar, "could not be read"},
			forbid: []string{"missing-token"},
		},
		{
			name: "blank Google audience",
			cred: natscred.Credential{
				ServiceGoogleAudience:    " \t ",
				ServiceGoogleAudienceSet: true,
			},
			want: []string{natscred.ServiceGoogleAudienceEnvVar + " is set but empty"},
		},
	}

	for _, row := range refusalRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			checkErr := func(caller string, err error) {
				t.Helper()
				if err == nil {
					t.Fatalf("%s: succeeded, want refusal naming %v", caller, row.want)
				}
				for _, want := range row.want {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("%s: err = %q, want it to contain %q", caller, err.Error(), want)
					}
				}
				for _, forbid := range row.forbid {
					if strings.Contains(err.Error(), forbid) {
						t.Errorf("%s: err = %q, must not contain %q", caller, err.Error(), forbid)
					}
				}
			}
			_, err := bus.WithProcessCredential(row.cred)
			checkErr("WithProcessCredential", err)
		})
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
			SeedSet:      true,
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
