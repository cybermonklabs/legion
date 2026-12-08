package main

import (
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/backends"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

const testPageBoundSetting = "BROKER_AUDIT_TEST_GRANT_LOG_PAGE_BOUND"

var testPageBoundGuards = []string{
	"test-page-bound-ordinary-refused",
	"test-page-bound-cluster-refused",
	"test-page-bound-store-refused",
}

type pageBoundRefusal struct {
	Property string
	brokerRefusalObservation
}

// pageBoundRefusals establishes expected coverage before scheduling any actual-binary rows,
// then joins all parallel descendants before returning their observations.
// Each row changes one guard relative to a tagged memory broker outside Kubernetes at bound 3.
func pageBoundRefusals(t *testing.T, ordinary, tagged string) (wanted map[string]int, observed []pageBoundRefusal) {
	t.Helper()
	wanted = map[string]int{
		testPageBoundGuards[0]: 2,
		testPageBoundGuards[1]: 1,
		testPageBoundGuards[2]: 0,
	}
	for _, backend := range backends.All() {
		if !backend.Development() {
			wanted[testPageBoundGuards[2]]++
		}
	}
	var mu sync.Mutex
	observe := func(property string) func(brokerRefusalObservation) {
		return func(got brokerRefusalObservation) {
			mu.Lock()
			defer mu.Unlock()
			observed = append(observed, pageBoundRefusal{property, got})
		}
	}
	// This nonparallel scope is the join: t.Run waits for every parallel descendant, unlike
	// returning directly after assertBrokerRefusesRows schedules its children.
	t.Run("isolated-page-bound-guards", func(t *testing.T) {
		assertBrokerRefusesRows(t, ordinary, "memory", refusalStoreEnv["memory"], []brokerRefusalRow{
			{"ordinary bound 3", []string{testPageBoundSetting + "=3"}, []string{testPageBoundSetting, "refused by this build"}},
			{"ordinary compiled normal bound", []string{testPageBoundSetting + "=" + strconv.Itoa(api.GrantLogPageBound)}, []string{testPageBoundSetting, "refused by this build"}},
		}, observe(testPageBoundGuards[0]))
		assertBrokerRefusesRows(t, tagged, "memory", refusalStoreEnv["memory"], []brokerRefusalRow{
			{"tagged memory in Kubernetes", []string{testPageBoundSetting + "=3", "KUBERNETES_SERVICE_HOST=192.0.2.1"}, []string{testPageBoundSetting, "KUBERNETES_SERVICE_HOST"}},
		}, observe(testPageBoundGuards[1]))
		brokerRefusesOnEveryStore(t, tagged, "tagged ", func(backend secretstore.Backend) []brokerRefusalRow {
			if backend.Development() {
				return nil
			}
			return []brokerRefusalRow{
				{"tagged " + backend.ID() + " store", []string{testPageBoundSetting + "=3"}, []string{testPageBoundSetting, "BROKER_SECRETS_STORE=" + backend.Name() + " is no development store"}},
			}
		}, observe(testPageBoundGuards[2]))
		if wanted[testPageBoundGuards[2]] == 0 {
			t.Fatal("UNKNOWN: no nondevelopment store was tested")
		}
	})
	return wanted, observed
}

func TestTheAuditTestGrantLogPageBoundRefusesEachGuardBeforeDatabaseAccess(t *testing.T) {
	t.Parallel()
	wanted, got := pageBoundRefusals(t, buildBroker(t), buildBrokerWithTestTimeUnit(t))
	counts := map[string]int{}
	for _, row := range got {
		counts[row.Property]++
		if !row.Refused {
			t.Errorf("guard row did not refuse: %+v", row)
		}
	}
	for _, property := range testPageBoundGuards {
		if counts[property] != wanted[property] {
			t.Errorf("parallel refusal rows for %s: got %d, want %d", property, counts[property], wanted[property])
		}
	}
}

func TestTheAuditTestGrantLogPageBoundParsesInTheActualBinary(t *testing.T) {
	t.Parallel()
	binary := buildBrokerWithTestTimeUnit(t)
	var rows []brokerRefusalRow
	for _, value := range []string{" ", "\t", " 3 ", "three", "1.5", "0", "-1", "4"} {
		rows = append(rows, brokerRefusalRow{strconv.Quote(value), []string{testPageBoundSetting + "=" + value}, []string{testPageBoundSetting, "between 1 and 3"}})
	}
	assertBrokerRefusesRows(t, binary, "memory", refusalStoreEnv["memory"], rows)
}

func TestTheAuditTestGrantLogPageBoundAllowsAbsenceAndLocalTaggedValues(t *testing.T) {
	t.Parallel()
	for _, empty := range []bool{false, true} {
		t.Run("absent setting empty="+strconv.FormatBool(empty), func(t *testing.T) {
			t.Parallel()
			env := refusedBrokerEnv(t, append([]string{
				"BROKER_DATABASE_URL=postgres://nonexistent-host-this-test-must-never-reach/db",
				"BROKER_PUBLIC_URL=https://secrets.internal.example", "BROKER_SECRETS_STORE=memory",
			}, refusalStoreEnv["memory"](t)...))
			env = slices.DeleteFunc(env, func(pair string) bool { return strings.HasPrefix(pair, testPageBoundSetting+"=") })
			if empty {
				env = append(env, testPageBoundSetting+"=")
			}
			ran := runAtStart(t, "ordinary broker without an override", buildBroker(t), env)
			out := ran.stdout + ran.stderr
			if len(recordsWith(out, "database sign-in", nil)) == 0 {
				t.Fatalf("absent override did not reach normal database opening: exit=%d output=%s", ran.exit, out)
			}
		})
	}
	for _, binary := range []struct{ name, path string }{
		{"ordinary", buildBroker(t)}, {"tagged", buildBrokerWithTestTimeUnit(t)},
	} {
		for _, value := range []string{"", "1", "2", "3"} {
			if binary.name == "ordinary" && value != "" {
				continue
			}
			t.Run(binary.name+"/"+strconv.Quote(value), func(t *testing.T) {
				t.Parallel()
				env := []string{"BROKER_DATABASE_URL=" + storetest.URL(t), "BROKER_LISTEN_ADDR=127.0.0.1:0", "BROKER_PUBLIC_URL=http://127.0.0.1:0", "BROKER_SECRETS_STORE=memory"}
				env = append(env, refusalStoreEnv["memory"](t)...)
				env = append(env, testPageBoundSetting+"="+value)
				broker := startBroker(t, brokerOptions{Binary: binary.path, Env: env})
				requireHealthy(t, broker.Addr)
			})
		}
	}
}
