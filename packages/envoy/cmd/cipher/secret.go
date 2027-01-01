package main

import (
	"cmp"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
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

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/buildversion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/backends"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/shellword"
)

type secretForm struct {
	help command
	run  func(secretstore.WriterOptions, []string, io.Writer, io.Writer) int
}

var secretForms []secretForm

func init() {
	secretForms = []secretForm{
		{command{"secret list", "agent-secrets secret list [--json]",
			"List every agent secret, under the environment's cloud credential: its name, owner, tier, type,\nproject, project channels, max grant, default grant, whether it has a value, and its deletion\nonce it is deleted, with the earliest purge beside it on Secrets Manager; --json also prints\neach one's store, secret name, github-owners, requesters, scopes, admin mark, proxy kind, proxy\nnarrowing, whether it carries the project tags' rollback guard and the kinds' rollback guard,\nand its created and last-changed times where the store gives them. Name the store the rows are\nin."}, cmdSecretList},
		{command{"secret show", "agent-secrets secret show NAME [--json] [--expect-writer EMAIL]",
			"Print an agent secret's name, store, secret name, owner, tier, type, github-owners,\nrequesters, scopes, admin mark, project, project channels, whether it carries the project\ntags' rollback guard, max grant, default grant, its created and last-changed times, its judge\nand guidance, its proxy kind and proxy narrowing, whether it carries the kinds' rollback\nguard, its deletion once it is deleted, with the earliest purge beside it on Secrets Manager,\nand its versions. --json includes whether it has a value and current_version, the store's\nidentifier for the current version. --expect-writer EMAIL requires the verified store\nsign-in to match EMAIL. Never print the secret's value."}, cmdSecretShow},
		{command{"secret create", "agent-secrets secret create NAME --owner me|shared|EMAIL|group:EMAIL --tier agent|human [--type " + strings.Join(policy.Types, "|") + "|none] [--github-owners LOGINS] [--requesters LIST] [--scopes LIST] [--admin true] [--project KEY] [--project-channels slack] [--max-grant DURATION] [--default-grant session] [--judge SECONDS] [--guidance TEXT] [--proxy KIND] [--proxy-narrowed true]",
			"Create an agent secret under the environment's cloud credential, then ask the broker to serve it.\n--owner me is the email of the person that credential names, and is refused where it names\nnone; --owner EMAIL names the owning person by email; --owner group:EMAIL names the owning\nGoogle group by its lowercase email. --project KEY makes it a secret of that\nDispatch project: a private project's secret goes only to a session that names the project.\n--project-channels slack marks a Slack bot token: a session whose credential names a private\nproject posts with it only to the Slack channels that project's owner named. Beside either,\nthe requesters tag also holds " + policy.RequestersRollbackGuard + ", which a broker from before\nthose tags refuses rather than serve the secret to every session. --judge SECONDS (1 to 900)\nlets the model judge decide a request for it, granting at most that long, against --guidance\nTEXT; a person decides any other. --proxy KIND names a kind of the broker's profiles\nfile: a session then gets a placeholder, and the broker's proxy puts the credential\ninto the calls the kind allows. --proxy-narrowed true marks a secret served only through\nits one profile, whose allow narrows the kind's. Beside either, the requesters tag also\nholds " + policy.KindsRollbackGuard + ", which a broker from before the kinds refuses rather\nthan release the secret as its value. Read its value from standard input, or\ntype it at a prompt with echo off."}, cmdSecretCreate},
		{command{"secret set", "agent-secrets secret set NAME [--confirm-version] [--expect-app-key-target FILE] [--json]",
			"Set a new agent-secret value under the environment's cloud credential. Then ask the broker to\nserve it. Read the value from standard input, or type it at a prompt with echo off.\nFor Google Secret Manager, print the written resource name on a `version:` line.\n--confirm-version requires a typed secret, a broker that confirms versions and a broker sign-in.\nIt prints the signed reread's version on a `broker version:` line and exits nonzero if the\nbroker does not confirm the version just written.\n--expect-app-key-target requires --confirm-version and an app-key-target-v1 JSON file.\n--json with --confirm-version writes a JSON receipt on success.\nRun `agent-secrets secret set --capabilities` to read the CLI release and target format.\nWhen the store's answer leaves open whether the write landed, this form says so, asks the broker\nto reread the secret, and exits 1."}, cmdSecretSet},
		{command{"secret retag", "agent-secrets secret retag NAME [--owner me|shared|EMAIL|group:EMAIL] [--tier agent|human] [--type " + strings.Join(policy.Types, "|") + "|none] [--github-owners LOGINS|none] [--requesters LIST|none] [--scopes LIST|none] [--admin true|none] [--project KEY|none] [--project-channels slack|none] [--max-grant DURATION|none] [--default-grant session|none] [--judge SECONDS|none] [--guidance TEXT|none] [--proxy KIND|none] [--proxy-narrowed true|none]",
			"Change an agent secret's owner, tier, type, GitHub owners, requesters, scopes, admin mark,\nproject, project channels, max grant, default grant, judge, guidance, proxy kind or proxy\nnarrowing under the environment's cloud credential. Then ask the broker to reread it.\nnone removes a type, GitHub owners, requesters, scopes, the admin mark, a project,\nproject channels, a max grant, a default grant, the judge, the guidance, the proxy kind\nor the proxy narrowing, in a retag of its own.\nWhile the secret carries a project or project channels, the requesters tag holds\n" + policy.RequestersRollbackGuard + " after its list, and --requesters none keeps it; it goes with\nthe last of those two tags. While it carries a proxy kind or proxy narrowing, the requesters\ntag holds " + policy.KindsRollbackGuard + " after its list and that guard, kept and taken out\nthe same way. An administrator changes a shared secret's owner and tier. This\nCLI cannot tell whether a requesters entry naming a service is one the deployment registers: it\nholds no list of them, so the broker's answer to the reread is what catches an unregistered name,\nprinting its refusal and its reason, and the retag exits 1 with the tag written."}, cmdSecretRetag},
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

const sharedRetagRefused = "a shared secret's owner and tier are an administrator's to change"

func cmdSecret(args []string, stdout, stderr io.Writer) int {
	return runSecretForms(secretstore.WriterOptions{Run: runChild}, args, stdout, stderr)
}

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
	for _, a := range args[1:] {
		flagName, _, _ := strings.Cut(a, "=")
		if strings.HasPrefix(flagName, "-") && strings.TrimLeft(flagName, "-") == policy.LegacyTypeTag {
			fmt.Fprintf(stderr, "agent-secrets secret: flag provided but not defined: -%s; use --type on secret create or retag\n", policy.LegacyTypeTag)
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
	fmt.Fprintf(stderr, "agent-secrets secret: unknown form (not printed); the forms are %s\n", secretFormNames())
	return exitUsageError
}

const profileRefusalPrefix = "agent-secrets secret: --profile is not a flag: agent-secrets reads the store credential from the environment, as the cloud's own tools do. "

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

func requireTrustedBrokerURL(base cipheraddr.Address) error {
	if base.Empty() {
		return nil
	}
	u, err := url.Parse(base.Raw())
	if err != nil {
		return usageErr{errors.New("AGENT_SECRETS_URL cannot be read as a URL: it must be https, or http only when the broker's host is loopback")}
	}
	if u.Scheme == "https" || (u.Scheme == "http" && cipheraddr.ThisMachine(u.Hostname())) {
		return nil
	}
	return usageErr{fmt.Errorf("AGENT_SECRETS_URL %q must be https, or http only when the broker's host is loopback (127.0.0.1, [::1] or localhost): this command acts on the broker's settings (the store a secret form writes, the audience of the identity token this machine mints) or sends it a workflow run's token, so a plain-http broker on the network is refused", base)}
}

type usageErr struct{ error }

func secretFail(stderr io.Writer, form string, err error) int {
	fmt.Fprintf(stderr, "agent-secrets %s: %v\n", form, err)
	var usage usageErr
	if errors.As(err, &usage) {
		return exitUsageError
	}
	return 1
}

var secretFlagValues = map[string]bool{"owner": true, "tier": true, "type": true, "github-owners": true, "requesters": true, "scopes": true, "admin": true, "project": true, "project-channels": true, "max-grant": true, "default-grant": true, "judge": true, "guidance": true, "proxy": true, "proxy-narrowed": true, "expect-app-key-target": true, "expect-writer": true}

func secretFlags(form string, stderr io.Writer) *flagSet {
	return newFlagSet(form, stderr)
}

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

var secretStdin io.Reader = os.Stdin

var stdinTerminal = func(r io.Reader) (fd int, ok bool) {
	f, isFile := r.(*os.File)
	if !isFile || !term.IsTerminal(int(f.Fd())) {
		return 0, false
	}
	return int(f.Fd()), true
}

var disableCoreDumps = sync.OnceValue(preventCoreDumps)

var readHidden = readHiddenAtTerminal

var onSignalDeath func()

var errMoreThanOneLine = errors.New("more than one line was entered at the prompt")

var errPasteCutShort = errors.New("the paste was cut short before its closing mark")

var errValueCutShort = errors.New("the terminal hung up before the value ended")

var errPromptStopped = errors.New("the terminal stopped while reading the value")

var errValueTimedOut = errors.New("no value came in time")

type valueDeadlineNotice struct {
	inPaste   bool
	interrupt byte
}

func (valueDeadlineNotice) Error() string { return errValueTimedOut.Error() }

func (valueDeadlineNotice) Is(target error) bool { return target == errValueTimedOut }

func (n valueDeadlineNotice) ends() string {
	switch {
	case n.inPaste:
		return "this entry ends: finish the paste, then press Enter, and the create deletes it then"
	case n.interrupt != 0:
		return "you press Enter to end this entry, and the create deletes it then; " + keyName(n.interrupt) + " deletes it now"
	}
	return "you press Enter to end this entry, or end this process (close this terminal, or send it SIGTERM), and the create deletes it then"
}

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

var valueReadWindow = policy.PendingValueWindow

var promptClock = clock.Real()

var errNoForeground = errors.New("no shell can bring the value prompt to the foreground of this terminal")

var errNoValuePrompt = errors.New("no value prompt is available on this platform")

type promptControlByteError struct {
	c                     byte
	textBefore, textAfter bool
}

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

func readSecretValue(name, pipeTo string, deadline time.Time, stderr io.Writer) (string, error) {
	if err := disableCoreDumps(); err != nil {
		return "", err
	}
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
			var timedOut valueDeadlineNotice
			if errors.As(reason, &timedOut) {
				fmt.Fprintf(stderr, "\nThe value deadline passed with an entry under way: no value came within %s of the create, so none is stored. The empty secret %s stays in the store until %s. Then run %s again and type the whole value.\n", valueWindowText(), name, timedOut.ends(), pipeTo)
				return
			}
			fmt.Fprintf(stderr, "\nNothing was stored. Press Enter to finish discarding this entry, then run %s again and type the whole value.\n", pipeTo)
		})
		if prompted {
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

func valueTimedOut(pipeTo string) error {
	return fmt.Errorf("nothing was stored: %w, within %s of the create, as long as the broker holds a new secret waiting for its value, so the create gave up; run %s again", errValueTimedOut, valueWindowText(), pipeTo)
}

func valueWindowText() string {
	if valueReadWindow >= time.Minute && valueReadWindow%time.Minute == 0 {
		return fmt.Sprintf("%d minutes", valueReadWindow/time.Minute)
	}
	return valueReadWindow.String()
}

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

func checkValueFor(secretType, value string) error {
	if err := policy.DecodeValue(secretType, value); err != nil {
		return usageErr{fmt.Errorf("the broker refuses this value as %s secret's, so nothing is written: %w", withArticle(secretType), err)}
	}
	return nil
}

func withArticle(secretType string) string {
	if secretType != "" && strings.ContainsRune("aeiou", rune(secretType[0])) {
		return "an " + secretType
	}
	return "a " + secretType
}

func formatTime(t *time.Time) string {
	if t == nil {
		return "-"
	}
	return t.UTC().Format(time.RFC3339)
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

type secretSession struct {
	ctx          context.Context
	broker       *client
	backend      secretstore.Writer
	src          source
	readsTypeTag bool
	settings     Settings
	signerOnce   sync.Once
	signer       proofSigner
	noSigner     error
}

func (s *secretSession) rereadSigner() (proofSigner, error) {
	s.signerOnce.Do(func() { s.signer, s.noSigner = heldSigner() })
	return s.signer, s.noSigner
}

var errSignedRereadMissingProof = errors.New("the broker received no Proof header on the signed reread")

func (s *secretSession) askReread(ctx context.Context, name string) (r Reread, unsigned, err error) {
	return s.askRereadVersion(ctx, name, false)
}

func (s *secretSession) askRereadVersion(ctx context.Context, name string, confirm bool) (r Reread, unsigned, err error) {
	signer, unsigned := s.rereadSigner()
	if signer != nil {
		r, err = s.broker.RereadSecret(ctx, signer, name, confirm)
		switch {
		case err == nil && !r.Told:
			return r, errSignedRereadMissingProof, nil
		case !proofFailed(err):
			return r, nil, err
		}
		unsigned = fmt.Errorf("the signed reread failed: %w", err)
	}
	r, err = s.broker.RereadSecret(ctx, nil, name, false)
	return r, unsigned, err
}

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

func whoDecides(view secretView, settings Settings) string {
	judged := settings.JudgeKeys
	entry, hasJudge := judged[view.Name]
	var profiles []string
	var profileSeconds uint32
	for name, key := range judged {
		if key.Source == view.Name && name != view.Name {
			profiles = append(profiles, name)
			profileSeconds = key.Seconds
		}
	}
	slices.Sort(profiles)
	var decides string
	switch {
	case view.Admin == "true":
		decides = "a person, on the broker page: an administrator's key, which the judge never decides"
	case view.Type == policy.TypeAnthropicFederation:
		decides = "a person, on the broker page: an Anthropic federation key, which the judge never decides"
	case hasJudge:
		decides = fmt.Sprintf("the model judge, up to %s, against its guidance; the key's person only if the judge cannot decide", time.Duration(entry.Seconds)*time.Second)
	case len(profiles) > 0:
		decides = fmt.Sprintf("the model judge, up to %s, for the profiles made from this key (%s), against its guidance; the key's person only if the judge cannot decide", time.Duration(profileSeconds)*time.Second, settings.words(strings.Join(profiles, ", ")))
	case view.Judge != "":
		decides = "a person, on the broker page: the broker gives the judge nothing of this key now"
	default:
		decides = "a person, on the broker page"
	}
	if view.Tier == policy.TierAgent {
		decides = "nobody, for a session its tags allow; otherwise " + decides
	}
	return decides
}

func (s *secretSession) Close() error { return s.backend.Close() }

func (s *secretSession) id(slug string) string { return s.settings.SecretsPrefix + slug }

func (s *secretSession) storeName() string { return s.src.storeName() }

func (s *secretSession) refusedAs(err error) error {
	if !s.backend.AccessDenied(err) {
		return err
	}
	return fmt.Errorf("%w; the store refused %s; %s", err, s.backend.Identity(), s.backend.ChooseAnother())
}

func (s *secretSession) tagReadRefusal(name string, err error) error {
	if !s.backend.AccessDenied(err) {
		return fmt.Errorf("read %s's tags for its type: %w", name, err)
	}
	return fmt.Errorf("read %s's tags for its type, which needs %s: %w", name, s.backend.TagReadPermission(), err)
}

type tagValueChecker interface {
	CheckTagValues(tags map[string]string) error
}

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

func (s *secretSession) requireTypeTag(name, secretType string) error {
	if secretType == "" || s.readsTypeTag {
		return nil
	}
	return fmt.Errorf("%s would hold the type %s, and %s does not say it reads the type tag: its GET /v1/settings sends no secret_type_tag, as no broker from before that tag does. Such a broker serves a secret that carries type alone as a stored secret, releasing what it stores to every grant, and its reread names no type to check, so nothing is written. Move the broker to the release this agent-secrets is from (%s) or a later one, or run this with the agent-secrets of the broker's own release",
		name, secretType, s.src.brokerAt(), buildversion.String())
}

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

func secretFailIn(stderr io.Writer, form string, s *secretSession, err error) int {
	return secretFail(stderr, form, fmt.Errorf("%w; looked in %s", s.refusedAs(err), s.storeName()))
}

func failWrite(s *secretSession, stdout, stderr io.Writer, form, name string, err error, valueWrite bool) int {
	if secretstore.Unknown(err) {
		return failOpen(s, stdout, stderr, form, name, err, valueWrite)
	}
	return secretFailIn(stderr, form, s, err)
}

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

var openSecretBackend = openStoreWriter

func openStoreWriter(ctx context.Context, opts secretstore.WriterOptions, base cipheraddr.Address, settings Settings) (secretstore.Writer, error) {
	backend, err := backends.Lookup(cmp.Or(settings.Store, secretstore.DefaultName))
	if err != nil {
		return nil, fmt.Errorf("the broker's settings name an unknown secret store %s", settings.words(strconv.Quote(settings.Store)))
	}
	if backend.Development() && !loopbackBroker(base) {
		return nil, fmt.Errorf("the broker's settings name the %s store, a local stack's development store, and the broker %s is not on this machine (its host is not loopback), so no secret form writes it", backend.Kind(), base)
	}
	return backend.OpenWriter(ctx, settings.store(), opts)
}

func loopbackBroker(base cipheraddr.Address) bool {
	u, err := url.Parse(base.Raw())
	return err == nil && cipheraddr.ThisMachine(u.Hostname())
}

func rereadAfter(s *secretSession, stdout, stderr io.Writer, form, name string, wantServed bool, restorable *time.Time) int {
	if _, ok := reread(s, stdout, stderr, form, name, "", wantServed, restorable); !ok {
		return 1
	}
	return 0
}

func rereadValue(s *secretSession, stdout, stderr io.Writer, form, name, secretType string) int {
	r, ok := reread(s, stdout, stderr, form, name, secretType, true, nil)
	if !ok {
		return 1
	}
	return rereadValueType(s, stderr, form, name, secretType, r)
}

func rereadValueType(s *secretSession, stderr io.Writer, form, name, secretType string, r Reread) int {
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

func reread(s *secretSession, stdout, stderr io.Writer, form, name, secretType string, wantServed bool, restorable *time.Time) (Reread, bool) {
	return rereadAndReport(s, stdout, stderr, form, name, secretType, wantServed, restorable, false)
}

func rereadAndReport(s *secretSession, stdout, stderr io.Writer, form, name, secretType string, wantServed bool, restorable *time.Time, confirm bool) (Reread, bool) {
	r, unsigned, err := s.askRereadVersion(s.ctx, name, confirm)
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
	tagHolds := secretType == "" || typeTagHolds(s, stderr, form, name, secretType)
	if ok && !r.Told {
		if confirm {
			fmt.Fprintf(stderr, "agent-secrets %s: the write stands, but the broker could not confirm how it serves %s (%v)\n", form, name, unsigned)
		} else if tagHolds {
			sayUnchecked(s, stderr, form, name, secretType, unsigned)
		}
	}
	return r, ok && tagHolds
}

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

func rereadOpen(s *secretSession, stdout, stderr io.Writer, form, name string) {
	r, _, err := s.askReread(s.ctx, name)
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets %s: %s could not be asked to reread %s: %v. Once the store holds what you want, ask for the reread with `%s`\n", form, s.src.brokerAt(), name, err, rereadCommand(name))
		return
	}
	printReread(s, stdout, name, r, false, nil)
}

func rereadCommand(name string) string {
	return fmt.Sprintf(`u=${%s:?set it to the broker address in ~/.config/agent-secrets/config} && curl -sSf -o /dev/null -X POST "${u%%"${u##*[!/]}"}/v1/secrets/%s/reread"`, brokerURLVar, name)
}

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
	// Judge and Guidance are the judge and guidance tags as the store holds them, "" for a
	// secret carrying none (policy.TagJudge, policy.TagGuidance). Who decides a request for the
	// key is secret show's own line, which reads the broker's answer beside them (whoDecides).
	Judge    string `json:"judge"`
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
	// Duplicates names every active source sharing this name; the broker serves none.
	Duplicates []string `json:"duplicates,omitempty"`
}

func (v secretView) withTags(tags map[string]string) secretView {
	v.Owner, v.Tier = tags[policy.TagOwner], tags[policy.TagTier]
	v.Type, v.GitHubOwners, v.MaxGrant, v.DefaultGrant = policy.TypeFromTags(tags), tags[policy.TagGitHubOwners], tags[policy.TagMaxGrant], tags[policy.TagDefaultGrant]
	v.Scopes, v.Admin = tags[policy.TagScopes], tags[policy.TagAdmin]
	v.Judge, v.Guidance = tags[policy.TagJudge], tags[policy.TagGuidance]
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

func viewOf(l secretstore.Listing, prefix string) secretView {
	return secretView{
		Name: policy.DisplayName(prefix, l.ID), SecretName: l.ID, HasValue: l.HasCurrentValue,
		Created: timeOrNil(l.Created), LastChanged: timeOrNil(l.LastChanged),
		Deleted: timeOrNil(l.Deleted), EarliestPurge: timeOrNil(l.EarliestPurge), PurgeWindow: l.PurgeWindow,
		Versions: l.Versions, Duplicates: l.Duplicates,
	}.withTags(l.Tags)
}

func timeOrNil(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func writeIndentedJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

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
	fmt.Fprintf(stderr, "Every row is a secret in %s.\n", s.storeName())
	for _, v := range views {
		if len(v.Duplicates) > 0 {
			fmt.Fprintf(stderr, "%s: name-duplicated (%s); the broker serves none of these items.\n", v.Name, strings.Join(v.Duplicates, ", "))
		}
	}
	if i := slices.IndexFunc(views, func(v secretView) bool { return v.EarliestPurge != nil }); i >= 0 {
		fmt.Fprintf(stderr, "EARLIEST_PURGE is the deletion plus %s: restore works at least until then; the window the delete chose may be longer.\n", views[i].PurgeWindow)
	}
	return 0
}

func cmdSecretShow(opts secretstore.WriterOptions, args []string, stdout, stderr io.Writer) int {
	const form = "secret show"
	flagArgs, positional := splitArgs(args, secretFlagValues)
	flags := secretFlags(form, stderr)
	asJSON := flags.Bool("json", false, "print the secret as JSON")
	expectWriter := flags.String("expect-writer", "", "refuse unless the verified store login has this email")
	if err := flags.Parse(flagArgs); err != nil {
		return exitUsage(err)
	}
	_, slug, err := secretName(positional)
	if err != nil {
		return secretFail(stderr, form, err)
	}
	s, err := openSession(context.Background(), opts, stderr, form)
	if err != nil {
		return secretFail(stderr, form, err)
	}
	defer s.Close()
	if flagGiven(flags, "expect-writer") {
		account, err := s.backend.PersonEmail(s.ctx)
		if err != nil {
			return secretFailIn(stderr, form, s, fmt.Errorf("verify the expected writer: %w", err))
		}
		if account != *expectWriter {
			return secretFail(stderr, form, errors.New("the verified store sign-in differs from the expected writer"))
		}
	}
	listing, err := s.backend.Describe(s.ctx, s.id(slug), secretstore.ReadOptions{IncludeDeleted: true, Versions: true})
	if err != nil {
		return secretFailIn(stderr, form, s, err)
	}
	view := viewOf(listing, s.settings.SecretsPrefix)
	view.Store = s.storeName()

	if *asJSON {
		if err := writeIndentedJSON(stdout, struct {
			secretView
			Versions       map[string][]string `json:"versions"`
			CurrentVersion string              `json:"current_version"`
		}{view, view.Versions, listing.Version}); err != nil {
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
	fmt.Fprintf(stdout, "judge: %s\nguidance: %s\ndecides: %s\n", orDash(view.Judge), orDash(view.Guidance), whoDecides(view, s.settings))
	fmt.Fprintf(stdout, "proxy: %s\nproxy_narrowed: %s\nkinds_rollback_guard: %s\n", orDash(view.Proxy), orDash(view.ProxyNarrowed), kindsGuard)
	if len(view.Duplicates) > 0 {
		fmt.Fprintf(stdout, "refused: name-duplicated\nduplicates: %s\n", strings.Join(view.Duplicates, ", "))
	}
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

func cmdSecretCreate(opts secretstore.WriterOptions, args []string, stdout, stderr io.Writer) int {
	const form = "secret create"
	flagArgs, positional := splitArgs(args, secretFlagValues)
	flags := secretFlags(form, stderr)
	owner := flags.String("owner", "", "me (the email of the person your AWS or Google sign-in names), shared, a person's email, or group: and a Google group's lowercase email")
	tier := flags.String("tier", "", "agent (its owner's agents use it without asking) or human (a person approves each use)")
	var f tagFlags
	flags.StringVar(&f.Type, "type", "", strings.Join(policy.Types, ", ")+" or none (the default)")
	flags.StringVar(&f.GitHubOwners, "github-owners", "", `the GitHub accounts a github-app or github-app-kms secret mints for, or a github-installations secret hands stored tokens over for, separated by spaces ("<login> <login>")`)
	flags.StringVar(&f.Requesters, "requesters", "", `the people (each by their lowercase sign-in email), Google groups (each as group: and its lowercase email) and registered services that may ask for this secret at all, separated by spaces ("<email> group:<email> <service>"); an admin secret, a google-service-account one, a google-session one and an anthropic-federation one each need a --max-grant of an hour or less, and a secret that only lists who may ask keeps its own cap, or none`)
	flags.StringVar(&f.Scopes, "scopes", "", `the OAuth scopes the token a google-service-account secret mints carries, each the part of a Google scope after https://www.googleapis.com/auth/, separated by spaces ("cloud-platform bigquery"); read on that type alone, and a secret without it mints cloud-platform`)
	flags.StringVar(&f.Admin, "admin", "", "true marks a secret whose grant is an administrator's: such a secret is human tier, so a person approves each release, names its requesters, and bounds its grants to an hour with --max-grant")
	flags.StringVar(&f.Project, "project", "", "the key of the Dispatch project the secret belongs to (PRIV): a private project's secret goes only to a session that names the project in AGENT_SECRETS_PROJECTS, and only a broker that can ask Dispatch serves it. Unset, the secret belongs to no project")
	flags.StringVar(&f.ProjectChannels, "project-channels", "", "slack: the secret is a Slack bot token, which a session or pod whose credential names a private Dispatch project spends only through the airlock, on a Slack post to a channel that project's owner named. Unset, no project's owner limits it")
	flags.StringVar(&f.MaxGrant, "max-grant", "", "the longest grant duration this secret allows")
	flags.StringVar(&f.DefaultGrant, "default-grant", "", "session: a request with no --ttl lasts until its session ends, not 12 hours")
	flags.StringVar(&f.Judge, "judge", "", "whole seconds from 1 to 900: the model judge decides a request for this secret, granting at most that long, against its --guidance. Unset, a person decides it")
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
		err = checkJudge(f.Judge, false)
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
	guardRequesters(tags)
	if err := checkTagsFor(tags); err != nil {
		return secretFailIn(stderr, form, s, err)
	}
	if err := checkTagValues(s.backend, tags); err != nil {
		return secretFailIn(stderr, form, s, err)
	}
	command := createCommand(name, *owner, *tier, f)
	pending := &pendingCreate{s: s, form: form, name: name, secretType: policy.TypeFromTags(tags), owner: ownerValue, tier: *tier, stdout: stdout, stderr: stderr, created: s.backend.PrepareCreate(s.id(slug), tags)}
	return runCreate(pending, func(deadline time.Time) (string, error) {
		value, err := readSecretValue(name, shellword.Command(s.backend.RerunPrefix(), command...), deadline, stderr)
		if err == nil && policy.ValidType(f.Type) {
			err = checkValueFor(f.Type, value)
		}
		return value, err
	})
}

const appKeyTargetFormat = "app-key-target-v1"

func cmdSecretSet(opts secretstore.WriterOptions, args []string, stdout, stderr io.Writer) int {
	const form = "secret set"
	if slices.Equal(args, []string{"--capabilities"}) {
		if err := writeIndentedJSON(stdout, map[string]string{"version": buildversion.String(), "app_key_target": appKeyTargetFormat}); err != nil {
			return secretFail(stderr, form, err)
		}
		return 0
	}
	flagArgs, positional := splitArgs(args, secretFlagValues)
	flags := secretFlags(form, stderr)
	confirm := flags.Bool("confirm-version", false, "")
	expectedTarget := flags.String("expect-app-key-target", "", "")
	asJSON := flags.Bool("json", false, "print a JSON receipt after confirmation")
	if err := flags.Parse(flagArgs); err != nil {
		return exitUsage(err)
	}
	bindTarget := flagGiven(flags, "expect-app-key-target")
	if bindTarget && (!*confirm || *expectedTarget == "") {
		return secretFail(stderr, form, usageErr{errors.New("--expect-app-key-target requires --confirm-version and a target file")})
	}
	if *asJSON && !*confirm {
		return secretFail(stderr, form, usageErr{errors.New("--json requires --confirm-version")})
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
	writer, versioned := s.backend.(secretstore.VersionedWriter)
	var signer proofSigner
	if *confirm {
		if !versioned || !s.settings.SecretVersionReadback {
			return secretFail(stderr, form, errors.New("the broker does not support version confirmation for this store, so nothing was written"))
		}
		if secretType == "" {
			return secretFail(stderr, form, errors.New("version confirmation requires a typed secret, so nothing was written"))
		}
		signer, err = s.rereadSigner()
		if signer == nil {
			return secretFail(stderr, form, fmt.Errorf("version confirmation needs a broker sign-in (%s), so nothing was written: %w", cipherclient.SignInCommand, err))
		}
	}
	if bindTarget && secretType != policy.TypeGitHubApp {
		return secretFail(stderr, form, errors.New("the App key target requires a github-app secret, so nothing was written"))
	}
	value, err := readSecretValue(name, shellword.Command(s.backend.RerunPrefix(), "secret", "set", name), time.Time{}, stderr)
	if err == nil && secretType != "" {
		err = checkValueFor(secretType, value)
	}
	if err != nil {
		return secretFailIn(stderr, form, s, err)
	}
	if *confirm {
		self, _, err := s.broker.Self(s.ctx, signer)
		if err == nil && self.EnrollmentID == "" {
			err = errors.New("the broker returned no enrollment")
		}
		if err != nil {
			return secretFail(stderr, form, fmt.Errorf("could not check the broker sign-in, so nothing was written: %w", err))
		}
	}
	if bindTarget {
		if err := verifyAppKeyTarget(s, *expectedTarget, name, slug, value); err != nil {
			return secretFailIn(stderr, form, s, fmt.Errorf("nothing was written: %w", err))
		}
	}
	messages := stdout
	if *asJSON {
		messages = stderr
	}
	var written string
	if versioned {
		written, err = writer.SetVersion(s.ctx, s.id(slug), value)
	} else {
		err = s.backend.Set(s.ctx, s.id(slug), value)
	}
	if err != nil {
		if secretstore.Landed(err) {
			fmt.Fprintf(stderr, "agent-secrets %s: the new value of %s stands in %s, but %v\n", form, name, s.storeName(), s.refusedAs(err))
			if *confirm {
				confirmWrittenVersion(s, messages, stderr, form, name, secretType, written)
			} else {
				rereadValue(s, messages, stderr, form, name, secretType)
			}
			return 1
		}
		return failWrite(s, messages, stderr, form, name, err, true)
	}
	fmt.Fprintf(messages, "set a new value of %s in %s\n", name, s.storeName())
	if written != "" {
		fmt.Fprintf(messages, "version: %s\n", written)
	}
	noteEdgeSpaces(stderr, form, name, value)
	if *confirm {
		if confirmWrittenVersion(s, messages, stderr, form, name, secretType, written) != 0 {
			return 1
		}
		if *asJSON {
			if err := writeIndentedJSON(stdout, map[string]string{"version": written, "broker_version": written}); err != nil {
				return secretFail(stderr, form, fmt.Errorf("the confirmed write stands, but the receipt could not be printed: %w", err))
			}
		}
		return 0
	}
	return rereadValue(s, stdout, stderr, form, name, secretType)
}

func verifyAppKeyTarget(s *secretSession, path, name, slug, value string) error {
	var target struct {
		Format   string              `json:"format"`
		Name     string              `json:"name"`
		Secret   string              `json:"secret_name"`
		Owner    string              `json:"owner"`
		Type     string              `json:"type"`
		Accounts string              `json:"github_owners"`
		Created  time.Time           `json:"created"`
		Versions map[string][]string `json:"versions"`
		HasValue *bool               `json:"has_value"`
		AppID    string              `json:"app_id"`
		Replace  *bool               `json:"replace"`
		Current  *string             `json:"current_version"`
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read the expected App key target: %w", err)
	}
	if err := jsonv2.Unmarshal(body, &target, jsonv2.RejectUnknownMembers(true)); err != nil || target.Format != appKeyTargetFormat || target.Replace == nil {
		return errors.New("cannot decode the expected App key target")
	}
	if target.Versions == nil || target.HasValue == nil || target.Current == nil {
		return errors.New("the version history is unknown")
	}
	if target.Created.IsZero() {
		return errors.New("the secret creation time is unknown")
	}
	if !*target.Replace && len(target.Versions) != 0 {
		return errors.New("the owner must authorize replacement of the existing version history")
	}
	var app struct {
		ID  string `json:"app_id"`
		Key string `json:"private_key"`
	}
	if err := jsonv2.Unmarshal([]byte(value), &app, jsonv2.RejectUnknownMembers(true)); err != nil || app.ID == "" || app.ID != target.AppID {
		return errors.New("the App ID changed after preflight")
	}
	account, err := s.backend.PersonEmail(s.ctx)
	if err != nil {
		return fmt.Errorf("verify the Google sign-in against the recorded owner: %w", err)
	}
	id := s.id(slug)
	listing, err := s.backend.Describe(s.ctx, id, secretstore.ReadOptions{Versions: true})
	if err != nil {
		return fmt.Errorf("confirm the App key target metadata: %w", err)
	}
	if account != target.Owner || account != listing.Tags[policy.TagOwner] {
		return errors.New("the verified Google sign-in differs from the secret's recorded owner")
	}
	if listing.Versions == nil {
		return errors.New("the version history is unknown")
	}
	if listing.Created.IsZero() {
		return errors.New("the secret creation time is unknown")
	}
	if target.Name != name || listing.ID != id || listing.ID != target.Secret || target.Type != policy.TypeGitHubApp ||
		policy.TypeFromTags(listing.Tags) != target.Type || target.Accounts == "" || listing.Tags[policy.TagGitHubOwners] != target.Accounts ||
		!listing.Created.Equal(target.Created) || listing.HasCurrentValue != *target.HasValue || listing.Version != *target.Current ||
		!maps.EqualFunc(listing.Versions, target.Versions, slices.Equal) {
		return errors.New("the target metadata changed before the write")
	}
	return nil
}

func confirmWrittenVersion(s *secretSession, stdout, stderr io.Writer, form, name, secretType, written string) int {
	r, ok := rereadAndReport(s, stdout, stderr, form, name, secretType, true, nil, true)
	if ok && r.Told && r.Name == name {
		ok = rereadValueType(s, stderr, form, name, secretType, r) == 0
	}
	if ok && (!r.Told || r.Name != name || r.Version == "") {
		secretFail(stderr, form, fmt.Errorf("the write to %s stands, but the broker returned no confirmed version of type %s", name, secretType))
		ok = false
	}
	if ok && r.Version != written {
		secretFail(stderr, form, fmt.Errorf("the write to %s stands at version %q, but the broker confirmed %q", name, written, s.settings.words(r.Version)))
		ok = false
	}
	if !ok {
		if r.Told && !r.Served {
			fmt.Fprintln(stderr, "The write stands.")
		}
		route := s.broker.baseURL.Call(s.broker.route("/v1/secrets/" + name + "/reread"))
		fmt.Fprintf(stderr, "To ask the broker again without writing, run `proof=$(agent-secrets sign --method POST --url %s) && curl -fsS -X POST -H \"Proof: $proof\" %s`\n",
			shellword.Word(route), shellword.Word(route+"?confirm_version=true"))
		return 1
	}
	fmt.Fprintf(stdout, "broker version: %s\n", s.settings.words(r.Version))
	return 0
}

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
