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
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/aws"
	"github.com/sjawhar/envoy/internal/cipher/identity/github"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
)

const githubCorpus = "../../../cipherclient/testdata/github-actions-token.json"

var theConsumedShapes = []string{"kubernetes-pod", "google-compute", "google-noncompute", "google-person", "github-workflow"}

var theDerivedShapes = []string{"aws-sts (derived)"}

type typedClaimsRow struct {
	shape    string
	observed bool
	claims   map[string]any
	check    func(t *testing.T, claims map[string]any)
}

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
	assumedRole := maps.Clone(fixture.Shapes["aws-sts (derived)"])
	assumedRole["https://sts.amazonaws.com/"] = maps.Clone(assumedRole["https://sts.amazonaws.com/"].(map[string]any))
	assumedRole["https://sts.amazonaws.com/"].(map[string]any)["principal_id"] = "arn:aws:sts::111122223333:assumed-role/example-role/example-session"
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
		{shape: "aws-sts (derived)", claims: fixture.Shapes["aws-sts (derived)"], check: func(t *testing.T, claims map[string]any) {
			if role, err := aws.ReadRole(claims); err != nil || role != "arn:aws:iam::111122223333:role/example-path/example-role" {
				t.Errorf("the STS token reads as the role %q, %v; want its principal_id's role", role, err)
			}
		}},
		{shape: "aws-sts with an assumed-role principal_id (derived)", claims: assumedRole, check: func(t *testing.T, claims map[string]any) {
			var none *identity.NoAccountError
			if role, err := aws.ReadRole(claims); !errors.As(err, &none) {
				t.Errorf("an STS token whose principal_id is an assumed-role session reads as the role %q, %v; want it refused, identity.NoAccountError", role, err)
			}
		}},
	}
	observed, rowed := map[string]bool{}, map[string]bool{}
	for _, row := range rows {
		rowed[row.shape] = true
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
	for _, shape := range theDerivedShapes {
		if !rowed[shape] {
			t.Errorf("the derived shape %s has no fixture row", shape)
		}
	}
	if want := len(theConsumedShapes) - 1 + len(theDerivedShapes); len(fixture.Shapes) != want {
		t.Errorf("the fixture holds %d shapes, want the %d captured outside the GitHub corpus and the %d derived", len(fixture.Shapes), len(theConsumedShapes)-1, len(theDerivedShapes))
	}
}
