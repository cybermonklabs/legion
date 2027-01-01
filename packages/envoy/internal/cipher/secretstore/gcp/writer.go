package gcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"cloud.google.com/go/auth/credentials"
	"cloud.google.com/go/auth/oauth2adapt"
	secretmanager "cloud.google.com/go/secretmanager/apiv1"
	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/googleidentity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
	"github.com/cybermonklabs/legion/packages/envoy/internal/shellword"
)

type writerSettings struct {
	SecretsPrefix, GCPProject, KMSKeyName string
	answer                                func(string) string
}

func settingsOf(s secretstore.Settings) writerSettings {
	return writerSettings{SecretsPrefix: s.Prefix, GCPProject: s.Fields["gcp_project"], KMSKeyName: s.Fields["kms_key_name"], answer: s.Print}
}

func (s writerSettings) words(text string) string { return s.answer(text) }

func checkSettingsKMSKeyName(settings writerSettings) error {
	if err := ValidPrefix(settings.SecretsPrefix); err != nil {
		return fmt.Errorf("the broker's settings name an invalid secrets_prefix: %s", settings.words(err.Error()))
	}
	if project := Project(settings.SecretsPrefix); settings.GCPProject != project {
		return fmt.Errorf("the broker's settings name project %s, but its secrets prefix %s is in project %s: the broker's settings are inconsistent", settings.words(settings.GCPProject), settings.words(settings.SecretsPrefix), settings.words(project))
	}
	if err := ValidKeyName(settings.KMSKeyName); err != nil {
		return fmt.Errorf("the broker's settings name an invalid KMS key name: %s", settings.words(err.Error()))
	}
	return nil
}

func loadCredentialsFile(ctx context.Context, path string) (*google.Credentials, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if reason := cipherclient.CredentialsFileFailure(data); reason != "" {
		return nil, fileRefusal(reason)
	}
	var file struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(data, &file) != nil {
		return nil, errUnloadableCredentials
	}
	if file.Type == string(google.ExternalAccount) {
		return externalAccountCredentials(data)
	}
	creds, err := google.CredentialsFromJSONWithType(ctx, data, google.CredentialsType(file.Type), secretmanager.DefaultAuthScopes()...)
	if err != nil {
		return nil, errUnloadableCredentials
	}
	return creds, nil
}

func externalAccountCredentials(data []byte) (*google.Credentials, error) {
	creds, err := credentials.NewCredentialsFromJSON(credentials.ExternalAccount, data, &credentials.DetectOptions{
		Scopes: secretmanager.DefaultAuthScopes(),
		Logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		return nil, errUnloadableCredentials
	}
	return oauth2adapt.Oauth2CredentialsFromAuthCredentials(creds), nil
}

type fileRefusal string

func (r fileRefusal) Error() string { return string(r) }

var errUnloadableCredentials = errors.New("holds no Google Cloud credential this command can load")

func credentialsFileRefusal(file string, err error) error {
	var refusal fileRefusal
	switch {
	case errors.Is(err, errUnloadableCredentials):
		return fmt.Errorf("%s %w", file, errUnloadableCredentials)
	case errors.As(err, &refusal):
		return fmt.Errorf("%s: %w", file, refusal)
	}
	return fmt.Errorf("read %s: %w", file, redact.File(err))
}

const metadataGenericPrincipal = "this machine's or this pod's identity"

func metadataToken(ctx context.Context) (*google.Credentials, error) {
	return MetadataTokenOn(clock.Real())(ctx)
}

func MetadataTokenOn(clk clock.Clock) func(context.Context) (*google.Credentials, error) {
	return func(context.Context) (*google.Credentials, error) {
		source := googleidentity.AccessTokenSourceOn(clk)
		first, err := source.Token()
		if err != nil {
			return nil, err
		}
		return &google.Credentials{TokenSource: oauth2.ReuseTokenSource(first, source)}, nil
	}
}

func metadataPrincipal(ctx context.Context) string {
	return MetadataPrincipalOn(clock.Real())(ctx)
}

func MetadataPrincipalOn(clk clock.Clock) func(context.Context) string {
	return func(ctx context.Context) string {
		email, err := googleidentity.ProbeOn(ctx, clk)
		if err != nil {
			return ""
		}
		return email
	}
}

const UserinfoURL = "https://www.googleapis.com/oauth2/v2/userinfo"

func userinfo(_ context.Context, creds *google.Credentials) (string, error) {
	httpClient := &http.Client{Transport: &oauth2.Transport{
		Base: cipherclient.HTTPClient().Transport, Source: oauth2.ReuseTokenSource(nil, creds.TokenSource),
	}}
	resp, err := httpClient.Get(UserinfoURL)
	if err != nil {
		return "", fmt.Errorf("read the Google sign-in's email from %s: %w", UserinfoURL, redact.Class(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return "", fmt.Errorf("read the Google sign-in's email from %s: %s", UserinfoURL, redact.Answered(resp.StatusCode, body))
	}
	var userinfo struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&userinfo); err != nil {
		return "", fmt.Errorf("decode the Google sign-in's email: %w", err)
	}
	return userinfo.Email, nil
}

func dialClient(ctx context.Context, creds *google.Credentials, interceptor grpc.UnaryClientInterceptor) (*secretmanager.Client, error) {
	return secretmanager.NewClient(ctx, option.WithCredentials(creds), option.WithLogger(slog.New(slog.DiscardHandler)),
		option.WithGRPCDialOption(grpc.WithChainUnaryInterceptor(interceptor)))
}

const principalUnknown = "principal unknown"

func unreadPrincipal(account string) string {
	return account + " (" + principalUnknown + ": gcloud's auth settings could not be read)"
}

func personAccount(email string) bool {
	lower := strings.ToLower(email)
	return policy.ValidPersonOwner(lower) && !strings.HasSuffix(lower, ".gserviceaccount.com")
}

func newWriter(ctx context.Context, settings writerSettings, run secretstore.RunChild, deadline secretstore.CallDeadline, opts Options) (*writer, error) {
	b := &writer{settings: settings, run: run, deadline: deadline, opts: opts}
	if err := b.signIn(ctx); err != nil {
		return nil, err
	}
	client, err := b.opts.ClientDial(ctx, b.storeCredentials(), b.storeInterceptor)
	if err != nil {
		return nil, fmt.Errorf("create the Secret Manager client: %w", err)
	}
	b.client = client
	b.Store = New(client, settings.KMSKeyName)
	b.Store.Words = secretstore.ClientWords{}
	return b, nil
}

const brokerIdentity = "the broker's own Google identity"

func newBrokerWriter(store Store, prefix string) *writer {
	settings := writerSettings{SecretsPrefix: prefix, GCPProject: Project(prefix), KMSKeyName: store.KeyName, answer: func(text string) string { return text }}
	return &writer{Store: store, settings: settings, client: store.Client, sourcePhrase: brokerIdentity, principal: "application default credentials", broker: true}
}

func (b *writer) storeCredentials() *google.Credentials {
	tokens := b.creds.TokenSource
	if b.source == sourceCredentialsFile || b.source == sourceWellKnownFile {
		tokens = redactedTokens{tokens}
	}
	b.tokens = &storeTokens{TokenSource: tokens}
	return &google.Credentials{
		ProjectID: b.creds.ProjectID, TokenSource: b.tokens, JSON: b.creds.JSON,
		UniverseDomainProvider: b.creds.GetUniverseDomain,
	}
}

type redactedTokens struct{ oauth2.TokenSource }

func (s redactedTokens) Token() (*oauth2.Token, error) {
	token, err := s.TokenSource.Token()
	if err != nil {
		return nil, errors.New("fetch an access token with the credentials file: " + redact.Class(err).Error())
	}
	return token, nil
}

func (b *writer) signIn(ctx context.Context) error {
	var absent []string
	skip := func(source gcpSource, why string) { absent = append(absent, source.name()+": "+why) }

	if token := os.Getenv("CLOUDSDK_AUTH_ACCESS_TOKEN"); token != "" {
		b.source, b.sourcePhrase, b.principal = sourceLentToken, "the access token in CLOUDSDK_AUTH_ACCESS_TOKEN", principalUnknown
		b.creds = &google.Credentials{TokenSource: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: token, TokenType: "Bearer"})}
		return nil
	}
	skip(sourceLentToken, "unset")

	if path := os.Getenv("GOOGLE_APPLICATION_CREDENTIALS"); path != "" {
		const file = "the credentials file GOOGLE_APPLICATION_CREDENTIALS names"
		creds, err := b.opts.CredentialsFile(ctx, path)
		if err != nil {
			return credentialsFileRefusal(file, err)
		}
		if abs, err := filepath.Abs(path); err == nil {
			path = abs
		}
		b.source, b.sourcePhrase, b.principal, b.creds, b.credentialsFile = sourceCredentialsFile, file, credentialsFilePrincipal(creds), creds, path
		return nil
	}
	skip(sourceCredentialsFile, "unset")

	if config, account := os.Getenv("CLOUDSDK_ACTIVE_CONFIG_NAME"), os.Getenv("CLOUDSDK_CORE_ACCOUNT"); config != "" || account != "" {
		if config != "" && !slices.Contains(gcloudConfigurations(), config) {
			return fmt.Errorf("CLOUDSDK_ACTIVE_CONFIG_NAME names a gcloud configuration this machine does not hold (not printed; gcloud configurations here: %s)", gcloudConfigurationList())
		}
		phrase := fmt.Sprintf("the gcloud configuration %s (CLOUDSDK_ACTIVE_CONFIG_NAME)", config)
		if account != "" {
			phrase = "the gcloud account (CLOUDSDK_CORE_ACCOUNT)"
		}
		gcloud, err := findGcloud(b.opts, b.run, b.deadline)
		if err != nil {
			return fmt.Errorf("%s: %w", phrase, err)
		}
		return b.signInWithGcloud(ctx, sourceChosenGcloud, phrase, gcloud, config, nil)
	}
	skip(sourceChosenGcloud, "both unset")

	if path := WellKnownCredentialsFile(); path == "" {
		skip(sourceWellKnownFile, "no gcloud configuration directory (CLOUDSDK_CONFIG and HOME are unset)")
	} else if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		skip(sourceWellKnownFile, "absent")
	} else {
		creds, err := b.opts.CredentialsFile(ctx, path)
		if err != nil {
			return credentialsFileRefusal(wellKnownCredentialsName(), err)
		}
		b.source, b.sourcePhrase, b.principal, b.creds = sourceWellKnownFile, wellKnownCredentialsName(), credentialsFilePrincipal(creds), creds
		return nil
	}

	if gcloud, err := findGcloud(b.opts, b.run, b.deadline); err != nil {
		skip(sourceActiveGcloud, "no gcloud on PATH")
	} else {
		accounts, active, err := gcloudLogins(ctx, gcloud)
		if err != nil {
			return fmt.Errorf("%s: %w", sourceActiveGcloud.name(), err)
		}
		if len(accounts) == 0 {
			skip(sourceActiveGcloud, "gcloud holds no login")
		} else {
			return b.signInWithGcloud(ctx, sourceActiveGcloud, fmt.Sprintf("the active gcloud account (gcloud configuration %s)", activeGcloudConfiguration()), gcloud, "", &gcloudLoginList{accounts, active})
		}
	}

	creds, err := b.opts.MetadataToken(ctx)
	switch {
	case errors.Is(err, googleidentity.ErrNoMetadataServer):
		skip(sourceMetadata, err.Error())
	case err != nil:
		return fmt.Errorf("ask the metadata server for this machine's access token: %w", err)
	default:
		principal := b.opts.MetadataPrincipal(ctx)
		if !cipherclient.ServiceAccountShaped(principal) {
			principal = metadataGenericPrincipal
		}
		b.source, b.sourcePhrase, b.principal, b.creds = sourceMetadata, "the metadata server", principal, creds
		return nil
	}
	return fmt.Errorf("found no Google credential: this command takes the first of these that is present, and none is: %s. Sign in with `gcloud auth login`, or set one of the variables named", strings.Join(absent, "; "))
}

func (b *writer) signInWithGcloud(ctx context.Context, source gcpSource, phrase string, gcloud gcloudCommand, chosen string, listed *gcloudLoginList) error {
	if listed == nil {
		accounts, active, err := gcloudLogins(ctx, gcloud)
		if err != nil {
			return fmt.Errorf("%s: %w", phrase, err)
		}
		listed = &gcloudLoginList{accounts, active}
	}
	configured := ""
	if chosen != "" {
		var err error
		if configured, err = gcloudConfigurationAccount(chosen); err != nil {
			return fmt.Errorf("%s: %w", phrase, err)
		}
	}
	settings, settingsErr := readGcloudSettings(ctx, gcloud)
	account, err := chooseGcloudAccount(chosen, listed.accounts, listed.active, configured)
	if err != nil {
		return fmt.Errorf("%s: %w", phrase, err)
	}
	tokens := gcloudToken{ctx: ctx, gcloud: gcloud, account: account}
	first, err := tokens.Token()
	if err != nil {
		return fmt.Errorf("%s: %w", phrase, err)
	}
	principal := settings.principal(account)
	if settingsErr != nil {
		principal = unreadPrincipal(account)
	}
	b.source, b.sourcePhrase, b.principal, b.gcloudAccount = source, phrase, principal, account
	b.creds = &google.Credentials{TokenSource: oauth2.ReuseTokenSource(first, tokens)}
	return nil
}

func credentialsFilePrincipal(creds *google.Credentials) string {
	var parsed struct {
		ClientEmail      string `json:"client_email"`
		ImpersonationURL string `json:"service_account_impersonation_url"`
	}
	if err := json.Unmarshal(creds.JSON, &parsed); err != nil {
		return principalUnknown
	}
	account := parsed.ClientEmail
	if _, rest, ok := strings.Cut(parsed.ImpersonationURL, "/serviceAccounts/"); account == "" && ok {
		account, _, _ = strings.Cut(rest, ":")
	}
	if account == "" {
		return principalUnknown
	}
	return cipherclient.ServiceAccountWords(account, "the credentials file")
}

type writer struct {
	Store
	settings        writerSettings
	run             secretstore.RunChild
	deadline        secretstore.CallDeadline
	opts            Options
	client          *secretmanager.Client
	creds           *google.Credentials
	source          gcpSource
	sourcePhrase    string
	principal       string
	gcloudAccount   string
	credentialsFile string
	tokens          *storeTokens
	broker          bool
}

func (b *writer) parent() string { return "projects/" + b.settings.GCPProject }

func (b *writer) displayName(id string) string {
	return policy.DisplayName(b.settings.SecretsPrefix, id)
}

func (b *writer) PersonEmail(ctx context.Context) (string, error) {
	email, err := b.opts.Userinfo(ctx, b.creds)
	switch {
	case err != nil:
		return "", fmt.Errorf("Google's userinfo endpoint does not name the account behind %s, as it names none for a token without an email scope: %w", b.sourcePhrase, err)
	case email == "":
		return "", fmt.Errorf("Google's userinfo endpoint names no email for %s", b.sourcePhrase)
	case !personAccount(email) && cipherclient.ServiceAccountShaped(email):
		return "", fmt.Errorf("Google's userinfo endpoint names %s as the service account %s, which is no person's email", b.sourcePhrase, email)
	case !personAccount(email):
		return "", fmt.Errorf("Google's userinfo endpoint names %s as an account that is no person's email (not printed: it has neither a person's email's shape nor a service account's)", b.sourcePhrase)
	}
	return strings.ToLower(email), nil
}

func (b *writer) Identity() string { return b.sourcePhrase + ": " + b.principal }

func (b *writer) ChooseAnother() string {
	if b.broker {
		return "the deployment grants the broker's own identity what it lacks on the agent secrets"
	}
	configurations := " (gcloud configurations here: " + gcloudConfigurationList() + ")"
	account := os.Getenv("CLOUDSDK_CORE_ACCOUNT") != ""
	switch {
	case b.source == sourceLentToken:
		return "choose another by unsetting CLOUDSDK_AUTH_ACCESS_TOKEN, which outranks every other source, or by lending another token in it"
	case b.source == sourceCredentialsFile && account:
		return "choose another by naming another credentials file in GOOGLE_APPLICATION_CREDENTIALS, or by unsetting it, which outranks every gcloud source, to choose an account in CLOUDSDK_CORE_ACCOUNT, which outranks a configuration's account, or, with CLOUDSDK_CORE_ACCOUNT unset too, a gcloud configuration in CLOUDSDK_ACTIVE_CONFIG_NAME" + configurations
	case b.source == sourceCredentialsFile:
		return "choose another by naming another credentials file in GOOGLE_APPLICATION_CREDENTIALS, or by unsetting it, which outranks every gcloud source, to choose a gcloud configuration in CLOUDSDK_ACTIVE_CONFIG_NAME or an account in CLOUDSDK_CORE_ACCOUNT" + configurations
	case account:
		return "choose another with an account in CLOUDSDK_CORE_ACCOUNT, which outranks a configuration's account, or a credentials file in GOOGLE_APPLICATION_CREDENTIALS, or by unsetting CLOUDSDK_CORE_ACCOUNT to choose a gcloud configuration in CLOUDSDK_ACTIVE_CONFIG_NAME" + configurations
	}
	return "choose another with a gcloud configuration in CLOUDSDK_ACTIVE_CONFIG_NAME, an account in CLOUDSDK_CORE_ACCOUNT, or a credentials file in GOOGLE_APPLICATION_CREDENTIALS" + configurations
}

func (b *writer) RerunPrefix() string {
	prefix := ""
	switch b.source {
	case sourceCredentialsFile:
		prefix = "GOOGLE_APPLICATION_CREDENTIALS=" + shellword.Word(b.credentialsFile) + " "
	case sourceChosenGcloud:
		for _, name := range []string{"CLOUDSDK_ACTIVE_CONFIG_NAME", "CLOUDSDK_CORE_ACCOUNT"} {
			if value := os.Getenv(name); value != "" {
				prefix += name + "=" + shellword.Word(value) + " "
			}
		}
	}
	return prefix
}

func (b *writer) Set(ctx context.Context, id, value string) error {
	_, err := b.SetVersion(ctx, id, value)
	return err
}

func (b *writer) SetVersion(ctx context.Context, id, value string) (string, error) {
	version, err := b.addVersion(ctx, id, value)
	return version, gcpOutcome(err)
}

func gcpOutcome(err error) error {
	if err == nil || gcpDefiniteRefusal(err) {
		return err
	}
	return secretstore.OutcomeUnknown{Err: err}
}

func (b *writer) addVersion(ctx context.Context, parent, value string) (string, error) {
	version, err := b.client.AddSecretVersion(ctx, &secretmanagerpb.AddSecretVersionRequest{
		Parent:  parent,
		Payload: &secretmanagerpb.SecretPayload{Data: []byte(value)},
	})
	return version.GetName(), err
}

func (b *writer) CurrentTags(ctx context.Context, id string) (secretstore.HeldTags, error) {
	secret, err := b.client.GetSecret(ctx, &secretmanagerpb.GetSecretRequest{Name: id})
	if err != nil {
		return secretstore.HeldTags{}, err
	}
	return secretstore.HeldTags{Tags: secret.GetAnnotations(), Etag: secret.GetEtag(), Source: secret.GetName()}, nil
}

func (b *writer) ValueReadPermission() string {
	return "secretmanager.versions.access on the secret"
}

func (b *writer) TagReadPermission() string {
	return "secretmanager.secrets.get on the secret"
}

func (b *writer) SetTags(ctx context.Context, id string, held secretstore.HeldTags, tags map[string]string, _ secretstore.TagCheck) error {
	return b.updateAnnotations(ctx, id, held, func(annotations map[string]string) { maps.Copy(annotations, tags) })
}

func (b *writer) RemoveTags(ctx context.Context, id string, held secretstore.HeldTags, keys []string, _ secretstore.TagCheck) error {
	return b.updateAnnotations(ctx, id, held, func(annotations map[string]string) {
		for _, key := range keys {
			delete(annotations, key)
		}
	})
}

func (b *writer) updateAnnotations(ctx context.Context, id string, held secretstore.HeldTags, change func(map[string]string)) error {
	annotations := maps.Clone(held.Tags)
	if annotations == nil {
		annotations = map[string]string{}
	}
	change(annotations)
	_, err := b.client.UpdateSecret(ctx, &secretmanagerpb.UpdateSecretRequest{
		Secret: &secretmanagerpb.Secret{
			Name:        id,
			Annotations: annotations,
			Etag:        held.Etag,
		},
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"annotations"}},
	})
	if status.Code(err) == codes.FailedPrecondition {
		return fmt.Errorf("%w, so the store refused this write: %w", secretstore.ErrTagsChanged, err)
	}
	return gcpOutcome(err)
}

func (b *writer) Delete(ctx context.Context, id string) (time.Time, error) {
	expire := time.Now().UTC().Add(time.Duration(secretstore.RecoveryWindowDays) * 24 * time.Hour)
	_, err := b.client.UpdateSecret(ctx, &secretmanagerpb.UpdateSecretRequest{
		Secret: &secretmanagerpb.Secret{
			Name:       id,
			Expiration: &secretmanagerpb.Secret_ExpireTime{ExpireTime: timestamppb.New(expire)},
		},
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"expire_time"}},
	})
	if err != nil {
		return time.Time{}, gcpOutcome(err)
	}
	return expire, nil
}

func (b *writer) Restore(ctx context.Context, id string) error {
	_, err := b.client.UpdateSecret(ctx, &secretmanagerpb.UpdateSecretRequest{
		Secret:     &secretmanagerpb.Secret{Name: id},
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"expire_time"}},
	})
	return gcpOutcome(err)
}

func (b *writer) AccessDenied(err error) bool {
	return status.Code(err) == codes.PermissionDenied
}

func (b *writer) DefiniteRefusal(err error) bool { return gcpDefiniteRefusal(err) }

func (b *writer) Close() error { return b.client.Close() }

var _ secretstore.Writer = (*writer)(nil)
