// Package capabilities is the one list of what a Legion worker can do (LEGION-578: every worker is
// a full agent). Each capability is checked at one site — in the image by `legion probe-image`
// (CheckImage), by each claimed session at an idle tick of its 5 s capability interval, which
// sends the row on a `claims/ready` of its own and the daemon renders (LEGION-663, INFRA-927), by
// the daemon from its deployment (Capability.MeasuredFrom), or withheld by a cited issue — and the
// probe prints the whole table, one line per row, so an operator reads a single declared list in
// the probe pod's log rather than inferring what was checked from which probes happened to run.
package capabilities

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// Name is a capability as the probe prints it and legion.yaml names it.
type Name string

const (
	Subagents            Name = "subagents"
	EvalJS               Name = "eval-js"
	EvalPython           Name = "eval-python"
	Browser              Name = "browser"
	LSP                  Name = "lsp"
	CodeGraph            Name = "codegraph"
	WebSearch            Name = "web-search"
	Skills               Name = "skills"
	MCP                  Name = "mcp"
	RepositoryExtensions Name = "repository-extensions"
	DispatchEnvoyTools   Name = "dispatch-envoy-tools"
	GitHub               Name = "github"
	Secrets              Name = "secrets"
	ModelFallback        Name = "model-fallback"
	Toolchain            Name = "toolchain"
	ClaudeCode           Name = "claude-code"
	ResourceLimits       Name = "resource-limits"
	PoolCapacity         Name = "pool-capacity"
	RepositoryCacheRoom  Name = "repository-cache-room"
	Network              Name = "network"
	OperatorSetup        Name = "operator-setup"
	ProductionIdentities Name = "production-identities"
)

// Site is where a capability is checked.
type Site string

const (
	// SiteImage is checked inside the worker image by `legion probe-image` (CheckImage): the
	// image either carries what the capability needs or it does not.
	SiteImage Site = "image"
	// SiteLive is measured by a claimed session while it runs and is idle, and reported on
	// claims/ready (claim.ReadyRequest.Capabilities). The daemon renders the row from the live
	// sessions' reports, and a row no live session has reported reads unchecked
	// (Deployment.Sessions; LEGION-663, INFRA-927).
	SiteLive Site = "live"
	// SiteDeployment is measured by the daemon from its deployment — its legion.yaml, what boot
	// learned, and its repository caches' last health reads — and a legion.yaml line may decide it:
	// no worker image or issue pod can show it.
	SiteDeployment Site = "deployment"
	// SiteWithheld is withheld by the cited issue: a worker never gets it, by design.
	SiteWithheld Site = "withheld"
)

// Capability is one row of the table.
type Capability struct {
	Name         Name
	Site         Site
	Summary      string
	Citation     string
	MeasuredFrom string
}

// Table is every capability, in the order the probe prints them: the declared list, printed
// whole. Image rows are checked by CheckImage; the others are rendered as what they are.
var Table = []Capability{
	{Name: Subagents, Site: SiteLive, Summary: "dispatches task subagents, each on the model its role configures", Citation: "dispatch://LEGION-663"},
	{Name: EvalJS, Site: SiteImage, Summary: "evaluates JavaScript in Oh My Pi's own runtime"},
	{Name: EvalPython, Site: SiteImage, Summary: "evaluates Python through the interpreter `omp setup python` manages"},
	{Name: Browser, Site: SiteImage, Summary: "drives a headless Chromium through the browser tools"},
	{Name: LSP, Site: SiteImage, Summary: "reads diagnostics and symbols from the Go, TypeScript and Python language servers"},
	{Name: CodeGraph, Site: SiteImage, Summary: "queries the CodeGraph index for affected tests, impact and callers"},
	{Name: WebSearch, Site: SiteLive, Summary: "searches the web through the web-search tool", Citation: "dispatch://LEGION-663"},
	{Name: Skills, Site: SiteImage, Summary: "loads the skills Legion's prompts name"},
	{Name: MCP, Site: SiteLive, Summary: "reaches the MCP servers the deployment configures", Citation: "dispatch://LEGION-663"},
	{Name: RepositoryExtensions, Site: SiteLive, Summary: "loads the Oh My Pi extensions the repository it works carries", Citation: "dispatch://LEGION-629"},
	{Name: DispatchEnvoyTools, Site: SiteLive, Summary: "reaches Dispatch through the `dispatch` command and Envoy through the pi-envoy tools", Citation: "dispatch://LEGION-663"},
	{Name: GitHub, Site: SiteLive, Summary: "reads and writes GitHub through its plain `gh` and `git` on its role's App token file", Citation: "dispatch://LEGION-631"},
	{Name: Secrets, Site: SiteDeployment, Summary: "reads the secrets the deployment grants its pod generation through the agent-secrets broker", MeasuredFrom: "the deployment's configuration and its broker login at boot"},
	{Name: ModelFallback, Site: SiteDeployment, Summary: "falls back to another model when its own is unavailable (retry.modelFallback)", MeasuredFrom: "the image probe's read at boot, or the plugin gate's under tmux"},
	{Name: Toolchain, Site: SiteImage, Summary: "builds and runs with the generic toolchain: go, gcc, curl, wget, python3, node, bun, uv, kubectl, jq, ssh-keygen, flock, psql, redis-cli, sqlite3, nc and dig"},
	{Name: ClaudeCode, Site: SiteImage, Summary: "runs a phase worker on Claude Code: the claude-envoy plugin that worker loads, which the image carries, and the pin a pod installs Claude Code from at launch and verifies it against"},
	{Name: ResourceLimits, Site: SiteDeployment, Summary: "runs within the CPU and memory the deployment's pod resources give it", MeasuredFrom: "the deployment's configuration"},
	{Name: PoolCapacity, Site: SiteDeployment, Summary: "starts on a cluster whose nodes have room for the image probe's reservation at boot", MeasuredFrom: "the image probe pod's scheduling at boot"},
	{Name: RepositoryCacheRoom, Site: SiteDeployment, Summary: "fills its workspace from a repository cache with room on its volume to fetch and repack the clone", MeasuredFrom: "each repository cache's last health read"},
	{Name: Network, Site: SiteWithheld, Summary: "reaches beyond the pod's own network: the pod is the boundary, except a workload a role starts where its deployment's cluster admits it, carrying the pod label that deployment's declaration names for a workload asking to be reachable, and the Service fronting that workload", Citation: "dispatch://LEGION-5"},
	{Name: OperatorSetup, Site: SiteWithheld, Summary: "installs or configures its own dependencies in the pod: Legion owns its dependencies", Citation: "dispatch://LEGION-200"},
	{Name: ProductionIdentities, Site: SiteWithheld, Summary: "acts under a production identity of its own", Citation: "dispatch://LEGION-551, dispatch://LEGION-205"},
}

type renderer struct {
	image      func(row Capability) State
	live       func(row Capability) State
	deployment func(row Capability) State
}

func render(ctx context.Context, r renderer) []State {
	states := make([]State, 0, len(Table))
	for _, row := range Table {
		var state State
		switch row.Site {
		case SiteImage:
			if err := ctx.Err(); err != nil {
				state = unanswered(row.Name, err)
			} else {
				state = r.image(row)
			}
		case SiteLive:
			state = r.live(row)
		case SiteDeployment:
			state = r.deployment(row)
		case SiteWithheld:
			state = State{Name: row.Name, Status: StatusWithheld, Detail: withheldDetail(row)}
		}
		states = append(states, state)
	}
	return states
}

func unanswered(name Name, err error) State {
	return State{Name: name, Status: StatusUnanswered, Detail: "not checked: " + err.Error()}
}

// Decidable is the SiteDeployment names in Table order: what a legion.yaml decided line may name,
// and what the daemon measures from its deployment (Deployment.Report).
func Decidable() []Name { return namesAtSite(SiteDeployment) }

// Live is the SiteLive names in Table order: the rows each claimed session measures at an idle
// tick of its 5 s capability interval and sends on a `claims/ready` of its own (INFRA-927),
// which Normalize fills out and Deployment.Report renders.
func Live() []Name { return namesAtSite(SiteLive) }

func namesAtSite(site Site) []Name {
	var names []Name
	for _, row := range Table {
		if row.Site == site {
			names = append(names, row.Name)
		}
	}
	return names
}

// Row is one live row's measurement as a session reported it, normalised (Normalize). Its JSON is
// the daemon log's `rows` attribute on a report (one object per row, as the wire spells them); the
// store and the state each keep a shape of their own. A row built from what a session sent or what
// the store kept is built by NewRow.
type Row struct {
	Name   Name   `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// NewRow is the row a detail from outside the daemon makes, a session's ready or the store: the
// detail cleaned (cleanDetail), and "no detail reported" for a failing row left with none. Every
// such row is built here, so a detail reaches the log, the store and the state cleaned whichever
// way it came in, and a stored report a daemon kept before it cleaned something is cleaned when a
// later one reads it.
func NewRow(name Name, ok bool, detail string) Row {
	detail = cleanDetail(detail)
	if !ok && detail == "" {
		detail = "no detail reported"
	}
	return Row{Name: name, OK: ok, Detail: detail}
}

// Report is one session's normalised report of the live rows, as the daemon keeps and persists it:
// which claim and generation reported, from which process, when the session measured and when the
// daemon took the report, how long the measuring took, and the rows.
type Report struct {
	Claim      claim.Token
	Generation uint64
	Locator    runtime.Locator
	MeasuredAt time.Time
	ReportedAt time.Time
	ElapsedMs  int
	Rows       []Row
}

// Session is one live session's report with its claim's role and issue: what Deployment.Sessions
// carries.
type Session struct {
	Role   claim.Role
	Issue  string
	Report Report
}

// MaxReportDetail is the longest detail a kept row carries, in bytes: a session's check quotes
// what it found, and a chatty failure is cut rather than kept whole in the store and the state.
const MaxReportDetail = 1024

// Normalize turns a wire report's rows into the rows the daemon keeps: a name Table has no live
// row for is dropped (returned in dropped, cleaned as a detail is, since the log quotes it, in wire
// order), each kept row is built by NewRow, a live row the wire lacks is appended as not OK with
// the detail "not reported by this session", and the kept rows are in Table order; a name sent
// twice keeps the first.
func Normalize(rows []claim.CapabilityRow) (kept []Row, dropped []string) {
	live := Live()
	byName := make(map[Name]Row, len(live))
	for _, row := range rows {
		name := Name(row.Name)
		if !slices.Contains(live, name) {
			dropped = append(dropped, cleanDetail(row.Name))
			continue
		}
		if _, seen := byName[name]; seen {
			continue
		}
		byName[name] = NewRow(name, row.OK, row.Detail)
	}
	kept = make([]Row, 0, len(live))
	for _, name := range live {
		row, ok := byName[name]
		if !ok {
			row = Row{Name: name, Detail: "not reported by this session"}
		}
		kept = append(kept, row)
	}
	return kept, dropped
}

func cleanDetail(text string) string {
	marked := strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case r == '\u009b':
			return c1Introducer
		case unicode.IsControl(r), r == c1Introducer, r == opener, r == utf8.RuneError:
			return held
		}
		return r
	}, text)
	redacted := redactCredentials(marked)
	if strings.ContainsAny(marked, string(held)+string(c1Introducer)) {
		for _, reading := range heldReadings {
			if read := reading.pattern.ReplaceAllString(redacted, reading.replacement); read != redacted {
				redacted = redactCredentials(read)
			}
		}
	}
	line := strings.Join(strings.Fields(redacted), " ")
	cut := strings.TrimRight(truncate(line, MaxReportDetail), " ")
	if len(cut) < len(line) {
		for redactCredentials(cut) != cut {
			if space := strings.LastIndexByte(cut, ' '); space > 0 {
				cut = cut[:space]
			} else {
				_, size := utf8.DecodeLastRuneInString(cut)
				cut = cut[:len(cut)-size]
			}
		}
	}
	return cut
}

const (
	held         = '\uFFFF'
	c1Introducer = '\uFFFE'
	opener       = '\uFDD0'
)

var heldReadings = []struct {
	pattern     *regexp.Regexp
	replacement string
}{
	{regexp.MustCompile(`(?:\x{FFFF}\[|\x{FFFE})[0-?]*[!-)+,/-]*`), string(opener)},
	{regexp.MustCompile(`\x{FDD0}[@-~]?`), string(held)},
	{regexp.MustCompile(`\x{FFFF}`), " "},
}

const heldSequence = `\x{FFFE}|\x{FDD0}|\x{FFFF}(?:\[[0-?]*[@-~])?`

const jwtFirstHeldSequence = `\x{FFFE}|\x{FFFF}(?:\[[0-?]*[@-~])?`

const labeledWord = `(?:[^ "'\\)\]}>,;:.!?]|[\\)\]}>,;:.!?]+[^ "'\\)\]}>,;:.!?])+`

var credentialRules = []struct {
	pattern     *regexp.Regexp
	replacement string
	replace     func(match string) string
}{
	{pattern: regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)[^ /?#]+@`), replacement: "${1}***@"},
	{pattern: regexp.MustCompile(`(?i)([?&](?:token|key|secret|password|access_token|accesstoken|refresh_token|id_token|auth_token|private_token|api_key|apikey|client_secret|sig|signature|x-amz-security-token|x-amz-signature|x-goog-signature)=)[^ &#"'<>]+`), replacement: "${1}***"},
	{pattern: regexp.MustCompile(`(?i)\b(password[ \x{FFFE}\x{FFFF}]*=[ \x{FFFE}\x{FFFF}]*)(?:(')(?:[^'\\]|\\.)*('?)|[^ &#"'<>]+)`), replacement: "${1}${2}***${3}"},
	{pattern: regexp.MustCompile(`(?i)(authorization\\?["']?[ \x{FFFE}\x{FFFF}]*[:=][ \x{FFFE}\x{FFFF}]*)(?:(\\["'](?:(?:bearer|basic|token|digest)[ \x{FFFE}\x{FFFF}]+)?)[^"'\\]+|(["'](?:(?:bearer|basic|token|digest)[ \x{FFFE}\x{FFFF}]+)?)(?:[^"'\\]|\\.)+|(\[?(?:(?:bearer|basic|token|digest)[ \x{FFFE}\x{FFFF}]+)?)[^)\]}>]+)`), replacement: "${1}${2}${3}${4}***"},
	{pattern: regexp.MustCompile(`(?i)((?:api-key|application-key|ocp-apim-subscription-key|x-subscription-token)\\?["']?[ \x{FFFE}\x{FFFF}]*[:=][ \x{FFFE}\x{FFFF}]*\\?["']?)` + labeledWord), replacement: "${1}***"},
	{pattern: regexp.MustCompile(`(?i)(\\?["'](?:api_key|access_token)\\?["'][ \x{FFFE}\x{FFFF}]*:[ \x{FFFE}\x{FFFF}]*\\?["'])[^"'\\]+`), replacement: "${1}***"},
	{pattern: regexp.MustCompile(`(?i)\b(bearer[ \x{FFFE}\x{FFFF}]+)` + labeledWord), replacement: "${1}***"},
	{pattern: regexp.MustCompile(`\b(gh[pousr]_|github_pat_)(?:[A-Za-z0-9._-]|` + heldSequence + `){20,}`), replacement: "${1}***"},
	{pattern: regexp.MustCompile(`(?:\x{FFFF}eyJ(?:[A-Za-z0-9_-]|\x{FFFE}){8,}|\x{FFFF}\[[0-?]*(?:[@-~]|\\u[0-9A-Fa-f]{4})?eyJ[A-Za-z0-9_-]*\x{FFFE}(?:[A-Za-z0-9_-]|\x{FFFE})*|(?:^|[^A-Za-z0-9_\x{FFFE}\x{FFFF}-]|%[0-9A-Fa-f]{2}|\\u[0-9A-Fa-f]{4})eyJ(?:[A-Za-z0-9_-]|` + jwtFirstHeldSequence + `){8,})\.(?:[A-Za-z0-9_-]|` + heldSequence + `){8,}\.(?:[A-Za-z0-9_-]|` + heldSequence + `)*|\x{FFFF}\[[0-?]*(?:[@-~]?|\\u[0-9A-Fa-f]{4})eyJ`), replace: redactJWT},
	{pattern: regexp.MustCompile(`\b(sk-|dsp_|ddsat_|ddpat_|ddapp_|ya29\.|xox[a-z]-|glpat-|npm_)(?:[A-Za-z0-9_-]|` + heldSequence + `){20,}`), replacement: "${1}***"},
	{pattern: regexp.MustCompile(`\b(AIza)(?:[A-Za-z0-9_-]|` + heldSequence + `){35,}`), replacement: "${1}***"},
	{pattern: regexp.MustCompile(`\b(AKIA|ASIA)(?:(?:` + heldSequence + `)*[A-Z0-9]){16}\b`), replacement: "${1}***"},
}

func redactJWT(match string) string {
	if !strings.Contains(match, ".") {
		return match
	}
	return match[:strings.Index(match, "eyJ")] + "***"
}

func redactCredentials(text string) string {
	for range maxRedactionPasses {
		next := redactOnce(text)
		if next == text {
			break
		}
		text = next
	}
	return text
}

const maxRedactionPasses = 8

func redactOnce(text string) string {
	for _, rule := range credentialRules {
		if rule.replace != nil {
			text = rule.pattern.ReplaceAllStringFunc(text, rule.replace)
		} else {
			text = rule.pattern.ReplaceAllString(text, rule.replacement)
		}
	}
	return text
}

func truncate(text string, max int) string {
	if len(text) <= max {
		return text
	}
	cut := max
	for at := max; at >= 0 && at > max-utf8.UTFMax; at-- {
		if utf8.RuneStart(text[at]) {
			cut = at
			break
		}
	}
	return text[:cut]
}
