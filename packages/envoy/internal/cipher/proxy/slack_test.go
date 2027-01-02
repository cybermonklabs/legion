package proxy

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The Slack bot token as the broker releases it, and the channels the rows post to: two PRIV's
// owner named, one nobody named, and one TEAM's owner alone named.
const (
	slackName   = "SLACK_TOKEN"
	slackValue  = "the-real-slack-bot-value"
	channelA    = "C0ALLOWED1"
	channelB    = "C0ALLOWED2"
	unlisted    = "C0UNLISTED"
	teamOnly    = "C0TEAMONLY"
	slackThread = "1731700000.000100"
	// groupID is a G id, which Slack gives a private channel made before 2021 and a group direct
	// message alike, directMessage a direct message's id, and person and gridPerson the ids of two
	// people, to whom Slack posts as a direct message.
	groupID       = "G0GROUP001"
	directMessage = "D0DIRECT01"
	person        = "U0PERSON01"
	gridPerson    = "W0PERSON02"
	// groupDMChannel and directChannel are a group direct message and a direct message that have C
	// ids, which Slack's conversations.info calls so; brokenChannel is one it refuses to describe,
	// garbledChannel one it answers with no JSON, and freshChannel a channel no other row posts to.
	groupDMChannel = "C0GROUPDM1"
	directChannel  = "C0DIRECTM1"
	brokenChannel  = "C0BROKEN01"
	garbledChannel = "C0GARBLED1"
	freshChannel   = "C0FRESH001"
	// slackJSON is the Content-Type slack-post.ts sends (packages/envoy-client/src/slack-post.ts).
	slackJSON = "application/json; charset=utf-8"
	slackForm = "application/x-www-form-urlencoded"
	// slackLookupPath is the path of the proxy's own lookup (slackChannelLookup).
	slackLookupPath = "/api/conversations.info"
)

// The placeholders of the fake grants, in the shape the broker mints them.
var (
	limitedPlaceholder      = placeholder.Prefix + "LimitedLimitedLimitedLimitedLim1"
	unlimitedPlaceholder    = placeholder.Prefix + "UnlimitedUnlimitedUnlimitedUnli1"
	noListPlaceholder       = placeholder.Prefix + "NoListNoListNoListNoListNoListN1"
	channelsOnlyPlaceholder = placeholder.Prefix + "ChannelsOnlyChannelsOnlyChannel1"
	bothPlaceholder         = placeholder.Prefix + "BothBothBothBothBothBothBothBot1"
)

// slackKindJSON is the deployment's slack kind as the profiles file declares it, on the rig's
// host and on Slack's own two hosts, which the rig resolves to its stand-in service: the token
// swapped into Authorization, with no allow list, so the rules alone let it travel on any method
// and path.
const slackKindJSON = `[{"name": "slack", "hosts": ["` + boundHost + `", "` + slackAPIHost + `", "` + slackFileHost + `"], "headers": ["authorization"], "ways": ["swap"]}]`

// slackRules is the airlock's rules of that kind with the token's name bound to it, a stored
// value swapped in.
func slackRules() proxyrules.Rules {
	return proxyrules.Rules{
		Kinds: []proxyrules.Kind{swapKind("slack", []string{boundHost, slackAPIHost, slackFileHost}, "authorization")},
		Names: []proxyrules.Binding{swapBinding(slackName, "slack")},
	}
}

// slackHostsRig is a rig of slackRules on which Slack's two hosts reach the stand-in service too,
// which answers the proxy's lookups as answerLookups does.
func slackHostsRig(t *testing.T) *rig {
	t.Helper()
	r := newServedRig(t, []string{slackAPIHost, slackFileHost}, slackRules(), Options{})
	answerLookups(r)
	return r
}

// answerLookups has r's stand-in answer conversations.info as Slack would for the channels named
// above: groupDMChannel a group direct message, directChannel a direct message, brokenChannel
// refused, garbledChannel with no JSON, and every other a channel.
func answerLookups(r *rig) {
	r.service.AnswerWith(func(w http.ResponseWriter, request *http.Request, _ seenRequest) bool {
		if request.URL.Path != slackLookupPath {
			return false
		}
		channel := request.URL.Query().Get("channel")
		switch channel {
		case groupDMChannel:
			fmt.Fprintf(w, `{"ok":true,"channel":{"id":%q,"is_im":false,"is_mpim":true}}`, channel)
		case directChannel:
			fmt.Fprintf(w, `{"ok":true,"channel":{"id":%q,"is_im":true,"is_mpim":false}}`, channel)
		case brokenChannel:
			fmt.Fprint(w, `{"ok":false,"error":"channel_not_found"}`)
		case garbledChannel:
			fmt.Fprint(w, "<html>bad gateway</html>")
		default:
			fmt.Fprintf(w, `{"ok":true,"channel":{"id":%q,"is_im":false,"is_mpim":false}}`, channel)
		}
		return true
	})
}

// slackPost is one request a row sends: its method, its host ("" is boundHost), its path with any
// query, its headers in order (so a row can send one twice), and its body.
type slackPost struct {
	method, host, path string
	header             [][2]string
	body               string
}

func (p slackPost) String() string {
	return fmt.Sprintf("%s %s%s %v with the body %s", p.method, p.host, p.path, p.header, clip(p.body))
}

// on is p sent to host.
func on(host string, p slackPost) slackPost {
	p.host = host
	return p
}

// clip is a body as a failure prints it: whole when short, its head and its length when not.
func clip(body string) string {
	if len(body) <= 160 {
		return fmt.Sprintf("%q", body)
	}
	return fmt.Sprintf("%q... (%d bytes)", body[:160], len(body))
}

// jsonPost is body posted to chat.postMessage as slack-post.ts posts it.
func jsonPost(body string) slackPost {
	return slackPost{method: http.MethodPost, path: slackPostPath, header: [][2]string{{"Content-Type", slackJSON}}, body: body}
}

// formPost is body posted to chat.postMessage as a form.
func formPost(body string) slackPost {
	return slackPost{method: http.MethodPost, path: slackPostPath, header: [][2]string{{"Content-Type", slackForm}}, body: body}
}

// postTo is slack-post.ts's own body for channel: JSON.stringify of channel, thread_ts and text.
func postTo(channel string) string {
	return `{"channel":"` + channel + `","thread_ts":"` + slackThread + `","text":"the release notes are out"}`
}

// paddedTo is a post to channelA whose text pads the whole body to exactly size bytes.
func paddedTo(size int) string {
	head, tail := `{"channel":"`+channelA+`","text":"`, `"}`
	return head + strings.Repeat("x", size-len(head)-len(tail)) + tail
}

// gzipped is body compressed, as a client that sets Content-Encoding: gzip sends it.
func gzipped(t *testing.T, body string) string {
	t.Helper()
	var out bytes.Buffer
	w := gzip.NewWriter(&out)
	if _, err := w.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// multipartPost is a post to channelA as multipart/form-data, which Slack also reads.
func multipartPost(t *testing.T) slackPost {
	t.Helper()
	var out bytes.Buffer
	w := multipart.NewWriter(&out)
	for _, field := range [][2]string{{"channel", channelA}, {"text", "the release notes are out"}} {
		if err := w.WriteField(field[0], field[1]); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return slackPost{method: http.MethodPost, path: slackPostPath, header: [][2]string{{"Content-Type", w.FormDataContentType()}}, body: out.String()}
}

// slackRow is one named request.
type slackRow struct {
	name string
	post slackPost
}

// servedPosts are the posts a grant limited to channelA and channelB carries: slack-post.ts's own,
// and the other shapes the rules allow.
func servedPosts() []slackRow {
	return []slackRow{
		{"slack-post.ts's own post to a listed channel", jsonPost(postTo(channelA))},
		{"a form post to a listed channel", formPost("channel=" + channelB + "&thread_ts=" + slackThread + "&text=the+release+notes+are+out")},
		{"charset=UTF-8", slackPost{method: http.MethodPost, path: slackPostPath, header: [][2]string{{"Content-Type", "application/json; charset=UTF-8"}}, body: postTo(channelA)}},
		{"a post naming no thread, as JSON.stringify leaves an undefined one out", jsonPost(`{"channel":"` + channelB + `","text":"the release notes are out"}`)},
		{"a body of exactly 1 MiB", jsonPost(paddedTo(maxSlackPostBody))},
	}
}

// refusedPosts are the posts that grant must not carry, each refused by one rule.
func refusedPosts(t *testing.T) []slackRow {
	t.Helper()
	jsonType := [][2]string{{"Content-Type", slackJSON}}
	return []slackRow{
		{"an unlisted channel", jsonPost(postTo(unlisted))},
		{"a channel name, which only Slack resolves", jsonPost(postTo("#general"))},
		{"chat.update", slackPost{method: http.MethodPost, path: "/api/chat.update", header: jsonType, body: postTo(channelA)}},
		{"files.uploadV2", slackPost{method: http.MethodPost, path: "/api/files.uploadV2", header: jsonType, body: postTo(channelA)}},
		{"GET /api/conversations.history", slackPost{method: http.MethodGet, path: "/api/conversations.history?channel=" + channelA}},
		{"a GET of chat.postMessage", slackPost{method: http.MethodGet, path: slackPostPath, header: jsonType, body: postTo(channelA)}},
		{"a query that carries channel", slackPost{method: http.MethodPost, path: slackPostPath + "?channel=" + unlisted, header: jsonType, body: postTo(channelA)}},
		{"a path spelled with an escape", slackPost{method: http.MethodPost, path: "/api/chat%2EpostMessage", header: jsonType, body: postTo(channelA)}},
		{"a body over 1 MiB", jsonPost(paddedTo(maxSlackPostBody + 1))},
		{"Content-Encoding: gzip", slackPost{method: http.MethodPost, path: slackPostPath,
			header: [][2]string{{"Content-Type", slackJSON}, {"Content-Encoding", "gzip"}}, body: gzipped(t, postTo(channelA))}},
		{"two Content-Type headers", slackPost{method: http.MethodPost, path: slackPostPath,
			header: [][2]string{{"Content-Type", slackJSON}, {"Content-Type", slackForm}}, body: postTo(channelA)}},
		{"no Content-Type", slackPost{method: http.MethodPost, path: slackPostPath, body: postTo(channelA)}},
		{"a text/plain body", slackPost{method: http.MethodPost, path: slackPostPath, header: [][2]string{{"Content-Type", "text/plain; charset=utf-8"}}, body: postTo(channelA)}},
		{"a multipart/form-data body", multipartPost(t)},
		{"a charset other than utf-8", slackPost{method: http.MethodPost, path: slackPostPath, header: [][2]string{{"Content-Type", "application/json; charset=iso-8859-1"}}, body: postTo(channelA)}},
		{"a Content-Type parameter other than charset", slackPost{method: http.MethodPost, path: slackPostPath, header: [][2]string{{"Content-Type", "application/json; boundary=x"}}, body: postTo(channelA)}},
		{"JSON naming channel and CHANNEL", jsonPost(`{"channel":"` + unlisted + `","CHANNEL":"` + channelA + `","text":"x"}`)},
		{"JSON repeating channel", jsonPost(`{"channel":"` + channelA + `","channel":"` + unlisted + `","text":"x"}`)},
		{"JSON carrying metadata", jsonPost(`{"channel":"` + channelA + `","text":"x","metadata":{"event_type":"release","event_payload":{"notes":"the private notes"}}}`)},
		{"JSON carrying blocks", jsonPost(`{"channel":"` + channelA + `","blocks":[{"type":"section","text":{"type":"mrkdwn","text":"x"}}]}`)},
		{"JSON with a numeric channel", jsonPost(`{"channel":12345,"text":"x"}`)},
		{"JSON naming no channel", jsonPost(`{"text":"x"}`)},
		{"JSON that is no object", jsonPost(`["` + channelA + `"]`)},
		{"a second JSON value after the object", jsonPost(postTo(channelA) + `{"channel":"` + unlisted + `"}`)},
		{"a form naming channel again as chann%65l", formPost("channel=" + unlisted + "&chann%65l=" + channelA + "&text=x")},
		{"a form giving channel twice", formPost("channel=" + channelA + "&channel=" + channelB + "&text=x")},
		{"a form naming another key", formPost("channel=" + channelA + "&text=x&reply_broadcast=true")},
	}
}

// slackAnswer is what one request through the proxy came back with: the status and body the
// command read, what the stand-in service got for it, and what the proxy recorded refusing it.
type slackAnswer struct {
	status   int
	body     string
	seen     []seenRequest
	refusals []logLine
}

// sendSlack is p sent through the proxy on client, carrying placeholder where slack-post.ts carries
// the token: Authorization: Bearer.
func sendSlack(t *testing.T, r *rig, client *http.Client, placeholder string, p slackPost) slackAnswer {
	t.Helper()
	var body io.Reader
	if p.body != "" {
		body = strings.NewReader(p.body)
	}
	host := p.host
	if host == "" {
		host = boundHost
	}
	request, err := http.NewRequest(p.method, "https://"+host+p.path, body)
	if err != nil {
		t.Fatalf("build %s: %v", p, err)
	}
	request.Header.Set("Authorization", "Bearer "+placeholder)
	for _, h := range p.header {
		request.Header.Add(h[0], h[1])
	}
	return sendRequest(t, r, client, request)
}

// sendRequest is request sent through the proxy on client, bounded by the shared wait
// (testwait.Context), and what came back.
func sendRequest(t *testing.T, r *rig, client *http.Client, request *http.Request) slackAnswer {
	t.Helper()
	seen, refusals := len(r.requests()), len(r.logs.refusals())
	answer, err := client.Do(request.WithContext(testwait.Context(t)))
	if err != nil {
		t.Fatalf("%s %s through the proxy: %v", request.Method, request.URL, err)
	}
	read := bodyOf(t, answer)
	return slackAnswer{status: answer.StatusCode, body: read, seen: r.requests()[seen:], refusals: r.logs.refusals()[refusals:]}
}

// lookups is a with the proxy's own conversations.info lookups taken out of what the stand-in
// got, and those lookups.
func (a slackAnswer) lookups() (slackAnswer, []seenRequest) {
	var asked []seenRequest
	sent := a.seen[:0:0]
	for _, seen := range a.seen {
		if seen.Method == http.MethodGet && seen.Path == slackLookupPath {
			asked = append(asked, seen)
		} else {
			sent = append(sent, seen)
		}
	}
	a.seen = sent
	return a, asked
}

// served fails t unless p reached the stand-in once, as it was sent, with value swapped in as its
// token.
func (a slackAnswer) served(t *testing.T, what string, p slackPost, value string) {
	t.Helper()
	if a.status != http.StatusOK || len(a.seen) != 1 {
		t.Fatalf("%s: %s answered %d %q and reached the stand-in %d time(s); want it served once", what, p, a.status, a.body, len(a.seen))
	}
	got := a.seen[0]
	escaped, query, _ := strings.Cut(p.path, "?")
	path, err := url.PathUnescape(escaped)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	if got.Method != p.method || got.Path != path || got.Query != query {
		t.Errorf("%s: the stand-in got %s %s?%s; want %s", what, got.Method, got.Path, got.Query, p)
	}
	if want := "Bearer " + value; got.Header.Get("Authorization") != want {
		t.Errorf("%s: the stand-in got Authorization %q; want the real token swapped in", what, got.Header.Get("Authorization"))
	}
	if got.Body != p.body {
		t.Errorf("%s: the stand-in got the body %s; want %s byte for byte", what, clip(got.Body), clip(p.body))
	}
}

// refused fails t unless p was answered 403 CHANNEL_NOT_ALLOWED, in the proxy's refusal shape and
// with its one refusal record, and reached no service.
func (a slackAnswer) refused(t *testing.T, what string, p slackPost) {
	t.Helper()
	a.refusedAs(t, what, p, codeChannelNotAllowed, channelNotAllowed)
}

// refusedAs fails t unless p was answered 403 code, in the proxy's refusal shape with words, and
// with its one refusal record, and reached no service.
func (a slackAnswer) refusedAs(t *testing.T, what string, p slackPost, code, words string) {
	t.Helper()
	if a.status != http.StatusForbidden || len(a.seen) != 0 {
		t.Fatalf("%s: %s answered %d %q and reached the stand-in %d time(s); want 403 %s and no call", what, p, a.status, a.body, len(a.seen), code)
	}
	if !strings.HasPrefix(a.body, "airlock: "+words) {
		t.Errorf("%s: the refusal reads %q; want the airlock's words for %s", what, a.body, code)
	}
	if len(a.refusals) != 1 || a.refusals[0].fields["code"] != code || a.refusals[0].fields["status"] != int64(http.StatusForbidden) {
		t.Errorf("%s: the proxy recorded %v; want one refusal, 403 %s", what, a.refusals, code)
	}
}

// limitedTo is the token's name as a connection of a grant limited to channels carries it.
func limitedTo(channels ...string) requests.AirlockGrantName {
	return requests.AirlockGrantName{Limited: true, Channels: channels}
}

// grantSlack makes placeholder the password of a fake grant holding the token, released as secret,
// each connection of which carries it with name's limit.
func grantSlack(r *rig, placeholder, grantID string, name requests.AirlockGrantName, secret requests.AirlockSecret) {
	limitSlack(r, placeholder, grantID, name)
	r.grants.setValues(grantID, map[string]requests.AirlockSecret{slackName: secret})
}

// limitSlack has every later connection of that grant carry the token with name's limit.
func limitSlack(r *rig, placeholder, grantID string, name requests.AirlockGrantName) {
	name.Slots = map[string]string{requests.SlotValue: placeholder}
	r.grants.setConnection(placeholder, requests.AirlockConnection{
		GrantID: grantID, EnrollmentID: testEnrollID, RequestID: testRequest, Issue: testIssue,
		Names: map[string]requests.AirlockGrantName{slackName: name},
	})
}

// TestAPrivateProjectsSlackGrantPostsOnlyToItsChannels: a Limited grant of the token carries
// slack-post.ts's post to a channel on its list and refuses every other request 403
// CHANNEL_NOT_ALLOWED before any of it reaches Slack; a Limited grant whose list is empty or
// missing, and a Limited name whose binding is no header swap, carry nothing; an unlimited grant
// carries every one of those requests as it did before the limit existed.
// If this test fails because it is brittle, delete it.
func TestAPrivateProjectsSlackGrantPostsOnlyToItsChannels(t *testing.T) {
	r := newRuledRig(t, slackRules(), Options{})
	value := map[string]string{requests.SlotValue: slackValue}
	grantSlack(r, limitedPlaceholder, "grant-slack-limited", limitedTo(channelA, channelB), requests.AirlockSecret{Slots: value})
	grantSlack(r, unlimitedPlaceholder, "grant-slack-unlimited", requests.AirlockGrantName{}, requests.AirlockSecret{Slots: value})
	grantSlack(r, noListPlaceholder, "grant-slack-no-list", limitedTo(), requests.AirlockSecret{Slots: value})
	limited, unlimited := r.client(limitedPlaceholder), r.client(unlimitedPlaceholder)
	served, refused := servedPosts(), refusedPosts(t)

	for _, row := range served {
		t.Run("served/"+row.name, func(t *testing.T) {
			sendSlack(t, r, limited, limitedPlaceholder, row.post).served(t, row.name, row.post, slackValue)
		})
	}
	for _, row := range refused {
		t.Run("refused/"+row.name, func(t *testing.T) {
			sendSlack(t, r, limited, limitedPlaceholder, row.post).refused(t, row.name, row.post)
		})
	}
	for _, row := range append(served, refused...) {
		t.Run("unlimited/"+row.name, func(t *testing.T) {
			sendSlack(t, r, unlimited, unlimitedPlaceholder, row.post).served(t, row.name+", by a grant that is not Limited", row.post, slackValue)
		})
	}

	t.Run("Limited with no list at all", func(t *testing.T) {
		post := jsonPost(postTo(channelA))
		sendSlack(t, r, r.client(noListPlaceholder), noListPlaceholder, post).refused(t, "a Limited grant whose Channels is nil", post)
	})

	t.Run("a Limited name whose binding is no header swap", func(t *testing.T) {
		aws := newAWSRig(t, false)
		values := map[string]string{requests.SlotAWSAccessKeyID: awsRealKeyID, requests.SlotAWSSecretAccessKey: awsRealSecret}
		aws.grants.setValues(testGrantID, map[string]requests.AirlockSecret{awsName: {Slots: values}})
		limited := aws.grants.connections[awsKeyPlaceholder]
		name := limited.Names[awsName]
		name.Limited, name.Channels = true, []string{channelA}
		limited.Names = map[string]requests.AirlockGrantName{awsName: name}
		aws.grants.setConnection(awsKeyPlaceholder, limited)
		post := jsonPost(postTo(channelA))
		request := awsRequest(t, post.method, "https://"+boundHost+post.path, post.body, "execute-api", false, "Content-Type", slackJSON)
		sendRequest(t, aws, aws.client(awsKeyPlaceholder), request).refused(t, "a Limited name of way sign", post)
	})

	for _, c := range []struct {
		name     string
		rows     map[string]projectaccesstest.Row
		projects []string
	}{
		{"the owner named no channel", map[string]projectaccesstest.Row{privKey: privateRow(nil, slackPerson)}, []string{privKey}},
		{"the two private projects share no channel", map[string]projectaccesstest.Row{
			privKey: privateRow([]string{channelA}, slackPerson),
			teamKey: privateRow([]string{teamOnly}, slackPerson),
		}, []string{privKey, teamKey}},
		{"Dispatch answered no slack_channels key", map[string]projectaccesstest.Row{privKey: {
			Visibility: "private", Owner: slackOwner, Listed: []string{slackPerson}, OmitSlackChannels: true,
		}}, []string{privKey}},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := newSlackBroker(t, c.rows, c.projects...)
			post := jsonPost(postTo(channelA))
			b.post(t, post).refused(t, c.name, post)
		})
	}
}

// channelPosts are the requests a grant of the Legion Slack bot token carries, whoever's grant it
// is: its post to a channel in each shape Slack reads, every key it may carry among them, the
// reads with their documented arguments, a direct message's thread among them, and files'
// downloads, whose names may spell a method or hold a %.
func channelPosts() []slackRow {
	api := func(p slackPost) slackPost { return on(slackAPIHost, p) }
	read := func(path string) slackPost { return api(slackPost{method: http.MethodGet, path: path}) }
	download := func(path string) slackPost {
		return on(slackFileHost, slackPost{method: http.MethodGet, path: path})
	}
	return []slackRow{
		{"slack-post.ts's own post to a channel", api(jsonPost(postTo(channelA)))},
		{"a form post to a channel", api(formPost("channel=" + channelB + "&text=the+release+notes+are+out"))},
		{"a post carrying every key the token's post may carry", api(jsonPost(`{"channel":"` + channelA + `","thread_ts":"` + slackThread + `","text":"x",` +
			`"blocks":[{"type":"section","text":{"type":"mrkdwn","text":"x"}}],"attachments":[{"text":"x"}],` +
			`"mrkdwn":true,"unfurl_links":false,"unfurl_media":false,"reply_broadcast":true}`))},
		{"a form post carrying blocks and a flag as strings", api(formPost("channel=" + channelA + "&text=x&blocks=%5B%5D&unfurl_links=false"))},
		{"a read of a direct message's history", read("/api/conversations.history?channel=" + directMessage + "&limit=10&cursor=x")},
		{"a read of a direct message's thread", read("/api/conversations.replies?channel=" + directMessage + "&ts=" + slackThread)},
		{"a read whose arguments are a form body", api(slackPost{method: http.MethodPost, path: "/api/conversations.replies",
			header: [][2]string{{"Content-Type", slackForm}}, body: "channel=" + directMessage + "&ts=" + slackThread})},
		{"a read whose arguments are a JSON body", api(slackPost{method: http.MethodPost, path: "/api/users.info",
			header: [][2]string{{"Content-Type", slackJSON}}, body: `{"user":"` + person + `","include_locale":true}`})},
		{"a read of a file", read("/api/files.info?file=F0FILE0001&count=10&page=1")},
		{"auth.test", api(slackPost{method: http.MethodPost, path: "/api/auth.test"})},
		{"a file's download named like a post", download("/files-pri/T0TEAM0001-F0FILE0001/chat.postMessage.txt")},
		{"a file's download named like conversations.open", download("/files-pri/T0TEAM0001-F0FILE0002/conversations.open.txt")},
		{"a file's download named a%25b.txt", download("/files-pri/T0TEAM0001-F0FILE0003/a%25b.txt")},
	}
}

// directMessages are the requests that grant must not carry: a post to anything but a C id, any
// call that is not one of the exact calls it may make, a method named by an argument among them,
// an argument a read does not document, a post body the proxy does not read one way, and every
// call to another host or with another method.
func directMessages(t *testing.T) []slackRow {
	t.Helper()
	jsonType := [][2]string{{"Content-Type", slackJSON}}
	formType := [][2]string{{"Content-Type", slackForm}}
	api := func(p slackPost) slackPost { return on(slackAPIHost, p) }
	call := func(method, body string) slackPost {
		return api(slackPost{method: http.MethodPost, path: "/api/" + method, header: jsonType, body: body})
	}
	read := func(path string) slackPost { return api(slackPost{method: http.MethodGet, path: path}) }
	post := func(path, body string) slackPost {
		return api(slackPost{method: http.MethodPost, path: path, header: jsonType, body: body})
	}
	return []slackRow{
		{"a post to a direct message", api(jsonPost(postTo(directMessage)))},
		{"a post to a person", api(jsonPost(postTo(person)))},
		{"a post to an Enterprise Grid person", api(jsonPost(postTo(gridPerson)))},
		{"a post to a G id, which Slack gives a group direct message", api(jsonPost(postTo(groupID)))},
		{"a form post to a person", api(formPost("channel=" + person + "&text=x"))},
		{"a channel name, which only Slack resolves", api(jsonPost(postTo("#general")))},
		{"a person's name", api(jsonPost(postTo("@someone")))},
		{"a channel id in lower case", api(jsonPost(postTo("c0allowed1")))},
		{"two channels in one", api(jsonPost(postTo(channelA + "," + person)))},
		{"JSON escaping a letter of channel to name a person", api(jsonPost(`{"chann\u0065l":"` + person + `","text":"x"}`))},
		{"conversations.open", call("conversations.open", `{"users":"`+person+`"}`)},
		{"conversations.open as a GET", read("/api/conversations.open?users=" + person)},
		{"chat.postEphemeral, even in a channel", call("chat.postEphemeral", `{"channel":"`+channelA+`","user":"`+person+`","text":"x"}`)},
		{"chat.scheduleMessage, even to a channel", call("chat.scheduleMessage", `{"channel":"`+channelA+`","post_at":"1900000000","text":"x"}`)},
		{"chat.meMessage", call("chat.meMessage", `{"channel":"`+channelA+`","text":"x"}`)},
		{"chat.startStream, even in a channel", call("chat.startStream", `{"channel":"`+channelA+`","thread_ts":"`+slackThread+`"}`)},
		{"chat.appendStream", call("chat.appendStream", `{"channel":"`+directMessage+`","ts":"`+slackThread+`","markdown_text":"x"}`)},
		{"chat.stopStream", call("chat.stopStream", `{"channel":"`+directMessage+`","ts":"`+slackThread+`"}`)},
		{"chat.update", call("chat.update", `{"channel":"`+channelA+`","ts":"`+slackThread+`","text":"x"}`)},
		{"chat.delete", call("chat.delete", `{"channel":"`+channelA+`","ts":"`+slackThread+`"}`)},
		{"assistant.threads.setStatus", call("assistant.threads.setStatus", `{"channel_id":"`+directMessage+`","thread_ts":"`+slackThread+`","status":"x"}`)},
		{"files.completeUploadExternal, even into a channel", call("files.completeUploadExternal", `{"files":[{"id":"F0FILE0001"}],"channel_id":"`+channelA+`"}`)},
		{"a file shared by channel.id, which Slack reads as channel_id", api(slackPost{method: http.MethodPost, path: "/api/files.completeUploadExternal", header: formType, body: "channel_id=" + channelA + "&channel.id=" + directMessage})},
		{"views.publish", call("views.publish", `{"user_id":"`+person+`","view":{"type":"home","blocks":[]}}`)},
		{"a method Slack might add later", call("messages.send", `{"channel":"`+channelA+`","text":"x"}`)},
		{"api.php naming chat.postMessage in its query", read("/api.php?method=chat.postMessage&channel=" + person + "&text=x")},
		{"auth.test naming chat.postMessage in its query", read("/api/auth.test?method=chat.postMessage&channel=" + person + "&text=x")},
		{"auth.test naming chat.postMessage in a form body", api(slackPost{method: http.MethodPost, path: "/api/auth.test", header: formType, body: "method=chat.postMessage&channel=" + person + "&text=x"})},
		{"auth.test naming chat.postMessage in a JSON body", post("/api/auth.test", `{"method":"chat.postMessage","channel":"`+person+`","text":"x"}`)},
		{"a post naming another method in its query", post(slackPostPath+"?method=api.test", postTo(channelA))},
		{"a post naming another method in its body", api(jsonPost(`{"channel":"` + channelA + `","text":"x","method":"api.test"}`))},
		{"a read naming token", read("/api/conversations.history?channel=" + channelA + "&token=xoxb-another")},
		{"a read naming an argument its method does not document", read("/api/users.info?user=" + person + "&channel=" + directMessage)},
		{"a read naming channel%00ignored", read("/api/conversations.replies?channel=" + channelA + "&channel%00ignored=" + person + "&ts=" + slackThread)},
		{"a read naming %20channel", read("/api/conversations.replies?channel=" + channelA + "&%20channel=" + gridPerson + "&ts=" + slackThread)},
		{"a read naming channel.id in a form body", api(slackPost{method: http.MethodPost, path: "/api/conversations.history", header: formType, body: "channel=" + channelA + "&channel.id=" + directMessage})},
		{"a read whose JSON body names channel twice", post("/api/conversations.history", `{"channel":"`+channelA+`","channel":"`+directMessage+`"}`)},
		{"a read with another method", api(slackPost{method: http.MethodPut, path: "/api/conversations.history?channel=" + channelA})},
		{"a post whose arguments are its query", read(slackPostPath + "?channel=" + channelA + "&text=x")},
		{"a person in the query of a post to a channel", post(slackPostPath+"?channel="+person, postTo(channelA))},
		{"JSON naming a person as CHANNEL beside a channel", api(jsonPost(`{"channel":"` + channelA + `","CHANNEL":"` + person + `","text":"x"}`))},
		{"JSON repeating channel", api(jsonPost(`{"channel":"` + channelA + `","channel":"` + directMessage + `","text":"x"}`))},
		{"a form naming channel again as chann%65l", api(formPost("channel=" + channelA + "&chann%65l=" + person + "&text=x"))},
		{"JSON carrying metadata", api(jsonPost(`{"channel":"` + channelA + `","text":"x","metadata":{"event_type":"x","event_payload":{}}}`))},
		{"JSON carrying a sender's name", api(jsonPost(`{"channel":"` + channelA + `","text":"x","username":"Someone Else"}`))},
		{"JSON whose blocks are a number", api(jsonPost(`{"channel":"` + channelA + `","blocks":5}`))},
		{"JSON whose mrkdwn is a number", api(jsonPost(`{"channel":"` + channelA + `","text":"x","mrkdwn":1}`))},
		{"JSON with a numeric channel", api(jsonPost(`{"channel":12345,"text":"x"}`))},
		{"JSON naming no channel", api(jsonPost(`{"text":"x"}`))},
		{"a post with no argument at all", api(slackPost{method: http.MethodPost, path: slackPostPath})},
		{"JSON that is no object", api(jsonPost(`["` + person + `"]`))},
		{"a second JSON value after the object", api(jsonPost(postTo(channelA) + `{"channel":"` + person + `"}`))},
		{"a multipart/form-data body", api(multipartPost(t))},
		{"a text/plain body", api(slackPost{method: http.MethodPost, path: slackPostPath, header: [][2]string{{"Content-Type", "text/plain; charset=utf-8"}}, body: postTo(channelA)})},
		{"Content-Encoding: gzip", api(slackPost{method: http.MethodPost, path: slackPostPath,
			header: [][2]string{{"Content-Type", slackJSON}, {"Content-Encoding", "gzip"}}, body: gzipped(t, postTo(channelA))})},
		{"two Content-Type headers", api(slackPost{method: http.MethodPost, path: slackPostPath,
			header: [][2]string{{"Content-Type", slackJSON}, {"Content-Type", slackForm}}, body: postTo(channelA)})},
		{"a body over 1 MiB", api(jsonPost(paddedTo(maxSlackPostBody + 1)))},
		{"chat.postMessage spelled with an escape", post("/api/chat%2EpostMessage", postTo(channelA))},
		{"chat.postMessage after a doubled slash", post("//api/chat.postMessage", postTo(channelA))},
		{"chat.postMessage with a trailing slash", post("/api/chat.postMessage/", postTo(channelA))},
		{"chat.postMessage under /API/", post("/API/chat.postMessage", postTo(channelA))},
		{"chat.postMessage under /api;x/", post("/api;x/chat.postMessage", postTo(channelA))},
		{"a read with a trailing slash", read("/api/conversations.replies/?channel=" + directMessage + "&ts=" + slackThread)},
		{"a path with a dot segment carrying a parameter", post("/files-pri/..;/api/chat.postMessage", postTo(person))},
		{"a post to a host that is not Slack's", jsonPost(postTo(channelA))},
		{"a POST to Slack's file host", on(slackFileHost, jsonPost(postTo(channelA)))},
	}
}

// TestTheLegionSlackBotTokenPostsOnlyInChannels: a grant of the Legion Slack bot token
// (requests.AirlockSecret.ChannelsOnly) carries its post to a channel, the reads with their
// documented arguments and a file's download, and refuses 403 DIRECT_MESSAGE_REFUSED, before any
// of it reaches Slack, every other call: a post to anything but a C id, every other method, a
// method named by an argument, an argument a read does not document, a post body it does not read
// one way, another host and another method. A grant of any other secret carries every one of
// those requests as before. Every post that carries the grant's placeholder goes only once Slack's
// conversations.info, asked with the real token, calls its channel a channel: a group direct message
// or a direct message with a C id, and an answer the proxy cannot read, post nothing, and a second
// post to a channel asks nothing again. A Limited grant of the token is held to both rules and asks
// Slack too, so a group direct message its owner listed by a C id posts nothing, and a binding of the
// token that is no header swap carries nothing.
// If this test fails because it is brittle, delete it.
func TestTheLegionSlackBotTokenPostsOnlyInChannels(t *testing.T) {
	t.Parallel()
	value := map[string]string{requests.SlotValue: slackValue}
	onlyChannels := requests.AirlockSecret{Slots: value, ChannelsOnly: true}
	r := slackHostsRig(t)
	grantSlack(r, channelsOnlyPlaceholder, "grant-slack-channels-only", requests.AirlockGrantName{}, onlyChannels)
	grantSlack(r, unlimitedPlaceholder, "grant-slack-other", requests.AirlockGrantName{}, requests.AirlockSecret{Slots: value})
	channelsOnlyClient, other := r.client(channelsOnlyPlaceholder), r.client(unlimitedPlaceholder)
	served, refused := channelPosts(), directMessages(t)

	for _, row := range served {
		t.Run("served/"+row.name, func(t *testing.T) {
			sent, _ := sendSlack(t, r, channelsOnlyClient, channelsOnlyPlaceholder, row.post).lookups()
			sent.served(t, row.name, row.post, slackValue)
		})
	}
	for _, row := range refused {
		t.Run("refused/"+row.name, func(t *testing.T) {
			sent, _ := sendSlack(t, r, channelsOnlyClient, channelsOnlyPlaceholder, row.post).lookups()
			sent.refusedAs(t, row.name, row.post, codeChannelsOnly, channelsOnly)
		})
	}
	for _, row := range append(served, refused...) {
		t.Run("another secret/"+row.name, func(t *testing.T) {
			sendSlack(t, r, other, unlimitedPlaceholder, row.post).served(t, row.name+", by a grant of another secret", row.post, slackValue)
		})
	}

	t.Run("a read of conversations.info, which asks nothing more", func(t *testing.T) {
		p := on(slackAPIHost, slackPost{method: http.MethodGet, path: slackLookupPath + "?channel=" + directMessage})
		sendSlack(t, r, channelsOnlyClient, channelsOnlyPlaceholder, p).served(t, "a read of conversations.info", p, slackValue)
	})

	t.Run("an argument the method does not document, which ends the reading of the body", func(t *testing.T) {
		for _, c := range []struct{ name, body, words string }{
			{"a key of no meaning before a body that breaks off", `{"unknown":1,`, `"unknown" is no argument conversations.history documents`},
			{"a documented key given twice before a body that breaks off", `{"limit":1,"limit":2,`, "the JSON body carries a key twice"},
			{"a key longer than a refusal repeats", `{"` + strings.Repeat("k", answer.FieldBytes+1) + `":1}`, `"` + strings.Repeat("k", answer.FieldBytes) + `" is no argument conversations.history documents`},
		} {
			p := on(slackAPIHost, slackPost{method: http.MethodPost, path: "/api/conversations.history", header: [][2]string{{"Content-Type", slackJSON}}, body: c.body})
			got := sendSlack(t, r, channelsOnlyClient, channelsOnlyPlaceholder, p)
			got.refusedAs(t, c.name, p, codeChannelsOnly, channelsOnly+": "+c.words)
		}
	})

	t.Run("a post that carries a token of the command's own, which asks nothing", func(t *testing.T) {
		p := on(slackAPIHost, jsonPost(postTo(freshChannel)))
		sendSlack(t, r, channelsOnlyClient, "a-token-of-the-commands-own", p).served(t, "a post with the command's own token", p, "a-token-of-the-commands-own")
	})

	t.Run("the conversations.info lookup", func(t *testing.T) {
		lookupRig := slackHostsRig(t)
		grantSlack(lookupRig, channelsOnlyPlaceholder, "grant-slack-lookups", requests.AirlockGrantName{}, onlyChannels)
		client := lookupRig.client(channelsOnlyPlaceholder)
		send := func(p slackPost) (slackAnswer, []seenRequest) {
			return sendSlack(t, lookupRig, client, channelsOnlyPlaceholder, p).lookups()
		}

		for _, c := range []struct{ name, channel string }{
			{"a group direct message with a C id", groupDMChannel},
			{"a direct message with a C id", directChannel},
			{"a channel Slack refuses to describe", brokenChannel},
			{"a channel whose answer is no JSON", garbledChannel},
		} {
			p := on(slackAPIHost, jsonPost(postTo(c.channel)))
			sent, asked := send(p)
			sent.refusedAs(t, c.name, p, codeChannelsOnly, channelsOnly)
			if len(asked) != 1 || asked[0].Query != "channel="+c.channel || asked[0].Header.Get("Authorization") != "Bearer "+slackValue {
				t.Errorf("%s: the proxy asked %+v; want one conversations.info of %s under the real token", c.name, asked, c.channel)
			}
			if strings.Contains(sent.body, slackValue) || strings.Contains(fmt.Sprint(sent.refusals), slackValue) {
				t.Errorf("%s: the refusal %q or its line carries the token", c.name, sent.body)
			}
		}

		startStream := on(slackAPIHost, slackPost{method: http.MethodPost, path: "/api/chat.startStream", header: [][2]string{{"Content-Type", slackJSON}},
			body: `{"channel":"` + groupDMChannel + `","thread_ts":"` + slackThread + `"}`})
		sent, asked := send(startStream)
		sent.refusedAs(t, "chat.startStream in a group direct message with a C id", startStream, codeChannelsOnly, channelsOnly)
		if len(asked) != 0 {
			t.Errorf("chat.startStream asked %+v; want no lookup, the method refused as it is", asked)
		}

		toFresh := on(slackAPIHost, jsonPost(postTo(freshChannel)))
		for i, want := range []int{1, 0} {
			sent, asked := send(toFresh)
			sent.served(t, fmt.Sprintf("post %d to a channel", i+1), toFresh, slackValue)
			if len(asked) != want {
				t.Errorf("post %d to %s asked %d lookups; want %d", i+1, freshChannel, len(asked), want)
			}
		}
	})

	t.Run("a Limited grant, which asks Slack too", func(t *testing.T) {
		limitedRig := slackHostsRig(t)
		grantSlack(limitedRig, bothPlaceholder, "grant-slack-both-lookups", limitedTo(freshChannel, directMessage, groupDMChannel), onlyChannels)
		both := limitedRig.client(bothPlaceholder)
		send := func(p slackPost) (slackAnswer, []seenRequest) {
			return sendSlack(t, limitedRig, both, bothPlaceholder, p).lookups()
		}
		toDirect := on(slackAPIHost, jsonPost(postTo(directMessage)))
		sent, _ := send(toDirect)
		sent.refusedAs(t, "a post to the listed direct message", toDirect, codeChannelsOnly, channelsOnly)
		toFresh := on(slackAPIHost, jsonPost(postTo(freshChannel)))
		sent, asked := send(toFresh)
		sent.served(t, "a post to the listed channel", toFresh, slackValue)
		if len(asked) != 1 {
			t.Errorf("the post to the listed channel asked %d lookups; want one", len(asked))
		}
		toGroupDM := on(slackAPIHost, jsonPost(postTo(groupDMChannel)))
		sent, asked = send(toGroupDM)
		sent.refusedAs(t, "a post to a group direct message its owner listed by a C id", toGroupDM, codeChannelsOnly, channelsOnly)
		if len(asked) != 1 {
			t.Errorf("the post to the listed group direct message asked %d lookups; want one", len(asked))
		}
		toUnlisted := on(slackAPIHost, jsonPost(postTo(unlisted)))
		sendSlack(t, limitedRig, both, bothPlaceholder, toUnlisted).refused(t, "a post to a channel nobody listed", toUnlisted)
	})

	t.Run("a binding of the token that is no header swap", func(t *testing.T) {
		aws := newAWSRig(t, false)
		values := map[string]string{requests.SlotAWSAccessKeyID: awsRealKeyID, requests.SlotAWSSecretAccessKey: awsRealSecret}
		aws.grants.setValues(testGrantID, map[string]requests.AirlockSecret{awsName: {Slots: values, ChannelsOnly: true}})
		post := jsonPost(postTo(channelA))
		request := awsRequest(t, post.method, "https://"+boundHost+post.path, post.body, "execute-api", false, "Content-Type", slackJSON)
		sendRequest(t, aws, aws.client(awsKeyPlaceholder), request).refusedAs(t, "a ChannelsOnly name of way sign", post, codeChannelsOnly, channelsOnly)
	})
}

// TestAProfileOfTheLegionSlackBotTokenPostsOnlyInChannels: the real machine releases a profile
// whose source is LEGION_SLACK_BOT_TOKEN as ChannelsOnly, though the session asks for it by another
// name and names a public project alone, which limits nothing: the proxy asks Slack about the
// channel once and carries its post to a channel nobody listed, and refuses its post to a person
// 403 DIRECT_MESSAGE_REFUSED.
// If this test fails because it is brittle, delete it.
func TestAProfileOfTheLegionSlackBotTokenPostsOnlyInChannels(t *testing.T) {
	t.Parallel()
	public := projectaccesstest.Row{Visibility: "public", Owner: slackOwner, SlackChannels: []string{channelA}}
	profile := `{"name": "` + slackName + `", "source": "` + policy.LegionSlackBotToken + `"}`
	b := newSlackBrokerOf(t, policy.LegionSlackBotToken, []string{profile}, map[string]projectaccesstest.Row{privKey: public}, privKey)
	answerLookups(b.rig)
	toUnlisted := on(slackAPIHost, jsonPost(postTo(unlisted)))
	sent, asked := b.post(t, toUnlisted).lookups()
	sent.served(t, "a post to a channel nobody listed", toUnlisted, slackValue)
	if len(asked) != 1 {
		t.Errorf("the post asked %d lookups; want one", len(asked))
	}
	toPerson := on(slackAPIHost, jsonPost(postTo(person)))
	b.post(t, toPerson).refusedAs(t, "a post to a person", toPerson, codeChannelsOnly, channelsOnly)
}

func TestABoundCallLogsTheAuthenticatedFullMember(t *testing.T) {
	t.Parallel()
	const operator = "airlock-member@example.com"
	const allowedMessage = "airlock proxy: a call to a bound host"
	const refusedMessage = "broker: answer refused"
	const reason = "a private project's grant of this secret posts only with POST /api/chat.postMessage, carrying channel, thread_ts and text, to a Slack channel its project's owner named: the channel is not one its project's owner named"

	m := newSlackMachine(t, slackName, nil, map[string]projectaccesstest.Row{privKey: privateRow([]string{channelA}, operator)})
	m.dispatch.SetMemberKind(operator, "full")
	password := m.session(t, operator, slackName, privKey)
	r := newServedRig(t, []string{slackAPIHost}, proxyrules.Rules{}, Options{Grants: m, Clock: m.clock})
	client := r.client(password)
	t.Cleanup(client.CloseIdleConnections)
	post := func(channel string) (*http.Response, string) {
		return r.do(client, http.MethodPost, "https://"+slackAPIHost+"/api/chat.postMessage", postTo(channel),
			"Authorization", "Bearer "+password, "Content-Type", slackJSON,
			"X-Person", "claimed@example.com", "X-Member-Kind", "limited")
	}

	allowed, allowedBody := post(channelA)
	refused, refusedBody := post(channelB)
	if allowed.StatusCode != http.StatusOK || len(r.requests()) != 1 {
		t.Fatalf("listed-channel post answered %d %q, %d upstream calls total; want 200 and one upstream call", allowed.StatusCode, allowedBody, len(r.requests()))
	}
	allowedID, refusedID := allowed.Header.Get(answer.Header), refused.Header.Get(answer.Header)
	if !answerIDPattern.MatchString(refusedID) || allowedID == refusedID || refused.StatusCode != http.StatusForbidden ||
		refusedBody != "airlock: "+reason+" (answer "+refusedID+")\n" {
		t.Fatalf("unlisted-channel post answered %d %q with answer id %q; want the existing 403 refusal and its own answer id", refused.StatusCode, refusedBody, refusedID)
	}
	r.logs.callsAtLeast(t, 1)
	seen := map[string]int{}
	var personID string
	for _, line := range r.logs.writtenLines(t) {
		message, _ := line["message"].(string)
		switch message {
		case allowedMessage:
			if line["answer_id"] != allowedID || line["allowed"] != true {
				t.Errorf("allowed call log has answer id %v and allowed=%v; want %s and true", line["answer_id"], line["allowed"], allowedID)
			}
		case refusedMessage:
			if line["answer_id"] != refusedID || line["code"] != "CHANNEL_NOT_ALLOWED" || line["reason"] != reason {
				t.Errorf("refusal log has answer id %v, code %v and reason %v; want %s, CHANNEL_NOT_ALLOWED and %q", line["answer_id"], line["code"], line["reason"], refusedID, reason)
			}
		default:
			continue
		}
		seen[message]++
		gotID := requireLogPerson(t, line, operator, "claimed@example.com")
		if personID == "" {
			personID = gotID
		}
		if gotID != personID || line["member_kind"] != "full" {
			t.Errorf("%s logged person=%q member_kind=%v; want %s and full", message, gotID, line["member_kind"], personID)
		}
		t.Logf("%s person=%q member_kind=%q reason=%v", message, gotID, line["member_kind"], line["reason"])
	}
	if seen[allowedMessage] != 1 || seen[refusedMessage] != 1 {
		t.Errorf("logged %d bound calls and %d refusals; want one each", seen[allowedMessage], seen[refusedMessage])
	}
}

// TestAPrivateProjectsSlackGrantHearsTheOwnersChangeWithinThirtySeconds: an owner who takes a channel
// off PRIV's list reaches a proxy already holding the token. Nobody tells the broker of it, so the
// broker goes by Dispatch's last answer until that is projectaccess.CacheTTL old; the next post then
// reads the new list, and the proxy refuses the channel the owner took off and carries the one they
// kept, though it still holds the token's value.
// If this test fails because it is brittle, delete it.
func TestAPrivateProjectsSlackGrantHearsTheOwnersChangeWithinThirtySeconds(t *testing.T) {
	b := newSlackBroker(t, map[string]projectaccesstest.Row{privKey: privateRow([]string{channelA, channelB}, slackPerson)}, privKey)
	toA := jsonPost(postTo(channelA))
	b.post(t, toA).served(t, "a post to "+channelA+" before the owner's change", toA, slackValue)

	b.dispatch.SetRow(privKey, privateRow([]string{channelB}, slackPerson))
	asked := b.dispatch.Calls()
	b.clock.Advance(projectaccess.CacheTTL + time.Second)

	b.post(t, toA).refused(t, "a post to "+channelA+" after the owner took it off and the kept answer ran out", toA)
	if b.dispatch.Calls() == asked {
		t.Fatal("the refusal came from no read of the changed list: Dispatch was not asked again")
	}
	toB := jsonPost(postTo(channelB))
	b.post(t, toB).served(t, "a post to "+channelB+", which the owner kept", toB, slackValue)
}

func TestAProjectOutageSendsNoCredentialThroughTheProxy(t *testing.T) {
	for _, row := range []struct {
		name, secret, value string
		project             projectaccesstest.Row
	}{
		{"public project", privToken, privValue, projectaccesstest.Row{Visibility: "public", Owner: slackOwner}},
		{"channel restricted", slackName, slackValue, privateRow([]string{channelA}, slackPerson)},
	} {
		t.Run(row.name, func(t *testing.T) {
			m := newSlackMachine(t, slackName, nil, map[string]projectaccesstest.Row{privKey: row.project})
			m.dispatch.SetMemberKind(slackPerson, "full")
			access := m.Projects.(*projectaccess.Client)
			access.Keep(m.Store, nil, nil)
			password := m.session(t, slackPerson, row.secret, privKey)
			r := newServedRig(t, []string{slackAPIHost}, proxyrules.Rules{}, Options{Grants: m})
			client := r.client(password)
			t.Cleanup(client.CloseIdleConnections)
			post := on(slackAPIHost, jsonPost(postTo(channelA)))
			sendSlack(t, r, client, password, post).served(t, "before the outage", post, row.value)
			if err := access.AwaitKept(testwait.Context(t)); err != nil {
				t.Fatal(err)
			}

			m.dispatch.SetDown(true)
			m.clock.Advance(time.Minute)
			calls, arrivals := m.dispatch.ProjectCalls(), len(r.requests())
			request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, "https://"+slackAPIHost+post.path, strings.NewReader(post.body))
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Authorization", "Bearer "+password)
			request.Header.Set("Content-Type", slackJSON)
			response, err := client.Do(request)
			status := 0
			if response != nil {
				status = response.StatusCode
				response.Body.Close()
			}
			if got := len(r.requests()) - arrivals; got != 0 {
				t.Errorf("the destination received %d additional calls during the outage; want zero", got)
			}
			if m.dispatch.ProjectCalls() == calls {
				t.Error("the proxy did not try to check the project's access during the outage")
			}
			if err == nil && status != http.StatusServiceUnavailable {
				t.Errorf("the call during the outage answered HTTP %d; want 503", status)
			}
			t.Logf("outage status=%d, credential-bearing destination arrivals before=%d, new destination arrivals=%d", status, arrivals, len(r.requests())-arrivals)
		})
	}
}

type beforeProxyValues struct {
	*slackMachine
	before func(string)
}

func (m *beforeProxyValues) AirlockValues(ctx context.Context, grant string) (map[string]requests.AirlockSecret, string, error) {
	m.before(grant)
	return m.Machine.AirlockValues(ctx, grant)
}

func TestTheProxySendsNoPrivateValueWhenMembershipFailsAfterConnectionCheck(t *testing.T) {
	m := newSlackMachine(t, slackName, nil, map[string]projectaccesstest.Row{
		privKey: privateRow([]string{channelA}, slackPerson),
	})
	m.dispatch.SetMemberKind(slackPerson, "full")
	access := m.Projects.(*projectaccess.Client)
	access.Keep(m.Store, nil, nil)
	first := m.session(t, slackPerson, privToken, privKey)
	second := m.session(t, slackPerson, privToken, privKey)
	target, err := m.ProxyPlaceholderGrant(t.Context(), second)
	if err != nil {
		t.Fatal(err)
	}
	var statusCall atomic.Int64
	stopMembership := sync.OnceFunc(func() {
		m.clock.Advance(time.Minute)
		m.dispatch.WhileOnItsWay(privKey, func() {
			statusCall.Store(int64(m.dispatch.ProjectCalls()))
			m.dispatch.SetProjectsDown(true)
		})
	})
	grants := &beforeProxyValues{slackMachine: m, before: func(grant string) {
		if grant == target {
			stopMembership()
		}
	}}
	r := newServedRig(t, []string{slackAPIHost}, proxyrules.Rules{}, Options{Grants: grants})
	firstClient, secondClient := r.client(first), r.client(second)
	t.Cleanup(firstClient.CloseIdleConnections)
	t.Cleanup(secondClient.CloseIdleConnections)
	post := on(slackAPIHost, jsonPost(postTo(channelA)))
	sendSlack(t, r, firstClient, first, post).served(t, "with live membership", post, privValue)
	if err := access.AwaitKept(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}

	got := sendSlack(t, r, secondClient, second, post)
	if asked := statusCall.Load(); asked == 0 || int64(m.dispatch.ProjectCalls()) <= asked {
		t.Fatalf("the values read did not reach the membership question after private status; status call=%d, project calls=%d", asked, m.dispatch.ProjectCalls())
	}
	if got.status != http.StatusServiceUnavailable || len(got.seen) != 0 {
		t.Fatalf("proxy call during unavailable membership answered %d and reached the destination %d times; want 503 and no arrivals", got.status, len(got.seen))
	}

	m.dispatch.SetProjectsDown(false)
	m.clock.Advance(time.Minute)
	sendSlack(t, r, secondClient, second, post).served(t, "on the same grant after membership confirmation", post, privValue)
}

// The real machine's projects and people: PRIV and TEAM are private and slackOwner's; the
// session is slackPerson's; slackInsider is someone else on a list.
const (
	privKey       = "PRIV"
	teamKey       = "TEAM"
	slackOwner    = "alice@example.com"
	slackPerson   = "sami@example.com"
	slackInsider  = "carol@example.com"
	slackAudience = "broker"
)

// privateRow is a private project slackOwner owns, whose access list names listed and whose owner
// named channels.
func privateRow(channels []string, listed ...string) projectaccesstest.Row {
	return projectaccesstest.Row{Visibility: "private", Owner: slackOwner, Listed: listed, SlackChannels: channels}
}

// slackMachine is the real request machine: a store of its own, a policy serving the token tagged
// project-channels=slack and agent tier through a profile of its own name whose proxy block is
// slackRules' entry, and a second secret of that kind, privToken, which belongs to PRIV. One client,
// which keeps its answers as a running broker's does, asks the stand-in Dispatch over the whole test.
type slackMachine struct {
	*requests.Machine
	dispatch *projectaccesstest.Server
	// clock is the proxy's Options.Clock and the clock of the client of Dispatch: it stands until the
	// test moves it. It is set ahead of the wall clock, which the machine's rows and the client's
	// bound on a read go by.
	clock *clocktest.Fake
}

// newSlackMachine builds it, with the token stored under the name source, the profiles file holding
// profiles, and Dispatch answering rows. It skips t when BROKER_TEST_DATABASE_URL is unset
// (storetest.Open).
func newSlackMachine(t *testing.T, source string, profiles []string, rows map[string]projectaccesstest.Row) *slackMachine {
	t.Helper()
	st := storetest.Open(t)
	file := policytest.KindsFileOf(slackKindJSON, profiles...)
	token := policytest.Proxied(policytest.Secret(source, policy.OwnerShared, policy.TierAgent, slackValue), "slack")
	token.Tags[policy.TagProjectChannels] = policy.ProjectChannelsSlack
	private := policytest.Proxied(policytest.Secret(privToken, policy.OwnerShared, policy.TierAgent, privValue), "slack")
	private.Tags[policy.TagProject] = privKey
	local := memory.New(token, private)
	loader := policytest.Loader(local)
	loader.Configuration.ProjectChecks = true
	loader.Profiles = policytest.Profiles(t, file)
	loader = policytest.Bind(loader, st)
	current, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatalf("policy.NewCurrent: %v", err)
	}
	clock := clocktest.New(time.Now().Add(time.Minute))
	dispatch := projectaccesstest.NewServer(t, rows, nil)
	client := projectaccess.New(dispatch.URL, dispatch.Account, nil)
	client.UseClock(clock.Now)
	return &slackMachine{dispatch: dispatch, clock: clock, Machine: &requests.Machine{
		Store: st, Policy: current, Secrets: local, PendingTTL: 12 * time.Hour,
		Audience: slackAudience, Skew: time.Minute, Replay: replayOnce(st),
		Chain:           requests.NewChainVerifier(st, slackAudience, time.Minute, current),
		AirlockProxyURL: "http://127.0.0.1:13381",
		ProxyRoots: func() string {
			return "-----BEGIN CERTIFICATE-----\nslack-test-airlock-ca\n-----END CERTIFICATE-----\n"
		},
		Projects: client,
	}}
}

// session enrolls a session of operator's naming projects, grants it the secret name, releases that as
// a command would be given it, and answers the proxy password, which is its placeholder.
func (m *slackMachine) session(t *testing.T, operator, name string, projects ...string) string {
	t.Helper()
	enrollmentID, key := enrolSession(t, m.Store, operator, projects)
	compact, err := record.Sign(key, slackAudience, []record.AuthorizationDetail{{Type: "agent_secret", Identifier: name, Actions: []string{"inject"}}},
		"post the release notes", "", nil, time.Now())
	if err != nil {
		t.Fatalf("record.Sign: %v", err)
	}
	request, err := m.Create(t.Context(), fixturePrincipal(t, m.Machine, enrollmentID), compact, "")
	if err != nil || request.GrantID == nil {
		t.Fatalf("Create(%s) = %+v, %v; want a grant at once, as the secret is shared and agent tier", name, request, err)
	}
	release, err := m.Values(t.Context(), *request.GrantID, enrollmentID, requests.ReleaseCall{})
	if err != nil || release.Airlock == nil {
		t.Fatalf("Values = %+v, %v; want %s held back behind the airlock", release, err, name)
	}
	return release.Airlock.ProxyPassword
}

// lose has Dispatch tell the broker of loss, as POST /v1/access-losses does.
func (m *slackMachine) lose(t *testing.T, loss wire.AccessLoss) {
	t.Helper()
	loss.ID, loss.RecordedAt = uuid.NewString(), time.Now()
	if err := oauthstore.New(m.Store.Pool).EndLost(t.Context(), []wire.AccessLoss{loss}); err != nil {
		t.Fatalf("EndLost(%+v): %v", loss, err)
	}
}

// slackBroker is a slackMachine behind the proxy, and one session of slackPerson's that holds the
// token.
type slackBroker struct {
	*rig
	*slackMachine
	client   *http.Client
	password string
}

// post sends p as the session's command does.
func (b *slackBroker) post(t *testing.T, p slackPost) slackAnswer {
	t.Helper()
	return sendSlack(t, b.rig, b.client, b.password, p)
}

// newSlackBroker builds it, with Dispatch answering rows and the session naming projects.
func newSlackBroker(t *testing.T, rows map[string]projectaccesstest.Row, projects ...string) *slackBroker {
	t.Helper()
	return newSlackBrokerOf(t, slackName, nil, rows, projects...)
}

// newSlackBrokerOf is newSlackBroker with the token stored under the name source and the profiles
// file holding profiles: the session asks for slackName all the same, which a profile names where
// source is another name.
func newSlackBrokerOf(t *testing.T, source string, profiles []string, rows map[string]projectaccesstest.Row, projects ...string) *slackBroker {
	t.Helper()
	m := newSlackMachine(t, source, profiles, rows)
	password := m.session(t, slackPerson, slackName, projects...)
	r := newServedRig(t, []string{slackAPIHost, slackFileHost}, proxyrules.Rules{}, Options{Grants: m, Clock: m.clock})
	return &slackBroker{rig: r, slackMachine: m, client: r.client(password), password: password}
}

// enrolSession writes a live session of operator's naming projects, under a launcher credential
// of that person's, straight into the store, as requests' own tests write theirs, and answers the
// enrollment and the key its requests are signed with.
func enrolSession(t *testing.T, st *store.Store, operator string, projects []string) (string, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	credentialID := uuid.New()
	if _, err := st.Pool.Exec(t.Context(), `insert into launcher_credentials (id, operator, service, host, key_thumbprint, public_jwk, expires_at)
		values ($1,$2,null,'devbox-test',$3,'{}'::jsonb, now() + interval '30 days')`, credentialID, operator, uuid.NewString()); err != nil {
		t.Fatalf("insert launcher_credentials: %v", err)
	}
	id := uuid.NewString()
	if _, err := st.Pool.Exec(t.Context(), `insert into enrollments (id, kind, runtime_id, operator, thumbprint, subject, launcher_credential_id, lease_expires_at, projects)
		values ($1,'session',$2,$3,$4,null,$5, now() + interval '1 hour', $6)`, id, "box-slack-"+id, operator, thumbprint, credentialID, projects); err != nil {
		t.Fatalf("insert enrollments: %v", err)
	}
	return id, key
}

// replayOnce is Machine.Replay over the proof_jtis table, as enroll.Service.Replay is.
func replayOnce(st *store.Store) func(context.Context, string, time.Time) (bool, error) {
	return func(ctx context.Context, jti string, expires time.Time) (bool, error) {
		_, err := st.Pool.Exec(ctx, `insert into proof_jtis (jti, expires_at) values ($1,$2)`, jti, expires)
		if store.IsUniqueViolation(err) {
			return false, nil
		}
		return err == nil, err
	}
}
