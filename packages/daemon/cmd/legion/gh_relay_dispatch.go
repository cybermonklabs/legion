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

var ghWorkflowDispatches = regexp.MustCompile(`^(/repos/[^/]+/[^/]+)/actions/workflows/([^/]+)/dispatches$`)

const ghRunsPage = 20

type ghDispatch struct {
	repo, workflow, ref string
}

const ghRunDetailsVersion = "2022-11-28"

type ghWorkflowRead struct {
	Read      time.Time `json:"read"`
	RequestID bool      `json:"request_id"`
}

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

func ghWorkflowKey(dispatch *ghDispatch) string {
	return strings.ToLower(dispatch.repo) + "/" + dispatch.workflow + "@" + dispatch.ref
}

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

func (k *ghKeyedWrite) refusedForKey(status int) bool {
	return k != nil && k.dispatch != nil && status == http.StatusUnprocessableEntity
}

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
	response, err := r.roundTrip(request)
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

const ghRefusalBound = 64 << 10

// ghReadRefusal reads the body of a dispatch GitHub refused with 422 up to ghRefusalBound, before
// the relay sends anything more for the call. A body that ends within the bound is read to its end
// and closed, so the quota observer writes the 422's receipt now, and response.Body then gives the
// same bytes again. A longer body, or one whose read fails, passes on as it came, the bytes read
// first; the refusal rule does not read a body past that bound, and the receipt of such a body
// comes when the relay closes it.
func ghReadRefusal(response *http.Response) []byte {
	read, err := io.ReadAll(io.LimitReader(response.Body, ghRefusalBound+1))
	if err == nil && len(read) <= ghRefusalBound {
		response.Body.Close()
		response.Body = io.NopCloser(bytes.NewReader(read))
		return read
	}
	response.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(read), response.Body), response.Body}
	return read
}

const ghUnknownDispatchText = "legion gh: GitHub refused this dispatch with 422 (%s), where the relay had added a request_id input, " +
	"so the relay sent it again as written, without request_id, and %s. Its outcome is unknown: a run may have started. " +
	"Check gh run list --workflow <w> --event workflow_dispatch, with <w> the workflow you dispatched, before you dispatch it again."

const ghUnknownDispatchKeyed = " To have this workflow's dispatches keyed, declare request_id in it as a string input and carry inputs.request_id in its run-name."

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

const ghUnfoundDispatchText = "legion gh: GitHub's answer to an earlier send of this dispatch was lost, and the relay found no run of the workflow " +
	"at the ref whose title holds that send's key, %s. Its outcome is unknown: a run may have started, and the relay sent nothing again. " +
	"Check gh run list --workflow <w> --event workflow_dispatch, with <w> the workflow you dispatched, for a run whose title holds %s " +
	"before you dispatch it again: the same dispatch made now is sent as a new one."

func ghUnfoundDispatch(id string) []byte {
	body, _ := json.Marshal(map[string]string{"message": fmt.Sprintf(ghUnfoundDispatchText, id, id)})
	return body
}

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
