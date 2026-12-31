package main

import (
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/groups"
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
// notification, so the set's freshness can be measured on every process before any decision reads
// it.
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
		testwait.Until(t, name+" exporting the age of the set read a minute ago", func() (string, bool) {
			age, low, high := groupSetAge(t, b, asOf)
			// The store keeps as_of to the microsecond, so the broker's age is up to 1µs above this
			// test's, and the millisecond below covers it.
			return fmt.Sprintf("%s = %v, want between %v and %v", groups.AgeMetric, age, low, high),
				age >= low && age <= high+0.001
		})
	}
}
