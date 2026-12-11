package buckets

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fixtureenv"
	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natscred"
)

// `create --break-glass` runs as a listener's NATS user: here one holding exactly the grant the hub
// renders for the in-cluster gke listener (core.ListenerHostPermissions), which receives its
// replies on the default _INBOX. prefix. It creates the missing session bucket with the stream
// configuration the copied buckets take (the same configuration the watcher makes through
// bus.CopiedBucketConfig on a server of its own), sends the bucket's stream reads and one create and
// no update or delete, opens no hold, and logs one line naming the operator, the server, the
// bucket and break-glass. The control is the same user's run without the flag, which is a usage
// error (it needs the hold's flags) and creates nothing.
func TestBreakGlassCreatesAMissingBucketAsAListenersUser(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	stream := "KV_" + bus.SessionBucket
	// The copied bucket's configuration, on a server of its own.
	_, referenceURI := testnats.Start(t)
	_, referenceJS := jetStream(t, referenceURI)
	config, _ := bus.CopiedBucketConfig(bus.SessionBucket, 1)
	if _, err := referenceJS.CreateKeyValue(&config); err != nil {
		t.Fatalf("create the reference bucket: %v", err)
	}
	reference, err := referenceJS.StreamInfo(stream)
	if err != nil {
		t.Fatalf("read the reference stream: %v", err)
	}

	uri, _, seed := listenerUserServer(t)
	listenerKP, err := nkeys.FromSeed([]byte(seed))
	if err != nil {
		t.Fatalf("parse listener seed: %v", err)
	}
	listenerPublic, err := listenerKP.PublicKey()
	if err != nil {
		t.Fatalf("listener public key: %v", err)
	}
	t.Setenv("NATS_NKEY_SEED", seed)
	watcher, js := jetStream(t, uri)
	requests := watchStreamRequests(t, watcher)

	code, stdout, stderr := runCommand(t, noHold(t), "create", "--bucket", bus.SessionBucket, "--nats", uri)
	if code != 2 || !strings.Contains(stderr, "--broker-url is required") {
		t.Fatalf("control: create as a listener's user without --break-glass = %d, want the usage error\n%s%s", code, stdout, stderr)
	}
	if _, err := js.StreamInfo(stream); !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("control: the create without --break-glass made %s: %v", stream, err)
	}
	requests.take(t)

	resends := recordResends(t)
	code, stdout, stderr = runCommand(t, noHold(t), "create", "--break-glass", "--operator", "operator@example.com", "--bucket", bus.SessionBucket, "--nats", uri)
	if code != 0 || stdout != "created "+bus.SessionBucket+" (1 copies)\n" {
		t.Fatalf("create --break-glass as a listener's user = %d\n%s%s", code, stdout, stderr)
	}
	logged := strings.Split(strings.TrimSuffix(stderr, "\n"), "\n")
	if len(logged) != 1 || !strings.Contains(logged[0], "break-glass") || !strings.Contains(logged[0], "operator operator@example.com") ||
		!strings.Contains(logged[0], " "+bus.SessionBucket+" ") || !strings.Contains(logged[0], " on "+uri+",") ||
		!strings.Contains(logged[0], "as the environment's NATS nkey user "+strconv.Quote(listenerPublic)) {
		t.Fatalf("create --break-glass logged %q, want one line naming break-glass, the operator, the bucket, the server and nkey user %s", stderr, listenerPublic)
	}
	if strings.Contains(stdout+stderr, seed) {
		t.Fatalf("create --break-glass printed the nkey seed\n%s%s", stdout, stderr)
	}
	// The run's read, the create's own lookup (bus.CreateMissingCopiedBucket), the create, the
	// lookup after it, which waits for the member to apply the create, and the handle open, each
	// counted once however often the bus sent it (distinctSends).
	if got, want := distinctSends(t, requests.take(t), resends), []string{"INFO." + stream, "INFO." + stream, "CREATE." + stream, "INFO." + stream, "INFO." + stream}; !slices.Equal(got, want) {
		t.Fatalf("create --break-glass sent %v to the bucket's stream, want %v", got, want)
	}
	created, err := js.StreamInfo(stream)
	if err != nil {
		t.Fatalf("read the stream create --break-glass made: %v", err)
	}
	if !reflect.DeepEqual(created.Config, reference.Config) {
		t.Fatalf("create --break-glass made %+v\nthe copied bucket's configuration is %+v", created.Config, reference.Config)
	}

	t.Run("NATS_NKEY_SEED_FILE logs the public nkey user and never the seed", func(t *testing.T) {
		seedFile := filepath.Join(t.TempDir(), "listener.seed")
		if err := os.WriteFile(seedFile, []byte(seed+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		fixtureenv.Unset(t, bus.NkeySeedEnvVar)
		t.Setenv("NATS_NKEY_SEED_FILE", seedFile)
		code, stdout, stderr := runCommand(t, noHold(t), "create", "--break-glass", "--operator", "operator@example.com", "--bucket", bus.InterestBucket, "--nats", uri)
		if code != 0 || stdout != "created "+bus.InterestBucket+" (1 copies)\n" {
			t.Fatalf("create --break-glass with NATS_NKEY_SEED_FILE = %d\n%s%s", code, stdout, stderr)
		}
		if !strings.Contains(stderr, "as the environment's NATS nkey user "+strconv.Quote(listenerPublic)) {
			t.Fatalf("create --break-glass with NATS_NKEY_SEED_FILE logged %q, want nkey user %s", stderr, listenerPublic)
		}
		if strings.Contains(stdout+stderr, seed) {
			t.Fatalf("create --break-glass with NATS_NKEY_SEED_FILE printed the seed\n%s%s", stdout, stderr)
		}
	})
}

// On a hub with another client connected (a running listener), `create --break-glass` takes no
// writer proof and no --connz, creates each missing bucket, leaves each existing one as it is,
// and exits 0.
func TestBreakGlassCreatesAMissingBucketWithAnotherClientConnected(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	uri, _, seed := listenerUserServer(t)
	listener, err := testnats.ConnectSeed(t, uri, seed, natsgo.Name("envoy-listener"))
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(listener.Close)
	_, js := jetStream(t, uri)
	config, _ := bus.CopiedBucketConfig(bus.InterestBucket, 1)
	if _, err := js.CreateKeyValue(&config); err != nil {
		t.Fatalf("create the existing bucket: %v", err)
	}
	t.Setenv("NATS_NKEY_SEED", seed)

	code, stdout, stderr := runCommand(t, noHold(t), "create", "--break-glass", "--operator", "operator@example.com",
		"--bucket", bus.InterestBucket, "--bucket", bus.SessionBucket, "--nats", uri)
	if code != 0 || stdout != bus.InterestBucket+" exists; left as it is\ncreated "+bus.SessionBucket+" (1 copies)\n" {
		t.Fatalf("create --break-glass with another client connected = %d\n%s%s", code, stdout, stderr)
	}
	if _, err := js.StreamInfo("KV_" + bus.SessionBucket); err != nil {
		t.Fatalf("read the created bucket: %v", err)
	}
	if !strings.Contains(stderr, "break-glass: operator operator@example.com creates "+bus.SessionBucket+" on "+uri+",") {
		t.Fatalf("create --break-glass logged %q, want a line naming break-glass, operator, bucket and hub", stderr)
	}
}

// A break-glass create only creates. With the session bucket there, holding a key, it changes
// nothing and exits 0, sending the bucket's stream one read and nothing else; with a missing
// bucket named beside it, it creates only the missing one and leaves the existing bucket as it
// was: the same stream, configuration, messages and key. --break-glass with recreate is refused as
// a usage error before it connects, and sends the stream nothing.
func TestBreakGlassLeavesExistingBucketsAsTheyAre(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	uri, _, seed := listenerUserServer(t)
	watcher, js := jetStream(t, uri)
	config, _ := bus.CopiedBucketConfig(bus.SessionBucket, 1)
	kv, err := js.CreateKeyValue(&config)
	if err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	if _, err := kv.Put("session-1", []byte("held")); err != nil {
		t.Fatalf("write a key: %v", err)
	}
	stream, missing := "KV_"+bus.SessionBucket, "KV_"+bus.RoleClaimBucket
	before, err := js.StreamInfo(stream)
	if err != nil {
		t.Fatalf("read the bucket: %v", err)
	}
	t.Setenv("NATS_NKEY_SEED", seed)
	requests := watchStreamRequests(t, watcher)

	for _, c := range []struct {
		name    string
		args    []string
		code    int
		says    string
		created bool
		sent    []string
	}{
		{"create of the bucket that exists", []string{"create", "--break-glass", "--operator", "op", "--bucket", bus.SessionBucket},
			0, "nothing to create", false, []string{"INFO." + stream}},
		{"recreate", []string{"recreate", "--break-glass", "--operator", "op", "--bucket", bus.SessionBucket},
			2, "--break-glass is create's alone", false, nil},
		{"--break-glass before recreate", []string{"--break-glass", "recreate", "--operator", "op", "--bucket", bus.SessionBucket},
			2, "usage: envoy-infra buckets", false, nil},
		{"create of a missing bucket beside it", []string{"create", "--break-glass", "--operator", "op", "--bucket", bus.RoleClaimBucket, "--bucket", bus.SessionBucket},
			0, bus.SessionBucket + " exists; left as it is", true, []string{"INFO." + missing, "INFO." + stream, "INFO." + missing, "CREATE." + missing, "INFO." + missing, "INFO." + missing}},
	} {
		t.Run(c.name, func(t *testing.T) {
			requests.take(t) // the test's own reads of the streams, after the run before
			resends := recordResends(t)
			code, stdout, stderr := runCommand(t, noHold(t), append(c.args, "--nats", uri)...)
			if code != c.code || !strings.Contains(stdout+stderr, c.says) || strings.Contains(stdout, "created") != c.created {
				t.Fatalf("%v = %d, want %d saying %q (created=%t)\n%s%s", c.args, code, c.code, c.says, c.created, stdout, stderr)
			}
			if got := distinctSends(t, requests.take(t), resends); !slices.Equal(got, c.sent) {
				t.Fatalf("%v sent %v to the buckets' streams, want %v", c.args, got, c.sent)
			}
			after, err := js.StreamInfo(stream)
			if err != nil || !after.Created.Equal(before.Created) || !reflect.DeepEqual(after.Config, before.Config) ||
				after.State.Msgs != before.State.Msgs || after.State.LastSeq != before.State.LastSeq {
				t.Fatalf("%s after the run: %v, %+v; want it as it was, %+v", stream, err, after, before)
			}
			if entry, err := kv.Get("session-1"); err != nil || string(entry.Value()) != "held" {
				t.Fatalf("the key after the run: %v, %v", entry, err)
			}
			_, missingErr := js.StreamInfo(missing)
			if c.created && missingErr != nil {
				t.Fatalf("the run did not make %s: %v", missing, missingErr)
			}
			if !c.created && !errors.Is(missingErr, natsgo.ErrStreamNotFound) {
				t.Fatalf("the run made %s: %v", missing, missingErr)
			}
		})
	}
}

// --break-glass is refused as a usage error, before anything connects, where it is misused: on
// recreate, restore or backup, beside a hold flag it would leave doing nothing, without --operator
// or with one that spans lines, without a --bucket, or with no one --nats; and --operator is
// refused without it. The URL names no server, so a run that went on would fail to connect, with 1.
func TestBreakGlassIsRefusedWhereItIsMisused(t *testing.T) {
	const nowhere = "nats://127.0.0.1:1"
	for _, c := range []struct {
		args []string
		says string
	}{
		{[]string{"recreate", "--break-glass", "--operator", "op", "--bucket", bus.SessionBucket, "--nats", nowhere}, "--break-glass is create's alone"},
		{[]string{"restore", "--break-glass", "--operator", "op", "--bucket", bus.SessionBucket, "--nats", nowhere}, "--break-glass is create's alone"},
		{[]string{"backup", "--break-glass", "--operator", "op", "--bucket", bus.SessionBucket, "--nats", nowhere}, "--break-glass is create's alone"},
		{[]string{"create", "--break-glass", "--operator", "op", "--bucket", bus.SessionBucket, "--nats", nowhere, "--hold", "h"}, "so --hold would do nothing"},
		{[]string{"create", "--break-glass", "--operator", "op", "--bucket", bus.SessionBucket, "--nats", nowhere, "--broker-url", "https://b", "--reason", "r"}, "so --broker-url and --reason would do nothing"},
		{[]string{"create", "--break-glass", "--bucket", bus.SessionBucket, "--nats", nowhere}, "--break-glass needs --operator"},
		{[]string{"create", "--break-glass", "--operator", " ", "--bucket", bus.SessionBucket, "--nats", nowhere}, "--break-glass needs --operator"},
		{[]string{"create", "--break-glass", "--operator", "op\nenvoy-infra buckets: forged", "--bucket", bus.SessionBucket, "--nats", nowhere}, "--break-glass needs --operator"},
		{[]string{"create", "--break-glass", "--operator", "op", "--nats", nowhere}, "--break-glass needs each missing --bucket"},
		{[]string{"create", "--break-glass", "--operator", "op", "--bucket", bus.SessionBucket}, "--break-glass needs one --nats"},
		{[]string{"create", "--operator", "op", "--bucket", bus.SessionBucket, "--nats", nowhere}, "--operator names who runs a --break-glass create"},
	} {
		code, stdout, stderr := runCommand(t, noHold(t), c.args...)
		if code != 2 || !strings.Contains(stderr, c.says) {
			t.Errorf("%q = %d, want the usage error %q\n%s%s", c.args, code, c.says, stdout, stderr)
		}
	}
}

// breakGlassName is the name a break-glass run's connection gives the hub (bus.WithName).
const breakGlassName = "envoy-infra-buckets-break-glass"

// breakGlassConnected reports whether server took a connection of a break-glass run since it
// started, open or closed.
func breakGlassConnected(t *testing.T, server *testnats.Server) bool {
	t.Helper()
	return slices.ContainsFunc(server.Connections(t), func(c *natsserver.ConnInfo) bool { return c.Name == breakGlassName })
}

// `create --break-glass` refuses a platform token before it connects: with NATS_SERVICE_TOKEN_FILE
// or NATS_SERVICE_GOOGLE_AUDIENCE set (the variables through which bus.WithEnvironment takes one) it
// exits 1 naming the variable, and with a --nats URL whose user info names a service's user,
// service or stepdown, beside a password (which nats.go sends in its CONNECT, and the auth service
// reads as that user and its token) it exits 1 saying so, naming the hub without the user info and
// printing no part of the password; either way the hub takes no connection of the run, and no
// bucket is made. The hub admits the token as user service and as user stepdown with every
// subject, as a hub beside the auth service admits the operator's token under the held grant, which
// holds the copied buckets' create; the Google identity token comes from the test's own metadata
// server, which mints the same token. The controls are the same run with neither variable set and
// no user info, which connects as the hub's credential-less user and creates the bucket, and a run
// whose URL's user info names a user of the hub's that is no service's, which connects as that user
// and creates another bucket.
func TestBreakGlassRefusesAPlatformToken(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	fixtureenv.Unset(t, "NATS_NKEY_SEED_FILE", bus.NkeySeedEnvVar, bus.ServiceTokenFileEnvVar, bus.ServiceGoogleAudienceEnvVar)
	const token = "breakglassplatformtoken"
	const operatorUser = "example-operator"
	// The user's secret is made at run time: the hub configuration below and the URL read the same.
	operatorSecret := strings.Repeat("o", 24)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Metadata-Flavor", "Google")
		if r.URL.Path != "/computeMetadata/v1/instance/service-accounts/default/identity" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, token)
	}))
	t.Cleanup(metadata.Close)
	t.Setenv(googleidentity.MetadataHostVar, strings.TrimPrefix(metadata.URL, "http://"))
	_, watcher := testnats.User(t)
	config := fmt.Sprintf("jetstream {}\nauthorization {\n  users = [\n    { user: %q, password: %q },\n    { user: %q, password: %q },\n    { user: %q, password: %q },\n    { nkey: %q }\n  ]\n}\nno_auth_user: %q\n",
		natscred.ServiceUser, token, natscred.StepDownUser, token, operatorUser, operatorSecret, watcher, watcher)
	server, uri := testnats.StartConfig(t, config, []string{"-js"}, true)
	_, js := jetStream(t, uri)
	stream := "KV_" + bus.SessionBucket
	breakGlass := []string{"create", "--break-glass", "--operator", "op", "--bucket", bus.SessionBucket, "--nats", uri}
	withUser := func(user, password string) string {
		parsed, err := url.Parse(uri)
		if err != nil {
			t.Fatal(err)
		}
		parsed.User = url.UserPassword(user, password)
		return parsed.String()
	}

	for _, c := range []struct{ variable, value string }{
		{bus.ServiceTokenFileEnvVar, tokenFile},
		{bus.ServiceGoogleAudienceEnvVar, "envoy-nats"},
	} {
		t.Run(c.variable, func(t *testing.T) {
			t.Setenv(c.variable, c.value)
			code, stdout, stderr := runCommand(t, noHold(t), breakGlass...)
			if code != 1 || !strings.Contains(stderr, "refused: the environment sets "+c.variable+", through which the run would present a platform token") {
				t.Fatalf("create --break-glass with %s set = %d, want 1 naming it\n%s%s", c.variable, code, stdout, stderr)
			}
			if breakGlassConnected(t, server) {
				t.Fatalf("create --break-glass with %s set connected to the hub\n%s%s", c.variable, stdout, stderr)
			}
			if _, err := js.StreamInfo(stream); !errors.Is(err, natsgo.ErrStreamNotFound) {
				t.Fatalf("create --break-glass with %s set made %s: %v", c.variable, stream, err)
			}
		})
	}

	for _, user := range []string{natscred.ServiceUser, natscred.StepDownUser} {
		t.Run("a --nats URL whose user info names user "+user, func(t *testing.T) {
			code, stdout, stderr := runCommand(t, noHold(t), "create", "--break-glass", "--operator", "op", "--bucket", bus.SessionBucket, "--nats", withUser(user, token))
			if code != 1 || !strings.Contains(stderr, "refused: the user info of --nats "+uri+" names a service user, through which the run would present a platform token") {
				t.Fatalf("create --break-glass with user info %s:<token> = %d, want 1 saying the user info names a service user\n%s%s", user, code, stdout, stderr)
			}
			if strings.Contains(stdout+stderr, token) {
				t.Fatalf("create --break-glass with user info %s:<token> printed the password\n%s%s", user, stdout, stderr)
			}
			if breakGlassConnected(t, server) {
				t.Fatalf("create --break-glass with user info %s:<token> connected to the hub\n%s%s", user, stdout, stderr)
			}
			if _, err := js.StreamInfo(stream); !errors.Is(err, natsgo.ErrStreamNotFound) {
				t.Fatalf("create --break-glass with user info %s:<token> made %s: %v", user, stream, err)
			}
		})
	}

	code, stdout, stderr := runCommand(t, noHold(t), breakGlass...)
	if code != 0 || stdout != "created "+bus.SessionBucket+" (1 copies)\n" || !breakGlassConnected(t, server) {
		t.Fatalf("control: create --break-glass with neither variable set = %d\n%s%s", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "with no NATS credential") {
		t.Fatalf("control: create --break-glass with no credential logged %q, want \"with no NATS credential\"", stderr)
	}

	code, stdout, stderr = runCommand(t, noHold(t), "create", "--break-glass", "--operator", "op", "--bucket", bus.InterestBucket, "--nats", withUser(operatorUser, operatorSecret))
	if code != 0 || stdout != "created "+bus.InterestBucket+" (1 copies)\n" {
		t.Fatalf("control: create --break-glass with user info naming %s, no service's user = %d\n%s%s", operatorUser, code, stdout, stderr)
	}
	if !strings.Contains(stderr, fmt.Sprintf("as URL user %q", operatorUser)) {
		t.Fatalf("control: create --break-glass with user:pass logged %q, want %q", stderr, fmt.Sprintf("as URL user %q", operatorUser))
	}
	if strings.Contains(stdout+stderr, operatorSecret) {
		t.Fatalf("control: create --break-glass with user:pass printed the password\n%s%s", stdout, stderr)
	}

	t.Run("URL userinfo wins over environment nkey seed in the audit line", func(t *testing.T) {
		envSeed, envPublic := testnats.User(t)
		t.Setenv(bus.NkeySeedEnvVar, envSeed)
		code, stdout, stderr := runCommand(t, noHold(t), "create", "--break-glass", "--operator", "op", "--bucket", bus.RoleClaimBucket, "--nats", withUser(operatorUser, operatorSecret))
		if code != 0 || stdout != "created "+bus.RoleClaimBucket+" (1 copies)\n" {
			t.Fatalf("create --break-glass with URL user:pass and NATS_NKEY_SEED = %d\n%s%s", code, stdout, stderr)
		}
		if !strings.Contains(stderr, fmt.Sprintf("as URL user %q", operatorUser)) {
			t.Fatalf("create --break-glass with URL user:pass and NATS_NKEY_SEED logged %q, want %q", stderr, fmt.Sprintf("as URL user %q", operatorUser))
		}
		for _, secret := range []string{operatorSecret, envSeed, envPublic} {
			if strings.Contains(stdout+stderr, secret) {
				t.Fatalf("create --break-glass with URL user:pass and NATS_NKEY_SEED leaked %q in output\n%s%s", secret, stdout, stderr)
			}
		}
	})

	t.Run("URL auth token logs no token value", func(t *testing.T) {
		urlToken := strings.Repeat("t", 24)
		_, tokenURI := testnats.StartConfig(t, fmt.Sprintf("jetstream {}\nauthorization { token: %q }\n", urlToken), []string{"-js"}, false)
		parsed, err := url.Parse(tokenURI)
		if err != nil {
			t.Fatal(err)
		}
		parsed.User = url.User(urlToken)
		code, stdout, stderr := runCommand(t, noHold(t), "create", "--break-glass", "--operator", "op", "--bucket", bus.SessionBucket, "--nats", parsed.String())
		if code != 0 || stdout != "created "+bus.SessionBucket+" (1 copies)\n" {
			t.Fatalf("create --break-glass with URL token@ = %d\n%s%s", code, stdout, stderr)
		}
		if !strings.Contains(stderr, "as the --nats URL's auth token") {
			t.Fatalf("create --break-glass with URL token@ logged %q, want \"as the --nats URL's auth token\"", stderr)
		}
		if strings.Contains(stdout+stderr, urlToken) {
			t.Fatalf("create --break-glass with URL token@ printed the token\n%s%s", stdout, stderr)
		}
	})

	t.Run("URL userinfo with percent-encoded newline keeps the audit output one line", func(t *testing.T) {
		newlineUser := "operator\nforged-line"
		newlineSecret := strings.Repeat("n", 24)
		_, nlURI := testnats.StartConfig(t, fmt.Sprintf("jetstream {}\nauthorization {\n  users = [\n    { user: %q, password: %q }\n  ]\n}\n", newlineUser, newlineSecret), []string{"-js"}, false)
		parsed, err := url.Parse(nlURI)
		if err != nil {
			t.Fatal(err)
		}
		parsed.User = url.UserPassword(newlineUser, newlineSecret)
		code, stdout, stderr := runCommand(t, noHold(t), "create", "--break-glass", "--operator", "op", "--bucket", bus.SessionBucket, "--nats", parsed.String())
		if code != 0 || stdout != "created "+bus.SessionBucket+" (1 copies)\n" {
			t.Fatalf("create --break-glass with newline URL user = %d\n%s%s", code, stdout, stderr)
		}
		lines := strings.Split(strings.TrimSuffix(stderr, "\n"), "\n")
		if len(lines) != 1 {
			t.Fatalf("create --break-glass audit output split across %d lines:\n%q", len(lines), stderr)
		}
		if !strings.Contains(lines[0], fmt.Sprintf("as URL user %q", newlineUser)) {
			t.Fatalf("create --break-glass logged %q, want %q", lines[0], fmt.Sprintf("as URL user %q", newlineUser))
		}
		if strings.Contains(stdout+stderr, newlineSecret) {
			t.Fatalf("create --break-glass leaked password in output\n%s%s", stdout, stderr)
		}
	})
}

// holdingRelay relays a break-glass run's connections to a hub, the run's side a protocol message
// at a time, and holds the run between two of its requests: once it has passed on the run's first
// publish on trigger, it reads nothing more from the run until the hold ends. That publish reaches
// the hub, which answers it, and nothing the run sends after it reaches the hub before the hold
// ends, however the scheduler orders the run and the racer.
type holdingRelay struct {
	trigger  string
	url      string
	listener net.Listener
	once     sync.Once
	reply    string        // the held publish's reply subject, set before held is closed
	held     chan struct{} // closed once the publish on trigger has been passed on
	release  chan struct{} // closed by end
	end      func()        // ends the hold; the test's end ends it too
}

func startHoldingRelay(t *testing.T, target, trigger string) *holdingRelay {
	t.Helper()
	server, err := url.Parse(target)
	if err != nil || server.Host == "" {
		t.Fatalf("read the hub's URL %q: %v", target, err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the holding relay: %v", err)
	}
	r := &holdingRelay{trigger: trigger, url: "nats://" + listener.Addr().String(), listener: listener,
		held: make(chan struct{}), release: make(chan struct{})}
	r.end = sync.OnceFunc(func() { close(r.release) })
	t.Cleanup(func() {
		r.end()
		_ = listener.Close()
	})
	go r.serve(server.Host)
	return r
}

// serve joins each connection the relay accepts to the hub until the listener closes.
func (r *holdingRelay) serve(target string) {
	for {
		client, err := r.listener.Accept()
		if err != nil {
			return
		}
		server, err := net.Dial("tcp", target)
		if err != nil {
			_ = client.Close()
			continue
		}
		go func() {
			_, _ = io.Copy(client, server)
			_ = client.Close()
			_ = server.Close()
		}()
		go r.pass(client, server)
	}
}

// pass relays what the client sends to the hub, a protocol message at a time, and holds after the
// first publish on trigger. A client sends CONNECT, SUB, UNSUB, PING, PONG and publishes, and a
// publish (`PUB <subject> [reply] <bytes>`, `HPUB <subject> [reply] <header bytes> <bytes>`) is
// followed by that many bytes and a CRLF.
func (r *holdingRelay) pass(client, server net.Conn) {
	defer func() {
		_ = client.Close()
		_ = server.Close()
	}()
	reader := bufio.NewReader(client)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		if _, err := io.WriteString(server, line); err != nil {
			return
		}
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		publish, headed := strings.EqualFold(fields[0], "PUB"), strings.EqualFold(fields[0], "HPUB")
		if !publish && !headed {
			continue
		}
		size, err := strconv.Atoi(fields[len(fields)-1])
		if err != nil {
			return
		}
		if _, err := io.CopyN(server, reader, int64(size)+2); err != nil {
			return
		}
		if fields[1] != r.trigger {
			continue
		}
		reply := ""
		if (publish && len(fields) == 4) || (headed && len(fields) == 5) {
			reply = fields[2]
		}
		r.once.Do(func() {
			r.reply = reply
			close(r.held)
			<-r.release
		})
	}
}

// racerInbox is the reply prefix of a racer's own requests, which the request watch leaves out.
const racerInbox = "_RACER"

// racer is another client of the hub, the watcher (listenerUsers) on the hub directly, that makes a
// bucket while a holdingRelay holds a break-glass run.
type racer struct {
	answer string             // the hub's answer to the run's held request
	made   *natsgo.StreamInfo // the bucket's stream once the racer made it
	err    error
	done   chan struct{}
}

// race starts a racer on the hub at uri: once relay holds the run, it waits for the hub's answer to
// the held request, makes the bucket whose stream is stream with makeBucket, waits until the hub
// answers for that stream, and ends the hold.
func race(t *testing.T, uri string, relay *holdingRelay, stream string, makeBucket func(natsgo.JetStreamContext) error) *racer {
	t.Helper()
	conn, err := testnats.ConnectSeed(t, uri, "", natsgo.CustomInboxPrefix(racerInbox))
	if err != nil {
		t.Fatalf("connect the racer: %v", err)
	}
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("the racer's jetstream: %v", err)
	}
	replies, err := conn.SubscribeSync(natsgo.InboxPrefix + ">")
	if err != nil {
		t.Fatalf("the racer's watch of the run's answers: %v", err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the racer's watch: %v", err)
	}
	r := &racer{done: make(chan struct{})}
	go func() {
		defer close(r.done)
		defer relay.end()
		select {
		case <-relay.held:
		case <-time.After(30 * time.Second):
			r.err = fmt.Errorf("the run sent nothing on %s within 30 s", relay.trigger)
			return
		}
		if r.answer, r.err = answerTo(replies, relay.reply); r.err != nil {
			return
		}
		if r.err = makeBucket(js); r.err != nil {
			return
		}
		r.made, r.err = awaitStream(js, stream)
	}()
	return r
}

// answerTo is the payload of the first message on replies whose subject is reply.
func answerTo(replies *natsgo.Subscription, reply string) (string, error) {
	deadline := time.Now().Add(10 * time.Second)
	for {
		msg, err := replies.NextMsg(time.Until(deadline))
		if err != nil {
			return "", fmt.Errorf("no answer to %s: %w", reply, err)
		}
		if msg.Subject == reply {
			return string(msg.Data), nil
		}
	}
}

// awaitStream reads stream until the hub answers for it, or 10 s pass.
func awaitStream(js natsgo.JetStreamContext, stream string) (*natsgo.StreamInfo, error) {
	deadline := time.Now().Add(10 * time.Second)
	for {
		info, err := js.StreamInfo(stream)
		if err == nil || time.Now().After(deadline) {
			return info, err
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// resentRequest is the line the bus logs each time it sends a stream request again because the
// server left the send before it unanswered (sentAgain, internal/bus/start_wait.go), naming the
// request "<stream> <request>". A lookup or a handle open waits 630 ms for its answer before it
// is read again (firstReadLimit), so a hub slow under load, or a holdingRelay holding the run,
// receives that read more often than the run made it. Were the line renamed, no resend would be
// counted and distinctSends would compare as strictly as a bare count: never more leniently.
const resentRequest = "envoy nats stream request unanswered; sending it again"

// resentAs is the request of streamRequests.take that each request the bus names in
// resentRequest sends: a lookup, a stream read and a handle open are each one STREAM.INFO, and a
// create one STREAM.CREATE after the account $JS.API.INFO, which take does not see.
var resentAs = map[string]string{"STREAM.INFO": "INFO", "handle open": "INFO", "create": "CREATE", "STREAM.CREATE": "CREATE"}

// recordResends records the default logger until t ends, for distinctSends.
func recordResends(t *testing.T) *logtest.Recorder {
	t.Helper()
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	return recorder
}

// distinctSends is requests, as streamRequests.take returns them, with each send the bus logged as
// sent again (resentRequest) taken out. The run makes one request at a time, so a resend reaches
// the hub right after the send it repeats, and is taken out there. A logged resend of a request
// this cannot name, or one the hub did not receive after a send of the same request, fails t, so
// a resend it misreads is never counted as one it can read.
func distinctSends(t *testing.T, requests []string, logs *logtest.Recorder) []string {
	t.Helper()
	resent := map[string]int{}
	for _, record := range logs.Records() {
		if record.Message != resentRequest {
			continue
		}
		record.Attrs(func(attr slog.Attr) bool {
			if attr.Key != "request" {
				return true
			}
			stream, request, _ := strings.Cut(attr.Value.String(), " ")
			verb, named := resentAs[request]
			switch {
			case stream == bus.Stream:
				// take leaves the notification stream's requests out, and so does this.
			case !named:
				t.Errorf("the bus sent %q again, a request this test cannot name", attr.Value.String())
			default:
				resent[verb+"."+stream]++
			}
			return false
		})
	}
	var distinct []string
	for _, request := range requests {
		if n := len(distinct); n > 0 && distinct[n-1] == request && resent[request] > 0 {
			resent[request]--
			continue
		}
		distinct = append(distinct, request)
	}
	if taken := len(requests) - len(distinct); taken > 0 {
		t.Logf("the hub received %v; %d of them the bus logged as sent again", requests, taken)
	}
	for request, left := range resent {
		if left > 0 {
			t.Errorf("the bus logged %d more resends of %s than the hub received after a send of it: %v", left, request, requests)
		}
	}
	return distinct
}

// A bucket another client makes after a break-glass run's read is left as it is, and the run is
// refused for it, rather than raising, updating or deleting it. The other client is a racer (race):
// the run reaches a three-member hub through a relay that holds it after its first request on the
// trigger (holdingRelay), and in that hold the racer makes the bucket, then lets the run go on.
//
//   - At the run's read of the session bucket, which the hub answers "stream not found", the racer
//     makes the bucket at one copy where the run asks for three. The create's own lookup finds it,
//     and the run is refused there, having sent the bucket's stream its two reads alone. The control
//     is the open the normal path takes (bus.CreateCopiedBucket), which raises a bucket its lookup
//     finds with a stream update.
//   - Between the create's lookup and its create - at the account info the create asks for first,
//     as nats.go does (bus, createBucketStream) - the racer makes the role-claim bucket with the
//     discard policy and direct get of a KV made before nats-server 2.7.2 and 2.9. The hub answers
//     the create "stream name already in use"; the create reads the stream, as nats.go does, and
//     sends no update, since the hub's metadata keeps the two configurations apart (bus,
//     createOnly); and the run is refused.
//
// Each request is counted once however often the bus sent it (distinctSends): the hold keeps the
// run's next request from the hub for as long as the racer takes, and a lookup held past its read
// limit, 630 ms, is sent again by design, which a loaded machine reaches.
func TestBreakGlassLeavesABucketMadeAfterItsReadAsItIs(t *testing.T) {
	config, seed := listenerUsers(t)
	cluster := testnats.StartClusterConfig(t, 3, config)
	uri := cluster.Servers[0].URL()
	t.Setenv("NATS_NKEY_SEED", seed)
	t.Setenv(bus.ReplicasEnvVar, "3")
	watcher, js := jetStream(t, uri)
	requests := watchStreamRequests(t, watcher)
	for _, c := range []struct {
		name, bucket, trigger string
		makeBucket            func(natsgo.JetStreamContext) error
		answered              string // what the hub answered the run's request on trigger
		says                  []string
		sent                  []string // the run's requests of the bucket's stream, by verb
	}{
		{
			name:    "at fewer copies when the run's read arrives",
			bucket:  bus.SessionBucket,
			trigger: "$JS.API.STREAM.INFO.KV_" + bus.SessionBucket,
			makeBucket: func(js natsgo.JetStreamContext) error {
				config, _ := bus.CopiedBucketConfig(bus.SessionBucket, 1)
				_, err := js.CreateKeyValue(&config)
				return err
			},
			answered: "stream not found",
			says:     []string{"KV_" + bus.SessionBucket + " STREAM.INFO"},
			sent:     []string{"INFO", "INFO"},
		},
		{
			name:    "with another discard policy and direct get between the create's lookup and its create",
			bucket:  bus.RoleClaimBucket,
			trigger: "$JS.API.INFO",
			makeBucket: func(js natsgo.JetStreamContext) error {
				config, _ := bus.CopiedBucketConfig(bus.RoleClaimBucket, 3)
				if _, err := js.CreateKeyValue(&config); err != nil {
					return err
				}
				info, err := js.StreamInfo("KV_" + bus.RoleClaimBucket)
				if err != nil {
					return err
				}
				legacy := info.Config
				legacy.Discard, legacy.AllowDirect = natsgo.DiscardOld, false
				_, err = js.UpdateStream(&legacy)
				return err
			},
			says: []string{"KV_" + bus.RoleClaimBucket + " create", "stream name already in use"},
			sent: []string{"INFO", "INFO", "CREATE", "INFO"},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			stream := "KV_" + c.bucket
			requests.take(t)
			resends := recordResends(t)
			relay := startHoldingRelay(t, uri, c.trigger)
			r := race(t, uri, relay, stream, c.makeBucket)
			code, stdout, stderr := runCommand(t, noHold(t), "create", "--break-glass", "--operator", "op", "--bucket", c.bucket, "--nats", relay.url)
			<-r.done
			if r.err != nil || !strings.Contains(r.answer, c.answered) {
				t.Fatalf("the racer: %v; the hub answered the run's request %q, want %q", r.err, r.answer, c.answered)
			}
			// The run's requests are taken before the read below, which is the test's own.
			var sent []string
			for _, request := range distinctSends(t, requests.take(t), resends) {
				verb, _ := strings.CutSuffix(request, "."+stream)
				if verb != "INFO" && verb != "CREATE" {
					t.Errorf("the run sent %s, which changes a stream", request)
				}
				sent = append(sent, verb)
			}
			if after, err := js.StreamInfo(stream); err != nil || !after.Created.Equal(r.made.Created) || !reflect.DeepEqual(after.Config, r.made.Config) {
				t.Errorf("%s after the run: %v, %+v; want it as the racer made it, %+v", stream, err, after, r.made)
			}
			if !slices.Equal(sent, c.sent) {
				t.Errorf("the run sent %v to %s, want %v", sent, stream, c.sent)
			}
			refused := "refused: " + stream + " was made by another client after the read"
			if code != 1 || !strings.Contains(stderr, refused) || strings.Contains(stdout, "created") {
				t.Errorf("the run = %d, want 1 and %q\n%s%s", code, refused, stdout, stderr)
			}
			for _, says := range c.says {
				if !strings.Contains(stderr, says) {
					t.Errorf("the refusal does not name %q:\n%s", says, stderr)
				}
			}
		})
	}
}

// The audit line names the credential kind nats.go sends for each --nats URL form: a userinfo with
// a password is a user and a password even when the user is empty, and only a userinfo with no
// password is a token. It names no secret.
func TestBreakGlassUserNamesTheCredentialKindNatsSends(t *testing.T) {
	t.Parallel()
	const secret = "s3cret-value-0123456789"
	for _, c := range []struct{ url, want string }{
		{"nats://operator:" + secret + "@127.0.0.1:4222", `as URL user "operator"`},
		{"nats://:" + secret + "@127.0.0.1:4222", "as the --nats URL's empty user with a password"},
		{"nats://" + secret + "@127.0.0.1:4222", "as the --nats URL's auth token"},
		{"nats://127.0.0.1:4222", "with no NATS credential"},
	} {
		got := breakGlassUser(c.url, nil)
		if got != c.want {
			t.Errorf("breakGlassUser(%q) = %q, want %q", c.url, got, c.want)
		}
		if strings.Contains(got, secret) {
			t.Errorf("breakGlassUser(%q) = %q names the secret", c.url, got)
		}
	}
}
