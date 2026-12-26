package gcptest

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"cloud.google.com/go/iam/apiv1/iampb"
	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
)

type FakeSecret struct {
	Secret      *secretmanagerpb.Secret
	Versions    []*secretmanagerpb.SecretVersion
	Payloads    [][]byte
	EtagCounter int
	DenyVersion bool
	KeyUnusable bool
}

func (s *FakeSecret) Value() []byte {
	if len(s.Payloads) == 0 {
		return nil
	}
	return s.Payloads[len(s.Payloads)-1]
}

type FakeSecretManager struct {
	secretmanagerpb.UnimplementedSecretManagerServiceServer

	Mu                      sync.Mutex
	Secrets                 map[string]*FakeSecret
	FailList                error
	Calls, Unavailable      map[string]int
	RefuseAnnotationUpdates bool
	Race                    func(*FakeSecret)
	Gets                    int
	Raced                   bool
	Refuse                  string
	RefuseMethods           map[string]codes.Code
	RefuseText              string
	AnswerAfter             map[string]codes.Code
	LostAnswers             []string
	BeforeCall              func(method string)
	AfterCall               func(method string)
	Authorizations          []string
	Methods                 []string
	Deadlines               []time.Duration
	RefuseAccess            codes.Code
	Accesses                int
	// StaleLatest is how many versions behind the newest the latest alias answers with, which is
	// what Secret Manager may do: a read by number is strongly consistent and the alias is not.
	StaleLatest int
	Withheld    []string
}

func (f *FakeSecretManager) raceOnce(entry *FakeSecret) {
	if f.Race != nil && !f.Raced && f.Gets > 0 {
		f.Raced = true
		f.Race(entry)
	}
}

func (f *FakeSecretManager) Intercept(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	authorization := strings.Join(md.Get("authorization"), ",")
	method := info.FullMethod[strings.LastIndex(info.FullMethod, "/")+1:]
	f.Mu.Lock()
	f.Authorizations = append(f.Authorizations, authorization)
	f.Methods = append(f.Methods, method)
	var left time.Duration
	if deadline, ok := ctx.Deadline(); ok {
		left = time.Until(deadline)
	}
	f.Deadlines = append(f.Deadlines, left)
	refused := f.Refuse != "" && authorization == f.Refuse
	code, after, before, text := f.RefuseMethods[method], f.AnswerAfter[method], f.BeforeCall, f.RefuseText
	f.Mu.Unlock()
	if before != nil {
		before(method)
	}
	if refused {
		return nil, status.Errorf(codes.PermissionDenied, "Permission denied on %s for the caller", info.FullMethod)
	}
	if code != codes.OK {
		return nil, status.Errorf(code, "the fake refuses %s%s", info.FullMethod, text)
	}
	resp, err := handler(ctx, req)
	if f.AfterCall != nil {
		f.AfterCall(method)
	}
	if err == nil && after != codes.OK {
		f.Mu.Lock()
		f.LostAnswers = append(f.LostAnswers, method)
		f.Mu.Unlock()
		return nil, status.Errorf(after, "the fake applied %s and answers it failed", info.FullMethod)
	}
	return resp, err
}

func (f *FakeSecretManager) Called() []string {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	return slices.Clone(f.Methods)
}

func (f *FakeSecretManager) CalledUnder() (authorization string, calls int) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	for i, a := range f.Authorizations {
		if i > 0 && a != authorization {
			return "", len(f.Authorizations)
		}
		authorization = a
	}
	return authorization, len(f.Authorizations)
}

func (f *FakeSecretManager) Written() int {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	return len(f.Secrets)
}

func (f *FakeSecretManager) Reads() int {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	return f.Calls["ListSecrets"] + f.Calls["GetSecret"] + f.Calls["GetSecretVersion"]
}

func (f *FakeSecretManager) call(method string) error {
	if f.Calls == nil {
		f.Calls = map[string]int{}
	}
	f.Calls[method]++
	if f.Unavailable[method] > 0 {
		f.Unavailable[method]--
		return status.Error(codes.Unavailable, "transient")
	}
	return nil
}

func NewFakeSecretManager() *FakeSecretManager {
	return &FakeSecretManager{Secrets: map[string]*FakeSecret{}}
}

func (f *FakeSecretManager) CreateSecret(_ context.Context, req *secretmanagerpb.CreateSecretRequest) (*secretmanagerpb.Secret, error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if err := f.call("CreateSecret"); err != nil {
		return nil, err
	}
	name := req.GetParent() + "/secrets/" + req.GetSecretId()
	if _, ok := f.Secrets[name]; ok {
		return nil, status.Error(codes.AlreadyExists, "already exists")
	}
	secret := req.GetSecret()
	secret.Name = name
	secret.Etag = "1"
	f.Secrets[name] = &FakeSecret{Secret: secret, EtagCounter: 1}
	return secret, nil
}

func (f *FakeSecretManager) GetSecret(_ context.Context, req *secretmanagerpb.GetSecretRequest) (*secretmanagerpb.Secret, error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if err := f.call("GetSecret"); err != nil {
		return nil, err
	}
	entry, ok := f.Secrets[req.GetName()]
	if ok {
		f.raceOnce(entry)
	}
	f.Gets++
	if !ok {
		return nil, status.Errorf(codes.NotFound, "Secret [%s] not found", req.GetName())
	}
	return entry.Secret, nil
}

func (f *FakeSecretManager) UpdateSecret(_ context.Context, req *secretmanagerpb.UpdateSecretRequest) (*secretmanagerpb.Secret, error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if err := f.call("UpdateSecret"); err != nil {
		return nil, err
	}
	for _, path := range req.GetUpdateMask().GetPaths() {
		if path == "annotations" && f.RefuseAnnotationUpdates {
			return nil, status.Error(codes.PermissionDenied, "caller does not have permission to update this secret's annotations")
		}
	}
	entry, ok := f.Secrets[req.GetSecret().GetName()]
	if !ok {
		return nil, status.Error(codes.NotFound, "not found")
	}
	f.raceOnce(entry)
	if etag := req.GetSecret().GetEtag(); etag != "" && etag != entry.Secret.GetEtag() {
		return nil, status.Error(codes.FailedPrecondition, "etag mismatch")
	}
	for _, path := range req.GetUpdateMask().GetPaths() {
		switch path {
		case "annotations":
			entry.Secret.Annotations = req.GetSecret().GetAnnotations()
		case "expire_time":
			entry.Secret.Expiration = req.GetSecret().GetExpiration()
		}
	}
	entry.EtagCounter++
	entry.Secret.Etag = strconv.Itoa(entry.EtagCounter)
	return entry.Secret, nil
}

func (f *FakeSecretManager) ListSecrets(_ context.Context, req *secretmanagerpb.ListSecretsRequest) (*secretmanagerpb.ListSecretsResponse, error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if err := f.call("ListSecrets"); err != nil {
		return nil, err
	}
	if f.FailList != nil {
		return nil, f.FailList
	}
	needle, filtered := strings.CutPrefix(req.GetFilter(), "name:")
	if req.GetFilter() != "" && !filtered {
		return nil, status.Errorf(codes.InvalidArgument, "filter %q", req.GetFilter())
	}
	resp := &secretmanagerpb.ListSecretsResponse{}
	for name, entry := range f.Secrets {
		id, under := strings.CutPrefix(name, req.GetParent()+"/secrets/")
		if under && strings.Contains(strings.ToLower(id), strings.ToLower(needle)) {
			resp.Secrets = append(resp.Secrets, entry.Secret)
		}
	}
	resp.TotalSize = int32(len(resp.Secrets))
	return resp, nil
}

func (f *FakeSecretManager) AddSecretVersion(_ context.Context, req *secretmanagerpb.AddSecretVersionRequest) (*secretmanagerpb.SecretVersion, error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if err := f.call("AddSecretVersion"); err != nil {
		return nil, err
	}
	entry, ok := f.Secrets[req.GetParent()]
	if !ok {
		return nil, status.Error(codes.NotFound, "not found")
	}
	number := len(entry.Versions) + 1
	name := req.GetParent() + "/versions/" + strconv.Itoa(number)
	status := &secretmanagerpb.ReplicationStatus_AutomaticStatus{}
	if key := entry.Secret.GetReplication().GetAutomatic().GetCustomerManagedEncryption().GetKmsKeyName(); key != "" {
		status.CustomerManagedEncryption = &secretmanagerpb.CustomerManagedEncryptionStatus{KmsKeyVersionName: key + "/cryptoKeyVersions/3"}
	}
	version := &secretmanagerpb.SecretVersion{
		Name: name, State: secretmanagerpb.SecretVersion_ENABLED,
		ReplicationStatus: &secretmanagerpb.ReplicationStatus{ReplicationStatus: &secretmanagerpb.ReplicationStatus_Automatic{Automatic: status}},
	}
	entry.Versions = append(entry.Versions, version)
	entry.Payloads = append(entry.Payloads, req.GetPayload().GetData())
	return version, nil
}

func (f *FakeSecretManager) DeleteSecret(_ context.Context, req *secretmanagerpb.DeleteSecretRequest) (*emptypb.Empty, error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if err := f.call("DeleteSecret"); err != nil {
		return nil, err
	}
	entry, ok := f.Secrets[req.GetName()]
	if !ok {
		return nil, status.Error(codes.NotFound, "not found")
	}
	if etag := req.GetEtag(); etag != "" && etag != entry.Secret.GetEtag() {
		return nil, status.Error(codes.FailedPrecondition, "etag mismatch")
	}
	delete(f.Secrets, req.GetName())
	return &emptypb.Empty{}, nil
}

func (f *FakeSecretManager) AccessSecretVersion(_ context.Context, req *secretmanagerpb.AccessSecretVersionRequest) (*secretmanagerpb.AccessSecretVersionResponse, error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if err := f.call("AccessSecretVersion"); err != nil {
		return nil, err
	}
	f.Accesses++
	if f.RefuseAccess != codes.OK {
		return nil, status.Error(f.RefuseAccess, "the fake refuses access to "+req.GetName())
	}
	parent, latest := strings.CutSuffix(req.GetName(), "/versions/latest")
	if !latest {
		parent = req.GetName()[:max(strings.LastIndex(req.GetName(), "/versions/"), 0)]
	}
	entry, ok := f.Secrets[parent]
	if !ok || len(entry.Versions) == 0 {
		return nil, status.Errorf(codes.NotFound, "Secret Version [%s] not found", req.GetName())
	}
	// Secret Manager answers a version read by its number from the write it acknowledged, and may
	// answer the latest alias with an older version. StaleLatest makes the alias answer that way,
	// so a caller that would pin whatever the alias returned can be caught.
	index := len(entry.Versions) - 1
	if latest {
		index = max(index-f.StaleLatest, 0)
	} else if index = slices.IndexFunc(entry.Versions, func(v *secretmanagerpb.SecretVersion) bool {
		return v.GetName() == req.GetName()
	}); index < 0 {
		return nil, status.Errorf(codes.NotFound, "Secret Version [%s] not found", req.GetName())
	}
	if state := entry.Versions[index].GetState(); state != secretmanagerpb.SecretVersion_ENABLED || entry.KeyUnusable {
		return nil, status.Errorf(codes.FailedPrecondition, "Secret Version [%s] is in %s state", req.GetName(), state)
	}
	var data []byte
	if index < len(entry.Payloads) {
		data = entry.Payloads[index]
	}
	return &secretmanagerpb.AccessSecretVersionResponse{Name: entry.Versions[index].GetName(), Payload: &secretmanagerpb.SecretPayload{Data: data}}, nil
}

func (f *FakeSecretManager) GetSecretVersion(_ context.Context, req *secretmanagerpb.GetSecretVersionRequest) (*secretmanagerpb.SecretVersion, error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if err := f.call("GetSecretVersion"); err != nil {
		return nil, err
	}
	parent := req.GetName()[:max(strings.LastIndex(req.GetName(), "/versions/"), 0)]
	entry, ok := f.Secrets[parent]
	if !ok || len(entry.Versions) == 0 {
		return nil, status.Errorf(codes.NotFound, "Secret Version [%s] not found", req.GetName())
	}
	if entry.DenyVersion {
		return nil, status.Errorf(codes.PermissionDenied, "Permission denied on %s", req.GetName())
	}
	if strings.HasSuffix(req.GetName(), "/versions/latest") {
		return entry.Versions[len(entry.Versions)-1], nil
	}
	for _, v := range entry.Versions {
		if v.GetName() == req.GetName() {
			return v, nil
		}
	}
	return nil, status.Error(codes.NotFound, "not found")
}

func (f *FakeSecretManager) ListSecretVersions(_ context.Context, req *secretmanagerpb.ListSecretVersionsRequest) (*secretmanagerpb.ListSecretVersionsResponse, error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if err := f.call("ListSecretVersions"); err != nil {
		return nil, err
	}
	entry, ok := f.Secrets[req.GetParent()]
	if !ok {
		return nil, status.Error(codes.NotFound, "not found")
	}
	return &secretmanagerpb.ListSecretVersionsResponse{Versions: entry.Versions, TotalSize: int32(len(entry.Versions))}, nil
}

func (f *FakeSecretManager) TestIamPermissions(_ context.Context, req *iampb.TestIamPermissionsRequest) (*iampb.TestIamPermissionsResponse, error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if err := f.call("TestIamPermissions"); err != nil {
		return nil, err
	}
	if _, ok := f.Secrets[req.GetResource()]; !ok {
		return nil, status.Error(codes.NotFound, "not found")
	}
	held := slices.DeleteFunc(slices.Clone(req.GetPermissions()), func(p string) bool { return slices.Contains(f.Withheld, p) })
	return &iampb.TestIamPermissionsResponse{Permissions: held}, nil
}
