package cipherclient

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"cloud.google.com/go/auth/credentials"
	"github.com/googleapis/enterprise-certificate-proxy/client/util"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/internal/oauthrefusal"
	"github.com/sjawhar/envoy/internal/redact"
)

const (
	credentialsFileVar   = "GOOGLE_APPLICATION_CREDENTIALS"
	certificateConfigVar = "GOOGLE_API_CERTIFICATE_CONFIG"
)

// Skipped is one place DetectMachineIdentity looked and found nothing it could trade, and why, in
// words a refusal prints as they stand.
type Skipped struct {
	Source, Reason string
}

// DetectMachineIdentity is the first identity this machine holds for audience, the Google
// exchange audience the broker names, with every place it looked before that one and why it had
// nothing: (a) the external_account credential file GOOGLE_APPLICATION_CREDENTIALS names, taken
// when it names a service account to act as; (b) the Compute Engine metadata server, taken when
// one answers within googleidentity.ProbeTimeout. It answers nil and no error where neither holds
// one, which is a machine with no identity of its own rather than a fault. A place that is present
// but broken — a credentials file that does not parse, a metadata server that answers with a
// fault — is an error, and nothing after it is tried. Nothing here verifies a token: the broker
// does that.
func DetectMachineIdentity(ctx context.Context, audience string) (Source, []Skipped, error) {
	var skipped []Skipped
	skip := func(source, reason string) { skipped = append(skipped, Skipped{Source: source, Reason: reason}) }

	if found, reason, err := externalAccountFor(audience); err != nil {
		return nil, skipped, err
	} else if found != nil {
		return found, skipped, nil
	} else {
		skip("credentials file", reason)
	}

	if _, err := googleidentity.Probe(ctx); errors.Is(err, googleidentity.ErrNoMetadataServer) {
		skip("metadata server", "no Google metadata server")
		return nil, skipped, nil
	} else if err != nil {
		return nil, skipped, err
	}
	return &MetadataIdentity{Audience: audience, FromBroker: true}, skipped, nil
}

func externalAccountFor(audience string) (Source, string, error) {
	file := os.Getenv(credentialsFileVar)
	if file == "" {
		return nil, credentialsFileVar + " is unset", nil
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, "", fmt.Errorf("read the credentials file %s names: %w", credentialsFileVar, redact.File(err))
	}
	var head struct {
		Type          string `json:"type"`
		Impersonation string `json:"service_account_impersonation_url"`
	}
	if json.Unmarshal(data, &head) != nil {
		return nil, "", fmt.Errorf("the credentials file %s names is not JSON", credentialsFileVar)
	}
	if head.Type != string(credentials.ExternalAccount) || head.Impersonation == "" {
		kind := "another kind of"
		if credentialKinds[head.Type] {
			kind = fmt.Sprintf("a %q", head.Type)
		}
		return nil, fmt.Sprintf("the credentials file %s names is %s credential, not an external_account with a service account to act as", credentialsFileVar, kind), nil
	}
	if repeated, err := repeatsKey(data, credentialFieldsType); err != nil {
		return nil, "", fmt.Errorf("the credentials file %s names is not JSON", credentialsFileVar)
	} else if repeated {
		return nil, "", errCredentialRepeatsKey
	}
	account := impersonatedAccount(head.Impersonation)
	if account == "" {
		return nil, "", fmt.Errorf("the credentials file %s names has a service_account_impersonation_url that names no service account", credentialsFileVar)
	}
	return &ExternalAccountIdentity{CredentialsJSON: data, ServiceAccount: account, Audience: audience, HTTP: HTTPClient()}, "", nil
}

var credentialKinds = map[string]bool{
	string(credentials.ServiceAccount): true, string(credentials.AuthorizedUser): true, string(credentials.ExternalAccount): true,
	string(credentials.ExternalAccountAuthorizedUser): true, string(credentials.ImpersonatedServiceAccount): true,
	string(credentials.GDCHServiceAccount): true,
}

func impersonatedAccount(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	account, _, _ := strings.Cut(path.Base(u.Path), ":")
	if account == "." || account == "/" {
		return ""
	}
	return account
}

// ExternalAccountIdentity is the identity of a workload that holds an external_account credential
// file (workload identity federation) naming a service account to act as. The file may take its
// subject token from any credential_source cloud.google.com/go/auth reads, and which one decides
// the token that IAM Credentials' generateIdToken spends on the identity token the broker reads,
// for Audience and with includeEmail set, and so the IAM grants the account needs:
//
//   - A file, a URL, an executable or AWS, as golang.org/x/oauth2 read them before: the file's own
//     exchange at the security token service and its service_account_impersonation_url (IAM
//     Credentials' generateAccessToken) mint the account's access token, which generateIdToken
//     spends. The federation's principal needs getAccessToken on the account
//     (roles/iam.workloadIdentityUser carries it), and the account needs getOpenIdToken on itself
//     (roles/iam.serviceAccountOpenIdTokenCreator). An executable is told the account
//     (GOOGLE_EXTERNAL_ACCOUNT_IMPERSONATED_EMAIL).
//   - An X.509 certificate whose configuration names a workload certificate and key
//     (certificateFailure), which no client read before: the exchange's federated access token is
//     spent on generateIdToken itself, and the impersonation URL only names the account, as
//     cloud.google.com/go/auth's own credentials/idtoken does for an external_account credential
//     (baseCredsForImpersonation). The federation's principal needs getOpenIdToken on the account
//     (roles/iam.workloadIdentityUser carries it), and the account needs no role on itself.
type ExternalAccountIdentity struct {
	CredentialsJSON   []byte
	ServiceAccount    string
	Audience          string
	HTTP              *http.Client
	IAMCredentialsURL string
}

// Describe names the identity in every trade's log line and error: the audience, the broker's
// Google exchange audience, as internal/redact's allow-list prints a URL, and by what it is where
// that withholds it, since it is text a broker's settings answer wrote; and the account where it
// is a service account's email or unique id (ServiceAccountWords), else by the credentials file
// that names it, since the file is a credential's place.
func (e *ExternalAccountIdentity) Describe() string {
	audience := "the Google exchange audience the broker names"
	if redact.Clean(e.Audience) {
		audience = e.Audience
	}
	return "a Google identity token for " + audience + " minted as " + e.account() + " through the external_account credential " + credentialsFileVar + " names"
}

func (e *ExternalAccountIdentity) account() string {
	return ServiceAccountWords(e.ServiceAccount, credentialsFileVar)
}

var errCredentialUnread = errors.New("the external_account credential " + credentialsFileVar + " names is not one this client reads")

var errCredentialRepeatsKey = errors.New("the credentials file " + credentialsFileVar + " names repeats a key, which Google's library could read as another credential than this client does")

// Token mints the token generateIdToken spends, the account's access token or, for an X.509
// certificate, the federated one (ExternalAccountIdentity), and spends it on one generateIdToken.
// Every error names the step that failed and never a token, a part of the file or a library's
// text: cloud.google.com/go/auth's errors quote the paths the file names and the body of an
// answer (externalAccountFailure). The library logs nothing, whatever GOOGLE_SDK_GO_LOGGING_LEVEL
// says: its log of a request holds the subject token or the federated token, and of an answer the
// federated token or the account's.
//
// A credentials file that repeats a key is refused before anything reads it (repeatsKey). An
// X.509 certificate's credential is given to the library less its impersonation URL, and its
// files are checked (certificateFailure) as those bytes read, in the types the library decodes
// them into, before the library reads them. Its exchange goes out on the library's own client,
// which presents the certificate: the library takes a client it is given in place of its own
// wherever the credential names no certificate configuration (use_default_certificate_config), and
// that client presents none.
func (e *ExternalAccountIdentity) Token(ctx context.Context) (string, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*poolTimeout)
	defer cancel()
	if repeated, err := repeatsKey(e.CredentialsJSON, credentialFieldsType); err != nil {
		return "", "", errCredentialUnread
	} else if repeated {
		return "", "", errCredentialRepeatsKey
	}
	credential := e.CredentialsJSON
	fields, err := readCredentialFields(credential)
	if err != nil {
		return "", "", errCredentialUnread
	}
	certified := fields.certificate() != nil
	answered := &oauthrefusal.Recorder{}
	options := &credentials.DetectOptions{Scopes: []string{poolScope}, Logger: slog.New(slog.DiscardHandler)}
	if !certified {
		options.Client = oauthrefusal.Client(e.HTTP, answered)
	} else {
		if credential, err = withoutImpersonation(credential); err != nil {
			return "", "", errCredentialUnread
		}
		if fields, err = readCredentialFields(credential); err != nil || fields.certificate() == nil {
			return "", "", errCredentialUnread
		}
		if reason := certificateFailure(*fields.certificate()); reason != "" {
			return "", "", e.mintFailure(certified, reason)
		}
	}
	creds, err := credentials.NewCredentialsFromJSON(credentials.ExternalAccount, credential, options)
	if err != nil {
		if reason := credentialFileFailure(fields); reason != "" {
			return "", "", e.mintFailure(certified, reason)
		}
		return "", "", errCredentialUnread
	}
	access, err := creds.Token(ctx)
	if err != nil {
		return "", "", e.mintFailure(certified, externalAccountFailure(fields, answered, err))
	}
	if access.Value == "" {
		return "", "", e.mintFailure(certified, "the exchange answered no access token")
	}
	token, err := generateIDToken(ctx, e.HTTP, e.IAMCredentialsURL, e.ServiceAccount, e.account(), e.Audience, access.Value)
	if err != nil {
		return "", "", err
	}
	return token, oauthwire.SubjectTokenTypeGoogle, nil
}

func (e *ExternalAccountIdentity) mintFailure(certified bool, reason string) error {
	if certified {
		return fmt.Errorf("mint a federated access token with the external_account credential %s names, to act as %s: %s", credentialsFileVar, e.account(), reason)
	}
	return fmt.Errorf("mint an access token as %s with the external_account credential %s names: %s", e.account(), credentialsFileVar, reason)
}

func withoutImpersonation(credential []byte) ([]byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(credential, &fields); err != nil {
		return nil, err
	}
	for key := range fields {
		if strings.EqualFold(key, "service_account_impersonation_url") {
			delete(fields, key)
		}
	}
	return json.Marshal(fields)
}

type credentialFields struct {
	Type                     string                 `json:"type"`
	ClientID                 string                 `json:"client_id"`
	ClientSecret             string                 `json:"client_secret"`
	Audience                 string                 `json:"audience"`
	SubjectTokenType         string                 `json:"subject_token_type"`
	Impersonation            string                 `json:"service_account_impersonation_url"`
	TokenURL                 string                 `json:"token_url"`
	Source                   *credentialSource      `json:"credential_source,omitempty"`
	TokenInfoURL             string                 `json:"token_info_url"`
	ImpersonationLifetime    *impersonationLifetime `json:"service_account_impersonation,omitempty"`
	QuotaProjectID           string                 `json:"quota_project_id"`
	WorkforcePoolUserProject string                 `json:"workforce_pool_user_project"`
	UniverseDomain           string                 `json:"universe_domain"`
}

var credentialFieldsType = reflect.TypeFor[credentialFields]()

type credentialSource struct {
	File                        string             `json:"file"`
	URL                         string             `json:"url"`
	Headers                     map[string]string  `json:"headers"`
	Executable                  *executableSource  `json:"executable,omitempty"`
	Certificate                 *certificateSource `json:"certificate"`
	EnvironmentID               string             `json:"environment_id"`
	RegionURL                   string             `json:"region_url"`
	RegionalCredVerificationURL string             `json:"regional_cred_verification_url"`
	CredVerificationURL         string             `json:"cred_verification_url"`
	IMDSv2SessionTokenURL       string             `json:"imdsv2_session_token_url"`
	Format                      *subjectFormat     `json:"format,omitempty"`
}

type executableSource struct {
	Command       string `json:"command"`
	TimeoutMillis int    `json:"timeout_millis"`
	OutputFile    string `json:"output_file"`
}

type subjectFormat struct {
	Type                  string `json:"type"`
	SubjectTokenFieldName string `json:"subject_token_field_name"`
}

type impersonationLifetime struct {
	TokenLifetimeSeconds int `json:"token_lifetime_seconds"`
}

func readCredentialFields(credential []byte) (credentialFields, error) {
	var fields credentialFields
	err := json.Unmarshal(credential, &fields)
	return fields, err
}

func (f credentialFields) certificate() *certificateSource {
	if f.Source == nil {
		return nil
	}
	return f.Source.Certificate
}

func (f credentialFields) file() string {
	if f.Source == nil {
		return ""
	}
	return f.Source.File
}

type certificateSource struct {
	Config     string `json:"certificate_config_location"`
	UseDefault bool   `json:"use_default_certificate_config"`
	TrustChain string `json:"trust_chain_path"`
}

func externalAccountFailure(fields credentialFields, answered *oauthrefusal.Recorder, err error) string {
	if reason := credentialFileFailure(fields); reason != "" {
		return reason
	}
	token := fields.TokenURL
	if token == "" {
		token = defaultTokenURL
	}
	tokenURL, _ := url.Parse(token)
	status, body, host := answered.Status, answered.Answer(), answered.Host
	if status == 0 && fields.certificate() != nil && tokenURL != nil {
		if quoted := libraryAnswer.FindStringSubmatch(err.Error()); quoted != nil {
			status, _ = strconv.Atoi(quoted[1])
			body, host = []byte(quoted[2]), tokenURL.Host
		}
	}
	if status/100 <= 2 {
		return redact.Class(err).Error()
	}
	service := "the subject token source its credential_source names"
	switch {
	case host == "sts.googleapis.com" || host == "sts.mtls.googleapis.com":
		service = "Google's security token service"
	case host == "iamcredentials.googleapis.com":
		service = "IAM Credentials"
	case tokenURL != nil && host == tokenURL.Host:
		service = "the token service the credential names"
	}
	return service + ": " + redact.Answered(status, body)
}

var libraryAnswer = regexp.MustCompile(`(?s)\Acredentials: status code ([0-9]{3}): (.*)\z`)

const defaultTokenURL = "https://sts.googleapis.com/v1/token"

func credentialFileFailure(fields credentialFields) string {
	if file := fields.file(); file != "" {
		if err := opens(file); err != nil {
			return "read the subject token file its credential_source names: " + redact.File(err).Error()
		}
	}
	if certificate := fields.certificate(); certificate != nil {
		return certificateFailure(*certificate)
	}
	return ""
}

// CredentialsFileFailure is why a credentials file must not be handed to Google's library, in
// words that print no path and no part of it, and "" where it may be. A file that is not JSON
// (json.Valid) answers "", for its reader's own refusal, and so does a file of another type than
// external_account, of which this client reads only its type, as every reader decodes it. An
// external_account file is refused where it repeats a key (repeatsKey), or where it does not
// decode into the types the library decodes it into, so that the library refuses it too (a field
// the library reads that holds another JSON type, such as a token_url that is a number), or where
// it is an X.509 certificate's whose files cannot be used (certificateFailure). Any reader that
// hands a credentials file to the library calls it first, on the bytes it hands over: the secret
// forms' sign-in (cmd/cipher), as the machine source does in Token.
func CredentialsFileFailure(credential []byte) string {
	const unread = "it is not an external_account credential that Google's library reads"
	if !json.Valid(credential) {
		return ""
	}
	var kind struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(credential, &kind) != nil || kind.Type != string(credentials.ExternalAccount) {
		return ""
	}
	if repeated, err := repeatsKey(credential, credentialFieldsType); err != nil {
		return unread
	} else if repeated {
		return "it repeats a key, which Google's library could read as another credential than this client does"
	}
	fields, err := readCredentialFields(credential)
	if err != nil {
		return unread
	}
	if fields.certificate() == nil {
		return ""
	}
	return certificateFailure(*fields.certificate())
}

func certificateFailure(source certificateSource) string {
	var chain []byte
	if source.TrustChain != "" {
		var err error
		if chain, err = os.ReadFile(source.TrustChain); err != nil {
			return "read the trust chain its credential_source names: " + redact.File(err).Error()
		}
	}
	if source.Config != "" && source.UseDefault {
		return "its credential_source names a certificate configuration and asks for the default one too, which Google's library refuses"
	}
	config, what := source.Config, "the certificate configuration its credential_source names"
	if config == "" && source.UseDefault {
		config, what = util.GetConfigFilePathFromEnv(), "the default certificate configuration "+certificateConfigVar+" names"
		if config == "" {
			config, what = util.GetDefaultConfigFilePath(), "gcloud's default certificate configuration"
		}
	}
	if config == "" {
		return ""
	}
	data, err := os.ReadFile(config)
	if err != nil {
		return "read " + what + ": " + redact.File(err).Error()
	}
	if repeated, err := repeatsKey(data, certificateConfigType); err != nil {
		return what + " is not JSON"
	} else if repeated {
		return what + " repeats a key"
	}
	var parsed certificateConfig
	if json.Unmarshal(data, &parsed) != nil {
		return what + " is not JSON"
	}
	workload := parsed.CertConfigs.Workload
	if workload == nil || workload.CertPath == "" || workload.KeyPath == "" {
		return what + " holds no workload certificate and private key"
	}
	cert, err := os.ReadFile(workload.CertPath)
	if err != nil {
		return "read the certificate its certificate configuration names: " + redact.File(err).Error()
	}
	key, err := os.ReadFile(workload.KeyPath)
	if err != nil {
		return "read the private key its certificate configuration names: " + redact.File(err).Error()
	}
	leaf := pemCertificate(cert)
	if leaf == nil {
		return "the certificate its certificate configuration names is not a PEM certificate"
	}
	if _, err := tls.X509KeyPair(cert, key); err != nil {
		return "the private key its certificate configuration names is not the certificate's PEM private key"
	}
	return trustChainFailure(chain, leaf)
}

type certificateConfig struct {
	CertConfigs struct {
		Workload *struct {
			CertPath string `json:"cert_path"`
			KeyPath  string `json:"key_path"`
		} `json:"workload"`
	} `json:"cert_configs"`
}

var certificateConfigType = reflect.TypeFor[certificateConfig]()

func pemCertificate(data []byte) *x509.Certificate {
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil
	}
	certificate, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil
	}
	return certificate
}

const pemCertificateHeader = "-----BEGIN CERTIFICATE-----"

func trustChainFailure(chain []byte, leaf *x509.Certificate) string {
	read := 0
	for _, block := range strings.Split(string(chain), pemCertificateHeader) {
		if block = strings.TrimSpace(block); block == "" {
			continue
		}
		certificate := pemCertificate([]byte(pemCertificateHeader + "\n" + block))
		if certificate == nil {
			return "the trust chain its credential_source names is not PEM certificates"
		}
		if read > 0 && bytes.Equal(certificate.Raw, leaf.Raw) {
			return "the trust chain its credential_source names holds the certificate below its top"
		}
		read++
	}
	return ""
}

func opens(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.IsDir() {
		return &fs.PathError{Op: "read", Path: path, Err: syscall.EISDIR}
	}
	return nil
}

func repeatsKey(data []byte, schema reflect.Type) (bool, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if repeated, err := repeatsIn(dec, schema); err != nil || repeated {
		return repeated, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return false, errors.New("more than one JSON value")
	}
	return false, nil
}

func repeatsIn(dec *json.Decoder, schema reflect.Type) (bool, error) {
	token, err := dec.Token()
	if err == io.EOF {
		return false, io.ErrUnexpectedEOF
	}
	if err != nil {
		return false, err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return false, nil
	}
	for schema != nil && schema.Kind() == reflect.Pointer {
		schema = schema.Elem()
	}
	seen := map[string]bool{}
	for dec.More() {
		value := schema
		if delim == '{' {
			token, err := dec.Token()
			if err != nil {
				return false, err
			}
			key, _ := token.(string)
			place, in, decoded := placeOf(schema, key)
			if decoded {
				if seen[place] {
					return true, nil
				}
				seen[place] = true
			}
			value = in
		} else if schema != nil && (schema.Kind() == reflect.Slice || schema.Kind() == reflect.Array) {
			value = schema.Elem()
		} else if schema == nil || schema.Kind() != reflect.Interface {
			value = nil
		}
		if repeated, err := repeatsIn(dec, value); err != nil || repeated {
			return repeated, err
		}
	}
	_, err = dec.Token()
	return false, err
}

func placeOf(schema reflect.Type, key string) (place string, value reflect.Type, decoded bool) {
	if schema == nil {
		return "", nil, false
	}
	switch schema.Kind() {
	case reflect.Struct:
		folded := foldKey(key)
		for i := range schema.NumField() {
			field := schema.Field(i)
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			if name == "" {
				name = field.Name
			}
			if foldKey(name) == folded {
				return name, field.Type, true
			}
		}
		return "", nil, false
	case reflect.Map:
		return key, schema.Elem(), true
	case reflect.Interface:
		return key, schema, true
	}
	return "", nil, false
}

func foldKey(key string) string {
	var folded strings.Builder
	for _, r := range key {
		if r < utf8.RuneSelf {
			if 'a' <= r && r <= 'z' {
				r -= 'a' - 'A'
			}
			folded.WriteRune(r)
			continue
		}
		for {
			next := unicode.SimpleFold(r)
			if next <= r {
				r = next
				break
			}
			r = next
		}
		folded.WriteRune(r)
	}
	return folded.String()
}
