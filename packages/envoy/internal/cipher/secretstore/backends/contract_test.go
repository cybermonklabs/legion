package backends_test

import (
	"maps"
	"strconv"
	"sync"
	"testing"
	"time"

	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/aws"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/aws/awstest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/backends"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp/gcptest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword/onepasswordtest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/secretstoretest"
)

// storeRigs are the rigs the store contract runs on, by Backend.ID(): each store over its fake. A
// store the registry holds with no row fails TestEachRegisteredStoreRunsTheContract.
var storeRigs = map[string]func(t *testing.T) secretstoretest.StoreRig{
	"aws":         awsRig,
	"gcp":         gcpRig,
	"memory":      memoryRig,
	"onepassword": onePasswordRig,
}

// TestEachRegisteredStoreRunsTheContract runs the store contract on every store the registry holds,
// on its row of storeRigs, and fails for a registered store with no row, so no store joins the
// registry without running the contract against its fake.
//
// The named revert: take a store's row out, and the test fails naming the store.
func TestEachRegisteredStoreRunsTheContract(t *testing.T) {
	stores := backends.All()
	if len(stores) == 0 {
		t.Fatal("UNKNOWN: the registry holds no store, so no contract ran")
	}
	for _, b := range stores {
		rig, ok := storeRigs[b.ID()]
		if !ok {
			t.Errorf("the %s store has no row in storeRigs: give it the rig the store contract runs it on", b.ID())
			continue
		}
		secretstoretest.StoreContract(t, b.ID(), rig)
	}
}

// awsRig is the AWS store over awstest.Local, the stand-in for the Secrets Manager and KMS calls it
// reads with: a secret off the key names another key, and an Unfilled one carries the create label
// as a tag and holds no value.
func awsRig(t *testing.T) secretstoretest.StoreRig {
	const (
		prefix   = "example/agent-secrets/"
		otherKey = "arn:aws:kms:us-east-1:111122223333:key/abcd1234-12ab-34cd-56ef-1234567890ab"
	)
	local := awstest.NewLocal()
	name := func(slug string) string { return prefix + slug }
	return secretstoretest.StoreRig{
		Store: aws.Store{Client: local, KMS: local, KeyARN: awstest.KeyARN}, Prefix: prefix, OffKey: true, Unfilled: true,
		Put: func(_ *testing.T, f secretstoretest.Fixture) {
			s := awstest.LocalSecret{Name: name(f.Slug), KmsKeyID: awstest.KeyARN, Tags: maps.Clone(f.Tags), Value: f.Value}
			if f.Outside {
				s.Name = "x" + name(f.Slug)
			}
			if f.OffKey {
				s.KmsKeyID = otherKey
			}
			if f.Unfilled {
				s.Tags[secretstore.CreateLabel] = "0123456789abcdef0123456789abcdef"
			}
			if f.Deleted {
				deleted := time.Now().UTC().Add(-time.Hour)
				s.DeletedAt = &deleted
			}
			local.Put(s)
		},
		Remove: func(_ *testing.T, slug string) { local.Delete(name(slug)) },
	}
}

// gcpRig is the GCP store over the fake Secret Manager: a secret off the key is on Google's default
// one, an Unfilled one carries the create label and holds no version, and one scheduled for
// deletion has an expire_time.
func gcpRig(t *testing.T) secretstoretest.StoreRig {
	const (
		project = gcptest.Project
		prefix  = project + "/secrets/agent-secrets-"
		key     = "projects/example-project/locations/global/keyRings/agent-secrets/cryptoKeys/agent-secrets"
	)
	f := gcptest.NewFake(map[string]gcptest.Stored{})
	numbers := map[string]int{}
	return secretstoretest.StoreRig{
		Store: gcp.New(gcptest.Start(t, f), key), Prefix: prefix, OffKey: true, Unfilled: true,
		Put: func(_ *testing.T, fixture secretstoretest.Fixture) {
			name := prefix + fixture.Slug
			if fixture.Outside {
				name = project + "/secrets/x" + prefix[len(project+"/secrets/"):] + fixture.Slug
			}
			s := gcptest.Stored{
				Annotations: maps.Clone(fixture.Tags), ReplicationKey: key, VersionKey: key,
				State: secretmanagerpb.SecretVersion_ENABLED, Value: []byte(fixture.Value),
				NoVersion: fixture.Value == "",
			}
			if fixture.OffKey {
				s.ReplicationKey, s.VersionKey = "", ""
			}
			if fixture.Unfilled {
				s.Labels = map[string]string{secretstore.CreateLabel: "0123456789abcdef0123456789abcdef"}
			}
			if fixture.Deleted {
				s.Expires = time.Now().Add(30 * 24 * time.Hour)
			}
			f.Mu.Lock()
			defer f.Mu.Unlock()
			if held, ok := f.Secrets[name]; !ok || string(held.Value()) != fixture.Value {
				numbers[name]++
			}
			s.Number = strconv.Itoa(numbers[name])
			f.Secrets[name] = s.Secret(name)
		},
		Remove: func(_ *testing.T, slug string) {
			f.Mu.Lock()
			defer f.Mu.Unlock()
			delete(f.Secrets, prefix+slug)
		},
	}
}

// memoryRig is the memory store: a secret off the key is marked OffKey, and an Unfilled one carries
// the create label as a tag and holds no value.
func memoryRig(*testing.T) secretstoretest.StoreRig {
	const prefix = "example/agent-secrets/"
	store := memory.New()
	return secretstoretest.StoreRig{
		Store: store, Prefix: prefix, OffKey: true, Unfilled: true,
		Put: func(_ *testing.T, f secretstoretest.Fixture) {
			s := memory.Secret{Name: prefix + f.Slug, Tags: maps.Clone(f.Tags), Value: f.Value, OffKey: f.OffKey}
			if f.Outside {
				s.Name = "x" + s.Name
			}
			if f.Unfilled {
				s.Tags[secretstore.CreateLabel] = "0123456789abcdef0123456789abcdef"
			}
			if f.Deleted {
				deleted := time.Now().UTC().Add(-time.Hour)
				s.DeletedAt = &deleted
			}
			store.Put(s)
		},
		Remove: func(_ *testing.T, slug string) { store.Delete(prefix + slug) },
	}
}

// onePasswordVault is the vault the rigs read: an id of 1Password's form, and no real vault's.
const onePasswordVault = "vault0000000000000000000aa"

// onePasswordRig is the 1Password store over its fake vault: each fixture is an API Credential
// item another writer made, its value the credential and its tags the cipher section's fields, and
// an archived item is one scheduled for deletion. Every item of a vault is on that vault's own
// encryption and no create leaves an item waiting for its value, so the rig holds neither an
// off-key nor an Unfilled secret. The store's reads answer the items it keeps for its ReadLag,
// which Pass lets go by on the clock the fake vault and the store share.
func onePasswordRig(*testing.T) secretstoretest.StoreRig {
	const prefix = "cipher-"
	at := &movingClock{now: time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC)}
	fake := &onepasswordtest.Fake{Now: at.Now}
	ids := map[string]string{}
	return secretstoretest.StoreRig{
		Store:   onepassword.New(fake, onePasswordVault, onepassword.Unlimited, at.Now),
		Prefix:  prefix,
		ReadLag: onepassword.ReadLag,
		Pass:    func(_ *testing.T, d time.Duration) { at.Add(d) },
		Put: func(_ *testing.T, f secretstoretest.Fixture) {
			title := prefix + f.Slug
			if f.Outside {
				title = "x" + title
			}
			state := onepassword.StateActive
			if f.Deleted {
				state = onepassword.StateArchived
			}
			ids[f.Slug] = fake.Hold(onepassword.Item{ID: ids[f.Slug], Title: title, State: state, Credential: f.Value, Cipher: maps.Clone(f.Tags)}).ID
		},
		Remove: func(_ *testing.T, slug string) { fake.Remove(ids[slug]) },
	}
}

// movingClock is the clock the 1Password rigs share with their fake vault, which Pass moves.
type movingClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *movingClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *movingClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}
