// The GCP writer's sign-in through the sources Google's own loaders read, not the seams gcptest
// arms: a stub gcloud alone on PATH with a gcloud configuration directory of its own
// (gcptest.UseGcloudConfigurations), service-account key files whose token endpoint is a local
// server (gcptest.WriteServiceAccountFile, gcptest.StartGoogleTokenServer), and a metadata server
// GCE_METADATA_HOST points at (gcptest.StartMetadataServer, gcptest.StartPartialMetadataServer),
// each loader armed by name (gcptest.UseCredentialsFileLoading, gcptest.UseMetadataServer,
// gcptest.UsePathGcloud). Each test reads the bearer token the fake Secret Manager saw, so it
// reads which source signed the call, and the writer's own words: Identity, ChooseAnother and the
// refusals. The agent-secrets CLI's tests (cmd/cipher secret_gcp_order_test.go and
// secret_gcp_test.go) check only what the CLI adds to these: its exit codes and the lines it
// prints.

package gcp_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2/google"
	"google.golang.org/grpc/codes"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp/gcptest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAChosenConfigurationSignsInWithItsLogin: CLOUDSDK_ACTIVE_CONFIG_NAME names a gcloud
// configuration, and every call runs under that configuration's login, though another is active.
func TestAChosenConfigurationSignsInWithItsLogin(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (gcptest.UseGcloudConfigurations' t.Setenv, and its own).
	fake := gcptest.NewFakeSecretManager()
	opts := gcptest.Failing(t)
	gcptest.UseFake(t, &opts, fake)
	gcptest.UseGcloudConfigurations(t, &opts, "box", gcptest.VMConfigurations)
	t.Setenv("CLOUDSDK_ACTIVE_CONFIG_NAME", "person")
	w, err := openWriter(t, opts)
	if err != nil {
		t.Fatalf("OpenWriter: %v", err)
	}
	if _, err := w.List(context.Background(), gcptest.SettingsPrefix, secretstore.ReadOptions{IncludeDeleted: true}); err != nil {
		t.Fatalf("List: %v", err)
	}
	if got, calls := fake.CalledUnder(); got != "Bearer gcloud-not-a-secret-for-grace@example.com" || calls == 0 {
		t.Fatalf("Secret Manager calls ran under %q (%d calls), want only the person configuration's grace@example.com", got, calls)
	}
}

// TestAStoreRefusalNamesTheSourceAndHowToChooseAnother: Identity names the source the credential
// came from and whom it acts as - or that the principal is unknown, with no userinfo call to learn
// it - and ChooseAnother how to choose another, built from that source: a lent token outranks
// every other source, so only unsetting it chooses another; a credentials file outranks the gcloud
// variables, so they choose only once it is unset; under every later source the gcloud variables
// and GOOGLE_APPLICATION_CREDENTIALS choose, with the gcloud configurations here. Where
// CLOUDSDK_CORE_ACCOUNT is set, it outranks a configuration's account, so a configuration chooses
// only once it is unset, and the advice says so. Under each, a create the store refuses
// PermissionDenied says so and reads as access denied, and a create IAM lets make the secret but
// not add its value is refused in words that name the sign-in and its advice; neither refusal
// carries another source's advice.
func TestAStoreRefusalNamesTheSourceAndHowToChooseAnother(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (gcptest.StartMetadataServer's and gcptest.UseGcloudConfigurations' t.Setenv, and its own).
	const (
		later       = "choose another with a gcloud configuration in CLOUDSDK_ACTIVE_CONFIG_NAME, an account in CLOUDSDK_CORE_ACCOUNT, or a credentials file in GOOGLE_APPLICATION_CREDENTIALS (gcloud configurations here: box, person)"
		lent        = "choose another by unsetting CLOUDSDK_AUTH_ACCESS_TOKEN, which outranks every other source, or by lending another token in it"
		file        = "choose another by naming another credentials file in GOOGLE_APPLICATION_CREDENTIALS, or by unsetting it, which outranks every gcloud source, to choose a gcloud configuration in CLOUDSDK_ACTIVE_CONFIG_NAME or an account in CLOUDSDK_CORE_ACCOUNT (gcloud configurations here: box, person)"
		account     = "choose another with an account in CLOUDSDK_CORE_ACCOUNT, which outranks a configuration's account, or a credentials file in GOOGLE_APPLICATION_CREDENTIALS, or by unsetting CLOUDSDK_CORE_ACCOUNT to choose a gcloud configuration in CLOUDSDK_ACTIVE_CONFIG_NAME (gcloud configurations here: box, person)"
		fileAccount = "choose another by naming another credentials file in GOOGLE_APPLICATION_CREDENTIALS, or by unsetting it, which outranks every gcloud source, to choose an account in CLOUDSDK_CORE_ACCOUNT, which outranks a configuration's account, or, with CLOUDSDK_CORE_ACCOUNT unset too, a gcloud configuration in CLOUDSDK_ACTIVE_CONFIG_NAME (gcloud configurations here: box, person)"
	)
	useCredentialsFile := func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "credentials.json")
		gcptest.WriteServiceAccountFile(t, path, "gac@example.iam.gserviceaccount.com", gcptest.StartGoogleTokenServer(t))
		t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", path)
	}
	id := gcptest.SettingsPrefix + "new-test"
	for _, row := range []struct {
		name, identity, choice string
		use                    func(t *testing.T)
	}{
		{"metadata alone", "the metadata server: machine@example.iam.gserviceaccount.com", later, func(t *testing.T) { t.Setenv("PATH", t.TempDir()) }},
		{"active gcloud", "the active gcloud account (gcloud configuration box): box@example.iam.gserviceaccount.com", later, func(*testing.T) {}},
		{"chosen configuration", "the gcloud configuration person (CLOUDSDK_ACTIVE_CONFIG_NAME): grace@example.com", later, func(t *testing.T) { t.Setenv("CLOUDSDK_ACTIVE_CONFIG_NAME", "person") }},
		{"chosen account, a configuration chosen too", "the gcloud account (CLOUDSDK_CORE_ACCOUNT): grace@example.com", account, func(t *testing.T) {
			t.Setenv("CLOUDSDK_ACTIVE_CONFIG_NAME", "box")
			t.Setenv("CLOUDSDK_CORE_ACCOUNT", "grace@example.com")
		}},
		{"lent token", "the access token in CLOUDSDK_AUTH_ACCESS_TOKEN: principal unknown", lent, func(t *testing.T) { t.Setenv("CLOUDSDK_AUTH_ACCESS_TOKEN", "lent-token") }},
		{"credentials file", "the credentials file GOOGLE_APPLICATION_CREDENTIALS names: gac@example.iam.gserviceaccount.com", file, useCredentialsFile},
		{"credentials file, an account exported", "the credentials file GOOGLE_APPLICATION_CREDENTIALS names: gac@example.iam.gserviceaccount.com", fileAccount, func(t *testing.T) {
			useCredentialsFile(t)
			t.Setenv("CLOUDSDK_CORE_ACCOUNT", "grace@example.com")
		}},
	} {
		for _, refusal := range []struct {
			name  string
			setUp func(fake *gcptest.FakeSecretManager)
			check func(t *testing.T, w secretstore.Writer, err error)
		}{
			{"the store refuses the create", func(fake *gcptest.FakeSecretManager) {
				fake.RefuseMethods = map[string]codes.Code{"CreateSecret": codes.PermissionDenied}
			}, func(t *testing.T, w secretstore.Writer, err error) {
				if err == nil || !strings.Contains(err.Error(), "PermissionDenied") || !w.AccessDenied(err) {
					t.Fatalf("Begin = %v; want the store's PermissionDenied, read as access denied", err)
				}
			}},
			{"IAM grants the create and not the add", func(fake *gcptest.FakeSecretManager) {
				fake.Withheld = []string{"secretmanager.versions.add"}
			}, func(t *testing.T, _ secretstore.Writer, err error) {
				want := row.identity + " may create " + id + " but not add its value: IAM grants it no secretmanager.versions.add on the secret, so no value was asked for; " + row.choice
				if err == nil || err.Error() != want {
					t.Fatalf("Begin = %v; want %q", err, want)
				}
			}},
		} {
			t.Run(row.name+", "+refusal.name, func(t *testing.T) {
				fake := gcptest.NewFakeSecretManager()
				refusal.setUp(fake)
				opts := gcptest.Failing(t)
				gcptest.UseMetadataServer(&opts)
				gcptest.UseCredentialsFileLoading(&opts)
				gcptest.UseFake(t, &opts, fake)
				gcptest.StartMetadataServer(t, "machine@example.iam.gserviceaccount.com")
				gcptest.UseGcloudConfigurations(t, &opts, "box", gcptest.VMConfigurations)
				row.use(t)
				var userinfoCalls int
				opts.Userinfo = func(context.Context, *google.Credentials) (string, error) {
					userinfoCalls++
					return "", errors.New("the test answers no userinfo")
				}
				w, err := openWriter(t, opts)
				if err != nil {
					t.Fatalf("OpenWriter: %v", err)
				}
				if got := w.Identity(); got != row.identity {
					t.Fatalf("Identity() = %q, want %q", got, row.identity)
				}
				if got := w.ChooseAnother(); got != row.choice {
					t.Fatalf("ChooseAnother() = %q, want %q", got, row.choice)
				}
				_, err = w.PrepareCreate(id, map[string]string{policy.TagOwner: policy.OwnerShared, policy.TagTier: policy.TierAgent}).Begin(context.Background())
				refusal.check(t, w, err)
				for _, other := range []string{later, lent, file, account, fileAccount} {
					if other != row.choice && strings.Contains(err.Error(), other) {
						t.Fatalf("the refusal %q gives advice for another source than %s: %q", err, row.name, other)
					}
				}
				if userinfoCalls != 0 {
					t.Fatalf("the sign-in and the refusal made %d userinfo calls, want none", userinfoCalls)
				}
			})
		}
	}
}

// TestEachSourceOutranksEveryLaterOne: each source of the order wins over every source after it, a
// person's chosen gcloud login over the machine's, on a Google VM whose active gcloud configuration
// is the machine's own (box) and whose person's login is in another (person). Each row adds one
// source to the row before it and reads the bearer token a describe's calls carried.
func TestEachSourceOutranksEveryLaterOne(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (gcptest.StartMetadataServer's, gcptest.UseGcloudConfigurations' and useOrderSources' t.Setenv, and its own).
	const (
		wk     = "wk@example.iam.gserviceaccount.com"
		gac    = "gac@example.iam.gserviceaccount.com"
		boxSA  = "box@example.iam.gserviceaccount.com"
		person = "grace@example.com"
	)
	for _, row := range []struct {
		name     string
		noGcloud bool
		setup    orderSetup
		bearer   string
	}{
		{"1 metadata alone", true, orderSetup{}, "metadata-not-a-secret"},
		{"2 active gcloud over metadata", false, orderSetup{}, "gcloud-not-a-secret-for-" + boxSA},
		{"3 well-known file over active gcloud", false, orderSetup{WellKnown: wk}, "not-a-secret-for-" + wk},
		{"4 chosen configuration over well-known file", false, orderSetup{WellKnown: wk, ChosenConfig: "person"}, "gcloud-not-a-secret-for-" + person},
		{"5 chosen account over well-known file", false, orderSetup{WellKnown: wk, ChosenAccount: person}, "gcloud-not-a-secret-for-" + person},
		{"6 credentials file over chosen configuration", false, orderSetup{WellKnown: wk, ChosenConfig: "person", CredentialsFile: gac}, "not-a-secret-for-" + gac},
		{"7 lent token over credentials file", false, orderSetup{WellKnown: wk, ChosenConfig: "person", CredentialsFile: gac, LentToken: "lent-token"}, "lent-token"},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := gcptest.NewFakeSecretManager()
			id := gcptest.HoldScratchTest(fake)
			opts := gcptest.Failing(t)
			gcptest.UseMetadataServer(&opts)
			gcptest.UseCredentialsFileLoading(&opts)
			gcptest.UseFake(t, &opts, fake)
			gcptest.StartMetadataServer(t, "machine@example.iam.gserviceaccount.com")
			var dir string
			if row.noGcloud {
				dir = gcptest.UseGcloudConfigurations(t, &opts, "", nil)
				t.Setenv("PATH", t.TempDir())
			} else {
				dir = gcptest.UseGcloudConfigurations(t, &opts, "box", gcptest.VMConfigurations)
			}
			useOrderSources(t, dir, gcptest.StartGoogleTokenServer(t), row.setup)
			w, err := openWriter(t, opts)
			if err != nil {
				t.Fatalf("OpenWriter: %v", err)
			}
			if _, err := w.Describe(context.Background(), id, secretstore.ReadOptions{IncludeDeleted: true, Versions: true}); err != nil {
				t.Fatalf("Describe: %v", err)
			}
			if got, calls := fake.CalledUnder(); got != "Bearer "+row.bearer || calls == 0 {
				t.Fatalf("Secret Manager calls ran under %q (%d calls), want only Bearer %s", got, calls, row.bearer)
			}
		})
	}
}

// TestWithNoSourceTheRefusalNamesEverySource: with no source present - no gcloud on PATH, no
// credentials file, no variable, and nothing answering at the metadata server's address - the
// sign-in stops at once, waiting on nothing (testwait.OnTimeWithin), before any Secret Manager call,
// with one refusal that names each of the six sources: the third by both its variables, the
// well-known file by the setting that names its directory, never its path.
func TestWithNoSourceTheRefusalNamesEverySource(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (gcptest.UseGcloudConfigurations' t.Setenv, and its own); it holds code to an upper bound on a measured time, which the load of the package's parallel tests could push past (testwait.OnTimeWithin).
	fake := gcptest.NewFakeSecretManager()
	opts := gcptest.Failing(t)
	gcptest.UseMetadataServer(&opts)
	gcptest.UseFake(t, &opts, fake)
	dir := gcptest.UseGcloudConfigurations(t, &opts, "", nil)
	t.Setenv("PATH", t.TempDir())
	// A port the test holds and nothing listens on, so no other process can take it and answer
	// as a metadata server (testport.Refused).
	t.Setenv("GCE_METADATA_HOST", testport.Refused(t))
	meter := testwait.StartStallMeter(t)
	started := time.Now()
	_, err := openWriter(t, opts)
	testwait.OnTimeWithin(t, meter, "the sign-in with no source present", started, 0, testwait.LateSlack)
	if err == nil {
		t.Fatal("OpenWriter signed in with no source present")
	}
	for _, source := range []string{
		"CLOUDSDK_AUTH_ACCESS_TOKEN", "GOOGLE_APPLICATION_CREDENTIALS",
		"CLOUDSDK_ACTIVE_CONFIG_NAME", "CLOUDSDK_CORE_ACCOUNT",
		"the well-known credentials file (application_default_credentials.json in the directory CLOUDSDK_CONFIG names)", "gcloud", "metadata server",
	} {
		if !strings.Contains(err.Error(), source) {
			t.Fatalf("the refusal %q does not name %s", err, source)
		}
	}
	if strings.Contains(err.Error(), dir) {
		t.Fatalf("the refusal %q names the gcloud configuration directory %s", err, dir)
	}
	if _, calls := fake.CalledUnder(); calls != 0 {
		t.Fatalf("Secret Manager saw %d calls, want none", calls)
	}
}

// TestAPresentButBrokenSourceStopsTheSignIn: a source that is present but fails stops the sign-in
// with its own error, and never falls through to a later source; a store refusal under the first
// source is never retried under another. The metadata server is there in every row, through
// Google's own reads, so a fall through would show as a token it was asked for.
func TestAPresentButBrokenSourceStopsTheSignIn(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (gcptest.StartMetadataServer's, gcptest.UseGcloudConfigurations' and useOrderSources' t.Setenv, and its own).
	for _, row := range []struct {
		name     string
		use      func(t *testing.T, o *gcp.Options, dir, tokenURI string, fake *gcptest.FakeSecretManager)
		says     []string
		onlyCall string
	}{
		{
			name: "core account not held",
			use: func(t *testing.T, _ *gcp.Options, _, _ string, _ *gcptest.FakeSecretManager) {
				t.Setenv("CLOUDSDK_CORE_ACCOUNT", "nobody@example.com")
			},
			says: []string{"CLOUDSDK_CORE_ACCOUNT names an account gcloud holds no login for (not printed;"},
		},
		{
			name: "credentials file does not parse",
			use: func(t *testing.T, _ *gcp.Options, _, _ string, _ *gcptest.FakeSecretManager) {
				path := filepath.Join(t.TempDir(), "credentials.json")
				if err := os.WriteFile(path, []byte("not json"), 0o600); err != nil {
					t.Fatal(err)
				}
				t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", path)
			},
			says: []string{"GOOGLE_APPLICATION_CREDENTIALS"},
		},
		{
			name: "well-known file does not parse",
			use: func(t *testing.T, _ *gcp.Options, dir, _ string, _ *gcptest.FakeSecretManager) {
				if err := os.WriteFile(filepath.Join(dir, "application_default_credentials.json"), []byte("not json"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			says: []string{"application_default_credentials.json"},
		},
		{
			name: "refused under the first source",
			use: func(t *testing.T, _ *gcp.Options, dir, tokenURI string, fake *gcptest.FakeSecretManager) {
				useOrderSources(t, dir, tokenURI, orderSetup{WellKnown: "wk@example.iam.gserviceaccount.com", ChosenConfig: "person", CredentialsFile: "gac@example.iam.gserviceaccount.com", LentToken: "lent-token"})
				fake.Mu.Lock()
				fake.RefuseMethods = map[string]codes.Code{"GetSecret": codes.PermissionDenied}
				fake.Mu.Unlock()
			},
			says: []string{"PermissionDenied"}, onlyCall: "Bearer lent-token",
		},
		{
			name: "chosen configuration names no account",
			use: func(t *testing.T, o *gcp.Options, _, _ string, _ *gcptest.FakeSecretManager) {
				gcptest.UseGcloudConfigurations(t, o, "box", map[string]string{"box": "box@example.iam.gserviceaccount.com", "person": ""})
				t.Setenv("CLOUDSDK_ACTIVE_CONFIG_NAME", "person")
			},
			says: []string{"the gcloud configuration person", "names no account"},
		},
		{
			name: "missing configuration",
			use: func(t *testing.T, _ *gcp.Options, _, _ string, _ *gcptest.FakeSecretManager) {
				t.Setenv("CLOUDSDK_ACTIVE_CONFIG_NAME", "missing")
			},
			says: []string{"CLOUDSDK_ACTIVE_CONFIG_NAME names a gcloud configuration this machine does not hold (not printed; gcloud configurations here: box, person)"},
		},
		{
			name: "active gcloud refresh fails",
			use: func(t *testing.T, _ *gcp.Options, _, _ string, _ *gcptest.FakeSecretManager) {
				t.Setenv("STUB_GCLOUD_REFUSE_TOKEN", "1")
			},
			says: []string{"the active gcloud account (gcloud configuration box)", "`gcloud auth print-access-token` failed for box@example.iam.gserviceaccount.com: exit status 1: run the same gcloud command yourself to see its message"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := gcptest.NewFakeSecretManager()
			id := gcptest.HoldScratchTest(fake)
			opts := gcptest.Failing(t)
			gcptest.UseMetadataServer(&opts)
			gcptest.UseCredentialsFileLoading(&opts)
			gcptest.UseFake(t, &opts, fake)
			metadata := gcptest.StartMetadataServer(t, "machine@example.iam.gserviceaccount.com")
			dir := gcptest.UseGcloudConfigurations(t, &opts, "box", gcptest.VMConfigurations)
			row.use(t, &opts, dir, gcptest.StartGoogleTokenServer(t), fake)
			w, err := openWriter(t, opts)
			if err == nil {
				_, err = w.Describe(context.Background(), id, secretstore.ReadOptions{IncludeDeleted: true, Versions: true})
			}
			if err == nil {
				t.Fatal("the sign-in and the describe succeeded; want the broken source's refusal")
			}
			for _, said := range row.says {
				if !strings.Contains(err.Error(), said) {
					t.Fatalf("the refusal %q does not say %q", err, said)
				}
			}
			got, calls := fake.CalledUnder()
			switch {
			case row.onlyCall == "" && calls != 0:
				t.Fatalf("Secret Manager saw %d calls under %q, want none", calls, got)
			case row.onlyCall != "" && (got != row.onlyCall || calls == 0):
				t.Fatalf("Secret Manager calls ran under %q (%d calls), want only %s", got, calls, row.onlyCall)
			}
			if n := metadata.TokenRequests(); n != 0 {
				t.Fatalf("the metadata server was asked for %d access tokens, want none", n)
			}
		})
	}
}

// TestTheMetadataServerIsPresentWhenItYieldsAToken: with no other source, the metadata server is
// present exactly when it yields a token, through Google's own token and email reads: a token with
// no answer to the email read signs in, naming the machine's identity generically; a server that
// answers neither, and an answer that is not Google's, are no metadata server, so the refusal lists
// every source; a Google server that answers the token read with an error is present and broken,
// so that error stops the sign-in. A read the server holds ends at the one bound the metadata
// client arms for it on a fake clock (gcptest.UseMetadataServerOn), which the row moves there only
// once the bound is armed and the sign-in has not returned: the email read, after the token, at
// probeWait, and the token read at tokenWait, with no email read after it.
func TestTheMetadataServerIsPresentWhenItYieldsAToken(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (gcptest.UseGcloudConfigurations' and gcptest.StartPartialMetadataServer's t.Setenv, and its own).
	const (
		// probeWait and tokenWait are the bounds of the email read and of the token read, written
		// here and never read from the code under test, so a changed bound fails the row.
		probeWait = 1500 * time.Millisecond
		tokenWait = 10 * time.Second
	)
	start := time.Date(2026, time.November, 28, 9, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name         string
		token, email gcptest.MetadataAnswer
		held         string        // the path of the read the server holds, "" where it holds none
		endsAfter    time.Duration // the bound the code arms for the read the server holds
		says         []string
		saysNot      string
	}{
		{"mints a token, never answers the email read", gcptest.AnswerGoogle, gcptest.AnswerHeld, gcptest.MetadataEmailPath, probeWait,
			nil, ""},
		{"answers neither", gcptest.AnswerHeld, gcptest.AnswerHeld, gcptest.MetadataTokenPath, tokenWait,
			[]string{"found no Google credential", "the metadata server: no metadata server"}, "ask the metadata server for this machine's access token"},
		{"answers, but not as Google", gcptest.AnswerNotGoogle, gcptest.AnswerNotGoogle, "", 0,
			[]string{"found no Google credential", "not a Google metadata server"}, "ask the metadata server for this machine's access token"},
		{"answers the token read with an error", gcptest.AnswerGoogleFault, gcptest.AnswerGoogle, "", 0,
			[]string{"ask the metadata server for this machine's access token", "answered HTTP 500"}, "found no Google credential"},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := gcptest.NewFakeSecretManager()
			id := gcptest.HoldScratchTest(fake)
			opts := gcptest.Failing(t)
			clk := clocktest.New(start)
			gcptest.UseMetadataServerOn(&opts, clk)
			gcptest.UseFake(t, &opts, fake)
			gcptest.UseGcloudConfigurations(t, &opts, "", nil)
			t.Setenv("PATH", t.TempDir())
			metadata, holding, release := gcptest.StartPartialMetadataServer(t, row.token, row.email)
			var w secretstore.Writer
			var err error
			done := make(chan struct{})
			go func() {
				w, err = openWriter(t, opts)
				close(done)
			}()
			// A row that ends before the sign-in returned lets every held read go, so the sign-in
			// returns before the server and the settings it reads are taken back.
			t.Cleanup(func() {
				release()
				testwait.Receive(t, "the sign-in to return once the metadata server let its reads go", done)
			})
			if row.held != "" {
				if path := testwait.Receive(t, "the metadata server to hold a read of the sign-in", holding); path != row.held {
					t.Fatalf("the metadata server holds a read of %s, want %s", path, row.held)
				}
				// The code arms a read's bound before it sends the read, so the bound is armed now.
				if armed, want := clk.Armed(), start.Add(row.endsAfter); len(armed) != 1 || !armed[0].Equal(want) {
					t.Fatalf("while the server holds %s the metadata client has armed %v on its clock, want only %s (%s after %s)", row.held, armed, want, row.endsAfter, start)
				}
				select {
				case <-done:
					t.Fatalf("the sign-in returned (error %v) while the server held %s, before its clock reached the read's bound", err, row.held)
				default:
				}
				clk.Advance(row.endsAfter)
			}
			testwait.Receive(t, "the sign-in against this metadata server to return", done)
			if armed := clk.Armed(); len(armed) != 0 {
				t.Fatalf("the metadata client left %v armed on its clock after the sign-in returned, want none", armed)
			}
			if n := metadata.RequestsTo(gcptest.MetadataEmailPath); row.held == gcptest.MetadataTokenPath && n != 0 {
				t.Fatalf("the metadata server was asked for the email %d times after it held the token read, want none", n)
			}
			if row.says == nil {
				if err != nil {
					t.Fatalf("OpenWriter: %v", err)
				}
				if got, want := w.Identity(), "the metadata server: this machine's or this pod's identity"; got != want {
					t.Fatalf("Identity() = %q, want %q", got, want)
				}
				if _, err := w.Describe(context.Background(), id, secretstore.ReadOptions{IncludeDeleted: true, Versions: true}); err != nil {
					t.Fatalf("Describe: %v", err)
				}
				if got, calls := fake.CalledUnder(); got != "Bearer metadata-not-a-secret" || calls == 0 {
					t.Fatalf("Secret Manager calls ran under %q (%d calls), want only Bearer metadata-not-a-secret", got, calls)
				}
				return
			}
			if err == nil {
				t.Fatalf("OpenWriter signed in; want a refusal saying %q", row.says)
			}
			for _, said := range row.says {
				if !strings.Contains(err.Error(), said) {
					t.Fatalf("the refusal %q does not say %q", err, said)
				}
			}
			if strings.Contains(err.Error(), row.saysNot) {
				t.Fatalf("the refusal %q says %q", err, row.saysNot)
			}
			if got, calls := fake.CalledUnder(); calls != 0 {
				t.Fatalf("Secret Manager saw %d calls under %q, want none", calls, got)
			}
		})
	}
}

// orderSetup is the sources of the order of credential sources useOrderSources makes present,
// each on top of the ones before it: a service-account key file for each email it names, and the
// value of each variable it names.
type orderSetup struct {
	WellKnown, ChosenConfig, ChosenAccount, CredentialsFile, LentToken string
}

// useOrderSources makes present each source setup names, writing the key files with tokenURI as
// their token endpoint: the well-known credentials file in dir, a credentials file
// GOOGLE_APPLICATION_CREDENTIALS names, CLOUDSDK_ACTIVE_CONFIG_NAME, CLOUDSDK_CORE_ACCOUNT and a
// lent access token.
func useOrderSources(t *testing.T, dir, tokenURI string, setup orderSetup) {
	t.Helper()
	if setup.WellKnown != "" {
		gcptest.WriteServiceAccountFile(t, filepath.Join(dir, "application_default_credentials.json"), setup.WellKnown, tokenURI)
	}
	if setup.ChosenConfig != "" {
		t.Setenv("CLOUDSDK_ACTIVE_CONFIG_NAME", setup.ChosenConfig)
	}
	if setup.ChosenAccount != "" {
		t.Setenv("CLOUDSDK_CORE_ACCOUNT", setup.ChosenAccount)
	}
	if setup.CredentialsFile != "" {
		path := filepath.Join(t.TempDir(), "credentials.json")
		gcptest.WriteServiceAccountFile(t, path, setup.CredentialsFile, tokenURI)
		t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", path)
	}
	if setup.LentToken != "" {
		t.Setenv("CLOUDSDK_AUTH_ACCESS_TOKEN", setup.LentToken)
	}
}
