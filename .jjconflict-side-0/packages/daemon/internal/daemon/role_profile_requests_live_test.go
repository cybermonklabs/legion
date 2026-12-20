//go:build e2e

// The model stand-in of the role-profile live proofs (role_profile_live_test.go) and every read
// they make of a request it captured: which launch a request is, whether it is that launch's main
// turn, and what it carries — the daemon's contribution to its system prompt, the skills, the task
// agents and the tools it offers. Nothing here holds a word of a role prompt: each expected text is
// the composer's own bytes (prompts.Composer, runtime.ComposePrompt), and each expected skill, agent
// and marker is read from the file of the package that ships it.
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

// roleProfileModel is the model id every role's Oh My Pi is routed to, and roleProfileControlModel
// the one the controls' sessions are (role_profile_live_test.go's controls): the stand-in tells a
// control's request from a role's by it.
const (
	roleProfileModel        = "role-profile-model"
	roleProfileControlModel = "role-profile-control"
)

// roleProfileAnswer is the text the stand-in ends every turn it does not script with.
const roleProfileAnswer = "Role profile proof: the request is recorded."

// roleProfileRequest is one model request the stand-in answered. kind and req are fixed before
// stand-in publication; attribution and file are filled under roleProfileRun.mu and then immutable.
type roleProfileRequest struct {
	seq  int
	at   time.Time
	path string
	// kind is "turn" for a Messages request that is a turn, "side" for the plugin's side question,
	// "summary" for a compaction's summary request, "hint" for Oh My Pi's rewrite of a skill's
	// description, "count" for a token count and "unreadable" for a body that is no Messages
	// request.
	kind string
	body []byte
	req  roleProfileMessages
	// claim is the launch the request's system prompt names, nil for none; control the control
	// session it came from ("" for none).
	claim   *roleProfileClaim
	control string
	// personaFor is the ordinary role whose generic subagent received this assignment.
	// It is deliberately not attributed as another daemon-role turn.
	personaFor *roleProfileClaim
	// main is a turn of claim that offers tools: the request whose prompt, skills, agents and tools
	// the proof reads. A host's side requests (a title, a summary) carry no tool.
	main bool
	// toolUse is the id of the tool call the stand-in answered this request with, "" for none.
	toolUse string
	file    string
}

// roleProfileMessages is the part of an Anthropic Messages request the proof reads.
type roleProfileMessages struct {
	Model    string            `json:"model"`
	System   json.RawMessage   `json:"system"`
	Messages []json.RawMessage `json:"messages"`
	Tools    []json.RawMessage `json:"tools"`
}

// roleProfileTool is one tool a request offers, with its whole JSON.
type roleProfileTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
	raw         string
}

// systemBlocks is the request's system prompt as its blocks' texts: one block for a system given
// as a string.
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

// systemText is every system block, one after another with a newline between two.
func (m roleProfileMessages) systemText() string {
	return strings.Join(m.systemBlocks(), "\n")
}

// tools is every tool the request offers, each decoded with its whole JSON kept.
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

// toolNames is the name of each tool the request offers, sorted.
func (m roleProfileMessages) toolNames() []string {
	var names []string
	for _, tool := range m.tools() {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	return names
}

// tool is the offered tool named name, and false where the request offers none.
func (m roleProfileMessages) tool(name string) (roleProfileTool, bool) {
	for _, tool := range m.tools() {
		if tool.Name == name {
			return tool, true
		}
	}
	return roleProfileTool{}, false
}

// ompTaskCatalog reads only an offered task tool, never the role's prompt or its history.
// A missing tool is not evidence that a package's agents are absent.
func (m roleProfileMessages) ompTaskCatalog() (string, error) {
	task, ok := m.tool("task")
	if !ok {
		return "", fmt.Errorf("the actual request offers no task tool")
	}
	return foldSpace(task.Description + " " + strings.ReplaceAll(string(task.InputSchema), `\n`, " ")), nil
}

// withoutCanonicalAgents refuses both an agent ID and a source-derived description.
// The expected catalog is the unchanged checkout's, not the removed installation's.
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

// userText excludes assistant tool arguments and tool results. A persona in either of those
// is not a subagent's received assignment. Date/cwd reminders do not affect this content search.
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

// toolCall is the assistant call the launched process put in its next actual request.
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

// toolResult is the text of the tool result for the call id that the request's messages carry,
// whether the host marked it an error, and whether it carries one at all.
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

// ---- the stand-in -------------------------------------------------------------------------------

// roleProfileStandin is the one model endpoint every launch of a run reaches: every role's Oh My Pi
// through its profile's models.yml (or, in a pod, the route's ConfigMap), every Claude Code role
// through ANTHROPIC_BASE_URL, and the controls' sessions. It records the whole body of every POST
// it is sent, writes it to the evidence the moment it arrives, so a run cut short keeps what it
// captured, and attributes each Messages request to the launch whose system prompt names it
// (roleProfileRun.attribute). It answers each turn it does not script with one text block that
// ends the turn, a side question and a summary as the plugins' own harness does, and a token
// count with a count.
type roleProfileStandin struct {
	run *roleProfileRun
	url string

	mu       sync.Mutex
	seq      int
	requests []*roleProfileRequest
}

// serveRoleProfileStandin starts the stand-in on bind, a port the kernel picks, and names it at
// host, the address every launch of the run reaches the run's services at.
func serveRoleProfileStandin(t *testing.T, run *roleProfileRun, bind, host string) *roleProfileStandin {
	t.Helper()
	s := &roleProfileStandin{run: run}
	s.url = serveRoleProfileHTTP(t, bind, host, s)
	return s
}

// serveRoleProfileHTTP serves handler on bind, at a port the kernel picks, until t ends, and
// answers its URL at host.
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

// roleProfileSkillHintMarker opens the request Oh My Pi sends its small model to rewrite a skill's
// description into a routing hint (the omp binary's skill description store).
const roleProfileSkillHintMarker = "Compress into one routing hint"

func (s *roleProfileStandin) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		// Oh My Pi lists a provider's models with a GET.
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
		// Oh My Pi rewrites each skill's description into a routing hint with its small model and
		// caches the hint, so a request's skills block would hold a hint or the description
		// itself as the rewrite's timing falls. A rewrite that stops at its length is refused and
		// never cached, so every request lists each skill by its own description.
		streamAnthropicBlocks(w, model, "max_tokens", anthropicText(""))
	case r.kind == "side":
		streamAnthropicBlocks(w, model, "end_turn", anthropicText("PROCEEDING"))
	case answer != nil:
		streamAnthropicBlocks(w, model, "tool_use", *answer)
	default:
		streamAnthropicBlocks(w, model, "end_turn", anthropicText(roleProfileAnswer))
	}
}

// requestsSince is every request the stand-in recorded after the one numbered seq.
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

// last is the number of the newest request recorded so far.
func (s *roleProfileStandin) last() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.seq
}

// ---- attribution ---------------------------------------------------------------------------------

// ownTopic is the first role topic the system prompt names, in backquotes, that is a claim of the
// registered set: the daemon's addressing names the launch's own topic first and its owner's after
// it (addressingFragment), and no role prompt names a claim of the run's own random project.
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

// ---- the daemon's contribution to a system prompt -------------------------------------------------

// roleProfileContribution is where the daemon's text stands in a request's system prompt: the
// block, its first byte there, the repository's role file section between the role's text and the
// addressing ("" where none stands there), the addressing it holds, and the harness's own bytes
// before and after it in that block, which no check compares.
type roleProfileContribution struct {
	block, at     int
	text          string
	repository    string
	addressing    string
	before, after int
}

// locateContribution finds, in one of blocks, the role's composed text rolePart, then a blank line,
// what stands before the addressing (the repository's role file, where the composition put one),
// and the launch's addressing, which opens with addressingPrefix and holds no blank line, then a
// blank line and the deployment's instructions deployment: runtime.ComposePrompt's order, with the
// repository's section where a-repo-roles puts it. It answers why not where no block holds that,
// naming how far rolePart's bytes reach in the block that holds the most of them.
func locateContribution(blocks []string, rolePart, deployment, addressingPrefix string) (roleProfileContribution, error) {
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
		if strings.Contains(addressing, "\n\n") {
			return roleProfileContribution{}, fmt.Errorf("system block %d holds the role's composed text at byte %d, and what stands where its addressing goes, %s, is no one paragraph opening with this launch's addressing %s",
				i, at, promptShown(addressing), promptShown(addressingPrefix))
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

// commonReach is the length of the longest prefix of want that text holds somewhere.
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

// ---- skills, agents and markers ------------------------------------------------------------------

// skillsBlock matches the `<skills>` block of Oh My Pi's system prompt, and skillLine one `- <name>:`
// line of it (pi-legion's legion-role-skills-omp.test.ts reads it the same way).
var (
	skillsBlock = regexp.MustCompile(`<skills>\n([\s\S]*?)\n</skills>`)
	skillLine   = regexp.MustCompile(`^- ([^:\s]+):`)
)

// ompListedSkills is every skill the system prompt lists, sorted, and false where it holds no
// `<skills>` block at all.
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

// claudeSkillsHeader opens the system reminder in which Claude Code lists the skills a session can
// load (measured on Claude Code 2.1.310 in the role-profile proof's first implementer requests).
const claudeSkillsHeader = "The following skills are available for use with the Skill tool:"

// claudeSkillName is one name of that listing: plugin-qualified (`legion:legion-worker`) or
// unqualified (a repository's, a deployment's or Claude Code's own skill, such as `dataviz`).
var claudeSkillName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*(?::[A-Za-z0-9][A-Za-z0-9._-]*)*$`)

// claudeListedSkills reads every skill name of each Claude Code skill listing in text, sorted, and
// false where text holds no listing. It reads from the line claudeSkillsHeader to the reminder's
// close. An entry is `- <name>: <description>` or `- <name>` alone; a line that does not open
// with `- ` continues the entry above it. It takes no name from a catalog the proof knows, so an
// unqualified or plugin-qualified external skill reaches otherSkills' compared list. A bullet of
// any other reminder, such as Claude Code's agent types, is no skill.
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

// claudeSkillListingCapture is the shape of the user message text a Claude Code first request of
// the role-profile proof carries, cut from the implementer's capture: the agent-type reminder, whose
// bullets are no skills, then the skill listing. Its two %s are an external plugin's skill and an
// unqualified skill outside every catalog the proof knows. The text after the listing is prompt.
var claudeSkillListingCapture = strings.Join([]string{
	"<system-reminder>",
	"Available agent types for the Agent tool:",
	"- general-purpose: General-purpose agent for researching complex questions.",
	"- legion:oracle: Strategic technical advisor. Read-only. Use for architecture decisions, hard tradeoffs,",
	"and complex debugging where correctness matters more than speed. (Tools: Read)",
	"</system-reminder>",
	"<system-reminder>",
	claudeSkillsHeader,
	"",
	"- claude-envoy:dispatch: Use when you first use dispatch in a session: a message, comment, ask, artifact, document edit, claim or status change.",
	"- legion:legion-retro: Use when the Legion daemon starts you, the implementer, on Phase: retro after the task's last step passed.",
	"- legion:legion-worker",
	"- %s: An external plugin's skill.",
	"- dataviz: Use this skill whenever you are about to create ANY chart, graph, plot, dashboard, or data visualization.",
	"- claude-api: Reference for the Claude API / Anthropic SDK — model ids, pricing, params, streaming, tool use.",
	"TRIGGER — read BEFORE opening the target file; don't skip because it looks like a one-liner.",
	"- %s: An unqualified skill of the repository or the deployment.",
	"- init",
	"</system-reminder>",
	"- prompt-bullet: An ordinary bullet of the task, after every reminder.",
}, "\n")

// Each external skill reaches otherSkills' compared list, unqualified and plugin-qualified: a
// change of either alone changes the list checkSkills records. Agent types and ordinary bullets
// are no skills, and a text with no listing is reported as none.
func TestClaudeSkillListsKeepEveryExternalSkill(t *testing.T) {
	t.Parallel()
	known := []string{"legion:legion-retro", "legion:legion-worker"}
	others := func(plugin, unqualified string) []string {
		t.Helper()
		listed, found := claudeListedSkills(fmt.Sprintf(claudeSkillListingCapture, plugin, unqualified))
		if !found {
			t.Fatal("the capture's skill listing was not found")
		}
		return subtract(listed, intersect(listed, known))
	}
	base := others("orchard:harvest-weather", "repository-release-notes")
	want := []string{"claude-api", "claude-envoy:dispatch", "dataviz", "init", "orchard:harvest-weather", "repository-release-notes"}
	if !slices.Equal(base, want) {
		t.Fatalf("the skills of other sources = %v, want %v", base, want)
	}
	for _, changed := range []struct{ name, plugin, unqualified string }{
		{"plugin-qualified", "orchard:soil-report", "repository-release-notes"},
		{"unqualified", "orchard:harvest-weather", "deployment-runbook"},
	} {
		if got := others(changed.plugin, changed.unqualified); slices.Equal(base, got) {
			t.Errorf("changing only the %s external skill left otherSkills' compared list %v", changed.name, got)
		}
	}
	if listed, found := claudeListedSkills("- dataviz: a bullet with no skill listing\n"); found || len(listed) != 0 {
		t.Fatalf("a text with no skill listing read %v, found %t; want none", listed, found)
	}
}

// frontmatter is a Markdown file's YAML front matter, decoded, and its body after it.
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

// skillHidden is whether the SKILL.md at path tells Oh My Pi and Claude Code to leave the skill out
// of the list a model is shown (`disable-model-invocation: true`).
func skillHidden(path string) (bool, error) {
	fields, _, err := frontmatter(path)
	if err != nil {
		return false, err
	}
	hidden, _ := fields["disable-model-invocation"].(bool)
	return hidden, nil
}

// roleProfileAgent is one task agent definition: its name and description from its front matter,
// and the file it is in.
type roleProfileAgent struct {
	name, description, path string
}

// readAgents is every task agent definition in dir, by name.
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

// describes is the opening of an agent's description as a request carries it, whitespace folded:
// a host may wrap or cut a description, so a definition is known by its first words.
func (a roleProfileAgent) describes() string {
	folded := foldSpace(a.description)
	if len(folded) > 80 {
		folded = folded[:80]
	}
	return folded
}

// namedIn matches a whole agent ID, not a longer name that happens to contain it: an occurrence of
// the name with no ID character (agentIDByte) on either side.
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

// agentIDByte is whether b may be part of an agent ID: an ASCII letter or digit, `_` or `-`. A byte
// of a multibyte character is none, as a character outside that set is none.
func agentIDByte(b byte) bool {
	return b == '_' || b == '-' || '0' <= b && b <= '9' || 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z'
}

func TestPackageRemovalRejectsAMissingTaskToolOrRetainedCanonicalAgent(t *testing.T) {
	t.Parallel()
	agent := roleProfileAgent{name: "spec-reviewer", description: "Independent canonical description from the checkout."}
	for _, row := range []struct {
		name, catalog, schema string
		task, wantOK          bool
	}{
		{name: "no tools"},
		{name: "no task tool", catalog: "ordinary tools"},
		{name: "canonical ID only", task: true, catalog: "spec-reviewer"},
		{name: "canonical description only", task: true, catalog: agent.description},
		{name: "canonical ID in schema", task: true, schema: `{"type":"object","properties":{"agent":{"enum":["spec-reviewer"]}}}`},
		{name: "canonical description in schema", task: true, schema: `{"type":"object","description":"Independent canonical description from the checkout."}`},
		{name: "generic task remains", task: true, catalog: "task: General-purpose subagent", wantOK: true},
		{name: "different longer ID", task: true, catalog: "spec-reviewer-other", wantOK: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var request roleProfileMessages
			if row.task {
				schema := row.schema
				if schema == "" {
					schema = `{"type":"object"}`
				}
				tool, _ := json.Marshal(roleProfileTool{Name: "task", Description: row.catalog, InputSchema: json.RawMessage(schema)})
				request.Tools = []json.RawMessage{tool}
			} else if row.catalog != "" {
				tool, _ := json.Marshal(roleProfileTool{Name: "read", Description: row.catalog, InputSchema: json.RawMessage(`{"type":"object"}`)})
				request.Tools = []json.RawMessage{tool}
			}
			err := request.withoutCanonicalAgents([]roleProfileAgent{agent})
			if (err == nil) != row.wantOK {
				t.Fatalf("package-removal read = %v; want success %t", err, row.wantOK)
			}
		})
	}
}

func TestPersonaAssignmentRequiresUserTextRatherThanAToolEcho(t *testing.T) {
	t.Parallel()
	const persona = "The complete package-owned persona.\n"
	const scope = "role-profile-simplification-scope"
	for _, row := range []struct {
		name, role, kind string
		want             bool
	}{
		{"subagent assignment", "user", "text", true},
		{"assistant dispatch", "assistant", "text", false},
		{"parent tool result", "user", "tool_result", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			message, _ := json.Marshal(map[string]any{"role": row.role, "content": []map[string]string{
				{"type": row.kind, "text": persona + scope, "content": persona + scope},
			}})
			request := roleProfileMessages{Messages: []json.RawMessage{message,
				json.RawMessage(`{"role":"user","content":"<system-reminder>\nToday: another date; current working directory: '/scratch'.\n</system-reminder>"}`)}}
			if got := strings.Contains(request.userText(), persona+scope); got != row.want {
				t.Fatalf("received persona = %t; want %t", got, row.want)
			}
		})
	}
}

// foldSpace is text with every run of white space one space, and none at either end.
func foldSpace(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// constString is the value of the string constant name that the TypeScript source at path
// declares (`const NAME = "…"` or `export const NAME = "…"`), so the proof reads a package's own
// marker rather than copy its words.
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

// textDigest is the hex SHA-256 of text, which a report names a text by.
func textDigest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// ---- Oh My Pi's form of a system prompt -----------------------------------------------------------

// Oh My Pi renders its system prompt, with the text --append-system-prompt names inside it, through
// its template engine's post-render pass (prompt-templates' render, Mst with renderPhase
// post-render and no symbol or RFC 2119 rewrite, in the omp binary of the worker image), which
// rewrites lines; ompPromptForm makes that rewrite, so the driver holds a request to the daemon's
// composition as Oh My Pi sends it. Line by line, outside fenced code blocks (``` or ~~~, whose
// fence lines and contents only lose trailing whitespace):
//
//   - each line loses its trailing whitespace;
//   - a table delimiter row (`|` [-:\s|]+ `|` after its indentation) becomes one `---`, `:---`,
//     `---:` or `:---:` per cell, and any other table row (`|` … `|`) loses the whitespace around
//     each `|`;
//   - a blank line followed by another blank line (or by the end) is dropped with every blank line
//     before it and after it in the run, so only a single blank line between two lines survives,
//     and no blank line opens the text;
//   - a line that is a closing tag alone (`</name>`, name of [a-z_-]) drops the blank lines before
//     it;
//   - the text ends at its last non-blank line.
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

// ompDelimiterRow is a table delimiter row as Oh My Pi rewrites it: one dash run per cell that is
// not blank, keeping each cell's alignment colons.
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

// ompClosingTag is whether line, from its first non-blank character, is a closing tag alone.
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
