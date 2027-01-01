package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/podperson/podpersontest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	podPersonCluster       = "central"
	podPersonElsewhere     = "elsewhere"
	podPersonAccount       = "system:serviceaccount:engineering:agent-session"
	podPersonHumanSecret   = "ADA_HUMAN_TOKEN"
	podPersonEngineering   = "engineering@example.com"
	podPersonResearch      = "research@example.com"
	podPersonTeam          = "team@example.com"
	podPersonGroupReader   = "group-reader@example-project.iam.gserviceaccount.com"
	podPersonClusterReader = "pod-reader@example-project.iam.gserviceaccount.com"
	podPersonAPIAccount    = "system:serviceaccount:dispatch:api"
)

const unreadableDirectory = "unreadable-directory"

func startPodPersonDirectory(t *testing.T) string {
	return servePodPersonDirectory(t, func() string { return "12345" }, false)
}

func servePodPersonDirectory(t *testing.T, ownerID func() string, includeResearchOwner bool) string {
	t.Helper()
	directory := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+requesterMintedToken {
			http.Error(w, `{"error":{"code":401,"errors":[{"reason":"authError"}]}}`, http.StatusUnauthorized)
			return
		}
		id := ownerID()
		if id == unreadableDirectory {
			http.Error(w, `{"error":{"code":503,"errors":[{"reason":"backendError"}]}}`, http.StatusServiceUnavailable)
			return
		}
		members := []map[string]string{}
		switch r.URL.Path {
		case "/admin/directory/v1/groups/" + podPersonEngineering + "/members":
			members = append(members, map[string]string{"email": podPersonTeam, "type": "GROUP"})
			if r.URL.Query().Get("includeDerivedMembership") == "true" {
				if id != "" {
					members = append(members, map[string]string{"email": personPodPerson, "type": "USER", "id": id, "status": "ACTIVE"})
				}
				members = append(members, map[string]string{"email": "bob@example.com", "type": "USER", "id": "67890", "status": "ACTIVE"})
			}
		case "/admin/directory/v1/groups/" + podPersonEngineering + "/members/" + id:
			http.Error(w, `{"error":{"code":404,"errors":[{"reason":"notFound"}]}}`, http.StatusNotFound)
			return
		case "/admin/directory/v1/groups/" + podPersonEngineering + "/members/67890":
			_ = json.NewEncoder(w).Encode(map[string]string{"email": "bob@example.com", "type": "USER", "id": "67890", "status": "ACTIVE"})
			return
		case "/admin/directory/v1/groups/" + podPersonResearch + "/members":
			if includeResearchOwner {
				members = append(members, map[string]string{"email": personPodPerson, "type": "USER", "id": id, "status": "ACTIVE"})
			}
		default:
			http.Error(w, `{"error":{"code":404,"errors":[{"reason":"notFound"}]}}`, http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"members": members})
	}))
	t.Cleanup(directory.Close)
	return directory.URL
}

func TestManagedPersonPodNeedsWorkerProtection(t *testing.T) {
	t.Parallel()
	t.Run("live binding changed", func(t *testing.T) {
		b := startManagedPersonPodBroker(t, nil)
		_ = b.enrol(b.oldToken, b.live.podUID)
		held, status, _ := b.managedLogin(b.oldToken)
		if status != http.StatusOK || held.credentialID == "" {
			t.Fatalf("login against the enforcing binding returned %d; want a held launcher credential", status)
		}
		changed := b.live
		changed.action = "Warn"
		b.state.Store(&changed)
		if by, status, answer := b.managedLogin(b.oldToken); status != http.StatusForbidden ||
			by.credentialID != "" || !strings.Contains(string(answer), "MANAGED_POD_UNPROTECTED") {
			t.Fatalf("login against the Warn binding returned %d %s; want MANAGED_POD_UNPROTECTED", status, answer)
		}
		if _, status, answer := b.enrolUsing(held, b.oldToken, changed.podUID); status != http.StatusForbidden ||
			!strings.Contains(string(answer), "MANAGED_POD_UNPROTECTED") {
			t.Fatalf("held launcher credential against the Warn binding returned %d %s; want MANAGED_POD_UNPROTECTED", status, answer)
		}
	})
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "worker-key")
	google := startFakeGoogle(t)
	cluster := podpersontest.New()
	workerAPI := cluster.Serve(t, requesterMintedToken)
	settings, err := json.Marshal(map[string]podperson.ManagedSettings{podPersonCluster: {
		API: workerAPI, Audience: personPodAudience, Namespaces: []string{"engineering"},
		NamePrefix: "test-", ClassAnnotation: "example.com/class", ClassValue: "personal", OwnerAnnotation: "example.com/owner",
		LauncherAnnotation: "example.com/launcher", OwnerIssuer: managedFixtureIssuer, SessionLabel: "example.com/session",
		Protection: []podperson.ProtectionPin{
			{Policy: podperson.ResourcePin{Name: "launch", UID: "launch-uid", Generation: 2}, Binding: podperson.ResourcePin{Name: "launch-binding", UID: "launch-binding-uid", Generation: 2}},
			{Policy: podperson.ResourcePin{Name: "session", UID: "session-uid", Generation: 2}, Binding: podperson.ResourcePin{Name: "session-binding", UID: "session-binding-uid", Generation: 2}},
			{Policy: podperson.ResourcePin{Name: "streams", UID: "streams-uid", Generation: 2}, Binding: podperson.ResourcePin{Name: "streams-binding", UID: "streams-binding-uid", Generation: 2}},
			{Policy: podperson.ResourcePin{Name: "service-proxy", UID: "service-proxy-uid", Generation: 2}, Binding: podperson.ResourcePin{Name: "service-proxy-binding", UID: "service-proxy-binding-uid", Generation: 2}},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	binary, giveUp := brokerGivingUp(t)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: append([]string{
		giveUp,
		"BROKER_DATABASE_URL=" + storetest.URL(t),
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + emptyMemoryFile(t),
		"BROKER_K8S_OIDC_ISSUER=" + podPersonCluster + "=" + issuer.URL(),
		"BROKER_K8S_OIDC_AUDIENCE=" + personPodAudience,
		"BROKER_PERSON_ROSTER_GROUPS=engineering=" + podPersonEngineering,
		"BROKER_PERSON_POD_ISSUER=" + podPersonCluster,
		"BROKER_PERSON_POD_API=" + workerAPI,
		"BROKER_PERSON_POD_ACCOUNT=" + podPersonClusterReader,
		"BROKER_PERSON_DOMAIN=example.com",
		"BROKER_DIRECTORY_ACCOUNT=" + podPersonGroupReader,
		"BROKER_DIRECTORY_URL=" + startPodPersonDirectory(t),
		"BROKER_MANAGED_PERSON_PODS=" + string(settings),
	}, google.env()...)})

	const name, uid = managedFixturePod, "ada-agent-uid"
	claims := issuer.Claims(podPersonAccount, personPodAudience)
	claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"name": name, "uid": uid}}
	token := issuer.Mint(t, key, claims)
	labels := podpersontest.Owned("ada")
	labels["example.com/session"] = "16f8b7b4-20a0-40e1-a729-41cda63bfd44"
	cluster.AddPod(token, podPersonAccount, "engineering", name, uid, labels, personPodAudience)
	tokenFile := filepath.Join(t.TempDir(), "projected-token")
	writeWhole(t, tokenFile, token)
	session := requesterSession{runtimeID: uid, keyDir: filepath.Join(t.TempDir(), "session-keys")}
	code, stdout, stderr := session.run(t, buildAgentSecrets(t), "http://"+broker.Addr,
		"enroll", "--pod", "--pod-token-file", tokenFile, "--out", session.keyDir)
	if code == 0 || strings.TrimSpace(stdout) != "" || !strings.Contains(stderr, "MANAGED_POD_UNVERIFIED") {
		t.Fatalf("enroll without worker protection exited %d, stdout %q, stderr %q; want MANAGED_POD_UNVERIFIED and no enrollment", code, stdout, stderr)
	}
}

func TestManagedPersonPodNeedsEveryProtectionPin(t *testing.T) {
	t.Parallel()
	t.Run("settings that pin no service proxy policy", func(t *testing.T) {
		issuer := oidctest.New(t)
		google := startFakeGoogle(t)
		worker := podperson.ManagedSettings{
			API: podpersontest.New().Serve(t, requesterMintedToken), Audience: personPodAudience, Namespaces: []string{"engineering"},
			NamePrefix: "test-", ClassAnnotation: "example.com/class", ClassValue: "personal", OwnerAnnotation: "example.com/owner",
			LauncherAnnotation: "example.com/launcher", OwnerIssuer: managedFixtureIssuer, SessionLabel: "example.com/session",
		}
		for _, name := range []string{"launch", "session", "streams"} {
			worker.Protection = append(worker.Protection, podperson.ProtectionPin{
				Policy:  podperson.ResourcePin{Name: name, UID: name + "-uid", Generation: 2},
				Binding: podperson.ResourcePin{Name: name + "-binding", UID: name + "-binding-uid", Generation: 2},
			})
		}
		settings, err := json.Marshal(map[string]podperson.ManagedSettings{podPersonCluster: worker})
		if err != nil {
			t.Fatal(err)
		}
		binary, giveUp := brokerGivingUp(t)
		broker := startBroker(t, brokerOptions{Binary: binary, NoWaitForListening: true, Env: append([]string{
			giveUp,
			"BROKER_DATABASE_URL=" + storetest.URL(t),
			"BROKER_LISTEN_ADDR=127.0.0.1:0",
			"BROKER_PUBLIC_URL=http://127.0.0.1:0",
			"BROKER_SECRETS_STORE=memory",
			"BROKER_MEMORY_SECRETS_FILE=" + emptyMemoryFile(t),
			"BROKER_K8S_OIDC_ISSUER=" + podPersonCluster + "=" + issuer.URL(),
			"BROKER_K8S_OIDC_AUDIENCE=" + personPodAudience,
			"BROKER_PERSON_ROSTER_GROUPS=engineering=" + podPersonEngineering,
			"BROKER_PERSON_POD_ISSUER=" + podPersonCluster,
			"BROKER_PERSON_POD_API=" + worker.API,
			"BROKER_PERSON_POD_ACCOUNT=" + podPersonClusterReader,
			"BROKER_PERSON_DOMAIN=example.com",
			"BROKER_DIRECTORY_ACCOUNT=" + podPersonGroupReader,
			"BROKER_DIRECTORY_URL=" + startPodPersonDirectory(t),
			"BROKER_MANAGED_PERSON_PODS=" + string(settings),
		}, google.env()...)})
		testwait.Until(t, "the broker to refuse its settings or begin serving", func() (string, bool) {
			select {
			case <-broker.Exited:
				return broker.Log(), true
			default:
			}
			return broker.Log(), len(recordsWith(broker.Log(), "broker listening", nil)) != 0
		})
		select {
		case <-broker.Exited:
		default:
			t.Fatal("the broker served with settings that pin no service proxy policy; want it to refuse them at start")
		}
		refusals := recordsWith(broker.Log(), "broker: fatal", nil)
		var refusal string
		if len(refusals) == 1 {
			refusal, _ = refusals[0]["error"].(string)
		}
		if broker.Cmd.ProcessState.Success() || !strings.Contains(refusal, "BROKER_MANAGED_PERSON_PODS") || !strings.Contains(refusal, "protection") {
			t.Fatalf("the broker ended with %d refusals, the last %q; want one refusal of BROKER_MANAGED_PERSON_PODS naming its protection:\n%s", len(refusals), refusal, broker.Log())
		}
	})
	b := startManagedPersonPodBroker(t, []memory.Secret{
		requesterRow(personPodSecret, personPodPerson, policy.TierAgent, personPodSecretValue, nil),
	})
	pod := b.enrol(b.oldToken, b.live.podUID)
	grant := b.askWithPodProof(pod, personPodSecret, b.oldToken)
	if grant.State != "granted" || grant.GrantID == nil {
		t.Fatal("the verified owner's Pod did not get an immediate grant")
	}
	renewPath := "/v1/enrollments/" + pod.enrollmentID + "/renew"
	for _, row := range []struct {
		name   string
		change func(*managedFixture)
	}{
		{"service proxy policy missing", func(next *managedFixture) { next.absent = "service-proxy" }},
		{"service proxy binding missing", func(next *managedFixture) { next.absent = "service-proxy-binding" }},
		{"service proxy binding reduced to warn", func(next *managedFixture) { next.warns = "service-proxy-binding" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			next := b.live
			row.change(&next)
			b.state.Store(&next)
			defer b.state.Store(&b.live)
			if status, body := b.release(pod.key, pod.enrollmentID, *grant.GrantID, b.oldToken); status != http.StatusForbidden || strings.Contains(string(body), personPodSecretValue) {
				t.Errorf("credential delivery with the %s returned %d; want 403 with no value", row.name, status)
			}
			if status, _ := b.signed(pod, renewPath, map[string]string{"pod_token": b.oldToken}); status != http.StatusForbidden {
				t.Errorf("renewal with the %s returned %d; want 403", row.name, status)
			}
		})
	}
	if status, body := b.release(pod.key, pod.enrollmentID, *grant.GrantID, b.oldToken); status != http.StatusOK || !strings.Contains(string(body), personPodSecretValue) {
		t.Fatalf("credential delivery once the worker enforces its protection again returned %d; want its value", status)
	}
	if status, body := b.signed(pod, renewPath, map[string]string{"pod_token": b.oldToken}); status != http.StatusOK {
		t.Fatalf("renewal once the worker enforces its protection again returned %d %s; want 200", status, body)
	}
}

// TestManagedPersonPodSettingsNeedPostgreSQL17: with BROKER_MANAGED_PERSON_PODS set, the broker
// must refuse to start on a PostgreSQL 16 database, naming the setting and the server_version_num
// the database reports, and must serve on the PostgreSQL 18 test database. With that setting
// empty, it must serve on the PostgreSQL 16 database too.
func TestManagedPersonPodSettingsNeedPostgreSQL17(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		database func(t *testing.T) string
		below17  bool
		managed  bool
	}{
		{"PostgreSQL 16 with managed settings", startPostgres16, true, true},
		{"PostgreSQL 16 without managed settings", startPostgres16, true, false},
		{"PostgreSQL 18 with managed settings", func(t *testing.T) string { return storetest.URL(t) }, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			databaseURL := row.database(t)
			var version int
			if err := connectToBroker(t, databaseURL).QueryRow(t.Context(), `select current_setting('server_version_num')::int`).Scan(&version); err != nil {
				t.Fatalf("read the server_version_num of the %s database: %v", row.name, err)
			}
			if (version < 170000) != row.below17 {
				t.Fatalf("the %s database reports server_version_num %d; want it below 170000 exactly when the row names PostgreSQL 16", row.name, version)
			}
			refused := row.below17 && row.managed
			issuer := oidctest.New(t)
			issuer.PublishKey(t, "worker-key")
			google := startFakeGoogle(t)
			workerAPI := podpersontest.New().Serve(t, requesterMintedToken)
			worker := podperson.ManagedSettings{
				API: workerAPI, Audience: personPodAudience, Namespaces: []string{"engineering"},
				NamePrefix: "test-", ClassAnnotation: "example.com/class", ClassValue: "personal", OwnerAnnotation: "example.com/owner",
				LauncherAnnotation: "example.com/launcher", OwnerIssuer: managedFixtureIssuer, SessionLabel: "example.com/session",
			}
			for _, name := range []string{"launch", "session", "streams", "service-proxy"} {
				worker.Protection = append(worker.Protection, podperson.ProtectionPin{
					Policy:  podperson.ResourcePin{Name: name, UID: name + "-uid", Generation: 2},
					Binding: podperson.ResourcePin{Name: name + "-binding", UID: name + "-binding-uid", Generation: 2},
				})
			}
			settings, err := json.Marshal(map[string]podperson.ManagedSettings{podPersonCluster: worker})
			if err != nil {
				t.Fatal(err)
			}
			binary, giveUp := brokerGivingUp(t)
			env := []string{
				giveUp,
				"BROKER_DATABASE_URL=" + databaseURL,
				"BROKER_LISTEN_ADDR=127.0.0.1:0",
				"BROKER_PUBLIC_URL=http://127.0.0.1:0",
				"BROKER_SECRETS_STORE=memory",
				"BROKER_MEMORY_SECRETS_FILE=" + emptyMemoryFile(t),
				"BROKER_K8S_OIDC_ISSUER=" + podPersonCluster + "=" + issuer.URL(),
				"BROKER_K8S_OIDC_AUDIENCE=" + personPodAudience,
				"BROKER_PERSON_ROSTER_GROUPS=engineering=" + podPersonEngineering,
				"BROKER_PERSON_POD_ISSUER=" + podPersonCluster,
				"BROKER_PERSON_POD_API=" + workerAPI,
				"BROKER_PERSON_POD_ACCOUNT=" + podPersonClusterReader,
				"BROKER_PERSON_DOMAIN=example.com",
				"BROKER_DIRECTORY_ACCOUNT=" + podPersonGroupReader,
				"BROKER_DIRECTORY_URL=" + startPodPersonDirectory(t),
			}
			if row.managed {
				env = append(env, "BROKER_MANAGED_PERSON_PODS="+string(settings))
			} else {
				env = append(env, "BROKER_MANAGED_PERSON_PODS=")
			}
			broker := startBroker(t, brokerOptions{Binary: binary, NoWaitForListening: true, Env: append(env, google.env()...)})
			testwait.Until(t, "the broker to refuse its settings or begin serving", func() (string, bool) {
				select {
				case <-broker.Exited:
					return broker.Log(), true
				default:
				}
				return broker.Log(), len(recordsWith(broker.Log(), "broker listening", nil)) != 0
			})
			refusals := recordsWith(broker.Log(), "broker: fatal", nil)
			var refusal string
			if len(refusals) == 1 {
				refusal, _ = refusals[0]["error"].(string)
			}
			select {
			case <-broker.Exited:
				if !refused {
					t.Fatalf("the broker ended on a database that reports server_version_num %d, with %d refusals, the last %q; want it to serve:\n%s", version, len(refusals), refusal, broker.Log())
				}
				if broker.Cmd.ProcessState.Success() || !strings.Contains(refusal, "BROKER_MANAGED_PERSON_PODS") || !strings.Contains(refusal, "server_version_num "+strconv.Itoa(version)) {
					t.Fatalf("the broker ended with %d refusals, the last %q; want one refusal of BROKER_MANAGED_PERSON_PODS naming server_version_num %d:\n%s", len(refusals), refusal, version, broker.Log())
				}
			default:
				if refused {
					t.Fatalf("the broker served on a database that reports server_version_num %d, with BROKER_MANAGED_PERSON_PODS set; want it to refuse at start, naming the setting and that version:\n%s", version, broker.Log())
				}
			}
		})
	}
}

// startPostgres16 starts, on a new data directory, the PostgreSQL 16 of //bazel/postgres that
// LEGION_TEST_POSTGRES16 names in the test's runfiles, and answers the URL of its postgres
// database once it accepts a connection.
func startPostgres16(t *testing.T) string {
	t.Helper()
	const env = "LEGION_TEST_POSTGRES16"
	rel, root := os.Getenv(env), cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR"))
	if rel == "" || root == "" {
		if os.Getenv("TEST_SRCDIR") != "" || os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatalf("%s=%q and the runfiles root %q name no PostgreSQL 16; the cipherd_test target gives its runfiles one", env, rel, root)
		}
		t.Skipf("%s names no PostgreSQL 16; the cipherd_test target gives its runfiles one", env)
	}
	postgres := filepath.Join(root, filepath.FromSlash(rel))
	data := filepath.Join(t.TempDir(), "data")
	initdb := exec.Command(filepath.Join(filepath.Dir(postgres), "initdb"), "--pgdata="+data, "--username=postgres", "--auth=trust",
		"--encoding=UTF8", "--no-locale", "--no-sync", "--no-instructions")
	initdb.Env = append(os.Environ(), "TZ=UTC")
	if out, err := initdb.CombinedOutput(); err != nil {
		t.Fatalf("initdb of PostgreSQL 16: %v\n%s", err, out)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	server := cmdtest.Start(t, "PostgreSQL 16", exec.Command(postgres, "-D", data, "-p", port,
		"-c", "listen_addresses=127.0.0.1", "-c", "unix_socket_directories=", "-c", "fsync=off", "-c", "dynamic_shared_memory_type=mmap"))
	t.Cleanup(func() {
		_ = server.Cmd.Process.Signal(os.Interrupt)
		testwait.ReceiveInCleanup(t, "PostgreSQL 16 to stop", server.Exited)
	})
	databaseURL := "postgres://postgres@127.0.0.1:" + port + "/postgres?sslmode=disable"
	testwait.Until(t, "PostgreSQL 16 to accept a connection or exit", func() (string, bool) {
		select {
		case <-server.Exited:
			return server.Output.String(), true
		default:
		}
		conn, err := pgx.Connect(t.Context(), databaseURL)
		if err != nil {
			return err.Error(), false
		}
		_ = conn.Close(t.Context())
		return "", true
	})
	select {
	case <-server.Exited:
		t.Fatalf("PostgreSQL 16 exited before it accepted a connection:\n%s", server.Output.String())
	default:
	}
	return databaseURL
}

// TestManagedPersonPodRenewalRechecksTheGuardAfterTheEnrollmentRowWait: a managed Pod's renewal
// waits behind a writer that changes nothing, while the worker's service-proxy binding stops
// enforcing or is deleted. The writer holds the enrollment's row, or holds the enrollments table in
// share mode, which lets the renewal lock the row and stops its lease write. Once the writer rolls
// back, the renewal must decide on the guard as it stands after the wait, and refuse with 403,
// leaving the lease as it was. A renewal that waits while the worker still enforces extends the
// lease.
func TestManagedPersonPodRenewalRechecksTheGuardAfterTheEnrollmentRowWait(t *testing.T) {
	t.Parallel()
	b := startManagedPersonPodBroker(t, nil)
	pod := b.enrol(b.oldToken, b.live.podUID)
	renewPath := "/v1/enrollments/" + pod.enrollmentID + "/renew"
	body, err := json.Marshal(map[string]string{"pod_token": b.oldToken})
	if err != nil {
		t.Fatal(err)
	}
	db := connectToBroker(t, b.databaseURL)
	monitor := connectToBroker(t, b.databaseURL)
	type renewed struct {
		status int
		body   []byte
		err    error
	}
	for _, hold := range []struct {
		name, statement, blocked string
		args                     []any
	}{
		{"enrollment row writer", `select 1 from enrollments where id=$1 for update`, "from enrollments", []any{pod.enrollmentID}},
		{"enrollments table share lock", `lock table enrollments in share mode`, "update enrollments set lease_expires_at=$2", nil},
	} {
		t.Run(hold.name, func(t *testing.T) {
			for _, row := range []struct {
				name    string
				change  func(*managedFixture)
				refused bool
			}{
				{"service proxy binding reduced to warn", func(next *managedFixture) { next.warns = "service-proxy-binding" }, true},
				{"service proxy binding deleted", func(next *managedFixture) { next.absent = "service-proxy-binding" }, true},
				{"worker still enforcing", func(*managedFixture) {}, false},
			} {
				t.Run(row.name, func(t *testing.T) {
					var before time.Time
					if err := monitor.QueryRow(t.Context(), `select lease_expires_at from enrollments where id=$1`, pod.enrollmentID).Scan(&before); err != nil {
						t.Fatalf("read the enrollment's lease: %v", err)
					}
					writer, err := db.Begin(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = writer.Rollback(context.Background()) })
					if _, err := writer.Exec(t.Context(), hold.statement, hold.args...); err != nil {
						t.Fatalf("take the lock of the %s: %v", hold.name, err)
					}
					proofHeader, err := proof.Sign(pod.key, pod.enrollmentID, http.MethodPost, b.base+renewPath, time.Now())
					if err != nil {
						t.Fatal(err)
					}
					done := make(chan renewed, 1)
					go func() {
						request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, b.base+renewPath, bytes.NewReader(body))
						if err != nil {
							done <- renewed{err: err}
							return
						}
						request.Header.Set("Content-Type", "application/json")
						request.Header.Set("Proof", proofHeader)
						answer, err := brokerHTTP.Do(request)
						if err != nil {
							done <- renewed{err: err}
							return
						}
						defer answer.Body.Close()
						payload, err := io.ReadAll(answer.Body)
						done <- renewed{answer.StatusCode, payload, err}
					}()
					pid := int32(writer.Conn().PgConn().PID())
					var early renewed
					waiting := testwait.Until(t, "the renewal to wait behind the writer, or to answer", func() ([]string, bool) {
						select {
						case early = <-done:
							return nil, true
						default:
						}
						var queries []string
						if err := monitor.QueryRow(t.Context(), `select coalesce(array_agg(query), '{}') from pg_stat_activity where $1 = any(pg_blocking_pids(pid))`, pid).Scan(&queries); err != nil {
							t.Fatalf("read the backends waiting behind the writer: %v", err)
						}
						return queries, slices.ContainsFunc(queries, func(query string) bool { return strings.Contains(query, hold.blocked) })
					})
					if waiting == nil {
						t.Fatalf("the renewal answered %d %s, error %v while the %s held its lock; want it to wait behind that writer", early.status, early.body, early.err, hold.name)
					}
					next := b.live
					row.change(&next)
					b.state.Store(&next)
					defer b.state.Store(&b.live)
					if err := writer.Rollback(t.Context()); err != nil {
						t.Fatalf("roll the writer back: %v", err)
					}
					got := testwait.Receive(t, "the renewal that waited behind the writer", done)
					var after time.Time
					if err := monitor.QueryRow(t.Context(), `select lease_expires_at from enrollments where id=$1`, pod.enrollmentID).Scan(&after); err != nil {
						t.Fatalf("read the enrollment's lease: %v", err)
					}
					if row.refused && (got.err != nil || got.status != http.StatusForbidden || !after.Equal(before)) {
						t.Fatalf("behind the %s, the renewal with the %s during its wait answered %d %s, error %v, and moved the lease from %s to %s; want 403 and the lease unchanged",
							hold.name, row.name, got.status, got.body, got.err, before, after)
					}
					if !row.refused && (got.err != nil || got.status != http.StatusOK || !after.After(before)) {
						t.Fatalf("behind the %s, the renewal that waited while the worker still enforced answered %d %s, error %v, and moved the lease from %s to %s; want 200 and a later lease",
							hold.name, got.status, got.body, got.err, before, after)
					}
				})
			}
		})
	}
}

// TestManagedPersonPodRenewalLetsGoOfTheRowWhenItsCheckStalls: a managed Pod's renewal stalls,
// after its lease write and before COMMIT, in a refresh of the broker's token for the worker,
// which ignores the renewal's context. A transaction that takes the enrollment's row for share,
// as a request's creation does, must have the row within 10s of the stall while the renewal is
// still stalled, so the database, not the renewal, let go of the row. The renewal must then
// answer an error, leaving the lease and the token ratchet as they were. Once the refresh no
// longer stalls, the Pod renews again.
func TestManagedPersonPodRenewalLetsGoOfTheRowWhenItsCheckStalls(t *testing.T) {
	t.Parallel()
	b := startManagedPersonPodBroker(t, nil)
	var armed atomic.Bool
	var stalledAt time.Time
	stalled, released := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	t.Cleanup(release)
	b.google.mu.Lock()
	b.google.expiry = func(path string) time.Time {
		if !strings.Contains(path, podPersonClusterReader) {
			return time.Now().Add(time.Hour)
		}
		if armed.CompareAndSwap(true, false) {
			stalledAt = time.Now()
			close(stalled)
			<-released
		}
		return time.Now()
	}
	b.google.mu.Unlock()
	pod := b.enrol(b.oldToken, b.live.podUID)
	renewPath := "/v1/enrollments/" + pod.enrollmentID + "/renew"
	body, err := json.Marshal(map[string]string{"pod_token": b.oldToken})
	if err != nil {
		t.Fatal(err)
	}
	db := connectToBroker(t, b.databaseURL)
	monitor := connectToBroker(t, b.databaseURL)
	var timeouts []string
	if err := monitor.QueryRow(t.Context(), `select array[current_setting('transaction_timeout'), current_setting('idle_in_transaction_session_timeout'), current_setting('statement_timeout')]`).Scan(&timeouts); err != nil {
		t.Fatalf("read the timeouts the broker's database gives a session: %v", err)
	}
	if !slices.Equal(timeouts, []string{"0", "0", "0"}) {
		t.Fatalf("the broker's database gives a session the transaction, idle-in-transaction and statement timeouts %q; want none, so that only the renewal's own limit can end its session", timeouts)
	}
	type held struct {
		lease   time.Time
		ratchet *time.Time
	}
	read := func() held {
		var row held
		if err := monitor.QueryRow(t.Context(), `select lease_expires_at, pod_token_renewed_at from enrollments where id=$1`, pod.enrollmentID).Scan(&row.lease, &row.ratchet); err != nil {
			t.Fatalf("read the enrollment's lease and token ratchet: %v", err)
		}
		return row
	}
	before := read()
	proofHeader, err := proof.Sign(pod.key, pod.enrollmentID, http.MethodPost, b.base+renewPath, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	type renewed struct {
		status int
		body   []byte
		err    error
	}
	armed.Store(true)
	done := make(chan renewed, 1)
	go func() {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, b.base+renewPath, bytes.NewReader(body))
		if err != nil {
			done <- renewed{err: err}
			return
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Proof", proofHeader)
		answer, err := brokerHTTP.Do(request)
		if err != nil {
			done <- renewed{err: err}
			return
		}
		defer answer.Body.Close()
		payload, err := io.ReadAll(answer.Body)
		done <- renewed{answer.StatusCode, payload, err}
	}()
	var early renewed
	if !testwait.Until(t, "the renewal to stall in a refresh of the broker's token for the worker, or to answer", func() (bool, bool) {
		select {
		case <-stalled:
			return true, true
		case early = <-done:
			return false, true
		default:
			return false, false
		}
	}) {
		t.Fatalf("the renewal answered %d %s, error %v before it refreshed the broker's token for the worker; want it to stall in that refresh", early.status, early.body, early.err)
	}
	waiter, err := db.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = waiter.Rollback(context.Background()) })
	if _, err := waiter.Exec(t.Context(), `select set_config('lock_timeout', '0', true), set_config('statement_timeout', '0', true)`); err != nil {
		t.Fatalf("lift the waiter's own timeouts: %v", err)
	}
	type took struct {
		at  time.Time
		err error
	}
	waited := make(chan took, 1)
	go func() {
		_, err := waiter.Exec(t.Context(), `select 1 from enrollments where id=$1 for share`, pod.enrollmentID)
		waited <- took{time.Now(), err}
	}()
	taken, proceeded := testwait.Within(waited, time.Until(stalledAt.Add(10*time.Second)))
	if !proceeded {
		taken.at = time.Now()
	}
	if waitedFor := taken.at.Sub(stalledAt); !proceeded || waitedFor > 10*time.Second {
		t.Fatalf("a transaction that takes the enrollment's row for share waited %s after the renewal stalled in a refresh of the broker's token for the worker, and had the row: %t; want it to have the row within 10s of the stall, the renewal's limit on holding the row plus a margin",
			waitedFor.Round(time.Millisecond), proceeded)
	}
	if taken.err != nil {
		t.Fatalf("take the enrollment's row for share: %v", taken.err)
	}
	select {
	case early = <-done:
		t.Fatalf("the renewal answered %d %s, error %v before the waiter had the row; want it still stalled in the refresh, so that the database let go of the row", early.status, early.body, early.err)
	default:
	}
	if err := waiter.Rollback(t.Context()); err != nil {
		t.Fatalf("roll the waiter back: %v", err)
	}
	release()
	got := testwait.Receive(t, "the renewal that stalled", done)
	after := read()
	ratchetKept := (after.ratchet == nil) == (before.ratchet == nil) && (after.ratchet == nil || after.ratchet.Equal(*before.ratchet))
	if got.err != nil || got.status == http.StatusOK || !after.lease.Equal(before.lease) || !ratchetKept {
		t.Fatalf("the renewal that stalled answered %d %s, error %v, and moved the lease from %s to %s and the token ratchet from %v to %v; want an error answer and both unchanged",
			got.status, got.body, got.err, before.lease, after.lease, before.ratchet, after.ratchet)
	}
	if status, answer := b.signed(pod, renewPath, map[string]string{"pod_token": b.oldToken}); status != http.StatusOK || !read().lease.After(before.lease) {
		t.Fatalf("the renewal once the refresh no longer stalls answered %d %s; want 200 and a later lease", status, answer)
	}
}

func TestManagedPersonPodOrdinaryNamespaceEnrollment(t *testing.T) {
	t.Parallel()
	t.Run("person", func(t *testing.T) { ordinaryNamespaceEnrollment(t, "", false) })
	t.Run("named service", func(t *testing.T) { ordinaryNamespaceEnrollment(t, "fixture-launcher", false) })
	t.Run("legacy window", func(t *testing.T) { ordinaryNamespaceEnrollment(t, "", true) })
}

func ordinaryNamespaceEnrollment(t *testing.T, service string, timed bool) {
	t.Helper()
	const ordinaryAudience = "fixture-ordinary-pod"
	central, secondary := oidctest.New(t), oidctest.New(t)
	issuers := podPersonCluster + "=" + central.URL() + "," + podPersonElsewhere + "=" + secondary.URL()
	worker := podpersontest.New()
	type caller struct{ issuer, name, uid, token, legacy, exchange string }
	var callers []caller
	var research caller
	cutover := time.Now().UTC().Truncate(time.Second).Add(-7*24*time.Hour + 10*time.Minute)
	audience := personPodAudience
	if service != "" {
		audience = ordinaryAudience
	}
	for _, cluster := range []struct {
		issuer, suffix string
		oidc           *oidctest.Issuer
		born           time.Time
	}{
		{podPersonCluster, "central-old", central, cutover.Add(-time.Hour)},
		{podPersonCluster, "central-existing", central, cutover.Add(-time.Hour)},
		{podPersonCluster, "central-new", central, cutover},
		{podPersonCluster, "central-held", central, cutover.Add(-time.Hour)},
		{podPersonCluster, "central-after", central, cutover.Add(time.Second)},
		{podPersonElsewhere, "elsewhere-old", secondary, cutover.Add(-time.Hour)},
	} {
		if !timed && (cluster.suffix == "central-existing" || cluster.suffix == "central-new" || cluster.suffix == "central-after" || cluster.suffix == "central-held") {
			continue
		}
		key := cluster.oidc.PublishKey(t, cluster.suffix)
		name := "ordinary-agent-" + cluster.suffix
		uid := name + "-uid"
		legacy := mintNamedPodToken(t, cluster.oidc, key, podPersonAccount, personPodAudience, uid, name)
		token := legacy
		if audience != personPodAudience {
			token = mintNamedPodToken(t, cluster.oidc, key, podPersonAccount, audience, uid, name)
		}
		recorded := mintNamedPodToken(t, cluster.oidc, key, podPersonAccount, exchangeAudience, uid, name)
		labels := podpersontest.Owned("ada")
		labels["example.com/session"] = "16f8b7b4-20a0-40e1-a729-41cda63bfd44"
		worker.AddPod(legacy, podPersonAccount, "engineering", name, uid, labels, personPodAudience)
		worker.AddPod(token, podPersonAccount, "engineering", name, uid, labels, audience)
		worker.AddPod(recorded, podPersonAccount, "engineering", name, uid, labels, exchangeAudience)
		worker.ControlledBy("engineering", name, name, "sandbox-"+uid, cluster.born)
		callers = append(callers, caller{cluster.issuer, name, uid, token, legacy, recorded})
	}
	if timed {
		const namespace = "research"
		const account = "system:serviceaccount:research:agent-session"
		const name = "ordinary-agent-central-research-old"
		const uid = name + "-uid"
		key := central.PublishKey(t, name)
		legacy := mintNamedPodToken(t, central, key, account, personPodAudience, uid, name)
		recorded := mintNamedPodToken(t, central, key, account, exchangeAudience, uid, name)
		labels := podpersontest.Owned("ada")
		labels["example.com/session"] = "16f8b7b4-20a0-40e1-a729-41cda63bfd45"
		worker.AddPod(legacy, account, namespace, name, uid, labels, personPodAudience)
		worker.AddPod(recorded, account, namespace, name, uid, labels, exchangeAudience)
		worker.ControlledBy(namespace, name, name, "sandbox-"+uid, cutover.Add(-time.Hour))
		research = caller{podPersonCluster, name, uid, legacy, legacy, recorded}
		callers = append(callers, research)
	}
	settings := podperson.ManagedSettings{
		API: worker.Serve(t, requesterMintedToken), Audience: personPodAudience, Namespaces: []string{"engineering"},
		NamePrefix: "test-", ClassAnnotation: "example.com/class", ClassValue: "personal", OwnerAnnotation: "example.com/owner",
		LauncherAnnotation: "example.com/launcher", OwnerIssuer: managedFixtureIssuer, SessionLabel: "example.com/session",
	}
	if timed {
		settings.LegacyOwnerLabelCutover = &cutover
	}
	for _, name := range []string{"launch", "session", "streams", "service-proxy"} {
		settings.Protection = append(settings.Protection, podperson.ProtectionPin{
			Policy:  podperson.ResourcePin{Name: name, UID: name + "-uid", Generation: 2},
			Binding: podperson.ResourcePin{Name: name + "-binding", UID: name + "-binding-uid", Generation: 2},
		})
	}
	centralSettings := settings
	rosters := "engineering=" + podPersonEngineering
	if timed {
		centralSettings.Namespaces = []string{"engineering", "research"}
		rosters += " research=" + podPersonResearch
	}
	managed, err := json.Marshal(map[string]podperson.ManagedSettings{podPersonCluster: centralSettings, podPersonElsewhere: settings})
	if err != nil {
		t.Fatal(err)
	}
	secrets := &requesterStore{path: filepath.Join(t.TempDir(), "memory-secrets.json"), rows: []memory.Secret{
		requesterRow(personPodSecret, personPodPerson, policy.TierAgent, personPodSecretValue, nil),
	}}
	secrets.write(t)
	google := startFakeGoogle(t)
	databaseURL := storetest.URL(t)
	binary, giveUp := brokerGivingUp(t)
	env := []string{
		giveUp,
		"BROKER_DATABASE_URL=" + databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + secrets.path,
		"BROKER_K8S_OIDC_ISSUER=" + issuers,
		"BROKER_K8S_OIDC_AUDIENCE=" + personPodAudience + " " + ordinaryAudience,
		"BROKER_EXCHANGE_K8S_AUDIENCE=" + exchangeAudience,
		"BROKER_EXCHANGE_K8S_ISSUER=" + podPersonCluster + "," + podPersonElsewhere,
		"BROKER_PERSON_ROSTER_GROUPS=" + rosters,
		"BROKER_PERSON_POD_ISSUER=" + podPersonCluster,
		"BROKER_PERSON_POD_API=" + podpersontest.New().Serve(t, requesterMintedToken),
		"BROKER_PERSON_POD_ACCOUNT=" + podPersonClusterReader,
		"BROKER_PERSON_DOMAIN=example.com",
		"BROKER_DIRECTORY_ACCOUNT=" + podPersonGroupReader,
		"BROKER_DIRECTORY_URL=" + servePodPersonDirectory(t, func() string { return "12345" }, timed),
		"BROKER_MANAGED_PERSON_PODS=" + string(managed),
	}
	if service != "" {
		env = append(env, "BROKER_SERVICE_LOGINS="+service+"="+podPersonAccount+"="+podPersonCluster+","+podPersonElsewhere)
	}
	clockFile := filepath.Join(t.TempDir(), "proxy-clock-offset")
	if timed {
		writeWhole(t, clockFile, "0s\n")
		env = append(env, "BROKER_PROXY_TEST_CLOCK_OFFSET_FILE="+clockFile)
		env = append(env, "BROKER_API_ACCOUNTS=dispatch="+podPersonAPIAccount+"="+podPersonCluster)
	}
	brokerEnv := append(env, google.env()...)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: brokerEnv})
	broker.AwaitRecord(t, "group members read", map[string]any{"group": podPersonEngineering, "result": "ok"})
	rejectionBroker := broker
	if timed {
		// A separate broker handles the grace-window refusals so the original
		// address bucket has room for the fresh logins at the hard end.
		rejectionBroker = startBroker(t, brokerOptions{Binary: binary, Env: brokerEnv})
		rejectionBroker.AwaitRecord(t, "group members read", map[string]any{"group": podPersonEngineering, "result": "ok"})
		for _, server := range []*brokerProcess{broker, rejectionBroker} {
			server.AwaitRecord(t, "group members read", map[string]any{"group": podPersonResearch, "result": "ok"})
		}
	}

	base, cli := "http://"+broker.Addr, buildAgentSecrets(t)
	if timed {
		t.Run("Research roster outside managed namespaces", func(t *testing.T) {
			// Keep the Research roster and its old reader live while managing only Engineering.
			managed, err := json.Marshal(map[string]podperson.ManagedSettings{podPersonCluster: settings, podPersonElsewhere: settings})
			if err != nil {
				t.Fatal(err)
			}
			partialEnv := slices.DeleteFunc(slices.Clone(brokerEnv), func(entry string) bool {
				return strings.HasPrefix(entry, "BROKER_PERSON_POD_API=") || strings.HasPrefix(entry, "BROKER_MANAGED_PERSON_PODS=")
			})
			partialEnv = append(partialEnv, "BROKER_PERSON_POD_API="+settings.API, "BROKER_MANAGED_PERSON_PODS="+string(managed))
			partial := startBroker(t, brokerOptions{Binary: binary, Env: partialEnv})
			partial.AwaitRecord(t, "group members read", map[string]any{"group": podPersonResearch, "result": "ok"})
			partialURL := "http://" + partial.Addr
			tokenFile := filepath.Join(t.TempDir(), "projected-token")
			writeWhole(t, tokenFile, research.token)
			session := requesterSession{name: research.name, runtimeID: research.uid, keyDir: filepath.Join(t.TempDir(), "keys")}
			code, stdout, stderr := session.run(t, cli, partialURL, "enroll", "--pod", "--pod-token-file", tokenFile, "--out", session.keyDir)
			if code == 0 || strings.TrimSpace(stdout) != "" || !strings.Contains(stderr, "ACCOUNT_NOT_LISTED") {
				t.Errorf("an old Research Pod outside the managed namespaces enrolled with exit %d; want ACCOUNT_NOT_LISTED", code)
			}
			client := newLiveBroker(partial.Addr, proofKey(t))
			status, result := client.exchange(t, exchangeForm(research.exchange, "legacy-owner-session"))
			if status == http.StatusOK || result["access_token"] != nil {
				t.Errorf("an old Research Pod outside the managed namespaces exchanged with HTTP %d; want a refusal", status)
			}
		})
	}
	keyRoot := t.TempDir()
	type heldFixture struct {
		session requesterSession
		token   string
	}
	var heldSessions []heldFixture
	var heldLauncher launcher
	var heldLauncherPod caller
	renewLegacy := func(t *testing.T, held heldFixture) (int, []byte) {
		t.Helper()
		path := "/v1/enrollments/" + held.session.enrollmentID + "/renew"
		code, proof, stderr := held.session.run(t, cli, base, "sign", "--method", http.MethodPost, "--url", base+path)
		if code != 0 {
			t.Fatalf("signing a held renewal exited %d with stderr %q", code, stderr)
		}
		b := podBroker{t: t, base: base}
		return b.post(path, map[string]string{"Proof": strings.TrimSpace(proof)}, map[string]string{"pod_token": held.token})
	}
	var apiToken string
	if timed {
		key := central.PublishKey(t, "expiry-inspection")
		apiToken = mintPodToken(t, central, key, podPersonAPIAccount, personPodAudience, "")
	}
	for _, caller := range callers {
		t.Run(caller.name, func(t *testing.T) {
			if caller.name == "ordinary-agent-central-held" {
				b := managedPersonPodBroker{podBroker: podBroker{t: t, base: base}}
				var status int
				var answer []byte
				heldLauncher, status, answer = b.managedLogin(caller.legacy)
				if status != http.StatusOK || heldLauncher.credentialID == "" {
					t.Fatalf("the pre-cutoff Pod's legacy launcher login returned %d %s, want a held credential", status, answer)
				}
				held, status, answer := b.enrolUsing(heldLauncher, caller.legacy, caller.uid)
				if status != http.StatusCreated || held.enrollmentID == "" {
					t.Fatalf("the held launcher before the hard end returned %d %s, want an enrollment", status, answer)
				}
				heldLauncherPod = caller
				return
			}
			tokenFile := filepath.Join(t.TempDir(), "projected-token")
			writeWhole(t, tokenFile, caller.token)
			session := requesterSession{name: caller.name, runtimeID: caller.uid, keyDir: filepath.Join(keyRoot, caller.name)}
			args := []string{"enroll", "--pod", "--pod-token-file", tokenFile, "--out", session.keyDir}
			if service != "" {
				args = append(args, "--service", service)
			}
			oldCentralPod := timed && (caller.name == "ordinary-agent-central-old" || caller.name == "ordinary-agent-central-existing")
			callerBroker := broker
			if timed && !oldCentralPod {
				callerBroker = rejectionBroker
			}
			code, stdout, stderr := session.run(t, cli, "http://"+callerBroker.Addr, args...)
			db := connectToBroker(t, databaseURL)
			if oldCentralPod {
				session.enrollmentID = strings.TrimSpace(stdout)
				if code != 0 || session.enrollmentID == "" {
					t.Fatalf("a Pod born before cutover exited %d with stderr %q; want an enrollment", code, stderr)
				}
				var born time.Time
				if err := db.QueryRow(t.Context(), `select legacy_pod_created_at from enrollments where id=$1`,
					session.enrollmentID).Scan(&born); err != nil || !born.Equal(cutover.Add(-time.Hour)) {
					t.Fatalf("read the broker-verified creation time: %v, %v", born, err)
				}
				if caller.name == "ordinary-agent-central-existing" {
					if _, err := db.Exec(t.Context(), `update enrollments set legacy_pod_created_at=null, created_at=$2
						where id=$1`, session.enrollmentID, cutover.Add(-time.Minute)); err != nil {
						t.Fatal(err)
					}
				} else {
					client := newLiveBroker(broker.Addr, proofKey(t))
					status, outcome := client.exchange(t, exchangeForm(caller.exchange, "legacy-owner-session"))
					token, _ := outcome["access_token"].(string)
					if status != http.StatusOK || token == "" {
						t.Fatalf("a pre-cutover Pod's recorded exchange returned %d; want an access token", status)
					}
					claims := client.introspected(t, token, apiToken)
					if end := cutover.Add(7 * 24 * time.Hour).Unix(); claims.ExpiresAt != end {
						t.Fatalf("legacy access token expires at %d; want hard end %d before the standard lifetime", claims.ExpiresAt, end)
					}
				}
				if code, stdout, stderr := session.run(t, cli, base, "self"); code != 0 || cliField(t, stdout, "operator") != personPodPerson {
					t.Fatalf("older Pod self exited %d with stderr %q; want the verified operator", code, stderr)
				}
				held := heldFixture{session, caller.token}
				if status, _ := renewLegacy(t, held); status != http.StatusOK {
					t.Fatalf("legacy renewal during the grace period returned %d; want 200", status)
				}
				heldSessions = append(heldSessions, held)
				return
			}
			if service == "" {
				if code == 0 || strings.TrimSpace(stdout) != "" || !strings.Contains(stderr, "ACCOUNT_NOT_LISTED") {
					t.Fatalf("the retired owner-label enrollment exited %d with stdout %q and stderr %q; want ACCOUNT_NOT_LISTED", code, stdout, stderr)
				}
				var issued bool
				if err := db.QueryRow(t.Context(), `select exists(select 1 from enrollments where runtime_id=$1) or
					exists(select 1 from launcher_credentials where pod_uid=$1)`, caller.uid).Scan(&issued); err != nil || issued {
					t.Fatalf("the refused owner-label Pod left a credential or enrollment: issued=%t, read error %v", issued, err)
				}
				client := newLiveBroker(callerBroker.Addr, proofKey(t))
				status, response := client.exchange(t, exchangeForm(caller.exchange, "legacy-owner-session"))
				if status != http.StatusBadRequest || response["access_token"] != nil {
					t.Fatalf("owner-label token exchange returned %d; want 400 with no access token", status)
				}
				return
			}
			session.enrollmentID = strings.TrimSpace(stdout)
			if code != 0 || session.enrollmentID == "" {
				t.Fatalf("named ordinary Pod enrollment exited %d with stderr %q; want an enrollment ID", code, stderr)
			}
			var ordinary bool
			if err := db.QueryRow(t.Context(), `select e.managed_recipient is null and e.operator is null and c.service=$2
				from enrollments e join launcher_credentials c on c.id=e.launcher_credential_id where e.id=$1`,
				session.enrollmentID, service).Scan(&ordinary); err != nil || !ordinary {
				t.Fatalf("read named Pod's enrollment: ordinary service = %t, error %v", ordinary, err)
			}
			b := podBroker{t: t, base: base}
			call := func(path string, body any) (int, []byte) {
				t.Helper()
				code, proof, stderr := session.run(t, cli, base, "sign", "--method", http.MethodPost, "--url", base+path)
				if code != 0 {
					t.Fatalf("signing %s exited %d with stderr %q", path, code, stderr)
				}
				return b.post(path, map[string]string{"Proof": strings.TrimSpace(proof)}, body)
			}
			renew := "/v1/enrollments/" + session.enrollmentID + "/renew"
			body := map[string]string{"pod_token": caller.token}
			if status, _ := call(renew, body); status != http.StatusOK {
				t.Fatalf("named ordinary renewal returned %d; want 200", status)
			}
		})
	}
	if timed {
		writeWhole(t, clockFile, "10m\n")
		b := managedPersonPodBroker{podBroker: podBroker{t: t, base: base}}
		if _, status, answer := b.enrolUsing(heldLauncher, heldLauncherPod.legacy, heldLauncherPod.uid); status != http.StatusUnauthorized ||
			!strings.Contains(string(answer), "LAUNCHER_INVALID") {
			t.Fatalf("held legacy launcher at the hard end returned %d %s, want LAUNCHER_INVALID", status, answer)
		}
		for _, held := range heldSessions {
			if code, _, stderr := held.session.run(t, cli, base, "self"); code == 0 || !strings.Contains(stderr, "PROOF_INVALID") {
				t.Fatalf("held enrollment self at the hard end exited %d with stderr %q; want PROOF_INVALID", code, stderr)
			}
			if status, answer := renewLegacy(t, held); status != http.StatusUnauthorized ||
				!strings.Contains(string(answer), "ENROLLMENT_NOT_LIVE") {
				t.Fatalf("held legacy renewal at the hard end returned %d; want ENROLLMENT_NOT_LIVE", status)
			}
		}
		for _, caller := range callers {
			t.Run("hard end "+caller.name, func(t *testing.T) {
				tokenFile := filepath.Join(t.TempDir(), "projected-token")
				writeWhole(t, tokenFile, caller.token)
				session := requesterSession{name: caller.name, runtimeID: caller.uid, keyDir: filepath.Join(t.TempDir(), "session-keys")}
				code, stdout, stderr := session.run(t, cli, base, "enroll", "--pod", "--pod-token-file", tokenFile, "--out", session.keyDir)
				if code == 0 || strings.TrimSpace(stdout) != "" || !strings.Contains(stderr, "ACCOUNT_NOT_LISTED") {
					t.Fatalf("legacy enroll at the hard end exited %d with stderr %q; want ACCOUNT_NOT_LISTED", code, stderr)
				}
			})
		}
	}
}

const (
	managedFixturePod         = "test-ada-16f8b7b420a040e1a72941cda63bfd44"
	managedFixtureWorkloadAPI = "kueue.example.com/v1"
	managedFixtureIssuer      = "https://accounts.example.com"
	managedFixtureLauncher    = "bob@example.com"
)

type managedFixture struct {
	podUID            string
	parentUID         string
	owner             string
	workspace         string
	class             string
	action            string
	absent            string
	warns             string
	managerUID        string
	workloadUID       string
	workloadOwnerUID  string
	queue             string
	selectedWorker    string
	admissionStatus   string
	placementStamp    string
	placementOrigin   string
	placementWorkload string
	recorded          string
	deleting          bool
	// phase is the Pod's status phase, Pending when empty; image is the digest the status reports
	// for its one container, agent, none when empty.
	phase string
	image string
	// name is the Pod's and its Sandbox's name, managedFixturePod when empty. unmarked leaves out
	// the owner label and the owner, class and launcher annotations: an ordinary Pod, which the
	// worker's settings do not protect (podperson.ManagedSettings).
	name     string
	unmarked bool
}

func (f managedFixture) podName() string { return cmp.Or(f.name, managedFixturePod) }

func (f managedFixture) launchMetadata() map[string]any {
	if f.unmarked {
		return map[string]any{"labels": map[string]string{}, "annotations": map[string]string{}}
	}
	return map[string]any{
		"labels": map[string]string{podperson.OwnerLabel: f.owner, "example.com/session": "16f8b7b4-20a0-40e1-a729-41cda63bfd44"},
		"annotations": map[string]string{
			"example.com/owner": f.owner + "@example.com", "example.com/class": f.class, "example.com/launcher": managedFixtureLauncher,
		},
	}
}

func managedFixtureAPI(t *testing.T, current *atomic.Pointer[managedFixture], tokens *sync.Map) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+requesterMintedToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		snapshot := current.Load()
		metadata := snapshot.launchMetadata()
		metadata["name"], metadata["namespace"] = snapshot.podName(), "engineering"
		parent := podperson.OwnerReference{APIVersion: podperson.SandboxAPIVersion, Kind: "Sandbox", Name: snapshot.podName(), UID: snapshot.parentUID, Controller: true}
		encode := func(body any) { _ = json.NewEncoder(w).Encode(body) }
		switch r.URL.Path {
		case "/apis/authentication.k8s.io/v1/tokenreviews":
			var request struct {
				Spec struct {
					Token     string   `json:"token"`
					Audiences []string `json:"audiences"`
				} `json:"spec"`
			}
			if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&request) != nil || !slices.Contains(request.Spec.Audiences, personPodAudience) {
				t.Error("worker received a TokenReview without the configured audience")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			bound, ok := tokens.Load(request.Spec.Token)
			uid, _ := bound.(string)
			encode(map[string]any{"kind": "TokenReview", "status": map[string]any{
				"authenticated": ok, "audiences": []string{personPodAudience}, "user": map[string]any{
					"username": podPersonAccount, "extra": map[string][]string{
						"authentication.kubernetes.io/pod-name": {snapshot.podName()}, "authentication.kubernetes.io/pod-uid": {uid},
					},
				},
			}})
		case "/api/v1/namespaces/engineering/pods/" + snapshot.podName():
			metadata["uid"] = snapshot.podUID
			metadata["ownerReferences"] = []podperson.OwnerReference{parent}
			if snapshot.recorded != "" {
				metadata["annotations"].(map[string]string)["agent-session/omp-session"] = snapshot.recorded
			}
			if snapshot.deleting {
				metadata["deletionTimestamp"] = "2026-01-01T00:00:00Z"
			}
			phase := cmp.Or(snapshot.phase, "Pending")
			status := map[string]any{"phase": phase}
			if snapshot.image != "" {
				status["containerStatuses"] = []map[string]string{{"name": "agent", "imageID": snapshot.image}}
			}
			encode(map[string]any{"kind": "Pod", "metadata": metadata, "spec": map[string]any{"containers": []map[string]string{{"name": "agent"}}}, "status": status})
		case "/apis/" + podperson.SandboxAPIVersion + "/namespaces/engineering/sandboxes/" + snapshot.podName():
			metadata["uid"] = snapshot.parentUID
			if snapshot.placementOrigin != "" {
				metadata["labels"].(map[string]string)["example.com/origin"] = snapshot.placementOrigin
			}
			annotations := metadata["annotations"].(map[string]string)
			if snapshot.placementStamp != "" {
				annotations["example.com/manager-uid"] = snapshot.placementStamp
			}
			if snapshot.placementWorkload != "" {
				annotations["example.com/workload"] = snapshot.placementWorkload
			}
			if snapshot.recorded != "" {
				annotations[podperson.RecordedSessionAnnotation] = snapshot.recorded
			}
			encode(map[string]any{
				"apiVersion": podperson.SandboxAPIVersion, "kind": "Sandbox", "metadata": metadata,
				"spec": map[string]any{"podTemplate": map[string]any{"metadata": snapshot.launchMetadata()}},
			})
		default:
			const admission = "/apis/admissionregistration.k8s.io/v1/"
			group, name, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, admission), "/")
			if r.Method != http.MethodGet || name == "" || !slices.Contains([]string{
				"launch", "session", "streams", "service-proxy", "launch-binding", "session-binding", "streams-binding", "service-proxy-binding",
			}, name) {
				t.Errorf("the broker called an unexpected worker path %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if name == snapshot.absent {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"kind":"Status","reason":"NotFound"}`))
				return
			}
			action := snapshot.action
			if name == snapshot.warns {
				action = "Warn"
			}
			meta := map[string]any{"name": name, "uid": name + "-uid", "generation": 2}
			switch group {
			case "validatingadmissionpolicies":
				encode(map[string]any{"apiVersion": strings.TrimSuffix(strings.TrimPrefix(admission, "/apis/"), "/"),
					"kind": "ValidatingAdmissionPolicy", "metadata": meta, "spec": map[string]any{"failurePolicy": "Fail"}})
			case "validatingadmissionpolicybindings":
				encode(map[string]any{"apiVersion": strings.TrimSuffix(strings.TrimPrefix(admission, "/apis/"), "/"),
					"kind": "ValidatingAdmissionPolicyBinding", "metadata": meta, "spec": map[string]any{
						"policyName": strings.TrimSuffix(name, "-binding"), "validationActions": []string{action},
					}})
			default:
				t.Errorf("the broker called an unexpected worker API group %s", group)
				w.WriteHeader(http.StatusBadRequest)
			}
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func managedFixtureManager(t *testing.T, current *atomic.Pointer[managedFixture]) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer "+requesterMintedToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		snapshot := current.Load()
		metadata := snapshot.launchMetadata()
		metadata["name"], metadata["namespace"] = managedFixturePod, "engineering"
		switch r.URL.Path {
		case "/apis/" + podperson.SandboxAPIVersion + "/namespaces/engineering/sandboxes/" + managedFixturePod:
			metadata["uid"] = snapshot.managerUID
			_ = json.NewEncoder(w).Encode(map[string]any{
				"apiVersion": podperson.SandboxAPIVersion, "kind": "Sandbox", "metadata": metadata,
				"spec": map[string]any{
					"managedBy": "example.com/placement", "podTemplate": map[string]any{"metadata": snapshot.launchMetadata()},
				},
			})
		case "/apis/" + managedFixtureWorkloadAPI + "/namespaces/engineering/workloads/" + managedFixturePod:
			metadata["uid"] = snapshot.workloadUID
			metadata["ownerReferences"] = []podperson.OwnerReference{{
				APIVersion: podperson.SandboxAPIVersion, Kind: "Sandbox", Name: managedFixturePod,
				UID: snapshot.workloadOwnerUID, Controller: true,
			}}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"apiVersion": managedFixtureWorkloadAPI, "kind": "Workload", "metadata": metadata,
				"spec": map[string]string{"queueName": snapshot.queue}, "status": map[string]any{
					"clusterName": snapshot.selectedWorker,
					"conditions":  []map[string]string{{"type": "Admitted", "status": snapshot.admissionStatus}},
				},
			})
		default:
			t.Errorf("the broker called an unexpected manager path %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

type managedPersonPodBroker struct {
	podBroker
	process                    *brokerProcess
	secrets                    *requesterStore
	databaseURL                string
	state                      *atomic.Pointer[managedFixture]
	live                       managedFixture
	oldToken, replacementToken string
	tokens                     *sync.Map
	google                     *fakeGoogle
}

func startManagedPersonPodBroker(t *testing.T, rows []memory.Secret, extraEnv ...string) managedPersonPodBroker {
	t.Helper()
	return startManagedPersonPodBrokerWithCutover(t, nil, rows, extraEnv...)
}

func startManagedPersonPodBrokerWithCutover(t *testing.T, legacyCutover *time.Time, rows []memory.Secret, extraEnv ...string) managedPersonPodBroker {
	t.Helper()
	issuer := oidctest.New(t)
	clusterKey := issuer.PublishKey(t, "worker-key")
	ciphertest.SignIn(issuer, issuer.PublishKey(t, "signin-key"))
	claims := func(uid string) string {
		subject := issuer.Claims(podPersonAccount, personPodAudience)
		subject["kubernetes.io"] = map[string]any{"pod": map[string]any{"name": managedFixturePod, "uid": uid}}
		return issuer.Mint(t, clusterKey, subject)
	}
	oldToken, replacementToken := claims("old-pod-uid"), claims("replacement-pod-uid")
	live := managedFixture{
		podUID: "old-pod-uid", parentUID: "sandbox-uid", owner: "ada", workspace: "12345", class: "personal", action: "Deny",
		managerUID: "manager-sandbox-uid", workloadUID: "workload-uid", workloadOwnerUID: "manager-sandbox-uid",
		queue: "fixture-queue", selectedWorker: "fixture-worker", admissionStatus: "True",
		placementStamp: "manager-sandbox-uid", placementOrigin: "manager", placementWorkload: managedFixturePod,
	}
	state := new(atomic.Pointer[managedFixture])
	state.Store(&live)
	tokens := new(sync.Map)
	tokens.Store(oldToken, live.podUID)
	tokens.Store(replacementToken, "replacement-pod-uid")
	worker := managedFixtureAPI(t, state, tokens)
	google := startFakeGoogle(t)
	secrets := &requesterStore{path: filepath.Join(t.TempDir(), "memory-secrets.json"), rows: rows}
	secrets.write(t)
	settings, err := json.Marshal(map[string]podperson.ManagedSettings{podPersonCluster: {
		API: worker.URL, Audience: personPodAudience, Namespaces: []string{"engineering"},
		NamePrefix: "test-", ClassAnnotation: "example.com/class", ClassValue: "personal", OwnerAnnotation: "example.com/owner",
		LauncherAnnotation: "example.com/launcher", OwnerIssuer: managedFixtureIssuer, SessionLabel: "example.com/session",
		ManagerAPI: managedFixtureManager(t, state), ManagerNamespaces: []string{"engineering"},
		WorkloadVersion: managedFixtureWorkloadAPI, ManagerManagedBy: "example.com/placement",
		PlacementAnnotation: "example.com/manager-uid", PlacementQueue: live.queue, PlacementWorker: live.selectedWorker,
		PlacementOriginLabel: "example.com/origin", PlacementOrigin: "manager", PlacementWorkloadAnnotation: "example.com/workload",
		Engineering: &podperson.EngineeringSettings{
			LaunchAPI: "launch.example.com/v1", ReleaseConfig: "engineering-session-launch", ExchangeAudience: exchangeAudience,
			ServiceAccountUID: "fixture-engineering-account-uid",
		},
		LegacyOwnerLabelCutover: legacyCutover,
		Protection: []podperson.ProtectionPin{
			{Policy: podperson.ResourcePin{Name: "launch", UID: "launch-uid", Generation: 2}, Binding: podperson.ResourcePin{Name: "launch-binding", UID: "launch-binding-uid", Generation: 2}},
			{Policy: podperson.ResourcePin{Name: "session", UID: "session-uid", Generation: 2}, Binding: podperson.ResourcePin{Name: "session-binding", UID: "session-binding-uid", Generation: 2}},
			{Policy: podperson.ResourcePin{Name: "streams", UID: "streams-uid", Generation: 2}, Binding: podperson.ResourcePin{Name: "streams-binding", UID: "streams-binding-uid", Generation: 2}},
			{Policy: podperson.ResourcePin{Name: "service-proxy", UID: "service-proxy-uid", Generation: 2}, Binding: podperson.ResourcePin{Name: "service-proxy-binding", UID: "service-proxy-binding-uid", Generation: 2}},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	binary, giveUp := brokerGivingUp(t)
	databaseURL := storetest.URL(t)
	env := append([]string{
		giveUp,
		"BROKER_DATABASE_URL=" + databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + secrets.path,
		"BROKER_K8S_OIDC_ISSUER=" + podPersonCluster + "=" + issuer.URL(),
		"BROKER_K8S_OIDC_AUDIENCE=" + personPodAudience,
		"BROKER_EXCHANGE_K8S_AUDIENCE=" + exchangeAudience,
		"BROKER_EXCHANGE_K8S_ISSUER=" + podPersonCluster,
		"BROKER_PERSON_ROSTER_GROUPS=engineering=" + podPersonEngineering,
		"BROKER_PERSON_POD_ISSUER=" + podPersonCluster,
		"BROKER_PERSON_POD_API=" + worker.URL,
		"BROKER_PERSON_POD_ACCOUNT=" + podPersonClusterReader,
		"BROKER_PERSON_DOMAIN=example.com",
		"BROKER_DIRECTORY_ACCOUNT=" + podPersonGroupReader,
		"BROKER_DIRECTORY_URL=" + servePodPersonDirectory(t, func() string { return state.Load().workspace }, false),
		"BROKER_SIGNIN_ISSUER=" + issuer.URL(),
		"BROKER_SIGNIN_CLIENT_ID=" + ciphertest.SignInClientID,
		"BROKER_SIGNIN_CLIENT_SECRET_FILE=" + signInClientSecretFile(t),
		"BROKER_SIGNIN_DOMAIN=" + ciphertest.SignInDomain,
		"BROKER_MANAGED_PERSON_PODS=" + string(settings),
	}, google.env()...)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: append(env, extraEnv...)})
	broker.AwaitRecord(t, "group members read", map[string]any{"group": podPersonEngineering, "result": "ok"})
	recordManagedFixtureOwnerSignIn(t, databaseURL, live.workspace)
	return managedPersonPodBroker{
		podBroker: podBroker{t: t, base: "http://" + broker.Addr, issuer: issuer, key: clusterKey, audience: personPodAudience},
		process:   broker, secrets: secrets, databaseURL: databaseURL, state: state, live: live,
		oldToken: oldToken, replacementToken: replacementToken, tokens: tokens, google: google,
	}
}

func (b managedPersonPodBroker) expiringToken(uid string, expires time.Time) string {
	b.t.Helper()
	return b.namedToken(managedFixturePod, uid, expires)
}

// namedToken is the projected token of the Pod name with uid, until expires.
func (b managedPersonPodBroker) namedToken(name, uid string, expires time.Time) string {
	b.t.Helper()
	claims := b.issuer.Claims(podPersonAccount, personPodAudience)
	claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"name": name, "uid": uid}}
	claims["exp"] = expires.Unix()
	token := b.issuer.Mint(b.t, b.key, claims)
	b.tokens.Store(token, uid)
	return token
}

func recordManagedFixtureOwnerSignIn(t *testing.T, databaseURL, subject string) {
	t.Helper()
	db := connectToBroker(t, databaseURL)
	key := proofKey(t)
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	_, err = store.RecordPersonSignIn(t.Context(), tx, store.SignInTrade{
		Person: personPodPerson, Thumbprint: thumbprint, MachineAccount: "machine@example.com",
		Account: store.IssuerSubject{Issuer: managedFixtureIssuer, Subject: subject},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func (b managedPersonPodBroker) managedLogin(token string) (launcher, int, []byte) {
	return b.podLogin(token, podperson.LoginService)
}

func (b managedPersonPodBroker) podLogin(token, service string) (launcher, int, []byte) {
	t := b.t
	t.Helper()
	key := proofKey(t)
	loginRequest, err := record.Sign(key, b.base, []record.AuthorizationDetail{
		{Type: record.KindLauncherCredential, Identifier: "fixture-workload", Service: service},
	}, "", "", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	status, response := b.post("/v1/launcher-credentials/token", nil, map[string]string{"token": token, "request": loginRequest})
	var login struct {
		CredentialID string `json:"credential_id"`
	}
	b.decode(response, &login)
	return launcher{key: key, credentialID: login.CredentialID}, status, response
}

func (b managedPersonPodBroker) enrol(token, uid string) pod {
	t := b.t
	t.Helper()
	by, status, response := b.managedLogin(token)
	if status != http.StatusOK || by.credentialID == "" {
		t.Fatalf("managed login got %d %s; want 200 with a credential ID", status, response)
	}
	enrolled, status, response := b.enrolUsing(by, token, uid)
	if status != http.StatusCreated || enrolled.enrollmentID == "" {
		t.Fatalf("enroll got %d %s; want 201 with an enrollment ID", status, response)
	}
	return enrolled
}

func (b managedPersonPodBroker) enrolUsing(by launcher, token, uid string) (pod, int, []byte) {
	t := b.t
	t.Helper()
	sessionKey := proofKey(t)
	thumbprint, err := proof.Thumbprint(&sessionKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	presented, err := proof.SignLauncher(by.key, by.credentialID, http.MethodPost, b.base+"/v1/enrollments", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	status, response := b.post("/v1/enrollments", map[string]string{"Proof": presented},
		map[string]string{"kind": "pod", "runtime_id": uid, "thumbprint": thumbprint, "pod_token": token})
	var enrolled struct {
		EnrollmentID string `json:"enrollment_id"`
	}
	if status != http.StatusCreated {
		return pod{}, status, response
	}
	b.decode(response, &enrolled)
	return pod{runtimeID: uid, key: sessionKey, enrollmentID: enrolled.EnrollmentID}, status, response
}

func (b managedPersonPodBroker) askWithPodProof(p pod, secretName, podProof string) requestReply {
	b.t.Helper()
	request, err := record.Sign(p.key, b.base, []record.AuthorizationDetail{
		{Type: record.KindAgentSecret, Identifier: secretName, Actions: []string{"inject"}},
	}, p.runtimeID+" needs "+secretName, "", nil, time.Now())
	if err != nil {
		b.t.Fatal(err)
	}
	const path = "/v1/requests"
	presented, err := proof.Sign(p.key, p.enrollmentID, http.MethodPost, b.base+path, time.Now())
	if err != nil {
		b.t.Fatal(err)
	}
	headers := map[string]string{"Proof": presented}
	if podProof != "" {
		headers[oauthwire.ManagedPodProofHeader] = podProof
	}
	status, answer := b.post(path, headers, map[string]any{"request": request, "session_id": nil})
	if status != http.StatusOK {
		b.t.Fatalf("%s's POST /v1/requests for %s = %d %s, want 200", p.runtimeID, secretName, status, answer)
	}
	var reply requestReply
	b.decode(answer, &reply)
	return reply
}

func (b managedPersonPodBroker) release(key *ecdsa.PrivateKey, enrollment, id, token string) (int, []byte) {
	t := b.t
	t.Helper()
	path := "/v1/grants/" + id + "/values"
	presented, err := proof.Sign(key, enrollment, http.MethodPost, b.base+path, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return b.post(path, map[string]string{"Proof": presented, oauthwire.ManagedPodProofHeader: token}, nil)
}

func TestManagedPersonPodDistinguishesDirectAndPlacedLaunches(t *testing.T) {
	t.Parallel()
	b := startManagedPersonPodBroker(t, nil)
	for _, tc := range []struct {
		name                    string
		stamp, origin, workload string
		newPod                  bool
		want                    int
	}{
		{"placed", "manager-sandbox-uid", "manager", managedFixturePod, false, http.StatusOK},
		{"live placed Pod loses its marks", "", "", "", false, http.StatusForbidden},
		{"direct", "", "", "", true, http.StatusOK},
		{"placement stamp missing", "", "manager", managedFixturePod, false, http.StatusForbidden},
		{"placement origin missing", "manager-sandbox-uid", "", managedFixturePod, false, http.StatusForbidden},
		{"placement Workload missing", "manager-sandbox-uid", "manager", "", false, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next := b.live
			token := b.oldToken
			if tc.newPod {
				// A direct launch has its own Pod identity, distinct from the held placed recipient.
				next.podUID = "replacement-pod-uid"
				token = b.replacementToken
			}
			next.placementStamp, next.placementOrigin, next.placementWorkload = tc.stamp, tc.origin, tc.workload
			b.state.Store(&next)
			by, status, _ := b.managedLogin(token)
			if status != tc.want || (by.credentialID != "") != (tc.want == http.StatusOK) {
				t.Fatalf("launcher login returned %d, credential issued = %t; want %d", status, by.credentialID != "", tc.want)
			}
		})
	}
}

func TestManagedPersonPodRechecksCredentialDeliveryAndRenewal(t *testing.T) {
	t.Parallel()
	b := startManagedPersonPodBroker(t, []memory.Secret{
		requesterRow(personPodSecret, personPodPerson, policy.TierAgent, personPodSecretValue, nil),
		requesterRow(podPersonHumanSecret, personPodPerson, policy.TierHuman, "approved-fixture-value", nil),
	}, "BROKER_SERVICE_LOGINS=fixture-launcher="+podPersonAccount+"="+podPersonCluster)
	if by, status, body := b.podLogin(b.oldToken, "fixture-launcher"); status != http.StatusForbidden ||
		!strings.Contains(string(body), "ACCOUNT_NOT_LISTED") || by.credentialID != "" {
		t.Fatalf("protected Pod asking for the named service got %d %s; want refusal with no credential", status, body)
	}
	live, state := b.live, b.state
	oldToken, replacementToken := b.oldToken, b.replacementToken
	enrol, release := b.enrol, b.release
	displayPeer := live
	displayPeer.owner = "bob"
	state.Store(&displayPeer)
	if refused, status, body := b.managedLogin(oldToken); status != http.StatusForbidden ||
		!strings.Contains(string(body), "MANAGED_POD_UNVERIFIED") || refused.credentialID != "" {
		t.Fatalf("the reserved owner's launch with another active member as display owner got %d %s; want refusal with no credential", status, body)
	}
	db := connectToBroker(t, b.databaseURL)
	var issued bool
	if err := db.QueryRow(t.Context(), `select exists(select 1 from launcher_credentials where pod_uid=$1)`, live.podUID).Scan(&issued); err != nil || issued {
		t.Fatalf("the mismatched display owner left a launcher credential: issued=%t, read error %v", issued, err)
	}
	state.Store(&live)
	pod := enrol(oldToken, live.podUID)
	var recipient podperson.Recipient
	if err := db.QueryRow(t.Context(), `select managed_recipient from enrollments where id=$1`, pod.enrollmentID).Scan(&recipient); err != nil {
		t.Fatalf("read the enrollment's verified recipient: %v", err)
	}
	if recipient.IsEngineering() || recipient.Owner != personPodPerson || recipient.OwnerIssuer != managedFixtureIssuer ||
		recipient.OwnerSubject != "12345" || recipient.WorkspaceID != "12345" || recipient.PodUID != live.podUID ||
		recipient.Parent.UID != live.parentUID || recipient.Launcher != managedFixtureLauncher {
		t.Fatal("the enrollment did not retain the verified owner, launch, Pod and parent")
	}
	immediate := b.askWithPodProof(pod, personPodSecret, oldToken)
	if immediate.State != "granted" || immediate.GrantID == nil {
		t.Fatal("the verified selected owner did not get an immediate grant")
	}
	status, response := release(pod.key, pod.enrollmentID, *immediate.GrantID, oldToken)
	if status != http.StatusOK || !strings.Contains(string(response), personPodSecretValue) {
		t.Fatalf("release to the verified pending Pod got %d %s; want its value", status, response)
	}
	status, response = release(pod.key, pod.enrollmentID, *immediate.GrantID, "")
	if status != http.StatusForbidden || !strings.Contains(string(response), "MANAGED_POD_PROOF_REQUIRED") {
		t.Fatalf("grant release with enrollment proof alone got %d %s; want MANAGED_POD_PROOF_REQUIRED", status, response)
	}
	status, response = release(pod.key, pod.enrollmentID, *immediate.GrantID, replacementToken)
	if status != http.StatusForbidden || !strings.Contains(string(response), "MANAGED_POD_UNVERIFIED") {
		t.Fatalf("another Pod token with enrollment proof got %d %s; want MANAGED_POD_UNVERIFIED", status, response)
	}
	renewPath := "/v1/enrollments/" + pod.enrollmentID + "/renew"
	if status, response := b.signed(pod, renewPath, map[string]string{"pod_token": oldToken}); status != http.StatusOK {
		t.Fatalf("verified Pod renewal got %d %s; want 200", status, response)
	}
	request, err := record.Sign(pod.key, b.base, []record.AuthorizationDetail{
		{Type: record.KindAgentSecret, Identifier: podPersonHumanSecret, Actions: []string{"inject"}},
	}, "run a fixture command after approval", "", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	sendRequest := func(token string) (int, []byte) {
		t.Helper()
		const path = "/v1/requests"
		presented, err := proof.Sign(pod.key, pod.enrollmentID, http.MethodPost, b.base+path, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		headers := map[string]string{"Proof": presented}
		if token != "" {
			headers[oauthwire.ManagedPodProofHeader] = token
		}
		return b.post(path, headers, map[string]any{"request": request, "session_id": nil})
	}
	staleRecipient := live
	staleRecipient.podUID = "replacement-pod-uid"
	state.Store(&staleRecipient)
	status, response = sendRequest(oldToken)
	state.Store(&live)
	if status != http.StatusForbidden || !strings.Contains(string(response), "MANAGED_POD_UNVERIFIED") {
		t.Fatalf("credential request after replacing the original Pod returned %d %s; want 403 MANAGED_POD_UNVERIFIED", status, response)
	}
	if status, response := sendRequest(""); status != http.StatusForbidden || !strings.Contains(string(response), "MANAGED_POD_PROOF_REQUIRED") {
		t.Fatalf("credential request without Pod proof returned %d %s; want 403 MANAGED_POD_PROOF_REQUIRED", status, response)
	}
	// bob launched ada's Pod, so a human-tier request needs the Pod Running with an image digest
	// for each container: ada's approval binds them.
	if status, response := sendRequest(oldToken); status != http.StatusForbidden || !strings.Contains(string(response), "MANAGED_POD_NOT_RUNNING") {
		t.Fatalf("human-tier request of a pending Pod another person launched returned %d %s; want 403 MANAGED_POD_NOT_RUNNING", status, response)
	}
	running := live
	running.phase, running.image = "Running", "registry.example.com/agent@sha256:1111"
	state.Store(&running)
	status, response = sendRequest(oldToken)
	var pending struct {
		RequestID string `json:"request_id"`
		RecordID  string `json:"record_id"`
		State     string `json:"state"`
	}
	b.decode(response, &pending)
	if status != http.StatusOK || pending.State != "pending" || pending.RequestID == "" || pending.RecordID == "" {
		t.Fatalf("request for human approval got %d %s; want a pending request", status, response)
	}
	var binding struct {
		Launcher   string   `json:"launcher"`
		Owner      string   `json:"owner"`
		PodUID     string   `json:"pod_uid"`
		SandboxUID string   `json:"sandbox_uid"`
		Images     []string `json:"images"`
	}
	if err := db.QueryRow(t.Context(), `select launch_binding from requests where id=$1`, pending.RequestID).Scan(&binding); err != nil ||
		binding.Launcher != managedFixtureLauncher || binding.Owner != personPodPerson || binding.PodUID != live.podUID ||
		binding.SandboxUID != live.parentUID || !slices.Equal(binding.Images, []string{"container agent=" + running.image}) {
		t.Fatalf("the pending request binds %+v (read error %v); want the launcher, owner, Pod, Sandbox and the agent container's digest", binding, err)
	}
	ciphertest.Decide(t, b.base, b.issuer, personPodPerson, pending.RecordID, true)
	calls := ciphertest.NewClient(t, b.base, b.process.Addr)
	status, response = calls.Session(t, pod.key, pod.enrollmentID, http.MethodGet, "/v1/requests/"+pending.RequestID, nil)
	var approved requestReply
	b.decode(response, &approved)
	if status != http.StatusOK || approved.State != "granted" || approved.GrantID == nil {
		t.Fatalf("approved request got %d %s; want a granted request", status, response)
	}
	if status, response := release(pod.key, pod.enrollmentID, *approved.GrantID, oldToken); status != http.StatusOK || !strings.Contains(string(response), "approved-fixture-value") {
		t.Fatalf("release of the approved grant on the approved images got %d %s; want its value", status, response)
	}
	swapped := running
	swapped.image = "registry.example.com/agent@sha256:2222"
	state.Store(&swapped)
	if status, response := release(pod.key, pod.enrollmentID, *approved.GrantID, oldToken); status != http.StatusForbidden ||
		!strings.Contains(string(response), "MANAGED_POD_IMAGE_CHANGED") || strings.Contains(string(response), "approved-fixture-value") {
		t.Fatalf("release of the approved grant once the Pod runs another image got %d %s; want 403 MANAGED_POD_IMAGE_CHANGED and no value", status, response)
	}
	if status, response := release(pod.key, pod.enrollmentID, *immediate.GrantID, oldToken); status != http.StatusOK || !strings.Contains(string(response), personPodSecretValue) {
		t.Fatalf("agent-tier release once the Pod runs another image got %d %s; want its value, since an agent-tier grant binds no image", status, response)
	}
	state.Store(&live)
	t.Run("placement admission lost while the worker remains selected", func(t *testing.T) {
		next := live
		next.admissionStatus = "False"
		state.Store(&next)
		defer state.Store(&live)

		if by, status, _ := b.managedLogin(oldToken); status != http.StatusForbidden || by.credentialID != "" {
			t.Errorf("launcher login with admission lost returned %d, credential issued = %t; want 403 with no credential", status, by.credentialID != "")
		}
		if status, body := release(pod.key, pod.enrollmentID, *immediate.GrantID, oldToken); status != http.StatusForbidden || strings.Contains(string(body), personPodSecretValue) {
			t.Errorf("credential delivery with admission lost returned %d; want 403 with no value", status)
		}
		if status, _ := b.signed(pod, renewPath, map[string]string{"pod_token": oldToken}); status != http.StatusForbidden {
			t.Errorf("renewal with admission lost returned %d; want 403", status)
		}
	})
	for _, changed := range []struct {
		name   string
		change func(*managedFixture)
	}{
		{"parent replacement", func(next *managedFixture) { next.parentUID = "new-parent-uid" }},
		{"workspace account replacement", func(next *managedFixture) { next.workspace = "different-workspace-id" }},
		{"ordinary class", func(next *managedFixture) { next.class = "ordinary" }},
		{"binding reduced to warn", func(next *managedFixture) { next.action = "Warn" }},
		{"manager Sandbox replacement", func(next *managedFixture) { next.managerUID = "new-manager-uid" }},
		{"Workload replacement", func(next *managedFixture) { next.workloadUID = "new-workload-uid" }},
		{"different Workload owner", func(next *managedFixture) { next.workloadOwnerUID = "other-owner-uid" }},
		{"different placement queue", func(next *managedFixture) { next.queue = "other-queue" }},
		{"placement moved to another worker", func(next *managedFixture) { next.selectedWorker = "other-worker" }},
		{"pod replacement", func(next *managedFixture) { next.podUID = "replacement-pod-uid" }},
	} {
		next := live
		changed.change(&next)
		state.Store(&next)
		status, response := release(pod.key, pod.enrollmentID, *immediate.GrantID, oldToken)
		if status != http.StatusForbidden || strings.Contains(string(response), personPodSecretValue) {
			t.Fatalf("%s: release got %d %s; want 403 and no value", changed.name, status, response)
		}
		if status, response := b.signed(pod, renewPath, map[string]string{"pod_token": oldToken}); status != http.StatusForbidden {
			t.Fatalf("%s: renewal got %d %s; want 403", changed.name, status, response)
		}
	}
	status, response = release(pod.key, pod.enrollmentID, *approved.GrantID, oldToken)
	if status != http.StatusForbidden || strings.Contains(string(response), "approved-fixture-value") {
		t.Fatalf("replaced recipient redeeming the approved request got %d %s; want 403 and no value", status, response)
	}
	replacement := enrol(replacementToken, "replacement-pod-uid")
	grant := b.askWithPodProof(replacement, personPodSecret, replacementToken)
	if grant.GrantID == nil {
		t.Fatal("the current Pod did not get a grant after proving its own identity")
	}
	if status, response := release(replacement.key, replacement.enrollmentID, *grant.GrantID, replacementToken); status != http.StatusOK {
		t.Fatalf("verified replacement release got %d %s; want 200", status, response)
	}
}

func TestManagedPersonPodOwnerRequiresCurrentVerifiedSignIn(t *testing.T) {
	t.Parallel()
	b := startManagedPersonPodBroker(t, nil)
	owner := b.enrol(b.oldToken, b.live.podUID)
	renewPath := "/v1/enrollments/" + owner.enrollmentID + "/renew"
	renew := func(want int) {
		t.Helper()
		status, body := b.signed(owner, renewPath, map[string]string{"pod_token": b.oldToken})
		if status != want || want == http.StatusForbidden && !strings.Contains(string(body), "MANAGED_POD_UNVERIFIED") {
			t.Fatalf("renewal answered %d %s; want %d", status, body, want)
		}
	}
	renew(http.StatusOK)

	changed := b.live
	changed.workspace = "24680"
	b.state.Store(&changed)
	renew(http.StatusForbidden)
	newPod := changed
	newPod.podUID = "replacement-pod-uid"
	b.state.Store(&newPod)
	if refused, status, body := b.managedLogin(b.replacementToken); status != http.StatusForbidden ||
		!strings.Contains(string(body), "MANAGED_POD_UNVERIFIED") || refused.credentialID != "" {
		t.Fatalf("issue for the same email and a new Directory subject got %d %s; want refusal without a credential", status, body)
	}

	b.state.Store(&b.live)
	renew(http.StatusOK)
	recordManagedFixtureOwnerSignIn(t, b.databaseURL, changed.workspace)
	renew(http.StatusForbidden)
}

func TestManagedPersonPodAdoptsOnlyTheWatchRecordedSession(t *testing.T) {
	t.Parallel()
	const labelled = "16f8b7b4-20a0-40e1-a729-41cda63bfd44"
	for _, tc := range []struct {
		name, recorded string
		moves          bool
	}{
		{"label without a watch record", "", false},
		{"watch records another session", "0b0e7a52-6f3c-4d1e-9a51-2b8a3c4d5e6f", false},
		{"watch records the labelled session", labelled, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := startManagedPersonPodBroker(t, []memory.Secret{
				requesterRow(podPersonHumanSecret, personPodPerson, policy.TierHuman, "approved-fixture-value", nil),
			})
			db := connectToBroker(t, b.databaseURL)
			recordedHolder := b.live
			recordedHolder.recorded = labelled
			// bob launched the Pod, so its human-tier request needs it Running with a digest.
			recordedHolder.phase, recordedHolder.image = "Running", "registry.example.com/agent@sha256:1111"
			b.state.Store(&recordedHolder)
			holder := b.enrol(b.oldToken, b.live.podUID)
			request, err := record.Sign(holder.key, b.base, []record.AuthorizationDetail{
				{Type: record.KindAgentSecret, Identifier: podPersonHumanSecret, Actions: []string{"inject"}},
			}, "run a fixture command after approval", "", nil, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			presented, err := proof.Sign(holder.key, holder.enrollmentID, http.MethodPost, b.base+"/v1/requests", time.Now())
			if err != nil {
				t.Fatal(err)
			}
			status, response := b.post("/v1/requests", map[string]string{"Proof": presented, oauthwire.ManagedPodProofHeader: b.oldToken}, map[string]any{"request": request, "session_id": nil})
			var pending struct {
				RequestID string `json:"request_id"`
				RecordID  string `json:"record_id"`
			}
			b.decode(response, &pending)
			if status != http.StatusOK || pending.RequestID == "" || pending.RecordID == "" {
				t.Fatalf("the owner's request got %d %s; want a pending request", status, response)
			}
			ciphertest.Decide(t, b.base, b.issuer, personPodPerson, pending.RecordID, true)
			calls := ciphertest.NewClient(t, b.base, b.process.Addr)
			status, response = calls.Session(t, holder.key, holder.enrollmentID, http.MethodGet, "/v1/requests/"+pending.RequestID, nil)
			var approved requestReply
			b.decode(response, &approved)
			if status != http.StatusOK || approved.State != "granted" || approved.GrantID == nil {
				t.Fatalf("the approved request got %d %s; want a grant", status, response)
			}
			devBox, err := db.Exec(t.Context(), `update enrollments set kind='session', managed_recipient=null
				where id=$1 and session_id=$2`, holder.enrollmentID, labelled)
			if err != nil || devBox.RowsAffected() != 1 {
				t.Fatalf("make the holder the owner's dev-box session on %s: %d rows, error %v", labelled, devBox.RowsAffected(), err)
			}

			launched := b.live
			launched.podUID, launched.recorded = "replacement-pod-uid", tc.recorded
			b.state.Store(&launched)
			pod := b.enrol(b.replacementToken, launched.podUID)
			var heldBy string
			if err := db.QueryRow(t.Context(), `select enrollment_id::text from grants where id=$1`, *approved.GrantID).Scan(&heldBy); err != nil {
				t.Fatalf("read the approved grant's enrollment: %v", err)
			}
			if moved := heldBy == pod.enrollmentID; moved != tc.moves || (!moved && heldBy != holder.enrollmentID) {
				t.Fatalf("the approved grant on the dev-box session moved to the launched Pod = %t (held by %s); want %t", moved, heldBy, tc.moves)
			}
			if !tc.moves {
				status, response := b.release(pod.key, pod.enrollmentID, *approved.GrantID, b.replacementToken)
				if status == http.StatusOK || strings.Contains(string(response), "approved-fixture-value") {
					t.Fatalf("the launched Pod released the dev-box session's grant: %d %s", status, response)
				}
			}
		})
	}
}

type managedAirlockGrant struct {
	id, password, placeholder string
}

func (b managedPersonPodBroker) airlockGrant(recipient pod, name, podProof string) managedAirlockGrant {
	b.t.Helper()
	granted := b.askWithPodProof(recipient, name, podProof)
	if granted.State != "granted" || granted.GrantID == nil {
		b.t.Fatalf("request for %s did not grant an Airlock value", name)
	}
	status, body := b.release(recipient.key, recipient.enrollmentID, *granted.GrantID, podProof)
	if status != http.StatusOK {
		b.t.Fatalf("grant release for %s got %d %s; want 200", name, status, body)
	}
	var release struct {
		Airlock *struct {
			ProxyPassword   string `json:"proxy_password"`
			RequirePodProof bool   `json:"require_pod_proof"`
			Names           map[string]struct {
				Slots map[string]string `json:"slots"`
			} `json:"names"`
		} `json:"airlock"`
	}
	b.decode(body, &release)
	if release.Airlock == nil || release.Airlock.ProxyPassword == "" ||
		release.Airlock.Names[name].Slots["value"] == "" || release.Airlock.RequirePodProof != (podProof != "") {
		b.t.Fatalf("grant release for %s did not issue the expected Airlock credential", name)
	}
	return managedAirlockGrant{*granted.GrantID, release.Airlock.ProxyPassword, release.Airlock.Names[name].Slots["value"]}
}

func managedProxyTransport(addr string, roots *x509.CertPool, grant managedAirlockGrant, podProof string) *http.Transport {
	endpoint := &url.URL{Scheme: "https", Host: addr, User: url.UserPassword("agent", grant.password)}
	return &http.Transport{
		Proxy:           http.ProxyURL(endpoint),
		TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		GetProxyConnectHeader: func(context.Context, *url.URL, string) (http.Header, error) {
			header := make(http.Header)
			if podProof != "" {
				header.Set(oauthwire.ManagedPodProofHeader, podProof)
			}
			return header, nil
		},
	}
}

func TestManagedPersonPodAirlockRechecksCachedAndRemintedValues(t *testing.T) {
	t.Parallel()
	const host = "managed.airlock.test"
	const source = "AIRLOCK_APP"
	const readProfile = "AIRLOCK_APP_READ"
	const repositoryProfile = "AIRLOCK_APP_PROOFS"
	const unverified = "MANAGED_POD_UNVERIFIED"
	github, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(github.Close)
	provider := proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{
		Installations: map[string]int64{"acme-org": 7}, DistinctTokens: true,
	})
	isMint := func(seen proxyrulestest.Request) bool {
		return seen.Method == http.MethodPost && strings.HasSuffix(seen.Path, "/access_tokens")
	}
	var lastMinted atomic.Pointer[string]
	answerProvider := func(w http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
		if !isMint(seen) {
			return provider.Answer(w, r, seen)
		}
		minted := httptest.NewRecorder()
		if !provider.Answer(minted, r, seen) {
			return false
		}
		if minted.Code >= http.StatusOK && minted.Code < http.StatusMultipleChoices {
			var body struct {
				Token string `json:"token"`
			}
			if err := json.Unmarshal(minted.Body.Bytes(), &body); err != nil || body.Token == "" {
				t.Error("the provider stand returned no installation token")
				lastMinted.Store(nil)
			} else {
				lastMinted.Store(&body.Token)
			}
		}
		for key, values := range minted.Header() {
			w.Header()[key] = values
		}
		w.WriteHeader(minted.Code)
		_, _ = w.Write(minted.Body.Bytes())
		return true
	}
	github.AnswerWith(answerProvider)
	mints := func() int {
		count := 0
		for _, seen := range github.Requests() {
			if isMint(seen) {
				count++
			}
		}
		return count
	}
	upstream, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Hosts: []string{host}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(upstream.Close)
	upstreamCA := filepath.Join(t.TempDir(), "upstream-ca.pem")
	writeWhole(t, upstreamCA, string(upstream.Authority().CertificatePEM()))
	certFile, keyFile := airlockCAFiles(t)
	listenerCert, listenerKey, roots := writeAirlockKeyPair(t)
	authority, err := os.ReadFile(certFile)
	if err != nil {
		t.Fatal(err)
	}
	if !roots.AppendCertsFromPEM(authority) {
		t.Fatal("could not read the fixture Airlock's authority")
	}
	app := policytest.TypeValue(policy.TypeGitHubApp)
	legacyCutover := time.Now().UTC().Truncate(time.Second).Add(-7*24*time.Hour + 10*time.Minute)
	b := startManagedPersonPodBrokerWithCutover(t, &legacyCutover, []memory.Secret{
		requesterRow(source, policy.OwnerShared, policy.TierAgent, app, map[string]string{
			policy.TagType: policy.TypeGitHubApp, policy.TagGitHubOwners: "acme-org", policy.TagProxy: rereadKind,
		}),
	},
		"BROKER_SERVICE_LOGINS="+rereadService+"="+rereadLoginAccount,
		"BROKER_SERVICES="+rereadService+"="+rereadPodAccount,
		"BROKER_AIRLOCK_PROXY_URL=http://127.0.0.1:13381",
		"BROKER_AIRLOCK_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_AIRLOCK_CA_CERT_FILE="+certFile,
		"BROKER_AIRLOCK_CA_KEY_FILE="+keyFile,
		"BROKER_AIRLOCK_TLS_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_AIRLOCK_TLS_CERT_FILE="+listenerCert,
		"BROKER_AIRLOCK_TLS_KEY_FILE="+listenerKey,
		"BROKER_AIRLOCK_TEST_GITHUB_API_BASE="+github.URL(),
		"BROKER_AIRLOCK_TEST_RESOLVE="+host+"="+upstream.Addr(),
		"BROKER_AIRLOCK_TEST_DIAL_ALLOW="+host+":443",
		"BROKER_AIRLOCK_TEST_UPSTREAM_CA_FILE="+upstreamCA,
		"BROKER_PROFILES_FILE="+profilesFile(t, policytest.KindsFileOf(rereadKinds(t, []string{host}, `[{"method":"GET","pathPrefix":"/v1/"}]`),
			`{"name":"AIRLOCK_APP_READ","source":"AIRLOCK_APP","github":{"accounts":["acme-org"],"permissions":{"contents":"read","metadata":"read"},"value":"token"}}`,
			`{"name":"AIRLOCK_APP_PROOFS","source":"AIRLOCK_APP","github":{"accounts":["acme-org"],"repositories":["acme-org/proofs"],"permissions":{"contents":"read","metadata":"read"},"value":"token"}}`)),
	)
	line := b.process.AwaitRecord(t, "airlock TLS proxy listening", nil)
	addr, _ := line["addr"].(string)
	if addr == "" {
		t.Fatal("the broker did not bind its TLS proxy")
	}
	reread := &airlockRereadRig{t: t, broker: b.process, databaseURL: b.databaseURL, db: connectToBroker(t, b.databaseURL)}
	replacement := b.live
	replacement.podUID = "replacement-pod-uid"
	var replaceOnMint atomic.Bool
	github.AnswerWith(func(w http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
		if isMint(seen) && replaceOnMint.Swap(false) {
			b.state.Store(&replacement)
		}
		return answerProvider(w, r, seen)
	})
	proxyClient := func(grant managedAirlockGrant, podProof string) proxied {
		transport := managedProxyTransport(addr, roots, grant, podProof)
		t.Cleanup(transport.CloseIdleConnections)
		return proxied{grantID: grant.id, placeholder: grant.placeholder, client: &http.Client{Transport: transport, Timeout: 30 * time.Second}}
	}
	refusedCONNECT := func(grant managedAirlockGrant, podProof string, wantStatus int, wantCode string) {
		t.Helper()
		transport := managedProxyTransport(addr, roots, grant, podProof)
		defer transport.CloseIdleConnections()
		var status int
		var code, forwarded string
		transport.OnProxyConnectResponse = func(_ context.Context, _ *url.URL, _ *http.Request, response *http.Response) error {
			status, code, forwarded = response.StatusCode, response.Header.Get("Cipher-Proxy-Code"), response.Header.Get("Cipher-Proxy-Forwarded")
			return nil
		}
		client := &http.Client{Transport: transport, Timeout: 30 * time.Second}
		response, err := client.Get("https://" + host + "/v1/refused-connect")
		if response != nil {
			response.Body.Close()
		}
		if err == nil || status != wantStatus || code != wantCode || forwarded != "false" {
			t.Fatalf("CONNECT answered %d %s, forwarded %q, client error %v; want proxy %d %s", status, code, forwarded, err, wantStatus, wantCode)
		}
	}
	requireOrigin := func(client proxied, path string, reused bool) {
		t.Helper()
		seenBefore := len(upstream.Requests())
		response, body, joined := cacheCall(t, client, host, path)
		if response.StatusCode != http.StatusOK || response.Header.Get("Cipher-Proxy-Forwarded") != "true" || reused != joined {
			t.Fatalf("GET %s answered %d (%s), reused=%t; want a forwarded 200, reused=%t", path, response.StatusCode, body, joined, reused)
		}
		seen := upstream.Requests()[seenBefore:]
		minted := lastMinted.Load()
		if minted == nil || len(seen) != 1 || seen[0].Path != path || authorizationOf(seen) != "Bearer "+*minted ||
			strings.Contains(authorizationOf(seen), client.placeholder) || len(seen[0].Header.Values(oauthwire.ManagedPodProofHeader)) != 0 {
			t.Fatalf("GET %s did not reach the origin with only the minted credential", path)
		}
	}
	requireRefused := func(client proxied, path string, reused bool) {
		t.Helper()
		seenBefore := len(upstream.Requests())
		response, body, joined := cacheCall(t, client, host, path)
		if response.StatusCode != http.StatusForbidden || response.Header.Get("Cipher-Proxy-Code") != unverified ||
			response.Header.Get("Cipher-Proxy-Forwarded") != "false" || len(upstream.Requests()) != seenBefore || reused != joined {
			t.Fatalf("GET %s answered %d (%s), reused=%t; want proxy 403 %s and zero origin calls, reused=%t", path, response.StatusCode, body, joined, unverified, reused)
		}
	}

	managed := b.enrol(b.oldToken, b.live.podUID)
	beforeMints := mints()
	grant := b.airlockGrant(managed, readProfile, b.oldToken)
	beforeRefused, beforeOrigin := mints(), len(upstream.Requests())
	refusedCONNECT(grant, "", http.StatusForbidden, "MANAGED_POD_PROOF_REQUIRED")
	refusedCONNECT(grant, b.replacementToken, http.StatusForbidden, unverified)
	if mints() != beforeRefused || len(upstream.Requests()) != beforeOrigin {
		t.Fatal("a refused CONNECT minted or reached the origin")
	}
	hot := proxyClient(grant, b.oldToken)
	requireOrigin(hot, "/v1/managed-first", false)
	requireOrigin(hot, "/v1/managed-cached", true)
	if got := mints() - beforeMints; got != 1 {
		t.Fatalf("releasing the managed grant and using it twice minted %d provider tokens; want one", got)
	}
	reread.requireReads(hot, 1, "after the first and cached calls")
	b.state.Store(&replacement)
	requireRefused(hot, "/v1/cached-after-replacement", true)
	if mints() != beforeMints+1 {
		t.Fatal("refusing the cached value minted another provider token")
	}
	reread.requireReads(hot, 1, "after refusing the cached value")
	b.state.Store(&b.live)

	// A release calls no minter (requests.airlockSlots): the proxy mints at the grant's first call.
	// So a Pod replaced during that mint is refused there, after one mint and before the origin.
	beforeMints = mints()
	race := b.airlockGrant(managed, repositoryProfile, b.oldToken)
	if mints() != beforeMints {
		t.Fatal("releasing the repository profile minted a provider token before any call")
	}
	replaceOnMint.Store(true)
	requireRefused(proxyClient(race, b.oldToken), "/v1/first-call-during-replacement", false)
	if mints() != beforeMints+1 {
		t.Fatal("the repository grant's first call did not reach exactly one provider mint before its refusal")
	}
	b.state.Store(&b.live)

	b.secrets.rows[0].Value = app + " "
	b.secrets.write(t)
	reread.reread(source)
	replaceOnMint.Store(true)
	beforeMints = mints()
	requireRefused(proxyClient(grant, b.oldToken), "/v1/remint-during-replacement", false)
	if mints() != beforeMints+1 {
		t.Fatal("the stale cache generation did not reach a provider remint")
	}
	reread.requireReads(hot, 1, "after refusing the freshly minted value")
	beforeOrigin = len(upstream.Requests())
	refusedCONNECT(grant, b.oldToken, http.StatusForbidden, unverified)
	refusedCONNECT(grant, b.replacementToken, http.StatusForbidden, unverified)
	if mints() != beforeMints+1 || len(upstream.Requests()) != beforeOrigin {
		t.Fatal("a placeholder from before replacement minted again or reached the origin")
	}

	current := b.enrol(b.replacementToken, replacement.podUID)
	fresh := b.airlockGrant(current, readProfile, b.replacementToken)
	requireOrigin(proxyClient(fresh, b.replacementToken), "/v1/new-recipient", false)

	ordinary := b.enroll(b.logIn(rereadService, rereadLoginAccount), "ordinary-pod", rereadPodAccount, "")
	ordinaryGrant := b.airlockGrant(ordinary, readProfile, "")
	requireOrigin(proxyClient(ordinaryGrant, ""), "/v1/ordinary", false)

	if _, err := reread.db.Exec(t.Context(), `update launcher_credentials set service='person', operator=$2
		where id=(select launcher_credential_id from enrollments where id=$1)`, ordinary.enrollmentID, personPodPerson); err != nil {
		t.Fatal(err)
	}
	if _, err := reread.db.Exec(t.Context(), `update enrollments set operator=$2, subject=$3, issuer=$4
		where id=$1`, ordinary.enrollmentID, personPodPerson, podPersonAccount, b.issuer.URL()); err != nil {
		t.Fatal(err)
	}
	beforeMints, beforeOrigin = mints(), len(upstream.Requests())
	refusedCONNECT(ordinaryGrant, "", http.StatusProxyAuthRequired, "GRANT_NOT_LIVE")
	if mints() != beforeMints || len(upstream.Requests()) != beforeOrigin {
		t.Fatal("the retired owner-label grant minted or reached the origin")
	}

	if _, err := reread.db.Exec(t.Context(), `update enrollments set legacy_pod_created_at=$2, runtime_id=$3 where id=$1`,
		ordinary.enrollmentID, legacyCutover.Add(-time.Hour), replacement.podUID); err != nil {
		t.Fatal(err)
	}
	const streamPath, outagePath, stalledPath = "/v1/stream-past-pod-token-expiry", "/v1/stream-through-roster-outage", "/v1/stream-through-unreadable-enrollment"
	streamStarted, outageStarted, stalledStarted, streamRelease := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	var startStream, startOutage, startStalled sync.Once
	upstream.AnswerWith(func(w http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
		started, once := streamStarted, &startStream
		switch seen.Path {
		case streamPath:
		case outagePath:
			started, once = outageStarted, &startOutage
		case stalledPath:
			started, once = stalledStarted, &startStalled
		default:
			return false
		}
		_, _ = w.Write([]byte("first\n"))
		_ = http.NewResponseController(w).Flush()
		once.Do(func() { close(started) })
		select {
		case <-streamRelease:
			_, _ = w.Write([]byte("last\n"))
		case <-r.Context().Done():
		}
		return true
	})
	forwarded := func(client proxied, path string, reused bool) bool {
		t.Helper()
		seenBefore := len(upstream.Requests())
		response, body, joined := cacheCall(t, client, host, path)
		seen := upstream.Requests()[seenBefore:]
		if response.StatusCode != http.StatusOK || response.Header.Get("Cipher-Proxy-Forwarded") != "true" || joined != reused ||
			len(seen) != 1 || seen[0].Path != path || strings.Contains(authorizationOf(seen), client.placeholder) {
			t.Errorf("GET %s answered %d %s (%s), reused=%t; want a forwarded 200 without the placeholder, reused=%t",
				path, response.StatusCode, response.Header.Get("Cipher-Proxy-Code"), body, joined, reused)
			return false
		}
		return true
	}
	refused := func(client proxied, path string, status int, code string) {
		t.Helper()
		seenBefore := len(upstream.Requests())
		response, body, joined := cacheCall(t, client, host, path)
		if response.StatusCode != status || response.Header.Get("Cipher-Proxy-Code") != code ||
			response.Header.Get("Cipher-Proxy-Forwarded") != "false" || len(upstream.Requests()) != seenBefore || !joined {
			t.Errorf("GET %s answered %d %s (%s), reused=%t; want proxy %d %s on the open connection and zero origin calls",
				path, response.StatusCode, response.Header.Get("Cipher-Proxy-Code"), body, joined, status, code)
		}
	}
	type streamed struct {
		status    int
		forwarded string
		body      string
		err       error
	}
	carry := func(client proxied, path string) <-chan streamed {
		stream := make(chan streamed, 1)
		go func() {
			request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+host+path, nil)
			if err != nil {
				stream <- streamed{err: err}
				return
			}
			request.Header.Set("Authorization", "Bearer "+client.placeholder)
			answer, err := client.client.Do(request)
			if err != nil {
				stream <- streamed{err: err}
				return
			}
			defer answer.Body.Close()
			body, err := io.ReadAll(answer.Body)
			stream <- streamed{status: answer.StatusCode, forwarded: answer.Header.Get("Cipher-Proxy-Forwarded"), body: string(body), err: err}
		}()
		return stream
	}
	cutUnverified := func(path string, got streamed) bool {
		if got.err == nil && got.body == "first\nlast\n" {
			return false
		}
		cut := map[string]any{"path": path, "status": http.StatusForbidden, "reason": podperson.ErrManagedPodUnverified.Error()}
		for logged := time.Now().Add(5 * time.Second); len(recordsWith(b.process.Log(), "airlock proxy: a carried call its grant no longer carries", cut)) == 0; time.Sleep(100 * time.Millisecond) {
			if time.Now().After(logged) {
				return false
			}
		}
		return true
	}
	const stalledSession = "5d0b8f3e-2c47-4a91-b6e8-7f1a9c3d2e60"
	stalled := replacement
	stalled.podUID, stalled.recorded = "stalled-pod-uid", stalledSession
	b.state.Store(&stalled)
	stalledToken := b.expiringToken(stalled.podUID, time.Now().Add(time.Hour))
	unreadableEnrollment := b.enrol(stalledToken, stalled.podUID)
	stalledGrant := b.airlockGrant(unreadableEnrollment, readProfile, stalledToken)
	stalledStream := carry(proxyClient(stalledGrant, b.expiringToken(stalled.podUID, time.Now().Add(5*time.Second))), stalledPath)
	select {
	case <-stalledStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream opened before its enrollment became unreadable did not reach the origin")
	}
	if _, err := reread.db.Exec(t.Context(), `update enrollments set managed_recipient = managed_recipient || '{"pod_uid": 0}' where id=$1`,
		unreadableEnrollment.enrollmentID); err != nil {
		t.Fatal(err)
	}
	refusedCONNECT(stalledGrant, stalledToken, http.StatusServiceUnavailable, "GRANT_UNREADABLE")
	b.state.Store(&replacement)
	expires := time.Now().Add(10 * time.Second)
	expiring := b.expiringToken(replacement.podUID, expires)
	opened := func(grant managedAirlockGrant, path string) proxied {
		t.Helper()
		client := proxyClient(grant, expiring)
		if !forwarded(client, path, false) {
			t.FailNow()
		}
		return client
	}
	kept := opened(fresh, "/v1/kept-before-pod-token-expiry")
	streaming := opened(fresh, "/v1/streaming-before-pod-token-expiry")
	keptReplaced := opened(fresh, "/v1/replaced-before-pod-token-expiry")
	keptDeleting := opened(fresh, "/v1/deleting-before-pod-token-expiry")
	keptUnrostered := opened(fresh, "/v1/unrostered-before-pod-token-expiry")
	// The legacy enrollment holds the managed Pod's UID, and the worker protects Pods, so its
	// delivery without the Pod's token is refused: without the token the broker cannot read that
	// the Pod is not one only a managed enrollment receives for (Persons.LegacyDeliveryNeedsProof).
	beforeMints, beforeOrigin = mints(), len(upstream.Requests())
	refusedCONNECT(ordinaryGrant, "", http.StatusForbidden, "MANAGED_POD_PROOF_REQUIRED")
	if mints() != beforeMints || len(upstream.Requests()) != beforeOrigin {
		t.Fatal("the tokenless legacy grant of a protected Pod minted or reached the origin")
	}
	outage := proxyClient(fresh, b.expiringToken(replacement.podUID, expires.Add(time.Second)))
	if !forwarded(outage, "/v1/outage-before-pod-token-expiry", false) {
		t.FailNow()
	}
	stream := carry(streaming, streamPath)
	select {
	case <-streamStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream opened before the Pod token expired did not reach the origin")
	}
	streamJoined := time.Now()
	time.Sleep(time.Until(streamJoined.Add(5 * time.Second)))
	outageStream := carry(outage, outagePath)
	select {
	case <-outageStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream opened before the roster outage did not reach the origin")
	}
	outageJoined := time.Now()

	time.Sleep(time.Until(expires.Add(2 * time.Second)))
	forwarded(kept, "/v1/kept-after-pod-token-expiry", true)
	time.Sleep(time.Until(outageJoined.Add(10 * time.Second)))
	unreadable := replacement
	unreadable.workspace = unreadableDirectory
	b.state.Store(&unreadable)
	time.Sleep(time.Until(outageJoined.Add(16 * time.Second)))
	b.state.Store(&replacement)
	time.Sleep(time.Until(expires.Add(16 * time.Second)))
	close(streamRelease)
	if got := <-stream; got.err != nil || got.status != http.StatusOK || got.forwarded != "true" || got.body != "first\nlast\n" {
		t.Errorf("the stream opened before the Pod token expired answered %d, forwarded %q, body %q, error %v; want a forwarded 200 that ran to its end",
			got.status, got.forwarded, got.body, got.err)
	}
	if got := <-outageStream; !cutUnverified(outagePath, got) {
		t.Errorf("the stream whose roster could not be read after the Pod token expired answered %d, forwarded %q, body %q, error %v; want it cut 403 %s",
			got.status, got.forwarded, got.body, got.err, unverified)
	}
	if got := <-stalledStream; !cutUnverified(stalledPath, got) {
		t.Errorf("the stream whose enrollment read answered 503 after the Pod token expired answered %d, forwarded %q, body %q, error %v; want it cut 403 %s",
			got.status, got.forwarded, got.body, got.err, unverified)
	}
	if _, err := reread.db.Exec(t.Context(), `update enrollments set managed_recipient = managed_recipient || jsonb_build_object('pod_uid', runtime_id) where id=$1`,
		unreadableEnrollment.enrollmentID); err != nil {
		t.Fatal(err)
	}
	third := replacement
	third.podUID = "third-pod-uid"
	b.state.Store(&third)
	refused(keptReplaced, "/v1/replaced-after-pod-token-expiry", http.StatusForbidden, unverified)
	deleting := replacement
	deleting.deleting = true
	b.state.Store(&deleting)
	refused(keptDeleting, "/v1/deleting-after-pod-token-expiry", http.StatusForbidden, unverified)
	unrostered := replacement
	unrostered.workspace = ""
	b.state.Store(&unrostered)
	refused(keptUnrostered, "/v1/unrostered-after-pod-token-expiry", http.StatusForbidden, unverified)
	b.state.Store(&replacement)
	refusedCONNECT(fresh, expiring, http.StatusForbidden, unverified)

	const adoptedSession = "16f8b7b4-20a0-40e1-a729-41cda63bfd44"
	holderPod := replacement
	holderPod.podUID, holderPod.recorded = "holder-pod-uid", adoptedSession
	b.state.Store(&holderPod)
	holderToken := b.expiringToken(holderPod.podUID, time.Now().Add(time.Hour))
	holder := b.enrol(holderToken, holderPod.podUID)
	adopted := b.airlockGrant(holder, readProfile, holderToken)
	holderExpires := time.Now().Add(4 * time.Second)
	heldOpen := proxyClient(adopted, b.expiringToken(holderPod.podUID, holderExpires))
	if !forwarded(heldOpen, "/v1/holder-before-adoption", false) {
		t.FailNow()
	}
	devBox, err := reread.db.Exec(t.Context(), `update enrollments set kind='session', managed_recipient=null
		where id=$1 and session_id=$2`, holder.enrollmentID, adoptedSession)
	if err != nil || devBox.RowsAffected() != 1 {
		t.Fatalf("make the holder the owner's dev-box session on %s: %d rows, error %v", adoptedSession, devBox.RowsAffected(), err)
	}
	proofsMinted := time.Now()
	provedFirstToken := b.expiringToken("adopting-pod-uid", proofsMinted.Add(10*time.Second))
	devBoxFirstToken := b.expiringToken("adopting-pod-uid", proofsMinted.Add(11*time.Second))
	connected := func(token, path string) proxied {
		t.Helper()
		client := proxyClient(adopted, token)
		if !forwarded(client, path, false) {
			t.FailNow()
		}
		return client
	}
	devBoxJoinsSecond := connected(provedFirstToken, "/v1/dev-box-before-adoption")
	devBoxJoinsFirst := connected(devBoxFirstToken, "/v1/dev-box-first-before-adoption")
	adopting := replacement
	adopting.podUID, adopting.recorded = "adopting-pod-uid", adoptedSession
	b.state.Store(&adopting)
	adopter := b.enrol(b.expiringToken(adopting.podUID, time.Now().Add(time.Hour)), adopting.podUID)
	var heldBy string
	if err := reread.db.QueryRow(t.Context(), `select enrollment_id::text from grants where id=$1`, adopted.id).Scan(&heldBy); err != nil || heldBy != adopter.enrollmentID {
		t.Fatalf("the adopted grant is held by %s (read error %v); want the adopting Pod's enrollment %s", heldBy, err, adopter.enrollmentID)
	}
	provedJoinsFirst := connected(provedFirstToken, "/v1/proved-after-adoption")
	provedJoinsSecond := connected(devBoxFirstToken, "/v1/proved-second-after-adoption")
	const provedFirstPath, devBoxSecondPath = "/v1/stream-proved-joins-first", "/v1/stream-dev-box-joins-second"
	const devBoxFirstPath, provedSecondPath = "/v1/stream-dev-box-joins-first", "/v1/stream-proved-joins-second"
	proofRelease := make(chan struct{})
	proofStarted := map[string]chan struct{}{
		provedFirstPath: make(chan struct{}, 1), devBoxSecondPath: make(chan struct{}, 1),
		devBoxFirstPath: make(chan struct{}, 1), provedSecondPath: make(chan struct{}, 1),
	}
	upstream.AnswerWith(func(w http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
		started, ok := proofStarted[seen.Path]
		if !ok {
			return false
		}
		_, _ = w.Write([]byte("first\n"))
		_ = http.NewResponseController(w).Flush()
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-proofRelease:
			_, _ = w.Write([]byte("last\n"))
		case <-r.Context().Done():
		}
		return true
	})
	joined := func(client proxied, path string) <-chan streamed {
		t.Helper()
		stream := carry(client, path)
		select {
		case <-proofStarted[path]:
		case <-time.After(5 * time.Second):
			t.Fatalf("the stream %s did not reach the origin", path)
		}
		return stream
	}
	provedFirst := joined(provedJoinsFirst, provedFirstPath)
	devBoxSecond := joined(devBoxJoinsSecond, devBoxSecondPath)
	devBoxFirst := joined(devBoxJoinsFirst, devBoxFirstPath)
	provedSecond := joined(provedJoinsSecond, provedSecondPath)
	allJoined := time.Now()
	time.Sleep(time.Until(holderExpires.Add(2 * time.Second)))
	refused(heldOpen, "/v1/holder-after-adoption", http.StatusForbidden, unverified)
	time.Sleep(time.Until(allJoined.Add(16 * time.Second)))
	close(proofRelease)
	if got := <-provedFirst; got.err != nil || got.status != http.StatusOK || got.forwarded != "true" || got.body != "first\nlast\n" {
		t.Errorf("the stream of the proved CONNECT that joined before a dev-box CONNECT's stream answered %d, forwarded %q, body %q, error %v; want it kept past its Pod token's expiry",
			got.status, got.forwarded, got.body, got.err)
	}
	if got := <-devBoxSecond; !cutUnverified(devBoxSecondPath, got) {
		t.Errorf("the stream of the dev-box CONNECT that joined after a proved CONNECT's stream answered %d, forwarded %q, body %q, error %v; want it cut 403 %s once its Pod token expired",
			got.status, got.forwarded, got.body, got.err, unverified)
	}
	if got := <-devBoxFirst; !cutUnverified(devBoxFirstPath, got) {
		t.Errorf("the stream of the dev-box CONNECT that joined before a proved CONNECT's stream answered %d, forwarded %q, body %q, error %v; want it cut 403 %s once its Pod token expired",
			got.status, got.forwarded, got.body, got.err, unverified)
	}
	if got := <-provedSecond; got.err != nil || got.status != http.StatusOK || got.forwarded != "true" || got.body != "first\nlast\n" {
		t.Errorf("the stream of the proved CONNECT that joined after a dev-box CONNECT's stream answered %d, forwarded %q, body %q, error %v; want it kept past its Pod token's expiry",
			got.status, got.forwarded, got.body, got.err)
	}

	// The legacy enrollment's Pod is now an ordinary one, which the worker does not protect. Its
	// delivery needs the Pod's token all the same (Persons.LegacyDeliveryNeedsProof), so the release
	// asks the client for it (require_pod_proof): the stock client starts its proof relay only then.
	// The proxy refuses the CONNECT without the token, and forwards it with the token.
	unmarkedPod := replacement
	unmarkedPod.name, unmarkedPod.podUID, unmarkedPod.recorded, unmarkedPod.unmarked = "ordinary-legacy-pod", "unmarked-legacy-pod-uid", "", true
	b.state.Store(&unmarkedPod)
	unmarkedToken := b.namedToken(unmarkedPod.name, unmarkedPod.podUID, time.Now().Add(time.Hour))
	if _, err := reread.db.Exec(t.Context(), `update enrollments set runtime_id=$2 where id=$1`, ordinary.enrollmentID, unmarkedPod.podUID); err != nil {
		t.Fatal(err)
	}
	legacyStatus, legacyBody := b.release(ordinary.key, ordinary.enrollmentID, ordinaryGrant.id, unmarkedToken)
	if legacyStatus != http.StatusOK {
		t.Fatalf("the legacy grant's release with its ordinary Pod's token got %d %s; want 200", legacyStatus, legacyBody)
	}
	var legacyRelease struct {
		Airlock *struct {
			ProxyPassword   string `json:"proxy_password"`
			RequirePodProof bool   `json:"require_pod_proof"`
			Names           map[string]struct {
				Slots map[string]string `json:"slots"`
			} `json:"names"`
		} `json:"airlock"`
	}
	b.decode(legacyBody, &legacyRelease)
	if legacyRelease.Airlock == nil || legacyRelease.Airlock.ProxyPassword == "" || legacyRelease.Airlock.Names[readProfile].Slots["value"] == "" {
		t.Fatalf("the legacy grant's release issued no Airlock credential: %s", legacyBody)
	}
	if !legacyRelease.Airlock.RequirePodProof {
		t.Fatal("the legacy grant's release does not ask for the Pod's token, which its delivery needs: the stock client would start no proof relay, and the proxy refuses each CONNECT MANAGED_POD_PROOF_REQUIRED")
	}
	legacyGrant := managedAirlockGrant{ordinaryGrant.id, legacyRelease.Airlock.ProxyPassword, legacyRelease.Airlock.Names[readProfile].Slots["value"]}
	beforeMints, beforeOrigin = mints(), len(upstream.Requests())
	refusedCONNECT(legacyGrant, "", http.StatusForbidden, "MANAGED_POD_PROOF_REQUIRED")
	if mints() != beforeMints || len(upstream.Requests()) != beforeOrigin {
		t.Fatal("the tokenless CONNECT of the legacy grant minted or reached the origin")
	}
	forwarded(proxyClient(legacyGrant, unmarkedToken), "/v1/unmarked-legacy-pod", false)
}

// TestManagedPersonPodAirlockVerifiesThePodAfterAGrantRowWait: a managed Pod's call through the
// Airlock whose handoff, once the Airlock holds its connection to the origin, waits behind a writer
// that took the grant's row and changes nothing, while the Pod is replaced. The origin is resolved
// to a relay that holds the Airlock's connection until the writer holds the row, so the wait comes
// after every check made before the dial. Once the writer rolls back, the Airlock must verify the
// Pod again and refuse the call with 403 MANAGED_POD_UNVERIFIED, sending the origin nothing.
func TestManagedPersonPodAirlockVerifiesThePodAfterAGrantRowWait(t *testing.T) {
	t.Parallel()
	const host = "handoff.airlock.test"
	const name = "HANDOFF_TOKEN"
	upstream, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Hosts: []string{host}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(upstream.Close)
	relay, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { relay.Close() })
	dialed := make(chan net.Conn, 1)
	go func() {
		if conn, err := relay.Accept(); err == nil {
			dialed <- conn
		}
	}()
	upstreamCA := filepath.Join(t.TempDir(), "upstream-ca.pem")
	writeWhole(t, upstreamCA, string(upstream.Authority().CertificatePEM()))
	certFile, keyFile := airlockCAFiles(t)
	listenerCert, listenerKey, roots := writeAirlockKeyPair(t)
	authority, err := os.ReadFile(certFile)
	if err != nil {
		t.Fatal(err)
	}
	if !roots.AppendCertsFromPEM(authority) {
		t.Fatal("could not read the fixture Airlock's authority")
	}
	b := startManagedPersonPodBroker(t, []memory.Secret{
		requesterRow(name, personPodPerson, policy.TierAgent, "the-real-handoff-token", map[string]string{policy.TagProxy: rereadKind}),
	},
		"BROKER_AIRLOCK_PROXY_URL=http://127.0.0.1:13381",
		"BROKER_AIRLOCK_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_AIRLOCK_CA_CERT_FILE="+certFile,
		"BROKER_AIRLOCK_CA_KEY_FILE="+keyFile,
		"BROKER_AIRLOCK_TLS_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_AIRLOCK_TLS_CERT_FILE="+listenerCert,
		"BROKER_AIRLOCK_TLS_KEY_FILE="+listenerKey,
		"BROKER_AIRLOCK_TEST_RESOLVE="+host+"="+relay.Addr().String(),
		"BROKER_AIRLOCK_TEST_DIAL_ALLOW="+host+":443",
		"BROKER_AIRLOCK_TEST_UPSTREAM_CA_FILE="+upstreamCA,
		"BROKER_PROFILES_FILE="+profilesFile(t, policytest.KindsFileOf(rereadKinds(t, []string{host}, `[{"method":"GET","pathPrefix":"/v1/"}]`))),
	)
	line := b.process.AwaitRecord(t, "airlock TLS proxy listening", nil)
	addr, _ := line["addr"].(string)
	if addr == "" {
		t.Fatal("the broker did not bind its TLS proxy")
	}
	managed := b.enrol(b.oldToken, b.live.podUID)
	grant := b.airlockGrant(managed, name, b.oldToken)
	transport := managedProxyTransport(addr, roots, grant, b.oldToken)
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport, Timeout: 30 * time.Second}
	type answered struct {
		status          int
		code, forwarded string
		err             error
	}
	done := make(chan answered, 1)
	go func() {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+host+"/v1/handoff", nil)
		if err != nil {
			done <- answered{err: err}
			return
		}
		request.Header.Set("Authorization", "Bearer "+grant.placeholder)
		answer, err := client.Do(request)
		if err != nil {
			done <- answered{err: err}
			return
		}
		defer answer.Body.Close()
		_, err = io.Copy(io.Discard, answer.Body)
		done <- answered{answer.StatusCode, answer.Header.Get("Cipher-Proxy-Code"), answer.Header.Get("Cipher-Proxy-Forwarded"), err}
	}()
	var early answered
	held := testwait.Until(t, "the Airlock to dial the origin, or the call to answer", func() (net.Conn, bool) {
		select {
		case conn := <-dialed:
			return conn, true
		case early = <-done:
			return nil, true
		default:
			return nil, false
		}
	})
	if held == nil {
		t.Fatalf("the call answered %d %s, forwarded %q, error %v before the Airlock dialed the origin; want it to reach the dial", early.status, early.code, early.forwarded, early.err)
	}
	t.Cleanup(func() { held.Close() })
	db := connectToBroker(t, b.databaseURL)
	writer, err := db.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Rollback(context.Background()) })
	if _, err := writer.Exec(t.Context(), `select 1 from grants where id=$1 for update`, grant.id); err != nil {
		t.Fatalf("take the grant's row for update: %v", err)
	}
	origin, err := net.Dial("tcp", upstream.Addr())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { origin.Close() })
	go func() { _, _ = io.Copy(origin, held) }()
	go func() { _, _ = io.Copy(held, origin) }()
	monitor := connectToBroker(t, b.databaseURL)
	pid := int32(writer.Conn().PgConn().PID())
	waiting := testwait.Until(t, "the handoff to wait behind the writer of the grant's row, or the call to answer", func() ([]string, bool) {
		select {
		case early = <-done:
			return nil, true
		default:
		}
		var queries []string
		if err := monitor.QueryRow(t.Context(), `select coalesce(array_agg(query), '{}') from pg_stat_activity where $1 = any(pg_blocking_pids(pid))`, pid).Scan(&queries); err != nil {
			t.Fatalf("read the backends waiting behind the writer: %v", err)
		}
		return queries, slices.Contains(queries, `select 1 from grants where id=$1 for share`)
	})
	if waiting == nil {
		t.Fatalf("the call answered %d %s, forwarded %q, error %v while the writer held its grant's row after the dial; want it to wait behind that writer",
			early.status, early.code, early.forwarded, early.err)
	}
	replacement := b.live
	replacement.podUID = "replacement-pod-uid"
	b.state.Store(&replacement)
	if err := writer.Rollback(t.Context()); err != nil {
		t.Fatalf("roll the writer back: %v", err)
	}
	got := testwait.Receive(t, "the call that waited behind the writer", done)
	if seen := upstream.Requests(); len(seen) != 0 {
		t.Fatalf("the origin was sent %d request(s) once the Pod was replaced while the handoff waited behind the writer; want none", len(seen))
	}
	if got.err != nil || got.status != http.StatusForbidden || got.code != "MANAGED_POD_UNVERIFIED" || got.forwarded != "false" {
		t.Fatalf("the call answered %d %s, forwarded %q, error %v; want proxy 403 MANAGED_POD_UNVERIFIED, not forwarded", got.status, got.code, got.forwarded, got.err)
	}
}

func TestAPersonsPodActsForItsOwnerWithNoEntry(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	central := oidctest.New(t)
	centralKey := central.PublishKey(t, "central-cluster-key")
	elsewhere := oidctest.New(t)
	elsewhereKey := elsewhere.PublishKey(t, "elsewhere-cluster-key")
	store := &requesterStore{
		path: filepath.Join(t.TempDir(), "memory-secrets.json"),
		rows: []memory.Secret{
			requesterRow(personPodSecret, personPodPerson, policy.TierAgent, personPodSecretValue, nil),
			requesterRow(podPersonHumanSecret, personPodPerson, policy.TierHuman, "ada-human-token-value", nil),
		},
	}
	store.write(t)
	cli := buildAgentSecrets(t)
	google := startFakeGoogle(t)
	cluster := podpersontest.New()
	apiURL := cluster.Serve(t, requesterMintedToken)

	binary, giveUp := brokerGivingUp(t)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: append([]string{
		giveUp,
		"BROKER_DATABASE_URL=" + databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + store.path,
		"BROKER_K8S_OIDC_ISSUER=" + podPersonElsewhere + "=" + elsewhere.URL() + "," + podPersonCluster + "=" + central.URL(),
		"BROKER_K8S_OIDC_AUDIENCE=" + personPodAudience,
		"BROKER_PERSON_ROSTER_GROUPS=engineering=" + podPersonEngineering + " research=" + podPersonResearch,
		"BROKER_PERSON_POD_ISSUER=" + podPersonCluster,
		"BROKER_PERSON_POD_API=" + apiURL,
		"BROKER_PERSON_POD_ACCOUNT=" + podPersonClusterReader,
		"BROKER_PERSON_DOMAIN=example.com",
		"BROKER_DIRECTORY_ACCOUNT=" + podPersonGroupReader,
		"BROKER_DIRECTORY_URL=" + startPodPersonDirectory(t),
		"BROKER_EXCHANGE_K8S_AUDIENCE=" + exchangeAudience,
		"BROKER_EXCHANGE_K8S_ISSUER=" + podPersonCluster,
		"BROKER_API_ACCOUNTS=dispatch=" + podPersonAPIAccount + "=" + podPersonCluster,
	}, google.env()...)})
	base := "http://" + broker.Addr
	if refused := recordsWith(broker.Boot, policy.RefusedMessage, nil); len(refused) != 0 {
		t.Fatalf("the broker refused a secret at boot, %v; it must serve ada's two secrets:\n%s", refused, broker.Boot)
	}

	enrol := func(session requesterSession, issuer *oidctest.Issuer, key *oidctest.Key, account, podName string, labels map[string]string) (requesterSession, int, string) {
		t.Helper()
		claims := issuer.Claims(account, personPodAudience)
		claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"name": podName, "uid": session.runtimeID}}
		token := issuer.Mint(t, key, claims)
		if labels != nil {
			namespace := strings.Split(account, ":")[2]
			cluster.AddPod(token, account, namespace, podName, session.runtimeID, labels, personPodAudience)
		}
		tokenFile := filepath.Join(t.TempDir(), session.runtimeID+"-token")
		writeWhole(t, tokenFile, token)
		session.keyDir = filepath.Join(t.TempDir(), session.runtimeID)
		code, stdout, stderr := session.run(t, cli, base, "enroll", "--pod", "--pod-token-file", tokenFile, "--out", session.keyDir)
		session.enrollmentID = strings.TrimSpace(stdout)
		return session, code, stderr
	}

	t.Log("--- ada's pod: engineering's account, labelled ada, with a token of the cluster, enrols with no --service")
	adaPod, code, stderr := enrol(requesterSession{name: "ada-pod", runtimeID: "ada-pod-uid", person: personPodPerson}, central, centralKey, podPersonAccount, "ada-agent-0", podpersontest.Owned("ada"))
	if code != 0 || adaPod.enrollmentID == "" {
		t.Fatalf("agent-secrets enroll --pod as ada's pod exited %d, want 0 and the enrollment id on stdout\nstderr: %s", code, stderr)
	}
	code, stdout, stderr := adaPod.run(t, cli, base, "self")
	if operator := cliField(t, stdout, "operator"); code != 0 || operator != personPodPerson {
		t.Fatalf("agent-secrets self as ada's pod exited %d with operator %q, want 0 and %s: the pod's owner label names ada\nstderr: %s", code, operator, personPodPerson, stderr)
	}
	if reviews, reads := cluster.Calls(); reviews < 2 || reads < 2 {
		t.Fatalf("the cluster answered %d TokenReviews and %d pod reads, want at least two of each: the login and the enrolment each ask it", reviews, reads)
	}
	wantMints := []string{
		"/v1/projects/-/serviceAccounts/" + podPersonClusterReader + ":generateAccessToken",
		"/v1/projects/-/serviceAccounts/" + podPersonGroupReader + ":generateAccessToken",
	}
	for _, want := range wantMints {
		if !slices.Contains(google.mints(), want) {
			t.Fatalf("the broker minted at %v, want %s among them", google.mints(), want)
		}
	}
	wantScopes := []string{"https://www.googleapis.com/auth/cloud-platform", "https://www.googleapis.com/auth/userinfo.email"}
	for _, mint := range google.mintRequests() {
		if mint.path == wantMints[0] && !slices.Equal(mint.scopes, wantScopes) {
			t.Fatalf("the cluster account's mint asked for scopes %v, want exactly %v", mint.scopes, wantScopes)
		}
	}

	t.Log("--- ada's pod is granted ada's agent-tier secret at once")
	code, stdout, stderr = adaPod.run(t, cli, base, "request", personPodSecret, "--reason", "test")
	if state := cliField(t, stdout, "state"); code != 0 || state != "granted" {
		t.Fatalf("agent-secrets request %s as ada's pod exited %d with state %q, want 0 and granted: the pod acts as ada, and ada's own agent-tier secret needs no approval\nstdout: %s\nstderr: %s",
			personPodSecret, code, state, stdout, stderr)
	}

	t.Log("--- ada's pod waits for ada's approval of ada's human-tier secret")
	code, stdout, stderr = adaPod.run(t, cli, base, "request", podPersonHumanSecret, "--reason", "test")
	if state := cliField(t, stdout, "state"); code != cliExitPending || state != "pending" {
		t.Fatalf("agent-secrets request %s as ada's pod exited %d with state %q, want %d and pending: a human-tier secret waits for its person\nstdout: %s\nstderr: %s",
			podPersonHumanSecret, code, state, cliExitPending, stdout, stderr)
	}
	if want := "waiting for " + personPodPerson + " to approve it"; !strings.Contains(stdout, want) {
		t.Fatalf("ada's pending request does not wait on %s; want %q in:\n%s", personPodPerson, want, stdout)
	}

	t.Log("--- ada's pod trades its projected token for a Dispatch token that acts as ada")
	live := newLiveBroker(broker.Addr, proofKey(t))
	tradeClaims := central.Claims(podPersonAccount, exchangeAudience)
	tradeClaims["kubernetes.io"] = map[string]any{"pod": map[string]any{"name": "ada-agent-0", "uid": adaPod.runtimeID}}
	tradeToken := central.Mint(t, centralKey, tradeClaims)
	cluster.AddPod(tradeToken, podPersonAccount, "engineering", "ada-agent-0", adaPod.runtimeID, podpersontest.Owned("ada"), exchangeAudience)
	status, traded := live.post(t, live.dpop, "/v1/oauth/token", exchangeForm(tradeToken, "ada-pod-session"), "")
	access, _ := traded["access_token"].(string)
	if status != http.StatusOK || access == "" {
		t.Fatalf("ada's pod traded its projected token = %d %v, want 200 and an access token", status, traded)
	}
	apiClaims := central.Claims(podPersonAPIAccount, personPodAudience)
	answer := live.introspected(t, access, central.Mint(t, centralKey, apiClaims))
	if answer.Person != personPodPerson || answer.ProjectScope != oauthwire.ProjectScopePerson || !answer.PersonPod || answer.Session != "ada-pod-session" {
		t.Fatalf("ada's pod's Dispatch token introspects as %+v, want person %s, the person scope, the person-pod mark and the session it traded under",
			answer, personPodPerson)
	}

	for _, refused := range []struct {
		name, account, runtimeID, code string
		issuer                         *oidctest.Issuer
		key                            *oidctest.Key
		labels                         map[string]string
	}{
		{"engineering's account with a token of the other cluster", podPersonAccount, "other-cluster-uid", "ACCOUNT_NOT_LISTED", elsewhere, elsewhereKey, podpersontest.Owned("ada")},
		{"an account of a namespace no roster names", "system:serviceaccount:legion:agent-session", "other-namespace-uid", "ACCOUNT_NOT_LISTED", central, centralKey, podpersontest.Owned("ada")},
		{"another account of engineering", "system:serviceaccount:engineering:fans", "other-account-uid", "ACCOUNT_NOT_LISTED", central, centralKey, podpersontest.Owned("ada")},
		{"a pod labelled carol, whom no roster lists", podPersonAccount, "carol-pod-uid", "PERSON_NOT_ENTITLED", central, centralKey, podpersontest.Owned("carol")},
		{"an unlabelled pod", podPersonAccount, "unlabelled-pod-uid", "POD_UNOWNED", central, centralKey, map[string]string{"app": "agent"}},
		{"a pod the cluster no longer holds", podPersonAccount, "gone-pod-uid", "TOKEN_INVALID", central, centralKey, nil},
	} {
		t.Log("--- the negative control: " + refused.name)
		pod, code, stderr := enrol(requesterSession{name: refused.runtimeID, runtimeID: refused.runtimeID, service: "no service"}, refused.issuer, refused.key, refused.account, refused.runtimeID, refused.labels)
		if code == 0 || pod.enrollmentID != "" || !strings.Contains(stderr, refused.code) {
			t.Fatalf("agent-secrets enroll --pod as %s exited %d with enrollment %q, want a refusal %s\nstderr: %s",
				refused.name, code, pod.enrollmentID, refused.code, stderr)
		}
	}
}

func TestEngineeringRolePodEnrollment(t *testing.T) {
	t.Parallel()
	const (
		api        = "launch.example.com/v1"
		requestID  = "ee40e4be-358f-45ce-8bcc-ba8d84d4d73f"
		requestUID = "920c0267-ee57-4a65-a8d3-052d4dde3bd8"
		workloadID = "e5353360-f1b6-4ea4-aa06-2976abeac67d"
		name       = "agent-session-" + workloadID
		sessionID  = "03853bd7-f61f-48c0-a2f0-89ce959ee458"
		podUID     = "engineering-pod-uid"
		sandboxUID = "engineering-sandbox-uid"
		accountUID = "fixture-engineering-account-uid"
		generation = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	)
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "worker-key")
	checkoutToken := mintNamedPodToken(t, issuer, key, podPersonAccount, personPodAudience, podUID, name)
	recordedToken := mintNamedPodToken(t, issuer, key, podPersonAccount, exchangeAudience, podUID, name)
	type launchState struct {
		mode, generation, liveGeneration, podUID, sandboxUID, requestUID, recorded, accountUID string
		missingRequest                                                                         bool
	}
	live := launchState{mode: "engineering-role", generation: generation, liveGeneration: generation,
		podUID: podUID, sandboxUID: sandboxUID, requestUID: requestUID, recorded: sessionID, accountUID: accountUID}
	var state atomic.Pointer[launchState]
	state.Store(&live)
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+requesterMintedToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		x := state.Load()
		marks := map[string]string{"agent-session/launch-mode": x.mode, "agent-session/launch-request": requestID,
			"agent-session/launch-request-uid": requestUID, "agent-session/launch-generation": x.generation}
		metadata := func(name, uid string) map[string]any {
			return map[string]any{"name": name, "namespace": "engineering", "uid": uid}
		}
		encode := func(version, kind string, meta map[string]any, extra map[string]any) {
			extra["apiVersion"], extra["kind"], extra["metadata"] = version, kind, meta
			_ = json.NewEncoder(w).Encode(extra)
		}
		switch r.URL.Path {
		case "/apis/authentication.k8s.io/v1/tokenreviews":
			var review struct {
				Spec struct {
					Token     string   `json:"token"`
					Audiences []string `json:"audiences"`
				} `json:"spec"`
			}
			if err := json.NewDecoder(r.Body).Decode(&review); r.Method != http.MethodPost || err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			audience := map[string]string{checkoutToken: personPodAudience, recordedToken: exchangeAudience}[review.Spec.Token]
			encode("authentication.k8s.io/v1", "TokenReview", nil, map[string]any{"status": map[string]any{
				"authenticated": audience != "" && slices.Contains(review.Spec.Audiences, audience),
				"audiences":     []string{audience},
				"user": map[string]any{"username": podPersonAccount, "uid": x.accountUID, "extra": map[string][]string{
					"authentication.kubernetes.io/pod-name": {name}, "authentication.kubernetes.io/pod-uid": {podUID},
				}},
			}})
		case "/api/v1/namespaces/engineering/pods/" + name:
			meta := metadata(name, x.podUID)
			marks["agent-session/omp-session"] = x.recorded
			meta["annotations"] = marks
			meta["ownerReferences"] = []podperson.OwnerReference{{APIVersion: podperson.SandboxAPIVersion, Kind: podperson.SandboxKind,
				Name: name, UID: sandboxUID, Controller: true}}
			encode("v1", "Pod", meta, map[string]any{"status": map[string]string{"phase": "Pending"}})
		case "/apis/" + podperson.SandboxAPIVersion + "/namespaces/engineering/sandboxes/" + name:
			meta := metadata(name, x.sandboxUID)
			marks["agent-session/recorded-session"] = sessionID
			meta["annotations"] = marks
			meta["ownerReferences"] = []podperson.OwnerReference{{APIVersion: api, Kind: "EngineeringLaunch",
				Name: requestID, UID: requestUID, Controller: true}}
			encode(podperson.SandboxAPIVersion, podperson.SandboxKind, meta, map[string]any{"spec": map[string]any{
				"podTemplate": map[string]any{"metadata": map[string]any{"annotations": marks}},
			}})
		case "/apis/" + api + "/namespaces/engineering/engineeringlaunches/" + requestID:
			if x.missingRequest {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"kind":"Status","reason":"NotFound"}`))
				return
			}
			encode(api, "EngineeringLaunch", metadata(requestID, x.requestUID), map[string]any{
				"spec":   map[string]string{"generation": generation},
				"status": map[string]string{"state": "Pending", "workloadId": workloadID, "podUid": podUID, "sandboxUid": sandboxUID},
			})
		case "/api/v1/namespaces/engineering/configmaps/engineering-session-launch":
			encode("v1", "ConfigMap", metadata("engineering-session-launch", "release-marker-uid"), map[string]any{
				"data": map[string]string{"generation": x.liveGeneration},
			})
		default:
			t.Errorf("unexpected Engineering worker request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(worker.Close)
	settings, err := json.Marshal(map[string]podperson.ManagedSettings{podPersonCluster: {
		API: worker.URL, Audience: personPodAudience, Namespaces: []string{"engineering"},
		NamePrefix: "test-", ClassAnnotation: "example.com/class", OwnerAnnotation: "example.com/owner", LauncherAnnotation: "example.com/launcher",
		Engineering: &podperson.EngineeringSettings{
			LaunchAPI: api, ReleaseConfig: "engineering-session-launch", ExchangeAudience: exchangeAudience,
			ServiceAccountUID: accountUID,
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	github, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(github.Close)
	const checkoutHost = "github.com"
	const checkoutPath = "/acme-org/checkout.git/info/refs"
	const checkoutTokenValue = "ghs_fixture_engineering_checkout"
	const checkoutScopedTokenValue = checkoutTokenValue + "_checkout"
	const checkoutResponse = "001e# service=git-upload-pack\n0000"
	github.AnswerWith(proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{
		Installations: map[string]int64{"acme-org": 7}, Repositories: map[string][]string{"acme-org": {"checkout"}},
		Token: checkoutTokenValue,
	}).Answer)
	origin, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Hosts: []string{checkoutHost}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(origin.Close)
	origin.AnswerWith(func(w http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
		if seen.Method != http.MethodGet || seen.Path != checkoutPath || r.URL.Query().Get("service") != "git-upload-pack" {
			w.WriteHeader(http.StatusNotFound)
			return true
		}
		if seen.Header.Get("Authorization") != "Bearer "+checkoutScopedTokenValue {
			w.WriteHeader(http.StatusUnauthorized)
			return true
		}
		w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
		_, _ = w.Write([]byte(checkoutResponse))
		return true
	})
	dir := t.TempDir()
	upstreamCA := filepath.Join(dir, "upstream-ca.pem")
	writeWhole(t, upstreamCA, string(origin.Authority().CertificatePEM()))
	releaseCA, err := proxyrulestest.NewAuthority("Engineering fixture Airlock release CA")
	if err != nil {
		t.Fatal(err)
	}
	certFile, keyFile, err := releaseCA.WriteFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	leaf, leafPEM, err := releaseCA.Leaf([]string{"localhost"})
	if err != nil {
		t.Fatal(err)
	}
	leafKeyDER, err := x509.MarshalPKCS8PrivateKey(leaf.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	listenerCert, listenerKey := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	writeWhole(t, listenerCert, string(leafPEM))
	writeWhole(t, listenerKey, string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: leafKeyDER})))
	secrets := &requesterStore{path: filepath.Join(t.TempDir(), "memory-secrets.json"), rows: []memory.Secret{
		requesterRow("CHECKOUT_APP", policy.OwnerShared, policy.TierAgent, policytest.TypeValue(policy.TypeGitHubApp), map[string]string{
			policy.TagType: policy.TypeGitHubApp, policy.TagGitHubOwners: "acme-org",
		}),
	}}
	secrets.write(t)
	profiles := profilesFile(t, `{"profiles":[
		{"name":"GITHUB_READ","source":"CHECKOUT_APP","tier":"agent",
		 "github":{"accounts":["acme-org"],"permissions":{"contents":"read","metadata":"read"},"value":"token"},
		 "proxy":{"hosts":["github.com"],"headers":["Authorization"]}},
		{"name":"GITHUB_ADMIN_READ","source":"CHECKOUT_APP","github":{"accounts":["acme-org"],"permissions":{"contents":"read","metadata":"read"},"value":"token"}}
	]}`)
	binary, giveUp := brokerGivingUp(t)
	databaseURL := storetest.URL(t)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: append([]string{
		giveUp, "BROKER_DATABASE_URL=" + databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0", "BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory", "BROKER_MEMORY_SECRETS_FILE=" + secrets.path,
		"BROKER_K8S_OIDC_ISSUER=" + podPersonCluster + "=" + issuer.URL(),
		"BROKER_K8S_OIDC_AUDIENCE=" + personPodAudience,
		"BROKER_PERSON_ROSTER_GROUPS=engineering=" + podPersonEngineering,
		"BROKER_PERSON_POD_ISSUER=" + podPersonCluster, "BROKER_PERSON_POD_API=" + worker.URL,
		"BROKER_PERSON_POD_ACCOUNT=" + podPersonClusterReader, "BROKER_PERSON_DOMAIN=example.com",
		"BROKER_DIRECTORY_ACCOUNT=" + podPersonGroupReader, "BROKER_DIRECTORY_URL=" + startPodPersonDirectory(t),
		"BROKER_MANAGED_PERSON_PODS=" + string(settings),
		"BROKER_PROFILES_FILE=" + profiles, "BROKER_AIRLOCK_TEST_GITHUB_API_BASE=" + github.URL(),
		"BROKER_AIRLOCK_PROXY_URL=http://127.0.0.1:13381", "BROKER_AIRLOCK_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_AIRLOCK_TLS_LISTEN_ADDR=127.0.0.1:0", "BROKER_AIRLOCK_TLS_CERT_FILE=" + listenerCert,
		"BROKER_AIRLOCK_TLS_KEY_FILE=" + listenerKey, "BROKER_AIRLOCK_CA_CERT_FILE=" + certFile,
		"BROKER_AIRLOCK_CA_KEY_FILE=" + keyFile, "BROKER_AIRLOCK_TEST_UPSTREAM_CA_FILE=" + upstreamCA,
		"BROKER_AIRLOCK_TEST_RESOLVE=" + checkoutHost + "=" + origin.Addr(), "BROKER_AIRLOCK_TEST_DIAL_ALLOW=" + checkoutHost + ":443",
		"BROKER_EXCHANGE_K8S_AUDIENCE=" + exchangeAudience, "BROKER_EXCHANGE_K8S_ISSUER=" + podPersonCluster,
	}, startFakeGoogle(t).env()...)})
	base, cli := "http://"+broker.Addr, buildAgentSecrets(t)
	tokenFile, keyDir := filepath.Join(t.TempDir(), "checkout-token"), filepath.Join(t.TempDir(), "keys")
	writeWhole(t, tokenFile, checkoutToken)
	listener := broker.AwaitRecord(t, "airlock TLS proxy listening", nil)
	addr, _ := listener["addr"].(string)
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("read the fixture TLS listener port: %v", err)
	}
	proxyURL := "https://" + net.JoinHostPort("localhost", port)
	runWithProxy := func(t *testing.T, proxy string, args ...string) (int, string, string) {
		t.Helper()
		env := slices.DeleteFunc(agentSecretsEnv(base, keyDir), func(entry string) bool {
			name, _, _ := strings.Cut(entry, "=")
			return name == "CIPHER_AIRLOCK_TLS_URL" || strings.HasSuffix(strings.ToLower(name), "_proxy")
		})
		result := runAtStart(t, "agent-secrets "+strings.Join(args, " "), cli,
			append(env, "AGENT_SECRETS_POD_PROOF_TOKEN_FILE="+tokenFile, "CIPHER_AIRLOCK_TLS_URL="+proxy), args...)
		return result.exit, result.stdout, result.stderr
	}
	run := func(args ...string) (int, string, string) {
		t.Helper()
		return runWithProxy(t, proxyURL, args...)
	}
	args := []string{"enroll", "--pod", "--pod-token-file", tokenFile, "--out", keyDir}
	if code, stdout, stderr := run(append(slices.Clone(args), "--service", "fixture-launcher")...); code == 0 ||
		strings.TrimSpace(stdout) != "" || !strings.Contains(stderr, "ACCOUNT_NOT_LISTED") {
		t.Fatalf("the role Pod asked for a different service: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	code, stdout, stderr := run(args...)
	id := strings.TrimSpace(stdout)
	if code != 0 || id == "" {
		t.Fatalf("Engineering role enrollment exited %d with stdout %q and stderr %q", code, stdout, stderr)
	}
	db := connectToBroker(t, databaseURL)
	var matches bool
	if err := db.QueryRow(t.Context(), `select operator is null and session_id=$2 and
		managed_recipient->'engineering'->>'generation'=$3 and managed_recipient->'engineering'->>'service_account_uid'=$4
		from enrollments where id=$1`, id, sessionID, generation, accountUID).Scan(&matches); err != nil || !matches {
		t.Fatalf("Engineering role enrollment bound without a person = %t, error %v", matches, err)
	}
	if code, stdout, stderr := run(args...); code != 0 || strings.TrimSpace(stdout) != id {
		t.Fatalf("Engineering role renewal exited %d with stdout %q and stderr %q", code, stdout, stderr)
	}
	if code, _, stderr := run("GITHUB_ADMIN_READ", "--target", "acme-org/checkout", "--", "true"); code == 0 || !strings.Contains(stderr, "PROFILE_REFUSED") {
		t.Fatalf("Engineering role adjacent profile exited %d with stderr %q; want PROFILE_REFUSED", code, stderr)
	}
	code, stdout, stderr = run("request", "GITHUB_READ", "--json", "--reason", "fixture checkout")
	b := podBroker{t: t, base: base}
	var grant requestReply
	if code != 0 {
		t.Fatalf("Engineering role checkout grant exited %d with stdout %q and stderr %q", code, stdout, stderr)
	}
	b.decode([]byte(stdout), &grant)
	if grant.State != "granted" || grant.GrantID == nil {
		t.Fatalf("Engineering role checkout request = %s; want a grant", stdout)
	}
	const checkoutStarted = "fixture checkout command started"
	checkout := []string{"GITHUB_READ=FIXTURE_TOKEN", "--target", "acme-org/checkout", "--", "sh", "-c",
		`printf "%s\n" "$1" >&2; test -n "$HTTPS_PROXY" && exec curl --disable --fail --silent --max-time 15 --noproxy "" --proxy "$HTTPS_PROXY" -H "Authorization: Bearer $FIXTURE_TOKEN" "$2"`,
		"checkout", checkoutStarted, "https://" + checkoutHost + checkoutPath + "?service=git-upload-pack"}
	t.Run("proxied checkout needs the TLS route", func(t *testing.T) {
		code, _, stderr := runWithProxy(t, "", checkout...)
		if code == 0 || !strings.Contains(stderr, "CIPHER_AIRLOCK_TLS_URL") || strings.Contains(stderr, checkoutStarted) || len(origin.Requests()) != 0 {
			t.Fatalf("checkout without its TLS route exited %d; want refusal before running the command", code)
		}
	})
	t.Run("proxied checkout with current Pod proof", func(t *testing.T) {
		code, stdout, stderr := runWithProxy(t, proxyURL, checkout...)
		seen := origin.Requests()
		if code != 0 || stdout != checkoutResponse || !strings.Contains(stderr, checkoutStarted) || len(seen) != 1 {
			t.Fatalf("proxied checkout exited %d and reached GitHub %d times; want one ref advertisement", code, len(seen))
		}
		header := seen[0].Header
		if !slices.Equal(header.Values("Authorization"), []string{"Bearer " + checkoutScopedTokenValue}) ||
			len(header.Values("Proxy-Authorization")) != 0 || len(header.Values(oauthwire.ManagedPodProofHeader)) != 0 || len(header.Values("Cookie")) != 0 {
			t.Fatal("checkout origin did not receive only the minted provider credential")
		}
	})
	if !slices.ContainsFunc(github.Requests(), func(r proxyrulestest.Request) bool {
		return r.Method == http.MethodPost && strings.HasSuffix(r.Path, "/access_tokens")
	}) {
		t.Fatal("Engineering role checkout did not mint an installation token")
	}
	url := "/v1/grants/" + *grant.GrantID + "/values"
	code, stdout, stderr = run("sign", "--method", http.MethodPost, "--url", base+url)
	if code != 0 {
		t.Fatalf("signing the role release exited %d with stderr %q", code, stderr)
	}
	if status, body := b.post(url, map[string]string{"Proof": strings.TrimSpace(stdout)}, nil); status != http.StatusForbidden ||
		!strings.Contains(string(body), "MANAGED_POD_PROOF_REQUIRED") {
		t.Fatalf("Engineering role release without current proof returned %d %s", status, body)
	}
	brokerClient := newLiveBroker(broker.Addr, proofKey(t))
	if status, body := brokerClient.exchange(t, exchangeForm(recordedToken, sessionID)); status != http.StatusOK || body["access_token"] == nil {
		t.Fatalf("Engineering role recorded exchange returned %d; want an access token", status)
	}
	if status, _ := brokerClient.exchange(t, exchangeForm(recordedToken, workloadID)); status == http.StatusOK {
		t.Fatal("the recorded exchange accepted a session other than the Watch assignment")
	}
	if status, _ := brokerClient.exchange(t, exchangeForm(checkoutToken, sessionID)); status == http.StatusOK {
		t.Fatal("the checkout audience could exchange for a recorded agent credential")
	}
	for _, mutation := range []struct {
		name   string
		change func(*launchState)
	}{
		{"mode", func(s *launchState) { s.mode = "personal" }},
		{"same-name Pod replacement", func(s *launchState) { s.podUID = "replacement-pod" }},
		{"same-name Sandbox replacement", func(s *launchState) { s.sandboxUID = "replacement-sandbox" }},
		{"request UID", func(s *launchState) { s.requestUID = "549e2b4b-bb02-4181-8410-4cdbbb7b70b0" }},
		{"release generation", func(s *launchState) { s.liveGeneration = "release-2" }},
		{"recorded assignment", func(s *launchState) { s.recorded = "fff74f78-cb37-4c7f-867a-e70877b13bec" }},
		{"missing recorded assignment", func(s *launchState) { s.recorded = "" }},
		{"same-name ServiceAccount replacement", func(s *launchState) { s.accountUID = "replacement-account-uid" }},
		{"missing ServiceAccount UID", func(s *launchState) { s.accountUID = "" }},
		{"removed request", func(s *launchState) { s.missingRequest = true }},
	} {
		t.Run(mutation.name, func(t *testing.T) {
			changed := live
			mutation.change(&changed)
			state.Store(&changed)
			defer state.Store(&live)
			if changed.accountUID != live.accountUID {
				login := managedPersonPodBroker{podBroker: b}
				if by, status, answer := login.managedLogin(checkoutToken); status != http.StatusForbidden ||
					by.credentialID != "" || !strings.Contains(string(answer), "MANAGED_POD_UNVERIFIED") {
					t.Fatalf("role login after ServiceAccount replacement returned %d; want MANAGED_POD_UNVERIFIED", status)
				}
			}
			if changed.accountUID != live.accountUID || changed.recorded != live.recorded {
				if status, answer := brokerClient.exchange(t, exchangeForm(recordedToken, sessionID)); status != http.StatusBadRequest || answer["access_token"] != nil {
					t.Fatalf("role exchange after %s returned %d; want 400 with no token", mutation.name, status)
				}
			}
			for _, path := range []string{url, "/v1/enrollments/" + id + "/renew"} {
				code, proof, stderr := run("sign", "--method", http.MethodPost, "--url", base+path)
				if code != 0 {
					t.Fatalf("signing %s exited %d with stderr %q", path, code, stderr)
				}
				header := map[string]string{"Proof": strings.TrimSpace(proof), oauthwire.ManagedPodProofHeader: checkoutToken}
				var body any
				if strings.HasSuffix(path, "/renew") {
					body = map[string]string{"pod_token": checkoutToken}
				}
				status, answer := b.post(path, header, body)
				if status != http.StatusForbidden ||
					(changed.accountUID != live.accountUID && !strings.Contains(string(answer), "MANAGED_POD_UNVERIFIED")) {
					t.Fatalf("%s after %s returned %d; want a refusal", path, mutation.name, status)
				}
			}
		})
	}
}

func TestManagedPersonPodStopsBeforeProviderMint(t *testing.T) {
	t.Parallel()
	const source = "RECIPIENT_APP"
	const name = "RECIPIENT_APP_TOKEN"
	github, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(github.Close)
	stand := proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{
		Installations: map[string]int64{"acme-org": 7}, DistinctTokens: true,
	})
	github.AnswerWith(stand.Answer)
	b := startManagedPersonPodBroker(t, []memory.Secret{
		requesterRow(source, policy.OwnerShared, policy.TierAgent, policytest.TypeValue(policy.TypeGitHubApp), map[string]string{
			policy.TagType: policy.TypeGitHubApp, policy.TagGitHubOwners: "acme-org",
		}),
	}, "BROKER_AIRLOCK_TEST_GITHUB_API_BASE="+github.URL(),
		"BROKER_PROFILES_FILE="+profilesFile(t, policytest.ProfilesFile(
			`{"name":"RECIPIENT_APP_TOKEN","source":"RECIPIENT_APP","tier":"agent","github":{"accounts":["acme-org"],"permissions":{"contents":"read","metadata":"read"},"value":"token"}}`)))
	pod := b.enrol(b.oldToken, b.live.podUID)
	granted := b.askWithPodProof(pod, name, b.oldToken)
	if granted.State != "granted" || granted.GrantID == nil {
		t.Fatal("request for the installation token did not grant")
	}

	replacement := b.live
	replacement.podUID = "replacement-pod-uid"
	var replaced atomic.Bool
	github.AnswerWith(func(w http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
		if seen.Method == http.MethodGet && seen.Path == "/app/installations" {
			b.state.Store(&replacement)
			replaced.Store(true)
		}
		return stand.Answer(w, r, seen)
	})
	before := len(github.Requests())
	status, body := b.release(pod.key, pod.enrollmentID, *granted.GrantID, b.oldToken)
	if !replaced.Load() {
		t.Fatalf("the release never reached the installation lookup before the recipient change (HTTP %d)", status)
	}
	var mints int
	for _, seen := range github.Requests()[before:] {
		if seen.Method == http.MethodPost && seen.Path == "/app/installations/7/access_tokens" {
			mints++
		}
	}
	if mints != 0 {
		t.Errorf("the provider received %d installation-token mint requests after the recipient changed, want zero", mints)
	}
	var refusal struct {
		Code    string          `json:"code"`
		Airlock json.RawMessage `json:"airlock"`
		Values  json.RawMessage `json:"values"`
	}
	b.decode(body, &refusal)
	if status != http.StatusForbidden || refusal.Code != "MANAGED_POD_UNVERIFIED" || refusal.Airlock != nil || refusal.Values != nil {
		t.Errorf("release answered HTTP %d %s, want 403 MANAGED_POD_UNVERIFIED with no credential", status, refusal.Code)
	}
	var used int
	db := connectToBroker(t, b.databaseURL)
	if err := db.QueryRow(t.Context(), `select count(*) from audit where kind='grant.used' and grant_id=$1`, *granted.GrantID).Scan(&used); err != nil || used != 0 {
		t.Errorf("refused release recorded %d grant.used rows, query error %v, want zero", used, err)
	}
}
