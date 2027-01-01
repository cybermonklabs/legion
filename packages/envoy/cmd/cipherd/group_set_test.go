package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/groups"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const groupSyncAccount = "system:serviceaccount:example-ns:example-group-sync"

// groupSetAge is the broker's broker_group_members_age_seconds sample, with the set's age by this
// test's clock just before and just after the scrape, which the broker's own reading falls between.
func groupSetAge(t *testing.T, b *brokerProcess, asOf time.Time) (age, low, high float64) {
	t.Helper()
	low = time.Since(asOf).Seconds()
	samples := scrapeMetric(t, b.MetricsAddr(t), groups.AgeMetric)
	high = time.Since(asOf).Seconds()
	age, ok := samples[""]
	if !ok {
		t.Fatalf("the broker at %s exports no %s sample: %v", b.Addr, groups.AgeMetric, samples)
	}
	return age, low, high
}

// TestEachBrokerProcessExportsTheAgeOfTheSetASyncTold: cipherd reads the stored set of group
// members at start, exports its age, and follows a write that another process took by that write's
// notification, so the set's freshness, which every decision that names a group reads, can be
// measured on every process.
func TestEachBrokerProcessExportsTheAgeOfTheSetASyncTold(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	cluster := oidctest.New(t)
	key := cluster.PublishKey(t, "signing-key")
	memorySecretsFile := filepath.Join(t.TempDir(), "memory-secrets.json")
	if err := os.WriteFile(memorySecretsFile, []byte(`{"secrets": []}`), 0o600); err != nil {
		t.Fatal(err)
	}
	binary, giveUp := brokerGivingUp(t)
	env := []string{
		giveUp,
		"BROKER_DATABASE_URL=" + databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + memorySecretsFile,
		"BROKER_K8S_OIDC_ISSUER=" + cluster.URL(),
		"BROKER_K8S_OIDC_AUDIENCE=" + enrolmentAudience,
		"BROKER_API_ACCOUNTS=group-sync=" + groupSyncAccount,
	}
	writer := startBroker(t, brokerOptions{Binary: binary, NoWaitForListening: true, Env: env})
	follower := startBroker(t, brokerOptions{Binary: binary, NoWaitForListening: true, Env: env})
	brokers := map[string]*brokerProcess{"the broker that takes the write": writer, "the other broker": follower}
	for name, b := range brokers {
		b.AwaitListening(t)
		b.AwaitRecord(t, groups.ListeningMessage, map[string]any{"revision": 0})
		if age, _, _ := groupSetAge(t, b, time.Now()); !math.IsNaN(age) {
			t.Fatalf("before any sync told a set, %s exports %s %v, want NaN", name, groups.AgeMetric, age)
		}
	}

	asOf := time.Now().Add(-time.Minute).UTC()
	body := fmt.Sprintf(`{"as_of": %q, "groups": {"team@example.com": ["ada@example.com"]}}`, asOf.Format(time.RFC3339Nano))
	status, answer := newPlainBroker(writer.Addr).callAs(t, http.MethodPut, "/v1/groups",
		accountToken(t, cluster, key, groupSyncAccount), "application/json", body)
	if status != http.StatusOK || answer["revision"] != float64(1) || answer["changed"] != true {
		t.Fatalf("PUT /v1/groups as group-sync = %d %v, want 200 at revision 1, changed", status, answer)
	}
	// The other broker logged its listening line once its catch-up had read the store, before the
	// write, so only the write's notification on its listen connection moves its set.
	for name, b := range brokers {
		expectAgeOf(t, name, b, asOf)
	}
}

// expectAgeOf waits for b, which name names, to export the age of the set read at asOf.
func expectAgeOf(t *testing.T, name string, b *brokerProcess, asOf time.Time) {
	t.Helper()
	testwait.Until(t, name+" exporting the age of the set read at "+asOf.Format(time.RFC3339Nano), func() (string, bool) {
		age, low, high := groupSetAge(t, b, asOf)
		// The store keeps as_of to the microsecond, so the broker's age is up to 1µs above this
		// test's, and the millisecond below covers it.
		return fmt.Sprintf("%s = %v, want between %v and %v", groups.AgeMetric, age, low, high),
			age >= low && age <= high+0.001
	})
}

// TestABrokerWhoseFirstReadOfTheSetFailsServesAndFollowsAWrite: a broker whose read of the stored
// set at start fails logs groupSetStartReadFailed at WARN, starts and serves all the same, and
// follows the next write that another process makes by that write's notification. The test moves
// the set's table away before the broker starts, so that read fails, and back once the broker's
// listener has connected; the listener's catch-up reads the head row alone, which stays.
func TestABrokerWhoseFirstReadOfTheSetFailsServesAndFollowsAWrite(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	ctx := testwait.Context(t)
	db := connectToBroker(t, databaseURL)
	if _, err := db.Exec(ctx, `alter table group_member_lists rename to group_member_lists_away`); err != nil {
		t.Fatalf("move the set's table away: %v", err)
	}
	binary, giveUp := brokerGivingUp(t)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: []string{
		giveUp,
		"BROKER_DATABASE_URL=" + databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + emptyMemoryFile(t),
	}})
	warned := broker.AwaitRecord(t, groupSetStartReadFailed, map[string]any{"severity": "WARNING"})
	if reason, _ := warned["error"].(string); !strings.Contains(reason, "group_member_lists") {
		t.Fatalf("the broker's %q line carries error %q, want one naming the missing table group_member_lists", groupSetStartReadFailed, reason)
	}
	requireHealthy(t, broker.Addr)
	broker.AwaitRecord(t, groups.ListeningMessage, map[string]any{"revision": 0})
	if age, _, _ := groupSetAge(t, broker, time.Now()); !math.IsNaN(age) {
		t.Fatalf("with no set read, the broker exports %s %v, want NaN", groups.AgeMetric, age)
	}

	if _, err := db.Exec(ctx, `alter table group_member_lists_away rename to group_member_lists`); err != nil {
		t.Fatalf("move the set's table back: %v", err)
	}
	st, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open the broker's store from this test: %v", err)
	}
	t.Cleanup(st.Close)
	asOf := time.Now().Add(-time.Minute).UTC()
	if _, err := (&groups.Directory{Pool: st.Pool}).Replace(ctx, asOf, map[string][]string{"team@example.com": {"ada@example.com"}}, "group-sync"); err != nil {
		t.Fatalf("write a set from this test's process: %v", err)
	}
	expectAgeOf(t, "the broker whose first read failed", broker, asOf)
}

// removedSettingIgnored is config.Load's WARN line for a removed setting it ignores.
const removedSettingIgnored = "broker: a removed setting is set, and the broker ignores it"

const (
	groupSetTeam            = "team@example.com"
	groupSetStoredMember    = "stored-member@example.com"
	groupSetWorkspaceMember = "workspace-member@example.com"
	groupSetReader          = "group-reader@example-project.iam.gserviceaccount.com"
	groupSetSecret          = "TEAM_TOKEN"
)

// startGroupSetDirectory is the Directory API's stand-in: to the token the fake IAM endpoint mints,
// it lists workspace-member in team@example.com, and nobody else. It counts every call it gets,
// answered or refused.
func startGroupSetDirectory(t *testing.T) (url string, calls *atomic.Int64) {
	t.Helper()
	calls = &atomic.Int64{}
	directory := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+requesterMintedToken || r.URL.Path != "/admin/directory/v1/groups/"+groupSetTeam+"/members" {
			http.Error(w, `{"error":{"code":403,"errors":[{"reason":"forbidden"}]}}`, http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"members": []map[string]string{{"email": groupSetWorkspaceMember, "type": "USER", "role": "MEMBER"}}})
	}))
	t.Cleanup(directory.Close)
	return directory.URL, calls
}

// TestEveryDecisionReadsTheSetGroupSyncWrote: the broker as main wires it decides a group's secret
// by the set PUT /v1/groups keeps, and reads nothing from Google Workspace, even where the removed
// Directory settings are still set. The Directory API's stand-in, which those settings name, lists
// workspace-member in team@example.com, and the set group-sync writes lists stored-member there
// instead. stored-member's session is granted the group's agent-tier secret at once and reads its
// value, a release that checks the group again, and workspace-member's session waits for the
// group's approval. Neither the stand-in nor the IAM mint of its reader account is called.
func TestEveryDecisionReadsTheSetGroupSyncWrote(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	issuer := oidctest.New(t)
	clusterKey := issuer.PublishKey(t, "cluster-key")
	ciphertest.SignIn(issuer, issuer.PublishKey(t, "signin-key"))
	google := startFakeGoogle(t)
	directoryURL, directoryCalls := startGroupSetDirectory(t)
	secrets := &requesterStore{path: filepath.Join(t.TempDir(), "memory-secrets.json"), rows: []memory.Secret{
		requesterRow(groupSetSecret, record.GroupPrefix+groupSetTeam, policy.TierAgent, "team-value", nil),
	}}
	secrets.write(t)
	cli := buildAgentSecrets(t)

	binary, giveUp := brokerGivingUp(t)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: append([]string{
		giveUp,
		"BROKER_DATABASE_URL=" + databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + secrets.path,
		"BROKER_MACHINE_LOGIN_URL=" + testMachineLoginURL,
		"BROKER_K8S_OIDC_ISSUER=" + issuer.URL(),
		"BROKER_K8S_OIDC_AUDIENCE=" + enrolmentAudience,
		"BROKER_SIGNIN_ISSUER=" + issuer.URL(),
		"BROKER_SIGNIN_CLIENT_ID=" + ciphertest.SignInClientID,
		"BROKER_SIGNIN_CLIENT_SECRET_FILE=" + signInClientSecretFile(t),
		"BROKER_SIGNIN_DOMAIN=" + ciphertest.SignInDomain,
		"BROKER_API_ACCOUNTS=" + dispatchCaller + "=" + apiAccount + " group-sync=" + groupSyncAccount,
		"BROKER_DIRECTORY_ACCOUNT=" + groupSetReader,
		"BROKER_DIRECTORY_URL=" + directoryURL,
	}, google.env()...)})
	base := "http://" + broker.Addr
	if refused := recordsWith(broker.Boot, policy.RefusedMessage, nil); len(refused) != 0 {
		t.Fatalf("the broker refused a secret at boot, %v; it must serve %s:\n%s", refused, groupSetSecret, broker.Boot)
	}
	for _, setting := range []string{"BROKER_DIRECTORY_ACCOUNT", "BROKER_DIRECTORY_URL"} {
		if len(recordsWith(broker.Boot, removedSettingIgnored, map[string]any{"setting": setting})) != 1 {
			t.Errorf("the broker's boot log has no %q line for %s, want one:\n%s", removedSettingIgnored, setting, broker.Boot)
		}
	}

	plain := newPlainBroker(broker.Addr)
	body := fmt.Sprintf(`{"as_of": %q, "groups": {%q: [%q]}}`, time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano), groupSetTeam, groupSetStoredMember)
	status, answer := plain.callAs(t, http.MethodPut, "/v1/groups", accountToken(t, issuer, clusterKey, groupSyncAccount), "application/json", body)
	if status != http.StatusOK || answer["revision"] != float64(1) {
		t.Fatalf("PUT /v1/groups as group-sync = %d %v, want 200 at revision 1: the broker must hold a set that lists %s alone", status, answer, groupSetStoredMember)
	}

	dispatchToken := accountToken(t, issuer, clusterKey, apiAccount)
	sessions := map[string]requesterSession{}
	for _, ask := range []struct {
		person, state string
		exit          int
		why           string
	}{
		{groupSetStoredMember, "granted", 0, "the stored set lists them in the group that owns it, and a member's agent-tier secret needs no approval"},
		{groupSetWorkspaceMember, "pending", cliExitPending, "only Workspace lists them, which the broker does not read, so the group approves"},
	} {
		host := strings.TrimSuffix(ask.person, "@example.com") + "-devbox"
		login := machineLoginFor(t, plain, base, ask.person, host, dispatchToken)
		sessions[ask.person] = enrolCLISession(t, cli, base, login, ask.person, host, host+"-1")
		code, stdout, stderr := sessions[ask.person].run(t, cli, base, "request", groupSetSecret, "--reason", "test")
		if state := cliField(t, stdout, "state"); code != ask.exit || state != ask.state {
			t.Errorf("agent-secrets request %s as %s exited %d with state %q, want %d and %s: %s\nstdout: %s\nstderr: %s",
				groupSetSecret, ask.person, code, state, ask.exit, ask.state, ask.why, stdout, stderr)
		}
	}
	code, stdout, stderr := sessions[groupSetStoredMember].run(t, cli, base, groupSetSecret, "--", "sh", "-c", `printf %s "$`+groupSetSecret+`"`)
	if code != 0 || stdout != "team-value" {
		t.Errorf("agent-secrets %s as %s exited %d with stdout %q, want 0 and its value: the release checks the group again, by the stored set\nstderr: %s",
			groupSetSecret, groupSetStoredMember, code, stdout, stderr)
	}
	if calls := directoryCalls.Load(); calls != 0 {
		t.Errorf("the Directory API's stand-in got %d calls, want none: the broker reads no Workspace", calls)
	}
	for _, minted := range google.mintRequests() {
		if strings.Contains(minted.path, groupSetReader) {
			t.Errorf("the broker minted a token for the directory reader %s at %s, want none", groupSetReader, minted.path)
		}
	}
}
