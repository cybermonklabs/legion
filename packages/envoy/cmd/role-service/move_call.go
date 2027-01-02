package main

import (
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/movecheck"
	"github.com/sjawhar/envoy/internal/roleservice/server"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	ownURLsSetting       = "NATIVE_NATS_URLS"
	logServersSetting    = "NATS_SERVER_ADDRESSES"
	ownServersSetting    = "NATIVE_NATS_SERVER_ADDRESSES"
	noServersOfItsOwn    = "none"
	dispatchSetting      = "ENVOY_DISPATCH_IDENTITY"
	noDispatch           = "none"
	leaveFileVersion     = 1
	nobodyKnowsTheSender = "sender unknown"
)

// moveCall is what one call of move asks for. Log are the servers of the notification log, and own the role service's own
// ones, none where the stack has one set. Dispatch is the name under which Dispatch signs in at the role service, and empty
// where the stack has none.
type moveCall struct {
	group     string
	goal      rolelease.Side
	isStatus  bool
	firstGone bool
	leaveFile string
	confirmed map[string]bool

	leave       []string
	key         []byte
	log, own    []movecheck.Server
	dispatch    string
	values      server.Values
	environment func(name string) (string, bool)
}

// confirmations are the conditions that no server shows. Each is an argument of its own, so that whoever reads the call reads
// what it promises.
var confirmations = []struct{ name, promise string }{
	{"confirm-login-level-4", "the login level of the stack's NATS servers is 4 or higher"},
	{"confirm-refuse-by-holder", "each replica of the role service takes a refuse from a listener only while the role's holder claimed it through a listener"},
	{"confirm-tokens-540-seconds", "an access token of this stack lives for 540 seconds at most"},
}

func readMoveArguments(args []string, stdout io.Writer) (moveCall, error) {
	flags := flag.NewFlagSet(name+" "+moveGroup, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	group := flags.String("group", "", "the `group` that moves: small or rest")
	goal := flags.String("to", "", "the `side` that serves the group afterwards: service, or listener for the way back")
	status := flags.Bool("status", false, "print how the group stands, and write nothing; takes --group and nothing else")
	leave := flags.String("leave", "", "the `file` with the copies that no server can read and that stay behind on the way back; an earlier run printed its content")
	firstGone := flags.Bool("first-store-gone", false, "the store "+bus.RoleGroupsBucket+" is lost for good: end the move that is under way by the other one, and begin none")
	given := map[string]*bool{}
	for _, c := range confirmations {
		given[c.name] = flags.Bool(c.name, false, "with --to=service: "+c.promise)
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintf(stdout, "usage: %[1]s %[2]s --group=small|rest --to=service|listener [flags]\n       %[1]s %[2]s --group=small|rest --status\n\nMove a group of roles between the listeners and the role service, or end a move that is not finished: the same call goes on from there.\nIts last line says how it ended. The guide has every setting and every exit code.\n\n", name, moveGroup)
			flags.SetOutput(stdout)
			flags.PrintDefaults()
		}
		return moveCall{}, err
	}
	call := moveCall{goal: rolelease.Side(*goal), isStatus: *status, firstGone: *firstGone, leaveFile: *leave, confirmed: map[string]bool{}}
	for name, isGiven := range given {
		call.confirmed[name] = *isGiven
	}
	switch *group {
	case "small":
		call.group = bus.RoleGroupSmall
	case "rest":
		call.group = bus.RoleGroupRest
	default:
		return moveCall{}, fmt.Errorf("--group is small or rest, not %q", *group)
	}
	isKnown := call.goal == rolelease.SideListener || call.goal == rolelease.SideService
	switch {
	case flags.NArg() > 0:
		return call, fmt.Errorf("unexpected argument %q", flags.Arg(0))
	case call.isStatus && flags.NFlag() > 2:
		return call, errors.New("--status takes --group and nothing else")
	case !call.isStatus && !isKnown:
		return call, fmt.Errorf("--to is service or listener, not %q", *goal)
	case *leave != "" && call.goal != rolelease.SideListener:
		return call, errors.New("--leave is for the way back alone: it needs --to=listener")
	}
	return call, nil
}

// unconfirmed are the confirmations that this call lacks for a move to the role service. Without the first store it begins none.
func (c moveCall) unconfirmed() []string {
	if c.firstGone || c.goal != rolelease.SideService {
		return nil
	}
	var missing []string
	for _, needed := range confirmations {
		if !c.confirmed[needed.name] {
			missing = append(missing, fmt.Sprintf("--%s is missing. It says that %s", needed.name, needed.promise))
		}
	}
	return missing
}

// withSettings adds what the environment and the files say.
func (c moveCall) withSettings(environ []string) (moveCall, error) {
	set := map[string]string{}
	for _, entry := range environ {
		name, value, _ := strings.Cut(entry, "=")
		set[name] = value
	}
	c.environment = func(name string) (string, bool) {
		value, isSet := set[name]
		return value, isSet
	}
	var err error
	if c.values, err = server.ReadSettings(environ); err != nil {
		return c, err
	}
	if c.log, err = readServers(logServersSetting, set[logServersSetting]); err != nil {
		return c, err
	}
	switch own, hasOwn := set[ownServersSetting], set[ownURLsSetting] != ""; {
	case own == "":
		return c, fmt.Errorf("%s is required, and is %s on a stack with one set of servers", ownServersSetting, noServersOfItsOwn)
	case (own != noServersOfItsOwn) != hasOwn:
		return c, fmt.Errorf("%s and %s contradict each other: one says that the role service has servers of its own, and the other that it has none", ownServersSetting, ownURLsSetting)
	case hasOwn:
		if c.own, err = readServers(ownServersSetting, own); err != nil {
			return c, err
		}
	}
	for _, server := range c.own {
		if slices.ContainsFunc(c.log, func(s movecheck.Server) bool { return s.Name == server.Name || s.Address == server.Address }) {
			return c, fmt.Errorf("%s and %s both hold %s=%s", logServersSetting, ownServersSetting, server.Name, server.Address)
		}
	}
	switch c.dispatch = set[dispatchSetting]; {
	case c.dispatch == "":
		return c, fmt.Errorf("%s is required, and is %s on a stack without a Dispatch", dispatchSetting, noDispatch)
	case c.dispatch == noDispatch:
		c.dispatch = ""
	default:
		if _, err := native.RoleServiceDispatchScope(c.dispatch); err != nil || strings.ContainsAny(c.dispatch, "/,") {
			return c, fmt.Errorf("%s: %q is not the <machine id> of an entry dispatch/<machine id>/*=<account> of BROKER_NATS_SERVICES", dispatchSetting, c.dispatch)
		}
	}
	if c.isStatus {
		return c, nil
	}
	key, err := bus.LoadMessageIDKey(c.environment)
	switch {
	case err != nil:
		return c, err
	case key == nil:
		return c, fmt.Errorf("%s is required", bus.MessageIDKeyFileEnvVar)
	}
	c.key = key.Bytes()
	if c.leaveFile != "" {
		c.leave, err = c.readLeaveFile()
	}
	return c, err
}

func readServers(setting, text string) ([]movecheck.Server, error) {
	if text == "" {
		return nil, fmt.Errorf("%s is required", setting)
	}
	var servers []movecheck.Server
	for i, entry := range strings.Split(text, ",") {
		name, address, _ := strings.Cut(strings.TrimSpace(entry), "=")
		host, port, err := net.SplitHostPort(address)
		if err != nil || name == "" || host == "" || port == "" {
			return nil, fmt.Errorf("%s entry %d: want <server name>=<host>:<port>", setting, i+1)
		}
		if slices.ContainsFunc(servers, func(s movecheck.Server) bool { return s.Name == name || s.Address == address }) {
			return nil, fmt.Errorf("%s entry %d: another entry has its name or its address", setting, i+1)
		}
		servers = append(servers, movecheck.Server{Name: name, Address: address})
	}
	return servers, nil
}

// leaveFile is what the command prints for a person, and what a person hands back. Servers are those with the streams of role
// mail, so that the file of another stack is none of this one.
type leaveFile struct {
	Version int         `json:"role_move_leave"`
	Group   string      `json:"group"`
	Servers []string    `json:"servers"`
	Copies  []leaveCopy `json:"copies"`
}

type leaveCopy struct {
	Copy    string `json:"copy"`
	Role    string `json:"role"`
	Message string `json:"message"`
	Sender  string `json:"sender"`
}

func (c moveCall) newLeaveFile(copies []leaveCopy) leaveFile {
	file := leaveFile{Version: leaveFileVersion, Group: groupWord(c.group), Copies: copies}
	servers := c.own
	if len(servers) == 0 {
		servers = c.log
	}
	for _, server := range servers {
		file.Servers = append(file.Servers, server.Name)
	}
	slices.Sort(file.Servers)
	return file
}

func (c moveCall) readLeaveFile() ([]string, error) {
	text, err := os.ReadFile(c.leaveFile)
	if err != nil {
		return nil, fmt.Errorf("--leave: %w", err)
	}
	var file leaveFile
	if err := json.Unmarshal(text, &file, json.RejectUnknownMembers(true)); err != nil {
		return nil, fmt.Errorf("--leave: %s is not the whole line that an earlier run printed: %w", c.leaveFile, err)
	}
	switch want := c.newLeaveFile(nil); {
	case file.Version != want.Version || len(file.Copies) == 0:
		return nil, fmt.Errorf("--leave: %s is no list of copies that this release printed", c.leaveFile)
	case file.Group != want.Group || !slices.Equal(file.Servers, want.Servers):
		return nil, fmt.Errorf("--leave: %s is for the group %s on the servers %s, and this call is for the group %s on %s",
			c.leaveFile, file.Group, strings.Join(file.Servers, ", "), want.Group, strings.Join(want.Servers, ", "))
	}
	var leave []string
	for _, kept := range file.Copies {
		leave = append(leave, kept.Copy)
	}
	return leave, nil
}

func groupWord(key string) string {
	switch key {
	case bus.RoleGroupSmall:
		return "small"
	case bus.RoleGroupRest:
		return "rest"
	}
	return "unknown"
}
