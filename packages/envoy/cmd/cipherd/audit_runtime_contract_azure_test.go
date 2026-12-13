//go:build multiprocess

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets/secretstest"
)

const (
	contractAzureIssuer     = "https://cluster.example"
	contractAzureName       = "azure.ada.probe"
	contractAzureConfigured = "AZURE_RUNTIME_CONFIGURED"
	contractAzureIdentity   = `{"tenant_id":"runtime-tenant","client_id":"runtime-client"}`
)

type contractAzureRig struct {
	*writerRig
	cluster   *secretstest.Kubernetes
	projected string
	name      string
	file      bool
	pod       pod
	asked     writerAsk
	grant     string
}

func newContractAzureRig(t *testing.T, w *writerRun, name, tier, configured string) *contractAzureRig {
	t.Helper()
	cluster := secretstest.NewKubernetes(t, secretstest.KubernetesOptions{Issuer: contractAzureIssuer})
	now := time.Now().UTC().Truncate(time.Second)
	projected := secretstest.ClusterToken(contractAzureIssuer, "system:serviceaccount:example:broker", []string{secretstest.ExchangeAudience}, now, now.Add(time.Hour))
	r := w.rig(t,
		"KUBERNETES_SERVICE_HOST=", "KUBERNETES_SERVICE_PORT=",
		"BROKER_AZURE_ISSUER="+contractAzureIssuer,
		"BROKER_AZURE_LOGIN_SECRET="+configured,
		"BROKER_AZURE_TOKEN_FILE="+writeTempFile(t, "projected-azure-token", []byte(projected)),
		"BROKER_AIRLOCK_TEST_KUBERNETES_ADDRESS="+cluster.Address,
		"BROKER_AIRLOCK_TEST_KUBERNETES_TOKEN_FILE="+cluster.TokenFile,
		"BROKER_AIRLOCK_TEST_KUBERNETES_CA_FILE="+cluster.CAFile,
		"BROKER_PROFILES_FILE="+writeTempFile(t, "azure-namespaces.json", []byte(`{"namespaces":["ada"]}`)),
	)
	slug, err := policy.NameToSlug(name)
	if err != nil {
		t.Fatal("Azure fixture has no valid memory-store slug")
	}
	owner := "shared"
	if tier == "human" {
		owner = ada
	}
	fieldsAppendSecrets(r, []map[string]any{{
		"name":  testSecretsPrefix + slug,
		"tags":  map[string]string{"owner": owner, "tier": tier, "type": policy.TypeAzureLogin},
		"value": contractAzureIdentity,
	}})
	r.boot()
	by := r.login(writerService, writerLoginAccount, "")
	p := r.enroll(by, "azure-runtime-pod", "", "", "", false)
	asked := r.ask(p, "azure-runtime", name)
	decision := "automatic"
	if tier == "human" {
		if asked.State != "pending" || asked.Record == nil || asked.Grant != nil {
			t.Fatal("configured file fixture needs a real pending human-approval request")
		}
		r.decide(asked, true)
		status, body := r.call(http.MethodGet, "/v1/requests/"+asked.ID, nil, &p, nil)
		writerStatus(t, status, http.StatusOK)
		writerDecode(t, body, &asked)
		decision = "approval"
	}
	if asked.State != "granted" || asked.Grant == nil || r.count(`select count(*) from request_secrets where request_id=$1 and name=$2 and decision=$3`, asked.ID, name, decision) != 1 {
		t.Fatal("Azure fixture did not obtain its intended grant through the real request and approval routes")
	}
	if len(cluster.Recorded()) != 0 || cluster.LastIssued() != "" {
		t.Fatal("Azure fixture setup unexpectedly called the TokenRequest stand-in")
	}
	return &contractAzureRig{writerRig: r, cluster: cluster, projected: projected, name: name, file: name == configured, pod: p, asked: asked, grant: *asked.Grant}
}

func contractAzureTokenRequest(t *testing.T, w *writerRun) bool {
	a := newContractAzureRig(t, w, contractAzureName, "agent", contractAzureConfigured)
	failed := a.deferredUse(refusalTokenRequest)
	calls := a.cluster.Recorded()
	want := []secretstest.Call{
		secretstest.GetAccount(contractAzureName, http.StatusNotFound),
		secretstest.CreateAccount(contractAzureName, http.StatusCreated),
		secretstest.RequestToken(contractAzureName),
	}
	issued := a.cluster.LastIssued()
	issuance := issued != "" && reflect.DeepEqual(calls, want) && a.mintHashMatches(issued)
	w.evidence.judge(refusalTokenRequest, "actual-tokenrequest-before-failed-use", issuance,
		"GET/create/TokenRequest of the stored dotted name, Azure exchange audience, 3600 seconds, and the broker's matching successful-mint hash",
		map[string]any{"upstream_calls": len(calls), "expected_call_sequence": reflect.DeepEqual(calls, want), "token_issued": issued != "", "broker_mint_hash_matches": a.mintHashMatches(issued)})
	a.sql(`delete from refusal_azure_commit_fault where grant_id=$1`, a.grant)
	recovered := a.releaseMatches(refusalTokenRequest, "same-grant-tokenrequest-recovery")
	want = append(want, secretstest.GetAccount(contractAzureName, http.StatusOK), secretstest.RequestToken(contractAzureName))
	calls = a.cluster.Recorded()
	upstream := reflect.DeepEqual(calls, want)
	w.evidence.judge(refusalTokenRequest, "tokenrequest-recovery-upstream", upstream,
		"the next explicit release reuses the ServiceAccount and asks for a token again; no upstream revoke is claimed",
		map[string]any{"upstream_calls": len(calls), "expected_call_sequence": upstream})
	return failed && issuance && recovered && upstream
}

func contractAzureApprovalGuard(t *testing.T, w *writerRun) bool {
	a := newContractAzureRig(t, w, contractAzureConfigured, "agent", contractAzureConfigured)
	awaitLogCaughtUp(t, a.broker)
	before := a.snapshot()
	beforeMints := len(a.mintLines())
	beforeReleased := a.releaseLines()
	status, body := a.values()
	awaitLogCaughtUp(t, a.broker)
	var answer struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	decoded := json.Unmarshal(body, &answer) == nil
	guard := decoded && status == http.StatusBadGateway && answer.Code == "MINT_FAILED" && strings.Contains(answer.Error, "Azure login requires a person's approval")
	unchanged := reflect.DeepEqual(before, a.snapshot())
	noMint := len(a.mintLines()) == beforeMints && len(a.cluster.Recorded()) == 0 && a.cluster.LastIssued() == ""
	noValue := contractAzureNoValue(body, a.projected)
	noRelease := a.releaseLines() == beforeReleased
	ok := guard && unchanged && noMint && noValue && noRelease
	w.evidence.judge(refusalAzureGuard, "configured-automatic-grant-refused-before-mint", ok,
		"the configured secret's automatic grant fails its approval guard, with no mint, value, success line or domain/audit change",
		map[string]any{"http_status": status, "approval_guard_observed": guard, "upstream_calls": len(a.cluster.Recorded()), "no_mint": noMint, "no_value": noValue, "no_release_line": noRelease, "domain_and_audit_unchanged": unchanged})
	return ok
}

func contractAzureFile(t *testing.T, w *writerRun) bool {
	a := newContractAzureRig(t, w, contractAzureConfigured, "human", contractAzureConfigured)
	released := a.releaseMatches(refusalAzureFile, "human-approved-file-release")
	failed := a.deferredUse(refusalAzureFile)
	a.sql(`delete from refusal_azure_commit_fault where grant_id=$1`, a.grant)
	recovered := a.releaseMatches(refusalAzureFile, "same-approved-grant-file-recovery")
	noUpstream := len(a.cluster.Recorded()) == 0 && a.cluster.LastIssued() == ""
	w.evidence.judge(refusalAzureFile, "configured-file-not-tokenrequest", noUpstream,
		"the human-approved configured secret reads the projected file and makes no Kubernetes API call",
		map[string]any{"upstream_calls": len(a.cluster.Recorded()), "tokenrequest_token_issued": a.cluster.LastIssued() != ""})
	return released && failed && recovered && noUpstream
}

func (a *contractAzureRig) values() (int, []byte) {
	return a.call(http.MethodPost, "/v1/grants/"+a.grant+"/values", nil, &a.pod, map[string]any{"reason": "Azure runtime release", "command": []string{"azure-runtime-probe"}})
}

func (a *contractAzureRig) token() string {
	if a.file {
		return a.projected
	}
	return a.cluster.LastIssued()
}

func (a *contractAzureRig) mintLines() []map[string]any {
	return recordsWith(a.broker.Log(), requests.MintMessage, map[string]any{"grant": a.grant, "secret": a.name, "type": policy.TypeAzureLogin, "way": "mint", "slot": requests.SlotAzureFederated})
}

func (a *contractAzureRig) mintHashMatches(token string) bool {
	lines := a.mintLines()
	if token == "" || len(lines) == 0 {
		return false
	}
	sum := sha256.Sum256([]byte(token))
	return lines[len(lines)-1]["sha256"] == hex.EncodeToString(sum[:])
}

func (a *contractAzureRig) releaseLines() int {
	return len(recordsWith(a.broker.Log(), requests.ReleasedMessage, map[string]any{"grant": a.grant}))
}

func (a *contractAzureRig) usedRows() int {
	return a.count(`select count(*) from audit where grant_id=$1 and kind='grant.used'`, a.grant)
}

func (a *contractAzureRig) refusedRows() int {
	return a.count(`select count(*) from audit where grant_id=$1 and kind='grant.release_refused'`, a.grant)
}

func (a *contractAzureRig) snapshot() []byte {
	var related json.RawMessage
	if err := a.db.QueryRow(a.t.Context(), `select jsonb_build_object(
		'enrollment',(select to_jsonb(e) from enrollments e where id=$1),
		'secrets',coalesce((select jsonb_agg(to_jsonb(s) order by name) from request_secrets s where request_id=$2),'[]'),
		'withheld',coalesce((select jsonb_agg(to_jsonb(w) order by name) from withheld_secrets w where enrollment_id=$1),'[]'),
		'placeholders',coalesce((select jsonb_agg(to_jsonb(p) order by name,slot) from airlock_placeholders p where grant_id=$3),'[]'))`,
		a.pod.enrollmentID, a.asked.ID, a.grant).Scan(&related); err != nil {
		a.t.Fatal("read Azure release domain snapshot")
	}
	return fieldsJSON(map[string]json.RawMessage{"decision": a.decisionSnapshot(a.asked.ID), "related": related})
}

func (a *contractAzureRig) deferredUse(property auditProperty) bool {
	awaitLogCaughtUp(a.t, a.broker)
	before := a.snapshot()
	beforeRows, beforeRefused := a.usedRows(), a.refusedRows()
	beforeReleased, beforeMints := a.releaseLines(), len(a.mintLines())
	// A sequence survives rollback, unlike the failed audit row, so it proves COMMIT reached
	// this grant's deferred fault after the real minter had returned successfully.
	a.sql(`create sequence refusal_azure_commit_seen;
		create table refusal_azure_commit_fault(grant_id uuid primary key);
		create function refusal_azure_commit_fault() returns trigger language plpgsql as $$ begin
		if new.kind='grant.used' and exists(select 1 from refusal_azure_commit_fault where grant_id=new.grant_id) then
		perform nextval('refusal_azure_commit_seen');raise exception 'Azure runtime deferred grant.used failure' using errcode='23514';
		end if;return null;end $$;
		create constraint trigger refusal_azure_commit_fault after insert on audit deferrable initially deferred for each row execute function refusal_azure_commit_fault()`)
	a.sql(`insert into refusal_azure_commit_fault values($1)`, a.grant)
	status, body := a.values()
	awaitLogCaughtUp(a.t, a.broker)
	fired := a.count(`select count(*) from refusal_azure_commit_seen where is_called`) == 1
	minted := len(a.mintLines()) == beforeMints+1 && a.mintHashMatches(a.token())
	noValue := contractAzureNoValue(body, a.projected, a.cluster.LastIssued())
	unchanged := reflect.DeepEqual(before, a.snapshot())
	noRelease := a.releaseLines() == beforeReleased
	noUsed := a.usedRows() == beforeRows
	noRefused := a.refusedRows() == beforeRefused
	operational := status == http.StatusInternalServerError || status == http.StatusServiceUnavailable
	ok := fired && minted && operational && noValue && unchanged && noRelease && noUsed && noRefused
	a.w.evidence.judge(property, "deferred-grant-used-commit", ok,
		"successful Azure mint followed by SQLSTATE 23514 at COMMIT: operational failure, no value or release line, unchanged domain/audit, no fabricated release-refused row",
		map[string]any{"http_status": status, "deferred_trigger_fired": fired, "broker_mint_hash_matches": minted, "operational_failure": operational, "no_value": noValue, "no_release_line": noRelease, "domain_and_audit_unchanged": unchanged, "grant_used_unchanged": noUsed, "release_refused_unchanged": noRefused})
	return ok
}

func (a *contractAzureRig) releaseMatches(property auditProperty, caseName string) bool {
	awaitLogCaughtUp(a.t, a.broker)
	beforeRows, beforeRefused := a.usedRows(), a.refusedRows()
	beforeReleased, beforeMints := a.releaseLines(), len(a.mintLines())
	status, body := a.values()
	awaitLogCaughtUp(a.t, a.broker)
	var answer struct {
		Values  map[string]string `json:"values"`
		Airlock json.RawMessage   `json:"airlock"`
	}
	decoded := json.Unmarshal(body, &answer) == nil
	var identity map[string]json.RawMessage
	var document struct {
		TenantID       string    `json:"tenant_id"`
		ClientID       string    `json:"client_id"`
		FederatedToken string    `json:"federated_token"`
		ExpiresAt      time.Time `json:"expires_at"`
	}
	value := []byte(answer.Values[a.name])
	documentMatches := decoded && len(answer.Values) == 1 && len(answer.Airlock) == 0 &&
		json.Unmarshal(value, &identity) == nil && len(identity) == 4 && json.Unmarshal(value, &document) == nil &&
		document.TenantID == "runtime-tenant" && document.ClientID == "runtime-client" &&
		a.token() != "" && document.FederatedToken == a.token() && document.ExpiresAt.After(time.Now())
	minted := len(a.mintLines()) == beforeMints+1 && a.mintHashMatches(a.token())
	used := a.usedRows() == beforeRows+1 && a.releaseLines() == beforeReleased+1 && a.refusedRows() == beforeRefused
	ok := status == http.StatusOK && documentMatches && minted && used
	a.w.evidence.judge(property, caseName, ok,
		"the same grant returns its real Azure identity document and current token, with one committed use and success line",
		map[string]any{"http_status": status, "identity_document_matches": documentMatches, "broker_mint_hash_matches": minted, "one_committed_use_and_release_line": used})
	return ok
}

func contractAzureNoValue(body []byte, tokens ...string) bool {
	var answer map[string]json.RawMessage
	if json.Unmarshal(body, &answer) != nil || len(answer["code"]) == 0 || len(answer["error"]) == 0 {
		return false
	}
	for _, field := range []string{"values", "airlock", "token", "access_token", "refresh_token", "federated_token", "proxy_url", "placeholders"} {
		if _, present := answer[field]; present {
			return false
		}
	}
	for _, token := range tokens {
		if token != "" && strings.Contains(string(body), token) {
			return false
		}
	}
	return !strings.Contains(string(body), contractAzureIdentity)
}
