//go:build testhooks

package testserver

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

type PremortemRig struct {
	ReasoningRig
	Capture                                         apitest.PremortemCapture
	OtherIssue                                      string
	Slug, RefKey, Address, DocumentID               string
	OtherIssueCheck, OtherIssueDocumentID           string
	CheckNode, SecondCheckNode, OtherIssueCheckNode string
}

func NewPremortemRig(t *testing.T) PremortemRig {
	t.Helper()
	return NewPremortemRigOn(t, TestServerOptions{})
}

func NewPremortemRigOn(t *testing.T, options TestServerOptions) PremortemRig {
	t.Helper()
	rig := PremortemRig{ReasoningRig: NewReasoningRigOn(t, options), Capture: apitest.ReadPremortemCapture(t)}
	project := strings.Split(rig.Issue, "-")[0]
	other := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/issues", map[string]string{
		"project": project, "title": "The issue whose check a risk names",
		"spec": ":::requirement{#r9}\nEvery node kind has a predicate.\n:::\n",
	}, "alice")
	if other.Code != http.StatusCreated {
		t.Fatalf("create the second issue: status=%d body=%s", other.Code, other.Body.String())
	}
	rig.OtherIssue = apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, other).Key
	_, rig.CheckNode, _ = graphkit.DecodeNodeAddressForTest(rig.Check)
	_, rig.SecondCheckNode, _ = graphkit.DecodeNodeAddressForTest(rig.SecondCheck)
	otherVerification := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.OtherIssue, "verification.md",
		apitest.CheckServing("k9", refs.BlockRef("dispatch://"+rig.OtherIssue+"/spec", "r9")))
	rig.OtherIssueCheck = refs.BlockRef("dispatch://"+rig.OtherIssue+"/artifact/"+otherVerification.Artifact.Slug, "k9")
	rig.OtherIssueCheckNode, rig.OtherIssueDocumentID = otherVerification.Artifact.RefKey+"#k9", otherVerification.Artifact.ID
	premortem := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue, "graph-premortem.md", rig.Capture.Document.Markdown)
	rig.Slug, rig.RefKey, rig.DocumentID = premortem.Artifact.Slug, premortem.Artifact.RefKey, premortem.Artifact.ID
	rig.Address = "dispatch://" + rig.Issue + "/artifact/" + rig.Slug
	return rig
}

func (r PremortemRig) OtherProjectCheck() (address, node string) {
	r.t.Helper()
	issue := apitest.CreateInteractionIssue(r.t, r.Handler, "FAR", "Another project's work",
		":::requirement{#r7}\nEvery project keeps its own checks.\n:::\n")
	verification := apitest.UploadDocument(r.t, r.Handler, "/api/v1/issues/"+issue.Key, "verification.md",
		apitest.CheckServing("k7", refs.BlockRef("dispatch://"+issue.Key+"/spec", "r7")))
	return refs.BlockRef("dispatch://"+issue.Key+"/artifact/"+verification.Artifact.Slug, "k7"), verification.Artifact.RefKey + "#k7"
}

func (r PremortemRig) PremortemMap() []documents.PremortemEntry {
	entries := make([]documents.PremortemEntry, 0, 11)
	for risk := range 11 {
		entry := documents.PremortemEntry{Risk: risk, Checks: []string{}, Reason: fmt.Sprintf("No check of this tree covers risk %d.", risk)}
		switch risk {
		case 0:
			entry.Checks, entry.Reason = []string{r.Check, r.SecondCheck}, "Both checks fail a slice that ships nothing visible."
		case 8:
			entry.Checks, entry.Reason = []string{r.OtherIssueCheck}, "The kind census fails a kind with no predicate."
		}
		entries = append(entries, entry)
	}
	return entries
}

func (r PremortemRig) Convert(entries []documents.PremortemEntry, dryRun bool) (documents.PremortemReport, error) {
	r.t.Helper()
	ctx := context.Background()
	tx, err := r.Database.Pool.Begin(ctx)
	if err != nil {
		r.t.Fatalf("begin the conversion: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	report, events, err := documents.ConvertPremortem(ctx, tx, events.NewBroker(), documents.PremortemConverter, documents.PremortemConverter, model.ServerReader, r.Issue, r.Slug, entries, dryRun)
	if err != nil {
		return documents.PremortemReport{}, err
	}
	retired := report.Lens.Address != nil && !report.AlreadyConverted
	if (!retired && len(events) != 0) || (retired && (len(events) != 1 || events[0].Type != model.DocumentRetiredEventType)) {
		r.t.Fatalf("the conversion answers the events %+v beside %+v, want the one document.retired of its retirement, and none where it retired nothing",
			events, report)
	}
	if err := tx.Commit(ctx); err != nil {
		r.t.Fatalf("commit the conversion: %v", err)
	}
	return report, nil
}

func (r PremortemRig) StoreCounts() [2]int {
	r.t.Helper()
	var counts [2]int
	if err := r.Database.Pool.QueryRow(context.Background(),
		`select (select count(*) from graph_nodes), (select count(*) from graph_tuples)`).Scan(&counts[0], &counts[1]); err != nil {
		r.t.Fatalf("count the store's nodes and tuples: %v", err)
	}
	return counts
}

func (r PremortemRig) Retirements(artifactID string) []string {
	r.t.Helper()
	reasons, err := apitest.ReadStrings(context.Background(), r.Database.Pool, `
		select payload->>'reason' from events where type = $1 and payload->>'artifact_id' = $2 order by id
	`, model.DocumentRetiredEventType, artifactID)
	if err != nil {
		r.t.Fatalf("read the document.retired events of %s: %v", artifactID, err)
	}
	return reasons
}
