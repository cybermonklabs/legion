package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest/podclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/enroll"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ordinarygrade"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/roundtrip"
)

// A migration, pod_migration and owner_migration,
// takes the same configured-installer check over HTTP as a dedicated launch: the installer's pod
// and the installer's own session admit it, and the writer, a pod that acts for another person, a
// pod of an account no setting maps, a machine's session (as an experiment pod's is) and a pod of
// the installer's account that acts for no person are 403 install_unverified before any GitHub
// read, though GitHub would confirm each request in full, and store nothing. The installer's own
// migrations on the same GitHub fixture are the control: they show the fixture confirms a
// migration. Every name and address here is invented.
func TestOrdinaryGradeMigrationAdmissionTakesTheConfiguredInstallerCheck(t *testing.T) {
	t.Parallel()
	const (
		installs     = "/v1/linux/ordinary/installs"
		issuer       = "https://issuer.example.invalid"
		service      = "example-writer"
		account      = "system:serviceaccount:example:writer"
		installer    = "system:serviceaccount:example:installer"
		another      = "system:serviceaccount:example:another"
		operator     = "operator@example.com"
		otherPerson  = "another@example.com"
		work         = "example/grader/.github/workflows/grade.yml"
		tag          = "refs/tags/reviewed"
		secretPrefix = "example/agent-secrets/"
		appSecret    = "EXAMPLE_ORDINARY_APP"
		appSlug      = "example-ordinary-app"
	)
	st := storetest.Open(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	before, after, caller := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	pushedAt := now.Add(-time.Minute).Format(time.RFC3339)
	path := filepath.Join(t.TempDir(), "ordinary-grade.json")
	deployment := fmt.Sprintf(`{
		"writer": {"service": %q, "issuer": %q, "subject": %q},
		"github_installation_id": 123,
		"github_owner": "example",
		"github_app_secret": %q,
		"protected_workflow": %q,
		"protected_workflow_ref": %q,
		"publication_bucket": "example-copies",
		"shared_layout_repository": "example/shared-grades",
		"installers": [{"operator": %q}]
	}`, service, issuer, account, appSecret, work, tag, operator)
	if err := os.WriteFile(path, []byte(deployment), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		"BROKER_DATABASE_URL":               st.Pool.Config().ConnString(),
		"BROKER_PUBLIC_URL":                 "https://broker.example.invalid",
		"BROKER_MACHINE_LOGIN_URL":          "https://dispatch.example.invalid/credentials/machine",
		"BROKER_SECRETS_STORE":              "memory",
		"BROKER_SECRETS_PREFIX":             secretPrefix,
		"BROKER_MEMORY_SECRETS_FILE":        emptyMemoryFile(t),
		"BROKER_SIGNIN":                     "off",
		"BROKER_K8S_OIDC_ISSUER":            issuer,
		"BROKER_K8S_OIDC_AUDIENCE":          "example-broker",
		"BROKER_SERVICES":                   service + "=" + account,
		"BROKER_ORDINARY_GRADE_CONFIG_FILE": path,
	}
	cfg, err := config.Load(func(name string) string { return env[name] })
	if err != nil {
		t.Fatal(err)
	}
	modes := []ordinarygrade.InstallMode{ordinarygrade.InstallPodMigration, ordinarygrade.InstallOwnerMigration}
	sessions := []string{"installer-pod", "person-session", "writer", "another-pod", "stranger-pod", "machine-session", "ownerless-pod"}
	// Each mode and session has its own run, ref and activity ID, and GitHub reports a push to
	// that ref with the request's exact facts.
	ref := func(m, s int) string { return fmt.Sprintf("refs/heads/migrate-%d-%d", m, s) }
	event := func(m, s int) int64 { return int64(1000 + 100*m + s) }
	activity := make(map[string]int64)
	for m := range modes {
		for s := range sessions {
			activity[ref(m, s)] = event(m, s)
		}
	}
	var providerCalls atomic.Int64
	transport := roundtrip.Func(func(r *http.Request) (*http.Response, error) {
		providerCalls.Add(1)
		if r.URL.Scheme != "https" || r.URL.Host != "api.github.com" {
			return nil, fmt.Errorf("unexpected provider %s://%s", r.URL.Scheme, r.URL.Host)
		}
		status, header := http.StatusOK, make(http.Header)
		var answer any
		switch r.Method + " " + r.URL.Path {
		case "POST /app/installations/123/access_tokens":
			var scope struct {
				RepositoryIDs []int64           `json:"repository_ids"`
				Permissions   map[string]string `json:"permissions"`
			}
			if err := json.NewDecoder(r.Body).Decode(&scope); err != nil || len(scope.RepositoryIDs) != 1 || scope.RepositoryIDs[0] != 42 {
				return nil, fmt.Errorf("unscoped GitHub installation token request")
			}
			status = http.StatusCreated
			answer = map[string]any{"token": "fixture-app-token", "expires_at": now.Add(time.Hour),
				"repository_selection": "selected", "permissions": scope.Permissions,
				"repositories": []any{map[string]any{"id": 42, "full_name": "example/grades"}}}
		case "GET /rate_limit":
			seen := time.Now().UTC().Truncate(time.Second)
			header.Set("Date", seen.Format(http.TimeFormat))
			answer = map[string]any{"resources": map[string]any{"core": map[string]any{
				"limit": 15000, "remaining": 9000, "reset": seen.Add(30 * time.Minute).Unix(),
			}}}
		case "GET /repos/example/grades/activity":
			pushed := r.URL.Query().Get("ref")
			id, ok := activity[pushed]
			if !ok {
				return nil, fmt.Errorf("activity read for an unexpected ref %q", pushed)
			}
			answer = []any{map[string]any{"id": id, "ref": pushed, "before": before, "after": after,
				"activity_type": "push", "timestamp": pushedAt}}
		case "GET /repos/example/grades/contents/.github/workflows/caller.yml":
			if r.URL.Query().Get("ref") != after {
				return nil, fmt.Errorf("caller read at another revision: %s", r.URL.RawQuery)
			}
			answer = map[string]any{"type": "file", "path": ".github/workflows/caller.yml", "sha": caller}
		case "GET /repos/example/grades/actions/workflows/caller.yml":
			answer = map[string]any{"id": 11, "path": ".github/workflows/caller.yml"}
		default:
			return nil, fmt.Errorf("unexpected GitHub provider request %s %s", r.Method, r.URL.RequestURI())
		}
		body, err := json.Marshal(answer)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(string(body))), ContentLength: int64(len(body))}, nil
	})
	appStore := memory.New(memory.Secret{Name: secretPrefix + appSlug, Tags: map[string]string{policy.TagType: policy.TypeGitHubApp},
		Value: policytest.TypeValue(policy.TypeGitHubApp)})
	grades := newOrdinaryGradeService(cfg.OrdinaryGrades, st, appStore, cfg.Secrets.Prefix(), secrets.GitHubApp{}, &http.Client{Transport: transport})
	if grades == nil || grades.Installer == nil {
		t.Fatal("deployment file did not configure the ordinary grade service")
	}
	enroller := &enroll.Service{Store: st}
	mux := http.NewServeMux()
	broker := httptest.NewServer(mux)
	defer broker.Close()
	api.Register(mux, api.Deps{PublicURL: broker.URL, OrdinaryGrades: grades,
		Proof: &proof.Verifier{Skew: time.Minute, Lookup: enroller.Lookup, Replay: enroller.Replay},
		// BROKER_POD_OPERATORS maps the installer's account to the installer and another account
		// to another person, as in TestOrdinaryGradeAdmissionStatusesOverHTTP.
		Machine: &requests.Machine{ServicesByAccount: map[string]string{account: service},
			Persons: &enroll.Service{PodOperators: map[string]string{installer: operator, another: otherPerson}}},
	})
	// enrollAs stores an enrollment of kind for runtime, under a launcher credential of
	// launcherService, with subject, issuer and operator ("" stores none).
	enrollAs := func(kind, runtime, launcherService, subject, enrolledIssuer, enrolledOperator string) podclient.Pod {
		t.Helper()
		key, err := proof.NewKey()
		if err != nil {
			t.Fatal(err)
		}
		thumbprint, err := proof.Thumbprint(&key.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		var launcher, enrollment string
		if err := st.Pool.QueryRow(ctx, `insert into launcher_credentials (id, operator, service, host, key_thumbprint, public_jwk, expires_at)
			values (gen_random_uuid(),nullif($1,''),nullif($2,''),$3,$4,'{}',now() + interval '1 hour') returning id::text`,
			enrolledOperator, launcherService, runtime, thumbprint).Scan(&launcher); err != nil {
			t.Fatal(err)
		}
		if err := st.Pool.QueryRow(ctx, `insert into enrollments (id, kind, runtime_id, thumbprint, launcher_credential_id, lease_expires_at, subject, issuer, operator)
			values (gen_random_uuid(),$1,$2,$3,$4,now() + interval '1 hour',nullif($5,''),nullif($6,''),nullif($7,'')) returning id::text`,
			kind, runtime, thumbprint, launcher, subject, enrolledIssuer, enrolledOperator).Scan(&enrollment); err != nil {
			t.Fatal(err)
		}
		return podclient.Pod{RuntimeID: runtime, Key: key, EnrollmentID: enrollment}
	}
	callers := map[string]podclient.Pod{
		"installer-pod":   enrollAs("pod", "installer-pod", "person-operator", installer, issuer, operator),
		"person-session":  enrollAs("session", "person-session", "", "", "", operator),
		"writer":          enrollAs("pod", "writer-pod", service, account, issuer, ""),
		"another-pod":     enrollAs("pod", "another-pod", "person-another", another, issuer, otherPerson),
		"stranger-pod":    enrollAs("pod", "stranger-pod", "example-stranger", "system:serviceaccount:example:stranger", issuer, ""),
		"machine-session": enrollAs("session", "machine-session", "", installer, issuer, ""),
		"ownerless-pod":   enrollAs("pod", "ownerless-pod", "example-installer", installer, issuer, ""),
	}
	pods := podclient.Pods{T: t, Base: broker.URL, Context: ctx, HTTP: broker.Client()}
	request := func(mode ordinarygrade.InstallMode, m, s int) ordinarygrade.InstallRequest {
		return ordinarygrade.InstallRequest{
			Mode:        mode,
			OperationID: fmt.Sprintf("migration-%d-%d", m, s),
			InstallIdentity: ordinarygrade.InstallIdentity{ExperimentID: "sample", MLflowExperimentID: 18,
				RunUUID: fmt.Sprintf("%032x", 100*(m+1)+s+1), Repository: "example/grades", RepositoryID: 42, Ref: ref(m, s), Start: before},
			InstallPins: ordinarygrade.InstallPins{Release: "v1", ReleaseWrapper: before, ReleaseCommit: after,
				GradingImage: "example.invalid/grader@sha256:" + strings.Repeat("d", 64), WorkflowSHA: before,
				CallerPath: ".github/workflows/caller.yml", CallerBlob: caller},
			Push: ordinarygrade.InstallPush{Before: before, After: after, EventID: event(m, s), Timestamp: pushedAt},
		}
	}
	admitted := 0
	for m, mode := range modes {
		for s, name := range sessions {
			calls := providerCalls.Load()
			status, raw := pods.Signed(callers[name], http.MethodPost, installs, request(mode, m, s))
			var decoded struct {
				Code        string `json:"code"`
				AdmissionID string `json:"admission_id"`
			}
			_ = json.Unmarshal(raw, &decoded)
			switch name {
			case "installer-pod", "person-session":
				if status != http.StatusOK || decoded.AdmissionID == "" {
					t.Errorf("%s from %s = %d %s, want 200 with an admission", mode, name, status, raw)
					continue
				}
				admitted++
			default:
				if status != http.StatusForbidden || decoded.Code != "install_unverified" {
					t.Errorf("%s from %s = %d %s, want 403 install_unverified", mode, name, status, raw)
				}
				if providerCalls.Load() != calls {
					t.Errorf("the refused %s from %s made %d GitHub requests, want none", mode, name, providerCalls.Load()-calls)
				}
			}
		}
	}
	var stored, migrations int
	if err := st.Pool.QueryRow(ctx, `select count(*), count(*) filter (where mode in ('pod_migration', 'owner_migration')) from ordinary_grade_installs`).Scan(&stored, &migrations); err != nil ||
		stored != 4 || migrations != 4 || admitted != 4 {
		t.Errorf("stored admissions = %d (%d migrations, %d answered 200), %v; want the installer's four migrations alone", stored, migrations, admitted, err)
	}
}
