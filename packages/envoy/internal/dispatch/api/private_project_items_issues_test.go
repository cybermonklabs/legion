package api

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// issueProbes are the probes of the routes of itemCheckedFirst in this file's group (itemProbe).
// A finding, a pointer and a risk take a lens that stands under the issue the path names, which
// onALens writes at a fixed id until the subtest ends; the lens write names its issue's spec
// (namingItsIssue), a node's state names the issue's own node, and a handoff takes a bearer
// credential (asUnlistedAgent).
var issueProbes = map[string]itemProbe{
	"POST /api/v1/issues/{key}/constraints":    {body: `{"standard":"ISO 9001","reference":"Clause 4.1."}`},
	"PUT /api/v1/issues/{key}/design-gates":    {body: `{"gates":[]}`},
	"GET /api/v1/issues/{key}/handoffs/bodies": {query: "?ids=" + probeHandoff},
	"POST /api/v1/issues/{key}/handoffs/{phase}": {
		body: `{"actor":{"kind":"session","id":"s1"},"body":"{\"summary\":\"Planned.\"}"}`, prepare: asUnlistedAgent,
	},
	"POST /api/v2/issues/{key}/handoffs": {
		body: `{"actor":{"kind":"session","id":"s1"},"phase":"plan","body":"{\"summary\":\"Planned.\"}"}`, prepare: asUnlistedAgent,
	},
	"POST /api/v1/issues/{key}/lenses": {body: `{"on":"dispatch://{key}/spec","kind":"trade-off"}`, prepare: namingItsIssue},
	"POST /api/v1/issues/{key}/nodes/{id}/findings": {
		wildcards: lensWildcard(findingLens), body: `{"text":"The import holds a lock."}`, prepare: onALens(findingLens, "trade-off"),
	},
	"POST /api/v1/issues/{key}/risks": {
		body:    `{"lens":"dispatch://lens/` + riskLens + `","heading":"The import stalls.","early_warning":"Rows stop.","prevention":"Batch it."}`,
		prepare: onALens(riskLens, graphstore.LensKindPreMortem),
	},
	"POST /api/v1/issues/{key}/nodes/{id}/pointers": {
		wildcards: lensWildcard(pointerLens), body: `{"kind":"has_kind","action":"retarget","from":"trade-off","to":"botec"}`,
		prepare: onALens(pointerLens, "trade-off"),
	},
	"POST /api/v1/issues/{key}/nodes/{id}/state": {wildcards: map[string]string{"id": "issue%2F{key}"}, body: `{"state":"live"}`},
}

const (
	// probeHandoff is the id the read of handoff bodies asks for: no handoff holds it, so the read
	// answers the issue's entry for it as null.
	probeHandoff = "8fece824-bbd9-4c00-b40b-06adb780c391"
	// findingLens, riskLens and pointerLens are the ids of the lenses onALens writes for the
	// finding, the risk and the pointer probes, one each, so no probe's write moves another's lens.
	findingLens = "0c60d21b-e5f1-4241-a9e9-1e809d4cfadb"
	riskLens    = "7815e359-64f8-4c8a-b4ab-c6b6ae012c6d"
	pointerLens = "ed57f24d-e3ad-4ffe-8837-1c56116ed00e"
)

// lensWildcard fills a /nodes/{id} path with the lens whose id is id, its store address one escaped
// segment, as nodePath writes it.
func lensWildcard(id string) map[string]string {
	return map[string]string{"id": url.PathEscape(graphstore.KindLens + "/" + id)}
}

// probedIssue is the key of the issue request's path names, the segment after /issues/.
func probedIssue(request *http.Request) string {
	_, after, _ := strings.Cut(request.URL.Path, "/issues/")
	key, _, _ := strings.Cut(after, "/")
	return key
}

// heldIssue is the issue request's path names, where it is one of the rig's two: the issue a
// probe's prepare writes to, where a missing issue has nothing to write to.
func heldIssue(rig *privateItemRig, request *http.Request) (string, bool) {
	key := probedIssue(request)
	return key, key == rig.public.issue || key == rig.private.issue
}

// replaceBody makes body request's body.
func replaceBody(request *http.Request, body []byte) {
	request.Body, request.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
}

// namingItsIssue writes the key of the issue the path names over each {key} of request's body: a
// write that names a node of the issue it is sent to.
func namingItsIssue(t *testing.T, _ *privateItemRig, request *http.Request) {
	t.Helper()
	body, err := io.ReadAll(request.Body)
	if err != nil {
		t.Fatalf("read the probe's body: %v", err)
	}
	replaceBody(request, bytes.ReplaceAll(body, []byte("{key}"), []byte(probedIssue(request))))
}

// onALens writes the lens id of kind on the issue the path names, where the rig holds that issue,
// and takes it gone when the subtest ends: so the lens a probe names stands under the issue the
// probe is sent to, the private project's included, and a handler that read the private issue
// would answer it as it answers no missing issue. The lens is written as invokeLens writes one
// (writeReasoningNodes), by the private project's owner, at the id the probe's path or body names.
func onALens(id, kind string) func(t *testing.T, rig *privateItemRig, request *http.Request) {
	return func(t *testing.T, rig *privateItemRig, request *http.Request) {
		t.Helper()
		issue, held := heldIssue(rig, request)
		if !held {
			return
		}
		ctx := context.Background()
		tx, err := rig.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the lens's write: %v", err)
		}
		defer tx.Rollback(ctx)
		owner := model.Actor{Kind: "user", ID: brokerTestPerson}
		if _, err := writeReasoningNodes(ctx, tx, reasoningWrite{
			reasoningCaller: reasoningCaller{proving: owner, recorded: owner}, issue: issue, at: time.Now(),
			nodes: []reasoningNode{newLens(id, kind, storedEnd{kind: graphstore.KindIssue, id: issue}, "", nil)},
		}); err != nil {
			t.Fatalf("write the %s lens %s on %s: %v", kind, id, issue, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the %s lens %s on %s: %v", kind, id, issue, err)
		}
		t.Cleanup(func() {
			gone := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue+nodePath(graphstore.KindLens+"/"+id, "state"),
				map[string]any{"state": graphstore.StateGone}, brokerTestPerson)
			if gone.Code != http.StatusOK {
				t.Errorf("take the lens %s on %s gone: status=%d body=%s", id, issue, gone.Code, gone.Body.String())
			}
		})
	}
}
