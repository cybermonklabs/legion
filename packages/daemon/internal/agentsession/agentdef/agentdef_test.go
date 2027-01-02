package agentdef

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

func definitionsDir(t *testing.T) (string, int) {
	t.Helper()
	if dir := os.Getenv("LEGION_TEST_AGENT_DEFINITIONS"); dir != "" {
		return dir, 24
	}
	if home, err := os.UserHomeDir(); err == nil {
		dir := filepath.Join(home, ".dotfiles", "omp", "agents")
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			return dir, 24
		}
	}
	return filepath.Join("testdata", "agents"), 3
}

// TestTheDevBoxDefinitionsResolve reads every agent definition of the dev box by its path (the
// fixture copy of three where the dev box's are absent), and resolves each through a deployment
// table: each form of model the set uses (a role, a list, an effort suffix, a bare alias) lands on
// routes the definition or the table lists, in order.
func TestTheDevBoxDefinitionsResolve(t *testing.T) {
	t.Parallel()
	dir, count := definitionsDir(t)
	paths, err := filepath.Glob(filepath.Join(dir, "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != count {
		t.Fatalf("%d agent definitions under %s; want %d, so the set read is not the one this test is for", len(paths), dir, count)
	}
	defs := make([]Definition, 0, len(paths))
	for _, path := range paths {
		def, err := Load(path)
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		if want := strings.TrimSuffix(filepath.Base(path), ".md"); def.Name != want {
			t.Errorf("%s: name %q, want the file's stem %q", path, def.Name, want)
		}
		defs = append(defs, def)
	}

	deploy := Deployment{Roles: map[string][]string{"default": {"table/default-model"}}}
	forms := map[string]int{}
	for _, def := range defs {
		for _, sel := range def.Models {
			ref, err := ParseSelector(sel)
			if err != nil {
				t.Errorf("%s: model %q: %v", def.Name, sel, err)
				continue
			}
			switch {
			case ref.Role != "" && strings.HasPrefix(sel, "@"):
				forms["role"]++
			case ref.Role != "":
				forms["alias"]++
			default:
				forms["model"]++
			}
			if ref.Effort != "" {
				forms["effort"]++
			}
			if ref.Role != "" {
				deploy.Roles[ref.Role] = []string{"table/" + ref.Role + "-model:low"}
			}
		}
		if len(def.Models) > 1 {
			forms["list"]++
		}
	}
	for _, form := range []string{"role", "alias", "model", "effort"} {
		if forms[form] == 0 {
			t.Errorf("no definition under %s names a model in the form %q, so that form went unread", dir, form)
		}
	}

	for _, def := range defs {
		routes, err := deploy.Resolve(def)
		if err != nil {
			t.Errorf("%s: %v", def.Name, err)
			continue
		}
		if len(routes) == 0 {
			t.Errorf("%s: resolved to no model", def.Name)
		}
		listed := listedModels(t, deploy, def)
		for _, r := range routes {
			if !slices.Contains(listed, r.Provider+"/"+r.Model) {
				t.Errorf("%s: route %s/%s is listed by neither the definition nor the table (%q)", def.Name, r.Provider, r.Model, listed)
			}
		}
	}
	t.Logf("read %d definitions under %s; forms met: %v", len(defs), dir, forms)
}

func listedModels(t *testing.T, d Deployment, def Definition) []string {
	t.Helper()
	sels := def.Models
	var out []string
	for _, sel := range sels {
		ref, err := ParseSelector(sel)
		if err != nil {
			t.Fatal(err)
		}
		if ref.Role == "" {
			out = append(out, ref.Provider+"/"+ref.Model)
			continue
		}
		for _, entry := range d.Roles[ref.Role] {
			r, err := ParseSelector(entry)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, r.Provider+"/"+r.Model)
		}
	}
	return out
}

func TestAgentSkills(t *testing.T) {
	t.Parallel()
	deployment := Deployment{}
	def, err := Parse([]byte("---\nname: worker\nmodel: p/m\nskills: [s1, s2]\n---\n"))
	if err != nil {
		t.Fatal(err)
	}
	routes, err := deployment.Resolve(def)
	if err != nil || !slices.Equal(routes, []Route{{Provider: "p", Model: "m"}}) {
		t.Fatalf("resolved routes %v, error %v; want p/m only", routes, err)
	}
	dir := t.TempDir()
	for _, name := range []string{"s1", "s2", "s3"} {
		skill := filepath.Join(dir, name)
		if err := os.Mkdir(skill, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("---\nname: "+name+"\ndescription: A test skill.\n---\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	skills, err := LoadSkills([]string{dir}, def.Skills)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, skill := range skills {
		names = append(names, skill.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"s1", "s2"}) {
		t.Fatalf("the resolved skills differ from the definition's: %v", names)
	}

	missingModel, err := Parse([]byte("---\nname: worker\nskills: [s1, s2]\n---\n"))
	if err == nil {
		_, err = deployment.Resolve(missingModel)
	}
	if err == nil {
		t.Fatal("a definition without a model resolved")
	}
	if !strings.Contains(err.Error(), "model") {
		t.Fatalf("the refusal did not name model: %v", err)
	}
}

// A skill name names one directory inside a skill directory, so a definition, a client's own
// included, cannot have LoadSkills read a file outside them.
func TestASkillNameCannotLeaveTheSkillDirectories(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"..", ".", "../outside", "nested/skill", `back\slash`, "/etc"} {
		quoted, err := json.Marshal(name)
		if err != nil {
			t.Fatal(err)
		}
		_, err = Parse([]byte("---\nname: worker\nmodel: p/m\nskills: [" + string(quoted) + "]\n---\n"))
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("skill %q", name)) {
			t.Errorf("a definition with the skill %q parsed with %v; want it refused, naming the skill", name, err)
		}
	}
}

func TestResolve(t *testing.T) {
	t.Parallel()
	deploy := Deployment{
		Roles: map[string][]string{
			"plan":   {"anthropic/fable-y:max", "anthropic/opus-x"},
			"review": {"openai-codex/sol-z:xhigh, openai/sol-z:xhigh"},
			"opus":   {"anthropic/opus-x:high"},
		},
	}
	for _, tc := range []struct {
		name, text string
		want       []Route
		err        string
	}{
		{name: "a role expands in its order, and the definition's fallbacks follow",
			text: "---\nname: a\nmodel: [\"@plan\"]\nfallback_models:\n  - openai/gpt-q:low\n---\nbody\n",
			want: []Route{{"anthropic", "fable-y", "max"}, {"anthropic", "opus-x", ""}, {"openai", "gpt-q", "low"}}},
		{name: "an effort on the reference overrides the role's",
			text: "---\nname: a\nmodel: \"@plan:low\"\n---\n",
			want: []Route{{"anthropic", "fable-y", "low"}, {"anthropic", "opus-x", "low"}}},
		{name: "a role written as one comma list",
			text: "---\nname: a\nmodel: [\"@review\"]\n---\n",
			want: []Route{{"openai-codex", "sol-z", "xhigh"}, {"openai", "sol-z", "xhigh"}}},
		{name: "a bare alias is a role of the table",
			text: "---\nname: a\nmodel: opus\n---\n",
			want: []Route{{"anthropic", "opus-x", "high"}}},
		{name: "a model's colon that is no effort stays in its id",
			text: "---\nname: a\nmodel: bedrock/anthropic.claude-v2:1\n---\n",
			want: []Route{{"bedrock", "anthropic.claude-v2:1", ""}}},
		{name: "a model listed twice is tried once",
			text: "---\nname: a\nmodel: [\"anthropic/opus-x\", \"@plan\"]\n---\n",
			want: []Route{{"anthropic", "opus-x", ""}, {"anthropic", "fable-y", "max"}}},
		{name: "a role the table lacks is refused, named",
			text: "---\nname: a\nmodel: \"@vision\"\n---\n",
			err:  "vision"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			def, err := Parse([]byte(tc.text))
			if err != nil {
				t.Fatal(err)
			}
			got, err := deploy.Resolve(def)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("Resolve = %v, %v; want an error naming %q", got, err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("Resolve = %v; want %v", got, tc.want)
			}
		})
	}
	if routes, err := deploy.Resolve(Definition{Name: "modelless"}); err == nil || !strings.Contains(err.Error(), "modelless") {
		t.Errorf("Resolve of a definition with no model = %v, %v; want a refusal naming it", routes, err)
	}
}

func TestParseFrontMatter(t *testing.T) {
	t.Parallel()
	def, err := Parse([]byte("---\r\nname: worker\r\ndescription: |\r\n  Does work.\r\nmodel: p/m\r\ntools: Read, Edit, bash, TodoWrite, read\r\nskills: [tdd]\r\nautoloadSkills: [review]\r\n---\r\nYou are a worker.\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	if def.Name != "worker" || def.Description != "Does work.\n" {
		t.Errorf("name %q, description %q", def.Name, def.Description)
	}
	if want := []string{"read", "edit", "bash", "todowrite"}; !slices.Equal(def.Tools, want) {
		t.Errorf("tools %q; want %q", def.Tools, want)
	}
	if want := []string{"tdd", "review"}; !slices.Equal(def.Skills, want) {
		t.Errorf("skills %q; want %q", def.Skills, want)
	}
	if def.Prompt != "You are a worker.\n" {
		t.Errorf("prompt %q", def.Prompt)
	}

	all, err := Parse([]byte("---\nname: free\nmodel: p/m\n---\n"))
	if err != nil {
		t.Fatal(err)
	}
	if all.Tools != nil {
		t.Errorf("a definition with no tools key has tools %q; want nil, every tool", all.Tools)
	}
	if !slices.Equal(all.Compaction, DefaultCompaction) {
		t.Errorf("a definition with no compaction key has order %q; want %q", all.Compaction, DefaultCompaction)
	}
	ordered, err := Parse([]byte("---\nname: ordered\nmodel: p/m\ncompaction: [soft, shake]\n---\n"))
	if err != nil {
		t.Fatal(err)
	}
	if want := []event.Method{event.MethodSoft, event.MethodShake}; !slices.Equal(ordered.Compaction, want) {
		t.Errorf("compaction order %q; want %q", ordered.Compaction, want)
	}
	if got := ordered.CompactionOrder(""); !slices.Equal(got, ordered.Compaction) {
		t.Errorf("an empty compact_requested method tries %q; want the definition's order %q", got, ordered.Compaction)
	}
	if got := ordered.CompactionOrder(event.MethodHandoff); !slices.Equal(got, []event.Method{event.MethodHandoff}) {
		t.Errorf("a compact_requested for handoff tries %q; want handoff alone", got)
	}
	none, err := Parse([]byte("---\nname: none\nmodel: p/m\ntools: []\n---\n"))
	if err != nil {
		t.Fatal(err)
	}
	if none.Tools == nil || len(none.Tools) != 0 {
		t.Errorf("a definition with an empty tools list has tools %#v; want an empty, non-nil list", none.Tools)
	}

	for _, bad := range []string{
		"no front matter\n",
		"---\nname: x\n",
		"---\nname: [x\n---\n",
		"---\nname: x\nmodel: {a: b}\n---\n",
		"---\nname: x\nmodel: p/m\ncompaction: [shake, open]\n---\n",
		"---\nname: x\ntools: read\n---\n",
	} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("Parse(%q) accepted it", bad)
		}
	}
}

// TestEndsTurnMustBeListed reads ends_turn: each tool it names is one tools lists, in the case an
// MCP server gives it, and Parse refuses a definition whose ends_turn names any other tool,
// including one with no tools key.
func TestEndsTurnMustBeListed(t *testing.T) {
	t.Parallel()
	def, err := Parse([]byte("---\nname: rewrite\nmodel: p/m\ntools: [read, mcp__dispatch__submit_Rewrite]\n" +
		"ends_turn: [mcp__dispatch__submit_Rewrite]\n---\n"))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"mcp__dispatch__submit_Rewrite"}; !slices.Equal(def.EndsTurn, want) {
		t.Errorf("ends_turn %q; want %q", def.EndsTurn, want)
	}
	if want := []string{"read", "mcp__dispatch__submit_Rewrite"}; !slices.Equal(def.Tools, want) {
		t.Errorf("tools %q; want %q", def.Tools, want)
	}
	none, err := Parse([]byte("---\nname: plain\nmodel: p/m\n---\n"))
	if err != nil {
		t.Fatal(err)
	}
	if none.EndsTurn != nil {
		t.Errorf("a definition with no ends_turn key ends its turns at %q; want no tool", none.EndsTurn)
	}
	for _, bad := range []string{
		"---\nname: x\nmodel: p/m\ntools: [read]\nends_turn: [mcp__dispatch__submit_rewrite]\n---\n",
		"---\nname: x\nmodel: p/m\nends_turn: [read]\n---\n",
		"---\nname: x\nmodel: p/m\ntools: []\nends_turn: [read]\n---\n",
		"---\nname: x\nmodel: p/m\ntools: [mcp__dispatch__submit_Rewrite]\nends_turn: [mcp__dispatch__submit_rewrite]\n---\n",
	} {
		if _, err := Parse([]byte(bad)); err == nil || !strings.Contains(err.Error(), "ends_turn") {
			t.Errorf("Parse(%q) = %v; want a refusal naming ends_turn", bad, err)
		}
	}
}

func TestDefinitionLimits(t *testing.T) {
	t.Parallel()
	def, err := Parse([]byte("---\nname: bounded\nmodel: p/m\nlimits:\n  model_calls: 3\n  turn_seconds: 90\n" +
		"  output_tokens: 2048\n  stream_bytes: 1048576\n  reply_bytes: 65536\n  tool_calls: {Bash: 2, mcp__dispatch__*: 1}\n---\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := event.TurnLimits{ModelCalls: 3, TurnSeconds: 90, OutputTokens: 2048, StreamBytes: 1 << 20, ReplyBytes: 1 << 16,
		ToolCalls: map[string]int{"bash": 2, "mcp__dispatch__*": 1}}
	if got, _ := json.Marshal(def.Limits); string(got) != string(must(json.Marshal(want))) {
		t.Errorf("limits %s; want %s", got, must(json.Marshal(want)))
	}
	if !MatchTool("mcp__dispatch__*", "mcp__dispatch__submit_rewrite") || MatchTool("mcp__dispatch__*", "mcp__other__x") ||
		!MatchTool("bash", "bash") || MatchTool("bash", "bash2") {
		t.Error("MatchTool matches a name other than by its key's name or prefix")
	}
	free, err := Parse([]byte("---\nname: free\nmodel: p/m\n---\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !free.Limits.IsZero() {
		t.Errorf("a definition with no limits key has limits %+v; want none", free.Limits)
	}
	for _, bad := range []string{
		"limits: 3",
		"limits: {model_call: 3}",
		"limits: {model_calls: 0}",
		"limits: {turn_seconds: -1}",
		"limits: {turn_seconds: 9223372037}",
		"limits: {output_tokens: 0}",
		"limits: {stream_bytes: 0}",
		"limits: {reply_bytes: -5}",
		"limits: {tool_calls: {bash: 0}}",
		"limits: {tool_calls: {bash: 1, BASH: 2}}",
		"limits: {tool_calls: {'*': 1}}",
		"limits: {tool_calls: {'mcp__*__x': 1}}",
	} {
		if _, err := Parse([]byte("---\nname: x\nmodel: p/m\n" + bad + "\n---\n")); err == nil || !strings.Contains(err.Error(), "limits") {
			t.Errorf("Parse with %q = %v; want a refusal naming limits", bad, err)
		}
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestTheModelTokenIsReadOnceUntilItsFileChanges(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	active, replacement := filepath.Join(dir, "one"), filepath.Join(dir, "two")
	for _, path := range []string{active, replacement} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	current := filepath.Join(dir, "current")
	if err := os.Symlink(active, current); err != nil {
		t.Fatal(err)
	}
	token := filepath.Join(dir, "token")
	if err := os.Symlink(filepath.Join(current, "value"), token); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(active, "value"), []byte("first\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	deploy := Deployment{Providers: map[string]Provider{
		"gw": {API: agentloop.AnthropicMessages, BaseURL: "http://127.0.0.1:1", TokenFile: token,
			Account: "team-a", Models: map[string]ModelEntry{
				"m":     {Price: agentloop.Price{Input: 1}, Vision: true, ImageLimit: 20, RemoteCompaction: true, ToolChanges: true},
				"plain": {},
			}},
	}}
	model, err := deploy.Model(Route{Provider: "gw", Model: "m", Effort: "high"})
	if err != nil {
		t.Fatal(err)
	}
	if model.ID != "m" || model.Effort != "high" || model.Endpoint.Kind != agentloop.AnthropicMessages || model.Price.Input != 1 || !model.ToolChanges {
		t.Errorf("model %+v", model)
	}
	if plain, err := deploy.Model(Route{Provider: "gw", Model: "plain"}); err != nil || plain.ToolChanges {
		t.Errorf("the model of an entry without tool changes %+v, %v; want ToolChanges false", plain, err)
	}
	if e := deploy.Entry(Route{Provider: "gw", Model: "m"}); !e.Vision || e.ImageLimit != 20 || !e.RemoteCompaction || !e.ToolChanges {
		t.Errorf("the model's entry %+v", e)
	}
	now := time.Now()
	reads := 0
	file := tokenFile{path: token, every: time.Second, now: func() time.Time { return now },
		read: func(path string) ([]byte, error) { reads++; return os.ReadFile(path) },
	}
	if got, err := model.Endpoint.Token(t.Context()); got != "first" || err != nil {
		t.Fatalf("model token = %q, %v; want first", got, err)
	}
	check := func(want string, count int) {
		t.Helper()
		got, err := file.get(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if got != want || reads != count {
			t.Fatalf("token %q read %d times; want %q read %d times", got, reads, want, count)
		}
	}
	check("first", 1)
	if err := os.WriteFile(token, []byte("second"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(token, now.Add(time.Second), now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	check("first", 1)
	now = now.Add(time.Second)
	check("second", 2)
	now = now.Add(time.Second)
	check("second", 2)
	newFile := filepath.Join(replacement, "value")
	if err := os.WriteFile(newFile, []byte("third!"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "replacement")
	if err := os.Symlink(replacement, link); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(token)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(newFile, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(link, current); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	check("third!", 3)
	if _, err := deploy.Model(Route{Provider: "elsewhere", Model: "m"}); err == nil {
		t.Error("Model accepted a provider the deployment does not list")
	}
}

func TestSkillsIndex(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for name, text := range map[string]string{
		"tdd":   "---\nname: tdd\ndescription: Use when writing code.\n---\nbody\n",
		"other": "---\nname: other\ndescription: Not named.\n---\n",
	} {
		if err := os.MkdirAll(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name, "SKILL.md"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	skills, err := LoadSkills([]string{root}, []string{"tdd"})
	if err != nil {
		t.Fatal(err)
	}
	if len(skills) != 1 || skills[0].Name != "tdd" || skills[0].Description != "Use when writing code." ||
		skills[0].Path != filepath.Join(root, "tdd", "SKILL.md") {
		t.Errorf("skills %+v", skills)
	}
	if _, err := LoadSkills([]string{root}, []string{"missing"}); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Errorf("LoadSkills of a skill no directory holds = %v; want an error naming it", err)
	}
}

func TestSkillsCannotEscapeTheirRoot(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	inside, outside := filepath.Join(root, "installed"), filepath.Join(root, "private")
	for _, dir := range []string{inside, outside} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(outside, "SKILL.md"), []byte("---\ndescription: private\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(inside, "alias")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"../private", "alias"} {
		if skill, err := LoadSkills([]string{inside}, []string{name}); err == nil {
			t.Errorf("%s loaded outside the install root: %+v", name, skill)
		}
	}
}
