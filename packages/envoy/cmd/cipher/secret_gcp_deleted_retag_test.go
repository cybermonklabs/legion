package main

import (
	"maps"
	"strings"
	"testing"
	"time"

	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/aws/awstest"
)

// TestAGCPRetagOfADeletedSecretChecksItsValueAsMainDid: Secret Manager keeps a secret scheduled
// for deletion, value and all, until its expire_time, and main's agent-secrets read that value with
// AccessSecretVersion alone. So a retag that changes such a secret's type checks its value and
// writes the tags, as main's did; then the broker, which serves no secret scheduled for deletion,
// refuses it on the reread, and the retag exits 1 saying so after the write (main's reread). The
// broker's own Read still refuses the secret (gcp's TestTheCLIsWordsChangeNoAnswerOfRead).
// Control: the same retag over a value the type's minter refuses is refused before any write, so
// the value was read.
//
//nolint:paralleltest // it sets environment variables of the whole process (main.startSecretBrokerWith, t.Setenv at secret_test.go:315); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns, signal.Notify at children.go:119); it sets a package variable the package's other tests read (main.runSecretOn, (*testStores).env, main.runChild, runningChildren set at children.go:77).
func TestAGCPRetagOfADeletedSecretChecksItsValueAsMainDid(t *testing.T) {
	rig := storeRigs["gcp"](t)
	startSecretBrokerWith(t, rig.settings, rig.answer)
	store := rig.store.(gcpTypeStore)
	deleted := func(name, value string) {
		store.put(t, name, awstest.Secret(name, "ada@example.com", policy.TierAgent, "").Tags, value)
		id := store.id(t, name)
		store.fake.Mu.Lock()
		defer store.fake.Mu.Unlock()
		store.fake.Secrets[id].Secret.Expiration = &secretmanagerpb.Secret_ExpireTime{ExpireTime: timestamppb.New(time.Now().Add(30 * 24 * time.Hour))}
	}
	deleted("DOOMED_KEY", policytest.TypeValue(policy.TypeGitHubApp))
	_, stderr, code := runSecretOn(t, rig.store.stores(), "retag", "DOOMED_KEY", "--type", policy.TypeGitHubApp, "--github-owners", "acme-org")
	if code != 1 || !strings.Contains(stderr, "refuses DOOMED_KEY after the write to "+store.storeName()) || strings.Contains(stderr, "nothing is written") {
		t.Fatalf("a retag of a deleted secret's type: exit %d stderr %q; want 1, the broker refusing it after the write, as main", code, stderr)
	}
	if tags := store.tags(t, "DOOMED_KEY"); tags[policy.TagType] != policy.TypeGitHubApp || tags[policy.TagGitHubOwners] != "acme-org" {
		t.Fatalf("tags after the retag = %v; want github-app for acme-org, written as main wrote them", tags)
	}
	if n := store.valueReads(); n != 1 {
		t.Fatalf("value reads = %d; want 1, the retag's check of the value", n)
	}

	noAppID := appValue(t, map[string]string{"private_key": appKeyPEM(t)})
	deleted("REFUSED_KEY", noAppID)
	before := store.tags(t, "REFUSED_KEY")
	if _, stderr, code := runSecretOn(t, rig.store.stores(), "retag", "REFUSED_KEY", "--type", policy.TypeGitHubApp, "--github-owners", "acme-org"); code != exitUsageError || !strings.Contains(stderr, mintRefusal(t, policy.TypeGitHubApp, noAppID)) {
		t.Fatalf("control: a retag of a deleted secret over a value github-app refuses: exit %d stderr %q; want %d naming the refusal", code, stderr, exitUsageError)
	}
	if got := store.tags(t, "REFUSED_KEY"); !maps.Equal(got, before) {
		t.Fatalf("control: the refused retag left tags %v, were %v", got, before)
	}
}
