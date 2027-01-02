package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/cybermonklabs/legion/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/sessionmove"
	"github.com/cybermonklabs/legion/packages/envoy/internal/sessionmove/live"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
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
  --rewrite-record        Move nothing, and write the damaged record of a session
                          that has never moved anew. End each run for it first.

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
	flags.BoolVar(&command.Rewrite, "rewrite-record", false, "write a damaged record anew")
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
	if servers == "" || signInURL == "" || tokenFile == "" {
		return wrong("--servers, --sign-in-url and --token-file are required")
	}
	named, why := hubServers("--servers", servers)
	if why != "" {
		return wrong(why)
	}
	var namedNative []string
	if nativeServers != "" {
		if namedNative, why = hubServers("--native-servers", nativeServers); why != "" {
			return wrong(why)
		}
	}
	if served != "" {
		roles, err := sessionmove.ReadRoles(served)
		if err != nil {
			return wrong("--served-roles: " + err.Error())
		}
		command.Served = roles
	}
	token := natscred.ServiceFile(tokenFile, "--token-file")
	signIn, err := live.NewSignIn(signInURL, token)
	if err != nil {
		return wrong("--sign-in-url: " + err.Error())
	}
	if _, err := token.Read(); err != nil {
		return wrong(err.Error())
	}
	notReached := func(err error) int {
		result := sessionmove.NotReached(command.Session, err)
		fmt.Fprint(stdout, result.Text)
		return result.Code
	}
	hub, err := live.Open(named, token, clock.Real())
	if err != nil {
		return notReached(err)
	}
	defer hub.Close()
	newServers := hub
	if namedNative != nil {
		if newServers, err = live.OpenNewServers(namedNative, token, clock.Real()); err != nil {
			return notReached(err)
		}
		defer newServers.Close()
	}
	result := sessionmove.Mover{
		Records: hub.Records(), OldSide: hub.OldSide(), NewSide: hub.NewSide(newServers), SignIn: signIn,
		Clock: clock.Real(), NewID: id.New, Progress: stderr,
	}.Run(ctx, command)
	fmt.Fprint(stdout, result.Text)
	return result.Code
}
