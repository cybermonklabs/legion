package bus_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natscred"
)

// A credential handed through WithCredential keeps every rule the bus applies to the environment,
// since one rule serves both: a service variable beside a seed or beside the other service
// variable is refused naming both (using the seed's variable name), an invalid or non-user seed is
// refused naming its variable alone with no file path, the service token file's path is read as it
// is set, as the environment's is, so an empty one is set but empty and one of white space alone a
// file that could not be read, a handed empty credential beside env NATS_NKEY_SEED_FILE reads none
// of the four credential variables and connects with no credential, and a handed user seed
// connects as that nkey user through Connect, ConnectOwningStream and Dial.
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

	// panicOnCredentialEnv fails the test if the bus looks up any of the four credential env vars
	// when WithCredential was given.
	panicOnCredentialEnv := func(t *testing.T) func(string) (string, bool) {
		t.Helper()
		return func(name string) (string, bool) {
			switch name {
			case natscred.NkeySeedFileEnvVar, natscred.NkeySeedEnvVar, natscred.ServiceTokenFileEnvVar, natscred.ServiceGoogleAudienceEnvVar:
				t.Errorf("bus read %s from the environment even though WithCredential was given", name)
				return "unexpected", true
			}
			return "", false
		}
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
			env := panicOnCredentialEnv(t)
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
			if client, err := bus.Connect([]string{"nats://127.0.0.1:1"}, bus.WithEnvironment(env), bus.WithCredential(row.cred)); err == nil {
				client.Close()
				t.Fatal("Connect succeeded with an unusable handed credential")
			} else {
				checkErr("Connect", err)
			}
			if client, err := bus.ConnectOwningStream([]string{"nats://127.0.0.1:1"}, bus.WithEnvironment(env), bus.WithCredential(row.cred)); err == nil {
				client.Close()
				t.Fatal("ConnectOwningStream succeeded with an unusable handed credential")
			} else {
				checkErr("ConnectOwningStream", err)
			}
			if nc, err := bus.Dial("handed-cred-refusal", []string{"nats://127.0.0.1:1"}, env, bus.WithCredential(row.cred)); err == nil {
				nc.Close()
				t.Fatal("Dial succeeded with an unusable handed credential")
			} else {
				checkErr("Dial", err)
			}
		})
	}

	t.Run("handed empty credential beside env NATS_NKEY_SEED_FILE gives no credential", func(t *testing.T) {
		t.Parallel()
		// A server with no users refuses any client that presents an nkey seed ("nkeys not
		// supported by the server"), so connecting to it proves the handed empty credential won
		// over the env lookup's NATS_NKEY_SEED_FILE and that none of the credential env vars were read.
		_, openURL := testnats.Start(t)
		env := panicOnCredentialEnv(t)

		client, err := bus.ConnectOwningStream([]string{openURL}, bus.Answered(t, bus.WithEnvironment(env), bus.WithCredential(natscred.Credential{}))...)
		if err != nil {
			t.Fatalf("ConnectOwningStream with handed empty credential: %v", err)
		}
		t.Cleanup(client.Close)
		publishOnce(t, client, "handed-empty-owning")

		nc, err := bus.Dial("handed-empty-dial", []string{openURL}, env, bus.WithCredential(natscred.Credential{}))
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

		owning, err := bus.ConnectOwningStream([]string{authURL}, bus.Answered(t, bus.WithEnvironment(env), bus.WithCredential(cred))...)
		if err != nil {
			t.Fatalf("ConnectOwningStream with handed user seed: %v", err)
		}
		t.Cleanup(owning.Close)
		publishOnce(t, owning, "handed-seed-owning")

		reader, err := bus.Connect([]string{authURL}, bus.Answered(t, bus.WithEnvironment(env), bus.WithCredential(cred))...)
		if err != nil {
			t.Fatalf("Connect with handed user seed: %v", err)
		}
		t.Cleanup(reader.Close)
		publishOnce(t, reader, "handed-seed-connect")

		dialled, err := bus.Dial("handed-seed-dial", []string{authURL}, env, bus.WithCredential(cred))
		if err != nil {
			t.Fatalf("Dial with handed user seed: %v", err)
		}
		t.Cleanup(dialled.Close)
		if !dialled.IsConnected() {
			t.Fatal("Dial with handed user seed did not connect")
		}
	})
}
