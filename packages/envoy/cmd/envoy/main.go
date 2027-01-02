// Command envoy is how an agent that Legion's launcher runs uses Envoy from its shell: it finds other
// agents, writes to them, follows topics, takes a role and reads its own messages. Envoy's program beside
// the agent (envoy-agent) answers for what belongs to the agent's registration; the listener for the rest.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipherclient"
)

const (
	failed         = 1
	wrongUse       = 2
	outcomeUnknown = 75
)

type usageError struct{ text string }

func (e *usageError) Error() string { return e.text }

func usage(format string, args ...any) error { return &usageError{fmt.Sprintf(format, args...)} }

type unsureError struct{ text string }

func (e *unsureError) Error() string { return e.text }

// envoy is one call of the command.
type envoy struct {
	socket, listener string
	login            func(session string) (http.RoundTripper, error)
	in               io.Reader
	out              io.Writer
	json             bool
	patience, pause  time.Duration
	sendWait         time.Duration
}

type command struct {
	name, args, about string
	prepare           func(*flag.FlagSet) func(context.Context, *envoy, []string) error
}

var commands = []command{
	{"session list", "", "List the agents and sessions that Envoy knows.", sessionList},
	{"session view", "(SESSION | --self)", "Show one session, or this agent's own.", sessionView},
	{"session send", "SESSION --message-file PATH", "Send a message to one session.", sessionSend},
	{"topic list", "", "List the topics that this agent follows.", topicList},
	{"topic follow", "TOPIC", "Follow a topic: its messages then come into the conversation.", topicFollow},
	{"topic unfollow", "(TOPIC | --all)", "Stop following a topic.", topicUnfollow},
	{"topic publish", "TOPIC --message-file PATH", "Send a message to everybody who follows a topic.", topicPublish},
	{"role claim", "ROLE", "Take a role, also from another holder. An earlier role goes back.", roleClaim},
	{"role view", "ROLE", "Show who holds a role.", roleView},
	{"inbox view", "", "Show the last messages that came to this agent, newest first.", inboxView},
}

func main() {
	e := &envoy{
		socket: os.Getenv("ENVOY_AGENT_SOCKET"), listener: strings.TrimRight(strings.TrimSpace(os.Getenv("ENVOY_URL")), "/"),
		login: func(session string) (http.RoundTripper, error) {
			client, err := cipherclient.NewMachineClient(os.Getenv, session)
			if err != nil {
				return nil, err
			}
			return cipherclient.NewTokenTransport(client, nil), nil
		},
		in: os.Stdin, out: os.Stdout, patience: 10 * time.Second, pause: time.Second, sendWait: 2 * time.Minute,
	}
	os.Exit(e.run(context.Background(), os.Args[1:], os.Stderr))
}

func (e *envoy) run(ctx context.Context, args []string, trouble io.Writer) int {
	err := e.dispatch(ctx, args)
	var wrong *usageError
	var unsure *unsureError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &wrong):
		_, _ = fmt.Fprintln(trouble, "envoy:", wrong.text)
		return wrongUse
	case errors.As(err, &unsure):
		_, _ = fmt.Fprintln(trouble, "envoy:", unsure.text)
		return outcomeUnknown
	}
	_, _ = fmt.Fprintln(trouble, "envoy:", err)
	return failed
}

func (e *envoy) dispatch(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		_, err := io.WriteString(e.out, overview())
		return err
	}
	for _, c := range commands {
		if len(args) < 2 || args[0]+" "+args[1] != c.name {
			continue
		}
		flags := flag.NewFlagSet(c.name, flag.ContinueOnError)
		flags.SetOutput(io.Discard)
		flags.BoolVar(&e.json, "json", false, "Print the answer as JSON")
		act := c.prepare(flags)
		named, err := parse(flags, args[2:])
		if errors.Is(err, flag.ErrHelp) {
			_, err = io.WriteString(e.out, help(c, flags))
			return err
		}
		if err != nil {
			return usage("%v\n\n%s", err, help(c, flags))
		}
		return act(ctx, e, named)
	}
	return usage("there is no command %q\n\n%s", strings.Join(args[:min(2, len(args))], " "), overview())
}

// parse takes flags before and after the names, which package flag alone does not.
func parse(flags *flag.FlagSet, args []string) ([]string, error) {
	var named []string
	for {
		if err := flags.Parse(args); err != nil {
			return nil, err
		}
		if flags.NArg() == 0 {
			return named, nil
		}
		named, args = append(named, flags.Arg(0)), flags.Args()[1:]
	}
}

func overview() string {
	var text strings.Builder
	text.WriteString("Usage: envoy <command> [flags]\n\nUse Envoy from the shell of an agent: other agents, topics, roles and your own messages.\n\nCommands:\n")
	for _, c := range commands {
		fmt.Fprintf(&text, "  %-16s%s\n", c.name, c.about)
	}
	text.WriteString("\n`envoy <command> --help` shows the flags. With --json every command prints one JSON value.\nTo reach a person, use `dispatch`.\n")
	return text.String()
}

func help(c command, flags *flag.FlagSet) string {
	var text strings.Builder
	fmt.Fprintf(&text, "Usage: envoy %s\n\n%s\n\nFlags:\n", strings.TrimSpace(c.name+" "+c.args+" [flags]"), c.about)
	flags.VisitAll(func(f *flag.Flag) {
		value, about := flag.UnquoteUsage(f)
		fmt.Fprintf(&text, "  %-26s%s\n", strings.TrimSpace("--"+f.Name+" "+value), about)
	})
	return text.String()
}

func one(args []string, what string) (string, error) {
	if len(args) != 1 || args[0] == "" {
		return "", usage("name one %s", what)
	}
	return args[0], nil
}

func none(args []string) error {
	if len(args) > 0 {
		return usage("%q is one word too many", args[0])
	}
	return nil
}
