// person_rule_pod_test.go drives a pod whose account a BROKER_POD_PERSON_RULES rule maps to a
// person, through the compiled broker and the compiled agent-secrets: the person is read from the
// pod's own projected token by the rule, with no entry naming the account in any setting.
package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

const (
	// personRuleIssuer is the name of the cluster whose person accounts the rule maps, and
	// personRuleOtherIssuer the name of a cluster the broker trusts whose person accounts it maps
	// to nobody: any of its users who may make an account of that name could make one.
	personRuleIssuer      = "cluster-a"
	personRuleOtherIssuer = "cluster-b"
	// personRuleAdaAccount is the account ada's pods run as in a role namespace the rule lists.
	personRuleAdaAccount = "system:serviceaccount:engineering:person-ada"
	// personRuleHumanSecret is ada's own secret at the human tier.
	personRuleHumanSecret = "ADA_HUMAN_TOKEN"
)

// TestAPersonRulesPodActsForItsPersonWithNoEntry drives the REAL compiled broker on a real
// Postgres, with two named cluster issuers, and the REAL compiled agent-secrets as each pod runs
// it: `enroll --pod`, with no --service, and the pod's own projected token, bound to its pod.
//
// The broker's settings name no account at all: no BROKER_SERVICE_LOGINS and no
// BROKER_POD_OPERATORS entry. One BROKER_POD_PERSON_RULES rule maps
// system:serviceaccount:<engineering or research>:person-<name> of personRuleIssuer to
// <name>@example.com. Ada's pod, as person-ada in engineering with a token of that issuer, enrols
// as ada: its enrolment names her as its operator, her agent-tier secret is granted at once, and
// her human-tier secret waits for her approval.
//
// The negative controls run on the same broker, each enrolling the same way: the same account
// with a token of the other cluster's issuer, and person-ada in a namespace the rule does not
// list, are each refused at the login, so neither enrols at all.
//
// It skips when BROKER_TEST_DATABASE_URL is unset, as every Postgres-backed broker test does.
func TestAPersonRulesPodActsForItsPersonWithNoEntry(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	ruled := oidctest.New(t)
	ruledKey := ruled.PublishKey(t, "ruled-cluster-key")
	other := oidctest.New(t)
	otherKey := other.PublishKey(t, "other-cluster-key")
	store := &requesterStore{
		path: filepath.Join(t.TempDir(), "memory-secrets.json"),
		rows: []memory.Secret{
			requesterRow(personPodSecret, personPodPerson, policy.TierAgent, personPodSecretValue, nil),
			requesterRow(personRuleHumanSecret, personPodPerson, policy.TierHuman, "ada-human-token-value", nil),
		},
	}
	store.write(t)
	cli := buildAgentSecrets(t)

	broker := startBroker(t, brokerOptions{Env: []string{
		"BROKER_DATABASE_URL=" + databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + store.path,
		// The rule's cluster is the second issuer, so a rule taking the first issuer alone, as an
		// account entry that names none does, would map nobody here.
		"BROKER_K8S_OIDC_ISSUER=" + personRuleOtherIssuer + "=" + other.URL() + "," + personRuleIssuer + "=" + ruled.URL(),
		"BROKER_K8S_OIDC_AUDIENCE=" + personPodAudience,
		"BROKER_POD_PERSON_RULES=$1@example.com=^system:serviceaccount:(?:engineering|research):person-([a-z0-9-]+)$=" + personRuleIssuer,
		"BROKER_PERSON_DOMAIN=example.com",
	}})
	base := "http://" + broker.Addr
	if refused := recordsWith(broker.Boot, policy.RefusedMessage, nil); len(refused) != 0 {
		t.Fatalf("the broker refused a secret at boot, %v; it must serve ada's two secrets:\n%s", refused, broker.Boot)
	}

	// enrol runs `agent-secrets enroll --pod` with no --service, as a person's pod runs it, with a
	// projected token of account, signed by cluster's key and bound to the pod named podName whose
	// UID is session.runtimeID. It answers the session, its exit code and its stderr.
	enrol := func(session requesterSession, cluster *oidctest.Issuer, key *oidctest.Key, account, podName string) (requesterSession, int, string) {
		t.Helper()
		claims := cluster.Claims(account, personPodAudience)
		claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"name": podName, "uid": session.runtimeID}}
		tokenFile := filepath.Join(t.TempDir(), session.runtimeID+"-token")
		writeWhole(t, tokenFile, cluster.Mint(t, key, claims))
		session.keyDir = filepath.Join(t.TempDir(), session.runtimeID)
		code, stdout, stderr := session.run(t, cli, base, "enroll", "--pod", "--pod-token-file", tokenFile, "--out", session.keyDir)
		session.enrollmentID = strings.TrimSpace(stdout)
		return session, code, stderr
	}

	t.Log("--- ada's pod: person-ada in engineering, with a token of the rule's cluster, enrols with no --service")
	adaPod, code, stderr := enrol(requesterSession{name: "ada-rule-pod", runtimeID: "ada-rule-pod-uid", person: personPodPerson}, ruled, ruledKey, personRuleAdaAccount, "ada-rule-pod")
	if code != 0 || adaPod.enrollmentID == "" {
		t.Fatalf("agent-secrets enroll --pod as %s of %s exited %d, want 0 and the enrollment id on stdout\nstderr: %s", personRuleAdaAccount, personRuleIssuer, code, stderr)
	}
	code, stdout, stderr := adaPod.run(t, cli, base, "self")
	if operator := cliField(t, stdout, "operator"); code != 0 || operator != personPodPerson {
		t.Fatalf("agent-secrets self as ada's pod exited %d with operator %q, want 0 and %s: the rule maps the pod's account to ada\nstderr: %s", code, operator, personPodPerson, stderr)
	}

	t.Log("--- ada's pod is granted ada's agent-tier secret at once")
	code, stdout, stderr = adaPod.run(t, cli, base, "request", personPodSecret, "--reason", "test")
	if state := cliField(t, stdout, "state"); code != 0 || state != "granted" {
		t.Fatalf("agent-secrets request %s as ada's pod exited %d with state %q, want 0 and granted: the pod acts as ada, and ada's own agent-tier secret needs no approval\nstdout: %s\nstderr: %s",
			personPodSecret, code, state, stdout, stderr)
	}

	t.Log("--- ada's pod waits for ada's approval of ada's human-tier secret")
	code, stdout, stderr = adaPod.run(t, cli, base, "request", personRuleHumanSecret, "--reason", "test")
	if state := cliField(t, stdout, "state"); code != cliExitPending || state != "pending" {
		t.Fatalf("agent-secrets request %s as ada's pod exited %d with state %q, want %d and pending: a human-tier secret waits for its person\nstdout: %s\nstderr: %s",
			personRuleHumanSecret, code, state, cliExitPending, stdout, stderr)
	}
	if want := "waiting for " + personPodPerson + " to approve it"; !strings.Contains(stdout, want) {
		t.Fatalf("ada's pending request does not wait on %s; want %q in:\n%s", personPodPerson, want, stdout)
	}

	for _, refused := range []struct {
		name, account, runtimeID string
		cluster                  *oidctest.Issuer
		key                      *oidctest.Key
	}{
		{"person-ada with a token of the cluster the rule does not name", personRuleAdaAccount, "ada-other-cluster-uid", other, otherKey},
		{"person-ada in a namespace the rule does not list", "system:serviceaccount:legion:person-ada", "ada-other-namespace-uid", ruled, ruledKey},
	} {
		t.Log("--- the negative control: " + refused.name)
		pod, code, stderr := enrol(requesterSession{name: refused.runtimeID, runtimeID: refused.runtimeID, service: "no service"}, refused.cluster, refused.key, refused.account, refused.runtimeID)
		if code == 0 || pod.enrollmentID != "" || !strings.Contains(stderr, "ACCOUNT_NOT_LISTED") {
			t.Fatalf("agent-secrets enroll --pod as %s exited %d with enrollment %q, want a refusal ACCOUNT_NOT_LISTED: no rule maps it and no setting names it\nstderr: %s",
				refused.name, code, pod.enrollmentID, stderr)
		}
	}
}
