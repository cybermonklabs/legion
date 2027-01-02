package main

import (
	"encoding/json"
	"errors"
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

	"github.com/cybermonklabs/legion/packages/envoy/eventstoreaccess"
)

func TestMergeProofsJobBoundRefusesUnavailableBindingView(t *testing.T) {
	var bindingReads, writes atomic.Int32
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch query := string(body); {
		case strings.Contains(query, "FROM events.experiment_source_bindings_scoped("):
			bindingReads.Add(1)
			w.Header().Set("X-ClickHouse-Exception-Code", "46")
			http.Error(w, "synthetic private response body", http.StatusNotFound)
		case strings.HasPrefix(query, "INSERT "):
			writes.Add(1)
			http.Error(w, "unexpected proof write", http.StatusForbidden)
		default:
			t.Errorf("unexpected source authorization query %q", query)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(store.Close)
	work := t.TempDir()
	sources := filepath.Join(work, "sources.json")
	input := fmt.Sprintf(`[{"project":"EXAMPLE","experiment_id":"experiment-one","walk_from_exclusive":%q}]`, strings.Repeat("a", 40))
	if err := os.WriteFile(sources, []byte(input), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("EVENT_JOBS_MERGE_PROOFS_SOURCE_TOKEN", "bound")
	t.Setenv("EVENT_JOBS_MERGE_PROOFS_SOURCES", sources)
	t.Setenv("EVENT_JOBS_MERGE_PROOFS_QUORUM", "2")
	t.Setenv("EVENT_JOBS_CLICKHOUSE_URL", store.URL)
	t.Setenv("EVENT_JOBS_CLICKHOUSE_USER", "merge_proofs")
	t.Setenv("EVENT_JOBS_CLICKHOUSE_PASSWORD", "fixture-password")
	t.Setenv("EVENT_JOBS_WORK_DIR", work)
	t.Setenv("GITHUB_TOKEN", "a-prior-fixture-token")
	t.Setenv("GITHUB_TOKEN_FILE", filepath.Join(work, "token"))
	t.Setenv("EVENT_JOBS_LEAN_ENVIRONMENTS", "")
	t.Setenv("EVENT_JOBS_LEAN_WORK", work)
	if err := os.WriteFile(filepath.Join(work, "token"), []byte(`{"token":"a-prior-file-token"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	err := runMergeProofsJob(t.Context())
	var exit interface{ ExitCode() int }
	if !errors.As(err, &exit) || exit.ExitCode() != 3 || !strings.Contains(err.Error(), "source_binding_unavailable") {
		t.Errorf("bound job returned %v, want the binding view refusal and exit 3", err)
	}
	if err != nil && strings.Contains(err.Error(), "synthetic private response body") {
		t.Error("source failure exposed the store response body")
	}
	if bindingReads.Load() != 1 || writes.Load() != 0 {
		t.Errorf("made %d binding reads and %d writes, want one binding read and no writes", bindingReads.Load(), writes.Load())
	}
}

func TestMergeProofsJobBoundRefusesOneAnchorForTwoRepositories(t *testing.T) {
	t.Parallel()
	var bindingReads, otherQueries atomic.Int32
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if !strings.Contains(string(query), "FROM events.experiment_source_bindings_scoped(") {
			otherQueries.Add(1)
			http.Error(w, "reader proceeded without an anchor for each repository", http.StatusBadRequest)
			return
		}
		bindingReads.Add(1)
		fmt.Fprintln(w, `{"project":"EXAMPLE","experiment_id":"experiment-one","registration_version":"2","repository_id":111,"repo":"example-org/example-repo","default_ref":"refs/heads/main"}`)
		fmt.Fprintln(w, `{"project":"EXAMPLE","experiment_id":"experiment-one","registration_version":"2","repository_id":222,"repo":"example-org/second-repo","default_ref":"refs/heads/main"}`)
	}))
	t.Cleanup(store.Close)
	core, err := newClickhouseGitStore(t.Context(), store.URL, eventstoreaccess.Login{User: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	job := mergeProofsJob{
		store:   &clickhouseMergeProofStore{clickhouseGitStore: core, quorum: 1},
		git:     gitFactsJob{git: "git", home: work, gitEnv: gitEnvironment(work, "")},
		workDir: work,
	}
	selection := proofSourceSelection{
		proofSourcePair:   proofSourcePair{Project: "EXAMPLE", ExperimentID: "experiment-one"},
		WalkFromExclusive: strings.Repeat("a", 40),
	}
	err = job.runBound(t.Context(), []proofSourceSelection{selection}, filepath.Join(work, "absent-token"), 0)
	var deferred proofSourceDeferred
	if !errors.As(err, &deferred) || deferred.reason != "source_binding_unknown" ||
		bindingReads.Load() != 1 || otherQueries.Load() != 0 {
		t.Fatalf("shared anchor returned %v after %d binding and %d other queries", err, bindingReads.Load(), otherQueries.Load())
	}
}

func TestReadBoundProofSourcesUsesRepositorySpecificAnchors(t *testing.T) {
	t.Parallel()
	const first = "0123456789012345678901234567890123456789"
	const second = "1234567890123456789012345678901234567890"
	const selection = `[{"project":"EXAMPLE","experiment_id":"experiment-one",`
	const anchors = `"walk_from_exclusive_by_repository_id":{"111":"` + first + `","222":"` + second + `"}`
	file := filepath.Join(t.TempDir(), "sources.json")
	read := func(value string) ([]proofSourceSelection, error) {
		t.Helper()
		if err := os.WriteFile(file, []byte(selection+value+`}]`), 0o600); err != nil {
			t.Fatal(err)
		}
		return readBoundProofSources(file)
	}
	sources, err := read(anchors)
	if err != nil || len(sources) != 1 {
		t.Fatalf("read two repository anchors: %v", err)
	}
	if a, b, missing := sources[0].anchorFor(111, 2), sources[0].anchorFor(222, 2), sources[0].anchorFor(333, 2); a != first || b != second || missing != "" {
		t.Fatalf("walk anchors for repositories 111, 222 and 333 = %q, %q, %q", a, b, missing)
	}
	for _, invalid := range []string{
		anchors + `,"walk_from_exclusive":"` + first + `"`,
		anchors + `,"walk_from_exclusive":""`,
		`"walk_from_exclusive":"` + first + `","walk_from_exclusive_by_repository_id":null`,
		strings.Replace(anchors, `"111"`, `"0111"`, 1),
		strings.Replace(anchors, `"222"`, `"0"`, 1),
		strings.Replace(anchors, second, "HEAD", 1),
	} {
		if _, err := read(invalid); err == nil {
			t.Fatalf("accepted invalid anchored selection %s", invalid)
		}
	}
}

func TestSourceTokenChecksTheBindingOnEachRequest(t *testing.T) {
	t.Parallel()
	const repo = "example-org/example-repo"
	const row = `{"project":"EXAMPLE","experiment_id":"experiment-one","registration_version":"2","repository_id":"111","repo":"example-org/example-repo","default_ref":"refs/heads/main"}`
	cases := []struct {
		name      string
		secondRow string
		status    int
		code      string
		want      string
	}{
		{name: "permission removed", status: http.StatusForbidden, code: "497", want: "source_binding_unavailable"},
		{name: "store unavailable", status: http.StatusServiceUnavailable, want: "source_binding_read_failed"},
		{name: "empty", want: "source_binding_unknown"},
		{name: "wrong pair", secondRow: strings.Replace(row, "experiment-one", "experiment-two", 1), want: "source_binding_changed"},
		{name: "new registration", secondRow: strings.Replace(row, `"registration_version":"2"`, `"registration_version":"3"`, 1), want: "source_binding_changed"},
		{name: "new id", secondRow: strings.Replace(row, `"111"`, `112`, 1), want: "source_binding_changed"},
		{name: "new name", secondRow: strings.Replace(row, repo, "example-org/renamed", 1), want: "source_binding_changed"},
		{name: "new ref", secondRow: strings.Replace(row, "refs/heads/main", "refs/heads/next", 1), want: "source_binding_changed"},
		{name: "conflict", secondRow: row + "\n" + strings.Replace(row, "refs/heads/main", "refs/heads/next", 1), want: "source_binding_unknown"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var reads, requests atomic.Int32
			store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				query, err := io.ReadAll(r.Body)
				if err != nil || !strings.Contains(string(query), "project = 'EXAMPLE', experiment_id = 'experiment-one'") {
					t.Errorf("wrong authorized-pair query: %s (%v)", query, err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if reads.Add(1) == 2 {
					if tc.status != 0 {
						w.Header().Set("X-ClickHouse-Exception-Code", tc.code)
						http.Error(w, "not for logs", tc.status)
						return
					}
					fmt.Fprintln(w, tc.secondRow)
					return
				}
				fmt.Fprintln(w, row)
			}))
			t.Cleanup(store.Close)
			token, binding := proofSourceTokenFixture(t, store.URL, row)
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				scheme, value, _ := strings.Cut(r.Header.Get("Authorization"), " ")
				if r.URL.Path != "/repos/"+repo || scheme != "Bearer" || value != "fixture-current-token" {
					t.Error("GitHub received a wrong target or credential")
				}
				fmt.Fprintln(w, `{"id":111,"full_name":"example-org/example-repo","default_branch":"main"}`)
			}))
			t.Cleanup(remote.Close)
			github := newTokenGitHubClient(remote.URL, githubToken{scoped: &token}, 0, remote.Client().Transport)
			read := func() error {
				_, _, err := github.rest.Repositories.Get(t.Context(), "example-org", "example-repo")
				return err
			}
			if err := read(); err != nil || requests.Load() != 1 {
				t.Fatalf("the authorized request made %d requests and returned %v", requests.Load(), err)
			}
			_, err := token.forPath(t.Context(), "/"+binding.Repository+".git")
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "not for logs") ||
				requests.Load() != 1 || reads.Load() != 2 {
				t.Fatalf("second authorization = %v, made %d store reads and %d remote calls", err, reads.Load(), requests.Load())
			}
			if _, err := token.forPath(t.Context(), "/outside/another.git"); err == nil || !strings.Contains(err.Error(), "source_token_scope") {
				t.Errorf("the writer's out-of-scope destination = %v, want refusal", err)
			}
			if err := read(); err != nil || requests.Load() != 2 || reads.Load() != 3 {
				t.Fatalf("restoring the binding after refusal returned %v, with %d store reads and %d remote calls", err, reads.Load(), requests.Load())
			}
		})
	}
}

func TestMergeProofsSourceCheck(t *testing.T) {
	t.Parallel()
	const row = `{"project":"EXAMPLE","experiment_id":"experiment-one","registration_version":"2","repository_id":111,"repo":"example-org/example-repo","default_ref":"refs/heads/main"}`
	const outsideRepo = "example-org/other-project"
	sha := strings.Repeat("a", 40)
	for _, allowOutside := range []bool{false, true} {
		t.Run(fmt.Sprint(allowOutside), func(t *testing.T) {
			var bound, outside, queryCount atomic.Int32
			store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil || !strings.HasPrefix(string(body), "SELECT project, experiment_id, registration_version, repository_id, repo, default_ref") {
					t.Errorf("read-only probe sent unexpected query: %q, %v", body, err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				queryCount.Add(1)
				fmt.Fprintln(w, row)
			}))
			t.Cleanup(store.Close)
			token, binding := proofSourceTokenFixture(t, store.URL, row)
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") == "" {
					t.Error("probe did not send an authenticated Git request")
				}
				w.Header().Set("Content-Type", "text/plain")
				switch r.URL.Path {
				case "/example-org/example-repo.git/info/refs":
					if r.URL.RawQuery != "service=git-upload-pack" {
						t.Error("bound probe omitted Git upload-pack")
					}
					bound.Add(1)
					fmt.Fprintf(w, "%s\trefs/heads/main\n", sha)
				case "/example-org/example-repo.git/HEAD":
					fmt.Fprintln(w, "ref: refs/heads/main")
				case "/" + outsideRepo + ".git/info/refs":
					if r.URL.RawQuery != "service=git-upload-pack" {
						t.Error("out-of-scope probe omitted Git upload-pack")
					}
					outside.Add(1)
					if allowOutside {
						fmt.Fprintf(w, "%s\tHEAD\n", sha)
					} else {
						http.Error(w, "Repository not found.", http.StatusNotFound)
					}
				case "/" + outsideRepo + ".git/HEAD":
					if !allowOutside {
						t.Error("probe continued after the out-of-scope request was refused")
					}
					fmt.Fprintln(w, sha)
				default:
					t.Errorf("probe made unexpected request to %s", r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			t.Cleanup(remote.Close)
			home := t.TempDir()
			git := gitFactsJob{git: "git", gitEnv: gitEnvironment(home, ""), home: home}
			err := checkBoundProofSources(t.Context(), token.store, git, remote.URL, outsideRepo,
				[]proofSourceSelection{{proofSourcePair: binding.proofSourcePair, WalkFromExclusive: sha}}, token.file, token.now)
			var exit proofSourceProbeScopeError
			if (allowOutside && !errors.As(err, &exit)) || (!allowOutside && err != nil) ||
				bound.Load() != 1 || outside.Load() != 1 || queryCount.Load() != 3 {
				t.Fatalf("probe returned %v after %d bound, %d outside, %d store calls", err, bound.Load(), outside.Load(), queryCount.Load())
			}
		})
	}
}

func TestSourceTokenRequiresTheCurrentEnvelope(t *testing.T) {
	t.Parallel()
	const row = `{"project":"EXAMPLE","experiment_id":"experiment-one","registration_version":"2","repository_id":111,"repo":"example-org/example-repo","default_ref":"refs/heads/main"}`
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, row) }))
	t.Cleanup(store.Close)
	token, binding := proofSourceTokenFixture(t, store.URL, row)
	path := "/" + binding.Repository + ".git"
	original, err := os.ReadFile(token.file)
	if err != nil {
		t.Fatal(err)
	}
	extraBinding := `{"project":"EXAMPLE","experiment_id":"experiment-two","registration_version":"2","repository_id":222,"repo":"example-org/extra","default_ref":"refs/heads/main"}`
	singleScope := `"repositories":[{"id":111,"full_name":"example-org/example-repo"}],"bindings":[` + row + `]`
	extendedScope := `"repositories":[{"id":111,"full_name":"example-org/example-repo"},{"id":222,"full_name":"example-org/extra"}],"bindings":[` + row + `,`
	cases := []struct{ name, from, to, reason string }{
		{"fenced", `"outcome":"minted"`, `"outcome":"read_failed"`, "source_token_fenced"},
		{"stale", "23:59:00.000Z", "22:59:00.000Z", "source_token_stale"},
		{"future", "2026-11-19T23:59:00", "2026-11-20T00:02:01", "source_token_stale"},
		{"near expiry", "00:30:00.000Z", "00:02:00.000Z", "source_token_expired"},
		{"extra permission", `"metadata":"read"`, `"metadata":"read","pull_requests":"read"`, "source_token_scope"},
		{"write permission", `"metadata":"read"`, `"metadata":"write"`, "source_token_scope"},
		{"wrong pair", `"bindings":[` + row + `]`, `"bindings":[` + strings.Replace(row, "experiment-one", "experiment-two", 1) + `]`, "source_token_scope"},
		{"unbound inventory", `"id":111,"full_name":"example-org/example-repo"}]`, `"id":111,"full_name":"example-org/example-repo"},{"id":222,"full_name":"example-org/extra"}]`, "source_token_scope"},
		{"self-asserted foreign binding", singleScope, extendedScope + extraBinding + `]`, "source_token_scope"},
		{"self-asserted same-pair binding", singleScope, extendedScope + strings.Replace(extraBinding, "experiment-two", "experiment-one", 1) + `]`, "source_token_scope"},
		{"contradictory registration", `"bindings":[` + row + `]`, `"bindings":[` + row + `,` + strings.Replace(row, `"registration_version":"2"`, `"registration_version":"3"`, 1) + `]`, "source_token_scope"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			changed := strings.Replace(string(original), tc.from, tc.to, 1)
			if changed == string(original) {
				t.Fatal("the control did not change the envelope")
			}
			if err := os.WriteFile(token.file, []byte(changed), 0o600); err != nil {
				t.Fatal(err)
			}
			if got, err := token.forPath(t.Context(), path); got != "" || err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Errorf("the modified envelope authorization returned %v, want %s and no credential", err, tc.reason)
			}
		})
	}
	rotated := strings.ReplaceAll(string(original), "0123456789abcdef", "abcdef0123456789")
	rotated = strings.ReplaceAll(rotated, "fixture-current-token", "fixture-new-token")
	if err := os.WriteFile(token.file, []byte(rotated), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := token.forPath(t.Context(), path); err != nil || got != "fixture-new-token" {
		t.Fatalf("authorization did not use the matching rotated envelope: %v", err)
	}
	if err := os.Remove(token.file); err != nil {
		t.Fatal(err)
	}
	if got, err := token.forPath(t.Context(), path); got != "" || err == nil || !strings.Contains(err.Error(), "source_token_unreadable") {
		t.Fatalf("authorization with no file returned %v, want source_token_unreadable and no credential", err)
	}
}

func TestSourceTokenReadsTheMinterEnvelope(t *testing.T) {
	t.Parallel()
	const row = `{"project":"EXAMPLE","experiment_id":"experiment-one","registration_version":"registration-1","repository_id":111,"repo":"example-org/exp-a","default_ref":"refs/heads/main"}`
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, row) }))
	t.Cleanup(store.Close)
	token, _ := proofSourceTokenFixture(t, store.URL, row)
	token.file = "testdata/merge_proofs_github_envelope.json"
	token.now = func() time.Time { return time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC) }
	if got, err := token.forPath(t.Context(), "/example-org/exp-a.git"); err != nil || got != "ghs_installation_token_for_the_test" {
		t.Fatalf("authorization did not read the shared synthetic minter envelope: %v", err)
	}
}

func TestSourceTokenRechecksOtherConfiguredPairs(t *testing.T) {
	t.Parallel()
	const first = `{"project":"EXAMPLE","experiment_id":"experiment-one","registration_version":"2","repository_id":111,"repo":"example-org/example-repo","default_ref":"refs/heads/main"}`
	const second = `{"project":"EXAMPLE","experiment_id":"experiment-two","registration_version":"2","repository_id":222,"repo":"example-org/second-repo","default_ref":"refs/heads/main"}`
	var reads atomic.Int32
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch {
		case strings.Contains(string(query), "project = 'EXAMPLE', experiment_id = 'experiment-one'"):
			fmt.Fprintln(w, first)
		case strings.Contains(string(query), "project = 'EXAMPLE', experiment_id = 'experiment-two'"):
			if reads.Add(1) == 1 {
				fmt.Fprintln(w, second)
			} else {
				fmt.Fprintln(w, strings.Replace(second, `"registration_version":"2"`, `"registration_version":"3"`, 1))
			}
		default:
			t.Errorf("unexpected query: %s", query)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(store.Close)
	token, binding := proofSourceTokenFixture(t, store.URL, first)
	token.selected = []proofSourceSelection{
		{proofSourcePair: binding.proofSourcePair},
		{proofSourcePair: proofSourcePair{Project: "EXAMPLE", ExperimentID: "experiment-two"}},
	}
	original, err := os.ReadFile(token.file)
	if err != nil {
		t.Fatal(err)
	}
	extended := strings.Replace(string(original), `"full_name":"example-org/example-repo"}]`,
		`"full_name":"example-org/example-repo"},{"id":222,"full_name":"example-org/second-repo"}]`, 1)
	extended = strings.Replace(extended, `"bindings":[`+first+`]`, `"bindings":[`+first+`,`+second+`]`, 1)
	if err := os.WriteFile(token.file, []byte(extended), 0o600); err != nil {
		t.Fatal(err)
	}
	path := "/example-org/example-repo.git"
	if _, err := token.forPath(t.Context(), path); err != nil || reads.Load() != 1 {
		t.Fatalf("verified two-source inventory returned %v after %d reads of the second pair", err, reads.Load())
	}
	if got, err := token.forPath(t.Context(), path); got != "" || err == nil || !strings.Contains(err.Error(), "source_token_scope") || reads.Load() != 2 {
		t.Fatalf("stale second binding returned %v after %d reads of the second pair", err, reads.Load())
	}
}

func proofSourceTokenFixture(t *testing.T, storeURL, row string) (boundProofToken, proofSourceBinding) {
	t.Helper()
	var binding proofSourceBinding
	if err := json.Unmarshal([]byte(row), &binding); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	file := filepath.Join(t.TempDir(), "token")
	text := fmt.Sprintf(`{"schema":"merge-proofs-github/v1","mint_id":"0123456789abcdef","outcome":"minted","read_at":"2026-11-19T23:59:00.000Z","token":"fixture-current-token","expires_at":"2026-11-20T00:30:00.000Z","permissions":{"contents":"read","metadata":"read"},"repository_selection":"selected","repositories":[{"id":111,"full_name":"example-org/example-repo"}],"bindings":[%s],"experiments":[{"project":"EXAMPLE","experiment_id":"experiment-one","status":"bound","repository_ids":[111]}]}`, row)
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return boundProofToken{store: eventstoreaccess.NewClient(storeURL, eventstoreaccess.Login{User: "fixture"}), binding: binding, file: file, now: func() time.Time { return now }}, binding
}
