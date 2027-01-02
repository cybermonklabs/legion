package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/internal/sessionmove/live"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
)

const repairUsage = `usage: envoy-admin session repair <session> [flags]
       envoy-admin session repair --all [flags]
  --servers <urls>        The hub's NATS URLs, comma-separated (required).
  --sign-in-url <url>     The sign-in service's URL (required).
  --token-file <path>     The platform identity token of this tool, for the hub
                          and the sign-in service, as session move takes it
                          (required).
  --operator-token-file <path>
                          The operator's platform identity token, for the
                          sign-in service: only the operator gives a path a new
                          link (required).
  --native-servers <urls> The NATS URLs of the native path, where it has servers
                          of its own.
  --served-roles <roles>  The roles that the role service serves, comma-separated,
                          or all. A move that has not ended and whose session
                          holds another role stays open.
  --old-path-ended        The stack has ended the listener's path.
  --at-path <path>        The session's path, legacy or native, when somebody
                          decided on this repair. It needs --at-link-sha256.
  --at-link-sha256 <sum>  The SHA-256 of the link of that path, as 64 lower-case
                          hexadecimal characters. The run replaces no other
                          link, and ends with not_as_listed and writes nothing
                          where the path or its link is another one by now.
  --check                 Write nothing, and say what the command would do.
  --all                   Each session that has a record of a move, a list in the
                          log or a changed path.
  --without <session>     With --all: set a session aside. Its record then says
                          unknown, also where it is in order, and neither side
                          serves it. Give the flag once for each.

It repairs a session whose record of a move is damaged, is missing, says unknown
or is behind the sign-in service. Afterwards the side serves the session that the
sign-in service names, and its agent keeps its conversation. It names no side and
has no flag that forces one. It goes on with a move that is open, and never turns
one back. End each other run for the session first.
With --all it does so for every session that needs it. While the sign-in service
is in the mode after a restore, --all gives each moved session its path again and
repairs no record. Then let sessions sign in, and run the same command again.
A run that was stopped goes on when the same command runs again. Progress goes to
stderr, and the result to stdout. The guide deploy/session-move.md says when to
use it.
Exit codes: 0 in order or repaired, 1 refused, 2 usage, 75 run the same command
again.
`

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

type sessionList []string

func (l *sessionList) String() string { return strings.Join(*l, ",") }

func (l *sessionList) Set(session string) error {
	if !native.ValidNativeSessionID(session) {
		return errors.New("it names no session")
	}
	*l = append(*l, session)
	return nil
}

func repair(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	wrong := func(message string) int {
		fmt.Fprintf(stderr, "envoy-admin: %s\n%s", message, repairUsage)
		return sessionmove.ExitUsage
	}
	flags := flag.NewFlagSet("envoy-admin session repair", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var command sessionmove.Repair
	var all bool
	var without sessionList
	var servers, nativeServers, signInURL, tokenFile, operatorFile, served, atPath string
	flags.StringVar(&servers, "servers", "", "the hub's NATS URLs")
	flags.StringVar(&nativeServers, "native-servers", "", "the NATS URLs of the native path's own servers")
	flags.StringVar(&signInURL, "sign-in-url", "", "the sign-in service's URL")
	flags.StringVar(&tokenFile, "token-file", "", "this tool's token file")
	flags.StringVar(&operatorFile, "operator-token-file", "", "the operator's token file")
	flags.StringVar(&served, "served-roles", "", "the roles that the role service serves")
	flags.BoolVar(&command.OldPathEnded, "old-path-ended", false, "the stack has ended the listener's path")
	flags.StringVar(&atPath, "at-path", "", "the path that the session had")
	flags.StringVar(&command.AtLinkSHA256, "at-link-sha256", "", "the SHA-256 of the link of that path")
	flags.BoolVar(&command.Check, "check", false, "write nothing")
	flags.BoolVar(&all, "all", false, "every session")
	flags.Var(&without, "without", "a session that is set aside")
	session, args := leadingSession(args)
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, repairUsage)
			return sessionmove.ExitDone
		}
		return wrong("a flag or its value cannot be read")
	}
	var why string
	switch {
	case !all && without != nil:
		return wrong("--without is for --all alone")
	case !all:
		command.Session, why = namedSession(flags, session)
	case session != "" || flags.NArg() != 0:
		why = "--all takes no session"
	default:
		why = emptyFlag(flags)
	}
	if why != "" {
		return wrong(why)
	}
	command.AtPath = native.Side(atPath)
	switch isListed := atPath != "" || command.AtLinkSHA256 != ""; {
	case isListed && (all || atPath == "" || command.AtLinkSHA256 == ""):
		return wrong("--at-path and --at-link-sha256 are for one session, and only both together")
	case isListed && (command.AtPath != native.SideLegacy && command.AtPath != native.SideNative || !sha256Hex.MatchString(command.AtLinkSHA256)):
		return wrong("--at-path takes legacy or native, and --at-link-sha256 takes 64 lower-case hexadecimal characters")
	}
	if served != "" {
		roles, err := sessionmove.ReadRoles(served)
		if err != nil {
			return wrong("--served-roles: " + err.Error())
		}
		command.Served = roles
	}
	if operatorFile == "" {
		return wrong("--operator-token-file is required")
	}
	sides, why := namedSides(servers, nativeServers, signInURL, tokenFile)
	if why != "" {
		return wrong(why)
	}
	operatorToken := natscred.ServiceFile(operatorFile, "--operator-token-file")
	operator, err := live.NewOperator(signInURL, operatorToken)
	if err != nil {
		return wrong("--sign-in-url: " + err.Error())
	}
	if _, err := operatorToken.Read(); err != nil {
		return wrong(err.Error())
	}
	mover, hangUp, err := sides.open()
	if err != nil {
		result := sessionmove.NotReached(command.Session, err)
		fmt.Fprint(stdout, result.Text)
		return result.Code
	}
	defer hangUp()
	mover.Operator, mover.Progress = operator, stderr
	var result sessionmove.Result
	if all {
		result = mover.RepairAll(ctx, sessionmove.RepairAll{Served: command.Served, OldPathEnded: command.OldPathEnded, Check: command.Check, Without: without})
	} else {
		result = mover.Repair(ctx, command)
	}
	fmt.Fprint(stdout, result.Text)
	return result.Code
}
