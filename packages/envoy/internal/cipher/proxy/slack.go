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
	// slackOpenMethod is conversations.open, which opens a direct message or a group direct message
	// with the people it names, and opens nothing else.
	slackOpenMethod = "conversations.open"
)

// slackReads are the Slack Web API methods a grant of the Legion Slack bot token calls with no
// reading of their arguments: reads, which send nobody anything, a direct message's thread among
// them. Every other method, one Slack adds later among them, is held to slackChannelsOnly's rule.
var slackReads = []string{"auth.test", "conversations.history", "conversations.info", "conversations.replies", "files.info", "users.info"}

// slackDestinations are the names, in lower case, of the arguments by which a Slack Web API method
// names the conversations it acts in; channels holds several, separated by commas.
var slackDestinations = []string{"channel", "channels", "channel_id"}

// slackMethodRoute is a Slack Web API route as the proxy reads one: /api/ and a method's name,
// words of letters and digits joined by dots.
var slackMethodRoute = regexp.MustCompile(`^/api/([A-Za-z0-9]+(?:\.[A-Za-z0-9]+)+)$`)

// slackArgumentName is a name an argument of a Slack Web API call may have under
// slackChannelsOnly. Slack reads other names as names it knows: it took "channel%00ignored" and
// " channel" for channel.
var slackArgumentName = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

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
// "" when it may. Legion posts only in Slack channels, so it decides by where a call acts, not by
// a list of the methods that post, which a method Slack adds later would escape:
//
//  1. a path a server may read as another path (ambiguousPath) is refused;
//  2. a path outside /api/, a file's download among them, goes as it came, and so does a read
//     (slackReads); a path under /api/ that is not exactly /api/ and one method's name
//     (slackMethodRoute) is refused;
//  3. conversations.open, which opens a direct message with the people it names, is refused;
//  4. every other method is held to its arguments, which Slack reads from the query and from the
//     body: each name must be one of slackArgumentName's, each destination it names
//     (slackDestinations) must be a channel (notAChannel), a destination named twice must carry one
//     value, and a method of the chat namespace, which posts, must name one. The body is read once,
//     at most maxSlackPostBody and with no Content-Encoding (readSlackBody), and a body that is not
//     empty is read only as JSON, one object walked token by token with nothing after it, or as a
//     form (slackBodyType): any other is one whose destinations cannot be read.
//
// Where the body was read, read is true and body is the bytes read, which the caller serves
// upstream in place of r's own, so the call Slack receives is the call this read.
func slackChannelsOnly(r *http.Request) (body []byte, read bool, why string) {
	if ambiguousPath(r.URL) {
		return nil, false, "the path holds an escape it does not need, a %, a \\, an empty segment or a dot segment with a ; parameter, which a server may read as another path"
	}
	first, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if before, _, _ := strings.Cut(first, ";"); !strings.EqualFold(before, "api") {
		return nil, false, ""
	}
	route := slackMethodRoute.FindStringSubmatch(r.URL.Path)
	if route == nil {
		return nil, false, "the path is not /api/ and one Slack method's name"
	}
	method := route[1]
	switch {
	case strings.EqualFold(method, slackOpenMethod):
		return nil, false, "conversations.open opens a direct message"
	case slices.Contains(slackReads, method):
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
	arguments, why := bodyArguments(r, body)
	if why != "" {
		return nil, false, why
	}
	for name, values := range query {
		for _, value := range values {
			arguments = append(arguments, slackArgument{name: name, value: value})
		}
	}
	destinations := map[string]string{}
	for _, argument := range arguments {
		if !slackArgumentName.MatchString(argument.name) {
			return nil, false, "an argument's name holds a character other than a letter, a digit, _, . or -, which Slack may read as another name"
		}
		name := strings.ToLower(argument.name)
		if !slices.Contains(slackDestinations, name) {
			continue
		}
		if earlier, named := destinations[name]; named && earlier != argument.value {
			return nil, false, "the call names its " + name + " twice, with two values"
		}
		destinations[name] = argument.value
		for _, id := range strings.Split(argument.value, ",") {
			if reason := notAChannel(id); reason != "" {
				return nil, false, reason
			}
		}
	}
	if len(destinations) == 0 && strings.HasPrefix(strings.ToLower(method), "chat.") {
		return nil, false, "the call names no channel, and a method of the chat namespace posts to the one it names"
	}
	return body, true, ""
}

// ambiguousPath reports whether u's path could be read as another path: one spelled with an escape
// its decoding does not need, or holding a "%", which a second decoding reads, a "\", which a
// reader may take for "/", an empty segment, which a reader may merge, or a dot segment with a ";"
// parameter, which a reader may resolve. The rules refuse a plain dot segment on every host
// (proxyrules.Admit).
func ambiguousPath(u *url.URL) bool {
	if u.RawPath != "" || strings.ContainsAny(u.Path, `%\`) || strings.Contains(u.Path, "//") {
		return true
	}
	for _, segment := range strings.Split(u.Path, "/") {
		if before, _, _ := strings.Cut(segment, ";"); before == "." || before == ".." {
			return true
		}
	}
	return false
}

// slackArgument is one argument of a Slack Web API call: its name as sent, and its value, read for
// a destination alone.
type slackArgument struct {
	name, value string
}

// bodyArguments is each argument of body, the body of r, as slackChannelsOnly reads it, or why it
// cannot be read. An empty body has none.
func bodyArguments(r *http.Request, body []byte) ([]slackArgument, string) {
	if len(body) == 0 {
		return nil, ""
	}
	mediaType, why := slackBodyType(r)
	if why != "" {
		return nil, why
	}
	if mediaType == "application/json" {
		return jsonArguments(body)
	}
	form, err := url.ParseQuery(string(body))
	if err != nil {
		return nil, "the form body cannot be read"
	}
	var arguments []slackArgument
	for name, values := range form {
		for _, value := range values {
			arguments = append(arguments, slackArgument{name: name, value: value})
		}
	}
	return arguments, ""
}

// jsonArguments is each key of a JSON body's one object, with its value where the key names a
// destination, or why the body is not such an object or a destination's value is not a string.
func jsonArguments(body []byte) ([]slackArgument, string) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil, "the JSON body is not one object"
	}
	var arguments []slackArgument
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, "the JSON body cannot be read"
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, "the JSON body cannot be read"
		}
		key, _ := token.(string)
		argument := slackArgument{name: key}
		if slices.Contains(slackDestinations, strings.ToLower(key)) {
			if err := json.Unmarshal(value, &argument.value); err != nil {
				return nil, "a destination of the JSON body is not a string"
			}
		}
		arguments = append(arguments, argument)
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
		return nil, "the JSON body cannot be read"
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, "something follows the JSON body's object"
	}
	return arguments, ""
}

// notAChannel is why id, a destination of a call, is not a Slack channel's id, or "" when it is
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
