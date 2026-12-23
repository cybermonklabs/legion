package boot_test

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity/github"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
)

// githubCorpus is the one corpus of a real GitHub Actions token: successful run 45247120378 of the
// workflow at commit 25f70cc40a8030d240f353ed739d971fedf8c0a7. It is read in place, never copied.
const githubCorpus = "../../../cipherclient/testdata/github-actions-token.json"

// theConsumedShapes are the verified token shapes the identity providers consume, each observed in
// a capture: a mounted pod's projection, a Compute Engine VM's identity, a Google identity minted
// off Compute, a consented person's ID token, and a GitHub workflow run's token.
var theConsumedShapes = []string{"kubernetes-pod", "google-compute", "google-noncompute", "google-person", "github-workflow"}

// typedClaimsRow is one consumed shape read through its provider's typed reader. observed rows are
// captured shapes; the rest are derived controls, each named so.
type typedClaimsRow struct {
	shape    string
	observed bool
	claims   map[string]any
	check    func(t *testing.T, claims map[string]any)
}

// TestEveryIdentityProviderHasATypedClaimsFixture: each verified token shape a provider consumes
// has an observed row, read through that provider's own typed reader (kubernetes.ReadPodToken,
// google.ReadIdentity for a machine and a sign-in's delegation actor, google.ReadPerson,
// github.ReadWorkflowClaims and ReadResultClaims), with the captured JSON types: a pod's uid, name and
// registered fields, Compute's project, zone, instance and id strings, a non-Compute identity's
// email with no instance, a person's sub, email and hd, email_verified a JSON boolean, and the
// four workflow strings and seven result strings of the GitHub corpus. The derived controls are
// labelled so: email_verified as the string "true", which Google writes on some endpoints, a pod
// token with no sub, or one whose sub is a number, which is refused, and a result token with no
// check run, or one whose check run is a number, which is refused.
//
// Control: drop a field from a provider's typed reader (say the pod uid); its observed row fails.
func TestEveryIdentityProviderHasATypedClaimsFixture(t *testing.T) {
	raw, err := os.ReadFile("testdata/verified-claims.json")
	if err != nil {
		t.Fatalf("read the fixture: %v", err)
	}
	var fixture struct {
		Shapes map[string]map[string]any `json:"shapes"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode the fixture: %v", err)
	}
	corpusRaw, err := os.ReadFile(githubCorpus)
	if err != nil {
		t.Fatalf("read the GitHub corpus: %v", err)
	}
	var corpus struct {
		JWT struct {
			Claims map[string]any `json:"claims"`
		} `json:"jwt"`
	}
	if err := json.Unmarshal(corpusRaw, &corpus); err != nil {
		t.Fatalf("decode the GitHub corpus: %v", err)
	}
	stringVerified := func(shape string) map[string]any {
		changed := maps.Clone(fixture.Shapes[shape])
		changed["email_verified"] = "true"
		return changed
	}
	withoutCheckRun := maps.Clone(corpus.JWT.Claims)
	delete(withoutCheckRun, "check_run_id")
	numericCheckRun := maps.Clone(corpus.JWT.Claims)
	numericCheckRun["check_run_id"] = 97.0
	withoutSubject := maps.Clone(fixture.Shapes["kubernetes-pod"])
	delete(withoutSubject, "sub")
	numericSubject := maps.Clone(fixture.Shapes["kubernetes-pod"])
	numericSubject["sub"] = 7.0
	rows := []typedClaimsRow{
		{shape: "kubernetes-pod", observed: true, claims: fixture.Shapes["kubernetes-pod"], check: func(t *testing.T, claims map[string]any) {
			pod, err := kubernetes.ReadPodToken(claims)
			if err != nil || pod.PodUID != "00000000-0000-4000-8000-000000000003" || pod.PodName != "example-worker-0" || pod.Subject != "system:serviceaccount:example-ns:example-worker" ||
				pod.Issuer != "https://kubernetes.example/cluster" || !slices.Equal(pod.Audience, []string{"https://broker.example"}) ||
				pod.Expiry != 1794903600 || pod.IssuedAt != 1794900000 || pod.NotBefore != 1794900000 {
				t.Errorf("the pod token reads as %+v, %v; want its uid, name and registered fields", pod, err)
			}
		}},
		{shape: "google-compute", observed: true, claims: fixture.Shapes["google-compute"], check: func(t *testing.T, claims map[string]any) {
			machine := google.ReadIdentity(claims)
			if machine.Account != "example-fleet@example-project.iam.gserviceaccount.com" || !machine.EmailVerified || !machine.Compute.Whole() ||
				machine.Compute.Project != "example-project" || machine.Compute.Zone != "example-zone-a" ||
				machine.Compute.Instance != "example-machine-1" || machine.Compute.InstanceID != "1234567890123456789" {
				t.Errorf("the Compute token reads as %+v, want the account, a verified email and the whole instance", machine)
			}
		}},
		{shape: "google-noncompute", observed: true, claims: fixture.Shapes["google-noncompute"], check: func(t *testing.T, claims map[string]any) {
			machine := google.ReadIdentity(claims)
			if machine.Account != "example-reader@example-project.iam.gserviceaccount.com" || !machine.EmailVerified || !machine.Compute.Empty() {
				t.Errorf("the non-Compute token reads as %+v, want the account, a verified email and no instance", machine)
			}
		}},
		{shape: "google-person", observed: true, claims: fixture.Shapes["google-person"], check: func(t *testing.T, claims map[string]any) {
			person := google.ReadPerson(claims)
			if person.Subject != "100000000000000000003" || person.Email != "ada@example.com" || !person.EmailVerified || person.HostedDomain != "example.com" {
				t.Errorf("the person token reads as %+v, want its sub, email, hd and a verified email", person)
			}
		}},
		{shape: "github-workflow", observed: true, claims: corpus.JWT.Claims, check: func(t *testing.T, claims map[string]any) {
			workflow, err := github.ReadWorkflowClaims(claims)
			if err != nil || workflow.Repository != claims["repository"] || workflow.WorkflowRef != claims["workflow_ref"] ||
				workflow.JobWorkflowRef != claims["job_workflow_ref"] || workflow.Ref != claims["ref"] {
				t.Errorf("the corpus's workflow claims read as %+v, %v; want its four strings", workflow, err)
			}
			// The corpus's claims hold its sanitized values as strings; run 45247120378 is its
			// recorded provenance, not a claim value.
			result, err := github.ReadResultClaims(claims)
			if err != nil || result.JobWorkflowSHA != claims["job_workflow_sha"] || result.SHA != claims["sha"] ||
				result.EventName != claims["event_name"] || result.RunID != claims["run_id"] || result.RunAttempt != claims["run_attempt"] ||
				result.RunnerEnvironment != claims["runner_environment"] || result.CheckRunID != claims["check_run_id"] || result.CheckRunID == "" {
				t.Errorf("the corpus's result claims read as %+v, %v; want its seven strings", result, err)
			}
		}},
		{shape: "google-person, email_verified as a string (derived)", claims: stringVerified("google-person"), check: func(t *testing.T, claims map[string]any) {
			if !google.ReadPerson(claims).EmailVerified {
				t.Error("a person's email_verified \"true\" reads as not verified")
			}
		}},
		{shape: "google-compute, email_verified as a string (derived)", claims: stringVerified("google-compute"), check: func(t *testing.T, claims map[string]any) {
			if !google.ReadIdentity(claims).EmailVerified {
				t.Error("a machine's email_verified \"true\" reads as not verified")
			}
		}},
		{shape: "kubernetes-pod with no sub (derived)", claims: withoutSubject, check: func(t *testing.T, claims map[string]any) {
			if _, err := kubernetes.ReadPodToken(claims); !errors.Is(err, exchange.ErrClaimMissing) || !strings.Contains(err.Error(), "sub") {
				t.Errorf("a pod token with no sub reads with %v, want it refused naming sub, exchange.ErrClaimMissing", err)
			}
		}},
		{shape: "kubernetes-pod with a numeric sub (derived)", claims: numericSubject, check: func(t *testing.T, claims map[string]any) {
			if _, err := kubernetes.ReadPodToken(claims); !errors.Is(err, exchange.ErrClaimMissing) || !strings.Contains(err.Error(), "sub") {
				t.Errorf("a pod token whose sub is a number reads with %v, want it refused naming sub, exchange.ErrClaimMissing", err)
			}
		}},
		{shape: "github-workflow with no check run (derived)", claims: withoutCheckRun, check: func(t *testing.T, claims map[string]any) {
			if _, err := github.ReadResultClaims(claims); !errors.Is(err, exchange.ErrClaimMissing) {
				t.Errorf("a result token with no check run reads with %v, want it refused, exchange.ErrClaimMissing", err)
			}
		}},
		{shape: "github-workflow with a numeric check run (derived)", claims: numericCheckRun, check: func(t *testing.T, claims map[string]any) {
			if _, err := github.ReadResultClaims(claims); !errors.Is(err, exchange.ErrClaimMissing) {
				t.Errorf("a result token whose check run is a number reads with %v, want it refused, exchange.ErrClaimMissing", err)
			}
		}},
	}
	observed := map[string]bool{}
	for _, row := range rows {
		if row.observed {
			observed[row.shape] = true
		}
		if len(row.claims) == 0 {
			t.Fatalf("the %s row reads no claims: its fixture is missing", row.shape)
		}
		t.Run(row.shape, func(t *testing.T) { row.check(t, row.claims) })
	}
	for _, shape := range theConsumedShapes {
		if !observed[shape] {
			t.Errorf("the consumed shape %s has no observed fixture row", shape)
		}
	}
	if len(fixture.Shapes) != len(theConsumedShapes)-1 {
		t.Errorf("the fixture holds %d shapes, want the %d captured outside the GitHub corpus", len(fixture.Shapes), len(theConsumedShapes)-1)
	}
}
