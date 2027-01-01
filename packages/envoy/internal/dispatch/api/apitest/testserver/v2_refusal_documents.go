//go:build testhooks

package testserver

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
)

var heldV2Refusals = struct {
	sync.Mutex
	Bodies       map[HeldV2Refusal]int
	undocumented map[string]string
}{Bodies: map[HeldV2Refusal]int{}, undocumented: map[string]string{
	sourceMapRoute.Method + " " + sourceMapRoute.Pattern: "the server serves it among the files of the dashboard, and no document holds it",
}}

var sourceMapRoute = platform.SourceMapRoute(nil)

type HeldV2Refusal struct {
	Method, Pattern       string
	document              string
	status                int
	contentType, encoding string
	Body                  string
}

func holdV2Answers(w http.ResponseWriter, r *http.Request, route core.ApiRouteForTest) (http.ResponseWriter, func()) {
	if r.Method == http.MethodHead {
		return w, func() {}
	}
	seen := &apitest.RefusalSeen{ResponseWriter: w}
	return seen, func() {
		if seen.Refusal != nil && seen.Code != http.StatusNoContent && seen.Code != http.StatusNotModified {
			holdV2RefusalBody(route, seen.Code, seen.Header(), seen.Refusal.Bytes())
		}
	}
}

func holdV2RefusalBody(route core.ApiRouteForTest, status int, header http.Header, body []byte) {
	refusal := HeldV2Refusal{route.Method, route.Pattern, OpenAPIPathOf(route), status, header.Get("Content-Type"), header.Get("Content-Encoding"), string(body)}
	heldV2Refusals.Lock()
	defer heldV2Refusals.Unlock()
	heldV2Refusals.Bodies[refusal]++
}

// MadeUpReason is the reason of a route that a test makes up, for LeaveV2RouteUndocumented.
const MadeUpReason = "a route that the test makes up, in no table"

// LeaveV2RouteUndocumented names an /api/v2 route that a test mounts and no committed document has,
// and why. The check that ends the run then lists the route's refusals with that reason. It fails on
// a refusal of any other route that its document lacks, but for the source map's, and it holds a
// route that its document has, named here or not.
func LeaveV2RouteUndocumented(method, pattern, why string) {
	heldV2Refusals.Lock()
	defer heldV2Refusals.Unlock()
	heldV2Refusals.undocumented[method+" "+pattern] = why
}

func TakeHeldV2RefusalsOf(method, pattern string) map[HeldV2Refusal]int {
	heldV2Refusals.Lock()
	defer heldV2Refusals.Unlock()
	taken := map[HeldV2Refusal]int{}
	for refusal, count := range heldV2Refusals.Bodies {
		if refusal.Method == method && refusal.Pattern == pattern {
			taken[refusal] = count
			delete(heldV2Refusals.Bodies, refusal)
		}
	}
	return taken
}

func (refusal HeldV2Refusal) plain() ([]byte, error) {
	body := []byte(refusal.Body)
	if refusal.encoding != core.CompressedEncodingForTest {
		return body, nil
	}
	reader, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	body, err = io.ReadAll(reader)
	if closed := reader.Close(); err == nil {
		err = closed
	}
	return body, err
}

func (refusal HeldV2Refusal) documented(contract *TourContract) bool {
	return apitest.OpenAPIAt(contract.Document, "paths", refusal.Pattern, strings.ToLower(refusal.Method)) != nil
}

func (refusal HeldV2Refusal) Holds(contract *TourContract, body []byte) error {
	if !refusal.documented(contract) {
		return fmt.Errorf("%s has no operation %s %s; a test that mounts such a route names it and why (LeaveV2RouteUndocumented)",
			refusal.document, refusal.Method, refusal.Pattern)
	}
	header := http.Header{"Content-Type": {refusal.contentType}}
	return contract.answerHeld(refusal.Method, refusal.Pattern, refusal.status, header, body, true)
}

func (refusal HeldV2Refusal) Compare(other HeldV2Refusal) int {
	return cmp.Or(
		strings.Compare(refusal.Method, other.Method), strings.Compare(refusal.Pattern, other.Pattern),
		cmp.Compare(refusal.status, other.status), strings.Compare(refusal.contentType, other.contentType),
		strings.Compare(refusal.encoding, other.encoding), strings.Compare(refusal.Body, other.Body),
	)
}

func takeHeldV2Refusals() (report string, failed bool) {
	heldV2Refusals.Lock()
	defer heldV2Refusals.Unlock()
	return HeldV2Report(heldV2Refusals.Bodies, heldV2Refusals.undocumented, loadTourContract)
}

func HeldV2Report(bodies map[HeldV2Refusal]int, undocumented map[string]string, load func(document string) (*TourContract, error)) (report string, failed bool) {
	start := time.Now()
	held, distinct := 0, 0
	unheld := map[string]int{}
	contracts := map[string]*TourContract{}
	mismatches := map[string]*apitest.V2RefusalMismatch{}
	for _, refusal := range slices.SortedFunc(maps.Keys(bodies), HeldV2Refusal.Compare) {
		contract := contracts[refusal.document]
		if contract == nil {
			read, err := load(refusal.document)
			if err != nil {
				return fmt.Sprintf("FAIL: the /api/v2 refusal guard kept %d distinct refusal bodies and could not read %s to hold them to: %v\n",
					len(bodies), refusal.document, err), true
			}
			contract, contracts[refusal.document] = read, read
		}
		if name := refusal.Method + " " + refusal.Pattern; undocumented[name] != "" && !refusal.documented(contract) {
			unheld[name] += bodies[refusal]
			continue
		}
		held += bodies[refusal]
		distinct++
		body, err := refusal.plain()
		if err == nil {
			err = refusal.Holds(contract, body)
		}
		if err == nil {
			continue
		}
		var named struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(body, &named)
		key := fmt.Sprintf("%s %s %d %s", refusal.Method, refusal.Pattern, refusal.status, named.Code)
		if mismatch := mismatches[key]; mismatch != nil {
			mismatch.Count += bodies[refusal]
			continue
		}
		mismatches[key] = &apitest.V2RefusalMismatch{Count: bodies[refusal], First: err.Error()}
	}
	var out strings.Builder
	fmt.Fprintf(&out, "api: the /api/v2 refusal guard held %d refusal bodies, %d distinct, to their operations' documents in %s\n",
		held, distinct, time.Since(start).Round(time.Millisecond))
	for _, name := range slices.Sorted(maps.Keys(unheld)) {
		fmt.Fprintf(&out, "  not held: %s, %d answer(s): %s\n", name, unheld[name], undocumented[name])
	}
	if len(mismatches) == 0 {
		return out.String(), false
	}
	fmt.Fprintf(&out, "FAIL: %d /api/v2 refusal group(s) hold to no schema their operation's document declares at their status:\n",
		len(mismatches))
	for _, key := range slices.Sorted(maps.Keys(mismatches)) {
		mismatch := mismatches[key]
		fmt.Fprintf(&out, "  %s, %d answer(s); the first: %s\n", key, mismatch.Count, strings.ReplaceAll(mismatch.First, "\n", "\n    "))
	}
	out.WriteString("A row declares each refusal body its handler answers in its shape (routeShape.Refusals), at each status it answers it;\n")
	out.WriteString("the documents are regenerated with `go run -tags testhooks ./cmd/dispatch openapi` in packages/envoy.\n")
	return out.String(), true
}
