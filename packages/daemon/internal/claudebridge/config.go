// Package claudebridge is `legion claude-bridge`: the process `legion worker-shim` runs in Oh My
// Pi's place for a phase worker whose role runs on Claude Code (`worker_backends`). It speaks Oh My
// Pi's RPC frames to the shim on its stdin and stdout and Claude Code's stream-json to the
// `claude -p` it runs, so the daemon's worker stream, the shim and supervision stay as they are:
//
//   - a `prompt` becomes a user message and starts a turn (`agent_start`); a prompt that arrives
//     during a turn is acknowledged and then refused the way Oh My Pi refuses it ("Agent is already
//     processing"), which the daemon takes back uncharged and sends again at the turn's end;
//   - `get_state` and `negotiate_protocol` are the bridge's own to answer;
//   - every other request that names an id, `abort` among them, is answered with a refusal naming
//     the frame type the bridge does not support;
//   - each user message's `result` ends one step of the turn, and the turn ends (`agent_end`) once
//     no Envoy delivery waits or a stop is pending, with a `prompt_result` behind the `agent_end`
//     of a turn a `prompt` started, which is what names the prompt that turn ran;
//   - a turn Claude Code starts by itself, when a background task it had left running finishes, is
//     a turn of the daemon's too: the `system` `init` line Claude Code writes at the start of every
//     turn starts a turn (`agent_start`) between turns only outside startup hold and a command's
//     init allowance (`systemInit`), and that turn's one `result` is `agent_end`. Claude Code's
//     background tasks are on under either runtime (`claudelaunch.Environment`), so a role may
//     leave work running past a turn's end and read its result in the turn it starts.
//   - a turn the provider failed ends with an error in that `prompt_result`, and a turn that
//     ended any other way with none (bridge.go's result). Supervise resends the task only for
//     an error that can clear, and fails the claim on one that cannot. A turn with no error is
//     one the daemon may retire the task on.
//
// The bridge is transport: the phase-stall machine — a worker whose turn ends with its phase still
// open is reminded — runs in the pane's `legion` MCP server
// (packages/claude-envoy/src/legion-phase-hook.ts), driven by Claude Code's own hooks.
//
// A fresh session (`--session-id`) is seeded with a local `/rename` before anything else: Claude
// Code writes no transcript until its first input, and the Legion claim (packages/claude-envoy)
// registers that transcript's path, which `--resume` takes on a relaunch. Envoy deliveries arrive
// as user turns over the inbox socket the bridge opens and names to Claude Code, and so to its MCP
// servers, as LEGION_CLAUDE_INBOX (inbox.go), since Claude Code's print mode delivers no channel
// notification.
// A resumed session starts with a transcript-neutral `initialize`; both starts hold prompts and
// deliveries until ready.
//
// The inbox serves newline-delimited JSON. A delivery line has no kind.
// LEGION_CLAUDE_INBOX_STOP advertises Stop only when it names the same socket as
// LEGION_CLAUDE_INBOX. Use a separate connection for a watch or a stop.
//
//   - {"id":"<request-id>","kind":"turns"} opens a watch. The bridge reports the request id
//     and running state at subscription and at each turn's start and end. A running report
//     includes the turn id in the turn field.
//   - {"id":"<request-id>","kind":"stop","turn":"<turn-id>"} stops only the named turn.
//     A reply with ok:true has outcome stopped, nothing, or not_taken. A stopped reply
//     includes withdrawn, a possibly empty list of Dispatch message ids, not inbox ids.
//     A stale or idle request returns nothing. If the stop does not settle within three
//     seconds, the bridge returns not_taken. A refusal returns ok:false and error.
//   - Each untaken delivery that the stop withdraws gets its own reply with ok:false
//     and code:"withdrawn". A delivery the stop did not withdraw keeps its usual reply.
//
// The shim's abort request is still refused.
package claudebridge

import (
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

// Config is one bridge's resolved inputs. Run spawns Argv once and bridges until it exits.
type Config struct {
	Argv          []string
	Env           []string
	SessionID     string
	Seed          bool
	Title         string
	DaemonURL     string
	BootTokenFile string
	Generation    uint64
	Stdin         io.Reader
	Stdout        io.Writer
	Log           io.Writer
	Clock         Clock
}

// Clock hands out the bridge's stop timers: After answers a channel that receives once d has
// passed on the clock.
type Clock interface {
	After(d time.Duration) <-chan time.Time
}

type wallClock struct{}

func (wallClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

func (cfg Config) clock() Clock {
	if cfg.Clock == nil {
		return wallClock{}
	}
	return cfg.Clock
}

// Configure reads a bridge's configuration from the claude argv and the environment the runtime
// gave it: the session from argv, the seed title from LEGION_ROLE and LEGION_ISSUE, which every
// pane is told by its runtime (internal/runtime/tmux's runtimeOwned, internal/runtime/sandbox's
// mainEnvironment), and the three values a turn outcome is reported with. Every refusal names
// what is missing. A pane that names no daemon, boot token file or generation is not refused:
// the bridge runs and reports no turn, which is what a bridge run by hand does.
func Configure(argv, env []string) (Config, error) {
	if len(argv) == 0 {
		return Config{}, errors.New("no claude command to run after --")
	}
	session, fresh, err := sessionOf(argv[1:])
	if err != nil {
		return Config{}, err
	}
	cfg := Config{
		Argv:          argv,
		Env:           env,
		SessionID:     session,
		Seed:          fresh,
		DaemonURL:     envValue(env, "LEGION_DAEMON_URL"),
		BootTokenFile: envValue(env, "LEGION_BOOT_TOKEN_FILE"),
		Generation:    generationOf(envValue(env, "LEGION_GENERATION")),
	}
	if fresh {
		role, issue := envValue(env, "LEGION_ROLE"), envValue(env, "LEGION_ISSUE")
		if role == "" || issue == "" {
			return Config{}, errors.New("LEGION_ROLE and LEGION_ISSUE are required to title a fresh session")
		}
		cfg.Title = "Legion " + role + " · " + issue
	}
	return cfg, nil
}

func generationOf(value string) uint64 {
	generation, err := strconv.ParseUint(value, 10, 64)
	if err != nil {
		return 0
	}
	return generation
}

func sessionOf(args []string) (id string, fresh bool, err error) {
	found := 0
	for i := 0; i < len(args); i++ {
		for _, flag := range []string{"--session-id", "--resume"} {
			value, ok := "", false
			if args[i] == flag && i+1 < len(args) {
				value, ok = args[i+1], true
				i++
			} else if v, cut := strings.CutPrefix(args[i], flag+"="); cut {
				value, ok = v, true
			}
			if !ok {
				continue
			}
			if value == "" {
				return "", false, fmt.Errorf("%s names no session", flag)
			}
			found++
			id, fresh = value, flag == "--session-id"
			break
		}
	}
	if found != 1 {
		return "", false, errors.New("the claude command must name its session with exactly one --session-id or --resume")
	}
	return id, fresh, nil
}

func envValue(env []string, name string) string {
	for i := len(env) - 1; i >= 0; i-- {
		if value, ok := strings.CutPrefix(env[i], name+"="); ok {
			return value
		}
	}
	return ""
}
