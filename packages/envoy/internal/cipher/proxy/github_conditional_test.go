package proxy

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/alonetest"
	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

const conditionalHost = "api.github.com"

func newGitHubConditionalRig(t *testing.T, options Options) *rig {
	t.Helper()
	rules := proxyrules.Rules{
		Kinds: []proxyrules.Kind{swapKind(workerKind, []string{conditionalHost, boundHost}, "authorization")},
		Names: []proxyrules.Binding{swapBinding(workerName, workerKind)},
	}
	return newServedRig(t, []string{conditionalHost}, rules, options)
}

// conditionalRead reuses the rig's request builder, including its context bound, and accepts
// multiple values for a field. It waits for the call line that names its answer's id, which the
// proxy writes once the body copy, and so the cache store, has finished, before another request
// can depend on that store. It waits for that line, not for one more line than before: a call cut
// part way writes its line as its handler aborts, which can be after a later request has started.
func conditionalRead(t *testing.T, r *rig, client *http.Client, method, target string, header http.Header) (*http.Response, string) {
	t.Helper()
	request, err := newRequest(testwait.Context(t), method, target, "")
	if err != nil {
		t.Fatal(err)
	}
	request.Header = header.Clone()
	if request.Header == nil {
		request.Header = make(http.Header)
	}
	if _, ok := request.Header["Authorization"]; !ok {
		request.Header.Set("Authorization", "Bearer "+workerPlaceholder)
	}
	got, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body := bodyOf(t, got)
	if got.Header.Get(forwardedHeader) != "true" {
		t.Fatalf("request was not forwarded: status %d, body %q", got.StatusCode, body)
	}
	id := got.Header.Get(answer.Header)
	if id == "" {
		t.Fatalf("the answer carries no %s: status %d, body %q", answer.Header, got.StatusCode, body)
	}
	testwait.Until(t, "the proxy to write the call line of answer "+id, func() ([]logLine, bool) {
		lines := linesNaming(r.logs.calls(), id)
		return lines, len(lines) > 0
	})
	return got, body
}

func conditionalGet(t *testing.T, r *rig, client *http.Client, path string, header http.Header) (*http.Response, string) {
	t.Helper()
	return conditionalRead(t, r, client, http.MethodGet, "https://"+conditionalHost+path, header)
}

func conditionalValidator(t *testing.T, r *rig, etag, modified string) {
	t.Helper()
	seen := r.requests()
	last := seen[len(seen)-1]
	if got := last.Header.Get("If-None-Match"); got != etag {
		t.Errorf("%s?%s sent If-None-Match %q, want %q", last.Path, last.Query, got, etag)
	}
	if got := last.Header.Get("If-Modified-Since"); got != modified {
		t.Errorf("%s?%s sent If-Modified-Since %q, want %q", last.Path, last.Query, got, modified)
	}
}

func conditionalAnswer(status int, header http.Header, body string) proxyrulestest.Answer {
	return func(w http.ResponseWriter, _ *http.Request, _ proxyrulestest.Request) bool {
		for name, values := range header {
			w.Header()[name] = append([]string(nil), values...)
		}
		w.WriteHeader(status)
		io.WriteString(w, body)
		return true
	}
}

func TestGitHubConditionalRevalidate(t *testing.T) {
	r := newGitHubConditionalRig(t, Options{})
	// Exercise Connection-nominated response fields on HTTP/1 upstream. Other rows keep
	// the rig's HTTP/2 upstream, and TestMain still exercises both caller protocols here.
	var upstreamProtocols http.Protocols
	upstreamProtocols.SetHTTP1(true)
	r.proxy.upstream.Protocols = &upstreamProtocols
	client := r.client(workerPlaceholder)
	r.answerWith(conditionalAnswer(http.StatusOK, http.Header{
		"Etag": {`"first"`}, "Last-Modified": {"Wed, 04 Nov 2026 09:00:00 GMT"},
		"X-Response": {"original"}, "X-Unchanged": {"kept"},
	}, "first body"))
	answer, body := conditionalGet(t, r, client, "/repos/acme/project", nil)
	if answer.StatusCode != 200 || body != "first body" {
		t.Fatalf("first answer = %d %q", answer.StatusCode, body)
	}
	conditionalValidator(t, r, "", "")
	r.answerWith(conditionalAnswer(http.StatusNotModified, http.Header{
		"Etag": {`"validated"`}, "X-Response": {"updated", "second value"},
		"Content-Length": {"987"}, "Connection": {"X-Hop"}, "X-Hop": {"connection only"},
	}, ""))
	answer, body = conditionalGet(t, r, client, "/repos/acme/project", nil)
	conditionalValidator(t, r, `"first"`, "")
	if answer.StatusCode != 200 || body != "first body" || answer.Header.Get("X-Unchanged") != "kept" || !reflect.DeepEqual(answer.Header.Values("X-Response"), []string{"updated", "second value"}) {
		t.Fatalf("revalidated answer = %d %q %v", answer.StatusCode, body, answer.Header)
	}
	if answer.ContentLength != int64(len(body)) || answer.Header.Get("X-Hop") != "" {
		t.Fatalf("replay retained connection metadata: length %d, headers %v", answer.ContentLength, answer.Header)
	}
	r.answerWith(conditionalAnswer(http.StatusOK, http.Header{"Etag": {`"changed"`}}, "changed body"))
	answer, body = conditionalGet(t, r, client, "/repos/acme/project", nil)
	conditionalValidator(t, r, `"validated"`, "")
	if answer.StatusCode != 200 || body != "changed body" {
		t.Fatalf("changed answer = %d %q", answer.StatusCode, body)
	}
	r.answerWith(conditionalAnswer(http.StatusNotModified, nil, ""))
	answer, body = conditionalGet(t, r, client, "/repos/acme/project", nil)
	conditionalValidator(t, r, `"changed"`, "")
	if answer.StatusCode != 200 || body != "changed body" {
		t.Fatalf("replacement replay = %d %q", answer.StatusCode, body)
	}
	if len(r.requests()) != 4 {
		t.Fatalf("upstream received %d requests, want all four", len(r.requests()))
	}
}

func TestGitHubConditionalStoreIgnoresConnectionFields(t *testing.T) {
	r := newGitHubConditionalRig(t, Options{})
	var protocols http.Protocols
	protocols.SetHTTP1(true)
	r.proxy.upstream.Protocols = &protocols
	client := r.client(workerPlaceholder)
	r.answerWith(conditionalAnswer(200, http.Header{
		"Etag": {`"representation"`}, "Connection": {"Set-Cookie, Cache-Control, Vary"},
		"Set-Cookie": {"connection=value"}, "Cache-Control": {"no-store"}, "Vary": {"*"},
	}, "stored body"))
	conditionalGet(t, r, client, "/connection-fields", nil)
	r.answerWith(conditionalAnswer(304, http.Header{
		"Etag": {`"updated"`}, "Connection": {"Set-Cookie, Cache-Control, Vary"},
		"Set-Cookie": {"connection=value"}, "Cache-Control": {"no-store"}, "Vary": {"*"},
	}, ""))
	answer, body := conditionalGet(t, r, client, "/connection-fields", nil)
	conditionalValidator(t, r, `"representation"`, "")
	if answer.StatusCode != 200 || body != "stored body" {
		t.Fatalf("connection fields prevented storage: %d %q", answer.StatusCode, body)
	}
	r.answerWith(conditionalAnswer(304, nil, ""))
	conditionalGet(t, r, client, "/connection-fields", nil)
	conditionalValidator(t, r, `"updated"`, "")
}

func TestGitHubConditionalConfiguredAPIHost(t *testing.T) {
	rules := proxyrules.Rules{
		Kinds: []proxyrules.Kind{swapKind(workerKind, []string{boundHost, conditionalHost}, "authorization")},
		Names: []proxyrules.Binding{swapBinding(workerName, workerKind)},
	}
	r := newServedRig(t, []string{conditionalHost}, rules, Options{GitHubAPIHost: boundHost})
	client := r.client(workerPlaceholder)
	r.answerWith(conditionalAnswer(200, http.Header{"Etag": {`"stand-in"`}}, "stand-in body"))
	conditionalRead(t, r, client, http.MethodGet, "https://"+boundHost+"/configured", nil)
	r.answerWith(conditionalAnswer(304, nil, ""))
	answer, body := conditionalRead(t, r, client, http.MethodGet, "https://"+boundHost+"/configured", nil)
	conditionalValidator(t, r, `"stand-in"`, "")
	if answer.StatusCode != 200 || body != "stand-in body" {
		t.Fatalf("configured API replay = %d %q", answer.StatusCode, body)
	}
	fields := r.logs.callsAtLeast(t, 2)[1].fields
	if fields["cache"] != "revalidated" || fields["upstream_status"] != int64(304) {
		t.Fatalf("configured API call = %v", fields)
	}
	r.answerWith(conditionalAnswer(200, http.Header{"Etag": {`"not-configured"`}}, "not configured"))
	for range 2 {
		conditionalGet(t, r, client, "/configured", nil)
		conditionalValidator(t, r, "", "")
	}
	if _, ok := r.logs.callsAtLeast(t, 4)[3].fields["cache"]; ok {
		t.Fatal("the unconfigured default host still used the conditional cache")
	}
}

func TestGitHubConditionalCallerValidators(t *testing.T) {
	for _, field := range []string{"If-None-Match", "If-Modified-Since"} {
		t.Run(field, func(t *testing.T) {
			r := newGitHubConditionalRig(t, Options{})
			client := r.client(workerPlaceholder)
			own := `W/"caller", "other"`
			if field == "If-Modified-Since" {
				own = "Wed, 04 Nov 2026 09:00:00 GMT"
			}
			// Use a fresh path for each own-validator answer. Neither a 304 nor a
			// storable-looking 200 from that path may create a cache entry.
			for _, status := range []int{http.StatusNotModified, http.StatusOK} {
				path := fmt.Sprintf("/caller/%d", status)
				r.answerWith(conditionalAnswer(status, http.Header{"Etag": {`"upstream"`}}, "caller body"))
				answer, _ := conditionalGet(t, r, client, path, http.Header{field: {own}})
				seen := r.requests()
				if got := seen[len(seen)-1].Header.Get(field); got != own || answer.StatusCode != status {
					t.Fatalf("own validator = %q, status %d, want %q and %d", got, answer.StatusCode, own, status)
				}
				r.answerWith(conditionalAnswer(http.StatusOK, http.Header{"Etag": {`"new"`}}, "new body"))
				conditionalGet(t, r, client, path, nil)
				conditionalValidator(t, r, "", "")
			}
			// A caller's validator also bypasses an existing entry, without changing it.
			r.answerWith(conditionalAnswer(http.StatusNotModified, http.Header{"Etag": {`"not-ours"`}}, ""))
			answer, body := conditionalGet(t, r, client, "/caller/200", http.Header{field: {own}})
			seen := r.requests()
			if got := seen[len(seen)-1].Header.Get(field); got != own {
				t.Fatalf("warm-cache own validator = %q, want %q", got, own)
			}
			if answer.StatusCode != 304 || body != "" {
				t.Fatalf("caller got a cached body: %d %q", answer.StatusCode, body)
			}
			conditionalGet(t, r, client, "/caller/200", nil)
			conditionalValidator(t, r, `"new"`, "")
		})
	}
}

func TestGitHubConditionalKeyVariants(t *testing.T) {
	for _, row := range []struct {
		name, firstPath, nextPath string
		first, next               http.Header
		vary                      string
	}{
		{name: "exact query", firstPath: "/key?a=1&b=2", nextPath: "/key?b=2&a=1"},
		{name: "query value", firstPath: "/key?a=1", nextPath: "/key?a=2"},
		{name: "escaped path", firstPath: "/key/a%2Fb", nextPath: "/key/a/b"},
		{name: "Accept", first: http.Header{"Accept": {"application/json"}}, next: http.Header{"Accept": {"application/vnd.github+json"}}},
		{name: "Accept-Encoding", first: http.Header{"Accept-Encoding": {"identity"}}, next: http.Header{"Accept-Encoding": {"gzip"}}},
		{name: "API version", first: http.Header{"X-Github-Api-Version": {"2022-11-28"}}, next: http.Header{"X-Github-Api-Version": {"2026-01-01"}}},
		{name: "Vary requested with", vary: "Accept, Authorization, X-Requested-With", first: http.Header{"X-Requested-With": {"first"}}, next: http.Header{"X-Requested-With": {"second"}}},
		{name: "Vary arbitrary", vary: "X-Custom-Representation", first: http.Header{"X-Custom-Representation": {"a", "bc"}}, next: http.Header{"X-Custom-Representation": {"ab", "c"}}},
		{name: "Vary absent versus empty", vary: "X-Custom-Representation", next: http.Header{"X-Custom-Representation": {""}}},
		{name: "ordered authorization", vary: "Authorization", first: http.Header{"Authorization": {"Bearer " + workerPlaceholder, "aux-alpha", "aux-beta"}}, next: http.Header{"Authorization": {"Bearer " + workerPlaceholder, "aux-beta", "aux-alpha"}}},
		{name: "authorization boundaries", vary: "Authorization", first: http.Header{"Authorization": {"Bearer " + workerPlaceholder, "abc", "def"}}, next: http.Header{"Authorization": {"Bearer " + workerPlaceholder, "abcd", "ef"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newGitHubConditionalRig(t, Options{})
			client := r.client(workerPlaceholder)
			first, next := row.firstPath, row.nextPath
			if first == "" {
				first = "/key"
			}
			if next == "" {
				next = first
			}
			r.answerWith(conditionalAnswer(http.StatusOK, http.Header{"Etag": {`"variant"`}, "Vary": {row.vary}}, "representation"))
			conditionalGet(t, r, client, first, row.first)
			conditionalGet(t, r, client, next, row.next)
			conditionalValidator(t, r, "", "")
			r.answerWith(conditionalAnswer(http.StatusNotModified, nil, ""))
			answer, body := conditionalGet(t, r, client, first, row.first)
			conditionalValidator(t, r, `"variant"`, "")
			if answer.StatusCode != 200 || body != "representation" {
				t.Fatalf("original variant = %d %q", answer.StatusCode, body)
			}
		})
	}
}

// TestGitHubConditionalKeyTokensAndRemint: an entry is keyed by the grant the call is handled
// for and by the token the swap put in. A grant of another token, and a grant of the same token
// bytes, each send no validator on their first GET of a URL another grant stored. A remint of the
// same grant cannot match its old token's entry, and a remint into another grant's token bytes
// cannot match that grant's entry. No grant id, token or placeholder is retained in plaintext.
func TestGitHubConditionalKeyTokensAndRemint(t *testing.T) {
	const nextToken = "ghp-another-fixture-token"
	otherPlaceholder := placeholder.Prefix + strings.Repeat("Z", 32)
	sameTokenPlaceholder := placeholder.Prefix + strings.Repeat("Y", 32)
	r := newGitHubConditionalRig(t, Options{})
	firstClient := r.client(workerPlaceholder)
	second := testConnection()
	second.GrantID = "another-grant"
	second.Names = map[string]requests.AirlockGrantName{workerName: {Slots: map[string]string{requests.SlotValue: otherPlaceholder}}}
	r.grants.setConnection(otherPlaceholder, second)
	r.grants.setValues(second.GrantID, storedValues(workerName, nextToken))
	secondClient := r.client(otherPlaceholder)
	// A third grant holds the first grant's own token bytes, so its key differs from the first
	// grant's by the grant id alone.
	third := testConnection()
	third.GrantID = "same-token-grant"
	third.Names = map[string]requests.AirlockGrantName{workerName: {Slots: map[string]string{requests.SlotValue: sameTokenPlaceholder}}}
	r.grants.setConnection(sameTokenPlaceholder, third)
	r.grants.setValues(third.GrantID, storedValues(workerName, workerValue))
	thirdClient := r.client(sameTokenPlaceholder)
	retained := []string{workerValue, nextToken, workerPlaceholder, otherPlaceholder, sameTokenPlaceholder, testGrantID, second.GrantID, third.GrantID}
	r.answerWith(conditionalAnswer(http.StatusOK, http.Header{"Etag": {`"token-entry"`}, "Vary": {"X-Credential-Context"}}, "safe body"))
	header := http.Header{"X-Credential-Context": {"fixture context"}}
	conditionalGet(t, r, firstClient, "/token?exact=1", header)
	for _, other := range []struct {
		client           *http.Client
		placeholder, got string
	}{{secondClient, otherPlaceholder, "Bearer " + nextToken}, {thirdClient, sameTokenPlaceholder, "Bearer " + workerValue}} {
		otherHeader := header.Clone()
		otherHeader.Set("Authorization", "Bearer "+other.placeholder)
		conditionalGet(t, r, other.client, "/token?exact=1", otherHeader)
		conditionalValidator(t, r, "", "")
		if sentAuthorization(r) != other.got {
			t.Fatal("another grant's GET did not carry the token its row names")
		}
	}
	conditionalAssertNoTokens(t, &r.proxy.githubCache, retained...)
	conditionalGet(t, r, firstClient, "/remint", nil)

	// The same grant and placeholder now mint another token. Its old token's entry cannot
	// match, even though neither the grant nor the request changed.
	r.grants.setValues(testGrantID, storedValues(workerName, nextToken))
	r.proxy.DropName(workerName)
	conditionalGet(t, r, firstClient, "/remint", nil)
	conditionalValidator(t, r, "", "")
	last := r.requests()
	if last[len(last)-1].Header.Get("Authorization") != "Bearer "+nextToken {
		t.Fatal("DropName did not replace the grant's token")
	}
	r.answerWith(conditionalAnswer(http.StatusNotModified, nil, ""))
	conditionalGet(t, r, firstClient, "/remint", nil)
	conditionalValidator(t, r, `"token-entry"`, "")
	// The reminted token's bytes are the second grant's too, whose entry of the same URL and Vary
	// value stays the second grant's alone.
	conditionalGet(t, r, firstClient, "/token?exact=1", header)
	conditionalValidator(t, r, "", "")
	conditionalAssertNoTokens(t, &r.proxy.githubCache, retained...)

	// After the re-mint the old fixture token is no longer the value the swap guards.
	// It can exercise plaintext retention in a path, query and arbitrary Vary value.
	r.answerWith(conditionalAnswer(http.StatusOK, http.Header{"Etag": {`"hashed"`}, "Vary": {"X-Credential-Context"}}, "safe body"))
	header.Set("X-Credential-Context", workerValue)
	conditionalGet(t, r, firstClient, "/token/"+workerValue+"?context="+workerValue, header)
	conditionalAssertNoTokens(t, &r.proxy.githubCache, retained...)
}

func conditionalAssertNoTokens(t *testing.T, cache *githubConditionalCache, tokens ...string) {
	t.Helper()
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.lru.Len() == 0 {
		t.Fatal("no cached data to inspect")
	}
	var inspect func(reflect.Value)
	check := func(data []byte) {
		for _, token := range tokens {
			if bytes.Contains(data, []byte(token)) {
				t.Errorf("cache retained fixture credential %q", token)
			}
		}
	}
	// Entries link into both ordering lists. Visit each pointer once.
	seenPointers := make(map[uintptr]bool)
	inspect = func(value reflect.Value) {
		switch value.Kind() {
		case reflect.String:
			check([]byte(value.String()))
		case reflect.Pointer:
			if !value.IsNil() && !seenPointers[value.Pointer()] {
				seenPointers[value.Pointer()] = true
				inspect(value.Elem())
			}
		case reflect.Struct:
			// time.Time contains a location graph, not request data.
			if value.Type() == reflect.TypeOf(time.Time{}) {
				return
			}
			for i := range value.NumField() {
				inspect(value.Field(i))
			}
		case reflect.Map:
			iterator := value.MapRange()
			for iterator.Next() {
				inspect(iterator.Key())
				inspect(iterator.Value())
			}
		case reflect.Slice, reflect.Array:
			if value.Type().Elem().Kind() == reflect.Uint8 {
				data := make([]byte, value.Len())
				for i := range data {
					data[i] = byte(value.Index(i).Uint())
				}
				check(data)
				return
			}
			for i := range value.Len() {
				inspect(value.Index(i))
			}
		}
	}
	for key, bucket := range cache.entries {
		inspect(reflect.ValueOf(key))
		for _, element := range bucket {
			inspect(reflect.ValueOf(element.Value.(*githubEntry)))
		}
	}
}

// TestAnotherGrantsGetSendsNoIfNoneMatch: two grants hold one token's bytes. The first grant's GET
// stores GitHub's answer with its validator, and the second grant's first GET of the same URL, under
// the same token, sends neither If-None-Match nor If-Modified-Since. GitHub's 304 to that GET
// reaches the second grant as the 304 it is, and never as the first grant's stored body. The first
// grant's own next GET still sends its validator and gets its stored 200.
//
// The negative control: omit the grant id from the key (githubConditionalTransport), and the second
// grant's first GET sends the first grant's validator, so this fails.
func TestAnotherGrantsGetSendsNoIfNoneMatch(t *testing.T) {
	const stamp = "Wed, 04 Nov 2026 09:00:00 GMT"
	for _, row := range []struct {
		name           string
		header         http.Header
		etag, modified string
	}{
		{"ETag", http.Header{"Etag": {`"a"`}}, `"a"`, ""},
		{"Last-Modified", http.Header{"Last-Modified": {stamp}}, "", stamp},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, _ := newRepeatRig(t, Options{})
			readA.hold(r, repeatToken, repeatInstallation)
			readB.hold(r, repeatToken, repeatInstallation)
			a, b := readA.client(r, r.addr), readB.client(r, r.addr)
			r.answerWith(conditionalAnswer(http.StatusOK, row.header, "a's representation"))
			readA.get(t, r, a, repeatURL)

			r.answerWith(conditionalAnswer(http.StatusNotModified, nil, ""))
			answer, body := readB.get(t, r, b, repeatURL)
			conditionalValidator(t, r, "", "")
			if got := sentAuthorization(r); got != "Bearer "+repeatToken {
				t.Fatalf("the second grant's GET reached GitHub with Authorization %q; want the token both grants hold", got)
			}
			lines := r.logs.calls()
			if cache := lines[len(lines)-1].fields["cache"]; answer.StatusCode != http.StatusNotModified || body != "" || cache != "none" {
				t.Fatalf("the second grant's first GET = %d %q, cache %v; want GitHub's own 304 and nothing of the first grant's stored body", answer.StatusCode, body, cache)
			}

			// The control: the first grant's entry is there, and its own GET sends its validator.
			answer, body = readA.get(t, r, a, repeatURL)
			conditionalValidator(t, r, row.etag, row.modified)
			if answer.StatusCode != http.StatusOK || body != "a's representation" {
				t.Fatalf("the first grant's second GET = %d %q; want its own stored 200", answer.StatusCode, body)
			}
		})
	}
}

// TestARepeatedGetIsRevalidatedUnderItsOwnGrant: two grants hold one token's bytes, and each stores
// its own answer of one URL under its own validator. Each grant's next GET of that URL sends its own
// validator, under the token it holds, and GitHub's 304 replays that grant's own stored body, as
// often as either grant asks. The cache holds one entry for each grant, and no entry holds a grant
// id, the token or a placeholder.
//
// The negative control: omit the grant id from the key (githubConditionalTransport), and the second
// grant's first GET revalidates the first grant's entry, so this fails.
func TestARepeatedGetIsRevalidatedUnderItsOwnGrant(t *testing.T) {
	r, _ := newRepeatRig(t, Options{})
	readA.hold(r, repeatToken, repeatInstallation)
	readB.hold(r, repeatToken, repeatInstallation)
	a, b := readA.client(r, r.addr), readB.client(r, r.addr)
	r.answerWith(conditionalAnswer(http.StatusOK, http.Header{"Etag": {`"a"`}}, "a's representation"))
	readA.get(t, r, a, repeatURL)
	r.answerWith(conditionalAnswer(http.StatusOK, http.Header{"Etag": {`"b"`}}, "b's representation"))
	readB.get(t, r, b, repeatURL)
	conditionalValidator(t, r, "", "")

	r.answerWith(conditionalAnswer(http.StatusNotModified, nil, ""))
	for _, row := range []struct {
		grant      repeatGrant
		client     *http.Client
		etag, body string
	}{
		{readA, a, `"a"`, "a's representation"},
		{readB, b, `"b"`, "b's representation"},
		{readB, b, `"b"`, "b's representation"},
		{readA, a, `"a"`, "a's representation"},
	} {
		answer, body := row.grant.get(t, r, row.client, repeatURL)
		conditionalValidator(t, r, row.etag, "")
		if got := sentAuthorization(r); got != "Bearer "+repeatToken {
			t.Fatalf("%s's GET reached GitHub with Authorization %q; want the token both grants hold", row.grant.id, got)
		}
		lines := r.logs.calls()
		if cache := lines[len(lines)-1].fields["cache"]; answer.StatusCode != http.StatusOK || body != row.body || cache != "revalidated" {
			t.Fatalf("%s's GET = %d %q, cache %v; want its own stored 200, revalidated", row.grant.id, answer.StatusCode, body, cache)
		}
	}
	r.proxy.githubCache.mu.Lock()
	count := r.proxy.githubCache.lru.Len()
	r.proxy.githubCache.mu.Unlock()
	if count != 2 {
		t.Fatalf("the cache holds %d entries of one URL read by two grants; want one for each grant", count)
	}
	conditionalAssertNoTokens(t, &r.proxy.githubCache, repeatToken, readA.placeholder, readB.placeholder, readA.id, readB.id)
}

// TestGraphQLIsNeverStored: GitHub's GraphQL endpoint is no REST resource. A POST to /graphql and a
// GET of it, with and without a query, each get GitHub's answer as it came, though that answer is
// a 200 the cache could store: nothing is stored, the next call sends no validator, and each call
// counts as a call and none as a repeat. The control: the same answer to a REST GET is stored, and
// the next GET revalidates it and is a repeat.
//
// The negative control: drop the /graphql bypass (githubConditionalTransport), and the second GET of
// /graphql sends the first one's validator, so this fails.
func TestGraphQLIsNeverStored(t *testing.T) {
	const answered = `{"data":{"viewer":{"login":"acme"}}}`
	r, registry := newRepeatRig(t, Options{})
	readA.hold(r, repeatToken, repeatInstallation)
	a := readA.client(r, r.addr)
	r.answerWith(conditionalAnswer(http.StatusOK, http.Header{"Etag": {`"graphql"`}, "Last-Modified": {"Wed, 04 Nov 2026 09:00:00 GMT"}}, answered))
	for _, row := range []struct{ method, path string }{
		{http.MethodPost, "/graphql"},
		{http.MethodGet, "/graphql"},
		{http.MethodGet, "/graphql?query=%7Bviewer%7Blogin%7D%7D"},
	} {
		for range 2 {
			answer, body := readA.call(t, r, a, row.method, row.path)
			conditionalValidator(t, r, "", "")
			if answer.StatusCode != http.StatusOK || body != answered {
				t.Fatalf("%s %s = %d %q; want GitHub's own answer", row.method, row.path, answer.StatusCode, body)
			}
		}
	}
	r.proxy.githubCache.mu.Lock()
	count, size := r.proxy.githubCache.lru.Len(), r.proxy.githubCache.bytes
	r.proxy.githubCache.mu.Unlock()
	if count != 0 || size != 0 {
		t.Fatalf("GraphQL's answers left %d entries and %d bytes in the cache; want none", count, size)
	}
	first := callsLabelled(strconv.Itoa(repeatInstallation), gitHubReadProfile, false)
	requireCalls(t, registry, "two calls of each GraphQL form", map[string]int{first: 6})

	readA.get(t, r, a, repeatURL)
	readA.get(t, r, a, repeatURL)
	conditionalValidator(t, r, `"graphql"`, "")
	requireCalls(t, registry, "the REST control's two GETs", map[string]int{first: 7, callsLabelled(strconv.Itoa(repeatInstallation), gitHubReadProfile, true): 1})
}

func TestGitHubConditionalStorePolicy(t *testing.T) {
	for _, row := range []struct {
		name            string
		status, size    int
		path            string
		header, request http.Header
	}{
		{name: "redirect", status: 302},
		{name: "not found", status: 404},
		{name: "no validator", status: 200, header: http.Header{}},
		{name: "Set-Cookie", status: 200, header: http.Header{"Etag": {`"policy"`}, "Set-Cookie": {"session=value"}}},
		{name: "response no-store", status: 200, header: http.Header{"Etag": {`"policy"`}, "Cache-Control": {"private", "max-age=60, No-StOrE"}}},
		{name: "request no-store", status: 200, request: http.Header{"Cache-Control": {"private", "max-age=60, NO-STORE = yes"}}},
		{name: "over body limit", status: 200, size: githubBodyLimit + 1},
		{name: "rate limit", status: 200, path: "/rate_limit"},
		{name: "Vary star", status: 200, header: http.Header{"Etag": {`"policy"`}, "Vary": {"Accept", "X-Requested-With, *"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newGitHubConditionalRig(t, Options{})
			client := r.client(workerPlaceholder)
			client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
			path := row.path
			if path == "" {
				path = "/policy"
			}
			header := row.header
			if header == nil {
				header = http.Header{"Etag": {`"policy"`}}
			}
			body := strings.Repeat("x", max(1, row.size))
			r.answerWith(conditionalAnswer(row.status, header, body))
			answer, got := conditionalGet(t, r, client, path, row.request)
			if answer.StatusCode != row.status || got != body {
				t.Fatalf("upstream answer changed: %d, body length %d", answer.StatusCode, len(got))
			}
			r.proxy.githubCache.mu.Lock()
			count := r.proxy.githubCache.lru.Len()
			r.proxy.githubCache.mu.Unlock()
			if count != 0 {
				t.Fatalf("nonstorable answer retained %d cache entries", count)
			}
			r.answerWith(conditionalAnswer(http.StatusOK, http.Header{"Etag": {`"next"`}}, "next"))
			conditionalGet(t, r, client, path, nil)
			conditionalValidator(t, r, "", "")
		})
	}
}

func TestGitHubConditionalStoreCallerNoStoreRevalidatesHit(t *testing.T) {
	const modified = "Wed, 04 Nov 2026 09:00:00 GMT"
	const updatedModified = "Thu, 05 Nov 2026 09:00:00 GMT"
	r := newGitHubConditionalRig(t, Options{})
	client := r.client(workerPlaceholder)
	noStore := http.Header{"Cache-Control": {"private", "max-age=60, nO-sToRe"}, "X-Variant": {"validated"}}
	r.answerWith(conditionalAnswer(200, http.Header{
		"Etag": {`"held"`}, "Last-Modified": {modified},
		"X-Response": {"original"}, "X-Unchanged": {"kept"},
	}, "held body"))
	conditionalGet(t, r, client, "/no-store", nil)
	r.answerWith(conditionalAnswer(304, http.Header{
		"Etag": {`"updated"`}, "Last-Modified": {updatedModified},
		"X-Response": {"updated", "second value"}, "Vary": {"X-Variant"},
	}, ""))
	answer, body := conditionalGet(t, r, client, "/no-store", noStore)
	conditionalValidator(t, r, `"held"`, "")
	if answer.StatusCode != 200 || body != "held body" || answer.Header.Get("Etag") != `"updated"` || answer.Header.Get("Last-Modified") != updatedModified || answer.Header.Get("X-Unchanged") != "kept" || answer.Header.Get("Vary") != "X-Variant" || !reflect.DeepEqual(answer.Header.Values("X-Response"), []string{"updated", "second value"}) {
		t.Fatalf("no-store replay = %d %q %v", answer.StatusCode, body, answer.Header)
	}
	// Neither the updated validator and headers nor the new Vary may be stored.
	r.answerWith(conditionalAnswer(304, nil, ""))
	answer, body = conditionalGet(t, r, client, "/no-store", nil)
	conditionalValidator(t, r, `"held"`, "")
	if answer.StatusCode != 200 || body != "held body" || answer.Header.Get("Etag") != `"held"` || answer.Header.Get("Last-Modified") != modified || answer.Header.Get("X-Response") != "original" || answer.Header.Get("Vary") != "" {
		t.Fatalf("no-store changed the stored entry: %d %q %v", answer.StatusCode, body, answer.Header)
	}
	// A changed answer invalidates the hit without storing its replacement.
	r.answerWith(conditionalAnswer(200, http.Header{"Etag": {`"changed"`}}, "changed body"))
	answer, body = conditionalGet(t, r, client, "/no-store", noStore)
	conditionalValidator(t, r, `"held"`, "")
	if answer.StatusCode != 200 || body != "changed body" || answer.Header.Get("Etag") != `"changed"` {
		t.Fatalf("no-store changed answer = %d %q %v", answer.StatusCode, body, answer.Header)
	}
	r.answerWith(conditionalAnswer(200, http.Header{"Etag": {`"miss"`}}, "miss body"))
	answer, body = conditionalGet(t, r, client, "/no-store", noStore)
	conditionalValidator(t, r, "", "")
	if answer.StatusCode != 200 || body != "miss body" || answer.Header.Get("Etag") != `"miss"` {
		t.Fatalf("no-store miss = %d %q %v", answer.StatusCode, body, answer.Header)
	}
	r.answerWith(conditionalAnswer(304, nil, ""))
	answer, body = conditionalGet(t, r, client, "/no-store", nil)
	conditionalValidator(t, r, "", "")
	if answer.StatusCode != 304 || body != "" {
		t.Fatalf("no-store cached a replacement: %d %q", answer.StatusCode, body)
	}
	lines := r.logs.callsAtLeast(t, 6)
	for i, want := range []string{"stored", "revalidated", "revalidated", "changed", "none", "none"} {
		if got := lines[i].fields["cache"]; got != want {
			t.Errorf("call %d cache = %v, want %s", i, got, want)
		}
	}
}

func TestGitHubConditionalStoreLastModified(t *testing.T) {
	const modified = "Wed, 04 Nov 2026 09:00:00 GMT"
	r := newGitHubConditionalRig(t, Options{})
	client := r.client(workerPlaceholder)
	r.answerWith(conditionalAnswer(200, http.Header{"Last-Modified": {modified}}, "modified body"))
	conditionalGet(t, r, client, "/last-modified", nil)
	r.answerWith(conditionalAnswer(304, http.Header{"X-Validation": {"last-modified"}}, ""))
	answer, body := conditionalGet(t, r, client, "/last-modified", nil)
	conditionalValidator(t, r, "", modified)
	if answer.StatusCode != 200 || body != "modified body" || answer.Header.Get("X-Validation") != "last-modified" {
		t.Fatalf("Last-Modified replay = %d %q %v", answer.StatusCode, body, answer.Header)
	}
}

func TestGitHubConditionalStoreInvalidatesChangedAnswers(t *testing.T) {
	for _, row := range []struct {
		name   string
		status int
		header http.Header
		size   int
	}{
		{"404", 404, nil, 1},
		{"302", 302, nil, 1},
		{"no validator", 200, nil, 1},
		{"cookie", 200, http.Header{"Etag": {`"unusable"`}, "Set-Cookie": {"a=b"}}, 1},
		{"no-store", 200, http.Header{"Etag": {`"unusable"`}, "Cache-Control": {"no-store"}}, 1},
		{"oversize", 200, http.Header{"Etag": {`"unusable"`}}, githubBodyLimit + 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newGitHubConditionalRig(t, Options{})
			client := r.client(workerPlaceholder)
			client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
			r.answerWith(conditionalAnswer(200, http.Header{"Etag": {`"old"`}}, "old body"))
			conditionalGet(t, r, client, "/changed", nil)
			body := strings.Repeat("x", row.size)
			r.answerWith(conditionalAnswer(row.status, row.header, body))
			answer, got := conditionalGet(t, r, client, "/changed", nil)
			conditionalValidator(t, r, `"old"`, "")
			if answer.StatusCode != row.status || got != body {
				t.Fatal("changed answer was not transparent")
			}
			r.answerWith(conditionalAnswer(200, http.Header{"Etag": {`"replacement"`}}, "replacement body"))
			conditionalGet(t, r, client, "/changed", nil)
			conditionalValidator(t, r, "", "")
			r.answerWith(conditionalAnswer(304, nil, ""))
			answer, got = conditionalGet(t, r, client, "/changed", nil)
			conditionalValidator(t, r, `"replacement"`, "")
			if answer.StatusCode != 200 || got != "replacement body" {
				t.Fatal("replacement did not store")
			}
		})
	}
}

func TestGitHubConditionalStoreRejectsCredentialEcho(t *testing.T) {
	for _, where := range []string{"body", "ETag", "header value", "header name", "Vary"} {
		t.Run(where, func(t *testing.T) {
			r := newGitHubConditionalRig(t, Options{})
			client := r.client(workerPlaceholder)
			header := http.Header{"Etag": {`"safe"`}}
			body := "safe body"
			switch where {
			case "body":
				body = strings.Repeat("x", githubInitialBodySize-5) + workerValue
			case "ETag":
				header.Set("ETag", `"`+workerValue+`"`)
			case "header value":
				header.Set("X-Metadata", "prefix "+workerValue+" suffix")
			case "header name":
				header.Set("X-"+workerValue, "value")
			case "Vary":
				header.Set("Vary", "Authorization, X-"+workerValue)
			}
			r.answerWith(conditionalAnswer(200, header, body))
			_, got := conditionalGet(t, r, client, "/echo", nil)
			if got != body {
				t.Fatal("credential echo was changed instead of passing through")
			}
			r.answerWith(conditionalAnswer(200, http.Header{"Etag": {`"safe"`}}, "safe body"))
			conditionalGet(t, r, client, "/echo", nil)
			conditionalValidator(t, r, "", "")
			conditionalAssertNoTokens(t, &r.proxy.githubCache, workerValue, workerPlaceholder)
		})
	}
}

func TestGitHubConditionalStoreExpiry(t *testing.T) {
	fake := fakeClock()
	r := newGitHubConditionalRig(t, Options{Clock: fake})
	client := r.client(workerPlaceholder)
	r.answerWith(conditionalAnswer(200, http.Header{"Etag": {`"expiring"`}}, "stored body"))
	conditionalGet(t, r, client, "/expires", nil)
	fake.Advance(59 * time.Minute)
	r.answerWith(conditionalAnswer(304, nil, ""))
	conditionalGet(t, r, client, "/expires", nil)
	conditionalValidator(t, r, `"expiring"`, "")
	fake.Advance(time.Minute)
	r.answerWith(conditionalAnswer(200, http.Header{"Etag": {`"new-hour"`}}, "new body"))
	conditionalGet(t, r, client, "/expires", nil)
	conditionalValidator(t, r, "", "")
}

func TestGitHubConditionalStoreExpiryIgnoresAccessOrder(t *testing.T) {
	fake := fakeClock()
	r := newGitHubConditionalRig(t, Options{Clock: fake})
	client := r.client(workerPlaceholder)
	r.answerWith(conditionalAnswer(200, http.Header{"Etag": {`"old"`}}, "old body"))
	conditionalGet(t, r, client, "/expiry/old", nil)
	fake.Advance(30 * time.Minute)
	r.answerWith(conditionalAnswer(200, http.Header{"Etag": {`"new"`}}, "new body"))
	conditionalGet(t, r, client, "/expiry/new", nil)
	fake.Advance(29 * time.Minute)
	r.answerWith(conditionalAnswer(304, http.Header{"Etag": {`"refreshed"`}}, ""))
	conditionalGet(t, r, client, "/expiry/old", nil)
	conditionalValidator(t, r, `"old"`, "")
	// Refreshing metadata moves the oldest stored entry to the access front.
	// Expiry must still remove it, without dropping the younger access-LRU entry.
	fake.Advance(time.Minute)
	answer, body := conditionalGet(t, r, client, "/expiry/old", nil)
	conditionalValidator(t, r, "", "")
	if answer.StatusCode != 304 || body != "" {
		t.Fatalf("old entry survived its original storage expiry: %d %q", answer.StatusCode, body)
	}
	answer, body = conditionalGet(t, r, client, "/expiry/new", nil)
	conditionalValidator(t, r, `"new"`, "")
	if answer.StatusCode != 200 || body != "new body" {
		t.Fatalf("younger entry expired with the access-front entry: %d %q", answer.StatusCode, body)
	}
}

func TestGitHubConditionalStoreBodyBoundaryAndLRU(t *testing.T) {
	r := newGitHubConditionalRig(t, Options{})
	client := r.client(workerPlaceholder)
	body := strings.Repeat("x", githubBodyLimit)
	r.answerWith(func(w http.ResponseWriter, request *http.Request, _ proxyrulestest.Request) bool {
		if request.Header.Get("If-None-Match") != "" {
			w.WriteHeader(304)
			return true
		}
		w.Header().Set("ETag", `"large"`)
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		io.WriteString(w, body)
		return true
	})
	// Metadata shares the 64 MiB budget, so only 31 complete 2 MiB entries fit.
	for i := range 31 {
		_, got := conditionalGet(t, r, client, "/lru/"+strconv.Itoa(i), nil)
		if got != body {
			t.Fatalf("body %d length %d", i, len(got))
		}
	}
	// Touch the oldest entry, then exceed the shared budget. Entry 1, not 0 or 30, must go.
	conditionalGet(t, r, client, "/lru/0", nil)
	conditionalValidator(t, r, `"large"`, "")
	conditionalGet(t, r, client, "/lru/31", nil)
	conditionalGet(t, r, client, "/lru/0", nil)
	conditionalValidator(t, r, `"large"`, "")
	conditionalGet(t, r, client, "/lru/30", nil)
	conditionalValidator(t, r, `"large"`, "")
	conditionalGet(t, r, client, "/lru/1", nil)
	conditionalValidator(t, r, "", "")
	r.proxy.githubCache.mu.Lock()
	size, count := r.proxy.githubCache.bytes, r.proxy.githubCache.lru.Len()
	retained := 0
	for element := r.proxy.githubCache.lru.Front(); element != nil; element = element.Next() {
		entry := element.Value.(*githubEntry)
		if len(entry.body) != githubBodyLimit {
			t.Errorf("2 MiB boundary entry has %d bytes", len(entry.body))
		}
		retained += cap(entry.body)
	}
	r.proxy.githubCache.mu.Unlock()
	if size > githubCacheLimit || size <= retained || count != 31 {
		t.Fatalf("cache holds %d bytes and %d entries", size, count)
	}
}

func TestGitHubConditionalStoreStreamsPastBound(t *testing.T) {
	r := newGitHubConditionalRig(t, Options{})
	client := r.client(workerPlaceholder)
	release := make(chan struct{})
	defer close(release)
	written := make(chan struct{})
	prefix := strings.Repeat("x", githubBodyLimit+1)
	r.answerWith(func(w http.ResponseWriter, request *http.Request, _ proxyrulestest.Request) bool {
		w.Header().Set("ETag", `"stream"`)
		io.WriteString(w, prefix)
		http.NewResponseController(w).Flush()
		close(written)
		select {
		case <-release:
		case <-request.Context().Done():
			return true
		}
		io.WriteString(w, "tail")
		return true
	})
	request, err := newRequest(testwait.Context(t), http.MethodGet, "https://"+conditionalHost+"/stream", "", "Authorization", "Bearer "+workerPlaceholder)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer answer.Body.Close()
	if n, err := io.CopyN(io.Discard, answer.Body, int64(len(prefix))); err != nil || n != int64(len(prefix)) {
		t.Fatalf("stream stopped at %d before upstream completion: %v", n, err)
	}
	testwait.Receive(t, "upstream writes more than the cache bound before it completes", written)
	r.proxy.githubCache.mu.Lock()
	count := r.proxy.githubCache.lru.Len()
	r.proxy.githubCache.mu.Unlock()
	if count != 0 {
		t.Fatal("incomplete large stream was cached")
	}
	// The entire prefix reached the caller while the upstream still waits for this signal.
	release <- struct{}{}
	if tail := bodyOf(t, answer); tail != "tail" {
		t.Fatalf("stream tail = %q", tail)
	}
	r.answerWith(conditionalAnswer(200, http.Header{"Etag": {`"after-stream"`}}, "complete"))
	conditionalGet(t, r, client, "/stream", nil)
	conditionalValidator(t, r, "", "")
}

func TestGitHubConditionalStorePartialBody(t *testing.T) {
	r := newGitHubConditionalRig(t, Options{})
	client := r.client(workerPlaceholder)
	r.answerWith(func(w http.ResponseWriter, _ *http.Request, _ proxyrulestest.Request) bool {
		w.Header().Set("ETag", `"partial"`)
		w.Header().Set("Content-Length", "100")
		io.WriteString(w, "partial")
		http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	})
	request, err := newRequest(testwait.Context(t), http.MethodGet, "https://"+conditionalHost+"/partial", "", "Authorization", "Bearer "+workerPlaceholder)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := client.Do(request)
	if err == nil {
		body, readErr := io.ReadAll(answer.Body)
		answer.Body.Close()
		if readErr == nil || string(body) != "partial" {
			t.Fatalf("partial answer = %q, error %v", body, readErr)
		}
	}
	r.answerWith(conditionalAnswer(200, http.Header{"Etag": {`"complete"`}}, "complete"))
	conditionalGet(t, r, client, "/partial", nil)
	conditionalValidator(t, r, "", "")
}

func TestGitHubConditionalStoreTrailers(t *testing.T) {
	r := newGitHubConditionalRig(t, Options{})
	client := r.client(workerPlaceholder)
	r.answerWith(func(w http.ResponseWriter, _ *http.Request, _ proxyrulestest.Request) bool {
		w.Header().Set("ETag", `"trailers"`)
		w.Header().Set("Trailer", "X-Final")
		http.NewResponseController(w).Flush()
		io.WriteString(w, "body with trailer")
		w.Header().Set("X-Final", workerValue)
		return true
	})
	first, body := conditionalGet(t, r, client, "/trailers", nil)
	if body != "body with trailer" || first.Trailer.Get("X-Final") != workerValue {
		t.Fatalf("original trailers were not forwarded: body %q, trailers %v", body, first.Trailer)
	}
	r.answerWith(conditionalAnswer(304, nil, ""))
	replay, body := conditionalGet(t, r, client, "/trailers", nil)
	if replay.StatusCode != 200 || body != "body with trailer" || replay.Header.Get("X-Final") != "" || len(replay.Trailer) != 0 {
		t.Fatalf("stored trailers were promoted or replayed: status %d, headers %v, trailers %v", replay.StatusCode, replay.Header, replay.Trailer)
	}
	conditionalAssertNoTokens(t, &r.proxy.githubCache, workerValue, workerPlaceholder)
}

func TestGitHubConditionalKeyUpdatedVary(t *testing.T) {
	r := newGitHubConditionalRig(t, Options{})
	client := r.client(workerPlaceholder)
	r.answerWith(conditionalAnswer(200, http.Header{"Etag": {`"vary"`}}, "vary body"))
	conditionalGet(t, r, client, "/updated-vary", http.Header{"X-Variant": {"original"}})
	r.answerWith(conditionalAnswer(304, http.Header{"Vary": {"Authorization, X-Variant"}}, ""))
	conditionalGet(t, r, client, "/updated-vary", http.Header{"X-Variant": {"validated"}})
	conditionalValidator(t, r, `"vary"`, "")
	r.answerWith(conditionalAnswer(200, http.Header{"Etag": {`"new-vary"`}, "Vary": {"Authorization, X-Variant"}}, "new body"))
	conditionalGet(t, r, client, "/updated-vary", http.Header{"X-Variant": {"original"}})
	conditionalValidator(t, r, "", "")
	r.answerWith(conditionalAnswer(304, nil, ""))
	answer, body := conditionalGet(t, r, client, "/updated-vary", http.Header{"X-Variant": {"validated"}})
	conditionalValidator(t, r, `"vary"`, "")
	if answer.StatusCode != 200 || body != "vary body" {
		t.Fatalf("updated Vary lost the validated variant: %d %q", answer.StatusCode, body)
	}
}

func TestGitHubConditionalStoreDecodedMetadata(t *testing.T) {
	for _, encoding := range []string{"", "gzip"} {
		t.Run("request-encoding-"+encoding, func(t *testing.T) {
			r := newGitHubConditionalRig(t, Options{})
			client := r.client(workerPlaceholder)
			// Disable automatic decoding in the caller so only the proxy's transport can
			// decode the omitted Accept-Encoding case.
			if transport, ok := client.Transport.(*http.Transport); ok {
				transport.DisableCompression = true
			}
			header := http.Header{}
			if encoding != "" {
				header.Set("Accept-Encoding", encoding)
			}
			compressed := gzipped(t, "decoded body")
			r.answerWith(conditionalAnswer(200, http.Header{"Etag": {`"gzip"`}, "Content-Encoding": {"gzip"}}, compressed))
			first, body := conditionalGet(t, r, client, "/gzip", header)
			r.answerWith(conditionalAnswer(304, http.Header{"Content-Encoding": {"gzip"}, "Content-Length": {strconv.Itoa(len(compressed))}}, ""))
			second, replay := conditionalGet(t, r, client, "/gzip", header)
			conditionalValidator(t, r, `"gzip"`, "")
			if first.StatusCode != 200 || second.StatusCode != 200 || body != replay || first.Header.Get("Content-Encoding") != second.Header.Get("Content-Encoding") || second.ContentLength != int64(len(replay)) {
				t.Fatalf("encoded metadata changed: first %v %q, second %v %q", first.Header, body, second.Header, replay)
			}
			if encoding == "" && body != "decoded body" {
				t.Fatalf("proxy did not decode its automatic gzip: %q", body)
			}
			if encoding == "gzip" && body != compressed {
				t.Fatal("explicit gzip representation was decoded")
			}
		})
	}
}

func TestGitHubConditionalKeyGzipCredentialInspection(t *testing.T) {
	const auxiliary = "auxiliary-fixture-credential"
	longCredential := strings.Repeat("a", githubScanWindow) + "credential-end"
	for _, row := range []struct {
		name, decoded string
		request       http.Header
	}{
		{name: "swapped token", decoded: strings.Repeat("echo "+workerValue+"\n", 64)},
		{name: "authorization value", decoded: strings.Repeat("echo Bearer "+workerValue+"\n", 64)},
		{name: "scanner boundary", decoded: strings.Repeat("x", githubScanWindow-5) + strings.Repeat(workerValue+" tail ", 64)},
		{name: "additional authorization", decoded: strings.Repeat("echo "+auxiliary+"\n", 64), request: http.Header{"Authorization": {"Bearer " + workerPlaceholder, "token " + auxiliary}}},
		{name: "credential longer than window", decoded: "prefix " + longCredential + " suffix", request: http.Header{"Authorization": {"Bearer " + workerPlaceholder, "token " + longCredential}}},
		{name: "released value without authorization", decoded: strings.Repeat("echo "+workerValue+"\n", 64), request: http.Header{"Authorization": {""}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newGitHubConditionalRig(t, Options{})
			client := r.client(workerPlaceholder)
			request := row.request.Clone()
			if request == nil {
				request = make(http.Header)
			}
			request.Set("Accept-Encoding", "gzip")
			wire := gzipped(t, row.decoded)
			if row.name == "swapped token" && strings.Contains(wire, workerValue) {
				t.Fatal("token echo must require decoded inspection, not an encoded-byte match")
			}
			r.answerWith(conditionalAnswer(200, http.Header{
				"Etag": {`"echo"`}, "Content-Encoding": {"gzip"}, "X-Response": {"unchanged"},
			}, wire))
			answer, got := conditionalGet(t, r, client, "/gzip-echo", request)
			if answer.StatusCode != 200 || got != wire || answer.Header.Get("Content-Encoding") != "gzip" || answer.Header.Get("X-Response") != "unchanged" {
				t.Fatal("gzip credential inspection changed the caller's response")
			}
			r.proxy.githubCache.mu.Lock()
			size, count := r.proxy.githubCache.bytes, r.proxy.githubCache.lru.Len()
			r.proxy.githubCache.mu.Unlock()
			if size != 0 || count != 0 {
				t.Fatalf("credential echo retained %d bytes and %d entries", size, count)
			}
			r.answerWith(conditionalAnswer(304, nil, ""))
			answer, got = conditionalGet(t, r, client, "/gzip-echo", request)
			conditionalValidator(t, r, "", "")
			if answer.StatusCode != 304 || got != "" {
				t.Fatalf("compressed credential echo was replayed: %d, %d bytes", answer.StatusCode, len(got))
			}
		})
	}
}

func TestGitHubConditionalKeyGzipStoragePolicy(t *testing.T) {
	safe := gzipped(t, "safe decoded body")
	corrupt := []byte(safe)
	corrupt[len(corrupt)-8] ^= 1 // corrupt the checksum without changing HTTP framing
	optionalHeader := func(value string) string {
		var out bytes.Buffer
		writer := gzip.NewWriter(&out)
		writer.Extra = bytes.Repeat([]byte("e"), (1<<16)-1)
		writer.Name = value
		writer.Comment = strings.Repeat("ñ", 255)
		if _, err := io.WriteString(writer, "safe decoded body"); err != nil {
			t.Fatal(err)
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	for _, row := range []struct {
		name, wire string
		encoding   []string
		stored     bool
	}{
		{name: "safe gzip", wire: safe, encoding: []string{"gzip"}, stored: true},
		{name: "gzip optional headers", wire: optionalHeader("fixture-name"), encoding: []string{"gzip"}, stored: true},
		{name: "encoded credential in gzip header", wire: optionalHeader(workerValue), encoding: []string{"gzip"}},
		{name: "safe gzip members", wire: safe + safe, encoding: []string{"gzip"}, stored: true},
		{name: "credential crossing gzip members", wire: gzipped(t, workerValue[:5]) + gzipped(t, workerValue[5:]), encoding: []string{"gzip"}},
		{name: "decoded exactly at limit", wire: gzipped(t, strings.Repeat("x", githubBodyLimit)), encoding: []string{"gzip"}, stored: true},
		{name: "decoded over limit", wire: gzipped(t, strings.Repeat("x", githubBodyLimit+1)), encoding: []string{"gzip"}},
		{name: "malformed gzip", wire: "not a gzip stream", encoding: []string{"gzip"}},
		{name: "truncated gzip", wire: safe[:len(safe)-3], encoding: []string{"gzip"}},
		{name: "bad gzip checksum", wire: string(corrupt), encoding: []string{"gzip"}},
		{name: "other encoding", wire: "opaque encoded bytes", encoding: []string{"br"}},
		{name: "multiple encoding tokens", wire: safe, encoding: []string{"gzip, br"}},
		{name: "multiple encoding fields", wire: safe, encoding: []string{"gzip", "gzip"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newGitHubConditionalRig(t, Options{})
			client := r.client(workerPlaceholder)
			request := http.Header{"Accept-Encoding": {"gzip"}}
			r.answerWith(conditionalAnswer(200, http.Header{
				"Etag": {`"encoded"`}, "Content-Encoding": row.encoding, "X-Response": {"original"},
			}, row.wire))
			first, body := conditionalGet(t, r, client, "/gzip-policy", request)
			if first.StatusCode != 200 || body != row.wire || !reflect.DeepEqual(first.Header.Values("Content-Encoding"), row.encoding) || first.Header.Get("X-Response") != "original" {
				t.Fatal("encoding inspection changed the upstream response")
			}
			r.proxy.githubCache.mu.Lock()
			size, count := r.proxy.githubCache.bytes, r.proxy.githubCache.lru.Len()
			if row.stored && count == 1 {
				entry := r.proxy.githubCache.lru.Front().Value.(*githubEntry)
				if size != entry.charge+entry.buffer.charge {
					t.Errorf("gzip inspection leaked a reservation: %d bytes, entry owns %d", size, entry.charge+entry.buffer.charge)
				}
			}
			r.proxy.githubCache.mu.Unlock()
			if row.stored && count != 1 || !row.stored && (count != 0 || size != 0) {
				t.Fatalf("encoding storage = %d bytes, %d entries, want stored=%t", size, count, row.stored)
			}
			r.answerWith(conditionalAnswer(304, http.Header{"X-Response": {"validated"}}, ""))
			second, replay := conditionalGet(t, r, client, "/gzip-policy", request)
			validator := ""
			if row.stored {
				validator = `"encoded"`
			}
			conditionalValidator(t, r, validator, "")
			if row.stored {
				if second.StatusCode != 200 || replay != row.wire || !reflect.DeepEqual(second.Header.Values("Content-Encoding"), row.encoding) || second.ContentLength != int64(len(row.wire)) || second.Header.Get("X-Response") != "validated" {
					t.Fatal("304 replay changed the stored gzip wire representation")
				}
			} else if second.StatusCode != 304 || replay != "" {
				t.Fatalf("ineligible encoding was cached: %d, %d bytes", second.StatusCode, len(replay))
			}
		})
	}
}

func TestGitHubConditionalStoreConcurrentRevalidation(t *testing.T) {
	r := newGitHubConditionalRig(t, Options{})
	client := r.client(workerPlaceholder)
	r.answerWith(conditionalAnswer(200, http.Header{"Etag": {`"old"`}}, "old body"))
	conditionalGet(t, r, client, "/concurrent", nil)
	started, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	var sequence atomic.Int64
	r.answerWith(func(w http.ResponseWriter, request *http.Request, _ proxyrulestest.Request) bool {
		if sequence.Add(1) == 1 {
			close(started)
			select {
			case <-release:
			case <-request.Context().Done():
				return true
			}
			w.Header().Set("X-Validation", "old snapshot")
			w.WriteHeader(304)
			return true
		}
		w.Header().Set("ETag", `"new"`)
		io.WriteString(w, "new body")
		return true
	})
	pending := r.callInBackground(client, http.MethodGet, "https://"+conditionalHost+"/concurrent", "", "Authorization", "Bearer "+workerPlaceholder)
	testwait.Receive(t, "first conditional request holds an immutable snapshot", started)
	conditionalGet(t, r, client, "/concurrent", nil)
	conditionalValidator(t, r, `"old"`, "")
	release <- struct{}{}
	old := testwait.Receive(t, "old validation finishes after the changed response", pending)
	if old.err != nil || old.answer.StatusCode != 200 || old.body != "old body" {
		t.Fatalf("in-flight snapshot = %#v", old)
	}
	r.logs.callsAtLeast(t, 3)
	r.answerWith(conditionalAnswer(304, nil, ""))
	answer, body := conditionalGet(t, r, client, "/concurrent", nil)
	conditionalValidator(t, r, `"new"`, "")
	if answer.StatusCode != 200 || body != "new body" {
		t.Fatalf("late 304 replaced newer cache: %d %q", answer.StatusCode, body)
	}
}

func TestGitHubConditionalLogOutcomes(t *testing.T) {
	r := newGitHubConditionalRig(t, Options{})
	client := r.client(workerPlaceholder)
	for _, row := range []struct {
		status     int
		etag, body string
		request    http.Header
	}{
		{200, `"first"`, "first", nil},
		{304, `"first"`, "", nil},
		{200, `"second"`, "second", nil},
		{304, `"caller"`, "", http.Header{"If-None-Match": {`"caller"`}}},
	} {
		r.answerWith(conditionalAnswer(row.status, http.Header{"Etag": {row.etag}}, row.body))
		conditionalGet(t, r, client, "/logs", row.request)
	}
	r.answerWith(conditionalAnswer(201, nil, "posted"))
	conditionalRead(t, r, client, http.MethodPost, "https://"+conditionalHost+"/logs", nil)
	r.answerWith(conditionalAnswer(200, http.Header{"Etag": {`"not-github"`}}, "other host"))
	for range 2 {
		conditionalRead(t, r, client, http.MethodGet, "https://"+boundHost+"/logs", nil)
		conditionalValidator(t, r, "", "")
	}
	lines := r.logs.callsAtLeast(t, 7)
	for i, want := range []struct {
		upstream, status int64
		cache            string
	}{
		{200, 200, "stored"}, {304, 200, "revalidated"}, {200, 200, "changed"}, {304, 304, "none"},
		{201, 201, ""}, {200, 200, ""}, {200, 200, ""},
	} {
		fields := lines[i].fields
		if fields["upstream_status"] != want.upstream || fields["status"] != want.status {
			t.Errorf("call %d statuses = %v, want upstream %d and caller %d", i, fields, want.upstream, want.status)
		}
		if want.cache == "" {
			if _, ok := fields["cache"]; ok {
				t.Errorf("call %d unexpectedly has cache: %v", i, fields)
			}
		} else if fields["cache"] != want.cache {
			t.Errorf("call %d cache = %v, want %s", i, fields["cache"], want.cache)
		}
	}
}

func TestGitHubConditionalLogTransportError(t *testing.T) {
	r := newGitHubConditionalRig(t, Options{})
	r.dialTo[conditionalHost+":443"] = testport.Refused(t)
	client := r.client(workerPlaceholder)
	answer, _ := r.get(client, "https://"+conditionalHost+"/unreachable", "Authorization", "Bearer "+workerPlaceholder)
	if answer.StatusCode != 502 {
		t.Fatalf("dial failure status = %d", answer.StatusCode)
	}
	fields := r.logs.callsAtLeast(t, 1)[0].fields
	if _, ok := fields["upstream_status"]; ok {
		t.Fatalf("transport error invented an upstream status: %v", fields)
	}
	if fields["cache"] != "none" {
		t.Fatalf("transport failure cache = %v", fields["cache"])
	}
}

func TestGitHubConditionalStoreRetainedCapacity(t *testing.T) {
	r := newGitHubConditionalRig(t, Options{})
	client := r.client(workerPlaceholder)
	body := strings.Repeat("x", (1<<20)+1)
	r.answerWith(func(w http.ResponseWriter, _ *http.Request, _ proxyrulestest.Request) bool {
		w.Header().Set("ETag", `"capacity"`)
		// Flush the header so the transport does not know the body's length.
		http.NewResponseController(w).Flush()
		io.WriteString(w, body)
		return true
	})
	for i := range 33 {
		_, got := conditionalGet(t, r, client, "/capacity/"+strconv.Itoa(i), nil)
		if got != body {
			t.Fatalf("body %d changed: got %d bytes", i, len(got))
		}
	}
	r.proxy.githubCache.mu.Lock()
	defer r.proxy.githubCache.mu.Unlock()
	retained := 0
	for element := r.proxy.githubCache.lru.Front(); element != nil; element = element.Next() {
		retained += cap(element.Value.(*githubEntry).body)
	}
	if retained > githubCacheLimit {
		t.Fatalf("cache retained %d bytes of body buffers, above 64 MiB", retained)
	}
}

func TestGitHubConditionalStoreCandidateBudget(t *testing.T) {
	for _, knownLength := range []bool{true, false} {
		name := "growth"
		if knownLength {
			name = "known-length"
		}
		t.Run(name, func(t *testing.T) {
			r := newGitHubConditionalRig(t, Options{})
			client := r.client(workerPlaceholder)
			pinnedBody := strings.Repeat("s", githubBodyLimit)
			r.answerWith(conditionalAnswer(200, http.Header{"Etag": {`"pinned"`}, "Content-Length": {strconv.Itoa(len(pinnedBody))}}, pinnedBody))
			conditionalGet(t, r, client, "/pinned", nil)
			r.proxy.githubCache.mu.Lock()
			pinnedCharge := r.proxy.githubCache.bytes
			r.proxy.githubCache.mu.Unlock()
			started, releasePinned := make(chan struct{}), make(chan struct{})
			defer close(releasePinned)
			const candidates = 33
			// Every connection of this row stays open in the client's idle pool, whose default
			// holds two: one for the validation and one for each candidate (hangUps below).
			client.Transport.(*http.Transport).MaxIdleConnsPerHost = candidates + 1
			finish := make([]chan struct{}, candidates)
			for i := range finish {
				finish[i] = make(chan struct{})
			}
			releaseAll := make(chan struct{})
			defer close(releaseAll)
			prefixSize := 1
			if !knownLength {
				prefixSize = (1 << 20) + 1
			}
			prefix := strings.Repeat("p", prefixSize)
			tail := strings.Repeat("t", githubBodyLimit-prefixSize)
			r.answerWith(func(w http.ResponseWriter, request *http.Request, _ proxyrulestest.Request) bool {
				if request.URL.Path == "/pinned" {
					if request.Header.Get("If-None-Match") != `"pinned"` {
						t.Errorf("in-flight validation lost its validator: %v", request.Header)
					}
					close(started)
					select {
					case <-releasePinned:
					case <-releaseAll:
						return true
					case <-request.Context().Done():
						return true
					}
					if knownLength {
						w.WriteHeader(304)
					} else {
						// This changed response cannot reserve a candidate while the old
						// snapshot and all slow candidates still own their buffers.
						w.Header().Set("ETag", `"changed"`)
						w.Header().Set("Content-Length", strconv.Itoa(len(pinnedBody)))
						io.WriteString(w, pinnedBody)
					}
					return true
				}
				index, err := strconv.Atoi(strings.TrimPrefix(request.URL.Path, "/candidate/"))
				if err != nil || index < 0 || index >= candidates {
					t.Errorf("unexpected candidate path %q", request.URL.Path)
					return false
				}
				w.Header().Set("ETag", `"candidate"`)
				if knownLength {
					w.Header().Set("Content-Length", strconv.Itoa(githubBodyLimit))
				} else {
					// Force capacity growth rather than a Content-Length allocation.
					http.NewResponseController(w).Flush()
				}
				io.WriteString(w, prefix)
				http.NewResponseController(w).Flush()
				select {
				case <-finish[index]:
				case <-releaseAll:
					return true
				case <-request.Context().Done():
					return true
				}
				io.WriteString(w, tail)
				return true
			})
			pending := r.callInBackground(client, http.MethodGet, "https://"+conditionalHost+"/pinned", "", "Authorization", "Bearer "+workerPlaceholder)
			testwait.Receive(t, "validation holds the oldest entry before candidate pressure", started)
			usage := func() (int, int) {
				r.proxy.githubCache.mu.Lock()
				defer r.proxy.githubCache.mu.Unlock()
				return r.proxy.githubCache.bytes, r.proxy.githubCache.lru.Len()
			}
			answers := make([]*http.Response, candidates)
			// hangUps is each candidate connection the client closed rather than kept: a client
			// closes the connection of an answer it has read to its end when its idle pool is full.
			// The proxy ends a call once the service's stream has ended, which can be after the
			// client has read the answer's last byte, and a close that reaches the proxy before
			// then cuts the call, which then stores no candidate.
			hangUps := make(chan error, candidates)
			trace := &httptrace.ClientTrace{PutIdleConn: func(err error) {
				if err != nil {
					hangUps <- err
				}
			}}
			charge := 0
			for i := range candidates {
				request, err := newRequest(httptrace.WithClientTrace(testwait.Context(t), trace), http.MethodGet, "https://"+conditionalHost+"/candidate/"+strconv.Itoa(i), "", "Authorization", "Bearer "+workerPlaceholder)
				if err != nil {
					t.Fatal(err)
				}
				answer, err := client.Do(request)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { answer.Body.Close() })
				answers[i] = answer
				if answer.StatusCode != 200 || answer.Header.Get(forwardedHeader) != "true" {
					t.Fatalf("candidate %d was refused: %d %v", i, answer.StatusCode, answer.Header)
				}
				if n, err := io.CopyN(io.Discard, answer.Body, int64(prefixSize)); err != nil || n != int64(prefixSize) {
					t.Fatalf("candidate %d stopped before completion: %d %v", i, n, err)
				}
				size, count := usage()
				if i == 0 {
					charge = size - pinnedCharge
					if charge <= githubBodyLimit {
						t.Fatalf("candidate body and metadata were not charged: %d", charge)
					}
				}
				accepted := (githubCacheLimit - pinnedCharge) / charge
				want := pinnedCharge + min(i+1, accepted)*charge
				wantCount := 1
				if i >= accepted {
					// Eviction removes the LRU lookup, but not its in-flight ownership.
					wantCount = 0
				}
				if size != want || size > githubCacheLimit || count != wantCount {
					t.Fatalf("%d unfinished candidates: %d bytes, %d entries; want %d bytes and %d entries", i+1, size, count, want, wantCount)
				}
			}
			accepted := (githubCacheLimit - pinnedCharge) / charge
			if accepted >= candidates {
				t.Fatalf("test did not exhaust the shared budget: %d candidates fit", accepted)
			}
			releasePinned <- struct{}{}
			pinned := testwait.Receive(t, "evicted in-flight answer still streams its representation", pending)
			if pinned.err != nil || pinned.answer.StatusCode != 200 || pinned.body != pinnedBody {
				t.Fatalf("evicted snapshot: status/body/error = %#v", pinned)
			}
			lines := r.logs.callsAtLeast(t, 2)
			wantPinnedCache := "changed"
			if knownLength {
				wantPinnedCache = "revalidated"
			}
			if got := lines[1].fields["cache"]; got != wantPinnedCache {
				t.Fatalf("evicted validation cache = %v, want %s", got, wantPinnedCache)
			}
			if size, count := usage(); size != accepted*charge || count != 0 {
				t.Fatalf("completed validation did not release its evicted snapshot: %d bytes, %d entries", size, count)
			}
			// Exhausted candidates must finish first, while every reservation is still held.
			// Successful candidates then transfer ownership without double charging or release.
			stored := 0
			for offset := range candidates {
				i := (accepted + offset) % candidates
				close(finish[i])
				n, err := io.Copy(io.Discard, answers[i].Body)
				answers[i].Body.Close()
				if err != nil || n != int64(len(tail)) {
					t.Fatalf("candidate %d tail was not streamed: %d %v", i, n, err)
				}
				// The client reports a connection it closes before its read returns the end of
				// the answer.
				select {
				case err := <-hangUps:
					t.Fatalf("candidate %d: the client closed a candidate's connection rather than keep it: %v", i, err)
				default:
				}
				wantCache := "none"
				if i < accepted {
					wantCache = "stored"
					stored++
				}
				lines := r.logs.callsAtLeast(t, offset+3)
				if got := lines[offset+2].fields["cache"]; got != wantCache {
					t.Errorf("candidate %d cache = %v, want %s", i, got, wantCache)
				}
				if size, count := usage(); size != accepted*charge || count != stored {
					t.Fatalf("completion %d: %d bytes, %d entries; want %d bytes, %d entries", i, size, count, accepted*charge, stored)
				}
			}
			// Reuse the released snapshot's capacity with another served candidate.
			_, body := conditionalGet(t, r, client, "/candidate/"+strconv.Itoa(candidates-1), nil)
			conditionalValidator(t, r, "", "")
			if body != prefix+tail {
				t.Fatal("candidate after reservation release changed its body")
			}
			if size, count := usage(); size != (accepted+1)*charge || count != stored+1 {
				t.Fatalf("released capacity was not reusable: %d bytes, %d entries", size, count)
			}
		})
	}
}

func TestGitHubConditionalStoreCandidateRelease(t *testing.T) {
	for _, interrupted := range []bool{true, false} {
		name := "closed"
		if interrupted {
			name = "interrupted"
		}
		t.Run(name, func(t *testing.T) {
			r := newGitHubConditionalRig(t, Options{})
			client := r.client(workerPlaceholder)
			release, canceled := make(chan struct{}), make(chan struct{})
			defer close(release)
			r.answerWith(func(w http.ResponseWriter, request *http.Request, _ proxyrulestest.Request) bool {
				w.Header().Set("ETag", `"release"`)
				w.Header().Set("Content-Length", strconv.Itoa(githubBodyLimit))
				io.WriteString(w, "p")
				http.NewResponseController(w).Flush()
				select {
				case <-release:
					panic(http.ErrAbortHandler)
				case <-request.Context().Done():
					close(canceled)
				}
				return true
			})
			request, err := newRequest(testwait.Context(t), http.MethodGet, "https://"+conditionalHost+"/release", "", "Authorization", "Bearer "+workerPlaceholder)
			if err != nil {
				t.Fatal(err)
			}
			answer, err := client.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			defer answer.Body.Close()
			if n, err := io.CopyN(io.Discard, answer.Body, 1); n != 1 || err != nil {
				t.Fatalf("candidate prefix: %d %v", n, err)
			}
			r.proxy.githubCache.mu.Lock()
			reserved := r.proxy.githubCache.bytes
			r.proxy.githubCache.mu.Unlock()
			if reserved <= githubBodyLimit || reserved > githubCacheLimit {
				t.Fatalf("unfinished candidate reservation = %d", reserved)
			}
			if interrupted {
				release <- struct{}{}
				if _, err := io.Copy(io.Discard, answer.Body); err == nil {
					t.Fatal("interrupted body completed without a read error")
				}
			} else {
				answer.Body.Close()
				testwait.Receive(t, "closing the caller cancels the unfinished upstream body", canceled)
			}
			testwait.Until(t, "discarded candidate releases its entire reservation", func() (int, bool) {
				r.proxy.githubCache.mu.Lock()
				defer r.proxy.githubCache.mu.Unlock()
				return r.proxy.githubCache.bytes, r.proxy.githubCache.bytes == 0 && r.proxy.githubCache.lru.Len() == 0
			})
			body := strings.Repeat("x", githubBodyLimit)
			r.answerWith(conditionalAnswer(200, http.Header{"Etag": {`"release"`}, "Content-Length": {strconv.Itoa(len(body))}}, body))
			_, got := conditionalGet(t, r, client, "/release", nil)
			conditionalValidator(t, r, "", "")
			if got != body {
				t.Fatalf("replacement body has %d bytes, want %d", len(got), len(body))
			}
			r.proxy.githubCache.mu.Lock()
			size, count := r.proxy.githubCache.bytes, r.proxy.githubCache.lru.Len()
			r.proxy.githubCache.mu.Unlock()
			if size != reserved || count != 1 {
				t.Fatalf("completed candidate ownership = %d bytes, %d entries; want %d bytes and one entry", size, count, reserved)
			}
			r.answerWith(conditionalAnswer(304, nil, ""))
			_, got = conditionalGet(t, r, client, "/release", nil)
			conditionalValidator(t, r, `"release"`, "")
			if got != body {
				t.Fatal("completed candidate could not be revalidated")
			}
			r.proxy.githubCache.mu.Lock()
			size = r.proxy.githubCache.bytes
			r.proxy.githubCache.mu.Unlock()
			if size != reserved {
				t.Fatalf("revalidation leaked or released shared body ownership: %d, want %d", size, reserved)
			}
		})
	}
}

func TestGitHubConditionalStoreEmptyBodyMetadataLRU(t *testing.T) {
	r := newGitHubConditionalRig(t, Options{})
	client := r.client(workerPlaceholder)
	metadata := strings.Repeat("m", 512<<10)
	r.answerWith(func(w http.ResponseWriter, request *http.Request, _ proxyrulestest.Request) bool {
		if request.Header.Get("If-None-Match") != "" {
			w.WriteHeader(304)
			return true
		}
		w.Header().Set("ETag", `"empty"`)
		w.Header().Set("X-Metadata", metadata)
		w.Header().Set("Content-Length", "0")
		w.WriteHeader(200)
		return true
	})
	conditionalGet(t, r, client, "/empty/0", nil)
	r.proxy.githubCache.mu.Lock()
	charge := r.proxy.githubCache.bytes
	entry := r.proxy.githubCache.lru.Front().Value.(*githubEntry)
	minimum := len(metadata) + len(entry.request)*2*32 + githubEntryOverhead
	r.proxy.githubCache.mu.Unlock()
	if len(entry.request) != 3 {
		t.Fatalf("empty representation retained %d request fields, want only three mandatory fields", len(entry.request))
	}
	if charge <= minimum {
		t.Fatalf("empty body metadata charge = %d, want more than payload and fixed overhead %d", charge, minimum)
	}
	capacity := githubCacheLimit / charge
	for i := 1; i < capacity; i++ {
		_, body := conditionalGet(t, r, client, "/empty/"+strconv.Itoa(i), nil)
		if body != "" {
			t.Fatalf("empty body %d changed to %q", i, body)
		}
	}
	conditionalGet(t, r, client, "/empty/0", nil)
	conditionalValidator(t, r, `"empty"`, "")
	conditionalGet(t, r, client, "/empty/"+strconv.Itoa(capacity), nil)
	conditionalGet(t, r, client, "/empty/0", nil)
	conditionalValidator(t, r, `"empty"`, "")
	conditionalGet(t, r, client, "/empty/"+strconv.Itoa(capacity-1), nil)
	conditionalValidator(t, r, `"empty"`, "")
	conditionalGet(t, r, client, "/empty/1", nil)
	conditionalValidator(t, r, "", "")
	r.proxy.githubCache.mu.Lock()
	defer r.proxy.githubCache.mu.Unlock()
	if r.proxy.githubCache.bytes > githubCacheLimit || r.proxy.githubCache.lru.Len() > capacity || r.proxy.githubCache.lru.Len() < capacity-2 {
		t.Fatalf("empty-body cache retained %d bytes and %d entries; capacity %d", r.proxy.githubCache.bytes, r.proxy.githubCache.lru.Len(), capacity)
	}
	for element := r.proxy.githubCache.lru.Front(); element != nil; element = element.Next() {
		if entry := element.Value.(*githubEntry); len(entry.body) != 0 || entry.header.Get("X-Metadata") != metadata {
			t.Fatal("metadata eviction changed an empty representation")
		}
	}
}

type conditionalRoundTrip func(*http.Request) (*http.Response, error)

func (f conditionalRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestGitHubConditionalKeyEncodingRevalidation(t *testing.T) {
	safe := gzipped(t, "safe decoded body")
	for _, row := range []struct {
		name, wire string
		stored     bool
		noStore    bool
	}{
		{name: "decoded token", wire: gzipped(t, strings.Repeat("echo "+workerValue+"\n", 64))},
		{name: "safe gzip", wire: safe, stored: true},
		{name: "decoded exactly at limit", wire: gzipped(t, strings.Repeat("x", githubBodyLimit)), stored: true},
		{name: "decoded over limit", wire: gzipped(t, strings.Repeat("x", githubBodyLimit+1))},
		{name: "invalid gzip", wire: "not a gzip stream"},
		{name: "truncated gzip", wire: safe[:len(safe)-3]},
		{name: "no-store leaves original encoding", wire: gzipped(t, strings.Repeat("echo "+workerValue+"\n", 64)), stored: true, noStore: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newGitHubConditionalRig(t, Options{})
			client := r.client(workerPlaceholder)
			request := http.Header{"Accept-Encoding": {"gzip"}}
			r.answerWith(conditionalAnswer(200, http.Header{"Etag": {`"old"`}}, row.wire))
			first, body := conditionalGet(t, r, client, "/encoding-update", request)
			if first.StatusCode != 200 || body != row.wire || first.Header.Get("Content-Encoding") != "" {
				t.Fatal("initial wire response changed")
			}
			r.proxy.githubCache.mu.Lock()
			countFirst := r.proxy.githubCache.lru.Len()
			r.proxy.githubCache.mu.Unlock()
			if countFirst != 1 {
				t.Fatalf("initial count %d, encoded bytes contain fixture token: %t", countFirst, strings.Contains(row.wire, workerValue))
			}
			r.answerWith(conditionalAnswer(304, http.Header{"Etag": {`"updated"`}, "Content-Encoding": {"gzip"}}, ""))
			validation := request.Clone()
			if row.noStore {
				validation.Set("Cache-Control", "no-store")
			}
			second, body := conditionalGet(t, r, client, "/encoding-update", validation)
			conditionalValidator(t, r, `"old"`, "")
			if second.StatusCode != 200 || body != row.wire || second.Header.Get("Content-Encoding") != "gzip" || second.Header.Get("ETag") != `"updated"` {
				t.Fatal("304 encoding inspection changed the caller's replay")
			}
			r.proxy.githubCache.mu.Lock()
			size, count := r.proxy.githubCache.bytes, r.proxy.githubCache.lru.Len()
			if row.stored && count == 1 {
				entry := r.proxy.githubCache.lru.Front().Value.(*githubEntry)
				if size != entry.charge+entry.buffer.charge {
					t.Errorf("304 encoding inspection leaked a reservation: %d bytes, entry owns %d", size, entry.charge+entry.buffer.charge)
				}
			}
			r.proxy.githubCache.mu.Unlock()
			if !row.stored && count != 0 {
				t.Fatal("304 encoding update retained an unsafe gzip body")
			}
			if row.stored && count != 1 || !row.stored && size != 0 {
				t.Fatalf("304 encoding storage = %d bytes, %d entries, want stored=%t", size, count, row.stored)
			}
			r.answerWith(conditionalAnswer(304, nil, ""))
			third, body := conditionalGet(t, r, client, "/encoding-update", request)
			if !row.stored {
				conditionalValidator(t, r, "", "")
				if third.StatusCode != 304 || body != "" {
					t.Fatal("unsafe encoding update was replayed again")
				}
				return
			}
			validator, encoding := `"updated"`, "gzip"
			if row.noStore {
				validator, encoding = `"old"`, ""
			}
			conditionalValidator(t, r, validator, "")
			if third.StatusCode != 200 || body != row.wire || third.Header.Get("Content-Encoding") != encoding {
				t.Fatal("304 encoding update did not preserve the correct stored representation")
			}
		})
	}
}

// heldMemoryAloneEnv marks the run of TestGitHubConditionalStoreHeldMemory alone (alonetest).
const heldMemoryAloneEnv = "ENVOY_TEST_GITHUB_CACHE_HELD_MEMORY_ALONE"

// One 64 MiB bound covers every entry's body, stored headers, request digests,
// Vary digests and fixed overhead. The heap retained by entries must not exceed
// their charge. Each row stores entries until the first eviction or its count,
// then measures the heap released when the cache lets them go. Callers choose
// how many header fields a request carries, so neither many fields nor many
// small entries may exceed the charge.
//
// The heap is the whole process's, and the rows before this one leave memory the
// process can still reach: an earlier rig's cache, which a collection between the
// two reads below can free, and which would read as the cache's. So the test runs
// the test binary again, for this test alone (alonetest), and the measurements are
// that run's; it fails unless that run reports one for each row.
func TestGitHubConditionalStoreHeldMemory(t *testing.T) {
	rows := []struct {
		name         string
		fields, most int
	}{
		{name: "answers with an ETag and an empty body", fields: 0, most: 1 << 20},
		{name: "requests with 449 header fields", fields: 449, most: 2000},
	}
	if !alonetest.Child(heldMemoryAloneEnv) {
		// The run alone is of this run's protocol only: the rows read no protocol, and the
		// run counts one measurement for each row.
		t.Setenv("AIRLOCK_PROXY_TEST_PROTOCOL", suiteProtocol)
		alonetest.Run(t, heldMemoryAloneEnv, len(rows))
		return
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			request := http.Header{
				"Authorization":        {"token " + workerValue},
				"Accept":               {"application/vnd.github+json"},
				"Accept-Encoding":      {"gzip"},
				"User-Agent":           {"GitHub CLI"},
				"X-Github-Api-Version": {"2022-11-28"},
			}
			for i := range row.fields {
				request.Set("X-Field-"+strconv.Itoa(i), "1")
			}
			cache := &githubConditionalCache{}
			upstream := conditionalRoundTrip(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK, Status: "200 OK", Request: r,
					Header: http.Header{"Etag": {`"held"`}, "Content-Length": {"0"}},
					Body:   http.NoBody,
				}, nil
			})
			now := fakeClock()
			for stored := 0; stored < row.most; {
				r, err := http.NewRequest(http.MethodGet, "https://"+conditionalHost+"/held/"+strconv.Itoa(stored), nil)
				if err != nil {
					t.Fatal(err)
				}
				r.Header = request.Clone()
				transport := &githubConditionalTransport{base: upstream, cache: cache, clock: now, result: &boundResult{cache: "none"}, credential: workerValue}
				answer, err := transport.RoundTrip(r)
				if err != nil {
					t.Fatal(err)
				}
				io.Copy(io.Discard, answer.Body)
				answer.Body.Close()
				stored++
				cache.mu.Lock()
				count := cache.lru.Len()
				cache.mu.Unlock()
				if count < stored {
					break // the first eviction: the cache stands at its bound
				}
			}
			var full, empty runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&full)
			cache.mu.Lock()
			charged, count := cache.bytes, cache.lru.Len()
			cache.entries = nil
			cache.lru.Init()
			cache.bytes = 0
			cache.mu.Unlock()
			runtime.GC()
			runtime.ReadMemStats(&empty)
			held := int64(full.HeapAlloc) - int64(empty.HeapAlloc)
			alonetest.Measured(t, "%d entries hold %d bytes of heap; the cache charged %d", count, held, charged)
			// One MiB of slack covers what the runtime and the testing package free between
			// the two reads of the run alone.
			if held > int64(charged)+1<<20 {
				t.Fatalf("the cache's %d entries hold %d bytes (%.1f MiB) of heap while it charged %d bytes (%.1f MiB) against its 64 MiB bound",
					count, held, float64(held)/(1<<20), charged, float64(charged)/(1<<20))
			}
		})
	}
}
