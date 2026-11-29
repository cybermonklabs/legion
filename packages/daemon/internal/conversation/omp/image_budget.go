package omp

import (
	"bytes"
	"encoding/json"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/conversation"
)

// ImageDropEntryType is the customType of the custom session entry in which the pinned Oh My Pi
// keeps a conversation's image-count drops (provider-image-budget.ts:410, IMAGE_DROP_ENTRY_TYPE).
const ImageDropEntryType = "provider-image-drop"

// providerImageOmission is the text the pin's count clamp leaves in a message whose every block
// it dropped (provider-image-budget.ts:30–33, IMAGE_OMISSION).
const providerImageOmission = "[image omitted: provider image limit]"

// RecordedImageDrop is a conversation's count-clamp drops as the pin records them
// (provider-image-budget.ts:413–420): the turn that names the conversation, the image budget the
// images were dropped for, and the keys of the dropped images. The data of an ImageDropEntryType
// entry is this object with "version": 1 (appendImageDrop, :454–461).
type RecordedImageDrop struct {
	Turn    string   `json:"turn"`
	Budget  int      `json:"budget"`
	Dropped []string `json:"dropped"`
}

// providerImageBudget is the pin's providerImageBudget (snapcompact.ts:577–581) for the two
// targets: a configured imageCountBudget wins (request-size.ts:45–50), else the catalog's
// image-count-budget, 200 for openai (providers/openai.kdl:6) and 90 for anthropic, which
// official-image-count-budget replaces when the request reaches the official endpoint
// (anthropic-state.ts:37–55): 600, or 100 for a Claude revision below 4.6 or a collapsed one
// from 10 to 45 (providers/anthropic.kdl:109–123).
func providerImageBudget(provider, model string, opts Options) int {
	switch {
	case opts.ImageCountBudget > 0:
		return opts.ImageCountBudget
	case provider == "openai":
		return 200
	case opts.NonOfficialAnthropicEndpoint:
		return 90
	}
	if major, minor, ok := anthropicRevision(model); ok && (major < 4 || major == 4 && minor < 6 || major >= 10 && major < 46) {
		return 100
	}
	return 600
}

// anthropicRevision is the major and minor revision the catalog's taxonomy gives an anthropic
// model (taxonomy.ts:137–154 extractRevision with taxonomy/anthropic.kdl's prefix "claude-"
// anywhere, revision.ts:48–72 parseRevisionPrefix); ok is false when it gives none.
func anthropicRevision(model string) (major, minor int, ok bool) {
	bare := strings.ToLower(strings.TrimFunc(model, isJSSpace))
	bare = bare[strings.LastIndexByte(bare, '/')+1:]
	at := strings.Index(bare, "claude-")
	if at < 0 {
		return 0, 0, false
	}
	tail := bare[at+len("claude-"):]
	digit := strings.IndexAny(tail, "0123456789")
	if digit < 0 {
		return 0, 0, false
	}
	tail = tail[digit:]
	component := func(s string) (value, end int, ok bool) {
		for end < len(s) && s[end] >= '0' && s[end] <= '9' {
			value = value*10 + int(s[end]-'0')
			if value > 255 {
				return 0, 0, false
			}
			end++
		}
		if end == 0 || end < len(s) && (s[end] >= 'a' && s[end] <= 'z' || s[end] >= 'A' && s[end] <= 'Z') {
			return 0, 0, false
		}
		return value, end, true
	}
	major, end, ok := component(tail)
	if !ok {
		return 0, 0, false
	}
	if end+1 < len(tail) && (tail[end] == '.' || tail[end] == '-') && tail[end+1] >= '0' && tail[end+1] <= '9' {
		minor, _, _ = component(tail[end+1:])
	}
	return major, minor, true
}

// imageCountClamp is the target the pin's count clamp runs for.
type imageCountClamp struct {
	provider, model string
	budget          int
	// metadataWire is sendsComputerScreenshotMetadata (provider-image-budget.ts:96–107): the
	// Responses wire sends a computer result's metadata screenshot in place of its content.
	metadataWire bool
}

// clampImageCount is ProviderImageClamp.clampImageCount (provider-image-budget.ts:688–733), which
// sdk.ts:5237 runs before dropUnreadableContextImages (:5242), as the first request of a resumed
// process runs it: the clamp remembers no drop yet, the session's ImageDropEntryType entries are
// its record (sessionImageDropRecord), and the caller's prompt sends no image. The record the pin
// would write goes to opts.RecordImageDrop. It refuses a session where the clamp names an image
// with no data or asks a fallback boundary with no from model: there the pin's clamp throws.
func clampImageCount(messages []llmMessage, entries []*entry, provider, api, model string, opts Options) ([]llmMessage, error) {
	if opts.TextOnly {
		return messages, nil
	}
	c := imageCountClamp{provider: provider, model: model, budget: providerImageBudget(provider, model, opts),
		metadataWire: api == conversation.OpenAIResponses}
	recorded := recordedImageDrops(entries)
	// Looked up before the images are counted: once a prune brought them under the budget, the drops still go.
	turn, recordedKeys, found := c.conversationOf(messages, recorded)
	if !found {
		// countImages (:57–61) reads each computer result's screenshot.image_url on Responses
		// (sentScreenshotBytes, :114–119), which throws on one that is neither a string nor null
		// ("… is not a function", measured on the pinned binary).
		if err := c.unreadableScreenshotURL(messages); err != nil {
			return nil, err
		}
		if c.countImages(messages) <= c.budget {
			return messages, nil
		}
	}
	// imageHash (:307–314) hands each image's data to Bun.hash, which throws on a missing or null
	// one ("data must be a string, ArrayBuffer, ArrayBufferView or Blob", measured on the pinned
	// Bun 1.4.5). Only a Bash execution's or file mention's image gets here without data.
	if turn, ok := c.dataLessImageTurn(messages); ok {
		return nil, conversation.Unknown("%s holds an image block with no data, which the pinned Oh My Pi's image-count clamp cannot name before it sends a request", turn)
	}
	// imageHash also keys a WeakMap by each Responses computer result's screenshot, which throws
	// on a string, number or boolean ("WeakMap keys must be objects or non-registered symbols",
	// measured on the pinned binary).
	for _, m := range messages {
		if shot, ok := c.screenshot(m); ok && len(shot) > 0 && shot[0] != '{' && shot[0] != '[' {
			return nil, conversation.Unknown("tool result %s has a computer screenshot that is not an object, which the pinned Oh My Pi's image-count clamp cannot name before it sends a request", m.toolCallID)
		}
	}
	names := c.imageKeys(messages)
	var inherited []string
	if !found {
		var err error
		if inherited, err = c.unrecordedDrops(messages, recorded, names); err != nil {
			return nil, err
		}
	}
	known := inherited
	if found {
		// new Set(recorded.dropped): each key once, in its first place.
		known = make([]string, 0, len(recordedKeys))
		seen := make(map[string]bool, len(recordedKeys))
		for _, name := range recordedKeys {
			if !seen[name] {
				seen[name] = true
				known = append(known, name)
			}
		}
	}
	// #recordHolds (:677–681): the record names exactly the drops a conversation found there was read as.
	recordHolds := !found || len(recordedKeys) == len(known)
	dropped := make(map[string]bool, len(known))
	for _, name := range known {
		dropped[name] = true
	}
	sent := 0
	for _, name := range names {
		if !dropped[name] {
			sent++
		}
	}
	forced := sent > c.budget
	excess := 0
	if forced {
		// newestMessageImageCount (:76–82) reads the screenshot.image_url of each Responses
		// computer result from the newest message back to the newest with images.
		newest := len(messages) - 1
		for newest >= 0 && c.messageImageCount(messages[newest]) == 0 {
			newest--
		}
		if err := c.unreadableScreenshotURL(messages[max(newest, 0):]); err != nil {
			return nil, err
		}
		// A forced drop keeps half the budget, or as many of the newest message's images as the
		// budget carries if more.
		excess = sent - min(c.budget, max((c.budget+1)/2, c.newestMessageImageCount(messages)))
	}
	// known is this call's own slice, in the Set's insertion order.
	order := known
	var positions []int
	for position, name := range names {
		if !dropped[name] {
			if excess == 0 {
				continue
			}
			excess--
			dropped[name] = true
			order = append(order, name)
		}
		positions = append(positions, position)
	}
	clamped, err := c.dropImagesAt(messages, positions)
	if err != nil {
		return nil, err
	}
	if !found {
		turn, found = c.oldestImageTurn(messages)
	}
	if found && opts.RecordImageDrop != nil && (forced || inherited != nil || !recordHolds) {
		opts.RecordImageDrop(RecordedImageDrop{Turn: turn, Budget: c.budget, Dropped: order})
	}
	return clamped, nil
}

// recordedImageDrops is recordedImageDrops (provider-image-budget.ts:467–475): the dropped image
// keys of the newest valid ImageDropEntryType entry for each conversation and budget, by
// conversationKey, on every branch.
func recordedImageDrops(entries []*entry) map[string][]string {
	drops := map[string][]string{}
	for _, e := range entries {
		if e.Type != "custom" || e.CustomType != ImageDropEntryType {
			continue
		}
		if turn, budget, dropped, ok := parseImageDrop(e.Data); ok {
			drops[budget+":"+turn] = dropped
		}
	}
	return drops
}

// parseImageDrop is isRecordedImageDrop (provider-image-budget.ts:438–446), with the budget as
// conversationKey prints it.
func parseImageDrop(raw json.RawMessage) (turn, budget string, dropped []string, ok bool) {
	var data map[string]json.RawMessage
	if json.Unmarshal(raw, &data) != nil {
		return "", "", nil, false
	}
	version, isVersion := jsonNumber(data["version"])
	value, isBudget := jsonNumber(data["budget"])
	var items []json.RawMessage
	if !isVersion || version != 1 || !isBudget || !startsJSON(data["turn"], '"') || json.Unmarshal(data["turn"], &turn) != nil ||
		!startsJSON(data["dropped"], '[') || json.Unmarshal(data["dropped"], &items) != nil {
		return "", "", nil, false
	}
	dropped = make([]string, len(items))
	for i, item := range items {
		if !startsJSON(item, '"') || json.Unmarshal(item, &dropped[i]) != nil {
			return "", "", nil, false
		}
	}
	return turn, jsNumber(value), dropped, true
}

// jsonNumber is the value of a JSON number as JSON.parse reads it, a number out of range included.
func jsonNumber(raw json.RawMessage) (float64, bool) {
	if len(raw) == 0 || raw[0] != '-' && (raw[0] < '0' || raw[0] > '9') {
		return 0, false
	}
	value, err := strconv.ParseFloat(string(raw), 64)
	return value, err == nil || math.IsInf(value, 0)
}

// conversationKey is conversationKey (provider-image-budget.ts:383–385).
func conversationKey(turn string, budget int) string {
	return strconv.Itoa(budget) + ":" + turn
}

// conversationOf is #conversationOf (provider-image-budget.ts:633–643) for a clamp that remembers
// no drop: the oldest turn the messages carry, assistant turns aside, that names a recorded
// conversation for the budget, whether or not that turn still carries its images.
func (c imageCountClamp) conversationOf(messages []llmMessage, recorded map[string][]string) (turn string, dropped []string, ok bool) {
	if len(recorded) == 0 {
		return "", nil, false
	}
	for _, m := range messages {
		if m.role == "assistant" {
			continue
		}
		turn := turnOf(m)
		if dropped, ok := recorded[conversationKey(turn, c.budget)]; ok {
			return turn, dropped, true
		}
	}
	return "", nil, false
}

// unrecordedDrops is #unrecordedDrops (provider-image-budget.ts:660–674): in a session with no
// recorded drop, the oldest images past the budget that the history before the newest reply
// sent, when that reply answers the target model.
func (c imageCountClamp) unrecordedDrops(messages []llmMessage, recorded map[string][]string, names []string) ([]string, error) {
	if len(recorded) > 0 {
		return nil, nil
	}
	reply := len(messages) - 1
	for reply >= 0 && messages[reply].role != "assistant" {
		reply--
	}
	if reply < 0 {
		return nil, nil
	}
	if answered, err := c.answers(messages[reply]); !answered || err != nil {
		return nil, err
	}
	sent := 0
	for _, m := range messages[:reply] {
		sent += c.messageImageCount(m)
	}
	if sent <= c.budget {
		return nil, nil
	}
	return slices.Clone(names[:sent-c.budget]), nil
}

// answers is answersRequestTo (cache-warmer.ts:195–210) for the two targets, whose wire model is
// the model itself: the reply's provider, and its first fallback boundary's from model or else
// its own model, are the target's. requestedModelId reads fallback.from.model, which throws when
// that boundary has no from (the pinned binary stops with "undefined is not an object (evaluating
// 't.from.model')" and sends nothing); the reader refuses that session.
func (c imageCountClamp) answers(reply llmMessage) (bool, error) {
	if reply.provider != c.provider {
		return false, nil
	}
	requested := reply.model
	if i := slices.IndexFunc(reply.blocks, func(b block) bool { return b.Type == "fallback" }); i >= 0 {
		from := reply.blocks[i].From
		if len(from) == 0 || string(from) == "null" {
			return false, conversation.Unknown("the newest reply's fallback boundary names no from model, so the pinned Oh My Pi's image-count clamp throws and sends no request")
		}
		var fields map[string]json.RawMessage
		requested = ""
		if json.Unmarshal(from, &fields) == nil && startsJSON(fields["model"], '"') {
			_ = json.Unmarshal(fields["model"], &requested)
		}
	}
	return requested == c.model, nil
}

// screenshot is the metadata screenshot of a computer result on the Responses wire, which the
// clamp counts as the result's one image (sentScreenshotBytes, provider-image-budget.ts:114–119).
func (c imageCountClamp) screenshot(m llmMessage) (json.RawMessage, bool) {
	if !c.metadataWire || m.role != "toolResult" || len(m.providerMetadata) == 0 {
		return nil, false
	}
	var metadata map[string]json.RawMessage
	var kind string
	if json.Unmarshal(m.providerMetadata, &metadata) != nil || !startsJSON(metadata["type"], '"') ||
		json.Unmarshal(metadata["type"], &kind) != nil || kind != "computer" {
		return nil, false
	}
	return metadata["screenshot"], true
}

// messageImageCount is messageImageCount (provider-image-budget.ts:64–73).
func (c imageCountClamp) messageImageCount(m llmMessage) int {
	if m.role == "assistant" {
		return 0
	}
	if _, ok := c.screenshot(m); ok {
		return 1
	}
	count := 0
	for _, b := range m.blocks {
		if b.Type == "image" {
			count++
		}
	}
	return count
}

// countImages is countImages (provider-image-budget.ts:57–61).
func (c imageCountClamp) countImages(messages []llmMessage) int {
	count := 0
	for _, m := range messages {
		count += c.messageImageCount(m)
	}
	return count
}

// newestMessageImageCount is newestMessageImageCount (provider-image-budget.ts:76–82).
func (c imageCountClamp) newestMessageImageCount(messages []llmMessage) int {
	for _, m := range slices.Backward(messages) {
		if count := c.messageImageCount(m); count > 0 {
			return count
		}
	}
	return 0
}

// oldestImageTurn is oldestImageTurn (provider-image-budget.ts:356–359).
func (c imageCountClamp) oldestImageTurn(messages []llmMessage) (string, bool) {
	for _, m := range messages {
		if c.messageImageCount(m) > 0 {
			return turnOf(m), true
		}
	}
	return "", false
}

// dataLessImageTurn is the turn of the first image imageKeys names whose data is missing or null.
func (c imageCountClamp) dataLessImageTurn(messages []llmMessage) (string, bool) {
	for _, m := range messages {
		if _, ok := c.screenshot(m); m.role == "assistant" || ok {
			continue
		}
		if slices.ContainsFunc(m.blocks, func(b block) bool { return b.Type == "image" && b.noData }) {
			return turnOf(m), true
		}
	}
	return "", false
}

// turnOf is turnOf (provider-image-budget.ts:321–325): the role Oh My Pi's convertToLlm gives the
// message, its timestamp as JavaScript's template literal prints it (undefined when absent, null
// for a JSON null, NaN for an entry time Date cannot read), and a tool result's call id.
func turnOf(m llmMessage) string {
	role := m.role
	if m.developer {
		role = "developer"
	}
	stamp := "undefined"
	switch {
	case m.timestamp != nil:
		stamp = jsNumber(*m.timestamp)
	case m.untimed != "":
		stamp = m.untimed
	}
	if m.role == "toolResult" {
		return role + ":" + stamp + ":" + m.toolCallID
	}
	return role + ":" + stamp
}

// imageKeys is imageKeys (provider-image-budget.ts:333–353): each counted image, in
// countImages' order, named by its turn and the Bun.hash of its bytes, or of a metadata
// screenshot's JSON (imageHash, :307–314); a turn's later copies of the same bytes are numbered.
func (c imageCountClamp) imageKeys(messages []llmMessage) []string {
	var names []string
	copies := map[string]int{}
	named := func(key string) {
		copy := copies[key]
		copies[key] = copy + 1
		if copy > 0 {
			key += "#" + strconv.Itoa(copy)
		}
		names = append(names, key)
	}
	for _, m := range messages {
		if m.role == "assistant" {
			continue
		}
		turn := turnOf(m)
		if shot, ok := c.screenshot(m); ok {
			named(turn + ":" + strconv.FormatUint(wyhash(stringifyJSON(shot)), 10))
			continue
		}
		for _, b := range m.blocks {
			if b.Type == "image" {
				named(turn + ":" + strconv.FormatUint(wyhash(b.Data), 10))
			}
		}
	}
	return names
}

// dropImagesAt is dropImagesAt (provider-image-budget.ts:262–271): the messages without the
// images at positions, ascending in countImages' order. A user or developer message that loses an
// image loses its provider payload; a message left with no block gets the omission text; a
// Responses computer result whose screenshot goes keeps only its text and loses its metadata
// (clampContent, clampUserMessage, clampDeveloperMessage, clampToolResultMessage, :172–241).
func (c imageCountClamp) dropImagesAt(messages []llmMessage, positions []int) ([]llmMessage, error) {
	if len(positions) == 0 {
		return messages, nil
	}
	out := slices.Clone(messages)
	passed, position := 0, 0
	// takesCountDrop (:163–170).
	take := func() bool {
		at := position
		position++
		if positions[passed] != at {
			return false
		}
		passed++
		return true
	}
	omission := func() []block { return []block{{Type: "text", Text: providerImageOmission}} }
	for i, m := range out {
		if m.role == "assistant" || passed == len(positions) {
			continue
		}
		// clampToolResultMessage reads a Responses computer screenshot's image_url while drops
		// remain (sentScreenshotBytes, :222).
		if err := c.unreadableScreenshotURL(out[i : i+1]); err != nil {
			return nil, err
		}
		if _, ok := c.screenshot(m); ok {
			if !take() {
				continue
			}
			var texts []block
			for _, b := range m.blocks {
				if b.Type == "text" {
					texts = append(texts, b)
				}
			}
			if len(texts) == 0 {
				texts = omission()
			}
			out[i].blocks, out[i].providerMetadata = texts, nil
			continue
		}
		var kept []block
		changed := false
		for j, b := range m.blocks {
			if b.Type == "image" && passed < len(positions) && take() {
				if !changed {
					kept, changed = slices.Clone(m.blocks[:j]), true
				}
				continue
			}
			if changed {
				kept = append(kept, b)
			}
		}
		if !changed {
			continue
		}
		if len(kept) == 0 {
			kept = omission()
		}
		out[i].blocks = kept
		if m.role != "toolResult" {
			out[i].payload = nil
		}
	}
	return out, nil
}

// unreadableScreenshotURL refuses the first Responses computer result among messages whose
// screenshot's image_url is neither a string nor null: sentScreenshotBytes (:114–119) calls
// imageUrl?.slice(0, 5).toLowerCase() on it, which throws.
func (c imageCountClamp) unreadableScreenshotURL(messages []llmMessage) error {
	for _, m := range messages {
		shot, ok := c.screenshot(m)
		var fields map[string]json.RawMessage
		if !ok || json.Unmarshal(shot, &fields) != nil {
			continue
		}
		if url := fields["image_url"]; url != nil && string(url) != "null" && !startsJSON(url, '"') {
			return conversation.Unknown("tool result %s has a computer screenshot whose image_url is not a string, which the pinned Oh My Pi's image-count clamp reads before it sends a request", m.toolCallID)
		}
	}
	return nil
}

// jsNumber is a JSON number as JavaScript's Number::toString prints it.
func jsNumber(value float64) string {
	abs := math.Abs(value)
	switch {
	case value == 0:
		return "0"
	case math.IsInf(value, 1):
		return "Infinity"
	case math.IsInf(value, -1):
		return "-Infinity"
	case abs >= 1e-6 && abs < 1e21:
		return strconv.FormatFloat(value, 'f', -1, 64)
	}
	mantissa, exponent, _ := strings.Cut(strconv.FormatFloat(value, 'e', -1, 64), "e")
	return mantissa + "e" + exponent[:1] + strings.TrimLeft(exponent[1:], "0")
}

// stringifyJSON is JSON.stringify(JSON.parse(raw)): object keys in JavaScript's property order
// (array indices ascending, then the rest as first written, a repeated key holding its last
// value), numbers as Number::toString prints them (one out of range as null), strings with
// JSON.stringify's escapes. A lone surrogate, which Go's decoder replaces with U+FFFD, differs.
func stringifyJSON(raw json.RawMessage) string {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	node, err := decodeJSONNode(decoder)
	if err != nil {
		return ""
	}
	var b strings.Builder
	node.write(&b)
	return b.String()
}

// jsonNode is a parsed JSON value: a scalar's JSON.stringify text, or an object's keys and
// values, or an array's values.
type jsonNode struct {
	scalar string
	keys   []string
	values []jsonNode
	object bool
}

func decodeJSONNode(decoder *json.Decoder) (jsonNode, error) {
	token, err := decoder.Token()
	if err != nil {
		return jsonNode{}, err
	}
	switch value := token.(type) {
	case json.Delim:
		node := jsonNode{object: value == '{'}
		at := map[string]int{}
		for decoder.More() {
			key := ""
			if node.object {
				token, err := decoder.Token()
				if err != nil {
					return jsonNode{}, err
				}
				key = token.(string)
			}
			child, err := decodeJSONNode(decoder)
			if err != nil {
				return jsonNode{}, err
			}
			if i, ok := at[key]; ok && node.object {
				node.values[i] = child
				continue
			}
			at[key] = len(node.values)
			node.keys = append(node.keys, key)
			node.values = append(node.values, child)
		}
		if _, err := decoder.Token(); err != nil {
			return jsonNode{}, err
		}
		if node.object {
			node.orderKeys()
		}
		if node.values == nil {
			node.values = []jsonNode{}
		}
		return node, nil
	case string:
		return jsonNode{scalar: jsQuote(value)}, nil
	case json.Number:
		number, isNumber := jsonNumber(json.RawMessage(value))
		if !isNumber || math.IsInf(number, 0) {
			return jsonNode{scalar: "null"}, nil
		}
		return jsonNode{scalar: jsNumber(number)}, nil
	case bool:
		return jsonNode{scalar: strconv.FormatBool(value)}, nil
	}
	return jsonNode{scalar: "null"}, nil
}

// orderKeys puts the object's array-index keys first, ascending, as a JavaScript object orders them.
func (n *jsonNode) orderKeys() {
	index := func(key string) (uint64, bool) {
		if key == "" || len(key) > 1 && key[0] == '0' {
			return 0, false
		}
		value, err := strconv.ParseUint(key, 10, 32)
		return value, err == nil && value < math.MaxUint32
	}
	order := make([]int, len(n.keys))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool {
		ia, aIndex := index(n.keys[order[a]])
		ib, bIndex := index(n.keys[order[b]])
		return aIndex && (!bIndex || ia < ib)
	})
	keys, values := make([]string, len(order)), make([]jsonNode, len(order))
	for i, from := range order {
		keys[i], values[i] = n.keys[from], n.values[from]
	}
	n.keys, n.values = keys, values
}

func (n jsonNode) write(b *strings.Builder) {
	if n.values == nil {
		b.WriteString(n.scalar)
		return
	}
	open, close := byte('['), byte(']')
	if n.object {
		open, close = '{', '}'
	}
	b.WriteByte(open)
	for i, value := range n.values {
		if i > 0 {
			b.WriteByte(',')
		}
		if n.object {
			b.WriteString(jsQuote(n.keys[i]))
			b.WriteByte(':')
		}
		value.write(b)
	}
	b.WriteByte(close)
}

// jsQuote is JSON.stringify of a string.
func jsQuote(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				const hex = "0123456789abcdef"
				b.WriteString(`\u00`)
				b.WriteByte(hex[r>>4])
				b.WriteByte(hex[r&0xf])
				continue
			}
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
