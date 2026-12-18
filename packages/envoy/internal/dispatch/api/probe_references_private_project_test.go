// probe_references_private_project_test.go is a review probe for cybermonklabs/legion#10346: it
// asks whether the reads beside reference-targets that share its resolver answer a private
// project's records to a caller that does not read the project. Not for merge.
package api

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestProbe10346SiblingReadsOfAPrivateProject(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{})
	awaitSettled(t, rig.database, rig.private.document, rig.public.document)
	const secret = "PROBESECRETWORD"
	written := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.private.issue+"/comments",
		map[string]any{"body": secret + " see dispatch://" + rig.public.issue + " for context."}, brokerTestPerson)
	requireTaken(t, "comment on the private issue", written, http.StatusCreated)
	comment := decodeBody[model.Comment](t, written).ID
	denied := rig.deniedCallers(t)[0]
	enc := url.QueryEscape
	probes := []struct{ name, hidden, missing string }{
		{"v1 references to the private issue", "/api/v1/references?to=" + enc("dispatch://"+rig.private.issue),
			"/api/v1/references?to=" + enc("dispatch://"+missingIssue)},
		{"v2 references to the private issue", "/api/v2/references?to=" + enc("dispatch://"+rig.private.issue),
			"/api/v2/references?to=" + enc("dispatch://"+missingIssue)},
		{"v1 references to the private comment", "/api/v1/references?to=" + enc("dispatch://"+rig.private.issue+"/comment/"+comment),
			"/api/v1/references?to=" + enc("dispatch://"+missingIssue+"/comment/"+missingComment)},
		{"v1 references from the private comment", "/api/v1/references?from=" + enc("dispatch://"+rig.private.issue+"/comment/"+comment),
			"/api/v1/references?from=" + enc("dispatch://"+missingIssue+"/comment/"+missingComment)},
		{"v2 reference-reads of v1 references", "/api/v2/reference-reads?read=" + enc("/api/v1/references?to="+enc("dispatch://"+rig.private.issue)),
			"/api/v2/reference-reads?read=" + enc("/api/v1/references?to="+enc("dispatch://"+missingIssue))},
	}
	for _, probe := range probes {
		hidden := rig.answer(denied, http.MethodGet, probe.hidden, "", "")
		missing := rig.answer(denied, http.MethodGet, probe.missing, "", "")
		t.Logf("PROBE %s: hidden %d %.600s", probe.name, hidden.Code, strings.TrimSpace(hidden.Body.String()))
		t.Logf("PROBE %s: missing %d %.300s", probe.name, missing.Code, strings.TrimSpace(missing.Body.String()))
		if hidden.Code != missing.Code {
			t.Errorf("LEAK %s: unlisted person gets %d for the private record, %d for a missing one", probe.name, hidden.Code, missing.Code)
		}
		if title := "The documents of " + rig.private.project; strings.Contains(hidden.Body.String(), title) || strings.Contains(hidden.Body.String(), secret) {
			t.Errorf("LEAK %s: unlisted person's answer carries the private issue's title or the private comment's text", probe.name)
		}
		owner := dispatchRequest(t, rig.handler, http.MethodGet, probe.hidden, nil, brokerTestPerson)
		t.Logf("PROBE %s: owner control %d %.300s", probe.name, owner.Code, strings.TrimSpace(owner.Body.String()))
	}
	// Backlinks: the public issue's edges, read by the unlisted person, must not carry the private comment.
	var body string
	for attempt := 0; attempt < 40; attempt++ {
		owner := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/references?to="+enc("dispatch://"+rig.public.issue), nil, brokerTestPerson)
		if strings.Contains(owner.Body.String(), comment) {
			body = owner.Body.String()
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if body == "" {
		t.Errorf("PROBE backlink: control failed, the owner never saw the mention edge")
		return
	}
	t.Logf("PROBE backlink control (owner): %.400s", body)
	for _, path := range []string{"/api/v1/references?to=", "/api/v2/references?to="} {
		read := rig.answer(denied, http.MethodGet, path+enc("dispatch://"+rig.public.issue), "", "")
		t.Logf("PROBE backlink %s unlisted: %d %.800s", path, read.Code, strings.TrimSpace(read.Body.String()))
		if strings.Contains(read.Body.String(), comment) || strings.Contains(read.Body.String(), secret) {
			t.Errorf("LEAK backlink %s: the unlisted person reads the private comment's edge (id or text) at the public issue", path)
		}
	}
	t.Errorf("PROBE-END: forced failure so every log line prints")
}
