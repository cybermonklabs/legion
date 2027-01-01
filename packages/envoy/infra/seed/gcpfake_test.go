package seed

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/sjawhar/envoy/internal/testgrpc"
)

const (
	gcpSecretID = "envoy-nats-seed-example-host-a"
	gcpSecret   = "projects/example-project/secrets/" + gcpSecretID
	gcpLatestOf = gcpSecret + "/versions/latest"
	gcpToken    = "example-access-token"
)

const (
	enabled   = secretmanagerpb.SecretVersion_ENABLED
	disabled  = secretmanagerpb.SecretVersion_DISABLED
	destroyed = secretmanagerpb.SecretVersion_DESTROYED
)

type gcpVersion struct {
	number int
	value  string
	state  secretmanagerpb.SecretVersion_State
}

var gcpModeCalls = map[string][]string{
	"check":     {"GetSecret", "GetSecretVersion"},
	"verify":    {"GetSecret", "GetSecretVersion", "AccessSecretVersion"},
	"generate":  {"GetSecret", "GetSecretVersion", "ListSecretVersions", "AddSecretVersion", "AccessSecretVersion"},
	"annotated": {"GetSecret", "UpdateSecret", "GetSecretVersion", "AccessSecretVersion"},
}

type fakeGCP struct {
	secretmanagerpb.UnimplementedSecretManagerServiceServer
	t  *testing.T
	mu sync.Mutex

	exists      bool
	versions    []gcpVersion
	annotations map[string]string
	updates     int
	bearer      func(token string) error
	env         map[string]string
	dialOpts    []option.ClientOption

	mode       string
	calls      []string
	unexpected []string
	added      int
	sent       []string

	failures           map[string]codes.Code
	failAfterAdd       map[string]codes.Code
	expireAt           *time.Time
	earlyWriter        *gcpVersion
	numberReadsBack    string
	pageSize           int
	repeatToken        bool
	addState           secretmanagerpb.SecretVersion_State
	racing             *gcpVersion
	lateWriter         *gcpVersion
	echoRequests       bool
	lagList, lagAccess int
	unlisted, unnamed  int
	landing            *gcpVersion
	landsAfter         string
	headers            []string
}

func newFakeGCP(t *testing.T) *fakeGCP {
	f := &fakeGCP{t: t, exists: true, bearer: func(token string) error {
		if token != gcpToken {
			return errors.New("not the test's access token")
		}
		return nil
	}}
	t.Cleanup(func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, what := range f.unexpected {
			t.Errorf("the client sent a call the fake does not expect: %s", what)
		}
	})
	return f
}

func (f *fakeGCP) with(value string, state secretmanagerpb.SecretVersion_State) *fakeGCP {
	f.versions = append(f.versions, gcpVersion{number: len(f.versions) + 1, value: value, state: state})
	return f
}

func versionName(number int) string {
	return fmt.Sprintf("projects/000000000000/secrets/%s/versions/%d", gcpSecretID, number)
}

func (f *fakeGCP) intercept(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	method := path.Base(info.FullMethod)
	md, _ := metadata.FromIncomingContext(ctx)
	for key, values := range md {
		for _, value := range values {
			f.headers = append(f.headers, key+": "+value)
		}
	}
	authorization := md.Get("authorization")
	if len(authorization) != 1 || !strings.HasPrefix(authorization[0], "Bearer ") {
		return nil, f.reject(method + " without a bearer token")
	}
	if err := f.bearer(strings.TrimPrefix(authorization[0], "Bearer ")); err != nil {
		return nil, f.reject(fmt.Sprintf("%s with a bearer token the fake refuses: %v", method, err))
	}
	if !slices.Contains(gcpModeCalls[f.mode], method) {
		return nil, f.reject(fmt.Sprintf("%s from %s, which makes only %s", method, f.mode, strings.Join(gcpModeCalls[f.mode], ", ")))
	}
	call := method
	if access, ok := req.(*secretmanagerpb.AccessSecretVersionRequest); ok && path.Base(access.GetName()) != gcpLatest {
		call += " " + path.Base(access.GetName())
	}
	f.calls = append(f.calls, call)
	if add, ok := req.(*secretmanagerpb.AddSecretVersionRequest); ok {
		f.sent = append(f.sent, string(add.GetPayload().GetData()))
	}
	if code, ok := f.failures[call]; ok {
		return nil, f.fail(code, req)
	}
	if code, ok := f.failAfterAdd[call]; ok && f.added > 0 {
		return nil, f.fail(code, req)
	}
	resp, err := handler(ctx, req)
	if f.landing != nil && call == f.landsAfter {
		f.with(f.landing.value, f.landing.state)
		f.landing = nil
	}
	return resp, err
}

func (f *fakeGCP) reject(what string) error {
	f.unexpected = append(f.unexpected, what)
	return status.Error(codes.Unimplemented, "the fake does not answer this call")
}

func (f *fakeGCP) fail(code codes.Code, req any) error {
	message := "the fake fails this call"
	if f.echoRequests {
		message += ": " + prototext.Format(req.(proto.Message))
	}
	return status.Error(code, message)
}

func (f *fakeGCP) notFound() error {
	return status.Error(codes.NotFound, "Secret ["+gcpSecret+"] not found or has no versions.")
}

func (f *fakeGCP) GetSecret(_ context.Context, req *secretmanagerpb.GetSecretRequest) (*secretmanagerpb.Secret, error) {
	if !proto.Equal(req, &secretmanagerpb.GetSecretRequest{Name: gcpSecret}) {
		return nil, f.reject("GetSecret " + prototext.Format(req))
	}
	if !f.exists {
		return nil, status.Error(codes.NotFound, "Secret ["+gcpSecret+"] not found.")
	}
	secret := &secretmanagerpb.Secret{Name: "projects/000000000000/secrets/" + gcpSecretID, Annotations: f.annotations, Etag: f.etag()}
	if f.expireAt != nil {
		secret.Expiration = &secretmanagerpb.Secret_ExpireTime{ExpireTime: timestamppb.New(*f.expireAt)}
	}
	return secret, nil
}

func (f *fakeGCP) etag() string { return fmt.Sprintf("example-etag-%d", f.updates) }

func (f *fakeGCP) UpdateSecret(_ context.Context, req *secretmanagerpb.UpdateSecretRequest) (*secretmanagerpb.Secret, error) {
	sent := req.GetSecret()
	if sent.GetEtag() == "" || !proto.Equal(req, &secretmanagerpb.UpdateSecretRequest{
		Secret:     &secretmanagerpb.Secret{Name: gcpSecret, Etag: sent.GetEtag(), Annotations: sent.GetAnnotations()},
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"annotations"}},
	}) {
		return nil, f.reject("UpdateSecret " + prototext.Format(req) + ": the annotations alone, under an etag")
	}
	if !f.exists {
		return nil, f.notFound()
	}
	if sent.GetEtag() != f.etag() {
		return nil, status.Error(codes.FailedPrecondition, "the etag is not the stored secret's")
	}
	f.annotations = sent.GetAnnotations()
	f.updates++
	return &secretmanagerpb.Secret{Name: "projects/000000000000/secrets/" + gcpSecretID, Annotations: f.annotations, Etag: f.etag()}, nil
}

func (f *fakeGCP) GetSecretVersion(_ context.Context, req *secretmanagerpb.GetSecretVersionRequest) (*secretmanagerpb.SecretVersion, error) {
	if !proto.Equal(req, &secretmanagerpb.GetSecretVersionRequest{Name: gcpLatestOf}) {
		return nil, f.reject("GetSecretVersion " + prototext.Format(req) + ": the latest version alone")
	}
	visible := f.versions
	if f.added == 0 {
		visible = visible[f.unnamed:]
	}
	if !f.exists || len(visible) == 0 {
		return nil, f.notFound()
	}
	newest := visible[len(visible)-1]
	return &secretmanagerpb.SecretVersion{Name: versionName(newest.number), State: newest.state}, nil
}

func (f *fakeGCP) ListSecretVersions(_ context.Context, req *secretmanagerpb.ListSecretVersionsRequest) (*secretmanagerpb.ListSecretVersionsResponse, error) {
	if !proto.Equal(req, &secretmanagerpb.ListSecretVersionsRequest{Parent: gcpSecret, PageToken: req.GetPageToken()}) {
		return nil, f.reject("ListSecretVersions " + prototext.Format(req) + ": every version, with no filter")
	}
	if !f.exists {
		return nil, f.notFound()
	}
	if f.repeatToken {
		if lists := slices.DeleteFunc(slices.Clone(f.calls), func(c string) bool { return c != "ListSecretVersions" }); len(lists) > 10 {
			return nil, f.reject("a repeated page token was followed")
		}
		return &secretmanagerpb.ListSecretVersionsResponse{NextPageToken: "page-2"}, nil
	}
	start := 0
	if token := req.GetPageToken(); token != "" {
		if _, err := fmt.Sscanf(token, "page-%d", &start); err != nil {
			return nil, f.reject("ListSecretVersions page token " + token)
		}
	}
	versions := slices.Clone(f.versions)
	if f.added == 0 {
		versions = versions[f.unlisted:]
	}
	if f.added > 0 && f.lagList > 0 {
		f.lagList--
		versions = versions[:len(versions)-f.added]
	}
	slices.Reverse(versions)
	end := len(versions)
	if f.pageSize > 0 {
		end = min(start+f.pageSize, len(versions))
	}
	out := &secretmanagerpb.ListSecretVersionsResponse{TotalSize: int32(len(versions))}
	for _, v := range versions[start:end] {
		out.Versions = append(out.Versions, &secretmanagerpb.SecretVersion{Name: versionName(v.number), State: v.state})
	}
	if end < len(versions) {
		out.NextPageToken = fmt.Sprintf("page-%d", end)
	}
	return out, nil
}

func (f *fakeGCP) AddSecretVersion(_ context.Context, req *secretmanagerpb.AddSecretVersionRequest) (*secretmanagerpb.SecretVersion, error) {
	data := req.GetPayload().GetData()
	if len(data) == 0 || !proto.Equal(req, &secretmanagerpb.AddSecretVersionRequest{Parent: gcpSecret, Payload: &secretmanagerpb.SecretPayload{Data: data}}) {
		return nil, f.reject("AddSecretVersion: a parent and the payload's data, nothing else")
	}
	if !f.exists {
		return nil, f.notFound()
	}
	state := f.addState
	if state == secretmanagerpb.SecretVersion_STATE_UNSPECIFIED {
		state = enabled
	}
	if f.earlyWriter != nil {
		f.with(f.earlyWriter.value, f.earlyWriter.state)
		f.earlyWriter = nil
	}
	f.added++
	f.with(string(data), state)
	mine := f.versions[len(f.versions)-1]
	if f.racing != nil {
		f.with(f.racing.value, f.racing.state)
	}
	return &secretmanagerpb.SecretVersion{Name: versionName(mine.number), State: mine.state}, nil
}

func (f *fakeGCP) AccessSecretVersion(_ context.Context, req *secretmanagerpb.AccessSecretVersionRequest) (*secretmanagerpb.AccessSecretVersionResponse, error) {
	if req.GetName() != gcpLatestOf {
		return f.accessByNumber(req)
	}
	if !proto.Equal(req, &secretmanagerpb.AccessSecretVersionRequest{Name: gcpLatestOf}) {
		return nil, f.reject("AccessSecretVersion " + prototext.Format(req) + ": a version's name alone")
	}
	if f.lateWriter != nil {
		f.with(f.lateWriter.value, f.lateWriter.state)
		f.lateWriter = nil
	}
	if !f.exists || len(f.versions) == 0 {
		return nil, f.notFound()
	}
	if f.added > 0 && f.lagAccess > 0 {
		f.lagAccess--
		return nil, f.notFound()
	}
	newest := f.versions[len(f.versions)-1]
	if newest.state != enabled {
		return nil, status.Errorf(codes.FailedPrecondition, "Secret Version [%s] is in %s state.", versionName(newest.number), newest.state)
	}
	return &secretmanagerpb.AccessSecretVersionResponse{
		Name:    versionName(newest.number),
		Payload: &secretmanagerpb.SecretPayload{Data: []byte(newest.value)},
	}, nil
}

func (f *fakeGCP) accessByNumber(req *secretmanagerpb.AccessSecretVersionRequest) (*secretmanagerpb.AccessSecretVersionResponse, error) {
	var number int
	if _, err := fmt.Sscanf(req.GetName(), gcpSecret+"/versions/%d", &number); err != nil ||
		!proto.Equal(req, &secretmanagerpb.AccessSecretVersionRequest{Name: fmt.Sprintf("%s/versions/%d", gcpSecret, number)}) {
		return nil, f.reject("AccessSecretVersion " + prototext.Format(req) + ": a version's name alone")
	}
	if !f.exists {
		return nil, f.notFound()
	}
	for _, v := range f.versions {
		if v.number != number {
			continue
		}
		if v.state != enabled {
			return nil, status.Errorf(codes.FailedPrecondition, "Secret Version [%s] is in %s state.", versionName(v.number), v.state)
		}
		value := v.value
		if f.added > 0 && f.numberReadsBack != "" {
			value = f.numberReadsBack
		}
		return &secretmanagerpb.AccessSecretVersionResponse{Name: versionName(v.number), Payload: &secretmanagerpb.SecretPayload{Data: []byte(value)}}, nil
	}
	return nil, status.Errorf(codes.NotFound, "Secret Version [%s] not found.", versionName(number))
}

func (f *fakeGCP) values() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var all []string
	for _, v := range f.versions {
		all = append(all, v.value)
	}
	all = append(all, f.sent...)
	all = append(all, f.numberReadsBack)
	for _, v := range []*gcpVersion{f.racing, f.lateWriter, f.earlyWriter, f.landing} {
		if v != nil {
			all = append(all, v.value)
		}
	}
	return all
}

func (f *fakeGCP) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func (f *fakeGCP) setMode(mode string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mode = mode
}

func startGCPServer(t *testing.T, f *fakeGCP) string {
	t.Helper()
	server := grpc.NewServer(grpc.Creds(credentials.NewServerTLSFromCert(&gcpCert)), grpc.UnaryInterceptor(f.intercept))
	secretmanagerpb.RegisterSecretManagerServiceServer(server, f)
	return testgrpc.Serve(t, server)
}

func serveGCP(t *testing.T, f *fakeGCP) {
	t.Helper()
	addr := startGCPServer(t, f)
	f.env = map[string]string{
		"SECRET_MANAGER_ENDPOINT":   "https://" + addr,
		"GOOGLE_OAUTH_ACCESS_TOKEN": gcpToken,
	}
	f.dialOpts = []option.ClientOption{
		option.WithUniverseDomain("googleapis.com"),
		option.WithGRPCDialOption(grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{RootCAs: gcpRoots}))),
	}
}

func serveGCPFromEnv(t *testing.T, f *fakeGCP) string {
	t.Helper()
	addr := startGCPServer(t, f)
	t.Setenv("SECRET_MANAGER_ENDPOINT", "https://"+addr)
	t.Setenv("GOOGLE_OAUTH_ACCESS_TOKEN", gcpToken)
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	t.Setenv("CLOUDSDK_CONFIG", t.TempDir())
	t.Setenv("GOOGLE_SDK_GO_LOGGING_LEVEL", "")
	t.Setenv("GOOGLE_CLOUD_UNIVERSE_DOMAIN", "")
	t.Setenv("GOOGLE_CLOUD_QUOTA_PROJECT", "")
	t.Setenv("GCE_METADATA_HOST", "")
	t.Setenv("GOOGLE_API_USE_CLIENT_CERTIFICATE", "")
	t.Setenv("GOOGLE_API_USE_MTLS_ENDPOINT", "")
	return addr
}

func (f *fakeGCP) lookupEnv(key string) (string, bool) {
	value, ok := f.env[key]
	return value, ok
}

func (f *fakeGCP) open(ctx context.Context, region, account string) (Store, error) {
	s, err := openGCP(ctx, region, account, gcpConfigSource{lookupEnv: f.lookupEnv, clientOptions: f.dialOpts})
	if err != nil {
		return nil, err
	}
	f.closeStoreOnCleanup(s)
	return s, nil
}

func (f *fakeGCP) storeFromEnv() StoreType {
	store := GCP
	store.Open = func(ctx context.Context, region, account string) (Store, error) {
		s, err := OpenGCP(ctx, region, account)
		if err == nil {
			f.closeStoreOnCleanup(s.(*gcpStore))
		}
		return s, err
	}
	return store
}

func (f *fakeGCP) closeStoreOnCleanup(s *gcpStore) {
	f.t.Cleanup(func() {
		if err := s.client.Close(); err != nil {
			f.t.Errorf("close Secret Manager: %v", err)
		}
	})
}

func runGCP(t *testing.T, f *fakeGCP, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	return runGCPAs(t, f, gcpSecret, args...)
}

func runGCPAs(t *testing.T, f *fakeGCP, name string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	store := GCP
	store.Open = f.open
	return runGCPWithStore(t, f, store, name, args...)
}

func runGCPWithStore(t *testing.T, f *fakeGCP, store StoreType, name string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	f.setMode(args[0])
	var out, errs bytes.Buffer
	code = Command(context.Background(), append(args, "--store", GCPSecretManager, "--name", name),
		&out, &errs, Stores{GCPSecretManager: store})
	stdout, stderr = out.String(), errs.String()
	for _, value := range f.values() {
		if value != "" {
			require.NotContains(t, stdout+stderr, value, "a seed reached an output")
		}
	}
	return code, stdout, stderr
}

func gcpStoreOn(t *testing.T, f *fakeGCP) Store {
	t.Helper()
	f.setMode("generate")
	serveGCP(t, f)
	s, err := f.open(context.Background(), "", "")
	require.NoError(t, err)
	return s
}
