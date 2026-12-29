package api

import (
	"bytes"
	"context"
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
			pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
			handler, _, _, served := newRegisteredTestServer(t, testServerOptions{})
			issue := createInteractionIssue(t, handler, "CHECKSCM", "Check selection under one schema", "Spec.\n")
			verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", "::::check{#k surface=\"cli\" run=\"go test\"}\n"+schemaCommentBody+"::::\n")
			target := "/api/v1/issues/" + issue.Key + "/results"
			before := schemaPageRequest(t, handler, target)
			if before.Code != http.StatusOK || !bytes.Contains(before.Body.Bytes(), []byte(`"text_tree"`)) {
				t.Fatalf("check fixture: %d %s", before.Code, before.Body.Bytes())
			}
			reads := 0
			wrapped := &typedSchemaInstallDocs{API: served.deps.Docs, artifact: verification.Artifact.ID}
			served.deps.Docs = wrapped
			wrapped.after = func() {
				reads++
				if reads > moves {
					return
				}
				since := 1
				if reads == 2 {
					since = pmdoc.BuiltSchemaVersion() + 1
				}
				if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, since)); err != nil {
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
		})
	}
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
