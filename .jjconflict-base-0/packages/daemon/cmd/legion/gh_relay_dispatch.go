package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// ghWorkflowDispatches is the REST path of a workflow's dispatch: the repository's path, and the
// workflow's id or file name.
var ghWorkflowDispatches = regexp.MustCompile(`^(/repos/[^/]+/[^/]+)/actions/workflows/([^/]+)/dispatches$`)

// ghRunsPage is how many runs a page of the run list holds: a page of 100 has measured about
// 13 KB a run, which takes a full page past the relay's read bound (ghRelayReplayBound).
const ghRunsPage = 20

// ghDispatch is a keyed workflow dispatch: the repository's REST path, the workflow's id or file
// name, and the ref.
type ghDispatch struct {
	repo, workflow, ref string
}

// ghRunDetailsVersion is the REST API version, and the one GitHub takes for a request that names
// none, in which a workflow dispatch answers with the run it started only where its body asks for
// it (`"return_run_details": true`), and with 204 where it does not. Version 2026-03-10 removed
// the parameter and answers every dispatch with its run.
const ghRunDetailsVersion = "2022-11-28"

// ghWorkflowRead is a read of a workflow's file at a ref: when, and whether its workflow_dispatch
// declares the input request_id.
type ghWorkflowRead struct {
	Read      time.Time `json:"read"`
	RequestID bool      `json:"request_id"`
}

// readDispatch reads body as a dispatch of the workflow k.dispatch names, which prepare read from
// the request's path, a JSON object with the ref and the inputs, and keys the write by the
// repository, the workflow, the ref and the inputs, where the workflow declares the input
// request_id at the ref (declares) and the inputs name none themselves. It answers what makes the
// body to send, with request_id the attempt's id and, where the request's API version is
// ghRunDetailsVersion, return_run_details, so GitHub answers the send with the run it started
// whatever gh asked; or nil: a dispatch it does not key is sent as it is, since GitHub refuses one
// that carries an input its workflow does not declare.
func (k *ghKeyedWrite) readDispatch(r *ghRelay, request *http.Request, body []byte) func() []byte {
	var document map[string]json.RawMessage
	var ref string
	if json.Unmarshal(body, &document) != nil || json.Unmarshal(document["ref"], &ref) != nil || ref == "" {
		return nil
	}
	inputs := map[string]json.RawMessage{}
	if raw := document["inputs"]; len(raw) > 0 && string(raw) != "null" && json.Unmarshal(raw, &inputs) != nil {
		return nil
	}
	if _, named := inputs["request_id"]; named {
		return nil
	}
	dispatch := k.dispatch
	dispatch.ref = ref
	version := request.Header.Get("X-GitHub-Api-Version")
	asks := version == "" || version == ghRunDetailsVersion
	canonical, err := json.Marshal(inputs)
	if err != nil {
		return nil
	}
	sum := sha256.Sum256([]byte(k.writes.session + "\x00" + strings.ToLower(dispatch.repo) + "\x00" + dispatch.workflow + "\x00" + ref + "\x00" + string(canonical)))
	k.key, k.original = hex.EncodeToString(sum[:]), body
	declared, err := k.writes.declares(r, request, dispatch)
	if err != nil {
		fmt.Fprintf(r.owner.stderr, "legion gh: could not read whether the workflow takes a request_id, so the dispatch is sent with no key: %v\n", err)
		return nil
	}
	if !declared {
		return nil
	}
	return func() []byte {
		var err error
		if inputs["request_id"], err = json.Marshal(k.attempt.ID); err != nil {
			return nil
		}
		if document["inputs"], err = json.Marshal(inputs); err != nil {
			return nil
		}
		if asks {
			document["return_run_details"] = json.RawMessage("true")
		}
		keyed, err := json.Marshal(document)
		if err != nil {
			return nil
		}
		return keyed
	}
}

// ghWorkflowKey names a dispatch's workflow at its ref in the journal.
func ghWorkflowKey(dispatch *ghDispatch) string {
	return strings.ToLower(dispatch.repo) + "/" + dispatch.workflow + "@" + dispatch.ref
}

// declares says whether dispatch's workflow declares the input request_id at its ref. A read of
// the last ghKeyedWindow, kept in the journal, answers it; otherwise it reads the workflow's file
// at the ref (`GET /repos/{owner}/{repo}/contents/{path}?ref=`), and keeps what it read. A workflow
// the dispatch names by its id is first read for its file's path (`GET
// /repos/{owner}/{repo}/actions/workflows/{id}`) once, which the journal keeps as well. A 422 to a
// keyed dispatch drops the kept read (refused).
func (w *ghKeyedWrites) declares(r *ghRelay, upstream *http.Request, dispatch *ghDispatch) (bool, error) {
	key, workflow := ghWorkflowKey(dispatch), strings.ToLower(dispatch.repo)+"/"+dispatch.workflow
	var kept *bool
	var path string
	if err := w.update(upstream.Context(), false, func(journal *ghKeyedJournal, now time.Time) {
		if read, found := journal.Workflows[key]; found && now.Sub(read.Read) < ghKeyedWindow {
			kept = &read.RequestID
		}
		path = journal.Paths[workflow]
	}); err != nil {
		return false, err
	}
	if kept != nil {
		return *kept, nil
	}
	if path == "" && (strings.HasSuffix(dispatch.workflow, ".yml") || strings.HasSuffix(dispatch.workflow, ".yaml")) {
		path = ".github/workflows/" + dispatch.workflow
	}
	if path == "" {
		body, err := ghKeyedRead(r, upstream, http.MethodGet, dispatch.repo+"/actions/workflows/"+dispatch.workflow, nil)
		if err != nil {
			return false, err
		}
		var read struct {
			Path string `json:"path"`
		}
		if json.Unmarshal(body, &read) != nil || read.Path == "" {
			return false, errGhKeyedRead
		}
		path = read.Path
	}
	body, err := ghKeyedRead(r, upstream, http.MethodGet,
		dispatch.repo+"/contents/"+strings.ReplaceAll(url.PathEscape(path), "%2F", "/")+"?ref="+url.QueryEscape(dispatch.ref), nil)
	if err != nil {
		return false, err
	}
	var file struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	if json.Unmarshal(body, &file) != nil || file.Encoding != "base64" {
		return false, errGhKeyedRead
	}
	text, err := base64.StdEncoding.DecodeString(file.Content)
	if err != nil {
		return false, errGhKeyedRead
	}
	declared := ghDeclaresRequestID(text)
	err = w.update(upstream.Context(), false, func(journal *ghKeyedJournal, now time.Time) {
		journal.Workflows[key] = ghWorkflowRead{Read: now, RequestID: declared}
		journal.Paths[workflow] = path
	})
	return declared, err
}

// refusedForKey says whether status is a 422 to a keyed dispatch. GitHub answers 422 to a dispatch
// carrying an input its workflow does not declare, which the relay's request_id is where its kept
// read of the workflow has gone stale, and to faults of the agent's own dispatch (staleKey tells
// them apart).
func (k *ghKeyedWrite) refusedForKey(status int) bool {
	return k != nil && k.dispatch != nil && status == http.StatusUnprocessableEntity
}

// staleKey says whether a 422 to a keyed dispatch (refusedForKey) may be its key's fault, and
// whether a read showed it is (shown). It drops the kept read of the workflow and reads the
// workflow's file at the ref again (declares), which keeps the new read. Where the workflow still
// takes the key, the 422 is the agent's own, and gh is handed it as GitHub wrote it, with nothing
// sent again. Where the workflow no longer takes the key, shown, or the journal or the file cannot
// be read, the key may be the fault, and the dispatch goes again without it (refused).
func (k *ghKeyedWrite) staleKey(r *ghRelay, upstream *http.Request) (stale, shown bool) {
	if err := k.writes.update(upstream.Context(), false, func(journal *ghKeyedJournal, _ time.Time) {
		delete(journal.Workflows, ghWorkflowKey(k.dispatch))
	}); err != nil {
		fmt.Fprintf(r.owner.stderr, "legion gh: could not drop the kept read of the workflow, so the refused dispatch is sent again without its key: %v\n", err)
		return true, false
	}
	declared, err := k.writes.declares(r, upstream, k.dispatch)
	if err != nil {
		fmt.Fprintf(r.owner.stderr, "legion gh: could not read whether the workflow still takes a request_id, so the refused dispatch is sent again without it: %v\n", err)
		return true, false
	}
	return !declared, !declared
}

// refused answers a 422 to a keyed dispatch whose key may be its fault (staleKey), whose send
// started no run. It marks the attempt answered (answered), so nothing the relay records holds a
// later identical dispatch, and sends the agent's own body once, unkeyed, answering with GitHub's
// answer to it in place of the 422: the dispatch goes through, or GitHub answers the agent's own
// fault. That send carries no request_id, so no look could tell its run from another agent's.
// Where its answer is lost, or GitHub answers it with a 5xx, its outcome is unknown, and gh is told
// so (ghUnknownDispatch), never handed a 422 that may name an input the agent never wrote, or a run
// that may be another agent's. refusal is the 422's body, and shown says a read showed the workflow
// no longer takes the key (staleKey).
func (k *ghKeyedWrite) refused(r *ghRelay, upstream *http.Request, refusal []byte, shown bool) *http.Response {
	k.answered(upstream.Context(), http.StatusUnprocessableEntity)
	request, err := http.NewRequestWithContext(upstream.Context(), http.MethodPost, upstream.URL.String(), bytes.NewReader(k.original))
	if err != nil {
		r.failed(upstream, err)
		panic(http.ErrAbortHandler)
	}
	request.Header = upstream.Header.Clone()
	request.Header.Set("Content-Length", strconv.Itoa(len(k.original)))
	request.ContentLength = int64(len(k.original))
	response, err := r.transport.RoundTrip(request)
	r.owner.call.observe(r.kind, request, response, err)
	switch {
	case err != nil:
		r.failed(request, err)
		return ghUnknownDispatch(refusal, http.StatusBadGateway, "that send's answer was lost", shown)
	case response.StatusCode >= http.StatusInternalServerError:
		response.Body.Close()
		return ghUnknownDispatch(refusal, response.StatusCode, "GitHub answered that send with "+strconv.Itoa(response.StatusCode), shown)
	}
	return response
}

// ghRefusalBound bounds the read of a 422's body for its message (refused).
const ghRefusalBound = 64 << 10

// ghUnknownDispatchText is gh's message for a dispatch sent again without its key whose answer the
// relay does not have: GitHub's message in the 422, then what became of the send again.
const ghUnknownDispatchText = "legion gh: GitHub refused this dispatch with 422 (%s), where the relay had added a request_id input, " +
	"so the relay sent it again as written, without request_id, and %s. Its outcome is unknown: a run may have started. " +
	"Check gh run list --workflow <w> --event workflow_dispatch, with <w> the workflow you dispatched, before you dispatch it again."

// ghUnknownDispatchKeyed ends ghUnknownDispatchText where a read showed the workflow no longer takes
// the key: what it would need to have its dispatches keyed. Where the read failed, the workflow may
// take the key already, and the 422 be the agent's own, so the message says nothing of it.
const ghUnknownDispatchKeyed = " To have this workflow's dispatches keyed, declare request_id in it as a string input and carry inputs.request_id in its run-name."

// ghUnknownDispatch is gh's answer to a dispatch the relay sent again without its key and has no
// answer for (refused): status, and a JSON message that says the outcome is unknown, where to look,
// and GitHub's own message in refusal, the 422, and, where shown, what the workflow would need to
// have its dispatches keyed (ghUnknownDispatchKeyed). It names the workflow by its place, as legion
// gh prints no value a person gave it (ghroute.Shown).
func ghUnknownDispatch(refusal []byte, status int, what string, shown bool) *http.Response {
	var refused struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(refusal, &refused) != nil || refused.Message == "" {
		refused.Message = "GitHub gave no message"
	}
	message := fmt.Sprintf(ghUnknownDispatchText, refused.Message, what)
	if shown {
		message += ghUnknownDispatchKeyed
	}
	body, _ := json.Marshal(map[string]string{"message": message})
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json; charset=utf-8"}},
		ContentLength: int64(len(body)), Body: io.NopCloser(bytes.NewReader(body))}
}

// ghUnfoundDispatchText is gh's message for a dispatch whose earlier send's answer was lost and
// whose run no look found (recover): that send's key, which its run's title would hold, twice.
const ghUnfoundDispatchText = "legion gh: GitHub's answer to an earlier send of this dispatch was lost, and the relay found no run of the workflow " +
	"at the ref whose title holds that send's key, %s. Its outcome is unknown: a run may have started, and the relay sent nothing again. " +
	"Check gh run list --workflow <w> --event workflow_dispatch, with <w> the workflow you dispatched, for a run whose title holds %s " +
	"before you dispatch it again: the same dispatch made now is sent as a new one."

// ghUnfoundDispatch is gh's answer, a JSON message, to a dispatch whose earlier send's answer was
// lost and whose run no look found (recover), id that send's key. It names the workflow by its
// place, as legion gh prints no value a person gave it (ghroute.Shown).
func ghUnfoundDispatch(id string) []byte {
	body, _ := json.Marshal(map[string]string{"message": fmt.Sprintf(ghUnfoundDispatchText, id, id)})
	return body
}

// ghDeclaresRequestID says whether workflow, a workflow file, takes a keyed dispatch: it declares
// the input request_id under `on.workflow_dispatch.inputs` as a string, its type left out or
// string, and its top-level run-name carries `inputs.request_id` into the run's title, where a run
// of the dispatch again looks for it (recoverDispatch). A workflow that declares the input without
// such a run-name is no keyed one: its run could never be found, and the input may mean something
// of its own. Nor is one that declares it of another type, a choice or a number: GitHub would
// refuse the attempt's id with a 422 that names request_id, an input the agent never wrote. A file
// that does not parse takes none.
func ghDeclaresRequestID(workflow []byte) bool {
	var document yaml.Node
	if yaml.Unmarshal(workflow, &document) != nil || len(document.Content) != 1 {
		return false
	}
	root := document.Content[0]
	if title := ghYAMLMember(root, "run-name"); title == nil || title.Kind != yaml.ScalarNode || !strings.Contains(title.Value, "inputs.request_id") {
		return false
	}
	node := root
	for _, name := range []string{"on", "workflow_dispatch", "inputs", "request_id"} {
		if node = ghYAMLMember(node, name); node == nil {
			return false
		}
	}
	kind := ghYAMLMember(node, "type")
	return kind == nil || kind.Kind == yaml.ScalarNode && kind.Value == "string"
}

// ghYAMLMember is the value of mapping's member name, or nil where mapping is no mapping or holds
// no such member.
func ghYAMLMember(mapping *yaml.Node, name string) *yaml.Node {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == name {
			return mapping.Content[i+1]
		}
	}
	return nil
}

// recoverDispatch looks once for the run the attempt's dispatch made: it lists the workflow's
// dispatched runs at the ref created since the attempt's send less the clock margin, a page of
// ghRunsPage at a time, and takes the lowest run whose title holds the attempt's id, the
// workflow's run-name putting it there. look waits and looks again. It answers the status and body
// GitHub answers a dispatch with that asked for its run (readDispatch): 200 with the run's
// workflow_run_id, run_url and html_url; or status 0 where no run holds the id.
func (k *ghKeyedWrite) recoverDispatch(r *ghRelay, upstream *http.Request) (int, []byte, error) {
	branch := strings.TrimPrefix(strings.TrimPrefix(k.dispatch.ref, "refs/heads/"), "refs/tags/")
	created := ">=" + k.floor().UTC().Format(time.RFC3339)
	type run struct {
		ID           int64  `json:"id"`
		DisplayTitle string `json:"display_title"`
		URL          string `json:"url"`
		HTMLURL      string `json:"html_url"`
	}
	var found *run
	for page := 1; page <= ghKeyedPages; page++ {
		query := url.Values{"event": {"workflow_dispatch"}, "branch": {branch}, "created": {created},
			"per_page": {strconv.Itoa(ghRunsPage)}, "page": {strconv.Itoa(page)}}
		body, err := ghKeyedRead(r, upstream, http.MethodGet, k.dispatch.repo+"/actions/workflows/"+k.dispatch.workflow+"/runs?"+query.Encode(), nil)
		if err != nil {
			return 0, nil, err
		}
		var listed struct {
			Runs []run `json:"workflow_runs"`
		}
		if json.Unmarshal(body, &listed) != nil {
			return 0, nil, errGhKeyedRead
		}
		for i, candidate := range listed.Runs {
			if strings.Contains(candidate.DisplayTitle, k.attempt.ID) && (found == nil || candidate.ID < found.ID) {
				found = &listed.Runs[i]
			}
		}
		if len(listed.Runs) < ghRunsPage {
			break
		}
	}
	if found == nil {
		return 0, nil, nil
	}
	answer, err := json.Marshal(struct {
		ID      int64  `json:"workflow_run_id"`
		URL     string `json:"run_url"`
		HTMLURL string `json:"html_url"`
	}{found.ID, found.URL, found.HTMLURL})
	return http.StatusOK, answer, err
}
