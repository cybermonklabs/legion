package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/cipher/leasetime"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/backends"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/tlstimeout"
)

const (
	exitUsageError   = 2   // usage error: a flag, argument, token file, or required environment value is invalid
	exitPending      = 75  // request still waiting for a person or for the model judge, or its status could not be read when --wait ran out
	exitRenewRefused = 76  // renew reached a refusal in terminalRenewal; the worker shim must not restart it
	exitDenied       = 77  // request denied
	exitGrantMissing = 78  // explicit grant is no longer usable
	exitCannotRun    = 126 // register --exec command exists but could not run
	exitNotFound     = 127 // register --exec command was not found
	exitHangup       = 129 // secret prompt received SIGHUP
	exitInterrupted  = 130 // secret prompt received SIGINT
	exitQuit         = 131 // secret prompt received SIGQUIT
	exitTerminated   = 143 // secret prompt received SIGTERM
)

type command struct {
	name     string
	synopsis string
	summary  string
}

var commands = []command{
	{"result-grant", "agent-secrets result-grant -- COMMAND [ARGS...]", "Prove a GitHub workflow run and run COMMAND with a results-only proxy placeholder.\nThe broker alone holds the access token and signing key; the command receives neither."},
	{"github-session", "agent-secrets github-session --runtime-dir DIR --profile NAME --target OWNER/REPO --ready-fd FD",
		"Serve the read-only GitHub CLI pilot over a private Unix socket until stdin closes.\nWrite ready to FD once the socket and configuration are usable and the grant is live. GitHub is first\nasked for the token at the first call, which is refused for a repository the App does not reach."},
	{"keygen", "agent-secrets keygen --out <dir>",
		"Write a new signing key to <dir>/key.pem and print its thumbprint. A box's launcher runs it\ninside the box before enrolling it."},
	{"enroll", "agent-secrets enroll --helper --runtime-id <id> --thumbprint <tp> [--session-id <id>] [--projects <keys>] | --pod [--service <name>] [--pod-token-file <file>] [--out <dir>] [--projects <keys>]",
		"Enroll a session key a launcher holds (a box's) through this machine's agent-secrets-helper,\nor, with --pod, enroll this Kubernetes pod itself, for the broker-side service --service\nnames, or, with no --service, as a person's pod, which acts for the person its owner label\nnames: a pod proves who it is with the projected service-account token its own kubelet\nmounts (--pod-token-file, default " + defaultPodTokenFile + ").\nEach writes the enrollment id to AGENT_SECRETS_KEY_DIR/enrollment and prints it, alone, on\nstdout. --pod also writes key.pem there, reusing the one already in --out: a re-run keeps\nthat key's enrollment and renews its lease, and runs on one directory take turns. A pod keeps\nits own lease alive with the command --pod prints, which names the key directory because renew\nreads AGENT_SECRETS_KEY_DIR and never --out:\n`AGENT_SECRETS_KEY_DIR=<dir> agent-secrets renew --pod-token-file <file>`.\nWith --projects (default AGENT_SECRETS_PROJECTS), the box's session, or a person's pod, names\nthe Dispatch projects it works on, as register does; a service's pod names none."},
	{"unenroll", "agent-secrets unenroll --helper --enrollment <id>",
		"End an enrollment `enroll --helper` made, through this machine's agent-secrets-helper."},
	{"machine login", "agent-secrets machine login",
		"Log this machine in: print the confirmation code its operator types into Dispatch, then wait\nfor the decision (exit 0 once approved, 1 when denied or expired)."},
	{"machine login-status", "agent-secrets machine login-status",
		"Print \"issued\" and exit 0 while this machine's helper holds a launcher credential; otherwise\nprint the last login's state and exit 1."},
	{"machine list", "agent-secrets machine list [--json]",
		"List your own machines' logins, and the logins of your pods (pods whose Kubernetes account the\nbroker's BROKER_POD_OPERATORS maps to you), that can still reach a secret, under this machine's\nlogin: each one's id, host, who approved it, when it was issued and expires, and whether it\nhas expired with sessions still running. Dispatch's machine-login page lists the same, and\nevery service's login beside them."},
	{"machine revoke", "agent-secrets machine revoke <credential_id>",
		"End one of your own machines' logins, or a login of one of your pods, under this machine's\nlogin, as Dispatch's machine-login page does: it enrolls nothing more, and every session it\nenrolled ends. Revoking this machine's own login ends this machine's broker access too."},
	{"grant list", "agent-secrets grant list [--json]",
		"List your live grants under this machine's login: each grant, on any session, whose\nrecorded approver is you or a group that lists you, and each grant of a session that acts\nfor you now. No other grant is listed, so a grant that records \"anyone\" or no approver is\nlisted only while a session that acts for you holds it. Each row gives the grant's id,\nsecrets, how it was granted, who approved it, who decided it (the model judge for a grant\nit approved), its session and operator, and when it expires. Dispatch's Live grants page\nlists the same. grant revoke takes a grant's id, whether or not this list shows it."},
	{"grant revoke", "agent-secrets grant revoke <grant_id>",
		"End a grant. From your own shell, end it as its operator or approver under this machine's\nlogin. Ending an automatic grant this way also makes its session ask for those secrets\nagain. Inside a session, end a grant as `revoke` does. A grant outside the calling\nsession returns NOT_YOURS. A grant of a private project the caller cannot see returns\nNOT_FOUND."},
	{"container set", "agent-secrets container set <kind>.<you> [--tier agent|human] [--json]",
		"Store one of your own credentials in your container, from your own shell outside every\nagent session, under this machine's login: the broker writes it with its own store\ncredential, with you as its owner, and serves it to your sessions and pods by its kind.\n<you> is the part of your email before its @; the broker's settings list the kinds it\ndeclares. Give the value on standard input, or type it at the prompt. --tier picks one of\nthe tiers the kind offers; with none, the kind's first."},
	{"login", "agent-secrets login [--approve]",
		"Sign in on this machine as yourself: print the code to type in at Google, then record the\nsign-in at the secrets broker, which binds it to a box key this machine makes. Every session\nof yours on this machine then acts as you. A second person signs in beside you, and\nAGENT_SECRETS_PERSON then says which of you a session acts for.\nWith --approve, request Dispatch's approve scope for this sign-in. The command prints the\nDispatch page, a confirmation code, and a short box-key thumbprint. Sign in to Dispatch in\nyour browser to decide. Confirm only if the box key on the page matches the one printed."},
	{"register", "agent-secrets register [--wait SECONDS] [--session-id ID] [--projects KEYS] [--exec -- COMMAND [ARGS...]]",
		"Register a machine session with agent-secrets-helper. With --exec, register this process and\nrun COMMAND as this same process, so it and everything it starts are that session. Without\n--exec, name the session this process runs inside, or else the session launcher (omp) above\nit, never this process, which ends with the command; with neither, exit 1 and say to relaunch\nunder --exec. With --session-id, the session keeps one broker identity — and the requests and\ngrants bound to it — across a restart of the helper or of the machine, rather than enrolling\nafresh as a new pid; run it again with the id from inside a session that could not name one\nat launch. With --projects (default AGENT_SECRETS_PROJECTS), the session names the Dispatch\nprojects it works on, fixed at its first register."},
	{"identity", "agent-secrets identity [--source]",
		"Exit 0 when this process has a launcher's key dir or a helper session and 1 when it does not,\nasking the broker nothing. With --source, print the source of the broker identity a use\ncommand would take (key-dir, sign-in, helper or machine) and what it is, asking the broker\nand the metadata server where it must and registering nothing; exit 1 with every source's\nreason when none has one."},
	{"--version", "agent-secrets --version",
		"Print the release this binary was built as."},
	{"renew", "agent-secrets renew [--pod-token-file FILE | --sign-in]",
		"Keep an agent box's or pod's enrollment lease alive, renewing it until interrupted. A pod\nnames its projected service-account token's file, read again before each renewal, so each\nrenewal sends the token of that moment, which the broker checks names the pod the enrollment\nwas made for. POD_TOKEN_REQUIRED, ENROLLMENT_NOT_LIVE, or an older broker's PROOF_INVALID\nsaying \"not live\" exits 76, naming the enrollment, HTTP status and broker code; every other\nrefusal retries. With --sign-in, renew the enrollment of the person signed in on this machine\nwhile it is in use, and stop once nothing needs it, trading the person's identity again before\nthe sign-in's credential expires. Commands that sign as the sign-in start one renewer for each\nlogin and broker. Its log is at <hash>.renewal/<scope>/renewer.log beside the sign-in's record.\nIt exits 76 on a permanent refusal as above, and 1 once for 30 minutes, or two leases where\nthat is longer, no renewal got through or no answer of the broker said whether anything\nneeds the enrollment."},
	{"request", "agent-secrets request NAME... [--reason TEXT] [--ttl DURATION] [--replaces GRANT_ID] [--json]",
		"Use --replaces to request a successor to a live grant you hold, with the same names and lifetime.\n" +
			"Request secrets and print the request's id, state and source, the broker's own detail when\nit denied them, and who approves it and where while it waits; exit 75 while it waits for\napproval and 77 when it is denied. A name a person must approve needs\n--reason; with none the whole request is denied. The\ngrant lasts --ttl, or 15 minutes when any secret is human tier and 12 hours\notherwise (until this session ends when every secret is tagged\ndefault-grant=session)."},
	{"status", "agent-secrets status <request_id> [--json]",
		"Print a request's state, the broker and store it is at, who approves it and where while it\nwaits, the session that made it, its reason and names, its grant once granted, who decided it,\nand the broker's own detail when it was denied."},
	{"cancel", "agent-secrets cancel <request_id>",
		"Cancel one of this session's pending requests. If neither the enrollment nor the caller\nnames a session, cancel a pending request of the same owner."},
	{"revoke", "agent-secrets revoke <grant_id>",
		"End one of this session's grants. If neither the enrollment nor the caller names a\nsession, end a grant of the same enrollment."},
	{"self", "agent-secrets self [--json]",
		"Print this enrollment, its operator, lease and source, and its pending requests and\nlive grants with the session and reason for each."},
	{"whoami", "agent-secrets whoami [--json]",
		"Print this session's enrollment as the broker's JSON, as self --json does."},
	{"sign", "agent-secrets sign --method M --url U [--enrollment E]",
		"Print the proof this session would sign for one broker call, without making the call."},
	{"", "agent-secrets NAME[=VARIABLE]... [--grant GRANT_ID] [--reason TEXT] [--wait DURATION] [--ttl DURATION] [--target ACCOUNT[/REPOSITORY]]... -- <command> [args...]",
		"Use --grant to release a specific grant for exactly the named secrets. This form rejects --wait,\n--ttl and --identity-binding. It exits 78 if the grant or its values are missing, and 1 if the\nbroker could not verify or release them.\n" +
			"Request secrets, wait up to --wait (default 30m) for a person to decide, and run <command>\nwith each granted secret in its environment; nothing runs unless all are granted. For a\nsecret behind the airlock, its placeholder goes in each variable its kind declares and in\nthe variable of its own name where that name is a shell name; an AWS key pair fills\nAWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY and, with a session slot, AWS_SESSION_TOKEN from\nits slots. An AWS key pair takes no =VARIABLE. NAME=VARIABLE moves a value, or the\nplaceholder of a kind that declares at most one variable, into VARIABLE alone. Inherited\nvalues of granted names, their kinds' variables, an AWS pair's three and any VARIABLE\nare dropped. A form this run cannot carry out — a malformed or repeated name, two secrets\nof one kind, two names claiming or filling one variable, a dotted name of no kind without\n=VARIABLE, =VARIABLE on a kind of more than one variable or an AWS pair, two GitHub names,\nor a variable this run sets or keeps — exits 2 before the request (from the arguments and\nGET /v1/settings) or after the release and before <command> starts. Behind the airlock, git\nalso gets GIT_CONFIG_* pairs after any inherited pairs: the run's proxy for each bound\nhost; for a GitHub grant, a credential helper that answers the run's placeholder; and,\nwhere the run binds github.com or writes a trust bundle and git sends\nhttps://github.com/ itself to another https host, such as a git cache, a rewrite of\nhttps://github.com/C to itself for each letter and digit C, so these win over that\nroute; a rewrite of a longer prefix, such as https://github.com/OWNER/, still wins over\nthem. Where git sends https://github.com/ itself to ssh or to a URL that carries a\ntoken on github.com, the run adds none. A rewrite of the same https://github.com/C,\nsuch as one to ssh, ties with the added one, and git keeps the one whose target it\nread first. So the added one wins where git reads https://github.com/C as a target\nbefore it first reads the other rewrite's target: where an alias names\nhttps://github.com/C earlier, or where that other target first appears in an inherited\ngit -c, which git reads after the added pairs. One line on stderr names those secrets\nand the broker and store they came from, never a value.\nA name a person must approve needs --reason; with none the whole request is denied. The\ngrant lasts --ttl, or 15 minutes when any secret is human tier and 12 hours otherwise\n(until this session ends when every secret is tagged default-grant=session). The release\nnames <command>'s first 32 arguments, each cut to 256 bytes, and this call's --reason to the\nbroker, which logs them with the reason of the request the grant came of, each value of 8 bytes\nor more the release hands out and each credential of a known shape replaced by [redacted]. Any\nother secret on the command line, a shorter value among them, is logged as typed: pass secrets\nin the environment, never as arguments.\nA live grant of this session for the same names, --target and --ttl runs <command> before\nany pending request. The command waits up to --wait for an overlapping request of this\nsession. It joins the request if the names, target and lifetime match. Otherwise, the\ncommand asks for its own grant after the decision.\n--target narrows the one NAME's GitHub profile to ACCOUNT, or to ACCOUNT/REPOSITORY,\ngiven once for each repository of one account, at most 100 times. It never widens the\nprofile; a run of two NAMEs with a target, or targets of two accounts, exits 2 and sends\nnothing. A GitHub profile's NAME holds the JSON object of installations the release\nmakes, or one token where the profile says \"value\": \"token\". GitHub answers 401 to the\nobject sent as a token, so <command> reads one account's token out of it, keyed by the\nlogin as GitHub writes it. For a login the object does not hold, jq -r alone prints\nnull and exits 0, and GitHub answers 401 to that too, so the command stops on jq -e:\n  sh -c 'token=$(printf %s \"$NAME\" | jq -er \".installations[\\\"ACCOUNT\\\"].token\") ||\n    { echo \"no token for ACCOUNT\" >&2; exit 1; }; GH_TOKEN=$token gh ...'\nNever echo $NAME to see its shape: that writes a live token into the caller's logs or\ntranscript. One line on stderr names for each account of a GitHub profile the permissions\nits token leaves out, since the installation does not hold them."},
}

const usageEnvironment = `
environment (a process given none of the AGENT_SECRETS_URL, AGENT_SECRETS_SIGNIN_* and
AGENT_SECRETS_MACHINE_* / AGENT_SECRETS_POOL_* settings reads them from
~/.config/agent-secrets/config, KEY=value lines; a variable that is set wins):
  AGENT_SECRETS_URL          the broker's base URL; every form that calls the broker needs it
  AGENT_SECRETS_KEY_DIR      an agent box's or pod's key.pem and enrollment, the first source of
                             a session form's broker identity; then a person's sign-in, then
                             the helper for a caller in its session, then this machine's own
                             identity (default $XDG_RUNTIME_DIR/agent-secrets, used when
                             key.pem is there)
  AGENT_SECRETS_HELPER_SOCK  a machine session's agent-secrets-helper socket
  AGENT_SECRETS_ENROLL_WAIT  how long a call waits while a box's launcher is still enrolling it
                             (default 20s)
  AGENT_SECRETS_APPROVE_URL  Dispatch's address. machine login and login --approve use it to
                             print the page where the person enters the code.
  CIPHER_AIRLOCK_TLS_URL     the airlock's TLS port, https://HOST or https://HOST:PORT, which an
                             Agent Substrate actor sets: a command released behind the airlock
                             then proxies through it in place of the release's proxy; curl
                             trusts it by the release's airlock roots alone and reads the run's
                             curlrc in place of the command's, git by those and the machine's
                             CA directory, a Go program by those, its own roots and its CA
                             directories; any other value refuses such a release
  OMP_SESSION_ID             the agent session the broker names and notifies if a pending request
                             expires, where the broker identity records no session of its own, as
                             a sign-in on this machine does not; falls back to ENVOY_SESSION_ID,
                             then CLAUDE_CODE_SESSION_ID, so a harness that sets one of those
                             instead still names its session
  AGENT_SECRETS_PERSON       which person a session acts for, where more than one has signed in
                             on this machine with agent-secrets login; with one sign-in it is
                             that person, and with more and this unset every form that needs a
                             session identity refuses and names them
  AGENT_SECRETS_SIGNIN_DIR   where agent-secrets login keeps this machine's sign-ins
                             (default $XDG_STATE_HOME/agent-secrets/signins, which a reboot
                             keeps; the key dir above is runtime state and does not)
  AGENT_SECRETS_SIGNIN_CLIENT_ID
                             the device-flow client agent-secrets login signs a person in as
  AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE
                             a file holding that client's secret
  AGENT_SECRETS_SIGNIN_ISSUER
                             where a person signs in (default https://accounts.google.com); a dev
                             stack names its own issuer
  AGENT_SECRETS_MACHINE_IDENTITY
                             the one identity this machine proves at the broker's token
                             exchange, which a person's sign-in presents as the actor token:
                             metadata (AGENT_SECRETS_MACHINE_AUDIENCE) or pool (that, with
                             AGENT_SECRETS_MACHINE_TOKEN_FILE, AGENT_SECRETS_POOL_AUDIENCE and
                             AGENT_SECRETS_POOL_ACCOUNT); kubernetes, oidc and github-actions
                             are refused, since the broker mints no launcher credential for any
                             of them; unset, it is found from the Google exchange audience the
                             broker names: an external_account file
                             GOOGLE_APPLICATION_CREDENTIALS names, or the Google metadata
                             server, and kept in $XDG_STATE_HOME/agent-secrets/machine
  AGENT_SECRETS_MACHINE_TOKEN_FILE
                             the projected service-account token pool federates
  AGENT_SECRETS_MACHINE_AUDIENCE
                             the audience of this machine's Google identity token
  AGENT_SECRETS_POOL_AUDIENCE
                             the workload identity pool provider an external credential is
                             traded at, the full //iam.googleapis.com/projects/... resource name
  AGENT_SECRETS_POOL_ACCOUNT the managed identity generateIdToken is called on
  AGENT_SECRETS_SESSION      the session name a trade writes under, where the deployment's entry
                             fixes none
`

const usageExitCodes = `
exit codes: 0 done, 1 failed, 2 usage error, 75 still waiting for approval (or its status unreadable when --wait ran out), 76 permanent renewal refusal, 77 denied;
--grant exits 78 if the named grant or its values are missing;
register --exec exits 127 when COMMAND is not found and 126 when it cannot run;
secret create and set end by the signal on hang-up (SIGHUP), interrupt (Ctrl-C), quit (Ctrl-\)
or termination (SIGTERM) at the value prompt: a shell reports 129, 130, 131 or 143
`

func main() {
	recordTLSTimeouts()
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func recordTLSTimeouts() {
	cipherclient.SetTransport(tlstimeout.Transport(http.DefaultTransport, tlsTimeouts))
}

func run(args []string, stdout, stderr io.Writer) int {
	return runWithSessionAncestors(args, stdout, stderr, nil)
}

func runWithSessionAncestors(args []string, stdout, stderr io.Writer, ancestorOwner func(string, int) int) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage())
		return exitUsageError
	}
	switch args[0] {
	case "-h", "--help", "help":
		fmt.Fprint(stdout, usage())
		return 0
	case "--version":
		fmt.Fprintf(stdout, "agent-secrets %s\n", buildversion.String())
		return 0
	}
	if err := loadClientConfig(); err != nil {
		fmt.Fprintf(stderr, "agent-secrets: %v\n", err)
		return exitUsageError
	}
	if err := brokerBaseURL().RefuseProxiedLocalhost(brokerURLVar); err != nil {
		fmt.Fprintf(stderr, "agent-secrets: %v\n", err)
		return exitUsageError
	}
	switch args[0] {
	case "result-grant":
		return cmdResultGrant(args[1:], stdout, stderr)
	case "github-session":
		return cmdGitHubSession(args[1:], stderr, ancestorOwner)
	case "keygen":
		return cmdKeygen(args[1:], stdout, stderr)
	case "enroll":
		return cmdEnroll(args[1:], stdout, stderr)
	case "unenroll":
		return cmdUnenroll(args[1:], stdout, stderr)
	case "machine", "grant", "container":
		return cmdGroup(args[0], args[1:], stdout, stderr)
	case "login":
		return cmdLogin(args[1:], stdout, stderr)
	case "register":
		return cmdRegister(args[1:], stdout, stderr)
	case "renew":
		return cmdRenew(args[1:], stdout, stderr)
	case "request":
		return cmdRequest(args[1:], stdout, stderr)
	case "status":
		return cmdStatus(args[1:], stdout, stderr)
	case "cancel":
		return cmdCancel(args[1:], stdout, stderr)
	case "revoke":
		return cmdRevoke(args[1:], stdout, stderr)
	case "self":
		return cmdSelf("self", args[1:], stdout, stderr)
	case "whoami":
		return cmdSelf("whoami", append([]string{"--json"}, args[1:]...), stdout, stderr)
	case "sign":
		return cmdSign(args[1:], stdout, stderr)
	case "identity":
		return cmdIdentity(clock.Real(), args[1:], stdout, stderr)
	case "secret":
		return cmdSecret(args[1:], stdout, stderr)
	default:
		return cmdExec(args, stdout, stderr)
	}
}

func usage() string {
	var b strings.Builder
	b.WriteString("usage:\n")
	for _, c := range commands {
		fmt.Fprintf(&b, "  %s\n", c.synopsis)
		for line := range strings.SplitSeq(c.summary, "\n") {
			fmt.Fprintf(&b, "      %s\n", line)
		}
	}
	b.WriteString("\nA direct dispatch command with a released DISPATCH_TOKEN and an explicit DISPATCH_URL\nuses that token for this call, even when the parent shell uses a broker or token file.\n")
	b.WriteString(usageEnvironment)
	b.WriteString(storeHelpRows())
	b.WriteString(usageExitCodes)
	return b.String()
}

func storeHelpRows() string {
	var b strings.Builder
	for _, backend := range backends.All() {
		for _, row := range backend.HelpRows() {
			writeHelpRow(&b, row)
		}
	}
	return b.String()
}

const helpColumn = 29

func writeHelpRow(b *strings.Builder, row secretstore.HelpRow) {
	indent := strings.Repeat(" ", helpColumn)
	lines := row.Lines
	if len(lines) == 0 {
		lines = []string{""}
	}
	if len(row.Variable) < helpColumn-2 {
		fmt.Fprintf(b, "  %-*s%s\n", helpColumn-2, row.Variable, lines[0])
	} else {
		fmt.Fprintf(b, "  %s\n%s%s\n", row.Variable, indent, lines[0])
	}
	for _, line := range lines[1:] {
		fmt.Fprintf(b, "%s%s\n", indent, line)
	}
}

func lookupCommand(name string) command {
	for _, c := range commands {
		if c.name == name {
			return c
		}
	}
	panic(fmt.Sprintf("agent-secrets: commands has no entry %q", name))
}

func groupForms(group string) []command {
	var forms []command
	for _, c := range commands {
		if strings.HasPrefix(c.name, group+" ") {
			forms = append(forms, c)
		}
	}
	return forms
}

func cmdGroup(group string, args []string, stdout, stderr io.Writer) int {
	forms := groupForms(group)
	verbs := make([]string, len(forms))
	for i, c := range forms {
		verbs[i] = strings.TrimPrefix(c.name, group+" ")
	}
	if len(args) == 0 {
		fmt.Fprintf(stderr, "agent-secrets %s: a form is required: %s\n", group, strings.Join(verbs, ", "))
		return exitUsageError
	}
	switch form := group + " " + args[0]; form {
	case group + " -h", group + " -help", group + " --help":
		for i, c := range forms {
			if i > 0 {
				fmt.Fprintln(stderr)
			}
			writeCommandHelp(stderr, c)
		}
		return 0
	case "machine login":
		return cmdMachineLogin(clock.Real(), args[1:], stdout, stderr)
	case "machine login-status":
		return cmdMachineLoginStatus(args[1:], stdout, stderr)
	case "machine list":
		return cmdMachineList(args[1:], stdout, stderr)
	case "machine revoke":
		return cmdMachineRevoke(args[1:], stdout, stderr)
	case "grant list":
		return cmdGrantList(args[1:], stdout, stderr)
	case "grant revoke":
		return cmdGrantRevoke(args[1:], stdout, stderr)
	case "container set":
		return cmdContainerSet(args[1:], stdout, stderr)
	}
	fmt.Fprintf(stderr, "agent-secrets %s: unknown form (not printed); the forms are %s\n", group, strings.Join(verbs, ", "))
	return exitUsageError
}

func writeCommandHelp(w io.Writer, c command) {
	fmt.Fprintf(w, "usage: %s\n\n%s\n", c.synopsis, c.summary)
}

func newFlagSet(name string, stderr io.Writer) *flagSet {
	c := lookupCommand(name)
	flags := &flagSet{flag.NewFlagSet(strings.TrimSpace("agent-secrets "+name), flag.ContinueOnError)}
	flags.SetOutput(stderr)
	flags.Usage = func() {
		writeCommandHelp(flags.Output(), c)
		hasFlags := false
		flags.VisitAll(func(*flag.Flag) { hasFlags = true })
		if hasFlags {
			fmt.Fprintln(flags.Output(), "\nflags:")
			flags.PrintDefaults()
		}
	}
	return flags
}

type flagSet struct{ *flag.FlagSet }

func (f *flagSet) Parse(arguments []string) error {
	var refused *flag.Flag
	f.VisitAll(func(named *flag.Flag) { named.Value = parsingValue{named.Value, named, &refused} })
	out := f.Output()
	f.SetOutput(io.Discard)
	err := f.FlagSet.Parse(arguments)
	f.SetOutput(out)
	f.VisitAll(func(named *flag.Flag) { named.Value = named.Value.(parsingValue).Value })
	switch text := fmt.Sprint(err); {
	case err == nil:
		return nil
	case errors.Is(err, flag.ErrHelp):
		f.Usage()
		return err
	case refused != nil && isBoolFlag(refused.Value):
		err = fmt.Errorf("invalid boolean value for flag -%s", refused.Name)
	case refused != nil:
		err = fmt.Errorf("invalid value for flag -%s", refused.Name)
	case strings.HasPrefix(text, "flag provided but not defined: -"):
		err = errors.New("an argument that is not a flag of this form (not printed)")
	case !strings.HasPrefix(text, "flag needs an argument: -"):
		err = errors.New("bad flag syntax: a flag that does not parse")
	}
	fmt.Fprintln(out, err)
	f.Usage()
	return err
}

type parsingValue struct {
	flag.Value
	named   *flag.Flag
	refused **flag.Flag
}

func (v parsingValue) Set(text string) error {
	err := v.Value.Set(text)
	if err != nil {
		*v.refused = v.named
	}
	return err
}

func (v parsingValue) IsBoolFlag() bool { return isBoolFlag(v.Value) }

func isBoolFlag(value flag.Value) bool {
	b, ok := value.(interface{ IsBoolFlag() bool })
	return ok && b.IsBoolFlag()
}

func exitUsage(err error) int {
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	return exitUsageError
}

func flagGiven(flags *flagSet, name string) bool {
	given := false
	flags.Visit(func(f *flag.Flag) { given = given || f.Name == name })
	return given
}

func reportError(stderr io.Writer, prefix string, err error) {
	var none *noCredentialError
	if errors.As(err, &none) {
		fmt.Fprintf(stderr, "agent-secrets: %s\n", none.sessionLine())
		return
	}
	fmt.Fprintf(stderr, "%s: %v\n", prefix, err)
}

const unexpectedArgument = "unexpected argument (not printed: an argument this form does not take may be a credential pasted in the wrong place)"

func refuse(stderr io.Writer, prefix string, src source, err error) {
	if errors.Is(err, errNoCredential) {
		reportError(stderr, prefix, err)
		return
	}
	fmt.Fprintf(stderr, "%s: %s\n", prefix, refusalText(src, err))
}

func refusalText(src source, err error) string {
	var unreached *unreachableError
	var helperFailure *helperError
	var notSent *refusedBeforeCall
	switch {
	case errors.As(err, &unreached):
		return unreached.Error()
	case errors.As(err, &helperFailure):
		return helperFailure.Error()
	case errors.As(err, &notSent):
		return notSent.Error()
	default:
		return err.Error() + src.asked()
	}
}

func splitArgs(args []string, takesValue map[string]bool) (flagArgs, positional []string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		name := strings.TrimLeft(a, "-")
		if !strings.HasPrefix(a, "-") || name == "" || name == a {
			positional = append(positional, a)
			continue
		}
		flagArgs = append(flagArgs, a)
		if takesValue[name] && i+1 < len(args) {
			i++
			flagArgs = append(flagArgs, args[i])
		}
	}
	return flagArgs, positional
}

func encodeKeyPEM(key *ecdsa.PrivateKey) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("marshal key: %w", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

func loadKey(path, file string) (*ecdsa.PrivateKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", file, redact.File(err))
	}
	return parseKeyPEM(data, file)
}

func parseKeyPEM(data []byte, name string) (*ecdsa.PrivateKey, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("%s: not a PEM file", name)
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%s: not a PKCS#8 private key", name)
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("%s: not an ECDSA private key", name)
	}
	return key, nil
}

func buildSigner(stderr io.Writer) (enrollmentID string, signer Signer, err error) {
	return buildChainSigner(stderr, true)
}

func buildChainSigner(stderr io.Writer, passOver bool) (enrollmentID string, signer Signer, err error) {
	wait, err := enrollWait()
	if err != nil {
		return "", nil, &settingError{err}
	}
	dir := keyDir()
	waited, gaveUp := awaitEnrollment(stderr, dir, wait)
	enrollmentID, signer, err = selectSigner(dir, stderr, passOver)
	if err != nil && gaveUp {
		if shown := waited.Round(time.Millisecond); shown >= wait {
			waited = shown
		}
		err = fmt.Errorf("%w (waited %s, its bound %s, while %s held %s)", err, waited, wait, keyDirName(), pendingMarker)
	}
	return enrollmentID, signer, err
}

type settingError struct{ error }

func (e *settingError) Unwrap() error { return e.error }

func sessionFailed(stderr io.Writer, prefix string, err error) int {
	reportError(stderr, prefix, err)
	var setting *settingError
	if errors.As(err, &setting) {
		return exitUsageError
	}
	return 1
}

func signInSigner(base cipheraddr.Address, store cipherclient.SignInStore, record cipherclient.SignInRecord, key *ecdsa.PrivateKey, keep func(keptSignIn), bound bool) (*fileSigner, error) {
	renewal := renewalFor(store, record, base)
	signer := &fileSigner{key: key, renewal: &renewal}
	if bound {
		signer.verify = func() error {
			current, err := store.Choose(os.Getenv(cipherclient.PersonVar))
			if err != nil {
				return err
			}
			if current.Binding().Revision != record.Binding().Revision {
				return errSignInSelectionChanged
			}
			return nil
		}
	}
	if err := signer.checkSelection(); err != nil {
		return nil, err
	}
	signer.register = func(ctx context.Context, _ string) (*ecdsa.PrivateKey, string, error) {
		if err := signer.checkSelection(); err != nil {
			return nil, "", err
		}
		fresh, err := registerSignInSession(ctx, base, store, record, key, bound)
		if err != nil {
			return nil, "", err
		}
		record = fresh
		if keep != nil {
			keep(renewal)
		}
		return key, fresh.EnrollmentID, nil
	}
	if record.EnrollmentID == "" {
		if _, _, err := signer.register(context.Background(), ""); err != nil {
			return nil, err
		}
	} else if keep != nil {
		keep(renewal)
	}
	signer.enrollmentID = record.EnrollmentID
	return signer, nil
}

func sessionContext(stderr io.Writer) (base cipheraddr.Address, enrollmentID string, signer Signer, err error) {
	return chainSessionContext(stderr, true)
}

func renewContext(stderr io.Writer) (base cipheraddr.Address, enrollmentID string, signer Signer, err error) {
	return chainSessionContext(stderr, false)
}

func chainSessionContext(stderr io.Writer, passOver bool) (base cipheraddr.Address, enrollmentID string, signer Signer, err error) {
	base = brokerBaseURL()
	if base.Empty() {
		return cipheraddr.Address{}, "", nil, &settingError{fmt.Errorf("%s is required: it names the secrets broker this command reads every secret from, and this command reads no local secrets file", brokerURLVar)}
	}
	enrollmentID, signer, err = buildChainSigner(stderr, passOver)
	if err != nil {
		return cipheraddr.Address{}, "", nil, err
	}
	return base, enrollmentID, signer, nil
}

func execSessionContext(stderr io.Writer, binding string) (cipheraddr.Address, Signer, error) {
	if binding == "" {
		base, _, signer, err := sessionContext(stderr)
		return base, signer, err
	}
	base := brokerBaseURL()
	broker, source, ok := strings.Cut(binding, ":")
	kind, revision, _ := strings.Cut(source, ":")
	actual, err := brokerBinding(base)
	if !ok || err != nil || actual != broker {
		return cipheraddr.Address{}, nil, errors.New("the selected broker changed before the broker request")
	}
	if revision == "" {
		return cipheraddr.Address{}, nil, &settingError{errors.New("invalid identity binding")}
	}
	dir := keyDir()
	if kind == "key-dir" {
		wait, err := enrollWait()
		if err != nil {
			return cipheraddr.Address{}, nil, &settingError{err}
		}
		awaitEnrollment(stderr, dir, wait)
	}
	if err := migrateKeyDirMachineSession(dir); err != nil {
		return cipheraddr.Address{}, nil, err
	}
	for _, source := range signerChain(base, dir, true, stderr, revision) {
		if source.name == kind {
			_, signer, err := source.build(context.Background())
			if err == nil && kind == "key-dir" {
				actual, err := fileSignerRevision(dir, signer)
				if err != nil {
					return cipheraddr.Address{}, nil, err
				}
				if revision != actual {
					return cipheraddr.Address{}, nil, errors.New("the selected key directory changed before the broker request")
				}
			}
			return base, signer, err
		}
	}
	return cipheraddr.Address{}, nil, &settingError{errors.New("invalid identity source in the binding")}
}

func writeVerbatim(w io.Writer, raw []byte) {
	w.Write(raw)
}

const jsonFlag = "print the broker's response body verbatim: every field as the broker wrote it, none withheld, even beside an AGENT_SECRETS_URL that is not a plain http(s) URL"

func nextBackoff(cur time.Duration) time.Duration {
	return min(2*cur, 10*time.Second)
}

var pollBackoff = time.Sleep

var pollNow = time.Now

var pollWaitLimit = record.MaxRequestWaitSeconds

func cmdKeygen(args []string, stdout, stderr io.Writer) int {
	flagArgs, positional := splitArgs(args, map[string]bool{"out": true})
	if len(positional) > 0 {
		return refuseUnexpectedArgument(stderr, "keygen")
	}
	flags := newFlagSet("keygen", stderr)
	out := flags.String("out", "", "directory to write key.pem into; AGENT_SECRETS_KEY_DIR when not given")
	if err := flags.Parse(flagArgs); err != nil {
		return exitUsage(err)
	}
	if !flagGiven(flags, "out") {
		*out = os.Getenv("AGENT_SECRETS_KEY_DIR")
	}
	if *out == "" {
		fmt.Fprintln(stderr, "agent-secrets keygen: --out (or AGENT_SECRETS_KEY_DIR) is required")
		return exitUsageError
	}
	key, err := proof.NewKey()
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets keygen: generate key: %v\n", err)
		return 1
	}
	pemBytes, err := encodeKeyPEM(key)
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets keygen: %v\n", err)
		return 1
	}
	if err := os.MkdirAll(*out, 0o700); err != nil {
		fmt.Fprintf(stderr, "agent-secrets keygen: make %s: %v\n", outDir, redact.File(err))
		return 1
	}
	if err := writeFileAtomic(filepath.Join(*out, keyFile), pemBytes); err != nil {
		fmt.Fprintf(stderr, "agent-secrets keygen: write %s: %v\n", outKeyFile, redact.File(err))
		return 1
	}
	thumb, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets keygen: thumbprint: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, thumb)
	return 0
}

const renewTestSecondVar = "AGENT_SECRETS_RENEW_TEST_SECOND"

// Only the test binary sets this linker input. Host Go builds use renew_test_unit.go.
var renewTestSecondFlag string

var renewTestSecondAllowed = renewTestSecondFlag == "enabled"

func renewModel(signIn bool) (leasetime.Model, error) {
	raw := os.Getenv(renewTestSecondVar)
	if raw == "" {
		return leasetime.Production(), nil
	}
	if !renewTestSecondAllowed {
		return leasetime.Model{}, fmt.Errorf("%s is for tests alone and is refused by this build; unset it", renewTestSecondVar)
	}
	if signIn {
		return leasetime.Model{}, fmt.Errorf("%s does not apply to --sign-in; unset it", renewTestSecondVar)
	}
	unit, err := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil || unit < time.Millisecond || unit > time.Second {
		return leasetime.Model{}, fmt.Errorf("%s is no duration from 1ms to 1s %s; unset it", renewTestSecondVar, valueNotPrinted)
	}
	return leasetime.Production().Scale(unit), nil
}

func cmdRenew(args []string, stdout, stderr io.Writer) int {
	flagArgs, positional := splitArgs(args, map[string]bool{"pod-token-file": true})
	flags := newFlagSet("renew", stderr)
	podTokenFile := flags.String("pod-token-file", "", "a pod's projected service-account token file, read again before every renewal")
	signIn := flags.Bool("sign-in", false, signInRenewFlag)
	if err := flags.Parse(flagArgs); err != nil {
		return exitUsage(err)
	}
	if len(positional) > 0 {
		fmt.Fprintln(stderr, "agent-secrets renew: no arguments are accepted")
		return exitUsageError
	}
	model, err := renewModel(*signIn)
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets renew: %v\n", err)
		return exitUsageError
	}
	if *signIn {
		if *podTokenFile != "" {
			fmt.Fprintln(stderr, "agent-secrets renew: --sign-in renews a person's sign-in, which has no pod token: give one of --sign-in and --pod-token-file")
			return exitUsageError
		}
		return cmdRenewSignIn(stderr)
	}
	base, enrollmentID, signer, err := renewContext(stderr)
	if err != nil {
		return sessionFailed(stderr, "agent-secrets renew", err)
	}
	if enrollmentID == "" {
		fmt.Fprintln(stderr, "agent-secrets renew: a machine session's lease is renewed by agent-secrets-helper; agent-secrets renew is for agent boxes and pods")
		return 1
	}
	if *podTokenFile == "" {
		if person, ok := signInPerson(signer); ok {
			fmt.Fprintf(stderr, "agent-secrets renew: this is %s's sign-in. Their own agent-secrets commands keep it renewed by starting agent-secrets renew --sign-in. agent-secrets renew is for agent boxes and pods.\n", redact.OneLine(person))
			return 1
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *podTokenFile != "" {
		if _, err := readPodToken(*podTokenFile); err != nil {
			fmt.Fprintf(stderr, "agent-secrets renew: %s\n", tokenUnreadable(enrollmentID, err))
			return exitUsageError
		}
	}
	return renewLoop(ctx, newClient(base), signer, enrollmentID, *podTokenFile, model, stderr, clock.Real())
}

func tokenUnreadable(enrollmentID string, err error) string {
	return fmt.Sprintf("ERROR: enrollment %s cannot read its pod token (%v); nothing was sent, so its lease lapses unless the file becomes readable", enrollmentID, err)
}

func renewLoop(ctx context.Context, c *client, signer Signer, enrollmentID, podTokenFile string, model leasetime.Model, stderr io.Writer, clk clock.Clock) int {
	backoff := model.BackoffInitial
	for {
		var token string
		var tokenErr error
		if podTokenFile != "" {
			token, tokenErr = readPodToken(podTokenFile)
		}
		var expires time.Time
		err := tokenErr
		if err == nil {
			expires, err = c.RenewEnrollment(ctx, signer, enrollmentID, token)
		}
		if err != nil {
			if ctx.Err() != nil {
				return 0
			}
			wait := backoff
			var refused *apiError
			if errors.As(err, &refused) {
				if refused.Permanent() {
					fmt.Fprintf(stderr, "agent-secrets renew: enrollment %s permanently refused by %s: %s\n", enrollmentID, brokerSource(c.baseURL), refusalWords(refused))
					return exitRenewRefused
				}
				if refused.Code == issuerUnavailable {
					wait = max(wait, refused.RetryAfter)
				}
			}
			if tokenErr != nil {
				fmt.Fprintf(stderr, "agent-secrets renew: %s; retrying in %s\n", tokenUnreadable(enrollmentID, tokenErr), wait)
			} else {
				fmt.Fprintf(stderr, "agent-secrets renew: %v; retrying in %s\n", err, wait)
			}
			if clk.Sleep(ctx, wait) != nil {
				return 0
			}
			backoff = model.NextBackoff(backoff)
			continue
		}
		backoff = model.BackoffInitial
		lease := expires.Sub(clk.Now())
		if lease <= 0 {
			lease = model.Unit
		}
		if clk.Sleep(ctx, leasetime.RenewAfter(lease)) != nil {
			return 0
		}
	}
}

func cmdRequest(args []string, stdout, stderr io.Writer) int {
	flagArgs, names := splitArgs(args, map[string]bool{"reason": true, "ttl": true, "replaces": true})
	flags := newFlagSet("request", stderr)
	reason := flags.String("reason", "", "why these secrets are needed; necessary where a person approves")
	ttlFlagValue := flags.Duration("ttl", 0, ttlFlag)
	replaces := flags.String("replaces", "", "request a successor to this live grant")
	asJSON := flags.Bool("json", false, jsonFlag)
	if err := flags.Parse(flagArgs); err != nil {
		return exitUsage(err)
	}
	if flagGiven(flags, "replaces") && !brokerIDShape.MatchString(*replaces) {
		fmt.Fprintln(stderr, "agent-secrets request: --replaces requires a grant UUID")
		return exitUsageError
	}
	ttl, err := ttlSeconds(flags, *ttlFlagValue)
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets request: %v\n", err)
		return exitUsageError
	}
	if len(names) == 0 {
		fmt.Fprintln(stderr, "agent-secrets request: at least one secret NAME is required")
		return exitUsageError
	}
	base, _, signer, err := sessionContext(stderr)
	if err != nil {
		return sessionFailed(stderr, "agent-secrets request", err)
	}
	ctx := context.Background()
	c := newClient(base)
	result, raw, err := c.createRequest(ctx, signer, names, *reason, ttl, requestSessionID(), nil, createRequestBody{Replaces: *replaces})
	if err != nil {
		refuse(stderr, "agent-secrets request", c.source(ctx), err)
		var failure *apiError
		if *replaces != "" && errors.As(err, &failure) && failure.Status == http.StatusNotFound &&
			failure.Code == "NOT_FOUND" && failure.said != nil && *failure.said == "no such grant" {
			return exitGrantMissing
		}
		return 1
	}
	switch result.State {
	case "granted", "pending", "denied":
	default:
		fmt.Fprintln(stderr, "agent-secrets request: the broker returned an unexpected request state")
		return 1
	}
	if result.RequestID == "" {
		fmt.Fprintln(stderr, "agent-secrets request: the broker returned a reply without a request ID")
		return 1
	}
	if err := grantedLifetime(ctx, c, signer, result, ttl); err != nil {
		fmt.Fprintf(stderr, "agent-secrets request: %s\n", refusalText(c.source(ctx), err))
		return 1
	}
	if *asJSON {
		writeVerbatim(stdout, raw)
	} else {
		fmt.Fprintf(stdout, "request_id: %s\nstate: %s\nsource: %s\n", idWords(c.baseURL, result.RequestID), c.baseURL.Words(result.State), c.source(ctx))
		printDetail(stdout, c.baseURL, result.Detail)
		if result.State == "pending" {
			fmt.Fprintln(stdout, waitingOn(c.baseURL, result.Approver, result.ApproveURL, result.JudgeDeciding))
		}
	}
	switch result.State {
	case "pending":
		keepPending(signer, result.RequestID, stderr)
		return exitPending
	case "denied":
		projectHint(stderr, result.Detail)
		return exitDenied
	default:
		return 0
	}
}

func cmdStatus(args []string, stdout, stderr io.Writer) int {
	flagArgs, positional := splitArgs(args, nil)
	flags := newFlagSet("status", stderr)
	asJSON := flags.Bool("json", false, jsonFlag)
	if err := flags.Parse(flagArgs); err != nil {
		return exitUsage(err)
	}
	if len(positional) != 1 {
		fmt.Fprintln(stderr, "agent-secrets status: exactly one request_id is required")
		return exitUsageError
	}
	base, _, signer, err := sessionContext(stderr)
	if err != nil {
		return sessionFailed(stderr, "agent-secrets status", err)
	}
	ctx := context.Background()
	c := newClient(base)
	result, raw, err := c.GetRequest(ctx, signer, positional[0], 0)
	if err != nil {
		refuse(stderr, "agent-secrets status", c.source(ctx), err)
		return 1
	}
	if *asJSON {
		writeVerbatim(stdout, raw)
		return 0
	}
	fmt.Fprintf(stdout, "state: %s\nsource: %s\n", c.baseURL.Words(result.State), c.source(ctx))
	if result.State == "pending" {
		fmt.Fprintln(stdout, waitingOn(c.baseURL, result.Approver, result.ApproveURL, result.JudgeDeciding))
	}
	printRequester(stdout, c.baseURL, result)
	if result.GrantID != nil {
		fmt.Fprintf(stdout, "grant_id: %s\n", idWords(c.baseURL, *result.GrantID))
	}
	if result.Decision != nil {
		fmt.Fprintf(stdout, "decided_by: %s\n", c.baseURL.Words(result.Decision.By))
	}
	printDetail(stdout, c.baseURL, result.Detail)
	return 0
}

func printRequester(stdout io.Writer, addr cipheraddr.Address, result RequestStatus) {
	if result.SessionID != nil {
		stored := *result.SessionID
		if result.SessionIDEscaped {
			decoded, err := strconv.Unquote(stored)
			if err != nil {
				decoded = ""
			}
			stored = decoded
		}
		var whose string
		switch own := requestSessionID(); {
		case own == "":
			whose = "this process names no session id"
		case own == stored:
			whose = "this session"
		default:
			whose = "differs from this process's session id"
		}
		fmt.Fprintf(stdout, "session: %s (%s)\n", addr.Words(*result.SessionID), whose)
	}
	if result.Reason != "" {
		fmt.Fprintf(stdout, "reason: %s\n", addr.Words(result.Reason))
	}
	if len(result.Secrets) > 0 {
		names := make([]string, len(result.Secrets))
		for i, s := range result.Secrets {
			names[i] = addr.Words(s.Name)
		}
		fmt.Fprintf(stdout, "secrets: %s\n", strings.Join(names, ", "))
	}
}

func cmdCancel(args []string, stdout, stderr io.Writer) int {
	flagArgs, positional := splitArgs(args, nil)
	if err := newFlagSet("cancel", stderr).Parse(flagArgs); err != nil {
		return exitUsage(err)
	}
	if len(positional) != 1 {
		fmt.Fprintln(stderr, "agent-secrets cancel: exactly one request_id is required")
		return exitUsageError
	}
	base, _, signer, err := sessionContext(stderr)
	if err != nil {
		return sessionFailed(stderr, "agent-secrets cancel", err)
	}
	ctx := context.Background()
	c := newClient(base)
	if err := c.CancelRequest(ctx, signer, positional[0]); err != nil {
		refuse(stderr, "agent-secrets cancel", c.source(ctx), err)
		return 1
	}
	fmt.Fprintf(stdout, "cancelled at %s\n", brokerSource(base))
	return 0
}

func cmdRevoke(args []string, stdout, stderr io.Writer) int {
	flagArgs, positional := splitArgs(args, nil)
	if err := newFlagSet("revoke", stderr).Parse(flagArgs); err != nil {
		return exitUsage(err)
	}
	if len(positional) != 1 {
		fmt.Fprintln(stderr, "agent-secrets revoke: exactly one grant_id is required")
		return exitUsageError
	}
	c, failed, err := revokeAsSession(positional[0], stderr)
	switch {
	case failed != nil:
		return sessionFailed(stderr, "agent-secrets revoke", failed)
	case err != nil:
		refuse(stderr, "agent-secrets revoke", c.source(context.Background()), err)
		return 1
	}
	fmt.Fprintf(stdout, "revoked at %s\n", brokerSource(c.baseURL))
	return 0
}

func revokeAsSession(grantID string, stderr io.Writer) (c *client, failed, err error) {
	base, _, signer, failed := sessionContext(stderr)
	if failed != nil {
		return nil, failed, nil
	}
	c = newClient(base)
	return c, nil, c.RevokeGrant(context.Background(), signer, grantID)
}

func cmdSelf(name string, args []string, stdout, stderr io.Writer) int {
	flagArgs, positional := splitArgs(args, nil)
	if len(positional) > 0 {
		return refuseUnexpectedArgument(stderr, name)
	}
	flags := newFlagSet(name, stderr)
	asJSON := flags.Bool("json", false, jsonFlag)
	if err := flags.Parse(flagArgs); err != nil {
		return exitUsage(err)
	}
	base, _, signer, err := sessionContext(stderr)
	if err != nil {
		return sessionFailed(stderr, "agent-secrets "+name, err)
	}
	ctx := context.Background()
	c := newClient(base)
	result, raw, err := c.Self(ctx, signer)
	if err != nil {
		refuse(stderr, "agent-secrets "+name, c.source(ctx), err)
		return 1
	}
	if *asJSON {
		writeVerbatim(stdout, raw)
		return 0
	}
	operator := ""
	if result.Operator != nil {
		operator = *result.Operator
	}
	words := c.baseURL.Words
	fmt.Fprintf(stdout, "enrollment_id: %s\nkind: %s\noperator: %s\nprojects: %s\nlease_expires_at: %s\nsource: %s\n",
		idWords(c.baseURL, result.EnrollmentID), words(result.Kind), words(operator), words(orDash(oauthwire.JoinProjects(result.Projects))), result.LeaseExpiresAt.Format(time.RFC3339), c.source(ctx))
	if result.PendingRequests == nil {
		fmt.Fprintln(stdout, "pending requests: the broker sent no pending list")
	}
	for _, req := range result.PendingRequests {
		fmt.Fprintf(stdout, "pending request: %s (session %s)\n  reason: %s\n",
			idWords(c.baseURL, req.RequestID), words(orDashPtr(req.SessionID)), words(orDash(req.Reason)))
	}
	for _, g := range result.Grants {
		lifetime := "until this session ends"
		if g.ExpiresAt != nil {
			lifetime = "expires " + g.ExpiresAt.Format(time.RFC3339)
		}
		fmt.Fprintf(stdout, "grant: %s (request %s, %s)\n", idWords(c.baseURL, g.GrantID), idWords(c.baseURL, g.RequestID), lifetime)
		if result.PendingRequests != nil {
			fmt.Fprintf(stdout, "  session: %s\n  reason: %s\n", words(orDashPtr(g.SessionID)), words(orDash(g.Reason)))
		}
	}
	return 0
}

func cmdExec(args []string, stdout, stderr io.Writer) int {
	if message, removed := removedGitHubFlag(args); removed {
		fmt.Fprintf(stderr, "agent-secrets: %s\n", message)
		return exitUsageError
	}
	sep := -1
	for i, a := range args {
		if a == "--" {
			sep = i
			break
		}
	}
	if sep < 0 {
		fmt.Fprint(stderr, usage())
		return exitUsageError
	}
	before, command := args[:sep], args[sep+1:]
	if len(command) == 0 {
		fmt.Fprintln(stderr, "agent-secrets: a command is required after --")
		return exitUsageError
	}

	flagArgs, words := splitArgs(before, map[string]bool{"reason": true, "wait": true, "ttl": true, "target": true, "grant": true, "identity-binding": true})
	flags := newFlagSet("", stderr)
	reason := flags.String("reason", "", "why these secrets are needed; necessary where a person approves")
	wait := flags.Duration("wait", 30*time.Minute, "how long to wait for a pending request")
	ttlFlagValue := flags.Duration("ttl", 0, ttlFlag)
	grant := flags.String("grant", "", "release this existing grant without requesting another")
	binding := flags.String("identity-binding", "", "require the broker, source, and any sign-in selected by identity --source --binding")
	var targets []string
	flags.Func("target", "narrow the one NAME's GitHub profile to ACCOUNT, or to ACCOUNT/REPOSITORY (repeatable, all of one account)", func(target string) error {
		targets = append(targets, target)
		return nil
	})
	if err := flags.Parse(flagArgs); err != nil {
		return exitUsage(err)
	}
	explicitGrant := flagGiven(flags, "grant")
	if explicitGrant && !brokerIDShape.MatchString(*grant) {
		fmt.Fprintln(stderr, "agent-secrets: --grant requires a grant UUID")
		return exitUsageError
	}
	if explicitGrant && (flagGiven(flags, "wait") || flagGiven(flags, "ttl")) {
		fmt.Fprintln(stderr, "agent-secrets: --grant cannot be combined with --wait or --ttl")
		return exitUsageError
	}
	if explicitGrant && flagGiven(flags, "identity-binding") {
		fmt.Fprintln(stderr, "agent-secrets: --grant cannot be combined with --identity-binding")
		return exitUsageError
	}
	if flagGiven(flags, "identity-binding") && *binding == "" {
		return exitUsage(errors.New("--identity-binding requires a value"))
	}
	ttl, err := ttlSeconds(flags, *ttlFlagValue)
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets: %v\n", err)
		return exitUsageError
	}
	if len(words) == 0 {
		fmt.Fprintln(stderr, "agent-secrets: at least one secret NAME is required")
		return exitUsageError
	}
	nameArgs, err := parseNameArgs(words)
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets: %v; nothing was asked\n", err)
		return exitUsageError
	}
	names := bareNames(nameArgs)
	locations, err := record.TargetLocations(names, targets)
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets: %v\n", err)
		return exitUsageError
	}
	path, err := exec.LookPath(command[0])
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets: %v\n", err)
		return 1
	}

	base, signer, err := execSessionContext(stderr, *binding)
	if err != nil {
		return sessionFailed(stderr, "agent-secrets", err)
	}
	c := newClient(base)
	ctx := context.Background()
	src := sync.OnceValue(func() source { return c.source(ctx) })
	var kinds []SettingsKind
	if dotted := firstDottedName(nameArgs); dotted != "" {
		read, declared, outcome := readKinds(ctx, c, dotted, stderr)
		switch outcome {
		case kindsTooOld:
			return exitUsageError
		case kindsUnread:
			return 1
		}
		src, kinds = func() source { return read }, declared
	}
	environ := os.Environ()
	if err := refuseNameArgs(nameArgs, kinds, environ); err != nil {
		fmt.Fprintf(stderr, "agent-secrets: %v; nothing was asked\n", err)
		return exitUsageError
	}
	grantID := *grant
	if !explicitGrant {
		var code int
		grantID, code = grantForCommand(ctx, c, signer, names, locations, *reason, ttl, *wait, *binding != "", src, stderr)
		switch code {
		case 0:
		case exitPending:
			return exitPending
		case exitDenied:
			return exitDenied
		default:
			return 1
		}
	}
	values, err := c.GrantValues(ctx, signer, grantID, releaseCall{
		Command: record.ClipCommand(command), Reason: *reason, auditRequired: explicitGrant,
	})
	if err != nil {
		if explicitGrant {
			return explicitGrantRefusal(stderr, base, grantID, names, err)
		}
		refuse(stderr, "agent-secrets", src(), err)
		return 1
	}
	if file, ok := signer.(*fileSigner); ok {
		if err := file.checkSelection(); err != nil {
			return sessionFailed(stderr, "agent-secrets", err)
		}
	}
	if len(locations) > 0 && !slices.Equal(values.Locations, locations) {
		if explicitGrant {
			fmt.Fprintf(stderr, "agent-secrets: grant %s for %s does not match --target; nothing was run\n", idWords(base, grantID), names[0])
			return exitUsageError
		}
		fmt.Fprintf(stderr, "agent-secrets: %s released %s without its --target, as a broker from before --target does; nothing was run: the broker is too old for --target\n", src(), names[0])
		return exitUsageError
	}
	if explicitGrant && values.Values == nil && values.Airlock == nil {
		fmt.Fprintf(stderr, "agent-secrets: grant %s for %s had an unreadable release receipt; nothing was run\n", idWords(base, grantID), strings.Join(names, ", "))
		return 1
	}
	if explicitGrant && values.ExpiresAt != nil && !time.Now().Before(*values.ExpiresAt) {
		fmt.Fprintf(stderr, "agent-secrets: grant %s for %s expired before use; nothing was run\n", idWords(base, grantID), strings.Join(names, ", "))
		return exitGrantMissing
	}
	var missing []string
	for _, name := range names {
		value, released := values.Values[name]
		if explicitGrant {
			released = strings.TrimSpace(value) != ""
		}
		if !released && values.Airlock != nil {
			held, present := values.Airlock.Names[name]
			released = present && (!explicitGrant || strings.TrimSpace(held.Value) != "")
		}
		if !released {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		if explicitGrant {
			fmt.Fprintf(stderr, "agent-secrets: grant %s released no usable value for %s; nothing was run\n", idWords(base, grantID), strings.Join(missing, ", "))
			return exitGrantMissing
		}
		fmt.Fprintf(stderr, "agent-secrets: the grant from %s released no value for %s; nothing was run\n", src(), strings.Join(missing, ", "))
		return 1
	}
	if explicitGrant {
		releasedCount := len(values.Values)
		if values.Airlock != nil {
			releasedCount += len(values.Airlock.Names)
		}
		if releasedCount != len(names) {
			fmt.Fprintf(stderr, "agent-secrets: grant %s released a different set of secrets than %s; nothing was run\n", idWords(base, grantID), strings.Join(names, ", "))
			return exitGrantMissing
		}
	}
	released, err := releasedVariables(environ, nameArgs, values.Values, values.Airlock)
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets: %v; nothing was run\n", err)
		return exitUsageError
	}
	if filepath.Base(command[0]) == "dispatch" {
		if token, ok := released.set["DISPATCH_TOKEN"]; ok {
			if strings.TrimSpace(strings.ReplaceAll(token, "\uFEFF", "")) == "" {
				fmt.Fprintln(stderr, "agent-secrets: the grant released an empty DISPATCH_TOKEN; nothing was run")
				return exitUsageError
			}
			if strings.TrimSpace(envValue(released.command(environ), "DISPATCH_URL")) == "" {
				fmt.Fprintln(stderr, "agent-secrets: DISPATCH_URL is required for a direct dispatch command with a released DISPATCH_TOKEN; nothing was run")
				return exitUsageError
			}
			if !values.sentAuditContext {
				fmt.Fprintln(stderr, "agent-secrets: the broker did not accept the release audit for this direct dispatch command; nothing was run")
				return exitUsageError
			}
			for _, name := range []string{
				"DISPATCH_TOKEN_FILE",
				"DISPATCH_TOKEN_BROKER",
				"DISPATCH_TOKEN_BROKER_READ",
				"DISPATCH_TOKEN_BROKER_AS_OF",
				"DISPATCH_BROKER_TOKEN_FILE",
				"DISPATCH_BROKER_DPOP_KEY_FILE",
				cipherclient.IdentityVar,
			} {
				delete(released.set, name)
				released.drop[name] = true
			}
		}
	}
	reportLeftOut(stderr, values.GitHubLeftOut)
	reportValueExpiry(stderr, values.ValueExpiresAt)

	var files airlockFiles
	if values.Airlock != nil {
		released.proxyUser = airlockCommandUser()
		if files, err = prepareProxyTrustForCommand(environ, released, values.Airlock, grantID, values.ExpiresAt, stderr); err != nil {
			fmt.Fprintf(stderr, "agent-secrets: %v; nothing was run\n", err)
			var refused *releaseRefusal
			if errors.As(err, &refused) {
				return exitUsageError
			}
			return 1
		}
	}
	childEnv, err := buildChildEnv(environ, released, values.Airlock, files)
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets: %v; nothing was run\n", err)
		return 1
	}

	fmt.Fprintf(stderr, "agent-secrets: %s from %s\n", strings.Join(names, ", "), src())
	switch signer := signer.(type) {
	case *fileSigner:
		if err := signer.checkSelection(); err != nil {
			return sessionFailed(stderr, "agent-secrets", err)
		}
	case *helperSigner:
		if err := signer.checkSelection(); err != nil {
			return sessionFailed(stderr, "agent-secrets", err)
		}
	}
	if err := syscall.Exec(path, command, childEnv); err != nil {
		fmt.Fprintf(stderr, "agent-secrets: exec %s: %v\n", command[0], err)
		return 1
	}
	return 0
}

func grantForCommand(ctx context.Context, c *client, signer Signer, names, locations []string, reason string, ttl *int, wait time.Duration, freshGrant bool, src func() source, stderr io.Writer) (string, int) {
	got, end := askAndWait(ctx, c, signer, names, locations, reason, ttl, wait, freshGrant, src, stderr)
	switch end {
	case askRefused:
		return "", 1
	case askStillWaiting:
		return "", exitPending
	}
	switch got.state {
	case "granted":
		if got.grantID != nil {
			return *got.grantID, 0
		}
		fmt.Fprintf(stderr, "agent-secrets: request %s was granted but its grant from %s is no longer live; request it again\n", got.shownID, src())
	case "pending":
		if got.pollErr != nil {
			fmt.Fprintf(stderr, "agent-secrets: the wait for request %s to %s ran out while its status could not be read: %v; nothing was run. %s\n", got.shownID, src(), got.pollErr, statusHint(c.baseURL, got.requestID))
		} else {
			fmt.Fprintf(stderr, "agent-secrets: request %s to %s is still waiting for approval; nothing was run. %s\n", got.shownID, src(), statusHint(c.baseURL, got.requestID))
		}
		return "", exitPending
	case "denied":
		fmt.Fprintf(stderr, "agent-secrets: request %s to %s was denied%s\n", got.shownID, src(), deniedBecause(c.baseURL, got.detail))
		projectHint(stderr, got.detail)
		return "", exitDenied
	case "cancelled", "expired":
		fmt.Fprintf(stderr, "agent-secrets: request %s to %s was %s\n", got.shownID, src(), got.state)
	default:
		fmt.Fprintf(stderr, "agent-secrets: request %s to %s is in unexpected state %s\n", got.shownID, src(), c.baseURL.Words(strconv.Quote(got.state)))
	}
	return "", 1
}

func explicitGrantRefusal(stderr io.Writer, base cipheraddr.Address, grantID string, names []string, err error) int {
	reason := "the broker could not release the grant"
	grantMissing := false
	var refusal *apiError
	if errors.As(err, &refusal) {
		reason = fmt.Sprintf("the broker refused the release (HTTP %d)", refusal.Status)
		switch {
		case refusal.Status == http.StatusForbidden && refusal.Code == "GRANT_NOT_LIVE":
			reason, grantMissing = "the grant is no longer live (GRANT_NOT_LIVE)", true
		case refusal.Status == http.StatusForbidden && refusal.Code == "NOT_YOURS":
			reason, grantMissing = "the grant belongs to a different enrollment (NOT_YOURS)", true
		case callRefused(err):
			reason = "the broker refused the release audit"
		}
	}
	fmt.Fprintf(stderr, "agent-secrets: grant %s for %s: %s; nothing was run\n", idWords(base, grantID), strings.Join(names, ", "), reason)
	if grantMissing {
		return exitGrantMissing
	}
	return 1
}

type waitClock struct {
	wait time.Duration
	at   time.Time
	set  bool
}

func (w *waitClock) deadline() time.Time {
	if !w.set {
		w.at, w.set = pollNow().Add(w.wait), true
	}
	return w.at
}

func awaitDecision(ctx context.Context, c *client, signer Signer, requestID, shownID string, judging bool, deadline time.Time, src func() source, stderr io.Writer) (status RequestStatus, pollErr, err error) {
	status.State, status.JudgeDeciding = "pending", judging
	backoff := 2 * time.Second
	for status.State == "pending" {
		remaining := deadline.Sub(pollNow())
		if remaining <= 0 {
			break
		}
		asked := min(pollWaitLimit, int((remaining+time.Second-1)/time.Second))
		sent := pollNow()
		read, _, readErr := c.GetRequest(ctx, signer, requestID, asked)
		switch {
		case readErr == nil:
			pollErr = nil
			if judging && !read.JudgeDeciding && read.State == "pending" {
				fmt.Fprintf(stderr, "agent-secrets: the model judge could not decide it; %s\n", waitingOn(c.baseURL, read.Approver, read.ApproveURL, false))
				judging = false
			}
			status = read
		case retryable(readErr):
			if pollErr == nil {
				fmt.Fprintf(stderr, "agent-secrets: %s; still waiting for request %s\n", refusalText(src(), readErr), shownID)
			}
			pollErr = readErr
		default:
			return status, pollErr, readErr
		}
		if status.State == "pending" && pollNow().Sub(sent) < time.Duration(asked)*time.Second {
			pollBackoff(min(backoff, deadline.Sub(pollNow())))
			backoff = nextBackoff(backoff)
		}
	}
	return status, pollErr, nil
}

type kindsRead int

const (
	kindsDeclared kindsRead = iota
	kindsTooOld
	kindsUnread
)

func readKinds(ctx context.Context, c *client, dotted string, stderr io.Writer) (source, []SettingsKind, kindsRead) {
	read := brokerSource(c.baseURL)
	settings, err := c.Settings(ctx)
	var refused *apiError
	switch {
	case err == nil:
		read = read.withSettings(settings)
	case errors.As(err, &refused) && refused.Status == http.StatusNotFound:
	default:
		fmt.Fprintf(stderr, "agent-secrets: %s could not say which kinds it declares (GET /v1/settings), which the dotted name %s needs: %v; nothing was asked\n", read, dotted, err)
		return source{}, nil, kindsUnread
	}
	if settings.Kinds == nil {
		fmt.Fprintf(stderr, "agent-secrets: %s declares no kinds, as a broker from before the kinds does; nothing was asked: the broker is too old for the dotted name %s\n", read, dotted)
		return source{}, nil, kindsTooOld
	}
	return read, settings.Kinds, kindsDeclared
}

const projectNotNamedHint = "agent-secrets: this secret belongs to a private project this session does not name; start the session with " +
	cipherclient.ProjectsVar + " naming that project (its owner, or `agent-secrets secret show NAME` under a credential that reads the store, says which)"

func projectHint(stderr io.Writer, detail *string) {
	if detail != nil && strings.Contains(*detail, policy.ReasonProjectNotNamed) {
		fmt.Fprintln(stderr, projectNotNamedHint)
	}
}

func reportLeftOut(stderr io.Writer, leftOut map[string]map[string][]string) {
	for _, name := range slices.Sorted(maps.Keys(leftOut)) {
		for _, account := range slices.Sorted(maps.Keys(leftOut[name])) {
			fmt.Fprintf(stderr, "agent-secrets: the profile %s left out %s for %s, since the installation there does not hold them\n",
				redact.OneLine(name), redact.OneLine(strings.Join(leftOut[name][account], ", ")), redact.OneLine(account))
		}
	}
}

func reportValueExpiry(stderr io.Writer, expiresAt map[string]time.Time) {
	for _, name := range slices.Sorted(maps.Keys(expiresAt)) {
		fmt.Fprintf(stderr, "agent-secrets: the value of %s expires at %s\n", redact.OneLine(name), expiresAt[name].UTC().Format(time.RFC3339))
	}
}

var sessionIdentityVars = map[string]bool{
	"AGENT_SECRETS_URL":         true,
	"AGENT_SECRETS_HELPER_SOCK": true,
	"AGENT_SECRETS_KEY_DIR":     true,
}

func buildChildEnv(environ []string, released releasedEnv, release *AirlockRelease, files airlockFiles) ([]string, error) {
	set := make(map[string]string, len(released.set))
	maps.Copy(set, released.set)
	if release != nil {
		vars, err := airlockVars(environ, released, release, files)
		if err != nil {
			return nil, err
		}
		maps.Copy(set, vars)
	}
	envp := make([]string, 0, len(environ)+len(set))
	for _, e := range environ {
		key, value, ok := strings.Cut(e, "=")
		if !ok {
			continue
		}
		tokenFileMode := key == cipherclient.IdentityVar && strings.TrimFunc(value, func(r rune) bool {
			return r == '\uFEFF' || (r != '\u0085' && unicode.IsSpace(r))
		}) == cipherclient.IdentityTokenFile
		if strings.HasPrefix(key, "AGENT_SECRETS_") && !sessionIdentityVars[key] && !tokenFileMode {
			continue
		}
		if _, ours := set[key]; ours || released.drop[key] {
			continue
		}
		envp = append(envp, e)
	}
	for _, name := range slices.Sorted(maps.Keys(set)) {
		envp = append(envp, name+"="+set[name])
	}
	return envp, nil
}
