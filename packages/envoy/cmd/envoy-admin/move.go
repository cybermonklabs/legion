package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/internal/sessionmove/live"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
)

const moveUsage = `usage: envoy-admin session move <session> --to native|legacy [flags]
  --to native|legacy      The path that shall serve the session (required).
  --servers <urls>        The hub's NATS URLs, comma-separated (required).
  --sign-in-url <url>     The sign-in service's URL (required).
  --token-file <path>     The platform identity token of this tool, for the hub
                          and the sign-in service (required).
  --served-roles <roles>  The roles that the role service serves, comma-separated,
                          or all. A session that holds another role stays.
                          For --to native alone.
  --native-servers <urls> The NATS URLs of the native path, where it has servers
                          of its own. For --to legacy alone.
  --without-stores        Go back though only the log of the native path can be
                          read. For --to legacy alone.
  --check                 Write nothing, and say what stands against the move.

Nobody serves the session while its move is open, and its mail is kept. On the
way back, a program that is still connected to the native path is served until
its logins end. A move that was stopped goes on when the same command runs again.
Progress goes to stderr, and the result to stdout.
Before --to legacy, every listener must run the release that can take a session
back. The guide deploy/session-move.md says what else must run.
Exit codes: 0 done, 1 refused, given up or went back, 2 usage, 75 still open.
`

func move(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	wrong := func(message string) int {
		fmt.Fprintf(stderr, "envoy-admin: %s\n%s", message, moveUsage)
		return sessionmove.ExitUsage
	}
	flags := flag.NewFlagSet("envoy-admin session move", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var command sessionmove.Command
	var to, servers, nativeServers, signInURL, tokenFile, served string
	flags.StringVar(&to, "to", "", "the path that shall serve the session")
	flags.StringVar(&servers, "servers", "", "the hub's NATS URLs")
	flags.StringVar(&nativeServers, "native-servers", "", "the NATS URLs of the native path's own servers")
	flags.StringVar(&signInURL, "sign-in-url", "", "the sign-in service's URL")
	flags.StringVar(&tokenFile, "token-file", "", "this tool's token file")
	flags.StringVar(&served, "served-roles", "", "the roles that the role service serves")
	flags.BoolVar(&command.Check, "check", false, "write nothing")
	flags.BoolVar(&command.WithoutStores, "without-stores", false, "go back though only the log can be read")
	session, args := leadingSession(args)
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, moveUsage)
			return sessionmove.ExitDone
		}
		return wrong("a flag or its value cannot be read")
	}
	var why string
	if command.Session, why = namedSession(flags, session); why != "" {
		return wrong(why)
	}
	switch command.To = native.Side(to); {
	case command.To != native.SideNative && command.To != native.SideLegacy:
		return wrong("--to native or --to legacy is required")
	case command.To == native.SideNative && (nativeServers != "" || command.WithoutStores):
		return wrong("--native-servers and --without-stores are for --to legacy alone")
	case command.To == native.SideLegacy && served != "":
		return wrong("--served-roles is for --to native alone")
	}
	if served != "" {
		roles, err := sessionmove.ReadRoles(served)
		if err != nil {
			return wrong("--served-roles: " + err.Error())
		}
		command.Served = roles
	}
	sides, why := namedSides(servers, nativeServers, signInURL, tokenFile)
	if why != "" {
		return wrong(why)
	}
	mover, hangUp, err := sides.open()
	if err != nil {
		result := sessionmove.NotReached(command.Session, err)
		fmt.Fprint(stdout, result.Text)
		return result.Code
	}
	defer hangUp()
	mover.Progress = stderr
	result := mover.Run(ctx, command)
	fmt.Fprint(stdout, result.Text)
	return result.Code
}

type moveSides struct {
	servers, nativeServers []string
	token                  natscred.TokenReader
	signIn                 sessionmove.SignIn
}

func namedSides(servers, nativeServers, signInURL, tokenFile string) (sides moveSides, why string) {
	if servers == "" || signInURL == "" || tokenFile == "" {
		return sides, "--servers, --sign-in-url and --token-file are required"
	}
	if sides.servers, why = hubServers("--servers", servers); why != "" {
		return sides, why
	}
	if nativeServers != "" {
		if sides.nativeServers, why = hubServers("--native-servers", nativeServers); why != "" {
			return sides, why
		}
	}
	sides.token = natscred.ServiceFile(tokenFile, "--token-file")
	var err error
	if sides.signIn, err = live.NewSignIn(signInURL, sides.token); err != nil {
		return sides, "--sign-in-url: " + err.Error()
	}
	if _, err := sides.token.Read(); err != nil {
		return sides, err.Error()
	}
	return sides, ""
}

func (s moveSides) open() (mover sessionmove.Mover, hangUp func(), err error) {
	hub, err := live.Open(s.servers, s.token, clock.Real())
	if err != nil {
		return mover, nil, err
	}
	newServers, hangUp := hub, hub.Close
	if s.nativeServers != nil {
		if newServers, err = live.OpenNewServers(s.nativeServers, s.token, clock.Real()); err != nil {
			hub.Close()
			return mover, nil, err
		}
		hangUp = func() { newServers.Close(); hub.Close() }
	}
	return sessionmove.Mover{
		Records: hub.Records(), OldSide: hub.OldSide(), NewSide: hub.NewSide(newServers), SignIn: s.signIn, Clock: clock.Real(), NewID: id.New,
	}, hangUp, nil
}
