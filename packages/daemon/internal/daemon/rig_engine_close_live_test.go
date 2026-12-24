//go:build e2e

package daemon

import (
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func init() { registerEngineContractCase("close-basis", testEngineCloseBasis) }

func testEngineCloseBasis(t *testing.T) {
	const repo = "sjawhar/legion-smoke"
	const commit = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	const installation = `{"id":713,"account":{"login":"sjawhar"},"permissions":{"contents":"read","metadata":"read","pull_requests":"read"}}`
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch path := request.URL.Path; {
		case path == "/repos/"+repo+"/installation":
			fmt.Fprint(w, installation)
		case path == "/app/installations":
			fmt.Fprint(w, "["+installation+"]")
		case path == "/app/installations/713/access_tokens":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"token":"scratch-installation-713","expires_at":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		case path == "/repos/"+repo:
			if request.Header.Get("Authorization") != "Bearer scratch-installation-713" {
				http.Error(w, "repo must be read with its installation", http.StatusForbidden)
				return
			}
			fmt.Fprintf(w, `{"id":921,"full_name":%q,"default_branch":"main"}`, repo)
		case strings.HasSuffix(path, "/commits"), strings.HasSuffix(path, "/pulls"):
			fmt.Fprint(w, `[]`)
		default:
			http.NotFound(w, request)
		}
	}))
	defer github.Close()
	r := startEngineContract(t)
	d := r.startDispatch("DISPATCH_GITHUB_API_BASE="+github.URL, "DISPATCH_APP_CLIENT_ID=Iv1.scratch", "DISPATCH_APP_PEM_B64="+scratchAppKey(t))
	tap := r.startTap(true)
	issue := createScratchDispatchIssue(t, d.base)
	path := "/api/v2/issues/" + issue
	person, architect := r.token("person", "LEGION"), r.token("architect", "LEGION")
	architectID := r.caller(architect).Session
	request := func(method, route string, body any, who func(*http.Request), status int) []byte {
		t.Helper()
		code, response := dispatchAnswerWith(t, d.base, method, route, body, who)
		if code != status {
			t.Fatalf("%s %s: HTTP %d: %s; want %d", method, route, code, response, status)
		}
		return response
	}
	decode := func(wire []byte, into any) {
		t.Helper()
		if err := json.Unmarshal(wire, into); err != nil {
			t.Fatalf("decode %s: %v", wire, err)
		}
	}
	request(http.MethodPatch, "/api/v2/projects/LEGION", map[string]string{"default_repository": repo}, signedInAsThePerson, http.StatusOK)
	request(http.MethodPut, "/api/v2/repositories/"+repo+"/protected-bases", engineevent.EngineProtectedBasesRequest{
		RequestID: uuid.NewString(), AuthorityEpoch: json.RawMessage("null"), BaseRefs: []string{"main"},
	}, person, http.StatusOK)
	var verification struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
		Version struct {
			Number int64 `json:"number"`
		} `json:"version"`
	}
	decode(request(http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]string{"name": "verification.md", "content": ":::check{#files when=\"after_merge\"}\nThe files are present after merge.\n:::\n"}, signedInAsThePerson, http.StatusCreated), &verification)
	request(http.MethodPost, "/api/v1/artifacts/"+verification.Artifact.ID+"/reviews", map[string]string{"state": "approved"}, signedInAsThePerson, http.StatusCreated)
	db, err := pgx.Connect(t.Context(), d.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(t.Context())
	var seq int64
	if _, err := db.Exec(t.Context(), `update issues set mode='a2', status='in_progress' where key=$1`, issue); err != nil {
		t.Fatal(err)
	}
	request(http.MethodPut, path+"/claim", map[string]any{
		"actor": map[string]string{"kind": "session", "id": architectID, "title": "Architect"},
	}, architect, http.StatusOK)
	if err := db.QueryRow(t.Context(), `select last_seq from issues where key=$1`, issue).Scan(&seq); err != nil {
		t.Fatal(err)
	}
	request(http.MethodPut, path+"/work-record/delivery-set", engineevent.EngineDeliverySetRequest{
		RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: seq, AuthorityEpoch: 1,
		ExpectedRecordRevision: 0, VerificationVersion: verification.Version.Number, Delivers: "repository",
		PullRequests: []engineevent.EngineDeliveryPullRequest{{Repo: repo, Number: 21, TaskID: "deliver", CarrierIssue: issue}},
	}, architect, http.StatusOK)
	cli := engineArchitectCLI(r, architectID)
	var record engineevent.EngineWorkRecord
	decode(cli(0, "work", "read", "--issue", issue), &record)
	if record.DeliverySet == nil || len(record.DeliverySet.PullRequests) != 1 ||
		record.DeliverySet.PullRequests[0].Number != 21 || record.DeliverySet.PullRequests[0].TaskID != "deliver" {
		t.Fatalf("work read omitted the binding: %+v", record.DeliverySet)
	}
	closeIssue := func(status int, missing ...string) {
		t.Helper()
		exit := 0
		if status == http.StatusConflict {
			exit = 1
		}
		var answer engineevent.EngineHTTPAnswer
		decode(cli(exit, "work", "close", "--issue", issue, "--result", "verified"), &answer)
		if len(missing) == 0 {
			if answer.Answer != "committed" {
				t.Fatalf("close should commit: %+v", answer)
			}
			return
		}
		var result engineevent.EngineRequestCloseBasisUnmetResult
		decode(answer.Result, &result)
		var conditions []string
		for _, item := range result.Unmet {
			conditions = append(conditions, item.Condition)
		}
		if answer.Reason == nil || *answer.Reason != "close_basis_unmet" || !slices.Equal(conditions, missing) {
			t.Fatalf("unmet = %v, want %v; answer %+v", conditions, missing, answer)
		}
	}
	closeIssue(http.StatusConflict, "delivery", "after_merge")
	for _, merge := range []struct {
		number    int
		base      string
		protected bool
	}{{22, "infra-x/branch", false}, {21, "main", true}} {
		number := strconv.Itoa(merge.number)
		id := uuid.NewString()
		at := time.Now()
		payload, err := json.Marshal(map[string]string{
			"kind": "pr", "action": "closed", "state": "closed", "merged": "true", "repo": repo, "number": number,
			"title": issue + " deliver work", "head_ref": "legion/work-" + number, "head_repo": repo,
			"head_sha": fmt.Sprintf("%040x", merge.number), "base_ref": merge.base,
			"url": "https://github.com/" + repo + "/pull/" + number, "updated_at": at.UTC().Format(time.RFC3339Nano),
			"merged_at": at.UTC().Format(time.RFC3339Nano), "merge_commit_sha": commit,
		})
		if err != nil {
			t.Fatal(err)
		}
		subject := "notifications.github.sjawhar.legion-smoke.pr." + number
		envelope, err := json.Marshal(listenerwire.Envelope{EventID: id, Source: "github", SourceEventID: id, Topic: subject,
			DedupeKey: "github." + id, IssuedAt: at.UnixMilli(), PayloadSummary: "Pull request closed", Payload: string(payload), TraceID: id})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.nats.js.Publish(testwait.Context(t), subject, envelope); err != nil {
			t.Fatal(err)
		}
		testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "record the GitHub merge for pull request "+number, func() bool {
			var protected bool
			err := db.QueryRow(t.Context(), `select protected_base from work_pr_finalized where issue_key=$1 and repo=$2 and number=$3 and outcome='merged'`, issue, repo, merge.number).Scan(&protected)
			if err == nil && protected != merge.protected {
				t.Fatalf("base %s protected=%t, want %t", merge.base, protected, merge.protected)
			}
			return err == nil
		})
	}
	var seeded bool
	if err := db.QueryRow(t.Context(), `select exists(select 1 from repository_protected_bases
		where repo=$1 and base_ref='main' and source='github_default')`, repo).Scan(&seeded); err != nil || !seeded {
		t.Fatalf("the non-train repository did not seed its GitHub default: %t (%v)", seeded, err)
	}
	closeIssue(http.StatusConflict, "after_merge")
	request(http.MethodPost, "/api/v1/issues/"+issue+"/results", map[string]string{"check": "files", "verdict": "pass", "commit": commit, "observed": "Files are present."}, signedInAsThePerson, http.StatusCreated)
	closeIssue(http.StatusOK)
	statusSubject := "notifications.dispatch.engine.LEGION." + issue + ".issue.status_changed"
	ended := tap.await(statusSubject, "")
	basisSubject := "notifications.dispatch.engine.LEGION." + issue + ".issue.close_basis"
	var holds []bool
	for _, row := range tap.readRows() {
		if row.Subject != basisSubject || row.EventSeq >= ended.EventSeq {
			continue
		}
		var fact struct {
			Holds bool `json:"holds"`
		}
		decode(row.Payload, &fact)
		holds = append(holds, fact.Holds)
	}
	if len(holds) < 3 || !holds[len(holds)-1] || slices.Contains(holds[:len(holds)-1], true) {
		t.Fatalf("close basis events before the status change: %v", holds)
	}

	a1 := createScratchDispatchIssue(t, d.base)
	var a1Verification struct {
		Artifact struct{ ID string }    `json:"artifact"`
		Version  struct{ Number int64 } `json:"version"`
	}
	decode(request(http.MethodPost, "/api/v1/issues/"+a1+"/artifacts",
		map[string]string{"name": "verification.md", "content": "Confirm delivery from the protected merge.\n"}, signedInAsThePerson, http.StatusCreated), &a1Verification)
	for _, statement := range []string{
		`update issues set mode='a1', status='in_progress' where key=$1`,
		`insert into work_records(issue_key,record_revision) values ($1,1)`,
		`insert into work_pr_finalized(issue_key,repo,number,task_id,outcome,merged_commit,base_ref,protected_base)
		 values ($1,'example/repo',11,'ship','merged',repeat('a',40),'main',true)`,
	} {
		if _, err := db.Exec(t.Context(), statement, a1); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(t.Context(), `insert into work_delivery_sets(issue_key,record_revision,verification_version,delivers,pull_requests)
		values ($1,1,$2,'repository','[{"repo":"example/repo","number":11,"task_id":"ship","carrier_issue":""}]')`, a1, a1Verification.Version.Number); err != nil {
		t.Fatal(err)
	}
	request(http.MethodPost, "/api/v1/artifacts/"+a1Verification.Artifact.ID+"/reviews",
		map[string]string{"state": "approved"}, signedInAsThePerson, http.StatusCreated)
	a1Basis := tap.await("notifications.dispatch.engine.LEGION."+a1+".issue.close_basis", "")
	var a1Fact engineevent.IssueCloseBasisEngine
	decode(a1Basis.Payload, &a1Fact.Payload)
	if !a1Fact.Payload.Holds || a1Fact.Payload.VerificationVersion == nil || *a1Fact.Payload.VerificationVersion != a1Verification.Version.Number {
		t.Fatalf("A1 close basis: %s", a1Basis.Payload)
	}
}

func engineArchitectCLI(r *engineContractRig, session string) func(int, ...string) []byte {
	t := r.t
	t.Helper()
	credentials := rankCredentials{t: t}
	token, key, _ := credentials.mintWithKey(ciphertest.Introspection{
		Session: session, Person: "smoke@example.test", ProjectScope: "named", Projects: []string{"LEGION"},
	})
	home := t.TempDir()
	tokenFile, keyFile := filepath.Join(home, "token"), filepath.Join(home, "key.pem")
	writeProofFile(t, tokenFile, token+"\n")
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	writeProofFile(t, keyFile, string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})))
	return func(wantExit int, args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(testwait.Context(t), "bun",
			append([]string{"run", "packages/envoy-client/bin/dispatch.ts"}, args...)...)
		cmd.Dir = r.root
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + home,
			"DISPATCH_URL=" + r.dispatch.base, "DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=" + session,
			"DISPATCH_STATE_DIR=" + home, "DISPATCH_BROKER_TOKEN_FILE=" + tokenFile, "DISPATCH_BROKER_DPOP_KEY_FILE=" + keyFile}
		answer, err := cmd.Output()
		if err == nil && wantExit == 0 {
			return answer
		}
		if status, ok := err.(*exec.ExitError); ok {
			if status.ExitCode() == wantExit {
				return answer
			}
			t.Fatalf("dispatch %v: %v, want exit %d\n%s\n%s", args, status, wantExit, answer, status.Stderr)
		}
		t.Fatalf("dispatch %v: %v, want exit %d\n%s", args, err, wantExit, answer)
		return nil
	}
}
