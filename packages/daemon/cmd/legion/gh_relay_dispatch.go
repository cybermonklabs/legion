package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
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
// name, the ref, and whether gh asked for the run's details in the answer (return_run_details).
type ghDispatch struct {
	repo, workflow, ref string
	details             bool
}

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
// body to send, with request_id the attempt's id, or nil: a dispatch it does not key is sent as it
// is, since GitHub refuses one that carries an input its workflow does not declare. A dispatch
// whose workflow takes no key, but that has an earlier attempt sent as written whose answer was
// lost (lostResend), keeps its key with its body as written, so its run finds that attempt
// (begin) and is told where to look (recover) rather than start a second run.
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
	_ = json.Unmarshal(document["return_run_details"], &dispatch.details)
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
		if !k.writes.lostResend(request.Context(), k.key) {
			return nil
		}
		return func() []byte { return body }
	}
	return func() []byte {
		var err error
		if inputs["request_id"], err = json.Marshal(k.attempt.ID); err != nil {
			return nil
		}
		if document["inputs"], err = json.Marshal(inputs); err != nil {
			return nil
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

// staleKey says whether a 422 to a keyed dispatch (refusedForKey) may be its key's fault. It drops
// the kept read of the workflow and reads the workflow's file at the ref again (declares), which
// keeps the new read. Where the workflow still takes the key, the 422 is the agent's own, and gh is
// handed it as GitHub wrote it, with nothing sent again. Where the workflow no longer takes the
// key, or the journal or the file cannot be read, the key may be the fault, and the dispatch goes
// again without it (refused).
func (k *ghKeyedWrite) staleKey(r *ghRelay, upstream *http.Request) bool {
	if err := k.writes.update(upstream.Context(), false, func(journal *ghKeyedJournal, _ time.Time) {
		delete(journal.Workflows, ghWorkflowKey(k.dispatch))
	}); err != nil {
		fmt.Fprintf(r.owner.stderr, "legion gh: could not drop the kept read of the workflow, so the refused dispatch is sent again without its key: %v\n", err)
		return true
	}
	declared, err := k.writes.declares(r, upstream, k.dispatch)
	if err != nil {
		fmt.Fprintf(r.owner.stderr, "legion gh: could not read whether the workflow still takes a request_id, so the refused dispatch is sent again without it: %v\n", err)
		return true
	}
	return !declared
}

// refused answers a 422 to a keyed dispatch whose key may be its fault (staleKey), whose send
// started no run. It sends the agent's own body once, unkeyed, answering with GitHub's answer to
// it, which the relay gives gh in place of the 422: the dispatch goes through, or GitHub answers
// the agent's own fault. The attempt stays open until that send's own answer (answered), marked
// Unkeyed and stamped as sent now: a run of the dispatch again after a lost answer is told that a
// run may have started that no look can find (recover), and starts no second one. A send of its
// own that fails before GitHub answers ends the handler, as the relay ends it for a transport
// failure of its own: that send may have reached GitHub, and gh must see the call fail rather than
// a 422 that may name an input the agent never wrote.
func (k *ghKeyedWrite) refused(r *ghRelay, upstream *http.Request) *http.Response {
	if err := k.writes.update(upstream.Context(), false, func(journal *ghKeyedJournal, now time.Time) {
		attempts := journal.Writes[k.key]
		for i := range attempts {
			if attempts[i].ID == k.attempt.ID {
				attempts[i].Unkeyed, attempts[i].Sent = true, now
			}
		}
	}); err != nil {
		fmt.Fprintf(r.owner.stderr, "legion gh: the refused dispatch could not be journaled, so a run of it again after a lost answer may start a second run: %v\n", err)
	}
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
	if err != nil {
		r.failed(request, err)
		panic(http.ErrAbortHandler)
	}
	return response
}

// ghLostUnkeyedAnswer is the answer a run of a dispatch again gets where an earlier send of it went
// out with no key and its answer was lost (recover): GitHub's answers name no such case, so the
// relay says it, with a 409, and names no value of the agent's.
var ghLostUnkeyedAnswer = []byte(`{"message":"legion gh: GitHub refused the relay's key on an earlier send of this dispatch, which then went out as written, and that send's answer was lost, so a run of it may have started that the relay cannot find. Look for it with gh run list --event workflow_dispatch on this workflow and ref; run this command again to dispatch anyway."}`)

// lostResend says whether the journal holds an attempt of key that went out with no key after
// GitHub refused it (refused), has no answer, and was sent within ghKeyedWindow.
func (w *ghKeyedWrites) lostResend(ctx context.Context, key string) bool {
	lost := false
	_ = w.update(ctx, false, func(journal *ghKeyedJournal, now time.Time) {
		for _, attempt := range journal.Writes[key] {
			lost = lost || attempt.Unkeyed && !attempt.Answered && now.Sub(attempt.Sent) < ghKeyedWindow
		}
	})
	return lost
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
// GitHub answers a dispatch with: 200 with the run's id and URLs where gh asked for them, else
// 204; or status 0 where no run holds the id.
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
	switch {
	case found == nil:
		return 0, nil, nil
	case !k.dispatch.details:
		return http.StatusNoContent, nil, nil
	}
	answer, err := json.Marshal(struct {
		ID      int64  `json:"workflow_run_id"`
		URL     string `json:"run_url"`
		HTMLURL string `json:"html_url"`
	}{found.ID, found.URL, found.HTMLURL})
	return http.StatusOK, answer, err
}
