package proxy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/requests"
)

const (
	// channelNotAllowed is that refusal's words; the rule the request broke follows them.
	channelNotAllowed = "a private project's grant of this secret posts only with POST /api/chat.postMessage, carrying channel, thread_ts and text, to a Slack channel its project's owner named"
	// slackPostPath is the one path a Limited name may be spent on, and the one post a grant of
	// the Legion Slack bot token makes.
	slackPostPath = "/api/chat.postMessage"
	// maxSlackPostBody is the largest body such a post may carry, 1 MiB: a message is a few
	// kilobytes, and the check holds the whole body in memory to read it before it goes on.
	maxSlackPostBody = 1 << 20
	// channelsOnly is the words of the refusal of a call of the Legion Slack bot token
	// (slackChannelsOnly, slackChannelLookup); the rule the request broke follows them.
	channelsOnly = "Legion posts only in Slack channels, by the operator's decision that Legion never sends a person a direct message"
	// slackAllowed names every call slackChannelsOnly carries, for the refusal of any other.
	slackAllowed = "the token is spent only on a GET or a POST of /api/auth.test, /api/conversations.history, /api/conversations.info, /api/conversations.replies, /api/files.info or /api/users.info with the arguments Slack documents for it, on POST /api/chat.postMessage to a channel, and on a GET of a file on " + slackFileHost
	// slackAPIHost is the host of Slack's Web API, and slackFileHost the host of its files.
	slackAPIHost  = "slack.com"
	slackFileHost = "files.slack.com"
	// slackLookupTimeout bounds one conversations.info lookup (slackChannelLookup), and
	// slackLookupLife is how long an answer that named a channel is used again.
	slackLookupTimeout = 5 * time.Second
	slackLookupLife    = 10 * time.Minute
	// maxSlackLookupAnswer bounds the answer to one such lookup.
	maxSlackLookupAnswer = 1 << 20
)

// slackReads are the reads a grant of the Legion Slack bot token may make, by method, each with
// the argument names Slack documents for it but token, which the grant's header carries. Slack
// takes the method from an argument as well as from the path, and reads names it does not know as
// ones it knows, so a read carrying any other name is refused.
var slackReads = map[string][]string{
	"auth.test":             nil,
	"conversations.history": {"channel", "cursor", "include_all_metadata", "inclusive", "latest", "limit", "oldest"},
	"conversations.info":    {"channel", "include_locale", "include_num_members"},
	"conversations.replies": {"channel", "cursor", "include_all_metadata", "inclusive", "latest", "limit", "oldest", "ts"},
	"files.info":            {"count", "cursor", "file", "limit", "page"},
	"users.info":            {"include_locale", "user"},
}

// slackKind is what a key of a post may hold in a JSON body. A form body holds strings alone.
type slackKind int

const (
	// slackString is a string.
	slackString slackKind = iota
	// slackFlag is a boolean, or a string spelling one.
	slackFlag
	// slackStructure is an array, or a string holding one.
	slackStructure
)

// holds reports whether raw, one JSON value, is one v may be.
func (v slackKind) holds(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	switch {
	case len(raw) == 0:
		return false
	case raw[0] == '"':
		return true
	case v == slackFlag:
		return string(raw) == "true" || string(raw) == "false"
	case v == slackStructure:
		return raw[0] == '['
	}
	return false
}

// slackPostKeys are the keys a Limited name's post may carry, the three slack_post sends
// (packages/envoy-client/src/slack-post.ts). Every other key is refused, metadata first among
// them: Slack's reference says posted metadata "is accessible to any app or user who is a member
// of that workspace", so a post to an allowed channel could otherwise put a private project's
// content where every member reads it. blocks, attachments, reply_broadcast and every unknown
// key go the same way.
var slackPostKeys = map[string]slackKind{"channel": slackString, "thread_ts": slackString, "text": slackString}

// channelsOnlyPostKeys are the keys a post of the Legion Slack bot token may carry
// (slackChannelsOnly): slackPostKeys, the message's form, and the two keys that say how Slack
// shows its links. metadata, the sender's name and icon, and every key a later Slack names, which
// no check here reads, are refused.
var channelsOnlyPostKeys = map[string]slackKind{
	"channel": slackString, "thread_ts": slackString, "text": slackString,
	"blocks": slackStructure, "attachments": slackStructure, "mrkdwn": slackFlag,
	"unfurl_links": slackFlag, "unfurl_media": slackFlag, "reply_broadcast": slackFlag,
}

// slackID is the shape of a Slack id: a capital letter that says what it names, then capital
// letters and digits.
var slackID = regexp.MustCompile(`^[A-Z][A-Z0-9]+$`)

// slackErrorCode is the shape of an error code of Slack's, the one text of a lookup's answer a
// refusal repeats.
var slackErrorCode = regexp.MustCompile(`^[a-z_]{1,64}$`)

// slackPostAllowed reads r as a post of a Limited name and answers its body when r is one, or why
// it is not: readSlackPost with slackPostKeys, and then channel is one of channels byte for byte
// (slackChannelRefused), so a channel's name, which only Slack resolves, is refused. The body
// answered is the bytes read, which the caller serves upstream in place of r's own, so the post
// Slack receives is the post this read, and the channel answered is the one this read, which the
// caller holds against the channels a later read of the grant lists (slackChannelRefused).
func slackPostAllowed(r *http.Request, channels []string) (body []byte, channel, why string) {
	body, channel, why = readSlackPost(r, slackPostKeys)
	if why == "" {
		why = slackChannelRefused(channels, channel)
	}
	if why != "" {
		return nil, "", why
	}
	return body, channel, ""
}

// slackChannelRefused is slackPostAllowed's channel rule: why channel is not one of channels byte
// for byte, or "" when it is one.
func slackChannelRefused(channels []string, channel string) string {
	if !slices.Contains(channels, channel) {
		return "the channel is not one its project's owner named"
	}
	return ""
}

// readSlackPost reads r as a post that may carry keys, and answers its body and its channel when r
// is one, or why it is not. It passes only a request every rule below holds for, and the rules
// give the body one reading, the one a strict receiver makes:
//
//  1. the method is POST, the path is exactly /api/chat.postMessage as sent (no escape in it),
//     and there is no query, since serveBound forwards r.URL's path and query as they came;
//  2. there is exactly one Content-Type, which mime.ParseMediaType reads as application/json or
//     application/x-www-form-urlencoded with at most a charset parameter, utf-8 in any case;
//  3. there is no Content-Encoding, and the body, read once, is at most maxSlackPostBody;
//  4. a JSON body is walked token by token, never decoded into a struct, whose case-insensitive
//     key match would read {"channel":"C_OTHER","CHANNEL":"C_ALLOWED"} as the allowed channel
//     while Slack posts to the other: one object, whose keys, byte for byte, are among keys,
//     none twice, channel among them, each value one its key may hold (slackKind), and nothing
//     after it but white space;
//  5. a form body is url.ParseQuery's, keys compared once percent-decoded (chann%65l is channel),
//     each among keys with exactly one value, channel among them.
func readSlackPost(r *http.Request, keys map[string]slackKind) (body []byte, channel, why string) {
	switch {
	case r.Method != http.MethodPost:
		return nil, "", "the method is not POST"
	case r.URL.Path != slackPostPath || r.URL.RawPath != "":
		return nil, "", "the path is not " + slackPostPath
	case r.URL.RawQuery != "" || r.URL.ForceQuery:
		return nil, "", "the request carries a query"
	}
	mediaType, why := slackBodyType(r)
	if why != "" {
		return nil, "", why
	}
	body, why = readSlackBody(r)
	if why != "" {
		return nil, "", why
	}
	if mediaType == "application/json" {
		channel, why = jsonPostChannel(body, keys)
	} else {
		channel, why = formPostChannel(body, keys)
	}
	if why != "" {
		return nil, "", why
	}
	return body, channel, ""
}

// jsonPostChannel is the channel of a JSON post as rule 4 reads it, or why the body is not one.
func jsonPostChannel(body []byte, keys map[string]slackKind) (string, string) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return "", "the JSON body is not one object"
	}
	seen := map[string]bool{}
	var channel string
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return "", "the JSON body cannot be read"
		}
		key, _ := token.(string)
		kind, known := keys[key]
		switch {
		case !known:
			return "", "the JSON body carries a key other than " + keyList(keys)
		case seen[key]:
			return "", "the JSON body carries a key twice"
		}
		seen[key] = true
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return "", "the JSON body cannot be read"
		}
		if !kind.holds(value) {
			return "", "the JSON body's " + key + " is not a value Slack reads for it"
		}
		if key == "channel" {
			if err := json.Unmarshal(value, &channel); err != nil {
				return "", "the JSON body's channel cannot be read"
			}
		}
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
		return "", "the JSON body cannot be read"
	}
	if _, err := decoder.Token(); err != io.EOF {
		return "", "something follows the JSON body's object"
	}
	if !seen["channel"] {
		return "", "the JSON body names no channel"
	}
	return channel, ""
}

// formPostChannel is the channel of a form post as rule 5 reads it, or why the body is not one.
func formPostChannel(body []byte, keys map[string]slackKind) (string, string) {
	form, err := url.ParseQuery(string(body))
	if err != nil {
		return "", "the form body cannot be read"
	}
	for key, values := range form {
		_, known := keys[key]
		switch {
		case !known:
			return "", "the form body carries a key other than " + keyList(keys)
		case len(values) != 1:
			return "", "the form body carries a key more than once"
		}
	}
	channel, named := form["channel"]
	if !named {
		return "", "the form body names no channel"
	}
	return channel[0], ""
}

// keyList is keys' names, sorted, for a refusal.
func keyList(keys map[string]slackKind) string {
	return strings.Join(slices.Sorted(maps.Keys(keys)), ", ")
}

// slackBodyType is the media type of r's one Content-Type as rule 2 of readSlackPost reads it, or
// why it is not one.
func slackBodyType(r *http.Request) (string, string) {
	types := r.Header.Values("Content-Type")
	if len(types) != 1 {
		return "", "the request carries no Content-Type, or more than one"
	}
	mediaType, params, err := mime.ParseMediaType(types[0])
	if err != nil {
		return "", "the Content-Type cannot be read"
	}
	for name, value := range params {
		if name != "charset" || !strings.EqualFold(value, "utf-8") {
			return "", "the Content-Type carries a parameter other than charset=utf-8"
		}
	}
	if mediaType != "application/json" && mediaType != "application/x-www-form-urlencoded" {
		return "", "the Content-Type is neither application/json nor application/x-www-form-urlencoded"
	}
	return mediaType, ""
}

// readSlackBody is r's body as rule 3 of readSlackPost reads it, once and at most
// maxSlackPostBody, or why it cannot be read so.
func readSlackBody(r *http.Request) ([]byte, string) {
	if len(r.Header.Values("Content-Encoding")) != 0 {
		return nil, "the body carries a Content-Encoding"
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxSlackPostBody+1))
	switch {
	case err != nil:
		return nil, "the body could not be read"
	case len(body) > maxSlackPostBody:
		return nil, "the body is larger than 1 MiB"
	}
	return body, ""
}

// slackChannelsOnly reads r, a request to host that spends the Legion Slack bot token
// (requests.AirlockSecret.ChannelsOnly), whoever's grant it is, and answers why it may not go, or
// "" when it may. Slack takes a call's method from its arguments as well as from its path, and
// reads argument names it does not know as ones it knows, so no reading of what Slack might
// accept could hold the token to channels; it carries a short list of exact calls instead, and
// refuses every other:
//
//  1. a GET on slackFileHost, a file's download, goes as it came;
//  2. on slackAPIHost, a GET or a POST of /api/ and one of slackReads, exactly as sent, whose
//     arguments, in the query and in a JSON or form body, are each one its method documents;
//  3. on slackAPIHost, a post (readSlackPost with channelsOnlyPostKeys) whose channel is a
//     channel's id (notAChannel). post is that channel, and "" for every other call. The caller
//     checks its conversation (slackChannelLookup) where the post carries the grant's
//     placeholder.
//
// Where the body was read, read is true and body is the bytes read, which the caller serves
// upstream in place of r's own, so the call Slack receives is the call this read.
func slackChannelsOnly(r *http.Request, host string) (body []byte, read bool, post, why string) {
	switch {
	case strings.EqualFold(host, slackFileHost):
		if r.Method != http.MethodGet {
			return nil, false, "", "the method is not GET, and " + slackAllowed
		}
		return nil, false, "", ""
	case !strings.EqualFold(host, slackAPIHost):
		return nil, false, "", "the host is neither " + slackAPIHost + " nor " + slackFileHost + ", and " + slackAllowed
	case r.URL.Path == slackPostPath:
		body, channel, why := readSlackPost(r, channelsOnlyPostKeys)
		if why == "" {
			why = notAChannel(channel)
		}
		if why != "" {
			return nil, false, "", why
		}
		return body, true, channel, ""
	}
	method, api := strings.CutPrefix(r.URL.Path, "/api/")
	names, listed := slackReads[method]
	switch {
	case !api || !listed || r.URL.RawPath != "":
		return nil, false, "", "the call is none " + slackAllowed
	case r.Method != http.MethodGet && r.Method != http.MethodPost:
		return nil, false, "", "the method is neither GET nor POST, and " + slackAllowed
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, false, "", "the query cannot be read"
	}
	undocumented := func(name string) string {
		if slices.Contains(names, name) {
			return ""
		}
		return strconv.Quote(answer.Clip(name)) + " is no argument " + method + " documents, and " + slackAllowed
	}
	for name := range query {
		if why := undocumented(name); why != "" {
			return nil, false, "", why
		}
	}
	body, why = readSlackBody(r)
	if why == "" {
		why = argumentsRefused(r, body, undocumented)
	}
	if why != "" {
		return nil, false, "", why
	}
	return body, true, "", ""
}

// argumentsRefused is why the arguments body names may not go, "" when they may or body is empty.
// Each name is held to undocumented as it is read, so the names a body is compared with stay the
// few its method documents, however many it carries.
func argumentsRefused(r *http.Request, body []byte, undocumented func(name string) string) string {
	if len(body) == 0 {
		return ""
	}
	mediaType, why := slackBodyType(r)
	if why != "" {
		return why
	}
	if mediaType == "application/x-www-form-urlencoded" {
		form, err := url.ParseQuery(string(body))
		if err != nil {
			return "the form body cannot be read"
		}
		for name := range form {
			if why := undocumented(name); why != "" {
				return why
			}
		}
		return ""
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return "the JSON body is not one object"
	}
	var names []string
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return "the JSON body cannot be read"
		}
		name, _ := token.(string)
		if why := undocumented(name); why != "" {
			return why
		}
		if slices.Contains(names, name) {
			return "the JSON body carries a key twice"
		}
		names = append(names, name)
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return "the JSON body cannot be read"
		}
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
		return "the JSON body cannot be read"
	}
	if _, err := decoder.Token(); err != io.EOF {
		return "something follows the JSON body's object"
	}
	return ""
}

// notAChannel is why id, the channel of a post, is not a Slack channel's id, or "" when it is
// one: C, a public or a private channel's. G is refused too: Slack gives that prefix to a group
// direct message as well as to a private channel made before 2021.
func notAChannel(id string) string {
	if slackID.MatchString(id) {
		switch id[0] {
		case 'C':
			return ""
		case 'G':
			return "the channel's id starts with G, which Slack gives a group direct message"
		case 'D':
			return "the channel is a direct message's id, which starts with D"
		case 'U', 'W':
			return "the channel is a person's id, which starts with U or W, and Slack posts to a person as a direct message"
		}
	}
	return "the channel is not a channel's id, which starts with C"
}

// slackChannelCache is the pod's answers to slackChannelLookup that named a conversation a
// channel, each by the channel's id and a digest of the token that read it, so the cache holds no
// token and an answer serves only the token Slack gave it to, with when. A run of posts to one
// channel asks Slack once in slackLookupLife. It holds no other answer: a lookup that refused a
// post is asked again at the next. Its zero value is ready, so Server holds one with no setup.
type slackChannelCache struct {
	mu   sync.Mutex
	read map[slackChannelKey]time.Time
}

// slackChannelKey is one channel as a token read it.
type slackChannelKey struct {
	token   [sha256.Size]byte
	channel string
}

// known reports whether token read channel as a channel within slackLookupLife of now.
func (c *slackChannelCache) known(token, channel string, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	read, held := c.read[slackChannelKey{sha256.Sum256([]byte(token)), channel}]
	return held && now.Before(read.Add(slackLookupLife))
}

// keep holds that token read channel as a channel at now, and drops every answer past its life.
func (c *slackChannelCache) keep(token, channel string, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.read == nil {
		c.read = map[slackChannelKey]time.Time{}
	}
	maps.DeleteFunc(c.read, func(_ slackChannelKey, read time.Time) bool { return !now.Before(read.Add(slackLookupLife)) })
	c.read[slackChannelKey{sha256.Sum256([]byte(token)), channel}] = now
}

// slackChannelLookup asks Slack's conversations.info at host, under token, the grant's own real
// token, and through the proxy's own transport, as the GitHub owner lookup asks GitHub
// (askRepositoryOwner), whether channel, the channel of a post slackChannelsOnly passed, is a
// channel, and answers why the post may not go, or "" when it may. Slack says only is_im and
// is_mpim, and not an id's prefix, tell a direct message or a group direct message from a
// channel, and a group direct message may have a C id, so every post that carries the grant's
// placeholder goes only where Slack's answer says neither; an answer it cannot read refuses the post
// too. An answer that named a channel is kept (slackChannelCache). The lookup is bounded by
// slackLookupTimeout, and nothing it answers holds the token.
func (s *Server) slackChannelLookup(ctx context.Context, host, token, channel string, decided requests.AirlockPolicy) error {
	if s.slackChannels.known(token, channel, s.clock.Now()) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, slackLookupTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+host+"/api/conversations.info?channel="+url.QueryEscape(channel), nil)
	if err != nil {
		return errors.New("the proxy could not ask Slack's conversations.info whether the channel is a channel")
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request, last := s.beforeSend(nil, request, decided)
	answer, err := s.upstream.RoundTrip(request)
	if err != nil {
		if refused := unsent(last); refused != nil {
			return refused
		}
		return errors.New("Slack's conversations.info did not say whether the channel is a channel: " + upstreamReason(err))
	}
	defer answer.Body.Close()
	var read struct {
		OK      bool   `json:"ok"`
		Error   string `json:"error"`
		Channel *struct {
			IsIM   *bool `json:"is_im"`
			IsMPIM *bool `json:"is_mpim"`
		} `json:"channel"`
	}
	decoded := json.NewDecoder(io.LimitReader(answer.Body, maxSlackLookupAnswer)).Decode(&read) == nil
	_, _ = io.Copy(io.Discard, io.LimitReader(answer.Body, maxSlackLookupAnswer))
	switch {
	case answer.StatusCode != http.StatusOK || !decoded:
		return errors.New("Slack's conversations.info answered HTTP " + strconv.Itoa(answer.StatusCode) + " with no answer the proxy reads, so whether the channel is a channel is unknown")
	case !read.OK && slackErrorCode.MatchString(read.Error):
		return errors.New("Slack's conversations.info refused to say whether the channel is a channel: " + read.Error)
	case !read.OK || read.Channel == nil || read.Channel.IsIM == nil || read.Channel.IsMPIM == nil:
		return errors.New("Slack's conversations.info did not say whether the channel is a direct message")
	case *read.Channel.IsMPIM:
		return errors.New("Slack's conversations.info says the channel is a group direct message")
	case *read.Channel.IsIM:
		return errors.New("Slack's conversations.info says the channel is a direct message")
	}
	s.slackChannels.keep(token, channel, s.clock.Now())
	return nil
}
