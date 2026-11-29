// packages/envoy/cmd/cipher/store_rig_test.go
//
// The per-store rig the secret forms' tests run on every store the registry holds (onEachStore):
// each store as these tests set it up and read it back (typeStore), the settings a broker on it
// answers, and how that broker answers a reread. The memory store's own rig is memory_rig_test.go.
package main

import (
	"context"
	"maps"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	smtypes "github.com/aws/aws-sdk-go-v2/service/secretsmanager/types"
	"github.com/aws/smithy-go"
	"google.golang.org/grpc/codes"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	awsstore "github.com/sjawhar/envoy/internal/cipher/secretstore/aws"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/aws/awstest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/backends"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp/gcptest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// typeStore is a store the secret forms write, as these tests set it up and read it back: Secrets
// Manager (a awstest.Local behind awstest.Use), Secret Manager (a gcptest.FakeSecretManager) or
// the memory store (a memory secrets file, memoryTypeStore).
type typeStore interface {
	// put holds the secret name with tags and value, as a writer other than this client stores it.
	put(t *testing.T, name string, tags map[string]string, value string)
	// has, value and tags read the secret name back: whether the store holds it, its current
	// value, and its tags.
	has(t *testing.T, name string) bool
	value(t *testing.T, name string) string
	tags(t *testing.T, name string) map[string]string
	// refuseValueReads refuses every value read from now on: as access denied when denied, and as
	// another failure of the read otherwise. valueReads counts the value reads, refused or not.
	refuseValueReads(denied bool)
	valueReads() int
	// readPermissions are the permissions the client names for this store's value read.
	readPermissions() []string
	// calls is how many calls the client has made of the store so far, refused ones included;
	// tagWrites is how many of them were tag writes (loseTagWriteAnswer names what one is).
	calls() int
	tagWrites() int
	// refuseTagReads refuses every read of a secret's tags from now on, as access denied: IAM
	// grants the writes and not the read. Its refusal never writes the permission the client
	// must name, so a client that names none fails tagReadPermission's test.
	refuseTagReads()
	// tagReadPermission is the permission the client names for this store's tag read.
	tagReadPermission() string
	// storeName is the store as the secret forms' lines name it (source.storeName) for the
	// settings the rig's broker answers.
	storeName() string
	// madeBeforeValue is whether a create on the store makes the secret before it reads the value
	// (secretstore.Create.MadeBeforeValue): GCP's makes it empty, says by when the value must come,
	// and discards it, asking the broker to reread, where no value comes.
	madeBeforeValue() bool
	// loseTagWriteAnswer makes the nth tag write from now on (1 for the next) apply and then lose
	// its answer, as a connection that drops after the store acted; refuseTagWrite makes it refused
	// as access denied, a definite refusal, so the store did not act. A tag write is a TagResource
	// or an UntagResource on AWS, an UpdateSecret on GCP, and a tag write of the memory store's.
	loseTagWriteAnswer(n int)
	refuseTagWrite(n int)
	// retag is another writer's tag write of the secret name: it sets set and removes remove,
	// keeping every other tag, as a second retag of the same secret does; setValue is another
	// writer's new value of it, keeping its tags.
	retag(t *testing.T, name string, set map[string]string, remove ...string)
	setValue(t *testing.T, name, value string)
	// afterEachWrite runs f each time a value or tag write of the client's has landed, before the
	// store answers it, so f is another writer whose write lands between the client's and its
	// read-back: on AWS after CreateSecret, PutSecretValue and TagResource, on GCP after
	// AddSecretVersion and UpdateSecret, on the memory store after a create, set or tag write.
	afterEachWrite(f func())
	// stores are the writer options the rig armed this store's fakes in, which a form run on it
	// opens its store with (runSecretOn).
	stores() *testStores
	// restores is whether the store has a call that brings a deleted secret back: false for one
	// whose service has none (1Password, whose archive a person empties in its app), where
	// `secret restore` refuses with secretstore.ErrNoRestore rather than restoring.
	restores() bool
}

// ownerTier is a secret's owner and tier tags, as policytest.Secret tags one; a test adds the
// others it needs.
func ownerTier(owner, tier string) map[string]string {
	return map[string]string{policy.TagOwner: owner, policy.TagTier: tier}
}

// putSecret holds s, a policytest fixture under policytest.Prefix, in store, as a writer other
// than this client stores it.
func putSecret(t *testing.T, store typeStore, s memory.Secret) {
	t.Helper()
	store.put(t, policy.DisplayName(policytest.Prefix, s.Name), s.Tags, s.Value)
}

// answerAs makes the broker answer each signed reread from now on with answer, in place of what
// its store holds.
func (b *secretBroker) answerAs(answer func(name string) Reread) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.answer = answer
}

// storeRig is one store the secret forms write, set up for a test: the store (typeStore), the
// settings a broker on it answers, and how that broker answers a reread from what the store holds.
type storeRig struct {
	store    typeStore
	settings Settings
	answer   func(name string) Reread
}

// storeRigs sets up each store's rig for the rest of t, signed in as ada@example.com where the
// store signs anyone in, by its registry ID.
var storeRigs = map[string]func(t *testing.T) storeRig{
	"aws": func(t *testing.T) storeRig {
		reads := &valueReads{Local: awstest.NewLocal()}
		stores := newTestStores(t)
		awstest.Use(t, &stores.aws, reads, testAccount, adaSignIn)
		return storeRig{store: awsTypeStore{sm: reads, st: stores}, settings: awsTestSettings(), answer: servedBy(reads.Local)}
	},
	"gcp": func(t *testing.T) storeRig {
		fake := gcptest.NewFakeSecretManager()
		stores := newTestStores(t)
		gcptest.UseFake(t, &stores.gcp, fake)
		gcptest.UseIdentity(t, &stores.gcp, "authorized_user", "ada@example.com")
		settings := gcpTestSettings()
		return storeRig{store: gcpTypeStore{fake: fake, st: stores}, settings: settings, answer: gcpServedBy(fake, settings)}
	},
	"memory": func(t *testing.T) storeRig {
		store := newMemoryTypeStore(t)
		return storeRig{store: store, settings: memorySettings(store.rig.path), answer: memoryServedBy(store.rig.path)}
	},
	"onepassword": func(t *testing.T) storeRig {
		store := newOnePasswordTypeStore(t)
		return storeRig{store: store, settings: onePasswordSettings(), answer: store.servedBy(t)}
	},
}

// restores: each of these stores has a call that brings a deleted secret back.
func (s awsTypeStore) restores() bool    { return true }
func (s gcpTypeStore) restores() bool    { return true }
func (s memoryTypeStore) restores() bool { return true }

// onEachStoreRig runs test on each store the registry holds (backends.All), named by its ID, with
// that store's rig (storeRigs). A store the registry holds that has no rig fails t.
func onEachStoreRig(t *testing.T, test func(t *testing.T, rig storeRig)) {
	for _, b := range backends.All() {
		open, ok := storeRigs[b.ID()]
		if !ok {
			t.Fatalf("the registry holds the store %s, which storeRigs has no rig for", b.ID())
		}
		t.Run(b.ID(), func(t *testing.T) { test(t, open(t)) })
	}
}

// onEachStore runs test on each store the registry holds (onEachStoreRig), with the fake broker
// answering GET /v1/settings as a broker on that store, and each reread from what it holds.
func onEachStore(t *testing.T, test func(t *testing.T, store typeStore, broker *secretBroker)) {
	onEachStoreRig(t, func(t *testing.T, rig storeRig) {
		test(t, rig.store, startSecretBrokerWith(t, rig.settings, rig.answer))
	})
}

// valueReads is a awstest.Local that counts every call made of it and, of them, the
// GetSecretValue calls, and answers each of those with refuse when it is set, as IAM refuses the
// call or KMS the decryption, and answers DescribeSecret with refuseDescribe when that is set, as
// IAM refuses the tag read.
type valueReads struct {
	*awstest.Local
	reads          int
	refuse         error
	refuseDescribe error
	// tagWrites counts the tag writes made; loseTagAt and refuseTagAt are the one whose answer is
	// lost and the one refused (loseTagWriteAnswer, refuseTagWrite), 0 for none.
	tagWrites, loseTagAt, refuseTagAt int
	// afterWrite runs once a CreateSecret, PutSecretValue or TagResource has landed (afterEachWrite).
	afterWrite func()
	all        atomic.Int32
}

// landed runs afterWrite, where one is set, after a write that err says landed.
func (v *valueReads) landed(err error) {
	if err == nil && v.afterWrite != nil {
		v.afterWrite()
	}
}

func (v *valueReads) GetSecretValue(ctx context.Context, in *secretsmanager.GetSecretValueInput, o ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error) {
	v.all.Add(1)
	v.reads++
	if v.refuse != nil {
		return nil, v.refuse
	}
	return v.Local.GetSecretValue(ctx, in, o...)
}

func (v *valueReads) ListSecrets(ctx context.Context, in *secretsmanager.ListSecretsInput, o ...func(*secretsmanager.Options)) (*secretsmanager.ListSecretsOutput, error) {
	v.all.Add(1)
	return v.Local.ListSecrets(ctx, in, o...)
}

func (v *valueReads) DescribeSecret(ctx context.Context, in *secretsmanager.DescribeSecretInput, o ...func(*secretsmanager.Options)) (*secretsmanager.DescribeSecretOutput, error) {
	v.all.Add(1)
	if v.refuseDescribe != nil {
		return nil, v.refuseDescribe
	}
	return v.Local.DescribeSecret(ctx, in, o...)
}

func (v *valueReads) CreateSecret(ctx context.Context, in *secretsmanager.CreateSecretInput, o ...func(*secretsmanager.Options)) (*secretsmanager.CreateSecretOutput, error) {
	v.all.Add(1)
	out, err := v.Local.CreateSecret(ctx, in, o...)
	v.landed(err)
	return out, err
}

func (v *valueReads) PutSecretValue(ctx context.Context, in *secretsmanager.PutSecretValueInput, o ...func(*secretsmanager.Options)) (*secretsmanager.PutSecretValueOutput, error) {
	v.all.Add(1)
	out, err := v.Local.PutSecretValue(ctx, in, o...)
	v.landed(err)
	return out, err
}

// tagWrite counts one tag write and makes it as loseTagAt and refuseTagAt say: write applies it.
func (v *valueReads) tagWrite(write func() error) error {
	v.tagWrites++
	if v.tagWrites == v.refuseTagAt {
		return &smithy.GenericAPIError{Code: "AccessDeniedException", Message: accessDenied}
	}
	if err := write(); err != nil {
		return err
	}
	if v.tagWrites == v.loseTagAt {
		return lostAnswer
	}
	return nil
}

func (v *valueReads) TagResource(ctx context.Context, in *secretsmanager.TagResourceInput, o ...func(*secretsmanager.Options)) (*secretsmanager.TagResourceOutput, error) {
	v.all.Add(1)
	var out *secretsmanager.TagResourceOutput
	err := v.tagWrite(func() (err error) {
		out, err = v.Local.TagResource(ctx, in, o...)
		v.landed(err)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (v *valueReads) UntagResource(ctx context.Context, in *secretsmanager.UntagResourceInput, o ...func(*secretsmanager.Options)) (*secretsmanager.UntagResourceOutput, error) {
	v.all.Add(1)
	var out *secretsmanager.UntagResourceOutput
	err := v.tagWrite(func() (err error) {
		out, err = v.Local.UntagResource(ctx, in, o...)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (v *valueReads) DeleteSecret(ctx context.Context, in *secretsmanager.DeleteSecretInput, o ...func(*secretsmanager.Options)) (*secretsmanager.DeleteSecretOutput, error) {
	v.all.Add(1)
	return v.Local.DeleteSecret(ctx, in, o...)
}

func (v *valueReads) RestoreSecret(ctx context.Context, in *secretsmanager.RestoreSecretInput, o ...func(*secretsmanager.Options)) (*secretsmanager.RestoreSecretOutput, error) {
	v.all.Add(1)
	return v.Local.RestoreSecret(ctx, in, o...)
}

// awsTypeStore is Secrets Manager as typeStore: a awstest.Local behind valueReads.
type awsTypeStore struct {
	sm *valueReads
	st *testStores
}

func (s awsTypeStore) stores() *testStores { return s.st }

func (s awsTypeStore) put(_ *testing.T, name string, tags map[string]string, value string) {
	s.sm.Put(awstest.LocalSecret{Name: policytest.ID(name), KmsKeyID: awstest.KeyARN, Tags: maps.Clone(tags), Value: value})
}

func (s awsTypeStore) has(_ *testing.T, name string) bool {
	_, err := s.sm.Local.DescribeSecret(context.Background(), &secretsmanager.DescribeSecretInput{SecretId: aws.String(policytest.ID(name))})
	return err == nil
}

func (s awsTypeStore) value(t *testing.T, name string) string { return valueOf(t, s.sm.Local, name) }

func (s awsTypeStore) tags(t *testing.T, name string) map[string]string {
	return awsstore.TagMap(describe(t, s.sm.Local, name).Tags)
}

func (s awsTypeStore) refuseValueReads(denied bool) {
	if denied {
		s.sm.refuse = &smithy.GenericAPIError{Code: "AccessDeniedException", Message: "User: " + adaSignIn + " is not authorized to perform: secretsmanager:GetSecretValue"}
		return
	}
	s.sm.refuse = &smtypes.DecryptionFailure{Message: aws.String("Secrets Manager can't decrypt the protected secret text using the provided KMS key.")}
}

func (s awsTypeStore) valueReads() int { return s.sm.reads }

func (s awsTypeStore) readPermissions() []string {
	return []string{"secretsmanager:GetSecretValue", "kms:Decrypt"}
}

func (s awsTypeStore) calls() int { return int(s.sm.all.Load()) }

func (s awsTypeStore) tagWrites() int { return s.sm.tagWrites }

func (s awsTypeStore) refuseTagReads() {
	// The refusal says only that the call was refused: the permission the client must name is
	// the client's to write, so a client that names none has nothing to copy it from.
	s.sm.refuseDescribe = &smithy.GenericAPIError{Code: "AccessDeniedException", Message: "User: " + adaSignIn + " is not authorized to perform this call"}
}

func (s awsTypeStore) tagReadPermission() string { return "secretsmanager:DescribeSecret" }

func (s awsTypeStore) storeName() string {
	return "AWS Secrets Manager account " + testAccount + " in us-east-1"
}

func (s awsTypeStore) madeBeforeValue() bool { return false }

func (s awsTypeStore) retag(t *testing.T, name string, set map[string]string, remove ...string) {
	t.Helper()
	id := aws.String(policytest.ID(name))
	if len(set) > 0 {
		if _, err := s.sm.Local.TagResource(context.Background(), &secretsmanager.TagResourceInput{SecretId: id, Tags: awsstore.TagList(set)}); err != nil {
			t.Fatalf("the other writer's retag of %s: %v", name, err)
		}
	}
	if len(remove) > 0 {
		if _, err := s.sm.Local.UntagResource(context.Background(), &secretsmanager.UntagResourceInput{SecretId: id, TagKeys: remove}); err != nil {
			t.Fatalf("the other writer's retag of %s: %v", name, err)
		}
	}
}

func (s awsTypeStore) afterEachWrite(f func()) { s.sm.afterWrite = f }

func (s awsTypeStore) setValue(t *testing.T, name, value string) {
	t.Helper()
	if _, err := s.sm.Local.PutSecretValue(context.Background(), &secretsmanager.PutSecretValueInput{SecretId: aws.String(policytest.ID(name)), SecretString: aws.String(value)}); err != nil {
		t.Fatalf("the other writer's value of %s: %v", name, err)
	}
}

func (s awsTypeStore) loseTagWriteAnswer(n int) { s.sm.loseTagAt = s.sm.tagWrites + n }

func (s awsTypeStore) refuseTagWrite(n int) { s.sm.refuseTagAt = s.sm.tagWrites + n }

// gcpTypeStore is Secret Manager as typeStore: a fakeSecretManager.
type gcpTypeStore struct {
	fake *gcptest.FakeSecretManager
	st   *testStores
}

func (s gcpTypeStore) stores() *testStores { return s.st }

// id is the resource name of the secret a session asks for as name.
func (s gcpTypeStore) id(t *testing.T, name string) string {
	t.Helper()
	slug, err := policy.NameToSlug(name)
	if err != nil {
		t.Fatal(err)
	}
	return testGCPPrefix + slug
}

func (s gcpTypeStore) put(t *testing.T, name string, tags map[string]string, value string) {
	id := s.id(t, name)
	s.fake.Mu.Lock()
	defer s.fake.Mu.Unlock()
	s.fake.Secrets[id] = &gcptest.FakeSecret{
		Secret:      &secretmanagerpb.Secret{Name: id, Annotations: maps.Clone(tags), Etag: "1"},
		Versions:    []*secretmanagerpb.SecretVersion{{Name: id + "/versions/1", State: secretmanagerpb.SecretVersion_ENABLED}},
		Payloads:    [][]byte{[]byte(value)},
		EtagCounter: 1,
	}
}

func (s gcpTypeStore) has(t *testing.T, name string) bool {
	id := s.id(t, name)
	s.fake.Mu.Lock()
	defer s.fake.Mu.Unlock()
	_, ok := s.fake.Secrets[id]
	return ok
}

func (s gcpTypeStore) value(t *testing.T, name string) string {
	id := s.id(t, name)
	s.fake.Mu.Lock()
	defer s.fake.Mu.Unlock()
	entry, ok := s.fake.Secrets[id]
	if !ok || len(entry.Payloads) == 0 {
		t.Fatalf("Secret Manager holds no value of %s", id)
	}
	return string(entry.Payloads[len(entry.Payloads)-1])
}

func (s gcpTypeStore) tags(t *testing.T, name string) map[string]string {
	id := s.id(t, name)
	s.fake.Mu.Lock()
	defer s.fake.Mu.Unlock()
	entry, ok := s.fake.Secrets[id]
	if !ok {
		t.Fatalf("Secret Manager holds no %s", id)
	}
	return maps.Clone(entry.Secret.GetAnnotations())
}

func (s gcpTypeStore) refuseValueReads(denied bool) {
	s.fake.Mu.Lock()
	defer s.fake.Mu.Unlock()
	s.fake.RefuseAccess = codes.FailedPrecondition
	if denied {
		s.fake.RefuseAccess = codes.PermissionDenied
	}
}

func (s gcpTypeStore) valueReads() int {
	s.fake.Mu.Lock()
	defer s.fake.Mu.Unlock()
	return s.fake.Accesses
}

func (s gcpTypeStore) calls() int {
	_, calls := s.fake.CalledUnder()
	return calls
}

func (s gcpTypeStore) tagWrites() int {
	return strings.Count(strings.Join(s.fake.Called(), " ")+" ", "UpdateSecret ")
}

func (s gcpTypeStore) readPermissions() []string { return []string{"secretmanager.versions.access"} }

func (s gcpTypeStore) refuseTagReads() {
	s.fake.Mu.Lock()
	defer s.fake.Mu.Unlock()
	s.fake.RefuseMethods = map[string]codes.Code{"GetSecret": codes.PermissionDenied}
}

func (s gcpTypeStore) retag(t *testing.T, name string, set map[string]string, remove ...string) {
	t.Helper()
	id := s.id(t, name)
	s.fake.Mu.Lock()
	defer s.fake.Mu.Unlock()
	entry, ok := s.fake.Secrets[id]
	if !ok {
		t.Fatalf("the other writer's retag: Secret Manager holds no %s", id)
	}
	annotations := maps.Clone(entry.Secret.GetAnnotations())
	if annotations == nil {
		annotations = map[string]string{}
	}
	maps.Copy(annotations, set)
	for _, key := range remove {
		delete(annotations, key)
	}
	entry.Secret.Annotations = annotations
	entry.EtagCounter++
	entry.Secret.Etag = strconv.Itoa(entry.EtagCounter)
}

func (s gcpTypeStore) setValue(t *testing.T, name, value string) {
	t.Helper()
	if _, err := s.fake.AddSecretVersion(context.Background(), &secretmanagerpb.AddSecretVersionRequest{Parent: s.id(t, name), Payload: &secretmanagerpb.SecretPayload{Data: []byte(value)}}); err != nil {
		t.Fatalf("the other writer's value of %s: %v", name, err)
	}
}

func (s gcpTypeStore) afterEachWrite(f func()) {
	s.fake.AfterCall = func(method string) {
		if method == "AddSecretVersion" || method == "UpdateSecret" {
			f()
		}
	}
}

func (s gcpTypeStore) tagReadPermission() string { return "secretmanager.secrets.get" }

func (s gcpTypeStore) madeBeforeValue() bool { return true }

func (s gcpTypeStore) storeName() string { return "GCP Secret Manager project " + testGCPProject }

// tagWriteHook makes the nth UpdateSecret from now on answer code: as refused before the fake
// acts (refuse), or once it has applied the call. The fake reads what a call answers before it
// runs BeforeCall, so a call's BeforeCall arms the next call.
func (s gcpTypeStore) tagWriteHook(n int, code codes.Code, refuse bool) {
	s.fake.Mu.Lock()
	defer s.fake.Mu.Unlock()
	arm := func(on bool) {
		table := &s.fake.AnswerAfter
		if refuse {
			table = &s.fake.RefuseMethods
		}
		if *table == nil {
			*table = map[string]codes.Code{}
		}
		if on {
			(*table)["UpdateSecret"] = code
		} else {
			delete(*table, "UpdateSecret")
		}
	}
	if n == 1 {
		arm(true)
	}
	calls := 0
	s.fake.BeforeCall = func(method string) {
		if method != "UpdateSecret" {
			return
		}
		calls++
		s.fake.Mu.Lock()
		defer s.fake.Mu.Unlock()
		arm(calls == n-1)
	}
}

func (s gcpTypeStore) loseTagWriteAnswer(n int) { s.tagWriteHook(n, codes.Unavailable, false) }

func (s gcpTypeStore) refuseTagWrite(n int) { s.tagWriteHook(n, codes.PermissionDenied, true) }
