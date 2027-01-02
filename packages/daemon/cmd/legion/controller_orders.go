package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	legionclaim "github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/clicmd"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/programbound"
	"github.com/cybermonklabs/legion/packages/daemon/internal/redact"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

// compactWait lets the daemon answer first: it waits for a compaction itself, for runtime.CompactTimeout.
var compactWait = runtime.CompactTimeout + 30*time.Second

const grantsRoute = "/legion/v1/grants"

func init() {
	programbound.Register(&compactWait)
}

// controllerOrders are the commands that the project's controller gives an order to an agent with. Each
// one logs in with the secret that the controller was started with.
func controllerOrders(stdout, stderr io.Writer) []*cobra.Command {
	return []*cobra.Command{
		controllerOrder("cancel-turn", "end the turn that an agent is in; its conversation stays", &defaultWait, cancelTurnOrder, stdout, stderr),
		controllerOrder("compact", "shorten the conversation of an agent that is in no turn", &compactWait, compactOrder, stdout, stderr),
		controllerOrder("new-conversation", "start an agent that is in no turn again, in a new conversation", &defaultWait, newConversationOrder, stdout, stderr),
		controllerOrder("state", "print the daemon's state, as `legion state` does", &defaultWait, controllersState, stdout, stderr),
		controllerOrder("pause", "hold new starts and task delivery of the project while running agents continue", &defaultWait, pauseOrder, stdout, stderr),
		controllerOrder("resume", "end the project's pause and release the held work", &defaultWait, resumeOrder, stdout, stderr),
		controllerOrder("stop", "stop an agent; its conversation stays", &defaultWait, stopOrder, stdout, stderr),
		controllerOrder("retry", "start an agent again, or the pods of one issue or of all issues that the daemon stopped starting", &defaultWait, retryOrder, stdout, stderr),
		controllerOrder("delete-pod", "end the pod of an issue so its agents start again in a new pod", &defaultWait, deletePodOrder, stdout, stderr),
		controllerOrder("replace-pod", "have the pod of an issue replaced, once no agent in it is in a turn or has an unfinished task", &defaultWait, replacePodOrder, stdout, stderr),
	}
}

func controllerOrder(use, short string, wait *time.Duration, declare func(c *controllerCall) clicmd.Action, stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{Use: use, Short: short, Args: clicmd.NoArguments}
	call := &controllerCall{newOperatorCall(cmd, "", stdout, stderr)}
	call.stateRead = "`legion controller state --json`"
	call.withWait(wait, "how long to wait for the daemon's answer; the daemon goes on with the order after it")
	cmd.RunE = clicmd.Runs(declare(call))
	return cmd
}

type controllerCall struct{ *operatorCall }

func (c *controllerCall) agent() *string {
	return c.flags.String("claim", "", "the agent's token, from `legion controller state --json` (required)")
}

// login gives the grant that the secret of this controller's start buys.
func (c *controllerCall) login(ctx context.Context) (daemon clicmd.Operator, secret, grant string, ok bool) {
	secret, err := controllerStartSecret()
	if err != nil {
		redact.PrintRefusal(c.stderr, c.name(), err)
		return daemon, "", "", false
	}
	if daemon, ok = c.connect(); !ok {
		return daemon, "", "", false
	}
	_, answer, ok := c.request(ctx, daemon, http.MethodPost, grantsRoute, map[string]string{"secret": secret})
	if !ok {
		var refused api.Failure
		if json.Unmarshal(answer, &refused) == nil && refused.Code == "INVALID_CONTROLLER_CAPABILITY" {
			fmt.Fprintf(c.stderr, "%s: this session is not the project's controller now. Stop its work: the controller that was started last does it. Where none runs, a person starts one with `legion controller start`\n", c.name())
		}
		return daemon, "", "", false
	}
	var login api.GrantResponse
	if err := decodeAnswer(answer, &login); err != nil {
		c.printAnswer(daemon, grantsRoute, answer, func(io.Writer, []byte) error { return err })
		return daemon, "", "", false
	}
	return daemon, secret, login.GrantID, true
}

// give sends the order that body makes of the login's grant.
func (c *controllerCall) give(ctx context.Context, path string, body func(grant string) any, print func(io.Writer, []byte) error) int {
	daemon, _, grant, ok := c.login(ctx)
	if !ok {
		return 1
	}
	return c.send(ctx, daemon, http.MethodPost, path, body(grant), print)
}

func controllersState(c *controllerCall) clicmd.Action {
	asJSON := c.flags.Bool("json", false, "print the state as the daemon serves it")
	return func(ctx context.Context, _ []string) int {
		if code, ok := c.check(); !ok {
			return code
		}
		project := os.Getenv("LEGION_PROJECT")
		if project == "" {
			redact.PrintRefusal(c.stderr, c.name(), errors.New("LEGION_PROJECT is not set: this command runs in the controller's own session"))
			return 1
		}
		// The login alone says whether a later start replaced this controller: the state's own refusal has other causes too.
		daemon, secret, _, ok := c.login(ctx)
		if !ok {
			return 1
		}
		daemon.Bearer, daemon.Claim = secret, legionclaim.ControllerToken(project)
		_, answer, ok := c.request(ctx, daemon, http.MethodGet, "/legion/v1/state", nil)
		if !ok {
			return 1
		}
		return printState(c.name(), daemon.Base, answer, *asJSON, c.stdout, c.stderr)
	}
}

func pauseOrder(c *controllerCall) clicmd.Action {
	reason := c.flags.String("reason", "", "why the project is paused; the pause records it (required)")
	return func(ctx context.Context, _ []string) int {
		if code, ok := c.check("reason"); !ok {
			return code
		}
		return c.give(ctx, "/legion/v1/project/pause", func(grant string) any {
			return api.ProjectPauseRequest{GrantID: grant, Reason: *reason}
		}, printPauseAnswer)
	}
}

func resumeOrder(c *controllerCall) clicmd.Action {
	return func(ctx context.Context, _ []string) int {
		if code, ok := c.check(); !ok {
			return code
		}
		return c.give(ctx, "/legion/v1/project/resume", func(grant string) any {
			return api.ProjectResumeRequest{GrantID: grant}
		}, printResumeAnswer)
	}
}

func stopOrder(c *controllerCall) clicmd.Action {
	return agentAction(c, "/legion/v1/agents/stop", "stopped the agent")
}

func retryOrder(c *controllerCall) clicmd.Action {
	retryAgent := agentAction(c, "/legion/v1/agents/retry", "asked for a start of the agent")
	c.flags.Lookup("claim").Usage = "the agent's token, from `legion controller state --json`"
	issue := c.flags.String("issue", "", "the key of an issue whose pod the daemon stopped starting")
	all := c.flags.Bool("all", false, "each issue of the project whose pod the daemon stopped starting")
	c.cmd.MarkFlagsOneRequired("claim", "issue", "all")
	c.cmd.MarkFlagsMutuallyExclusive("claim", "issue", "all")
	return func(ctx context.Context, args []string) int {
		if c.flags.Changed("claim") {
			return retryAgent(ctx, args)
		}
		if !*all && *issue == "" {
			return clicmd.Refuse(c.cmd, "name one agent with --claim, one issue with --issue, or each stopped issue with --all")
		}
		if code, ok := c.check(); !ok {
			return code
		}
		return c.give(ctx, "/legion/v1/issues/retry", func(grant string) any {
			return api.IssueRetryRequest{GrantID: grant, Issue: *issue, All: *all}
		}, func(w io.Writer, answer []byte) error {
			var retried api.IssueRetryResponse
			err := decodeAnswer(answer, &retried)
			switch {
			case err != nil:
			case len(retried.Issues) == 0:
				_, err = fmt.Fprintln(w, "the daemon had stopped starting no such issue; nothing changed")
			default:
				_, err = fmt.Fprintln(w, "the daemon starts the agents of these issues again: "+strings.Join(retried.Issues, ", "))
			}
			return err
		})
	}
}

func deletePodOrder(c *controllerCall) clicmd.Action {
	issue := c.flags.String("issue", "", "the key of the issue (required)")
	reason := c.flags.String("reason", "", "why the pod ends now; the record of each agent in it says so (required)")
	return func(ctx context.Context, _ []string) int {
		if code, ok := c.check("issue", "reason"); !ok {
			return code
		}
		return c.give(ctx, "/legion/v1/issues/pod-delete", func(grant string) any {
			return api.PodDeleteRequest{GrantID: grant, Issue: *issue, Reason: *reason}
		}, func(w io.Writer, answer []byte) error {
			var deleted api.PodDeleteResponse
			if err := decodeAnswer(answer, &deleted); err != nil {
				return err
			}
			said := *issue + " has no pod to delete."
			if deleted.Pod != "" {
				said = "deleted the pod " + deleted.Pod + ". Work that was not pushed and reports that were not sent are lost with its disk, unless the new pod keeps the volume."
			}
			if deleted.TriesGoOn {
				said += " The daemon had stopped starting the pod of " + *issue + ", and tries again."
			}
			if deleted.Paused {
				said += " The project is paused: the agents start after `legion controller resume`."
			} else {
				said += " The agents go on with their tasks and conversations in a new pod."
			}
			_, err := fmt.Fprintln(w, said)
			return err
		})
	}
}

func agentAction(c *controllerCall, path, did string) clicmd.Action {
	agent := c.agent()
	return func(ctx context.Context, _ []string) int {
		if code, ok := c.check("claim"); !ok {
			return code
		}
		return c.give(ctx, path, func(grant string) any {
			return api.ClaimRequest{GrantID: grant, Claim: *agent}
		}, func(w io.Writer, answer []byte) error {
			var acted api.AgentActionResponse
			err := decodeAnswer(answer, &acted)
			if err == nil {
				// The daemon says here that it did not start the work of the agent again.
				_, err = fmt.Fprintln(w, cmp.Or(acted.PhaseNotRestarted, did+"; its state is "+acted.State))
			}
			return err
		})
	}
}

// controllerStartSecret reads the secret that this controller was started with: by legion controller
// start, or by the daemon.
func controllerStartSecret() (string, error) {
	if file := os.Getenv("LEGION_CONTROLLER_SECRET_FILE"); file != "" {
		return config.ReadSecretPointer("LEGION_CONTROLLER_SECRET_FILE", file)
	}
	if file := os.Getenv("LEGION_BOOT_TOKEN_FILE"); file != "" && os.Getenv("LEGION_CONTROLLER") == "1" {
		return config.ReadSecretPointer("LEGION_BOOT_TOKEN_FILE", file)
	}
	return "", errors.New("only the project's controller gives this order: run it in the controller's session, " +
		"which names its secret in LEGION_CONTROLLER_SECRET_FILE or LEGION_BOOT_TOKEN_FILE. An operator uses `legion claims`")
}

func cancelTurnOrder(c *controllerCall) clicmd.Action {
	agent := c.agent()
	turn := c.flags.String("turn", "", "the turn to cancel; without it the daemon refuses, and names the turn that runs")
	return func(ctx context.Context, _ []string) int {
		if code, ok := c.check("claim"); !ok {
			return code
		}
		return c.give(ctx, "/legion/v1/claims/cancel-turn", func(grant string) any {
			return api.CancelTurnRequest{ClaimRequest: api.ClaimRequest{GrantID: grant, Claim: *agent}, Turn: *turn}
		}, func(w io.Writer, answer []byte) error {
			var cancel api.CancelTurnResponse
			if err := decodeAnswer(answer, &cancel); err != nil {
				return err
			}
			said := "cancelled turn %s\n"
			if !cancel.Cancelled {
				said = "turn %s does not run; nothing changed\n"
			}
			_, err := fmt.Fprintf(w, said, *turn)
			return err
		})
	}
}

func compactOrder(c *controllerCall) clicmd.Action {
	agent := c.agent()
	return func(ctx context.Context, _ []string) int {
		if code, ok := c.check("claim"); !ok {
			return code
		}
		return c.give(ctx, "/legion/v1/claims/compact", func(grant string) any {
			return api.ClaimRequest{GrantID: grant, Claim: *agent}
		}, func(w io.Writer, answer []byte) error {
			var compaction api.CompactResponse
			err := decodeAnswer(answer, &compaction)
			switch {
			case err != nil:
			case compaction.Compacted:
				_, err = fmt.Fprintln(w, "compacted the conversation")
			default:
				_, err = fmt.Fprintf(w, "not compacted: %s\n", orNone(compaction.Reason))
			}
			return err
		})
	}
}

func newConversationOrder(c *controllerCall) clicmd.Action {
	agent := c.agent()
	return func(ctx context.Context, _ []string) int {
		if code, ok := c.check("claim"); !ok {
			return code
		}
		return c.give(ctx, "/legion/v1/claims/fresh-session", func(grant string) any {
			return api.ClaimRequest{GrantID: grant, Claim: *agent}
		}, func(w io.Writer, answer []byte) error {
			var fresh api.FreshSessionResponse
			err := decodeAnswer(answer, &fresh)
			if err == nil {
				// The daemon says here that it did not start the agent again, or not the phase.
				_, err = fmt.Fprintln(w, cmp.Or(fresh.PhaseNotRestarted, "started the agent in a new conversation"))
			}
			return err
		})
	}
}

func replacePodOrder(c *controllerCall) clicmd.Action {
	issue := c.flags.String("issue", "", "the key of the issue (required)")
	return func(ctx context.Context, _ []string) int {
		if code, ok := c.check("issue"); !ok {
			return code
		}
		return c.give(ctx, "/legion/v1/issues/pod-update", func(grant string) any {
			return api.PodUpdateRequest{GrantID: grant, Issue: *issue}
		}, func(w io.Writer, answer []byte) error {
			var update api.PodUpdateResponse
			if err := decodeAnswer(answer, &update); err != nil {
				return err
			}
			said := "opened round %s: %s. Legion replaces the pod once no agent in it is in a turn or has an unfinished task, and nothing else holds the round. Work that is not pushed by then is lost with the pod's disk, unless the new pod keeps the volume\n"
			if !update.Opened {
				said = "round %s was open already: %s\n"
			}
			_, err := fmt.Fprintf(w, said, update.Round, update.Reasons)
			return err
		})
	}
}
