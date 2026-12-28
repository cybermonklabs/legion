//go:build e2e

package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/notify"
)

const (
	roleProfileModel        = "role-profile-model"
	roleProfileControlModel = "role-profile-control"
)

const roleProfileAnswer = "Role profile proof: the request is recorded."

type roleProfileRequest struct {
	seq        int
	at         time.Time
	path       string
	kind       string
	body       []byte
	req        roleProfileMessages
	claim      *roleProfileClaim
	control    string
	personaFor *roleProfileClaim
	main       bool
	toolUse    string
	file       string
}

type roleProfileMessages struct {
	Model    string            `json:"model"`
	System   json.RawMessage   `json:"system"`
	Messages []json.RawMessage `json:"messages"`
	Tools    []json.RawMessage `json:"tools"`
}

type roleProfileTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
	raw         string
}

func (m roleProfileMessages) systemBlocks() []string {
	var text string
	if json.Unmarshal(m.System, &text) == nil {
		return []string{text}
	}
	var blocks []struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(m.System, &blocks) != nil {
		return nil
	}
	texts := make([]string, 0, len(blocks))
	for _, block := range blocks {
		texts = append(texts, block.Text)
	}
	return texts
}

func (m roleProfileMessages) systemText() string {
	return strings.Join(m.systemBlocks(), "\n")
}

func (m roleProfileMessages) tools() []roleProfileTool {
	tools := make([]roleProfileTool, 0, len(m.Tools))
	for _, raw := range m.Tools {
		var tool roleProfileTool
		_ = json.Unmarshal(raw, &tool)
		tool.raw = string(raw)
		tools = append(tools, tool)
	}
	return tools
}

func (m roleProfileMessages) toolNames() []string {
	var names []string
	for _, tool := range m.tools() {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	return names
}

func (m roleProfileMessages) tool(name string) (roleProfileTool, bool) {
	for _, tool := range m.tools() {
		if tool.Name == name {
			return tool, true
		}
	}
	return roleProfileTool{}, false
}

func (m roleProfileMessages) ompTaskCatalog() (string, error) {
	task, ok := m.tool("task")
	if !ok {
		return "", fmt.Errorf("the actual request offers no task tool")
	}
	return foldSpace(task.Description + " " + strings.ReplaceAll(string(task.InputSchema), `\n`, " ")), nil
}

func (m roleProfileMessages) withoutCanonicalAgents(agents []roleProfileAgent) error {
	catalog, err := m.ompTaskCatalog()
	if err != nil {
		return err
	}
	if len(agents) == 0 {
		return fmt.Errorf("the unchanged checkout supplied no expected canonical agents")
	}
	var retained []string
	for _, agent := range agents {
		if agent.namedIn(catalog) || agent.describes() != "" && strings.Contains(catalog, agent.describes()) {
			retained = append(retained, agent.name)
		}
	}
	if len(retained) > 0 {
		return fmt.Errorf("the task tool still offers canonical agents %v", retained)
	}
	return nil
}

func (m roleProfileMessages) userText() string {
	var texts []string
	for _, raw := range m.Messages {
		var message struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(raw, &message) != nil || message.Role != "user" {
			continue
		}
		var text string
		if json.Unmarshal(message.Content, &text) == nil {
			texts = append(texts, text)
			continue
		}
		var blocks []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(message.Content, &blocks) == nil {
			for _, block := range blocks {
				if block.Type == "text" {
					texts = append(texts, block.Text)
				}
			}
		}
	}
	return strings.Join(texts, "\n")
}

func (m roleProfileMessages) toolCall(id, name string) (json.RawMessage, bool) {
	for _, raw := range m.Messages {
		var message struct {
			Role    string `json:"role"`
			Content []struct {
				Type  string          `json:"type"`
				ID    string          `json:"id"`
				Name  string          `json:"name"`
				Input json.RawMessage `json:"input"`
			} `json:"content"`
		}
		if json.Unmarshal(raw, &message) != nil || message.Role != "assistant" {
			continue
		}
		for _, block := range message.Content {
			if block.Type == "tool_use" && block.ID == id && block.Name == name {
				return block.Input, true
			}
		}
	}
	return nil, false
}

func (m roleProfileMessages) toolResult(id string) (string, bool, bool) {
	for _, raw := range m.Messages {
		var message struct {
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(raw, &message) != nil {
			continue
		}
		var blocks []struct {
			Type      string          `json:"type"`
			ToolUseID string          `json:"tool_use_id"`
			IsError   bool            `json:"is_error"`
			Content   json.RawMessage `json:"content"`
		}
		if json.Unmarshal(message.Content, &blocks) != nil {
			continue
		}
		for _, block := range blocks {
			if block.Type != "tool_result" || block.ToolUseID != id {
				continue
			}
			var text string
			if json.Unmarshal(block.Content, &text) == nil {
				return text, block.IsError, true
			}
			var parts []struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal(block.Content, &parts)
			var joined strings.Builder
			for _, part := range parts {
				joined.WriteString(part.Text)
				joined.WriteString("\n")
			}
			return joined.String(), block.IsError, true
		}
	}
	return "", false, false
}

type roleProfileStandin struct {
	run *roleProfileRun
	url string

	mu       sync.Mutex
	seq      int
	requests []*roleProfileRequest
}

func serveRoleProfileStandin(t *testing.T, run *roleProfileRun, bind, host string) *roleProfileStandin {
	t.Helper()
	s := &roleProfileStandin{run: run}
	s.url = serveRoleProfileHTTP(t, bind, host, s)
	return s
}

func serveRoleProfileHTTP(t *testing.T, bind, host string, handler http.Handler) string {
	t.Helper()
	listener, err := net.Listen("tcp", net.JoinHostPort(bind, "0"))
	if err != nil {
		t.Fatalf("listen on %s: %v", bind, err)
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 30 * time.Second}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return "http://" + net.JoinHostPort(host, strconv.Itoa(listener.Addr().(*net.TCPAddr).Port))
}

const roleProfileSkillHintMarker = "Compress into one routing hint"

func (s *roleProfileStandin) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[]}`)
		return
	}
	body, _ := io.ReadAll(req.Body)
	s.mu.Lock()
	s.seq++
	r := &roleProfileRequest{seq: s.seq, at: time.Now(), path: req.URL.Path, body: body}
	switch {
	case !strings.HasSuffix(req.URL.Path, "/v1/messages"):
		r.kind = "count"
	case json.Unmarshal(body, &r.req) != nil:
		r.kind = "unreadable"
	case strings.Contains(string(body), compactHandoffMarker) || strings.Contains(string(body), compactSummaryMarker):
		r.kind = "summary"
	case strings.Contains(string(body), roleProfileSkillHintMarker):
		r.kind = "hint"
	case isSideQuestion(string(body)):
		r.kind = "side"
	default:
		r.kind = "turn"
	}
	s.requests = append(s.requests, r)
	s.mu.Unlock()
	answer := s.run.attribute(r)
	model := r.req.Model
	if model == "" {
		model = roleProfileModel
	}
	switch {
	case r.kind == "count":
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"input_tokens":1000}`)
	case r.kind == "summary":
		streamAnthropicBlocks(w, model, "end_turn", anthropicText("The session so far: the task, what was done and what is still open."))
	case r.kind == "hint":
		streamAnthropicBlocks(w, model, "max_tokens", anthropicText(""))
	case r.kind == "side":
		streamAnthropicBlocks(w, model, "end_turn", anthropicText("PROCEEDING"))
	case answer != nil:
		streamAnthropicBlocks(w, model, "tool_use", *answer)
	default:
		streamAnthropicBlocks(w, model, "end_turn", anthropicText(roleProfileAnswer))
	}
}

func (s *roleProfileStandin) requestsSince(seq int) []*roleProfileRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	var since []*roleProfileRequest
	for _, r := range s.requests {
		if r.seq > seq {
			since = append(since, r)
		}
	}
	return since
}

func (s *roleProfileStandin) last() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.seq
}

func ownTopic(system string, registered func(string) bool) string {
	opening := "`" + notify.RoleTopicPrefix
	for rest := system; ; {
		at := strings.Index(rest, opening)
		if at < 0 {
			return ""
		}
		rest = rest[at+len(opening):]
		end := strings.IndexByte(rest, '`')
		if end < 0 {
			return ""
		}
		if token := rest[:end]; registered(token) {
			return token
		}
	}
}

type roleProfileContribution struct {
	block, at     int
	text          string
	repository    string
	addressing    string
	before, after int
}

var roleProfileSlotGitHubReach = regexp.MustCompile(`^Your slot has GitHub credentials for these owners: [a-z0-9][a-z0-9_-]{0,38}(, [a-z0-9][a-z0-9_-]{0,38})*\. Each token reaches every repository in its GitHub App installation\.$`)

func locateContribution(blocks []string, rolePart, deployment, addressingPrefix string, allowSlotReach bool) (roleProfileContribution, error) {
	for i, block := range blocks {
		at := strings.Index(block, rolePart)
		if at < 0 {
			continue
		}
		rest := block[at+len(rolePart):]
		if !strings.HasPrefix(rest, "\n\n") {
			return roleProfileContribution{}, fmt.Errorf("system block %d holds the role's composed text at byte %d, followed by %s rather than a blank line and the addressing",
				i, at, promptShown(rest))
		}
		rest = rest[2:]
		var repository string
		if !strings.HasPrefix(rest, addressingPrefix) {
			opens := strings.Index(rest, "\n\n"+addressingPrefix)
			if opens < 0 {
				return roleProfileContribution{}, fmt.Errorf("system block %d holds the role's composed text at byte %d, and no blank line and this launch's addressing %s after it: %s",
					i, at, promptShown(addressingPrefix), promptShown(rest))
			}
			repository, rest = rest[:opens], rest[opens+2:]
		}
		end := strings.Index(rest, "\n\n"+deployment)
		if end < 0 {
			return roleProfileContribution{}, fmt.Errorf("system block %d holds the role's composed text at byte %d and no blank line and the deployment's instructions after it: %s",
				i, at, promptShown(rest))
		}
		addressing := rest[:end]
		if _, slotReach, extra := strings.Cut(addressing, "\n\n"); extra {
			if _, trailing, more := strings.Cut(slotReach, "\n\n"); more {
				return roleProfileContribution{}, fmt.Errorf("system block %d holds the role's composed text at byte %d, but more than one paragraph follows its addressing: %s",
					i, at, promptShown(trailing))
			}
			if !allowSlotReach || (slotReach != "Your slot has no GitHub credentials." && !roleProfileSlotGitHubReach.MatchString(slotReach)) {
				return roleProfileContribution{}, fmt.Errorf("system block %d holds the role's composed text at byte %d, but its addressing ends with an unexpected paragraph: %s",
					i, at, promptShown(slotReach))
			}
		}
		length := len(rolePart) + 2 + len(addressing) + 2 + len(deployment)
		if repository != "" {
			length += len(repository) + 2
		}
		return roleProfileContribution{
			block: i, at: at, text: block[at : at+length], repository: repository, addressing: addressing,
			before: at, after: len(block) - at - length,
		}, nil
	}
	best, where := 0, -1
	for i, block := range blocks {
		if reach := commonReach(block, rolePart); reach > best {
			best, where = reach, i
		}
	}
	if where < 0 {
		return roleProfileContribution{}, fmt.Errorf("none of the %d system blocks holds even the first byte of the role's %d-byte composed text", len(blocks), len(rolePart))
	}
	return roleProfileContribution{}, fmt.Errorf("no system block holds the role's %d-byte composed text whole: system block %d holds its first %d bytes and stops before %s",
		len(rolePart), where, best, promptShown(rolePart[best:]))
}

func commonReach(text, want string) int {
	low, high := 0, len(want)
	for low < high {
		mid := (low + high + 1) / 2
		if strings.Contains(text, want[:mid]) {
			low = mid
		} else {
			high = mid - 1
		}
	}
	return low
}

var (
	skillsBlock = regexp.MustCompile(`<skills>\n([\s\S]*?)\n</skills>`)
	skillLine   = regexp.MustCompile(`^- ([^:\s]+):`)
)

func ompListedSkills(system string) ([]string, bool) {
	block := skillsBlock.FindStringSubmatch(system)
	if block == nil {
		return nil, false
	}
	var names []string
	for line := range strings.SplitSeq(block[1], "\n") {
		if match := skillLine.FindStringSubmatch(line); match != nil {
			names = append(names, match[1])
		}
	}
	slices.Sort(names)
	return names, true
}

const claudeSkillsHeader = "The following skills are available for use with the Skill tool:"

var claudeSkillName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*(?::[A-Za-z0-9][A-Za-z0-9._-]*)*$`)

func claudeListedSkills(text string) ([]string, bool) {
	var names []string
	found, listing := false, false
	for line := range strings.SplitSeq(text, "\n") {
		switch {
		case line == claudeSkillsHeader:
			found, listing = true, true
		case !listing:
		case strings.HasPrefix(line, "</system-reminder>"):
			listing = false
		default:
			entry, isEntry := strings.CutPrefix(line, "- ")
			if !isEntry {
				continue
			}
			name, _, _ := strings.Cut(entry, ": ")
			if claudeSkillName.MatchString(name) {
				names = append(names, name)
			}
		}
	}
	slices.Sort(names)
	return slices.Compact(names), found
}

func frontmatter(path string) (map[string]any, string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	text := string(raw)
	if !strings.HasPrefix(text, "---\n") {
		return map[string]any{}, text, nil
	}
	end := strings.Index(text[4:], "\n---\n")
	if end < 0 {
		return nil, "", fmt.Errorf("%s opens front matter it never closes", path)
	}
	fields := map[string]any{}
	if err := yaml.Unmarshal([]byte(text[4:4+end]), &fields); err != nil {
		return nil, "", fmt.Errorf("the front matter of %s: %w", path, err)
	}
	return fields, text[4+end+5:], nil
}

func skillHidden(path string) (bool, error) {
	fields, _, err := frontmatter(path)
	if err != nil {
		return false, err
	}
	hidden, _ := fields["disable-model-invocation"].(bool)
	return hidden, nil
}

type roleProfileAgent struct {
	name, description, path string
}

func readAgents(dir string) (map[string]roleProfileAgent, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.md"))
	if err != nil {
		return nil, err
	}
	agents := map[string]roleProfileAgent{}
	for _, file := range files {
		fields, _, err := frontmatter(file)
		if err != nil {
			return nil, err
		}
		name, _ := fields["name"].(string)
		description, _ := fields["description"].(string)
		if name == "" {
			name = strings.TrimSuffix(filepath.Base(file), ".md")
		}
		agents[name] = roleProfileAgent{name: name, description: description, path: file}
	}
	return agents, nil
}

func (a roleProfileAgent) describes() string {
	folded := foldSpace(a.description)
	if len(folded) > 80 {
		folded = folded[:80]
	}
	return folded
}

func (a roleProfileAgent) namedIn(catalog string) bool {
	for at := 0; ; {
		found := strings.Index(catalog[at:], a.name)
		if found < 0 {
			return false
		}
		start, end := at+found, at+found+len(a.name)
		if (start == 0 || !agentIDByte(catalog[start-1])) && (end == len(catalog) || !agentIDByte(catalog[end])) {
			return true
		}
		at = start + 1
	}
}

func agentIDByte(b byte) bool {
	return b == '_' || b == '-' || '0' <= b && b <= '9' || 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z'
}

func foldSpace(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

func constString(path, name string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	match := regexp.MustCompile(`const ` + regexp.QuoteMeta(name) + `(?:\s*:\s*\w+)?\s*=\s*"([^"]+)"`).FindSubmatch(raw)
	if match == nil {
		return "", fmt.Errorf("%s declares no string constant %s", path, name)
	}
	return string(match[1]), nil
}

func textDigest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func ompPromptForm(text string) string {
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	dropBlanks := func() {
		for len(out) > 0 && out[len(out)-1] == "" {
			out = out[:len(out)-1]
		}
	}
	blank := func(line string) bool { return strings.TrimSpace(line) == "" }
	fenced := false
	for g := 0; g < len(lines); g++ {
		line := strings.TrimRightFunc(lines[g], unicode.IsSpace)
		indent := 0
		for indent < len(line) && (line[indent] == ' ' || line[indent] == '\t') {
			indent++
		}
		if indent < len(line) && line[indent] >= 0x80 {
			indent = len(line) - len(strings.TrimLeftFunc(line, unicode.IsSpace))
		}
		rest := line[indent:]
		if strings.HasPrefix(rest, "```") || strings.HasPrefix(rest, "~~~") {
			fenced = !fenced
			out = append(out, line)
			continue
		}
		if fenced {
			out = append(out, line)
			continue
		}
		closing := false
		switch {
		case strings.HasPrefix(rest, "</"):
			closing = ompClosingTag(rest)
		case ompTableDelimiter.MatchString(rest):
			line = line[:indent] + ompDelimiterRow(rest)
		case ompTableRow.MatchString(rest):
			cells := strings.Split(rest, "|")
			for i, cell := range cells {
				cells[i] = strings.TrimSpace(cell)
			}
			line = line[:indent] + strings.Join(cells, "|")
		}
		if indent >= len(line) {
			if g+1 >= len(lines) || blank(lines[g+1]) {
				dropBlanks()
				k := g + 1
				for k < len(lines) && blank(lines[k]) {
					k++
				}
				g = k - 1
				continue
			}
			if len(out) == 0 || out[len(out)-1] == "" {
				continue
			}
		}
		if closing {
			dropBlanks()
		}
		out = append(out, line)
	}
	dropBlanks()
	return strings.Join(out, "\n")
}

var (
	ompTableRow       = regexp.MustCompile(`^\|.*\|$`)
	ompTableDelimiter = regexp.MustCompile(`^\|[-:\s|]+\|$`)
)

func ompDelimiterRow(row string) string {
	var cells []string
	for cell := range strings.SplitSeq(row, "|") {
		cell = strings.TrimSpace(cell)
		if cell == "" {
			continue
		}
		left, right := strings.HasPrefix(cell, ":"), strings.HasSuffix(cell, ":")
		switch {
		case left && right:
			cells = append(cells, ":---:")
		case left:
			cells = append(cells, ":---")
		case right:
			cells = append(cells, "---:")
		default:
			cells = append(cells, "---")
		}
	}
	return "|" + strings.Join(cells, "|") + "|"
}

func ompClosingTag(line string) bool {
	if len(line) < 4 || line[len(line)-1] != '>' {
		return false
	}
	for _, b := range []byte(line[2 : len(line)-1]) {
		if !(b >= 'a' && b <= 'z' || b == '-' || b == '_') {
			return false
		}
	}
	return true
}

func legionPlanted182() {
	x := 182
	x = x // planted 182
	_ = x
}
