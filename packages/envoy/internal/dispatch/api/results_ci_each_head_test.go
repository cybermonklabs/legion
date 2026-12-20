// results_ci_each_head_test.go holds GET /api/v1/issues/{key}/results to R8: for a check CI
// proves, Dispatch derives one result at the head of each open pull request of the issue, from the
// newest check run of the named job at that head, read in Dispatch's CI record of that pull
// request's own repository, and asks GitHub for no CI. The test reads the route's answer as JSON
// into the types of this file, so it builds at a commit before the rule and fails there on its own
// assertion.
package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// The heads of this test: H1 and H2 of #70 and #71 in the issue's repository, and H3 of #9 of
// another repository the issue links.
const (
	ciEachHeadH1 = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
	ciEachHeadH2 = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"
	ciEachHeadH3 = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
)

// ciEachHeadVerification is c1, a check whose ci_check names the job go-checks.
const ciEachHeadVerification = ":::check{#c1 negative_control=\"A build whose server does not build.\" ci_check=\"go-checks\"}\n" +
	"The server builds at the head.\n" +
	":::\n"

// ciEachHeadGitHub is the CI of a results test's server over several repositories: record, the rig
// that writes Dispatch's CI record of the server (testServerOptions.ciRecord), and counter, the
// GitHub the server reads, which keeps each request it takes (resultsGitHubCountedOptions).
// resultsGitHubOfHeads sets both.
type ciEachHeadGitHub struct {
	record  *ciRecordRig
	counter *githubtest.Counter
}

func newCIEachHeadGitHub() *ciEachHeadGitHub {
	return &ciEachHeadGitHub{}
}

// deliver writes runs, check runs as GitHub's REST answer gives them, into Dispatch's CI record of
// repo at sha, as the CI-lane intake writes their check_run deliveries, each suite completed
// (deliverCIRuns): each GitHub Actions suite as a pull request's run of ciDefaultWorkflow.
func (g *ciEachHeadGitHub) deliver(t *testing.T, repo, sha string, runs ...map[string]any) {
	t.Helper()
	deliverCIRuns(t, g.record, repo, sha, runs)
}

// requireNoCIRead fails t where the server asked its GitHub for any CI (requireNoCIReadOfGitHub).
func (g *ciEachHeadGitHub) requireNoCIRead(t *testing.T, what string) {
	t.Helper()
	requireNoCIReadOfGitHub(t, g.counter, what)
}

// resultsGitHubOfHeads is resultsGitHubServed over repos, whose CI record github.record writes and
// whose GitHub github.counter keeps the requests of, which the server's client has reached
// (probeGitHubOf); it makes both.
func resultsGitHubOfHeads(t *testing.T, repos map[string]bool, github *ciEachHeadGitHub) (http.Handler, *store.Store, *server) {
	t.Helper()
	options, counter := resultsGitHubCountedOptions(t, repos, nil, "main", func(string, string) (int, string) { return http.StatusOK, "diverged" })
	github.record, github.counter = newCIRecordRig(t), counter
	options.ciRecord = github.record
	handler, database, _, served := newRegisteredTestServer(t, options)
	probeGitHubOf(t, served, slices.Sorted(maps.Keys(repos))[0])
	return handler, database, served
}

// ciEachHeadSubject is one subject of c1's pass_stands, with only the members this test reads.
type ciEachHeadSubject struct {
	Basis struct {
		Commit string `json:"commit"`
	} `json:"basis"`
	Answer string `json:"answer"`
	Reason string `json:"reason"`
}

// ciEachHeadRead is c1's subjects as the results read answers them, each by its commit.
func ciEachHeadRead(t *testing.T, handler http.Handler, issue string) map[string]ciEachHeadSubject {
	t.Helper()
	return ciEachHeadSubjectsOf(t, issue, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice"))
}

// ciEachHeadSubjectsOf is c1's subjects in response, the results read of issue, each by its commit.
func ciEachHeadSubjectsOf(t *testing.T, issue string, response *httptest.ResponseRecorder) map[string]ciEachHeadSubject {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s: status=%d body=%s", issue, response.Code, response.Body.String())
	}
	var read struct {
		Checks []struct {
			BlockID    string `json:"block_id"`
			PassStands struct {
				Subjects []ciEachHeadSubject `json:"subjects"`
			} `json:"pass_stands"`
		} `json:"checks"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode the results of %s: %v", issue, err)
	}
	for _, check := range read.Checks {
		if check.BlockID == "c1" {
			subjects := map[string]ciEachHeadSubject{}
			for _, subject := range check.PassStands.Subjects {
				subjects[subject.Basis.Commit] = subject
			}
			return subjects
		}
	}
	t.Fatalf("the read of %s holds no check c1: %s", issue, response.Body.String())
	return nil
}

// ciEachHeadWants fails the test unless subjects names head with answer for reason.
func ciEachHeadWants(t *testing.T, what string, subjects map[string]ciEachHeadSubject, head, answer, reason string) {
	t.Helper()
	subject, named := subjects[head]
	if !named {
		t.Fatalf("%s: c1 names no subject at %s, only %+v", what, head, subjects)
	}
	if subject.Answer != answer || subject.Reason != reason {
		t.Fatalf("%s: the head at %s reads %q (reason %q), want %q (reason %q)", what, head, subject.Answer, subject.Reason, answer, reason)
	}
}

// TestACheckCIProvesDerivesAResultAtEachOpenHead: R8. Dispatch reads the named job's newest check
// run at each open head from its CI record, each head in its own pull request's repository: H3 of
// acme/infra passes though acme/widgets' record holds a failure at the same commit, which a read
// in the issue's repository would take. GitHub is asked for no CI at any head.
func TestACheckCIProvesDerivesAResultAtEachOpenHead(t *testing.T) {
	t.Parallel()
	github := newCIEachHeadGitHub()
	handler, database, _ := resultsGitHubOfHeads(t, map[string]bool{"acme/widgets": true, "acme/infra": true}, github)
	issue := issueInRepository(t, handler, "RESEH", "acme/widgets", "A check CI proves at each head")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciEachHeadVerification)
	writeHead(t, database, "acme/widgets", 70, ciEachHeadH1, "open", issue.Key)
	writeHead(t, database, "acme/widgets", 71, ciEachHeadH2, "open", issue.Key)

	github.deliver(t, "acme/widgets", ciEachHeadH1, completedRun(51, "go-checks", "success"))
	github.deliver(t, "acme/widgets", ciEachHeadH2, completedRun(52, "go-checks", "success"))
	subjects := ciEachHeadRead(t, handler, issue.Key)
	ciEachHeadWants(t, "a success at H1", subjects, ciEachHeadH1, "yes", "")
	ciEachHeadWants(t, "a success at H2", subjects, ciEachHeadH2, "yes", "")
	github.requireNoCIRead(t, "a read of H1 and H2")

	github.deliver(t, "acme/widgets", ciEachHeadH1, completedRun(53, "go-checks", "failure"))
	ciEachHeadWants(t, "a failure at H1", ciEachHeadRead(t, handler, issue.Key), ciEachHeadH1, "no", "fail")

	github.deliver(t, "acme/widgets", ciEachHeadH2, completedRun(54, "go-checks", "failure"), completedRun(55, "go-checks", "success"))
	ciEachHeadWants(t, "the newer run's success at H2", ciEachHeadRead(t, handler, issue.Key), ciEachHeadH2, "yes", "")

	t.Run("each head in its own repository", func(t *testing.T) {
		writeHead(t, database, "acme/infra", 9, ciEachHeadH3, "open", issue.Key)
		github.deliver(t, "acme/infra", ciEachHeadH3, completedRun(56, "go-checks", "success"))
		github.deliver(t, "acme/widgets", ciEachHeadH3, completedRun(57, "go-checks", "failure"))
		ciEachHeadWants(t, "a success at H3 in acme/infra", ciEachHeadRead(t, handler, issue.Key), ciEachHeadH3, "yes", "")
		github.requireNoCIRead(t, "a read of H3 in acme/infra")
	})
}
