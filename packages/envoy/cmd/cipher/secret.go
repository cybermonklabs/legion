// packages/envoy/cmd/cipher/secret.go
//
// The secret forms: a person or an agent reads and writes agent secrets in the store the broker's
// `store` setting names, opened from the store registry (AWS Secrets Manager, GCP Secret Manager or
// a local stack's memory store), under the credential its environment gives it, whatever kind of
// identity that is, then asks the broker to reread each one written, so the change is served at
// once. The broker is asked only for its settings (GET /v1/settings: the namespace, key and which
// store it uses) and for the reread; every read and write is the caller's own call to the store,
// which the store's own IAM decides. The reread is signed with a broker identity this process
// already holds (heldSigner), since the broker says what it now serves only to a session; with
// none, or where that proof fails, it goes unsigned, and the broker takes it all the same.
package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"text/tabwriter"
	"time"
	"unicode/utf8"

	"golang.org/x/term"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/backends"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/shellword"
)

type secretForm struct {
	help command
	run  func(secretstore.WriterOptions, []string, io.Writer, io.Writer) int
}

// secretForms is the one table for dispatch, form names and help text.
var secretForms []secretForm

func init() {
	// Register after variable initialization: the handlers use commands for help.
	secretForms = []secretForm{
		{command{"secret list", "agent-secrets secret list [--json]",
			"List every agent secret, under the environment's cloud credential: its name, owner, tier, type,\nproject, project channels, max grant, default grant, whether it has a value, and its deletion\nonce it is deleted, with the earliest purge beside it on Secrets Manager; --json also prints\neach one's store, secret name, github-owners, requesters, scopes, admin mark, proxy kind, proxy\nnarrowing, whether it carries the project tags' rollback guard and the kinds' rollback guard,\nand its created and last-changed times where the store gives them. Name the store the rows are\nin."}, cmdSecretList},
		{command{"secret show", "agent-secrets secret show NAME [--json]",
			"Print an agent secret's name, store, secret name, owner, tier, type, github-owners,\nrequesters, scopes, admin mark, project, project channels, whether it carries the project\ntags' rollback guard, max grant, default grant, its created and last-changed times, its\nguidance, who decides a request for it, its proxy kind and proxy narrowing, whether it carries\nthe kinds' rollback guard, its deletion once it is deleted, with the earliest purge beside it\non Secrets Manager, and its versions; --json prints those and whether it has a value.\nBeside the stored metadata, print the broker's effective judge-tier metadata: each cap and its\nsource or profile origin, and each judged profile made from the secret, sorted by name. NAME\nmay name a judged profile, whose source's stored metadata is printed.\nGuidance prints on one data line. --json preserves its text as escaped JSON.\nNever read or print the secret's value."}, cmdSecretShow},
		{command{"secret create", "agent-secrets secret create NAME --owner me|shared|EMAIL|group:EMAIL --tier agent|judge|human [--type " + strings.Join(policy.Types, "|") + "|none] [--github-owners LOGINS] [--requesters LIST] [--scopes LIST] [--admin true] [--project KEY] [--project-channels slack] [--max-grant DURATION] [--default-grant session] [--guidance TEXT] [--proxy KIND] [--proxy-narrowed true]",
			"Create an agent secret under the environment's cloud credential, then ask the broker to serve it.\n--owner me is the email of the person that credential names, and is refused where it names\nnone; --owner EMAIL names the owning person by email; --owner group:EMAIL names the owning\nGoogle group by its lowercase email. --project KEY makes it a secret of that\nDispatch project: a private project's secret goes only to a session that names the project.\n--project-channels slack marks a Slack bot token: a session whose credential names a private\nproject posts with it only to the Slack channels that project's owner named. Beside either,\nthe requesters tag also holds " + policy.RequestersRollbackGuard + ", which a broker from before\nthose tags refuses rather than serve the secret to every session.\n--tier judge requires nonblank --guidance and an explicit --max-grant from 1s through 15m.\nThe model decides each judge key under its own guidance. Only unresolved keys go to their people.\nThe whole final metadata is checked before any write.\n--proxy KIND names a kind of the broker's profiles\nfile: a session then gets a placeholder, and the broker's proxy puts the credential\ninto the calls the kind allows. --proxy-narrowed true marks a secret served only through\nits one profile, whose allow narrows the kind's. Beside either, the requesters tag also\nholds " + policy.KindsRollbackGuard + ", which a broker from before the kinds refuses rather\nthan release the secret as its value. Read its value from standard input, or\ntype it at a prompt with echo off."}, cmdSecretCreate},
		{command{"secret set", "agent-secrets secret set NAME",
			"Set a new agent-secret value under the environment's cloud credential. Then ask the broker to\nserve it. Read the value from standard input, or type it at a prompt with echo off.\nWhen the store's answer leaves open whether the write landed, this form says so, asks the broker\nto reread the secret, and exits 1; run this set again to be sure the value is stored, since\nsecret show reads no values."}, cmdSecretSet},
		{command{"secret retag", "agent-secrets secret retag NAME [--owner me|shared|EMAIL|group:EMAIL] [--tier agent|judge|human] [--type " + strings.Join(policy.Types, "|") + "|none] [--github-owners LOGINS|none] [--requesters LIST|none] [--scopes LIST|none] [--admin true|none] [--project KEY|none] [--project-channels slack|none] [--max-grant DURATION|none] [--default-grant session|none] [--guidance TEXT|none] [--proxy KIND|none] [--proxy-narrowed true|none]",
			"Change an agent secret's owner, tier, type, GitHub owners, requesters, scopes, admin mark,\nproject, project channels, max grant, default grant, guidance, proxy kind or proxy\nnarrowing under the environment's cloud credential. Then ask the broker to reread it.\n--tier judge requires nonblank guidance and an explicit max-grant from 1s through 15m.\nThe model decides each judge key under its own guidance. Only unresolved keys go to their people.\nCheck the whole final metadata before any write, including removals.\nnone removes a type, GitHub owners, requesters, scopes, the admin mark, a project,\nproject channels, a max grant, a default grant, the guidance, the proxy kind\nor the proxy narrowing, in a retag of its own.\nChange a judge key to another tier before removing its guidance or max-grant.\nWhile the secret carries a project or project channels, the requesters tag holds\n" + policy.RequestersRollbackGuard + " after its list, and --requesters none keeps it; it goes with\nthe last of those two tags. While it carries a proxy kind or proxy narrowing, the requesters\ntag holds " + policy.KindsRollbackGuard + " after its list and that guard, kept and taken out\nthe same way. An administrator changes a shared secret's owner and tier. This\nCLI cannot tell whether a requesters entry naming a service is one the deployment registers: it\nholds no list of them, so the broker's answer to the reread is what catches an unregistered name,\nprinting its refusal and its reason, and the retag exits 1 with the tag written."}, cmdSecretRetag},
		{command{"secret delete", "agent-secrets secret delete NAME",
			"Schedule the agent secret NAME's deletion, restorable for 30 days, under the environment's\ncloud credential, then ask the broker to stop serving it at once.\nWhen the store's answer leaves open whether the write landed, this form says so, asks the broker\nto reread the secret, and exits 1; read whether it is deleted now with secret show."}, cmdSecretDelete},
		{command{"secret restore", "agent-secrets secret restore NAME",
			"Cancel the agent secret NAME's scheduled deletion under the environment's cloud credential,\nthen ask the broker to serve it again at once.\nWhen the store's answer leaves open whether the write landed, this form says so, asks the broker\nto reread the secret, and exits 1; read whether it is deleted now with secret show."}, cmdSecretRestore},
	}
	execForm := commands[len(commands)-1]
	commands = commands[:len(commands)-1]
	for _, form := range secretForms {
		commands = append(commands, form.help)
	}
	commands = append(commands, execForm)
}

func secretFormNames() string {
	var names strings.Builder
	for i, form := range secretForms {
		if i != 0 {
			names.WriteString(", ")
		}
		names.WriteString(strings.TrimPrefix(form.help.name, "secret "))
	}
	return names.String()
}

// sharedRetagRefused is what a refused retag of a shared secret, or of one the person asked to make
// shared, adds to AWS's own refusal: IAM lets only an administrator set a shared secret's owner or
// tier.
const sharedRetagRefused = "a shared secret's owner and tier are an administrator's to change"

// removedJudgeFlag names a flag no secret form takes: a key's judge tier, with its guidance and its
// max-grant (--tier judge, --guidance and --max-grant), holds what it set.
const removedJudgeFlag = "judge"

// cmdSecret dispatches the secret forms, each opening its store with each store's production
// collaborators (the zero options of every store) and running every child it starts through
// runChild.
func cmdSecret(args []string, stdout, stderr io.Writer) int {
	return runSecretForms(secretstore.WriterOptions{Run: runChild}, args, stdout, stderr)
}

// runSecretForms dispatches the secret forms, each opening its store with opts: the writer
// options, whose stores' zero values are their production collaborators; a test passes the fakes
// it arms (runSecretOn).
func runSecretForms(opts secretstore.WriterOptions, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintf(stderr, "agent-secrets secret: a form is required: %s\n", secretFormNames())
		return exitUsageError
	}
	switch args[0] {
	case "-h", "-help", "--help":
		for i, form := range secretForms {
			if i > 0 {
				fmt.Fprintln(stderr)
			}
			writeCommandHelp(stderr, form.help)
		}
		return 0
	}
	// --profile was a flag of the AWS backend (cybermonklabs/legion#1833) until #4130; the
	// tool now reads the store credential from the environment, as the cloud's own tools do, so a
	// form given --profile is a usage error naming, for each store the registry holds, the
	// variables to use instead, and those that outrank them (profileRefusal).
	for _, a := range args[1:] {
		flagName, _, _ := strings.Cut(a, "=")
		if strings.HasPrefix(flagName, "-") && strings.TrimLeft(flagName, "-") == policy.LegacyTypeTag {
			fmt.Fprintf(stderr, "agent-secrets secret: flag provided but not defined: -%s; use --type on secret create or retag\n", policy.LegacyTypeTag)
			return exitUsageError
		}
		// A form given the removed judge flag (removedJudgeFlag) is a usage error naming what
		// holds its place, as the legacy type tag's is.
		if strings.HasPrefix(flagName, "-") && strings.TrimLeft(flagName, "-") == removedJudgeFlag {
			fmt.Fprintf(stderr, "agent-secrets secret: --%s is gone; use --tier judge with --guidance and --max-grant on secret create or retag\n", removedJudgeFlag)
			return exitUsageError
		}
		if a == "--profile" || strings.HasPrefix(a, "--profile=") {
			var hints []secretstore.ProfileHint
			for _, b := range backends.All() {
				if hint, ok := b.ProfileHint(); ok {
					hints = append(hints, hint)
				}
			}
			fmt.Fprintln(stderr, profileRefusal(hints))
			return exitUsageError
		}
	}
	for _, form := range secretForms {
		if form.help.name == "secret "+args[0] {
			return form.run(opts, args[1:], stdout, stderr)
		}
	}
	// The argument is not printed, as cmdGroup's is not.
	fmt.Fprintf(stderr, "agent-secrets secret: unknown form (not printed); the forms are %s\n", secretFormNames())
	return exitUsageError
}

// profileRefusalPrefix opens the --profile refusal, whatever stores the registry holds.
const profileRefusalPrefix = "agent-secrets secret: --profile is not a flag: agent-secrets reads the store credential from the environment, as the cloud's own tools do. "

// profileRefusal is the --profile refusal: profileRefusalPrefix, then each store's clause in the
// order of its Rank, joined by "; ", the first letter upper-cased, and a full stop.
func profileRefusal(hints []secretstore.ProfileHint) string {
	hints = slices.Clone(hints)
	slices.SortStableFunc(hints, func(a, b secretstore.ProfileHint) int { return cmp.Compare(a.Rank, b.Rank) })
	clauses := make([]string, 0, len(hints))
	for _, hint := range hints {
		clauses = append(clauses, hint.Clause)
	}
	text := strings.Join(clauses, "; ")
	if text == "" {
		return strings.TrimSuffix(profileRefusalPrefix, " ")
	}
	return profileRefusalPrefix + strings.ToUpper(text[:1]) + text[1:] + "."
}

// requireTrustedBrokerURL refuses a non-https broker URL unless the broker's host is loopback
// (127.0.0.0/8, ::1 or localhost), for the two paths that act on the broker's settings: the
// secret forms, which openSession gates, and the machine source, which reads the audience its
// identity token is minted for (machineSource). The exec form's other calls and the pod paths
// keep today's behaviour, and a form's -h, which never opens a session, is unaffected. The
// settings steer a write and choose whom the machine's identity token is good for, so a
// plain-http broker a network attacker can answer is refused before the first call; an
// unparseable URL is left to the client, which names it. It reads the address (Raw) only to
// parse its scheme and host, and names it as the Address prints.
func requireTrustedBrokerURL(base cipheraddr.Address) error {
	if base.Empty() {
		return nil
	}
	u, err := url.Parse(base.Raw())
	if err != nil {
		return nil
	}
	if u.Scheme == "https" || (u.Scheme == "http" && isLoopbackHost(u.Hostname())) {
		return nil
	}
	return usageErr{fmt.Errorf("AGENT_SECRETS_URL %q must be https, or http only when the broker's host is loopback (127.0.0.1, [::1] or localhost): this client acts on the broker's settings (the store a secret form writes, the audience of the identity token this machine mints), so a plain-http broker on the network is refused", base)}
}

// isLoopbackHost reports whether host is "localhost" (any case) or a loopback IP literal
// (127.0.0.0/8 or ::1).
func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.IsLoopback()
}

// usageErr is a secret form's usage error, which exits 2.
type usageErr struct{ error }

// secretFail prints a secret form's failure and answers its exit code: 2 for a usage error, 1 for
// anything else.
func secretFail(stderr io.Writer, form string, err error) int {
	fmt.Fprintf(stderr, "agent-secrets %s: %v\n", form, err)
	var usage usageErr
	if errors.As(err, &usage) {
		return exitUsageError
	}
	return 1
}

// secretFlagValues are the secret forms' flags that take a value.
var secretFlagValues = map[string]bool{"owner": true, "tier": true, "type": true, "github-owners": true, "requesters": true, "scopes": true, "admin": true, "project": true, "project-channels": true, "max-grant": true, "default-grant": true, "guidance": true, "proxy": true, "proxy-narrowed": true}

// secretFlags is form's flag set. The store credential comes from the environment, never a flag
// (cmdSecret refuses --profile), so no form registers one for it.
func secretFlags(form string, stderr io.Writer) *flagSet {
	return newFlagSet(form, stderr)
}

// secretName is the one NAME a form takes, and its slug: the secret's name under the prefix. A
// NAME that is no secret name is refused with the rule it broke and not printed, as a tag flag's
// value is not (valueNotPrinted): a NAME is where a person who pasted the value in place of the
// name puts it.
func secretName(positional []string) (name, slug string, err error) {
	if len(positional) != 1 {
		return "", "", usageErr{errors.New("exactly one secret NAME is required")}
	}
	slug, err = policy.NameToSlug(positional[0])
	if err != nil {
		return "", "", usageErr{fmt.Errorf("NAME (not printed): %w", err)}
	}
	return positional[0], slug, nil
}

// secretStdin is where create and set read a secret's value from; tests replace it.
var secretStdin io.Reader = os.Stdin

// stdinTerminal answers r's file descriptor when r is a terminal, where create and set prompt for
// the value instead of reading r to its end; tests replace it.
var stdinTerminal = func(r io.Reader) (fd int, ok bool) {
	f, isFile := r.(*os.File)
	if !isFile || !term.IsTerminal(int(f.Fd())) {
		return 0, false
	}
	return int(f.Fd()), true
}

// Unix core protection stays in place for the process lifetime, including after
// a prompt or piped value reaches the AWS client.
var disableCoreDumps = sync.OnceValue(preventCoreDumps)

// readHidden reads one hidden line from terminal fd, less its line ending; tests
// replace it. It calls prompt to show the label once it holds the terminal with echo
// off, so a prompt started in the background shows nothing over the shell's own line.
// The reader drains bracketed pastes through their end, and input following an
// unbracketed line through a bounded quiet window. deadline, when it is not the zero
// time, is when the read gives up with errValueTimedOut; the zero time sets no bound.
var readHidden = readHiddenAtTerminal

// onSignalDeath, while set, runs once just before a hang-up, an interrupt, a quit or a termination
// ends the form by that signal (endBySignal). Create sets it from before it asks the store to make
// the secret until that secret holds its value or the discard has run (pendingCreate.watch,
// pendingCreate.interrupted), so a signal in that stretch deletes the empty secret rather than
// leaving it, and says what the create left; nil otherwise.
var onSignalDeath func()

// errMoreThanOneLine is readHidden's answer when more input followed the first line at the prompt,
// as a paste of a value of more than one line does: the prompt reads one line, and the rest would
// reach the shell once the form exits.
var errMoreThanOneLine = errors.New("more than one line was entered at the prompt")

// errPasteCutShort is readHidden's answer when the terminal hung up inside a bracketed paste,
// before its closing mark, or when the paste fell quiet for maxPasteDrain without its closing mark
// coming: what was read is not the whole value, so none of it is.
var errPasteCutShort = errors.New("the paste was cut short before its closing mark")

// errValueCutShort is readHidden's answer when the terminal hung up outside a paste, before the
// person ended the value: what was typed is not necessarily all they meant to enter.
var errValueCutShort = errors.New("the terminal hung up before the value ended")

// A stop discards what the terminal holds unread (the watcher's flush) without a count of
// how much. The entire entry must be refused, even when the reader had already received a prefix.
var errPromptStopped = errors.New("the terminal stopped while reading the value")

// errValueTimedOut is readSecretValue's answer, from either arm, when no whole value came before
// its deadline.
var errValueTimedOut = errors.New("no value came in time")

// valueDeadlineNotice is the reason the value prompt hands onDiscard when the value deadline passes
// with an entry under way (it is errValueTimedOut): whether a bracketed paste was open then, inside
// which a signal key is pasted text, and the byte of the interrupt key that ends the process by
// SIGINT, 0 where no key does (none set, SIGINT inherited as ignored, or a terminal that is not
// this process's controlling one). The notice names only what ends the entry from there.
type valueDeadlineNotice struct {
	inPaste   bool
	interrupt byte
}

func (valueDeadlineNotice) Error() string { return errValueTimedOut.Error() }

func (valueDeadlineNotice) Is(target error) bool { return target == errValueTimedOut }

// ends says how the entry under way ends, and so when a create deletes the empty secret it made:
// a paste must end before Enter can end the entry; the interrupt key, where it ends the process,
// deletes it at once; and where it does not, ending the process does.
func (n valueDeadlineNotice) ends() string {
	switch {
	case n.inPaste:
		return "this entry ends: finish the paste, then press Enter, and the create deletes it then"
	case n.interrupt != 0:
		return "you press Enter to end this entry, and the create deletes it then; " + keyName(n.interrupt) + " deletes it now"
	}
	return "you press Enter to end this entry, or end this process (close this terminal, or send it SIGTERM), and the create deletes it then"
}

// keyName is what a person calls the key that sends c: a control byte by its own name or its
// Ctrl- chord (promptControlByteError.name, "Ctrl-C" for 0x03), a printable character as that key
// ("the Z key", the space bar), and any other byte by its number.
func keyName(c byte) string {
	switch {
	case c < 0x20 || c == 0x7f:
		return promptControlByteError{c: c}.name()
	case c == ' ':
		return "the space bar"
	case c < 0x7f:
		return fmt.Sprintf("the %c key", c)
	}
	return fmt.Sprintf("the key that sends byte 0x%02x", c)
}

// valueReadWindow is how long `secret create` reads the value of the secret it made before it
// gives up and discards that secret: policy.PendingValueWindow, the time the broker holds such a
// secret as waiting for its value (pending-value), so the create ends its read when the broker
// stops waiting. The create counts it from before the store made the secret, so its read never
// outlasts the broker's window, and hands readSecretValue the moment it ends. Tests shorten it.
var valueReadWindow = policy.PendingValueWindow

// promptClock is the clock of a create's value window and of the prompt's value deadline: the
// window's start (runCreate), the refusal of a value read whole after its deadline
// (readSecretValue), the bound of a piped value's read (readAllBy), and the prompt's reads of the
// deadline and the timer that wakes it there (readHiddenAtTerminal). Tests swap it for a
// clocktest fake; production never sets it.
var promptClock = clock.Real()

// errNoForeground is readHidden's answer when its process group is orphaned while it waits in the
// background (the shell that started it has gone): no shell can ever hand it the terminal, so it
// refuses before showing anything rather than waiting forever.
var errNoForeground = errors.New("no shell can bring the value prompt to the foreground of this terminal")

// errNoValuePrompt is readHidden's answer on a platform the value prompt does not run on
// (secret_prompt_other.go): the value must be piped in.
var errNoValuePrompt = errors.New("no value prompt is available on this platform")

// promptControlByteError is an unhandled control byte typed or pasted at the prompt: c, the first
// one the line held, and whether the value held text before it (textBefore) and after it
// (textAfter), which say where it came. Its parts let the form turn the reader error into a usage
// error that names the invisible input and where it is, so a person can tell a Tab a paste added
// at an end from one inside the value.
type promptControlByteError struct {
	c                     byte
	textBefore, textAfter bool
}

// Error names the byte by its number and its name, and where it came, with the note, for a Tab at
// one end, that a paste often adds one there.
func (e promptControlByteError) Error() string {
	name := e.name()
	article := "a"
	if strings.ContainsRune("AEIOU", rune(name[0])) {
		article = "an"
	}
	where := "inside the value"
	switch {
	case !e.textBefore && !e.textAfter:
		where = "as the whole value"
	case !e.textAfter:
		where = "at the end of the value"
	case !e.textBefore:
		where = "at the start of the value"
	}
	note := ""
	if e.c == '\t' && e.textBefore != e.textAfter {
		note = ", where a paste often adds one"
	}
	return fmt.Sprintf("the control byte 0x%02x cannot be typed at the prompt: %s %s %s%s", e.c, article, name, where, note)
}

// name is what a person calls the byte: the key that sends it where it has a name of its own, and
// the Ctrl- chord that types it otherwise.
func (e promptControlByteError) name() string {
	switch e.c {
	case 0x00:
		return "NUL"
	case '\b':
		return "Backspace"
	case '\t':
		return "Tab"
	case '\v':
		return "vertical tab"
	case '\f':
		return "form feed"
	case 0x1b:
		return "Escape"
	case 0x7f:
		return "Delete"
	}
	return "Ctrl-" + string(rune('@'+e.c))
}

// readSecretValue reads the value of the secret name for a form, giving up with
// errValueTimedOut at deadline, or never where deadline is the zero time; a value read whole only
// after deadline is refused the same way. At a terminal it prompts on stderr, once it holds the
// terminal with echo off, naming deadline where there is one, and reads one line (readHidden),
// as `gh secret set` does, so the value never shows on the screen; a value of more than one line
// is refused there, naming pipeTo, the form's own command line (shellword.Command) with the value piped
// in. Otherwise it reads all of secretStdin.
//
// Both arms then meet one tail: it refuses a value that is not valid UTF-8, whichever arm read
// it, and then reads the value once, by policy.TrimLineEnding, the broker's own rule, so a value
// stored through this client and a value stored by any other writer are spent alike — the broker
// reads what it releases by that same rule, and a reader of its own here would drift from it.
// Where the rule changed nothing — a value the rule leaves alone, a PEM one among them — one
// final line feed goes, which is what
// this reader has always removed, so `echo` and a file ending in a newline give the value without
// one. A line typed at the prompt carries no ending at all, so the terminal arm meets the
// fallback and nothing else. An empty value is a usage error either way, in its own arm's words.
func readSecretValue(name, pipeTo string, deadline time.Time, stderr io.Writer) (string, error) {
	if err := disableCoreDumps(); err != nil {
		return "", err
	}
	// value is what the arm read, and empty the refusal of a value that is empty once read.
	var value, empty string
	if fd, ok := stdinTerminal(secretStdin); ok {
		prompted := false
		line, err := readHidden(fd, deadline, func() {
			prompted = true
			if !deadline.IsZero() {
				fmt.Fprintf(stderr, "Enter the value by %s, %s after the create, or nothing is stored.\n", deadline.Format("15:04:05 MST"), valueWindowText())
			}
			fmt.Fprintf(stderr, "Value for %s: ", name)
		}, func(reason error) {
			// Only a create's read has a deadline, and only where it made the secret first (GCP):
			// the prompt reads on until this entry ends, and the create deletes that empty secret
			// only then, or at once on a signal that ends the process (pendingCreate.interrupted).
			var timedOut valueDeadlineNotice
			if errors.As(reason, &timedOut) {
				fmt.Fprintf(stderr, "\nThe value deadline passed with an entry under way: no value came within %s of the create, so none is stored. The empty secret %s stays in the store until %s. Then run %s again and type the whole value.\n", valueWindowText(), name, timedOut.ends(), pipeTo)
				return
			}
			fmt.Fprintf(stderr, "\nNothing was stored. Press Enter to finish discarding this entry, then run %s again and type the whole value.\n", pipeTo)
		})
		if prompted {
			// Echo is off, so the line ending the person typed never reached the screen.
			fmt.Fprintln(stderr)
		}
		if errors.Is(err, errMoreThanOneLine) {
			return "", usageErr{fmt.Errorf("a value of more than one line must be piped in: %s < FILE", pipeTo)}
		}
		if errors.Is(err, errPromptStopped) {
			return "", usageErr{fmt.Errorf("nothing was stored: %w; run %s again and type the whole value", err, pipeTo)}
		}
		if errors.Is(err, errNoForeground) || errors.Is(err, errNoValuePrompt) {
			return "", usageErr{fmt.Errorf("%w; pipe the value in: %s < FILE", err, pipeTo)}
		}
		var control promptControlByteError
		if errors.As(err, &control) {
			return "", usageErr{fmt.Errorf("%w. Nothing was stored, and the value was not trimmed: enter it again without the %s, or, if the %s is part of it, pipe the value in: %s < FILE", control, control.name(), control.name(), pipeTo)}
		}
		if errors.Is(err, errValueTimedOut) {
			return "", valueTimedOut(pipeTo)
		}
		if err != nil {
			return "", fmt.Errorf("read the value at the terminal: %w", err)
		}
		value, empty = string(line), "no value was entered at the prompt"
	} else {
		data, err := readAllBy(secretStdin, deadline)
		if errors.Is(err, errValueTimedOut) {
			return "", valueTimedOut(pipeTo)
		}
		if err != nil {
			return "", fmt.Errorf("read the value from standard input: %w", err)
		}
		value, empty = string(data), "the value is read from standard input, which was empty"
	}
	// The prompt reads on through a paste, and through what follows the line, however long that
	// takes, so a value can come whole only after the deadline: it did not come in time, and a
	// create stores no value once the broker has stopped holding its secret as waiting for one.
	if !deadline.IsZero() && !promptClock.Now().Before(deadline) {
		return "", valueTimedOut(pipeTo)
	}
	if !utf8.ValidString(value) {
		return "", usageErr{errors.New("the value must be valid UTF-8")}
	}
	stored, changed := policy.TrimLineEnding(value)
	if !changed {
		stored = strings.TrimSuffix(stored, "\n")
	}
	if stored == "" {
		return "", usageErr{errors.New(empty)}
	}
	return stored, nil
}

// valueTimedOut is the error a create's read of its value ends with at its deadline: nothing was
// stored, how long the read lasted, and the command to run again. It is no usage error: the
// command was right, and the person or the pipe was too slow.
func valueTimedOut(pipeTo string) error {
	return fmt.Errorf("nothing was stored: %w, within %s of the create, as long as the broker holds a new secret waiting for its value, so the create gave up; run %s again", errValueTimedOut, valueWindowText(), pipeTo)
}

// valueWindowText is valueReadWindow as a line says it: whole minutes as such ("10 minutes"), any
// other length as Go writes it.
func valueWindowText() string {
	if valueReadWindow >= time.Minute && valueReadWindow%time.Minute == 0 {
		return fmt.Sprintf("%d minutes", valueReadWindow/time.Minute)
	}
	return valueReadWindow.String()
}

// readAllBy reads all of r, or answers errValueTimedOut at deadline when r has not ended by then;
// the zero deadline reads with no bound. A read it gives up on stays blocked, which costs nothing:
// the form ends at once.
func readAllBy(r io.Reader, deadline time.Time) ([]byte, error) {
	if deadline.IsZero() {
		return io.ReadAll(r)
	}
	type read struct {
		data []byte
		err  error
	}
	done := make(chan read, 1)
	go func() {
		data, err := io.ReadAll(r)
		done <- read{data, err}
	}()
	timer := promptClock.NewTimer(deadline.Sub(promptClock.Now()))
	defer timer.Stop()
	select {
	case got := <-done:
		return got.data, got.err
	case <-timer.C():
		return nil, errValueTimedOut
	}
}

// noteEdgeSpaces prints, once a form has stored value as name's value, one line on stderr when
// value starts or ends with a space: a space can be part of a secret, so the form stores the value
// as given, neither trimmed nor refused, but one at an end is more often a paste's or a typing
// slip than the secret's own, and nothing else shows it. The line names the secret and the end,
// never the value.
func noteEdgeSpaces(stderr io.Writer, form, name, value string) {
	starts, ends := strings.HasPrefix(value, " "), strings.HasSuffix(value, " ")
	var where string
	switch {
	case starts && ends:
		where = "starts and ends"
	case starts:
		where = "starts"
	case ends:
		where = "ends"
	default:
		return
	}
	fmt.Fprintf(stderr, "agent-secrets %s: the value of %s %s with a space; it was stored as given, the space included\n", form, name, where)
}

// checkValueFor refuses value, which a secret of type (a policy.Types entry) holds or is about to
// hold, when the broker's minter for type would refuse it: it decodes
// the value by the broker's own rule (policy.DecodeValue: the value its release hands that
// minter, decoded with secrets.ParseValue, the decoder every minter calls), so the refusal names
// what is wrong in the minter's own words and never quotes the value. Create and set call it
// before they write, and retag on the value it read (checkRetagValue); a refusal is a usage
// error, as readSecretValue's refusals of a value are.
func checkValueFor(secretType, value string) error {
	if err := policy.DecodeValue(secretType, value); err != nil {
		return usageErr{fmt.Errorf("the broker refuses this value as %s secret's, so nothing is written: %w", withArticle(secretType), err)}
	}
	return nil
}

// withArticle is type, a type tag's value, after the article it takes, by its first letter: "a
// github-app", "an azure-login". A message that names a type it holds in a variable writes it
// through this, since the types do not all take "a".
func withArticle(secretType string) string {
	if secretType != "" && strings.ContainsRune("aeiou", rune(secretType[0])) {
		return "an " + secretType
	}
	return "a " + secretType
}

// formatTime is t in UTC as RFC 3339, or "-" when Secrets Manager answered none.
func formatTime(t *time.Time) string {
	if t == nil {
		return "-"
	}
	return t.UTC().Format(time.RFC3339)
}

// orDash is s, or "-" when it is empty.
func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// secretSession is one secret form's connection: the broker and the store's writer (backend)
// opened for it; src, the store those reads and writes go to, which every answer and every
// refusal of the form names (source.go); and readsTypeTag, whether the broker's settings say it
// reads a secret's type from the type tag (Settings.SecretTypeTag, requireTypeTag).
type secretSession struct {
	ctx          context.Context
	broker       *client
	backend      secretstore.Writer
	src          source
	readsTypeTag bool
	// settings are the broker's GET /v1/settings, whose judge_keys `secret show` reads.
	settings Settings
	// signerOnce finds, at the first reread, the broker identity every reread is signed with,
	// signer, or why this process holds none, noSigner (rereadSigner).
	signerOnce sync.Once
	signer     proofSigner
	noSigner   error
}

// rereadSigner is the signer this session's rereads are sent under: a broker identity this process
// already holds (heldSigner, not buildSigner, which the session forms use and which may wait on a
// launcher, trade or register), looked up the first time a reread needs it, so a form that rereads
// nothing looks for none, and one with no identity waits on nothing and trades nothing. It
// answers nil and why where the process holds none; askReread then sends the reread unsigned.
func (s *secretSession) rereadSigner() (proofSigner, error) {
	s.signerOnce.Do(func() { s.signer, s.noSigner = heldSigner() })
	return s.signer, s.noSigner
}

var errSignedRereadMissingProof = errors.New("the broker received no Proof header on the signed reread")

// askReread asks the broker to reread name on ctx, signed by the identity this process holds
// (rereadSigner), which the broker answers with what it now serves; a person's sign-in whose
// lease lapsed registers again once on the way (doProofBuilt). Where the process holds none, or
// the signed call failed for its proof alone (proofFailed), the call goes again with no proof,
// which the broker takes whatever it can check and rereads after answering. A signed reread that
// ran and failed, or that the broker refused for another reason, is the answer as it stands: the
// write is served only from the broker's next reload, and a second call would fail the same way
// and spend a second token of both reread buckets. unsigned is why the call that answered carried
// no proof, nil for a signed one the broker answered in full. A signed call the broker answered
// 202, as it answers a call with no proof, is the broker's answer as it stands, and unsigned then
// says so: a front between this command and the broker dropped the Proof header on the way.
func (s *secretSession) askReread(ctx context.Context, name string) (r Reread, unsigned, err error) {
	signer, unsigned := s.rereadSigner()
	if signer != nil {
		r, err = s.broker.RereadSecret(ctx, signer, name)
		switch {
		case err == nil && !r.Told:
			return r, errSignedRereadMissingProof, nil
		case !proofFailed(err):
			return r, nil, err
		}
		unsigned = fmt.Errorf("the signed reread failed: %w", err)
	}
	r, err = s.broker.RereadSecret(ctx, nil, name)
	return r, unsigned, err
}

// proofFailed reports whether a signed reread failed for its proof and not for the reread: the
// proof could not be signed (signError), the broker did not accept it (401, a lapsed enrollment
// the sign-in could not register again among them), or the broker could not check it (503
// DATABASE_UNAVAILABLE, which it answers before it reads anything). A reread that ran and failed
// (500, 503 REQUEST_ENDED), one a broker process behind the committed policy revision could not
// use (503 POLICY_STALE), a name no secret can carry (400), a spent reread limit (429) and a
// broker that could not be reached are not: an unsigned call would meet each of them too.
func proofFailed(err error) bool {
	var unsigned *signError
	if errors.As(err, &unsigned) {
		return true
	}
	var refused *apiError
	if !errors.As(err, &refused) {
		return false
	}
	return refused.Status == http.StatusUnauthorized ||
		refused.Status == http.StatusServiceUnavailable && refused.Code == "DATABASE_UNAVAILABLE"
}

// whoDecides names the controller the broker's current settings report, beside the stored tier.
// Administrator and Anthropic federation keys always need a person. An agent-tier source keeps
// automatic uses even when the settings name judge profiles of it. A judge-tier key on a broker
// whose settings say it runs no judge (Settings.Judge false) is its person's, on the broker page,
// with a human-tier key's lifetime selection: such a broker chooses the judge for no request. So
// is a judge-tier key that judge_keys do not list on a broker that runs a judge, which reports no
// effective metadata for it: such a broker lists there each key it serves at judge tier, and
// serves such a key only through a profile. Settings from before their judge field say neither,
// so show names no controller for a judge-tier key beside them.
// Broker-provided names print through settings.words, like every other field of that answer.
func whoDecides(view secretView, settings Settings) string {
	entry, hasJudge := settings.JudgeKeys[view.Name]
	var decides string
	switch {
	case view.Admin == policy.AdminTrue:
		decides = "a person, on the broker page: an administrator's key, which the judge never decides"
	case view.Type == policy.TypeAnthropicFederation:
		decides = "a person, on the broker page: an Anthropic federation key, which the judge never decides"
	case hasJudge:
		cap := settings.words(entry.MaxGrant)
		if entry.MaxGrant == "" {
			cap = fmt.Sprintf("%s reported by an older broker (effective cap unknown)", time.Duration(entry.Seconds)*time.Second)
		}
		decides = fmt.Sprintf("the model judge, up to %s, against its guidance; the key's person only if the judge cannot decide", cap)
	case len(view.JudgedProfiles) > 0:
		var profiles strings.Builder
		for i, profile := range view.JudgedProfiles {
			if i != 0 {
				profiles.WriteString(", ")
			}
			profiles.WriteString(profile.Name)
		}
		decides = fmt.Sprintf("the model judge for the profiles made from this key (%s), each at its own cap and guidance; only unresolved keys go to their people", settings.words(profiles.String()))
	case view.Tier == policy.TierJudge && settings.Judge != nil && !*settings.Judge:
		decides = "a person, on the broker page: this broker runs no model judge, so the key's person decides it, and a request's lifetime is chosen as a human-tier key's is"
	case view.Tier == policy.TierJudge && settings.Judge == nil:
		decides = unreportedOlderBroker + ", so show cannot say who decides a judge-tier key"
	case view.Tier == policy.TierJudge:
		decides = "a person, on the broker page: the broker reports no effective metadata for this key, so the key's person decides it, and a request's lifetime is chosen as a human-tier key's is"
	default:
		decides = "a person, on the broker page"
	}
	if view.Tier == policy.TierAgent && (!hasJudge || entry.Tier != policy.TierJudge) {
		decides = "nobody, for a session its tags allow; otherwise " + decides
	}
	return decides
}

// Close releases the session's backend connection.
func (s *secretSession) Close() error { return s.backend.Close() }

// id is the store's name of the secret whose name under the prefix is slug.
func (s *secretSession) id(slug string) string { return s.settings.SecretsPrefix + slug }

// storeName is the store this session reads and writes, for a line that names where an answer
// came from: the secret forms call the store directly under the environment's cloud credential,
// so the store, not the broker, is the source of what they print.
func (s *secretSession) storeName() string { return s.src.storeName() }

// refusedAs is err, and where err is the store's own access-denied refusal, the sign-in the form
// called the store as (backend.Identity) beside it, so a refusal of IAM's names whom IAM refused,
// and how to choose another (backend.ChooseAnother).
func (s *secretSession) refusedAs(err error) error {
	if !s.backend.AccessDenied(err) {
		return err
	}
	return fmt.Errorf("%w; the store refused %s; %s", err, s.backend.Identity(), s.backend.ChooseAnother())
}

// tagReadRefusal is err, the failure of a form's read of the secret name's tags, said as the
// form must say it: a store that refused the read names the permission that read needs
// (backend.TagReadPermission), since whoever may store a value may read that secret's tags, and
// a person whose grant predates that rule is refused here with nothing written. Any other
// failure is said as it is.
func (s *secretSession) tagReadRefusal(name string, err error) error {
	if !s.backend.AccessDenied(err) {
		return fmt.Errorf("read %s's tags for its type: %w", name, err)
	}
	return fmt.Errorf("read %s's tags for its type, which needs %s: %w", name, s.backend.TagReadPermission(), err)
}

// tagValueChecker is a writer that refuses, before any write, a tag value its store would refuse
// (AWS: 256 characters of a fixed set). A store with no such limit implements none: Secret
// Manager's annotations take any value the tag rules allow, within one 16 KiB budget for the
// whole map, which the longest tag this client writes (guidance, policy.MaxGuidanceRunes) stays
// under.
type tagValueChecker interface {
	CheckTagValues(tags map[string]string) error
}

// checkTagValues refuses, before any write, a tag value w's store would refuse, naming the tag
// and the store's limit; tags is every tag the write sends. A refusal is a usage error: the value
// a flag named is what the store would refuse.
func checkTagValues(w secretstore.Writer, tags map[string]string) error {
	checker, ok := w.(tagValueChecker)
	if !ok {
		return nil
	}
	if err := checker.CheckTagValues(tags); err != nil {
		return usageErr{err}
	}
	return nil
}

// requireTypeTag refuses a write after which the secret name holds the type secretType ("" for
// none) unless the broker's settings said it reads the type tag (Settings.SecretTypeTag). A
// broker from before the tag sends no such setting and reads no type tag. Every broker from
// legion-envoy-v16.0.0 to the release before the tag reads only the old kind tag and ignores the
// rollback guard (policy.TagRollbackGuard), so it serves a secret that carries type alone as a
// stored secret and every grant of it would release the key or login it stores; only the brokers
// from legion-envoy-v13.19.0 to the release before v16.0.0 read the guard, and refuse the secret.
// No broker before the tag names a type in its reread that this CLI can compare (rereadRetag,
// rereadValue). The first release that reads the type tag is therefore the broker's rollback
// floor. Create, set and retag ask requireTypeTag before they read a value or write anything. A
// write that leaves no type is safe on every broker, and is never refused. The refusal names the
// release this binary was built as (buildversion), whose broker reads the tag, since the CLI and
// the broker ship in one legion-envoy release.
func (s *secretSession) requireTypeTag(name, secretType string) error {
	if secretType == "" || s.readsTypeTag {
		return nil
	}
	return fmt.Errorf("%s would hold the type %s, and %s does not say it reads the type tag: its GET /v1/settings sends no secret_type_tag, as no broker from before that tag does. Such a broker serves a secret that carries type alone as a stored secret, releasing what it stores to every grant, and its reread names no type to check, so nothing is written. Move the broker to the release this agent-secrets is from (%s) or a later one, or run this with the agent-secrets of the broker's own release",
		name, secretType, s.src.brokerAt(), buildversion.String())
}

// ownerTag is the owner tag --owner names, as checkOwnerTier answered it: shared, a person's
// email, a group's group: form, or, for me, the email of the person the sign-in names
// (backend.PersonEmail), which only --owner me asks for. A sign-in that names no person, or names
// one by an email the broker does not accept as an owner, is refused naming --owner <email>,
// which names the owner instead.
func (s *secretSession) ownerTag(owner string) (string, error) {
	if owner != ownerMe {
		return owner, nil
	}
	email, err := s.backend.PersonEmail(s.ctx)
	if err == nil && !policy.ValidPersonOwner(email) {
		err = fmt.Errorf("the sign-in's email %q is not an email the broker accepts as an owner", email)
	}
	if err != nil {
		return "", usageErr{fmt.Errorf("--owner me: %w: name the owner with --owner <email>", err)}
	}
	return email, nil
}

// secretFailIn is secretFail for a failure met once the session is open: it names the store the
// form looked in, so no refusal of this CLI's reads as another secrets CLI's answer about the
// name, and the sign-in the store refused (refusedAs). It is a function rather than a method on
// secretSession because broker-refgen reads every exit code this package returns, and it follows a
// plain call, never a method's.
func secretFailIn(stderr io.Writer, form string, s *secretSession, err error) int {
	return secretFail(stderr, form, fmt.Errorf("%w; looked in %s", s.refusedAs(err), s.storeName()))
}

// failWrite and failOpen are plain functions so cipher-refgen can follow their exit codes.
func failWrite(s *secretSession, stdout, stderr io.Writer, form, name string, err error, valueWrite bool) int {
	if secretstore.Unknown(err) {
		return failOpen(s, stdout, stderr, form, name, err, valueWrite)
	}
	return secretFailIn(stderr, form, s, err)
}

// failOpen prints the store's error and the next step, asks the broker to reread, and exits 1
// without claiming what the store holds. It prints err without refusedAs: an open outcome is no
// refusal. After a set, secret show reads no value, so only another set ensures it was stored.
func failOpen(s *secretSession, stdout, stderr io.Writer, form, name string, err error, valueWrite bool) int {
	show := secretShowCommand(s, name)
	var next string
	if valueWrite {
		next = fmt.Sprintf("Run this set again to be sure the value is stored: `%s` does not read values", show)
	} else {
		next = fmt.Sprintf("Read whether it is deleted now with `%s`", show)
	}
	fmt.Fprintf(stderr, "agent-secrets %s: %v; looked in %s. %s\n", form, err, s.storeName(), next)
	rereadOpen(s, stdout, stderr, form, name)
	return 1
}

// openSession reads the broker's settings from AGENT_SECRETS_URL, opens the backend its `store`
// field names (openSecretBackend) and, where the backend can tell (secretstore.AccountGuard,
// AWS's), refuses a sign-in in another account, whose secrets are not the agent secrets; GCP needs
// no equivalent: every call it makes names projects/<gcp_project>/... in the resource. It
// refuses no sign-in for the kind of identity it is, a read's or a write's: the store's IAM
// decides what it may do. Once the backend is open, and before any store call, it prints on
// stderr the one line that names the sign-in form's calls run under (backend.Identity).
func openSession(ctx context.Context, opts secretstore.WriterOptions, stderr io.Writer, form string) (*secretSession, error) {
	base := brokerBaseURL()
	if base.Empty() {
		return nil, usageErr{fmt.Errorf("%s is required: it names the secrets broker whose store these forms read and write", brokerURLVar)}
	}
	if err := requireTrustedBrokerURL(base); err != nil {
		return nil, err
	}
	broker := newClient(base)
	settings, err := broker.Settings(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the settings of %s: %w", brokerSource(base), err)
	}
	backend, err := openSecretBackend(ctx, opts, base, settings)
	if err != nil {
		return nil, err
	}
	s := &secretSession{ctx: ctx, broker: broker, backend: backend, src: brokerSource(base).withSettings(settings), readsTypeTag: settings.SecretTypeTag, settings: settings}
	if guard, ok := backend.(secretstore.AccountGuard); ok {
		if err := guard.RequireAccount(ctx); err != nil {
			s.Close()
			return nil, err
		}
	}
	fmt.Fprintf(stderr, "agent-secrets %s: using %s\n", form, backend.Identity())
	return s, nil
}

// openSecretBackend opens the writer of the store settings.Store names, from the store registry
// (backends.Lookup), AWS Secrets Manager where the settings name none (secretstore.DefaultName): a
// broker that predates `store` names none. Each store's OpenWriter checks the settings before any
// call of its store, and signs in from the environment, not a flag; every child it starts runs
// through opts.Run. A store this build does not register is refused before any store is opened,
// and so is a development store (Backend.Development, the memory store) named by a broker not on
// this machine: such a store is a local stack's, and its settings would have this command write a
// file a remote broker chose.
func openSecretBackend(ctx context.Context, opts secretstore.WriterOptions, base cipheraddr.Address, settings Settings) (secretstore.Writer, error) {
	backend, err := backends.Lookup(cmp.Or(settings.Store, secretstore.DefaultName))
	if err != nil {
		return nil, fmt.Errorf("the broker's settings name an unknown secret store %s", settings.words(strconv.Quote(settings.Store)))
	}
	if backend.Development() && !loopbackBroker(base) {
		return nil, fmt.Errorf("the broker's settings name the %s store, a local stack's development store, and the broker %s is not on this machine (its host is not loopback), so no secret form writes it", backend.Kind(), base)
	}
	return backend.OpenWriter(ctx, settings.store(), opts)
}

// loopbackBroker reports whether base's host is loopback (isLoopbackHost); an address it cannot
// parse is not.
func loopbackBroker(base cipheraddr.Address) bool {
	u, err := url.Parse(base.Raw())
	return err == nil && isLoopbackHost(u.Hostname())
}

// rereadAfter asks the broker to reread name after a form's write that leaves no type to check,
// and prints its answer: exit 0 when the broker now does what the write meant (serves the secret,
// or, after a delete, does not), or took a reread it says no more of (reread); 1 when its answer
// contradicts the write or it could not be asked. restorable is when a deleted secret stops being
// restorable, which only delete names.
func rereadAfter(s *secretSession, stdout, stderr io.Writer, form, name string, wantServed bool, restorable *time.Time) int {
	if _, ok := reread(s, stdout, stderr, form, name, "", wantServed, restorable); !ok {
		return 1
	}
	return 0
}

// rereadValue is rereadAfter for a write of name's value, create's or set's, which also exits 1
// when the secret does not hold secretType, the type it holds once the write lands ("" for a
// stored secret), as rereadRetag does for a retag: a broker that serves a type secret as stored
// releases the key or login it stores to every grant of it, and one that serves a stored secret
// as a type mints from a value nobody checked as that type's. The store's own type tag is checked
// whatever the broker answers (reread); the broker's view is checked where it answered in full.
// The value stands, and the line names the retag that writes the secret's type as this form read
// it and asks the broker to reread it.
func rereadValue(s *secretSession, stdout, stderr io.Writer, form, name, secretType string) int {
	r, ok := reread(s, stdout, stderr, form, name, secretType, true, nil)
	if !ok {
		return 1
	}
	if !r.Told || r.Type == secretType {
		return 0
	}
	retag, releases := secretType, ""
	if retag == "" {
		retag = tagNone
	}
	if r.Type == "" {
		releases = ", so every grant of it releases what it stores as it is"
	}
	fmt.Fprintf(stderr, "agent-secrets %s: the value of %s in %s stands, but %s serves %s as %s, not %s%s. Run `%s` to write the type again and ask it to reread %s, until that exits 0\n",
		form, name, s.storeName(), s.src.brokerAt(), name, servedTypeName(s, r.Type), typeName(secretType), releases,
		shellword.Command(s.backend.RerunPrefix(), "secret", "retag", name, "--type", retag), name)
	return 1
}

// reread is every form's reread after its write: it asks the broker (askReread), prints the
// broker's answer, checks it against the write (wantServed: served, or after a delete not), and,
// for a write that leaves name holding secretType, reads the type tag back from the store under
// the sign-in that wrote it (typeTagHolds), whatever the broker answered, a reread it refused or
// could not be asked for among them. ok is false where the form exits 1, which it printed: the
// broker could not be asked, its answer contradicts the write, or the store holds another type. A
// reread the broker took and said no more of, all a call with no proof is answered (r.Told false),
// contradicts nothing, so the form exits on the type tag alone; it prints the one line that says
// the broker's view was not checked, why, and the command that checks it (sayUnchecked).
// Otherwise r is the broker's own answer to a session's reread, whose type the caller holds to
// secretType. It is for a write known to have landed: a write whose outcome is open is reread by
// rereadOpen, which claims nothing of it.
func reread(s *secretSession, stdout, stderr io.Writer, form, name, secretType string, wantServed bool, restorable *time.Time) (Reread, bool) {
	r, unsigned, err := s.askReread(s.ctx, name)
	ok := true
	switch {
	case err != nil:
		fmt.Fprintf(stderr, "agent-secrets %s: the write to %s stands, but %s could not be asked to reread %s, so it serves the change only from its next reload: %v\n", form, s.storeName(), s.src.brokerAt(), name, err)
		ok = false
	default:
		printReread(s, stdout, name, r, !wantServed, restorable)
		switch {
		case !r.Told:
		case wantServed && !r.Served:
			fmt.Fprintf(stderr, "agent-secrets %s: %s refuses %s after the write to %s (reason=%s)\n", form, s.src.brokerAt(), name, s.storeName(), s.settings.words(r.Reason))
			ok = false
		case !wantServed && r.Served:
			fmt.Fprintf(stderr, "agent-secrets %s: %s still serves %s after its delete in %s\n", form, s.src.brokerAt(), name, s.storeName())
			ok = false
		}
	}
	if secretType != "" && !typeTagHolds(s, stderr, form, name, secretType) {
		return r, false
	}
	if ok && !r.Told {
		sayUnchecked(s, stderr, form, name, secretType, unsigned)
	}
	return r, ok
}

// typeTagHolds reads name's type tag back from the store, under the sign-in the form wrote with,
// and reports whether it is secretType, the type the form just wrote. When it is not, or the read
// fails, it prints why, naming the secret, the type the form asked for and the tag it found
// ("none" for no tag): a type secret whose tag the store did not keep is served as stored by any
// broker that reads it, releasing what it stores as it is.
func typeTagHolds(s *secretSession, stderr io.Writer, form, name, secretType string) bool {
	slug, err := policy.NameToSlug(name)
	var held secretstore.HeldTags
	if err == nil {
		held, err = s.backend.CurrentTags(s.ctx, s.id(slug))
	}
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets %s: the write to %s stands, but reading %s's type tag back failed, so whether the store kept the type %s is unknown: %v\n",
			form, s.storeName(), name, secretType, s.refusedAs(err))
		return false
	}
	// The type the store holds is the type tag, else the old kind tag a secret from before it may
	// still carry, as the broker reads it (policy.TypeFromTags).
	found := policy.TypeFromTags(held.Tags)
	if found == secretType {
		return true
	}
	if found == "" {
		found = tagNone
	}
	fmt.Fprintf(stderr, "agent-secrets %s: the write to %s stands, but %s's type tag there is %s, not %s. Run `%s` to write the type again, until that exits 0\n",
		form, s.storeName(), name, found, secretType, shellword.Command(s.backend.RerunPrefix(), "secret", "retag", name, "--type", secretType))
	return false
}

// sayUnchecked is the one line a form prints for a reread the broker took and said no more of: a
// call that carried no proof, and why (unsigned). It says what the form's exit 0 then proves, and
// names the command to run where this command has a broker identity to check the broker's own
// view: for a write that leaves a type, the retag that writes it again and rereads it, before
// which no key or login is to be stored in the secret, since a broker that still read the secret
// as stored would release it as it is; for any other write, a signed reread.
func sayUnchecked(s *secretSession, stderr io.Writer, form, name, secretType string, unsigned error) {
	if secretType != "" {
		fmt.Fprintf(stderr, "agent-secrets %s: %s carries the type tag %s in %s, but whether %s serves it as %s was not checked (%v), so this exit 0 says only that the store holds the tag. Store no key or login in %s until `%s`, run where this command has a broker identity (`%s`), prints `broker: serving %s from … (type %s)`\n",
			form, name, secretType, s.storeName(), s.src.brokerAt(), secretType, unsigned, name,
			shellword.Command(s.backend.RerunPrefix(), "secret", "retag", name, "--type", secretType), cipherclient.SignInCommand, name, secretType)
		return
	}
	route := s.broker.baseURL.Call(s.broker.route("/v1/secrets/" + name + "/reread"))
	fmt.Fprintf(stderr, "agent-secrets %s: %s took the reread of %s, but how it serves %s was not checked (%v), so this exit 0 says only that the write stands. To check it, run `curl -s -X POST -H \"Proof: $(agent-secrets sign --method POST --url %s)\" %s` where this command has a broker identity (`%s`)\n",
		form, s.src.brokerAt(), name, name, unsigned, route, route, cipherclient.SignInCommand)
}

// printReread prints the broker's answer to a reread of name: taken and nothing more (a call with
// no proof, r.Told false), served (with its type), deleted (after a delete, which deleted is;
// restorable is when it stops being restorable), or refused with its reason.
func printReread(s *secretSession, stdout io.Writer, name string, r Reread, deleted bool, restorable *time.Time) {
	switch {
	case !r.Told:
		fmt.Fprintf(stdout, "broker: rereading %s from %s\n", name, s.storeName())
	case r.Served && r.Type != "":
		fmt.Fprintf(stdout, "broker: serving %s from %s (type %s)\n", name, s.storeName(), s.settings.words(r.Type))
	case r.Served:
		fmt.Fprintf(stdout, "broker: serving %s from %s\n", name, s.storeName())
	case deleted && r.Reason == policy.ReasonAbsent:
		fmt.Fprintf(stdout, "broker: %s is deleted in %s (restorable until %s)\n", name, s.storeName(), formatTime(restorable))
	default:
		fmt.Fprintf(stdout, "broker: refusing %s from %s (reason=%s)\n", name, s.storeName(), s.settings.words(r.Reason))
	}
}

// rereadOpen asks the broker to reread name after a write whose answer left open whether it
// landed (secretstore.Unknown), as every reread is asked (askReread), and prints the broker's answer
// without judging it, since either outcome is possible. When the broker cannot be asked, it says
// so and names the reread to ask for once the store holds what the person wants, and nothing of
// when the broker would serve a change on its own: that depends on the write, which may not have
// landed.
func rereadOpen(s *secretSession, stdout, stderr io.Writer, form, name string) {
	r, _, err := s.askReread(s.ctx, name)
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets %s: %s could not be asked to reread %s: %v. Once the store holds what you want, ask for the reread with `%s`\n", form, s.src.brokerAt(), name, err, rereadCommand(name))
		return
	}
	printReread(s, stdout, name, r, false, nil)
}

// rereadCommand is the shell command that asks the broker to reread name: POST
// /v1/secrets/{name}/reread at the address brokerURLVar holds, without the slashes it ends in, as
// brokerBaseURL reads it (the broker's mux answers a path with a doubled slash with a redirect,
// which curl would not follow and -f would not fail on). It stops naming the config file where
// the shell has no such variable, since this CLI may have read the address from that file, and
// curl exits non-zero naming the status of a broker's refusal (-sSf). It sends no proof, so the
// broker takes the reread and answers only that (202, api.RereadAcceptedReason), with a reason
// written for an agent-secrets from before that answer which says the write stands; the command
// drops that body (-o /dev/null), since it follows a write whose outcome was open, and its exit
// says whether the reread was taken. The CLI prints no broker address itself, and name has passed
// policy.NameToSlug, so it holds no shell metacharacter.
func rereadCommand(name string) string {
	return fmt.Sprintf(`u=${%s:?set it to the broker address in ~/.config/agent-secrets/config} && curl -sSf -o /dev/null -X POST "${u%%"${u##*[!/]}"}/v1/secrets/%s/reread"`, brokerURLVar, name)
}

// secretShowCommand is the `secret show` that reads name's tags and versions under the sign-in
// this session used: the command every line names that sends a person to read what a write left.
func secretShowCommand(s *secretSession, name string) string {
	return shellword.Command(s.backend.RerunPrefix(), "secret", "show", name)
}

// secretView is what list and show print of one secret: never its value.
type secretView struct {
	// Name is the NAME a session asks for it as (or its name in the secret store, when it maps to none).
	Name string `json:"name"`
	// Store is the secret store this row was read from, as the broker's settings describe it
	// (source.storeName): a machine can hold another secrets CLI answering the same names from
	// another store, and a reader of these rows must never take one for the other.
	Store string `json:"store"`
	// SecretName is its whole name in the secret store.
	SecretName string `json:"secret_name"`
	Owner      string `json:"owner"`
	Tier       string `json:"tier"`
	Type       string `json:"type"`
	// GitHubOwners is a github-app secret's github-owners tag, the accounts the broker mints for.
	GitHubOwners string `json:"github_owners"`
	// Requesters is the requesters tag without either rollback guard (policy.SplitGuards): the people
	// and services that may ask for the secret at all, or "" where any session its owner and tier
	// allow may.
	Requesters string `json:"requesters"`
	// Scopes is a google-service-account secret's scopes tag: the OAuth scope names the token it
	// mints carries, each the part of a Google scope after https://www.googleapis.com/auth/, or
	// "" for a secret that names none, whose token carries the cloud-platform scope alone
	// (policy.TagScopes).
	Scopes string `json:"scopes"`
	// Admin is the admin tag as the store holds it, "true" for a secret whose grant is an
	// administrator's and "" for one that is no administrator's (policy.TagAdmin). It is the raw
	// value rather than a bool so that show prints a tag written by hand as anything else, which
	// the broker refuses the secret for (policy.ReasonAdminMalformed), instead of hiding it as
	// not-admin.
	Admin string `json:"admin"`
	// Guidance is the source instruction as the store holds it, never a credential value.
	Guidance string `json:"guidance"`
	// Proxy and ProxyNarrowed are the proxy and proxy-narrowed tags as the store holds them, ""
	// for a secret carrying none (policy.TagProxy, policy.TagProxyNarrowed): the kind of the
	// broker's profiles file the secret is served behind, and "true" for a secret served through
	// exactly one profile whose allow narrows that kind's.
	Proxy         string `json:"proxy"`
	ProxyNarrowed string `json:"proxy_narrowed"`
	// KindsRollbackGuard is whether the requesters tag holds the kinds' rollback guard
	// (policy.KindsRollbackGuard), which `secret create` and `retag` write beside a proxy or a
	// proxy-narrowed tag so that a broker from before the kinds refuses the secret. A row whose
	// proxy or proxy_narrowed is not "" and whose kinds_rollback_guard is false is a tag written
	// without this CLI, which such a broker would release as its value.
	KindsRollbackGuard bool `json:"kinds_rollback_guard"`
	// Project is the dispatch-project tag as the store holds it, the key of the Dispatch project
	// the secret belongs to, and nil for a secret carrying none, which --json writes as null
	// (policy.TagProject). It is a pointer so a census of the store's tagged secrets counts the
	// rows whose project is not null, a tag written by hand as the empty string among them,
	// which the broker refuses the secret for (policy.ReasonProjectMalformed).
	Project *string `json:"project"`
	// ProjectChannels is the project-channels tag as the store holds it, slack for the Legion
	// Slack bot token, which a credential naming a private project spends only on a post to a
	// channel that project's owner named, and nil for a secret carrying none, which --json writes
	// as null (policy.TagProjectChannels). It is a pointer for the reason Project is: a census of
	// the store's tagged secrets counts the rows whose project_channels is not null, a tag written
	// by hand as the empty string among them, which the broker refuses the secret for
	// (policy.ReasonProjectChannelsMalformed).
	ProjectChannels *string `json:"project_channels"`
	// RollbackGuard is whether the requesters tag holds the project tags' rollback guard
	// (policy.RequestersRollbackGuard), which `secret create` and `retag` write beside a
	// dispatch-project or project-channels tag so that a broker from before those tags refuses
	// the secret. A row whose project or project_channels is not null and whose rollback_guard is
	// false is a tag written without this CLI, which such a broker would serve to every session.
	RollbackGuard bool   `json:"rollback_guard"`
	MaxGrant      string `json:"max_grant"`
	DefaultGrant  string `json:"default_grant"`
	// MaxGrantSource and MaxGrantFrom identify the explicit stored cap, not an inferred
	// effective cap. A requested profile keeps its source's stored metadata here.
	MaxGrantSource string `json:"max_grant_source,omitempty"`
	MaxGrantFrom   string `json:"max_grant_from,omitempty"`
	Source         string `json:"source,omitempty"`
	// Effective is exactly the broker's entry, without invented fields for older brokers.
	Effective      *JudgeKey           `json:"effective,omitempty"`
	JudgedProfiles []judgedProfileView `json:"judged_profiles,omitempty"`
	Decides        string              `json:"decides,omitempty"`
	// EffectiveMaxGrant is the longest grant the broker makes of the key, as show states it
	// (withEffectiveCap): the cap, as a Go duration, or effectiveNoCap where none applies, and
	// absent where the broker the cap would come from did not report it. EffectiveMaxGrantSource
	// names the key or profile whose cap it is and EffectiveMaxGrantFrom says which ("source" or
	// "profile"), both absent with no cap. DefaultLifetime, beside no cap, is how long a grant of a
	// request for the key alone that names no lifetime lasts: a Go duration, or "session" until
	// its session ends.
	EffectiveMaxGrant       string `json:"effective_max_grant,omitempty"`
	EffectiveMaxGrantSource string `json:"effective_max_grant_source,omitempty"`
	EffectiveMaxGrantFrom   string `json:"effective_max_grant_from,omitempty"`
	DefaultLifetime         string `json:"default_lifetime,omitempty"`
	// effectiveTier is the tier the broker serves the key at, as show's text states it
	// (withEffectiveCap), and unreported, where the broker reported no effective tier or cap, why,
	// in the words show's effective lines print in place of a value. --json holds neither: its
	// tier and effective members say the same, and an absent effective_max_grant is a cap the
	// broker did not report.
	effectiveTier, unreported string
	// HasValue is whether it holds a current, servable version (AWS: a version carries AWSCURRENT;
	// GCP: versions/latest is ENABLED), so the broker can release a value.
	HasValue bool `json:"has_value"`
	// Created and LastChanged are absent when the secret store answers none.
	Created     *time.Time `json:"created,omitempty"`
	LastChanged *time.Time `json:"last_changed,omitempty"`
	// Deleted is set while the secret is scheduled for deletion: AWS, the moment the delete ran;
	// GCP, the expire_time it set, the future moment GCP deletes it for good (GCP has no separate
	// scheduling moment to report, so this is not "when its deletion was scheduled" there).
	Deleted *time.Time `json:"deleted,omitempty"`
	// EarliestPurge is the earliest the store can purge it, set while it is scheduled for deletion
	// (secretstore.Listing.EarliestPurge): restorable at least until then, perhaps longer.
	// PurgeWindow is the store's own words for what EarliestPurge adds to Deleted
	// (secretstore.Listing.PurgeWindow), which the lines print and the JSON does not hold.
	EarliestPurge *time.Time `json:"earliest_purge,omitempty"`
	PurgeWindow   string     `json:"-"`
	// Versions maps each version id to its AWS staging labels, or each GCP version number to its
	// one-element state (ENABLED, DISABLED, DESTROYED). Only show answers it.
	Versions map[string][]string `json:"versions,omitempty"`
}

// judgedProfileView keeps each profile's effective cap and origin beside its name.
type judgedProfileView struct {
	Name string `json:"name"`
	JudgeKey
}

// withTags is v with the fields a secret's tags (AWS tags, or Secret Manager annotations) give.
func (v secretView) withTags(tags map[string]string) secretView {
	v.Owner, v.Tier = tags[policy.TagOwner], tags[policy.TagTier]
	v.Type, v.GitHubOwners, v.MaxGrant, v.DefaultGrant = policy.TypeFromTags(tags), tags[policy.TagGitHubOwners], tags[policy.TagMaxGrant], tags[policy.TagDefaultGrant]
	v.Scopes, v.Admin = tags[policy.TagScopes], tags[policy.TagAdmin]
	v.Guidance = tags[policy.TagGuidance]
	v.Proxy, v.ProxyNarrowed = tags[policy.TagProxy], tags[policy.TagProxyNarrowed]
	v.Requesters, v.RollbackGuard, v.KindsRollbackGuard = policy.SplitGuards(tags[policy.TagRequesters])
	if project, tagged := tags[policy.TagProject]; tagged {
		v.Project = &project
	}
	if channels, tagged := tags[policy.TagProjectChannels]; tagged {
		v.ProjectChannels = &channels
	}
	return v
}

// effectiveNoCap is EffectiveMaxGrant for a key whose grants have no cap.
const effectiveNoCap = "none"

// The words show's effective_tier and effective_max_grant lines print in place of a value the
// broker did not report, each saying why (withEffectiveCap). Each opens "not reported: ", which
// no tier, cap or effectiveNoCap does, so no such line reads as a value or as the bare word
// unknown.
const (
	// unreportedOlderEntry is for a judge_keys entry of a broker from before the effective
	// fields, which reports only seconds, guidance and a profile's source.
	unreportedOlderEntry = "not reported: this key's judge_keys entry is from a broker before the effective fields, which reports only its seconds and guidance"
	// unreportedRefused is for tags the broker would refuse (checkTagsFor): it serves such a key
	// at no tier and no cap.
	unreportedRefused = "not reported: the broker would refuse this key's tags, and serves no key it refuses"
	// unreportedOlderBroker is for a key judge_keys do not list beside settings from before
	// Settings.Judge, which say nothing else of how that broker serves it.
	unreportedOlderBroker = "not reported: the broker's settings are from before their judge field, and its judge_keys do not list this key"
	// unreportedJudgeUnlisted is for a judge-tier key that a broker which runs a judge does not
	// list, which it serves only through a profile.
	unreportedJudgeUnlisted = "not reported: the broker runs a model judge and reports no effective metadata for this key, which it serves only through a profile"
)

// humanDefaultLifetime and agentDefaultLifetime are how long the broker's grant of a request that
// names no lifetime lasts: requests.DefaultHumanGrantLifetime where any key of it is human or
// judge tier, and requests.DefaultGrantLifetime otherwise. A test holds them to the broker's.
const (
	humanDefaultLifetime = 15 * time.Minute
	agentDefaultLifetime = 12 * time.Hour
)

// withEffectiveCap is v, read from the store with tags, with the tier the broker serves it at and
// the cap the broker holds its grants to and where that cap comes from, as the broker sets it
// (policy.Secret.MaxGrant: a key's own max-grant tag, or a profile's maxGrant over its source's
// tag): from v.Effective where the settings' judge_keys list the key, as that entry reports it,
// and nothing from an entry of a broker from before the effective fields; otherwise, the stored
// tier, and the cap from v's own max-grant tag, or no cap and the default lifetime of a request
// for it alone (requests.defaultLifetime). A source's effective tier is its stored tier: an
// agent-tier or human-tier key's beside any broker, and a judge-tier key's only where the
// settings say the broker runs no judge. The cap comes from the tag only where the settings say
// whether the broker runs a judge (Settings.Judge), and for a judge-tier key only where that
// broker runs none: a broker that runs a judge and lists no entry for a judge-tier key serves it
// only through a profile. Neither comes from tags the broker would refuse (checkTagsFor), since
// it serves no such key. Where the broker reports no effective value, unreported says why. GET
// /v1/settings names a profile only at judge tier, so the broker may serve a key it does not list
// not at all, only through profiles of other names, or narrowed by a profile of its own name, as
// policy.Profiles.serve does; show states what the key's own tags give.
func (v secretView) withEffectiveCap(tags map[string]string, settings Settings) secretView {
	if v.Effective != nil {
		v.effectiveTier = v.Effective.Tier
		if v.Effective.MaxGrant != "" {
			v.EffectiveMaxGrant, v.EffectiveMaxGrantSource, v.EffectiveMaxGrantFrom = v.Effective.MaxGrant, v.Effective.MaxGrantSource, v.Effective.MaxGrantFrom
		}
		if v.Effective.Tier == "" || v.Effective.MaxGrant == "" {
			v.unreported = unreportedOlderEntry
		}
		return v
	}
	switch {
	case v.Tier == "":
		return v
	case checkTagsFor(tags) != nil:
		v.unreported = unreportedRefused
		return v
	case v.Tier != policy.TierJudge || settings.Judge != nil && !*settings.Judge:
		v.effectiveTier = v.Tier
	}
	switch {
	case settings.Judge == nil:
		v.unreported = unreportedOlderBroker
		return v
	case v.Tier == policy.TierJudge && *settings.Judge:
		v.unreported = unreportedJudgeUnlisted
		return v
	}
	if v.MaxGrant == "" {
		v.EffectiveMaxGrant, v.DefaultLifetime = effectiveNoCap, humanDefaultLifetime.String()
		switch {
		case v.DefaultGrant == policy.DefaultGrantSession:
			v.DefaultLifetime = policy.DefaultGrantSession
		case v.Tier == policy.TierAgent:
			v.DefaultLifetime = agentDefaultLifetime.String()
		}
		return v
	}
	// checkTagsFor has parsed the tag, so it parses.
	maxGrant, _ := policy.ParseMaxGrant(v.MaxGrant)
	v.EffectiveMaxGrant, v.EffectiveMaxGrantSource, v.EffectiveMaxGrantFrom = maxGrant.String(), v.Name, "source"
	return v
}

// viewOf is what list and show print of l, a listing of a secret under prefix: each time only
// where the store answered one, and the versions as listed, which only show asks for.
func viewOf(l secretstore.Listing, prefix string) secretView {
	return secretView{
		Name: policy.DisplayName(prefix, l.ID), SecretName: l.ID, HasValue: l.HasCurrentValue,
		Created: timeOrNil(l.Created), LastChanged: timeOrNil(l.LastChanged),
		Deleted: timeOrNil(l.Deleted), EarliestPurge: timeOrNil(l.EarliestPurge), PurgeWindow: l.PurgeWindow,
		Versions: l.Versions,
	}.withTags(l.Tags)
}

// timeOrNil is t, or nil for the zero time a store answers where it holds no such time.
func timeOrNil(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// writeIndentedJSON writes v as indented JSON.
func writeIndentedJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// ---------------------------------------------------------------------------
// list
// ---------------------------------------------------------------------------

func cmdSecretList(opts secretstore.WriterOptions, args []string, stdout, stderr io.Writer) int {
	const form = "secret list"
	flagArgs, positional := splitArgs(args, secretFlagValues)
	flags := secretFlags(form, stderr)
	asJSON := flags.Bool("json", false, "print the secrets as JSON")
	if err := flags.Parse(flagArgs); err != nil {
		return exitUsage(err)
	}
	if len(positional) > 0 {
		return secretFail(stderr, form, usageErr{errors.New(unexpectedArgument)})
	}
	s, err := openSession(context.Background(), opts, stderr, form)
	if err != nil {
		return secretFail(stderr, form, err)
	}
	defer s.Close()
	listings, err := s.backend.List(s.ctx, s.settings.SecretsPrefix, secretstore.ReadOptions{IncludeDeleted: true})
	if err != nil {
		// A read of one listed secret names that secret; any other failure is the list's own.
		var one secretstore.SecretFailure
		if errors.As(err, &one) {
			return secretFailIn(stderr, form, s, fmt.Errorf("read %s: %w", one.ID, one.Err))
		}
		return secretFailIn(stderr, form, s, fmt.Errorf("list the agent secrets: %w", err))
	}
	views := make([]secretView, 0, len(listings))
	for _, l := range listings {
		views = append(views, viewOf(l, s.settings.SecretsPrefix))
	}
	// sort.Slice's less answers a bool: an int-returning comparator would be read by broker-refgen
	// as an exit code, which every int-returning function in this package is.
	sort.Slice(views, func(i, j int) bool { return views[i].Name < views[j].Name })
	for i := range views {
		views[i].Store = s.storeName()
	}
	if *asJSON {
		if err := writeIndentedJSON(stdout, views); err != nil {
			return secretFailIn(stderr, form, s, err)
		}
		return 0
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tOWNER\tTIER\tTYPE\tPROJECT\tPROJECT_CHANNELS\tMAX_GRANT\tDEFAULT_GRANT\tVALUE\tDELETED\tEARLIEST_PURGE")
	for _, v := range views {
		value := "no"
		if v.HasValue {
			value = "yes"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", v.Name, orDash(v.Owner), orDash(v.Tier), orDash(v.Type), orDashPtr(v.Project), orDashPtr(v.ProjectChannels), orDash(v.MaxGrant), orDash(v.DefaultGrant), value, formatTime(v.Deleted), formatTime(v.EarliestPurge))
	}
	if err := tw.Flush(); err != nil {
		return secretFailIn(stderr, form, s, err)
	}
	// The source line and the legend go to stderr, so the table on stdout stays one row per
	// secret for a script. The source names the one store every row was read from, since a
	// machine can hold another secrets CLI listing other secrets under the same names.
	fmt.Fprintf(stderr, "Every row is a secret in %s.\n", s.storeName())
	// The legend names the store's own recovery window, so it is printed only for a row that has
	// one (EarliestPurge, which a store sets beside the words for its window: AWS alone today, since
	// GCP's expire_time is the exact purge moment, with no separate recovery window to explain).
	if i := slices.IndexFunc(views, func(v secretView) bool { return v.EarliestPurge != nil }); i >= 0 {
		fmt.Fprintf(stderr, "EARLIEST_PURGE is the deletion plus %s: restore works at least until then; the window the delete chose may be longer.\n", views[i].PurgeWindow)
	}
	return 0
}

// ---------------------------------------------------------------------------
// show
// ---------------------------------------------------------------------------

func cmdSecretShow(opts secretstore.WriterOptions, args []string, stdout, stderr io.Writer) int {
	const form = "secret show"
	flagArgs, positional := splitArgs(args, secretFlagValues)
	flags := secretFlags(form, stderr)
	asJSON := flags.Bool("json", false, "print the secret as JSON")
	if err := flags.Parse(flagArgs); err != nil {
		return exitUsage(err)
	}
	name, slug, err := secretName(positional)
	if err != nil {
		return secretFail(stderr, form, err)
	}
	s, err := openSession(context.Background(), opts, stderr, form)
	if err != nil {
		return secretFail(stderr, form, err)
	}
	defer s.Close()
	sourceName := name
	if entry, ok := s.settings.JudgeKeys[name]; ok && entry.Source != "" {
		sourceName = entry.Source
		slug, err = policy.NameToSlug(sourceName)
		if err != nil {
			return secretFailIn(stderr, form, s, fmt.Errorf("the broker's judge profile source is not a secret name %s", valueNotPrinted))
		}
	}
	listing, err := s.backend.Describe(s.ctx, s.id(slug), secretstore.ReadOptions{IncludeDeleted: true, Versions: true})
	if _, listed := s.settings.JudgeKeys[name]; !listed && errors.Is(err, secretstore.ErrNotFound) {
		// GET /v1/settings lists judge-tier keys and profiles alone, so a name the store does not
		// hold may be a profile of another tier, whose source only the broker's profiles file
		// names. The refusal says so from what this command already read.
		return secretFail(stderr, form, fmt.Errorf("%s is not a stored secret of %s, and the broker's settings list no judge profile of that name; if it is a profile, `secret show` of its source prints the source's policy", name, s.storeName()))
	}
	if err != nil {
		return secretFailIn(stderr, form, s, err)
	}
	view := viewOf(listing, s.settings.SecretsPrefix)
	view.Store = s.storeName()
	view.Name = name
	if sourceName != name {
		view.Source = sourceName
	}
	if view.MaxGrant != "" {
		view.MaxGrantSource, view.MaxGrantFrom = sourceName, "source"
	}
	if entry, ok := s.settings.JudgeKeys[name]; ok {
		view.Effective = &entry
	}
	for profileName, entry := range s.settings.JudgeKeys {
		if entry.Source == name && profileName != name {
			view.JudgedProfiles = append(view.JudgedProfiles, judgedProfileView{Name: profileName, JudgeKey: entry})
		}
	}
	// A bool less, as the list's sort.Slice above takes, for the same reason: broker-refgen reads an
	// int-returning comparator here as an exit code.
	sort.Slice(view.JudgedProfiles, func(i, j int) bool { return view.JudgedProfiles[i].Name < view.JudgedProfiles[j].Name })
	view = view.withEffectiveCap(listing.Tags, s.settings)
	view.Decides = whoDecides(view, s.settings)

	if *asJSON {
		if err := writeIndentedJSON(stdout, view); err != nil {
			return secretFailIn(stderr, form, s, err)
		}
		return 0
	}
	rollbackGuard, kindsGuard := "-", "-"
	if view.RollbackGuard {
		rollbackGuard = "yes"
	}
	if view.KindsRollbackGuard {
		kindsGuard = "yes"
	}
	fmt.Fprintf(stdout, "name: %s\nstore: %s\nsecret_name: %s\nowner: %s\ntier: %s\ntype: %s\ngithub_owners: %s\nrequesters: %s\nscopes: %s\nadmin: %s\nproject: %s\nproject_channels: %s\nrollback_guard: %s\nmax_grant: %s\ndefault_grant: %s\ncreated: %s\nlast_changed: %s\n",
		view.Name, view.Store, view.SecretName, orDash(view.Owner), orDash(view.Tier), orDash(view.Type), orDash(view.GitHubOwners), orDash(view.Requesters), orDash(view.Scopes), orDash(view.Admin), orDashPtr(view.Project), orDashPtr(view.ProjectChannels), rollbackGuard, orDash(view.MaxGrant), orDash(view.DefaultGrant), formatTime(view.Created), formatTime(view.LastChanged))
	if view.Source != "" {
		fmt.Fprintf(stdout, "source: %s\n", s.settings.words(view.Source))
	}
	if view.MaxGrant != "" {
		fmt.Fprintf(stdout, "max_grant_source: %s\nmax_grant_from: %s\n", redact.OneLine(view.MaxGrantSource), view.MaxGrantFrom)
	}
	effective := JudgeKey{}
	if view.Effective != nil {
		effective = *view.Effective
	}
	// The effective lines print only beside explicit metadata read from the store or the broker's
	// entry for the key. A tier or cap the broker's entry reports prints as the rest of its answer
	// does (settings.words); one read from the key's own tags prints as the tags do; and a line
	// whose value the broker did not report says why (withEffectiveCap), never the bare word
	// unknown.
	said := func(text string) string { return text }
	if view.Effective != nil {
		said = s.settings.words
	}
	stated := func(text string) string {
		if text == "" {
			return view.unreported
		}
		return said(text)
	}
	if view.Tier != "" || effective.Tier != "" {
		fmt.Fprintf(stdout, "effective_tier: %s\n", stated(view.effectiveTier))
	}
	if view.Tier != "" || view.Effective != nil {
		source, from := "-", "-"
		if view.EffectiveMaxGrant != "" && view.EffectiveMaxGrant != effectiveNoCap {
			source, from = orDash(said(view.EffectiveMaxGrantSource)), orDash(said(view.EffectiveMaxGrantFrom))
		}
		fmt.Fprintf(stdout, "effective_max_grant: %s\neffective_max_grant_source: %s\neffective_max_grant_from: %s\n", stated(view.EffectiveMaxGrant), source, from)
		if view.DefaultLifetime != "" {
			fmt.Fprintf(stdout, "default_lifetime: %s\n", view.DefaultLifetime)
		}
	}
	if view.Effective != nil {
		fmt.Fprintf(stdout, "reported_seconds: %d\neffective_guidance: %s\n", effective.Seconds, orDash(s.settings.words(effective.Guidance)))
	}
	for _, profile := range view.JudgedProfiles {
		fmt.Fprintf(stdout, "judged_profile: %s tier=%s max_grant=%s max_grant_source=%s max_grant_from=%s seconds=%d guidance=%s\n",
			s.settings.words(profile.Name), cmp.Or(s.settings.words(profile.Tier), "unknown"), cmp.Or(s.settings.words(profile.MaxGrant), "unknown"),
			cmp.Or(s.settings.words(profile.MaxGrantSource), "unknown"), cmp.Or(s.settings.words(profile.MaxGrantFrom), "unknown"), profile.Seconds, orDash(s.settings.words(profile.Guidance)))
	}
	fmt.Fprintf(stdout, "guidance: %s\ndecides: %s\n", orDash(redact.OneLine(view.Guidance)), view.Decides)
	fmt.Fprintf(stdout, "proxy: %s\nproxy_narrowed: %s\nkinds_rollback_guard: %s\n", orDash(view.Proxy), orDash(view.ProxyNarrowed), kindsGuard)
	switch {
	case view.EarliestPurge != nil:
		fmt.Fprintf(stdout, "deleted: %s\nearliest_purge: %s (the deletion plus %s: restorable at least until then; the window the delete chose may be longer)\n",
			formatTime(view.Deleted), formatTime(view.EarliestPurge), view.PurgeWindow)
	case view.Deleted != nil:
		fmt.Fprintf(stdout, "deleted: %s\n", formatTime(view.Deleted))
	}
	versions := make([]string, 0, len(view.Versions))
	for version := range view.Versions {
		versions = append(versions, version)
	}
	slices.Sort(versions)
	if len(versions) == 0 {
		fmt.Fprintln(stdout, "versions: none")
	}
	for _, version := range versions {
		fmt.Fprintf(stdout, "version: %s %s\n", version, strings.Join(view.Versions[version], ","))
	}
	return 0
}

// ---------------------------------------------------------------------------
// create
// ---------------------------------------------------------------------------

func cmdSecretCreate(opts secretstore.WriterOptions, args []string, stdout, stderr io.Writer) int {
	const form = "secret create"
	flagArgs, positional := splitArgs(args, secretFlagValues)
	flags := secretFlags(form, stderr)
	owner := flags.String("owner", "", "me (the email of the person your AWS or Google sign-in names), shared, a person's email, or group: and a Google group's lowercase email")
	tier := flags.String("tier", "", "agent (qualified sessions use it at once), judge (the model decides under guidance), or human (a person decides)")
	// f is every tag flag's value, each registered straight into its field, so the tags the create
	// writes and the command line it prints read the flags themselves (tagFlagTable).
	var f tagFlags
	flags.StringVar(&f.Type, "type", "", strings.Join(policy.Types, ", ")+" or none (the default)")
	flags.StringVar(&f.GitHubOwners, "github-owners", "", `the GitHub accounts a github-app secret mints for, or a github-installations secret hands stored tokens over for, separated by spaces ("<login> <login>")`)
	flags.StringVar(&f.Requesters, "requesters", "", `the people (each by their lowercase sign-in email), Google groups (each as group: and its lowercase email) and registered services that may ask for this secret at all, separated by spaces ("<email> group:<email> <service>"); an admin secret, a google-service-account one and an anthropic-federation one each need a --max-grant of an hour or less, and a secret that only lists who may ask keeps its own cap, or none`)
	flags.StringVar(&f.Scopes, "scopes", "", `the OAuth scopes the token a google-service-account secret mints carries, each the part of a Google scope after https://www.googleapis.com/auth/, separated by spaces ("cloud-platform bigquery"); read on that type alone, and a secret without it mints cloud-platform`)
	flags.StringVar(&f.Admin, "admin", "", "true marks a secret whose grant is an administrator's: such a secret is human tier, so a person approves each release, names its requesters, and bounds its grants to an hour with --max-grant")
	flags.StringVar(&f.Project, "project", "", "the key of the Dispatch project the secret belongs to (PRIV): a private project's secret goes only to a session that names the project in AGENT_SECRETS_PROJECTS, and only a broker that can ask Dispatch serves it. Unset, the secret belongs to no project")
	flags.StringVar(&f.ProjectChannels, "project-channels", "", "slack: the secret is a Slack bot token, which a session or pod whose credential names a private Dispatch project spends only through the airlock, on a Slack post to a channel that project's owner named. Unset, no project's owner limits it")
	flags.StringVar(&f.MaxGrant, "max-grant", "", "the longest grant duration this secret allows")
	flags.StringVar(&f.DefaultGrant, "default-grant", "", "session: a request with no --ttl lasts until its session ends, not 12 hours")
	flags.StringVar(&f.Guidance, "guidance", "", "the instruction the model judge follows when it decides a request for this secret: when to grant it, in at most 2000 characters; on AWS Secrets Manager at most 256, of letters, digits, spaces and _ . : / = + - @")
	flags.StringVar(&f.Proxy, "proxy", "", "the kind of the broker's profiles file this secret is served behind, one lowercase word such as github or anthropic: a session gets a placeholder and the broker's proxy puts the credential into the calls the kind allows. Unset, the secret is released as its value")
	flags.StringVar(&f.ProxyNarrowed, "proxy-narrowed", "", "true: the secret is served only through its one profile, whose allow narrows its kind's")
	if err := flags.Parse(flagArgs); err != nil {
		return exitUsage(err)
	}
	name, slug, err := secretName(positional)
	if err == nil && (*owner == "" || *tier == "") {
		err = usageErr{errors.New("--owner and --tier are required")}
	}
	if err == nil {
		*owner, err = checkOwnerTier(*owner, *tier)
	}
	if err == nil {
		err = checkType(f.Type)
	}
	if err == nil {
		f.GitHubOwners, err = checkGitHubOwners(f.GitHubOwners, false)
	}
	if err == nil {
		err = checkGitHubOwnersFor(f.Type, f.GitHubOwners, f.GitHubOwners != "")
	}
	if err == nil {
		f.Requesters, err = checkRequesters(f.Requesters, false)
	}
	if err == nil {
		f.Scopes, err = checkScopes(f.Scopes, false)
	}
	if err == nil {
		err = checkAdmin(f.Admin, false)
	}
	if err == nil {
		err = checkProject(f.Project, false)
	}
	if err == nil {
		err = checkProjectChannels(f.ProjectChannels, false)
	}
	if err == nil {
		err = checkMaxGrant(f.MaxGrant, false)
	}
	if err == nil {
		err = checkDefaultGrant(f.DefaultGrant, false)
	}
	if err == nil {
		err = checkGuidance(f.Guidance, false)
	}
	if err == nil {
		err = checkProxy(f.Proxy, false)
	}
	if err == nil {
		err = checkProxyNarrowed(f.ProxyNarrowed, false)
	}
	if err != nil {
		return secretFail(stderr, form, err)
	}
	tags := optionalTags(f)
	s, err := openSession(context.Background(), opts, stderr, form)
	if err != nil {
		return secretFail(stderr, form, err)
	}
	defer s.Close()
	if err := s.requireTypeTag(name, policy.TypeFromTags(tags)); err != nil {
		return secretFailIn(stderr, form, s, err)
	}
	ownerValue, err := s.ownerTag(*owner)
	if err != nil {
		return secretFailIn(stderr, form, s, err)
	}
	tags[policy.TagOwner], tags[policy.TagTier] = ownerValue, *tier
	// A project tag and a proxy tag each bring their rollback guard into the requesters tag,
	// after the list named, as a type brings its own guard (optionalTags).
	guardRequesters(tags)
	// The cross-tag rules weigh the owner tag, which me resolves to only once the sign-in is
	// read, so they are checked here rather than beside the flags — still before the value is
	// read and before anything is written. The owner and tier go into the map above, so the
	// tags the check weighs are the tags this create sends and the broker then reads.
	if err := checkTagsFor(tags); err != nil {
		return secretFailIn(stderr, form, s, err)
	}
	// The store's own limit on a tag value, which on AWS is shorter and narrower than the tag
	// rules' (checkTagValues), checked over every tag the create sends.
	if err := checkTagValues(s.backend, tags); err != nil {
		return secretFailIn(stderr, form, s, err)
	}
	command := createCommand(name, *owner, *tier, f)
	// Install cleanup before the first store call: a signal can arrive after the store has
	// created the empty secret but before its answer reaches the form.
	pending := &pendingCreate{s: s, form: form, name: name, secretType: policy.TypeFromTags(tags), owner: ownerValue, tier: *tier, stdout: stdout, stderr: stderr, created: s.backend.PrepareCreate(s.id(slug), tags)}
	return runCreate(pending, func(deadline time.Time) (string, error) {
		value, err := readSecretValue(name, shellword.Command(s.backend.RerunPrefix(), command...), deadline, stderr)
		if err == nil && policy.ValidType(f.Type) {
			err = checkValueFor(f.Type, value)
		}
		return value, err
	})
}

// ---------------------------------------------------------------------------
// set
// ---------------------------------------------------------------------------

func cmdSecretSet(opts secretstore.WriterOptions, args []string, stdout, stderr io.Writer) int {
	const form = "secret set"
	flagArgs, positional := splitArgs(args, secretFlagValues)
	flags := secretFlags(form, stderr)
	if err := flags.Parse(flagArgs); err != nil {
		return exitUsage(err)
	}
	name, slug, err := secretName(positional)
	if err != nil {
		return secretFail(stderr, form, err)
	}
	s, err := openSession(context.Background(), opts, stderr, form)
	if err != nil {
		return secretFail(stderr, form, err)
	}
	defer s.Close()
	// The value is checked under the type the secret carries, as the broker's minter for that
	// type will read it; a type tag naming no type the broker mints is refused before the value
	// is read, since the broker serves no value under it, and so is a type secret's value where
	// the broker does not say it reads the type tag (requireTypeTag). Whoever stores a value may
	// therefore read that secret's tags, and a store that refuses the read says which permission
	// it needs (tagReadRefusal).
	held, err := s.backend.CurrentTags(s.ctx, s.id(slug))
	if err != nil {
		return secretFailIn(stderr, form, s, s.tagReadRefusal(name, err))
	}
	secretType := policy.TypeFromTags(held.Tags)
	if secretType != "" && !policy.ValidType(secretType) {
		return secretFailIn(stderr, form, s, usageErr{fmt.Errorf("%s's type tag %q names no type the broker mints, and it refuses the secret as %s: retag it --type %s or %s before setting its value", name, secretType, policy.ReasonTypeUnknown, strings.Join(policy.Types, ", "), tagNone)})
	}
	if err := s.requireTypeTag(name, secretType); err != nil {
		return secretFailIn(stderr, form, s, err)
	}
	value, err := readSecretValue(name, shellword.Command(s.backend.RerunPrefix(), "secret", "set", name), time.Time{}, stderr)
	if err == nil && secretType != "" {
		err = checkValueFor(secretType, value)
	}
	if err != nil {
		return secretFailIn(stderr, form, s, err)
	}
	if err := s.backend.Set(s.ctx, s.id(slug), value); err != nil {
		return failWrite(s, stdout, stderr, form, name, err, true)
	}
	fmt.Fprintf(stdout, "set a new value of %s in %s\n", name, s.storeName())
	noteEdgeSpaces(stderr, form, name, value)
	return rereadValue(s, stdout, stderr, form, name, secretType)
}

// ---------------------------------------------------------------------------
// delete, restore
// ---------------------------------------------------------------------------

// cmdSecretDelete schedules a secret's deletion with its store's recovery window (30 days on AWS,
// as RecoveryWindowInDays, and on GCP, as expire_time), never forcing it, so restore can bring the
// secret back until the window ends.
func cmdSecretDelete(opts secretstore.WriterOptions, args []string, stdout, stderr io.Writer) int {
	const form = "secret delete"
	flagArgs, positional := splitArgs(args, secretFlagValues)
	flags := secretFlags(form, stderr)
	if err := flags.Parse(flagArgs); err != nil {
		return exitUsage(err)
	}
	name, slug, err := secretName(positional)
	if err != nil {
		return secretFail(stderr, form, err)
	}
	s, err := openSession(context.Background(), opts, stderr, form)
	if err != nil {
		return secretFail(stderr, form, err)
	}
	defer s.Close()
	deletion, err := s.backend.Delete(s.ctx, s.id(slug))
	if err != nil {
		return failWrite(s, stdout, stderr, form, name, err, false)
	}
	fmt.Fprintf(stdout, "deleted %s in %s\n", name, s.storeName())
	return rereadAfter(s, stdout, stderr, form, name, false, timeOrNil(deletion))
}

func cmdSecretRestore(opts secretstore.WriterOptions, args []string, stdout, stderr io.Writer) int {
	const form = "secret restore"
	flagArgs, positional := splitArgs(args, secretFlagValues)
	flags := secretFlags(form, stderr)
	if err := flags.Parse(flagArgs); err != nil {
		return exitUsage(err)
	}
	name, slug, err := secretName(positional)
	if err != nil {
		return secretFail(stderr, form, err)
	}
	s, err := openSession(context.Background(), opts, stderr, form)
	if err != nil {
		return secretFail(stderr, form, err)
	}
	defer s.Close()
	if err := s.backend.Restore(s.ctx, s.id(slug)); err != nil {
		return failWrite(s, stdout, stderr, form, name, err, false)
	}
	fmt.Fprintf(stdout, "restored %s in %s\n", name, s.storeName())
	return rereadAfter(s, stdout, stderr, form, name, true, nil)
}
