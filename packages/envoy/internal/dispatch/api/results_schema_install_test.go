package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

//nolint:paralleltest // it installs the process-wide block schema during check selection.
func TestCheckViewsRetryTypedSelectionWithoutPublishingAnOvertakenAnswer(t *testing.T) {
	for _, moves := range []int{0, 1, 2} {
		t.Run(string(rune('0'+moves))+"-moves", func(t *testing.T) {
			withoutSubject := checkViewSubjectSchema(t, nil)
			withSubject := checkViewSubjectSchema(t, "code")
			pmdoctest.UseBlockSchema(t, withoutSubject)
			handler, _, _, served := newRegisteredTestServer(t, testServerOptions{})
			issue := createInteractionIssue(t, handler, "CHECKSCM", "Check selection under one schema", "Spec.\n")
			verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ":::check{#k surface=\"cli\" run=\"go test\"}\nThe command verifies the changed code.\n:::\n")
			target := "/api/v1/issues/" + issue.Key + "/results"
			before := schemaPageRequest(t, handler, target)
			if before.Code != http.StatusOK || !bytes.Contains(before.Body.Bytes(), []byte(`"text_tree"`)) {
				t.Fatalf("check fixture: %d %s", before.Code, before.Body.Bytes())
			}
			beforeChecks := decodeBody[issueCheckResults](t, before).Checks
			if len(beforeChecks) != 1 || beforeChecks[0].BlockID != "k" || beforeChecks[0].Subject != "" {
				t.Fatalf("the original schema must select k without a subject: %+v", beforeChecks)
			}
			reads := 0
			wrapped := &typedSchemaInstallDocs{API: served.deps.Docs, artifact: verification.Artifact.ID}
			served.deps.Docs = wrapped
			wrapped.after = func() {
				reads++
				if reads > moves {
					return
				}
				next := withSubject
				if reads == 2 {
					next = withoutSubject
				}
				if err := pmdoc.Install(next); err != nil {
					t.Error(err)
				}
			}
			response := schemaPageRequest(t, handler, target)
			wrapped.after = nil
			wantReads := 1
			if moves != 0 {
				wantReads = 2
			}
			if reads != wantReads {
				t.Fatalf("check selection ran %d times, want %d", reads, wantReads)
			}
			if moves == 2 {
				if response.Code != http.StatusServiceUnavailable || bytes.Contains(response.Body.Bytes(), []byte(`"checks"`)) {
					t.Fatalf("two moves: %d %s, want refusal without checks", response.Code, response.Body.Bytes())
				}
				return
			}
			stable := schemaPageRequest(t, handler, target)
			if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), stable.Body.Bytes()) {
				t.Fatalf("checks mixed attempts: %d %s; stable %d %s", response.Code, response.Body.Bytes(), stable.Code, stable.Body.Bytes())
			}
			stableChecks := decodeBody[issueCheckResults](t, stable).Checks
			wantSubject := ""
			if moves == 1 {
				wantSubject = "code"
			}
			if len(stableChecks) != 1 || stableChecks[0].BlockID != "k" || stableChecks[0].Subject != wantSubject || len(stableChecks[0].TextTree) == 0 {
				t.Fatalf("the accepted schema must select k with subject %q and its tree: %+v", wantSubject, stableChecks)
			}
			if moves == 1 && bytes.Equal(before.Body.Bytes(), stable.Body.Bytes()) {
				t.Fatal("negative control: the effective check-schema install changed no typed check output")
			}
		})
	}
}

func checkViewSubjectSchema(t *testing.T, subject any) pmdoc.BlockSchema {
	t.Helper()
	var schema pmdoc.BlockSchema
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &schema); err != nil {
		t.Fatalf("decode the check fixture's schema: %v", err)
	}
	for index := range schema.Types {
		if schema.Types[index].Name != "check" {
			continue
		}
		for attr := range schema.Types[index].Attributes {
			attribute := &schema.Types[index].Attributes[attr]
			if attribute.Name == "subject" {
				attribute.Default = subject
				return schema
			}
		}
	}
	t.Fatal("the check fixture's schema declares no subject attribute")
	return schema
}

type schemaInstallCIEvidence struct {
	cievents.Reader
	reads int
	after func()
}

func (r *schemaInstallCIEvidence) Read(ctx context.Context, repo, sha string) (cievents.Head, error) {
	head, err := r.Reader.Read(ctx, repo, sha)
	r.reads++
	if r.after != nil {
		r.after()
	}
	return head, err
}

//nolint:paralleltest // it installs the process-wide block schema during an actual CI observation.
func TestCheckViewSchemaRetryReusesItsCIObservation(t *testing.T) {
	for _, moves := range []int{0, 1, 2} {
		t.Run(string(rune('0'+moves))+"-moves", func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
			github := newCIEachHeadGitHub()
			handler, database, served := resultsGitHubOfHeads(t, map[string]bool{"acme/widgets": true}, github)
			issue := issueInRepository(t, handler, "CISCM", "acme/widgets", "CI observations survive a schema retry")
			verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciEachHeadVerification)
			writeHead(t, database, "acme/widgets", 70, ciEachHeadH1, "open", issue.Key)
			github.deliver(t, "acme/widgets", ciEachHeadH1, completedRun(51, "go-checks", "success"))
			evidence := &schemaInstallCIEvidence{Reader: served.deps.ciEvidence()}
			served.deps.CIEvidence = evidence
			evidence.after = func() {
				if evidence.reads == 1 && moves > 0 {
					if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
						t.Error(err)
					}
				}
			}
			typedReads := 0
			documents := &typedSchemaInstallDocs{API: served.deps.Docs, artifact: verification.Artifact.ID}
			served.deps.Docs = documents
			documents.after = func() {
				typedReads++
				if typedReads == 2 && moves == 2 {
					if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1)); err != nil {
						t.Error(err)
					}
				}
			}
			answer := schemaPageRequest(t, handler, "/api/v1/issues/"+issue.Key+"/results")
			wantTypedReads := 1
			if moves > 0 {
				wantTypedReads = 2
			}
			if evidence.reads != 1 || typedReads != wantTypedReads {
				t.Fatalf("CI reads=%d typed reads=%d, want one observation and %d complete projections", evidence.reads, typedReads, wantTypedReads)
			}
			github.requireNoCIRead(t, "the schema-retried projection of recorded CI")
			if moves == 2 {
				if answer.Code != http.StatusServiceUnavailable || bytes.Contains(answer.Body.Bytes(), []byte(`"checks"`)) {
					t.Fatalf("two moves returned %d %s, want a refusal without a stale CI projection", answer.Code, answer.Body.Bytes())
				}
				return
			}
			if answer.Code != http.StatusOK {
				t.Fatalf("accepted CI projection: %d %s", answer.Code, answer.Body.Bytes())
			}
			body := decodeBody[issueCheckResults](t, answer)
			if len(body.Checks) != 1 || body.Checks[0].CI == nil || body.Checks[0].CI.State != model.CIStatePass {
				t.Fatalf("the accepted projection lost the observed pass: %+v", body.Checks)
			}
		})
	}
}
