package dispatchtool

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

type command struct {
	refusal []string
	flags   map[string]string
	closed  bool
	noArgs  bool
}

const (
	processReason    = "starts the caller-named command as a host process outside Codex's sandbox"
	socketReason     = "creates a unix socket on the host at the caller-named --socket path"
	signInReason     = "replaces the machine's shared device sign-in at the secrets broker for every session on this host"
	loginFileReason  = "replaces the shared device-login file (AGENT_SECRETS_DEVICE_LOGIN_FILE or ~/.config/legion/device-login.json) with a new sign-in"
	credentialReason = "prints this machine's live Envoy credential, which the tool's answer would carry into the model's context"
	daemonReason     = "signs its request to the Legion daemon with the key of a process that Legion started, and an agent that Legion started runs it in its shell"
	retiredReason    = "is gone, and its new form is a write through dispatch api, which this tool refuses, so a Codex session cannot do its job"

	apiWriteReason  = "it can send a write whose body names another session as actor; use the named dispatch command for writes, or omit --method to send a GET"
	jobResultReason = "it records a CI job result outside the calling session; omit --project to record an issue check result as this session"
)

var (
	sessionCommand = command{}
	openGroup      = command{}
	closedGroup    = command{closed: true}
	proxyCommand   = command{refusal: []string{processReason, socketReason}}
	loginCommand   = command{refusal: []string{signInReason, loginFileReason}}
	secretCommand  = command{refusal: []string{credentialReason}}
	daemonCommand  = command{refusal: []string{daemonReason}}
	retiredWrite   = command{refusal: []string{retiredReason}}
	apiCommand     = command{flags: map[string]string{"--method": apiWriteReason, "--method-file": apiWriteReason}}
	resultCommand  = command{flags: map[string]string{"--project": jobResultReason, "--project-file": jobResultReason}}
)

var commands = map[string]command{
	"agent":            openGroup,
	"answer":           openGroup,
	"api":              apiCommand,
	"approval-request": openGroup,
	"architecture":     openGroup,
	"artifact":         openGroup,
	"ask":              openGroup,
	"auth":             closedGroup,
	"auth login":       loginCommand,
	"auth view":        sessionCommand,
	"check":            openGroup,
	"comment":          openGroup,
	"deploy":           openGroup,
	"follower":         openGroup,
	"handoff":          openGroup,
	"inbox":            openGroup,
	"issue":            openGroup,
	"issue close":      daemonCommand,
	"limit":            openGroup,
	"merge-bot":        openGroup,
	"plan":             closedGroup,
	"plan register":    daemonCommand,
	"priority":         openGroup,
	"project":          openGroup,
	"read":             sessionCommand,
	"related":          sessionCommand,
	"report":           sessionCommand,
	"result":           resultCommand,
	"result record":    resultCommand,
	"route":            openGroup,
	"search":           sessionCommand,
	"setting":          openGroup,
	"statement":        openGroup,
	"step":             openGroup,
	"task":             closedGroup,
	"task report":      sessionCommand,
	"task start":       {noArgs: true},
	"task take":        daemonCommand,
	"task wait":        sessionCommand,

	"envoy-credential": secretCommand,
	"envoy-request":    secretCommand,
	"login":            loginCommand,
	"proxy":            proxyCommand,

	"constraint":        retiredWrite,
	"finding":           retiredWrite,
	"lens":              retiredWrite,
	"pointer":           retiredWrite,
	"premortem-convert": retiredWrite,
	"risk":              retiredWrite,
	"settle":            retiredWrite,
	"state":             retiredWrite,

	"plan-register": daemonCommand,
	"request-close": daemonCommand,

	"accept-suggestion":   sessionCommand,
	"answers":             sessionCommand,
	"architecture-source": sessionCommand,
	"architecture-sync":   sessionCommand,
	"artifact-delete":     sessionCommand,
	"artifact-rename":     sessionCommand,
	"artifact-restore":    sessionCommand,
	"claim":               sessionCommand,
	"config":              sessionCommand,
	"constraints":         sessionCommand,
	"declare-wait":        sessionCommand,
	"delete-comment":      sessionCommand,
	"delete-message":      sessionCommand,
	"delivery-rank":       sessionCommand,
	"deploys":             sessionCommand,
	"doc-edit":            sessionCommand,
	"doc-read":            sessionCommand,
	"edit-ask":            sessionCommand,
	"edit-comment":        sessionCommand,
	"edit-message":        sessionCommand,
	"follow":              sessionCommand,
	"followers":           sessionCommand,
	"handoff-read":        sessionCommand,
	"handoff-write":       sessionCommand,
	"issue-update":        sessionCommand,
	"issues":              sessionCommand,
	"lenses":              sessionCommand,
	"limits":              sessionCommand,
	"merge-bot-shadow":    sessionCommand,
	"merge-bot-staging":   sessionCommand,
	"message":             sessionCommand,
	"milestone":           sessionCommand,
	"next-issue":          sessionCommand,
	"open-asks":           sessionCommand,
	"parent-approve":      sessionCommand,
	"plan-approve":        sessionCommand,
	"plans":               sessionCommand,
	"priorities":          sessionCommand,
	"projects":            sessionCommand,
	"proposed":            sessionCommand,
	"reject-suggestion":   sessionCommand,
	"reopen-comment":      sessionCommand,
	"request-approval":    sessionCommand,
	"requirement":         sessionCommand,
	"resolve-ask":         sessionCommand,
	"resolve-comment":     sessionCommand,
	"results":             sessionCommand,
	"review":              sessionCommand,
	"send-to-agent":       sessionCommand,
	"spec-form":           sessionCommand,
	"spec-source":         sessionCommand,
	"start-state":         sessionCommand,
	"start-task":          sessionCommand,
	"steps":               sessionCommand,
	"suggest":             sessionCommand,
	"unfollow":            sessionCommand,
	"whoami":              sessionCommand,
}

func refusal(args []string) string {
	if len(args) == 0 {
		return ""
	}
	first := args[0]
	switch {
	case first == "--help" || first == "-h" || first == "help":
		return ""
	case first == "--version" && len(args) == 1:
		return ""
	case strings.ContainsFunc(first, unicode.IsSpace):
		return "dispatch: pass each word of the subcommand as a separate element instead of " + strconv.Quote(first)
	case !isWord(first):
		return unsupported(first)
	}
	path, entry, words := "", command{}, 0
	for n := 1; n <= len(args) && isWord(args[n-1]) && !strings.ContainsFunc(args[n-1], unicode.IsSpace); n++ {
		if found, ok := commands[strings.Join(args[:n], " ")]; ok {
			path, entry, words = strings.Join(args[:n], " "), found, n
		}
	}
	if words == 0 {
		return unsupported(first)
	}
	return entry.check(path, args[words:])
}

func (c command) check(path string, rest []string) string {
	if len(c.refusal) > 0 {
		return fmt.Sprintf("dispatch: subcommand %s is not allowed through Codex's dispatch tool because it %s", strconv.Quote(path), strings.Join(c.refusal, "; and it "))
	}
	if c.noArgs && len(rest) > 0 {
		return "dispatch: " + path + " does not accept extra arguments"
	}
	group := c.closed || hasChildren(path)
	if group && len(rest) > 0 && isWord(rest[0]) {
		if c.closed {
			return unsupported(path + " " + rest[0])
		}
		return ""
	}
	for _, token := range rest {
		if !strings.HasPrefix(token, "--") {
			continue
		}
		flag, _, _ := strings.Cut(token, "=")
		if reason, ok := c.flags[flag]; ok {
			return fmt.Sprintf("dispatch: %s %s is not allowed through Codex's dispatch tool because %s", path, flag, reason)
		}
	}
	if !group {
		return ""
	}
	for i, token := range rest {
		if token == "--" {
			break
		}
		if !isWord(token) {
			continue
		}
		child := path + " " + token
		entry, ok := commands[child]
		if !ok {
			if c.closed {
				return unsupported(child)
			}
			continue
		}
		if refused := entry.check(child, append(rest[:i:i], rest[i+1:]...)); refused != "" {
			return refused
		}
	}
	return ""
}

func hasChildren(path string) bool {
	for other := range commands {
		if strings.HasPrefix(other, path+" ") {
			return true
		}
	}
	return false
}

func unsupported(subcommand string) string {
	return fmt.Sprintf("dispatch: subcommand %s is not supported by Codex's dispatch tool. dispatch --help lists CLI commands, not this tool's allowed list; proxy serve and auth login require a terminal", strconv.Quote(subcommand))
}

func isWord(token string) bool { return token != "" && !strings.HasPrefix(token, "-") }
