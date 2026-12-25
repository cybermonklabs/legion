package seed

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/credentials/endpointcreds"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/stretchr/testify/require"
)

const (
	awsSecret  = "example/envoy/nats-nkey-seed-example-host-a"
	awsAccount = "000000000000"
	awsRegion  = "us-east-1"
	awsRoleARN = "arn:aws:iam::" + awsAccount + ":role/example"
)

type awsVersion struct {
	id, value string
	stages    []string
}

type awsFailure struct{ code, message string }

type fakeAWS struct {
	t  *testing.T
	mu sync.Mutex

	account   string
	exists    bool
	deletedAt float64
	versions  []awsVersion

	env        map[string]string
	baseConfig string
	client     *awshttp.BuildableClient

	calls      []string
	tokens     []string
	paths      []string
	unexpected []string

	failures                               map[string]awsFailure
	failAfterPut                           map[string]awsFailure
	pageSize                               int
	repeatToken                            bool
	putStages                              []string
	loseAnswers                            int
	racing                                 *awsVersion
	echoRequests                           bool
	generating                             bool
	staleLists, staleGets                  int
	staleViews                             int
	secretARN, secretAccount, secretRegion string
}

func newFakeAWS(t *testing.T) *fakeAWS {
	f := &fakeAWS{t: t, account: awsAccount, exists: true, secretAccount: awsAccount, secretRegion: awsRegion}
	t.Cleanup(func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, what := range f.unexpected {
			t.Errorf("the SDK sent a request the fake does not expect: %s", what)
		}
	})
	return f
}

func (f *fakeAWS) holding(values ...string) *fakeAWS {
	for i, v := range values {
		stages := []string(nil)
		if i == len(values)-1 {
			stages = []string{"AWSCURRENT"}
		}
		f.versions = append(f.versions, awsVersion{id: fmt.Sprintf("v%d", i+1), value: v, stages: stages})
	}
	return f
}

func (f *fakeAWS) written() bool { return len(f.tokens) > 0 }

func (f *fakeAWS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.paths = append(f.paths, r.URL.Path)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		f.reject(w, "unreadable body: "+err.Error())
		return
	}
	switch {
	case r.Method != http.MethodPost || r.URL.Path != "/":
		f.reject(w, r.Method+" "+r.URL.Path)
	case !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/"):
		f.reject(w, "a request not signed with the test's credentials")
	case r.Header.Get("X-Amz-Target") != "":
		target, ok := strings.CutPrefix(r.Header.Get("X-Amz-Target"), "secretsmanager.")
		if !ok || r.Header.Get("Content-Type") != "application/x-amz-json-1.1" {
			f.reject(w, "X-Amz-Target "+r.Header.Get("X-Amz-Target")+" with Content-Type "+r.Header.Get("Content-Type"))
			return
		}
		f.secretsManager(w, target, body)
	case r.Header.Get("Content-Type") == "application/x-www-form-urlencoded":
		f.sts(w, body)
	default:
		f.reject(w, "a request of neither protocol")
	}
}

func (f *fakeAWS) reject(w http.ResponseWriter, what string) {
	f.unexpected = append(f.unexpected, what)
	f.jsonError(w, awsFailure{"UnexpectedRequest", "the fake does not answer this request"}, nil)
}

func (f *fakeAWS) jsonError(w http.ResponseWriter, failure awsFailure, body []byte) {
	message := failure.message
	if f.echoRequests {
		message += ": " + string(body)
	}
	w.Header().Set("Content-Type", "application/x-amz-json-1.1")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]string{"__type": failure.code, "message": message})
}

func (f *fakeAWS) answer(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/x-amz-json-1.1")
	_ = json.NewEncoder(w).Encode(v)
}

func decode(body []byte, v any) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	return decoder.Decode(v)
}

func (f *fakeAWS) secretsManager(w http.ResponseWriter, call string, body []byte) {
	f.calls = append(f.calls, call)
	if failure, ok := f.failures[call]; ok {
		f.jsonError(w, failure, body)
		return
	}
	if failure, ok := f.failAfterPut[call]; ok && f.written() {
		f.jsonError(w, failure, body)
		return
	}
	arn := "arn:aws:secretsmanager:" + f.secretRegion + ":" + f.secretAccount + ":secret:" + awsSecret + "-AbCdEf"
	if f.secretARN != "" {
		arn = strings.TrimSpace(f.secretARN)
	}
	switch call {
	case "DescribeSecret":
		var in struct{ SecretId string }
		if err := decode(body, &in); err != nil || in.SecretId != awsSecret {
			f.reject(w, fmt.Sprintf("DescribeSecret %s (%v)", body, err))
			return
		}
		if !f.exists {
			f.jsonError(w, awsFailure{"ResourceNotFoundException", "Secrets Manager can't find the specified secret."}, body)
			return
		}
		out := map[string]any{"Name": awsSecret}
		if arn != "" {
			out["ARN"] = arn
		}
		stages := map[string][]string{}
		if f.staleViews > 0 {
			f.staleViews--
			f.answer(w, out)
			return
		}
		for _, v := range f.versions {
			if len(v.stages) > 0 {
				stages[v.id] = v.stages
			}
		}
		if len(stages) > 0 {
			out["VersionIdsToStages"] = stages
		}
		if f.deletedAt != 0 {
			out["DeletedDate"] = f.deletedAt
		}
		f.answer(w, out)
	case "ListSecretVersionIds":
		if !f.generating {
			f.reject(w, "ListSecretVersionIds from check or verify, which make only DescribeSecret and GetSecretValue")
			return
		}
		var in struct {
			SecretId          string
			IncludeDeprecated *bool
			NextToken         *string
		}
		if err := decode(body, &in); err != nil || in.SecretId != awsSecret || in.IncludeDeprecated == nil || !*in.IncludeDeprecated {
			f.reject(w, fmt.Sprintf("ListSecretVersionIds %s (%v): every version, deprecated ones included, is asked for", body, err))
			return
		}
		if f.repeatToken {
			if lists := len(slices.DeleteFunc(slices.Clone(f.calls), func(c string) bool { return c != "ListSecretVersionIds" })); lists > 10 {
				f.reject(w, "a repeated page token was followed")
				return
			}
			f.answer(w, map[string]any{"ARN": arn, "Name": awsSecret, "Versions": []any{}, "NextToken": "page-2"})
			return
		}
		start := 0
		if in.NextToken != nil {
			if _, err := fmt.Sscanf(*in.NextToken, "page-%d", &start); err != nil {
				f.reject(w, "NextToken "+*in.NextToken)
				return
			}
		}
		versions := slices.Clone(f.versions)
		if f.staleViews > 0 {
			f.staleViews--
			versions = nil
		}
		if f.written() && f.staleLists > 0 {
			f.staleLists--
			versions = slices.DeleteFunc(versions, func(v awsVersion) bool { return v.id == f.tokens[0] })
		}
		if f.racing != nil && f.written() {
			versions = append(versions, *f.racing)
		}
		end := len(versions)
		if f.pageSize > 0 {
			end = min(start+f.pageSize, len(versions))
		}
		page := []map[string]any{}
		for _, v := range versions[start:end] {
			entry := map[string]any{"VersionId": v.id}
			if len(v.stages) > 0 {
				entry["VersionStages"] = v.stages
			}
			page = append(page, entry)
		}
		out := map[string]any{"ARN": arn, "Name": awsSecret, "Versions": page}
		if end < len(versions) {
			out["NextToken"] = fmt.Sprintf("page-%d", end)
		}
		f.answer(w, out)
	case "PutSecretValue":
		var in struct{ SecretId, SecretString, ClientRequestToken string }
		if err := decode(body, &in); err != nil || in.SecretId != awsSecret || in.SecretString == "" ||
			len(in.ClientRequestToken) < 32 || len(in.ClientRequestToken) > 64 {
			f.reject(w, fmt.Sprintf("PutSecretValue (%v): a SecretString and a ClientRequestToken of 32 to 64 characters, nothing else", err))
			return
		}
		f.tokens = append(f.tokens, in.ClientRequestToken)
		known := slices.IndexFunc(f.versions, func(v awsVersion) bool { return v.id == in.ClientRequestToken })
		if known >= 0 && f.versions[known].value != in.SecretString {
			f.jsonError(w, awsFailure{"ResourceExistsException", "a version with this token holds another value"}, body)
			return
		}
		if known < 0 {
			for i := range f.versions {
				f.versions[i].stages = nil
			}
			f.versions = append(f.versions, awsVersion{id: in.ClientRequestToken, value: in.SecretString, stages: []string{"AWSCURRENT"}})
		}
		if f.loseAnswers > 0 {
			f.loseAnswers--
			hijacked, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				f.t.Errorf("hijack: %v", err)
				return
			}
			_ = hijacked.Close()
			return
		}
		stages := f.putStages
		if stages == nil {
			stages = []string{"AWSCURRENT"}
		}
		f.answer(w, map[string]any{"ARN": arn, "Name": awsSecret, "VersionId": in.ClientRequestToken, "VersionStages": stages})
	case "GetSecretValue":
		var in struct{ SecretId string }
		if err := decode(body, &in); err != nil || in.SecretId != awsSecret {
			f.reject(w, fmt.Sprintf("GetSecretValue %s (%v): the version served by default, by name alone", body, err))
			return
		}
		if f.deletedAt != 0 {
			f.jsonError(w, awsFailure{"InvalidRequestException", "the secret is scheduled for deletion"}, body)
			return
		}
		if f.written() && f.staleGets > 0 {
			f.staleGets--
			f.jsonError(w, awsFailure{"ResourceNotFoundException", "no version has the staging label AWSCURRENT"}, body)
			return
		}
		for _, v := range f.versions {
			if slices.Contains(v.stages, "AWSCURRENT") {
				f.answer(w, map[string]any{
					"ARN": arn, "Name": awsSecret, "VersionId": v.id, "SecretString": v.value,
					"VersionStages": v.stages, "CreatedDate": 1.7591904e9,
				})
				return
			}
		}
		f.jsonError(w, awsFailure{"ResourceNotFoundException", "no version has the staging label AWSCURRENT"}, body)
	default:
		f.calls = f.calls[:len(f.calls)-1]
		f.reject(w, "secretsmanager."+call)
	}
}

func (f *fakeAWS) sts(w http.ResponseWriter, body []byte) {
	form, err := url.ParseQuery(string(body))
	if err != nil {
		f.reject(w, fmt.Sprintf("STS %s (%v)", body, err))
		return
	}
	call := form.Get("Action")
	switch {
	case form.Encode() == "Action=GetCallerIdentity&Version=2011-06-15":
	case call == "AssumeRole" && form.Get("Version") == "2011-06-15" && form.Get("RoleArn") == awsRoleARN &&
		form.Get("RoleSessionName") != "" && f.failures["AssumeRole"] != (awsFailure{}):
	default:
		f.reject(w, fmt.Sprintf("STS %s", body))
		return
	}
	f.calls = append(f.calls, call)
	w.Header().Set("Content-Type", "text/xml")
	if failure, ok := f.failures[call]; ok {
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprintf(w, `<ErrorResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><Error><Type>Sender</Type>`+
			`<Code>%s</Code><Message>%s</Message></Error><RequestId>00000000-0000-0000-0000-000000000000</RequestId></ErrorResponse>`,
			failure.code, failure.message)
		return
	}
	_, _ = fmt.Fprintf(w, `<GetCallerIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><GetCallerIdentityResult>`+
		`<Arn>arn:aws:iam::%[1]s:user/example</Arn><UserId>AIDAEXAMPLE</UserId><Account>%[1]s</Account>`+
		`</GetCallerIdentityResult><ResponseMetadata><RequestId>00000000-0000-0000-0000-000000000000</RequestId>`+
		`</ResponseMetadata></GetCallerIdentityResponse>`, f.account)
}

func (f *fakeAWS) values() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var all []string
	for _, v := range f.versions {
		all = append(all, v.value)
	}
	if f.racing != nil {
		all = append(all, f.racing.value)
	}
	return all
}

func (f *fakeAWS) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func (f *fakeAWS) requests() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls) + len(f.unexpected)
}

func (f *fakeAWS) forgetUnexpected() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unexpected = nil
}

func (f *fakeAWS) sawPath(path string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Contains(f.paths, path)
}

func serve(t *testing.T, f *fakeAWS) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	host := server.Listener.Addr().String()
	f.client = awshttp.NewBuildableClient().WithDialerOptions(func(dialer *net.Dialer) {
		dialer.ControlContext = func(_ context.Context, _, address string, _ syscall.RawConn) error {
			if address != host {
				return errors.New("AWS fixture refused a request outside its test server")
			}
			return nil
		}
	}).WithTransportOptions(func(transport *http.Transport) {
		transport.Proxy = nil
	})
	dir := t.TempDir()
	f.baseConfig = filepath.Join(dir, "default-config")
	require.NoError(t, os.WriteFile(f.baseConfig, []byte("[default]\noutput = json\n"), 0o600))
	f.env = map[string]string{
		"HOME":                  dir,
		"AWS_ENDPOINT_URL":      server.URL,
		"AWS_ACCESS_KEY_ID":     "AKIDEXAMPLE",
		"AWS_SECRET_ACCESS_KEY": "example-signing-key",
	}
	return server
}

func (f *fakeAWS) defaultFile(name string) string {
	return filepath.Join(f.env["HOME"], ".aws", name)
}

func (f *fakeAWS) profile() (string, []string, []string) {
	profile := firstSet(f.env["AWS_PROFILE"], f.env["AWS_DEFAULT_PROFILE"], "default")
	credentialsFile := firstSet(f.env["AWS_SHARED_CREDENTIALS_FILE"], f.defaultFile("credentials"))
	if file := f.env["AWS_CONFIG_FILE"]; file != "" {
		return profile, []string{file}, []string{credentialsFile}
	}
	return profile, []string{f.baseConfig, f.defaultFile("config")}, []string{credentialsFile}
}

func (f *fakeAWS) loadProfile(ctx context.Context) (config.SharedConfig, error) {
	profile, configFiles, credentialsFiles := f.profile()
	return loadAWSProfile(ctx, profile, configFiles, credentialsFiles)
}

type fixtureAssumeRole struct {
	stscreds.AssumeRoleAPIClient
	endpoint string
}

func (client fixtureAssumeRole) AssumeRole(ctx context.Context, input *sts.AssumeRoleInput, opts ...func(*sts.Options)) (*sts.AssumeRoleOutput, error) {
	return client.AssumeRoleAPIClient.AssumeRole(ctx, input, append(opts, func(o *sts.Options) {
		o.BaseEndpoint = aws.String(client.endpoint)
	})...)
}

func (f *fakeAWS) load(ctx context.Context, region string) (aws.Config, error) {
	env := f.env
	var shared config.SharedConfig
	endpointFor := func(name, service string) string {
		if endpoint := env[name]; endpoint != "" {
			return endpoint
		}
		endpoint, _, _ := shared.GetServiceBaseEndpoint(ctx, service)
		return endpoint
	}
	profile, configFiles, credentialsFiles := f.profile()
	region = firstSet(region, env["AWS_REGION"], env["AWS_DEFAULT_REGION"])
	options := []func(*config.LoadOptions) error{
		config.WithSharedConfigProfile(profile),
		config.WithSharedConfigFiles(configFiles),
		config.WithSharedCredentialsFiles(credentialsFiles),
		config.WithHTTPClient(f.client),
		config.WithBaseEndpoint(env["AWS_ENDPOINT_URL"]),
		config.WithAppID(env["AWS_SDK_UA_APP_ID"]),
		config.WithEC2IMDSEndpoint(firstSet(env["AWS_EC2_METADATA_SERVICE_ENDPOINT"], env["AWS_ENDPOINT_URL"])),
		config.WithWebIdentityRoleCredentialOptions(func(o *stscreds.WebIdentityRoleOptions) {
			if endpoint := firstSet(endpointFor("AWS_ENDPOINT_URL_STS", "STS"), env["AWS_ENDPOINT_URL"]); endpoint != "" {
				o.Client = sts.New(sts.Options{BaseEndpoint: aws.String(endpoint), Region: region, HTTPClient: f.client})
			}
		}),
		config.WithAssumeRoleCredentialOptions(func(o *stscreds.AssumeRoleOptions) {
			if o.Client == nil {
				return
			}
			if endpoint := firstSet(endpointFor("AWS_ENDPOINT_URL_STS", "STS"), env["AWS_ENDPOINT_URL"]); endpoint != "" {
				o.Client = fixtureAssumeRole{AssumeRoleAPIClient: o.Client, endpoint: endpoint}
			}
		}),
		config.WithServiceOptions(func(_ string, opts any) {
			switch o := opts.(type) {
			case *secretsmanager.Options:
				if endpoint := endpointFor("AWS_ENDPOINT_URL_SECRETS_MANAGER", "Secrets Manager"); endpoint != "" {
					o.BaseEndpoint = aws.String(endpoint)
				}
			case *sts.Options:
				if endpoint := endpointFor("AWS_ENDPOINT_URL_STS", "STS"); endpoint != "" {
					o.BaseEndpoint = aws.String(endpoint)
				}
			}
		}),
	}
	if attempts := env["AWS_MAX_ATTEMPTS"]; attempts != "" {
		maxAttempts, err := strconv.Atoi(attempts)
		if err != nil {
			return aws.Config{}, err
		}
		options = append(options, config.WithRetryMaxAttempts(maxAttempts))
	}
	if path := env["AWS_CA_BUNDLE"]; path != "" {
		bundle, err := os.Open(path)
		if err != nil {
			return aws.Config{}, err
		}
		defer bundle.Close()
		options = append(options, config.WithCustomCABundle(bundle))
	}
	if key, ok := env["AWS_ACCESS_KEY_ID"]; ok {
		options = append(options, config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(
			key, env["AWS_SECRET_ACCESS_KEY"], env["AWS_SESSION_TOKEN"])))
	} else if endpoint := env["AWS_CONTAINER_CREDENTIALS_FULL_URI"]; endpoint != "" {
		provider := endpointcreds.New(endpoint, func(o *endpointcreds.Options) {
			o.HTTPClient = f.client
			o.AuthorizationToken = env["AWS_CONTAINER_AUTHORIZATION_TOKEN"]
		})
		options = append(options, config.WithCredentialsProvider(provider))
	}
	cfg, err := loadAWSConfig(ctx, region, options...)
	if err != nil {
		return aws.Config{}, err
	}
	cfg.ConfigSources = slices.DeleteFunc(cfg.ConfigSources, func(source any) bool {
		switch local := source.(type) {
		case config.EnvConfig:
			return true
		case config.SharedConfig:
			shared = local
		}
		return false
	})
	cfg.BaseEndpoint = nil
	if endpoint := firstSet(env["AWS_ENDPOINT_URL"], shared.BaseEndpoint); endpoint != "" {
		cfg.BaseEndpoint = aws.String(endpoint)
	}
	if region == "" {
		cfg.Region = shared.Region
	}
	if path := env["AWS_WEB_IDENTITY_TOKEN_FILE"]; path != "" {
		cfg.Credentials = aws.NewCredentialsCache(stscreds.NewWebIdentityRoleProvider(
			sts.NewFromConfig(cfg), env["AWS_ROLE_ARN"], stscreds.IdentityTokenFile(path), func(o *stscreds.WebIdentityRoleOptions) {
				o.RoleSessionName = env["AWS_ROLE_SESSION_NAME"]
			}))
	}
	return cfg, nil
}

func firstSet(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func (f *fakeAWS) open(ctx context.Context, region, account string) (Store, error) {
	env := make([]string, 0, len(f.env))
	for key, value := range f.env {
		env = append(env, key+"="+value)
	}
	return openAWS(ctx, region, account, awsConfigSource{
		env: env, defaultConfig: f.defaultFile("config"), defaultCredentials: f.defaultFile("credentials"),
		load: f.load, loadProfile: f.loadProfile,
	})
}

func (f *fakeAWS) storeType() StoreType {
	store := AWS
	store.Open = f.open
	return store
}

func runAWS(t *testing.T, f *fakeAWS, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errs bytes.Buffer
	f.mu.Lock()
	f.generating = len(args) > 0 && args[0] == "generate"
	f.mu.Unlock()
	code = Command(context.Background(), append(args, "--store", AWSSecretsManager, "--name", awsSecret, "--region", awsRegion),
		&out, &errs, Stores{AWSSecretsManager: f.storeType()})
	stdout, stderr = out.String(), errs.String()
	for _, value := range f.values() {
		require.NotContains(t, stdout+stderr, value, "a seed reached an output")
	}
	return code, stdout, stderr
}
