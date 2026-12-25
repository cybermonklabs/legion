package proxy

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

const (
	// channelNotAllowed is that refusal's words; the rule the request broke follows them.
	channelNotAllowed = "a private project's grant of this secret posts only with POST /api/chat.postMessage, carrying channel, thread_ts and text, to a Slack channel its project's owner named"
	// slackPostPath is the one path a Limited name may be spent on.
	slackPostPath = "/api/chat.postMessage"
	// maxSlackPostBody is the largest body such a post may carry, 1 MiB: a message is a few
	// kilobytes, and the check holds the whole body in memory to read it before it goes on.
	maxSlackPostBody = 1 << 20
	// channelsOnly is the words of the refusal of a direct message spent with the Legion Slack bot
	// token (slackChannelsOnly); the rule the request broke follows them.
	channelsOnly = "Legion posts only in Slack channels, by the operator's decision that Legion never sends a person a direct message"
	// slackOpenMethod is conversations.open in lower case: it opens a direct message or a group
	// direct message with the people it names, and opens nothing else.
	slackOpenMethod = "conversations.open"
)

// slackPostingMethods are the Slack Web API methods that post a message to the conversation their
// channel argument names, in lower case.
var slackPostingMethods = []string{"chat.postmessage", "chat.postephemeral", "chat.schedulemessage", "chat.memessage"}

// slackID is the shape of a Slack id: a capital letter that says what it names, then capital
// letters and digits.
var slackID = regexp.MustCompile(`^[A-Z][A-Z0-9]+$`)

// slackPostKeys are the keys such a post may carry, the three slack_post sends
// (packages/envoy-client/src/slack-post.ts). Every other key is refused, metadata first among
// them: Slack's reference says posted metadata "is accessible to any app or user who is a member
// of that workspace", so a post to an allowed channel could otherwise put a private project's
// content where every member reads it. blocks, attachments, reply_broadcast and every unknown
// key go the same way.
var slackPostKeys = map[string]bool{"channel": true, "thread_ts": true, "text": true}

// slackPostAllowed reads r as a post of a Limited name and answers its body when r is one, or why
// it is not. It passes only a request every rule below holds for, and the rules give the body one
// reading, the one a strict receiver makes:
//
//  1. the method is POST, the path is exactly /api/chat.postMessage as sent (no escape in it),
//     and there is no query, since serveBound forwards r.URL's path and query as they came;
//  2. there is exactly one Content-Type, which mime.ParseMediaType reads as application/json or
//     application/x-www-form-urlencoded with at most a charset parameter, utf-8 in any case;
//  3. there is no Content-Encoding, and the body, read once, is at most maxSlackPostBody;
//  4. a JSON body is walked token by token, never decoded into a struct, whose case-insensitive
//     key match would read {"channel":"C_OTHER","CHANNEL":"C_ALLOWED"} as the allowed channel
//     while Slack posts to the other: one object, whose keys, byte for byte, are among
//     slackPostKeys, none twice, channel among them, every value a string, and nothing after it
//     but white space;
//  5. a form body is url.ParseQuery's, keys compared once percent-decoded (chann%65l is channel),
//     each among slackPostKeys with exactly one value, channel among them;
//  6. channel is one of channels byte for byte, so a channel's name, which only Slack resolves,
//     is refused.
//
// The body answered is the bytes read, which the caller serves upstream in place of r's own, so
// the post Slack receives is the post this read.
func slackPostAllowed(r *http.Request, channels []string) (body []byte, why string) {
	switch {
	case r.Method != http.MethodPost:
		return nil, "the method is not POST"
	case r.URL.Path != slackPostPath || r.URL.RawPath != "":
		return nil, "the path is not " + slackPostPath
	case r.URL.RawQuery != "" || r.URL.ForceQuery:
		return nil, "the request carries a query"
	}
	mediaType, why := slackBodyType(r)
	if why != "" {
		return nil, why
	}
	body, why = readSlackBody(r)
	if why != "" {
		return nil, why
	}
	var channel string
	if mediaType == "application/json" {
		channel, why = jsonPostChannel(body)
	} else {
		channel, why = formPostChannel(body)
	}
	switch {
	case why != "":
		return nil, why
	case !slices.Contains(channels, channel):
		return nil, "the channel is not one its project's owner named"
	}
	return body, ""
}

// jsonPostChannel is the channel of a JSON post as rule 4 reads it, or why the body is not one.
func jsonPostChannel(body []byte) (string, string) {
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
		switch {
		case !slackPostKeys[key]:
			return "", "the JSON body carries a key other than channel, thread_ts and text"
		case seen[key]:
			return "", "the JSON body carries a key twice"
		}
		seen[key] = true
		token, err = decoder.Token()
		value, isString := token.(string)
		if err != nil || !isString {
			return "", "a value of the JSON body is not a string"
		}
		if key == "channel" {
			channel = value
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
func formPostChannel(body []byte) (string, string) {
	form, err := url.ParseQuery(string(body))
	if err != nil {
		return "", "the form body cannot be read"
	}
	for key, values := range form {
		switch {
		case !slackPostKeys[key]:
			return "", "the form body carries a key other than channel, thread_ts and text"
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

// slackBodyType is the media type of r's one Content-Type as rule 2 of slackPostAllowed reads it,
// or why it is not one.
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

// readSlackBody is r's body as rule 3 of slackPostAllowed reads it, once and at most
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

// slackChannelsOnly reads r as a request that spends the Legion Slack bot token
// (requests.AirlockSecret.ChannelsOnly), whoever's grant it is, and answers why it may not go, or
// "" when it may. Legion posts only in Slack channels, so it refuses the two ways the token could
// send a person a direct message, and nothing else:
//
//  1. conversations.open, which opens a direct message with the people it names;
//  2. a post (slackPostingMethods) that names no channel, or a channel that is not a channel's id
//     (notAChannel). Slack reads a post's arguments from its query and from its body, so each
//     channel argument of both is read: each key that reads as channel without case, once
//     percent-decoded, in the query or a form body, or among the keys of a JSON body's one object,
//     walked token by token with nothing after it. The body is read once, at most
//     maxSlackPostBody and with no Content-Encoding (readSlackBody), and a body that is not empty
//     is read only as JSON or a form (slackBodyType): any other is one whose channel cannot be
//     read.
//
// The method is read from r's path as decoded, without case and wherever it is in the path, so
// that no spelling Slack might route to one of them goes unread. Every other request, a read, a
// file or a thread's replies among them, goes as it came, its body unread. Where a post's body was
// read, read is true and body is the bytes read, which the caller serves upstream in place of r's
// own, so the post Slack receives is the post this read.
func slackChannelsOnly(r *http.Request) (body []byte, read bool, why string) {
	path := strings.ToLower(r.URL.Path)
	if strings.Contains(path, slackOpenMethod) {
		return nil, false, "conversations.open opens a direct message"
	}
	if !slices.ContainsFunc(slackPostingMethods, func(method string) bool { return strings.Contains(path, method) }) {
		return nil, false, ""
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, false, "the query cannot be read"
	}
	body, why = readSlackBody(r)
	if why != "" {
		return nil, false, why
	}
	channels, why := bodyChannels(r, body)
	if why != "" {
		return nil, false, why
	}
	channels = append(channels, channelArguments(query)...)
	if len(channels) == 0 {
		return nil, false, "the post names no channel"
	}
	for _, channel := range channels {
		if reason := notAChannel(channel); reason != "" {
			return nil, false, reason
		}
	}
	return body, true, ""
}

// bodyChannels is each channel argument of body, the body of r, as slackChannelsOnly reads it,
// or why it cannot be read. An empty body has none.
func bodyChannels(r *http.Request, body []byte) ([]string, string) {
	if len(body) == 0 {
		return nil, ""
	}
	mediaType, why := slackBodyType(r)
	if why != "" {
		return nil, why
	}
	if mediaType == "application/json" {
		return jsonChannels(body)
	}
	form, err := url.ParseQuery(string(body))
	if err != nil {
		return nil, "the form body cannot be read"
	}
	return channelArguments(form), ""
}

// jsonChannels is the value of each key of a JSON body's one object that reads as channel without
// case, or why the body is not such an object or such a value is not a string.
func jsonChannels(body []byte) ([]string, string) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil, "the JSON body is not one object"
	}
	var channels []string
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, "the JSON body cannot be read"
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, "the JSON body cannot be read"
		}
		if key, _ := token.(string); !strings.EqualFold(key, "channel") {
			continue
		}
		var channel string
		if err := json.Unmarshal(value, &channel); err != nil {
			return nil, "a channel of the JSON body is not a string"
		}
		channels = append(channels, channel)
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
		return nil, "the JSON body cannot be read"
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, "something follows the JSON body's object"
	}
	return channels, ""
}

// channelArguments is each value of each key of values that reads as channel without case.
func channelArguments(values url.Values) []string {
	var channels []string
	for key, named := range values {
		if strings.EqualFold(key, "channel") {
			channels = append(channels, named...)
		}
	}
	return channels
}

// notAChannel is why channel, a channel argument of a post, is not a Slack channel's id, or ""
// when it is one: C, a public or a private channel's, or G, a private channel's older form.
func notAChannel(channel string) string {
	if slackID.MatchString(channel) {
		switch channel[0] {
		case 'C', 'G':
			return ""
		case 'D':
			return "the channel is a direct message's id, which starts with D"
		case 'U', 'W':
			return "the channel is a person's id, which starts with U or W, and Slack posts to a person as a direct message"
		}
	}
	return "the channel is not a channel's id, which starts with C or G"
}
