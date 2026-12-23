// Package topology runs the commands that apply and check Envoy's declared JetStream topology.
package topology

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/redact"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const usageText = `usage: envoy-infra topology apply --servers <urls> (--token-file <path> | --seed-file <path> | --google-audience <audience>) [--admit-wait <duration>] [--placement-wait <duration>]
       envoy-infra topology check --servers <urls> (--token-file <path> | --seed-file <path>) [--admit-wait <duration>]
       envoy-infra topology list --json
  apply makes missing stores and their declared consumers, but in fresh consumer-name mode no
    consumer Dispatch names afresh, and updates toward the declared settings without deleting
    anything or lowering a limit. While every failure of a run is a create, or an update that
    raises a stream's replicas, answered "no suitable peers for placement, peer offline" (error
    code 10005), as a hub answers after a member's route pool registers again until that
    member's next statistics reach the meta leader and while a member is down; a request answered
    "JetStream system temporarily unavailable" (error code 10008); or a read of a stream no member
    answers within 5 seconds, the last two as a hub leaves them while it elects a leader, apply
    runs again after each pause of 1 second, a chosen length, until a run is taken or fails
    another way, --placement-wait passes, or the command is stopped. It logs each such answer
    with the time. A create or an update answered 10008, which the hub may still have made, is
    listed once a later run is taken.
  check reads the declared stores and consumers without changing anything and compares every
    key of each configuration; each difference is printed on its own line, named by its JSON
    key. In fresh consumer-name mode a missing consumer Dispatch names afresh is reported as owed
    to Dispatch, not as a difference.
  list prints the declared table as one JSON object without connecting: the table's version, its
    inputs' digest, fileStore (the bytes each hub member's file store needs: the byte limits of the
    stores that have one, with a tenth more for Raft; an unbounded bucket adds nothing), and each
    store's name, kind, owner, byte and message limits, age, copies and durables.
  --servers is the hub's NATS URLs, comma-separated.
  --token-file holds the topology service's token for the auth service. --seed-file instead
    holds a static topology user's nkey seed. apply also takes --google-audience for a Google
    service identity token from the metadata server. Choose exactly one credential.
  --admit-wait defaults to 0. It is one bound, from the command's start, on the wait for admission
    and apply's wait for a grant together. Authorization refusals are logged with the time and
    retried every 10 seconds until it passes. Any other connection error ends the command at once.
    A request or a subscription of apply's that the grant refuses is logged as
    "<time> refused: <subject>"; apply then closes the connection and, 10 seconds later, connects
    again, which takes the auth service's grant at that moment, and applies again from the first
    row, until a run is taken or the bound passes, where it exits 1 naming the last refused
    subject. At 0 the first refusal of either kind ends the command, and a refused request ends
    check whatever the bound.
  --placement-wait bounds apply's wait on those answers, from its first such answer; past it
    apply exits 1 with the last answer. It defaults to 0, no bound of its own, unlike
    --admit-wait's 0: a member that stays down, or a hub that stays without a leader, then holds
    apply until the command gets SIGINT or SIGTERM, as a Job's deadline sends it. apply alone takes
    it.
  --help prints this help.
  ENVOY_CONSUMER_NAMES: unset or fixed makes every declared consumer; fresh leaves the creation of
    each consumer Dispatch names afresh to Dispatch. Any other value is a usage error.
  Exit codes: 0 applied or no differences; 1 a difference, refusal or failed request; 2 usage.
`

const admissionInterval = 10 * time.Second

// Command runs `envoy-infra topology` with args, the words after "topology", and returns its
// exit code. It reads the consumer-name mode once through the caller's environment lookup before
// connecting, so concurrent calls need not change the process environment.
func Command(ctx context.Context, args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	return commandWithClock(ctx, args, stdout, stderr, getenv, clock.Real())
}

func commandWithClock(ctx context.Context, args []string, stdout, stderr io.Writer, getenv func(string) string, c waitClock) int {
	word := ""
	if len(args) > 0 {
		word = args[0]
	}
	switch word {
	case "-h", "-help", "--help":
		stderrf(stderr, "%s", usageText)
		return 0
	case "list":
		return list(args[1:], stdout, stderr)
	case "apply", "check":
	default:
		stderrf(stderr, "envoy-infra topology: the subcommand is apply, check or list\n")
		stderrf(stderr, "%s", usageText)
		return 2
	}
	program := "envoy-infra topology " + word
	flags := flag.NewFlagSet(program, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	servers := flags.String("servers", "", "the hub's NATS URLs, comma-separated")
	tokenFile := flags.String("token-file", "", "the topology service's token file")
	seedFile := flags.String("seed-file", "", "the static topology user's nkey seed file")
	var googleAudience string
	if word == "apply" {
		flags.StringVar(&googleAudience, "google-audience", "", "the topology service's Google identity token audience")
	}
	admitWait := flags.Duration("admit-wait", 0, "the bound on waiting for authorization")
	placementWait := flags.Duration("placement-wait", 0, "the bound on applying again on a peer offline or a hub with no leader")
	usage := func(problem string) int {
		stderrf(stderr, "%s: %s\n", program, problem)
		stderrf(stderr, "%s", usageText)
		return 2
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			stderrf(stderr, "%s", usageText)
			return 0
		}
		return usage("a flag it does not take, or a value it cannot parse")
	}
	if flags.NArg() > 0 {
		return usage("it takes no words after its flags")
	}
	googleAudience = strings.TrimSpace(googleAudience)
	credentials := 0
	for _, value := range [...]string{*tokenFile, *seedFile, googleAudience} {
		if value != "" {
			credentials++
		}
	}
	if credentials != 1 {
		if word == "apply" {
			return usage("exactly one of --token-file, --seed-file and --google-audience is required")
		}
		return usage("exactly one of --token-file and --seed-file is required, not both or neither")
	}
	if *servers == "" {
		return usage("--servers is required")
	}
	if *admitWait < 0 {
		return usage("--admit-wait must be 0 or greater")
	}
	if *placementWait < 0 {
		return usage("--placement-wait must be 0 or greater")
	}
	if word == "check" {
		set := false
		flags.Visit(func(f *flag.Flag) { set = set || f.Name == "placement-wait" })
		if set {
			return usage("--placement-wait is a flag of apply alone")
		}
	}
	value := getenv(core.EnvConsumerNames)
	if err := core.CheckConsumerNames(core.EnvConsumerNames, value); err != nil {
		return usage(err.Error())
	}
	names := reconcile.FixedNames
	if value == reconcile.FreshNames.String() {
		names = reconcile.FreshNames
	}

	reader := natscred.ServiceFile(*tokenFile, "--token-file")
	if googleAudience != "" {
		reader = natscred.ServiceGoogle(googleAudience, "--google-audience")
	}
	end := c.Now().Add(*admitWait)
	admit := func(ctx context.Context) (*attempt, error) {
		return admitted(ctx, c, *servers, *seedFile, reader, *admitWait, end, stderr)
	}
	if word == "apply" {
		wait := &grantWait{admit: admit, clock: c, bound: *admitWait, end: end, stderr: stderr, names: names}
		defer wait.close()
		changes, err := applyWhileMomentary(ctx, c, stderr, *placementWait, wait.apply)
		var printErr error
		for _, change := range changes {
			if _, printErr = fmt.Fprintln(stdout, change.String()); printErr != nil {
				break
			}
		}
		printOutputError(stderr, program, "the changes it made", printErr)
		if err != nil {
			printErrors(stderr, program, err)
			return 1
		}
		return 0
	}
	held, err := admit(ctx)
	if err != nil {
		stderrf(stderr, "%s: connect: %v\n", program, err)
		return 1
	}
	defer held.close()
	differences, owed, err := reconcile.Check(held.work, held.conn, topology.Declared(), names)
	var printErr error
	for _, difference := range differences {
		if _, printErr = fmt.Fprintln(stdout, difference.String()); printErr != nil {
			break
		}
	}
	if printErr == nil {
		for _, consumer := range owed {
			if _, printErr = fmt.Fprintln(stdout, consumer.String()); printErr != nil {
				break
			}
		}
	}
	printOutputError(stderr, program, "the differences and owed consumers it found", printErr)
	if err != nil {
		printErrors(stderr, program, requestError(held.work, err))
		return 1
	}
	if len(differences) > 0 {
		return 1
	}
	return 0
}

// attempt is one admitted connection of the command and the context of the requests sent on it. A
// request or a subscription the grant refuses draws no JetStream answer, only the permissions
// violation the server sends the connection, so that violation ends the attempt's context, with
// itself as the cause, and the request ends with its refusal rather than waiting for an answer.
type attempt struct {
	conn   *nats.Conn
	work   context.Context
	cancel context.CancelCauseFunc
}

func admitted(ctx context.Context, c waitClock, servers, seedFile string, reader natscred.TokenReader, wait time.Duration, end time.Time, stderr io.Writer) (*attempt, error) {
	work, cancel := context.WithCancelCause(ctx)
	handler := nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
		if errors.Is(err, nats.ErrPermissionViolation) {
			cancel(err)
		}
	})
	conn, err := awaitAdmission(work, c, servers, seedFile, reader, wait, end, stderr, handler)
	if err != nil {
		cancel(nil)
		return nil, err
	}
	return &attempt{conn: conn, work: work, cancel: cancel}, nil
}

func (a *attempt) close() {
	a.conn.Close()
	a.cancel(nil)
}

// violationSubject reads the subject nats-server's permissions violation quotes: Permissions
// Violation for Publish to "<subject>", or for Subscription to "<subject>".
var violationSubject = regexp.MustCompile(`Permissions Violation for [^"]*"([^"]+)"`)

// refused is the subject of the permissions violation that ended the attempt, if one did.
func (a *attempt) refused() (string, bool) {
	cause := context.Cause(a.work)
	if !errors.Is(cause, nats.ErrPermissionViolation) {
		return "", false
	}
	if quoted := violationSubject.FindStringSubmatch(cause.Error()); quoted != nil {
		return quoted[1], true
	}
	return cause.Error(), true
}

// grantWait runs reconcile.Apply on the topology identity's connection for applyWhileMomentary,
// and waits for a grant that connection lacks. The auth service answers a connection with the
// identity's grant at that moment, and the connection keeps it, so a request or a subscription the
// grant refuses, as it refuses a new row's calls until the broker grants them, ends the attempt and
// not the command: the run logs the refused subject with the time, closes the connection, waits
// admissionInterval on clock, connects again and applies again from the first row, until
// end, the one bound --admit-wait sets from the command's start for the admission waits too.
// Applying again is safe for the reasons applyWhileMomentary gives. A run that ends otherwise keeps
// its connection, so the run after a momentary answer applies on it.
type grantWait struct {
	admit       func(context.Context) (*attempt, error)
	clock       waitClock
	bound       time.Duration
	end         time.Time
	stderr      io.Writer
	names       reconcile.ConsumerNames
	held        *attempt
	lastSubject string
	lastRefusal error
}

// apply is one run: the changes each of its attempts made, in order, and the error of its last. At
// the bound that error leads with the last refused subject, also where admission refusals ended
// the bound after a grant refusal; with no bound it is the first refusal's. A ctx that ends during
// a wait adds its error to the refusal's.
func (g *grantWait) apply(ctx context.Context) ([]reconcile.Change, error) {
	var made []reconcile.Change
	for {
		if g.held == nil {
			held, err := g.admit(ctx)
			if err != nil {
				err = fmt.Errorf("connect: %w", err)
				var ended *admissionWaitEnded
				if false && g.lastRefusal != nil && errors.As(err, &ended) {
					err = errors.Join(err, g.ended())
				}
				return made, err
			}
			g.held = held
		}
		changes, err := reconcile.Apply(g.held.work, g.held.conn, topology.Declared(), g.names)
		made = append(made, changes...)
		subject, refused := g.held.refused()
		if err == nil || !refused {
			return made, err
		}
		stderrf(g.stderr, "%s refused: %s\n", g.clock.Now().Format(time.RFC3339Nano), subject)
		g.lastSubject = subject
		g.lastRefusal = requestError(g.held.work, err)
		g.close()
		if g.bound == 0 {
			return made, g.lastRefusal
		}
		expired, slept := pauseBeforeRetry(ctx, g.clock, g.end)
		if slept != nil {
			return made, errors.Join(g.lastRefusal, slept)
		}
		if expired {
			return made, g.ended()
		}
	}
}

func (g *grantWait) ended() error {
	return errors.Join(fmt.Errorf("grant wait of %s ended; last refused subject: %s", g.bound, g.lastSubject), g.lastRefusal)
}

func (g *grantWait) close() {
	if g.held != nil {
		g.held.close()
		g.held = nil
	}
}

func connect(servers, seedFile string, reader natscred.TokenReader, handler nats.Option) (*nats.Conn, error) {
	options := []nats.Option{nats.Name("envoy-infra-topology"), nats.CustomInboxPrefix(natsgrant.TopologyInbox),
		nats.Timeout(10 * time.Second), nats.MaxReconnects(0), handler}
	if seedFile != "" {
		credential, err := nats.NkeyOptionFromSeed(seedFile)
		if err != nil {
			if errors.As(err, new(*fs.PathError)) {
				err = redact.File(err)
			}
			return nil, fmt.Errorf("--seed-file names a seed file that could not be read: %w", err)
		}
		options = append(options, credential)
	} else {
		token, err := reader.Read()
		if err != nil {
			return nil, err
		}
		options = append(options, nats.UserInfo(natscred.ServiceUser, token))
	}
	return nats.Connect(servers, options...)
}

type admissionWaitEnded struct {
	bound   time.Duration
	refusal error
}

func (e *admissionWaitEnded) Error() string {
	return fmt.Sprintf("admission wait of %s ended; last refusal: %v", e.bound, e.refusal)
}

func (e *admissionWaitEnded) Unwrap() error { return e.refusal }

func awaitAdmission(ctx context.Context, c waitClock, servers, seedFile string, reader natscred.TokenReader, wait time.Duration, end time.Time, stderr io.Writer, handler nats.Option) (*nats.Conn, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		conn, err := connect(servers, seedFile, reader, handler)
		if err == nil {
			return conn, nil
		}
		if !authorizationRefusal(err) {
			return nil, err
		}
		stderrf(stderr, "%s refused: %v\n", c.Now().Format(time.RFC3339Nano), err)
		if wait == 0 {
			return nil, err
		}
		expired, slept := pauseBeforeRetry(ctx, c, end)
		if slept != nil {
			return nil, slept
		}
		if expired {
			return nil, &admissionWaitEnded{bound: wait, refusal: err}
		}
	}
}

func pauseBeforeRetry(ctx context.Context, c waitClock, end time.Time) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	remaining := end.Sub(c.Now())
	if remaining <= 0 {
		return true, nil
	}
	if err := c.Sleep(ctx, min(admissionInterval, remaining)); err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return !c.Now().Before(end), nil
}

const momentaryPause = time.Second

type waitClock interface {
	Now() time.Time
	Sleep(ctx context.Context, d time.Duration) error
}

func applyWhileMomentary(ctx context.Context, c waitClock, stderr io.Writer, bound time.Duration, apply func(context.Context) ([]reconcile.Change, error)) ([]reconcile.Change, error) {
	var changes, tentative []reconcile.Change
	finish := func(err error) ([]reconcile.Change, error) {
		if err == nil {
			return changes, nil
		}
		return slices.DeleteFunc(changes, func(change reconcile.Change) bool { return slices.Contains(tentative, change) }), err
	}
	var end time.Time
	var momentary error
	for {
		made, err := apply(ctx)
		for _, change := range made {
			tentative = slices.DeleteFunc(tentative, func(held reconcile.Change) bool { return held == change })
			if !slices.Contains(changes, change) {
				changes = append(changes, change)
			}
		}
		var unanswered *reconcile.UnansweredWrite
		if errors.As(err, &unanswered) {
			for _, change := range unanswered.Changes {
				if !slices.Contains(changes, change) {
					changes = append(changes, change)
					tentative = append(tentative, change)
				}
			}
		}
		if !reconcile.IsMomentary(err) {
			if err != nil && momentary != nil && ctx.Err() != nil {
				return finish(errors.Join(momentary, err))
			}
			return finish(err)
		}
		momentary = err
		now := c.Now()
		if bound > 0 && end.IsZero() {
			end = now.Add(bound)
		}
		pause, until := momentaryPause, "a run is taken or the command is stopped"
		if !end.IsZero() {
			if !now.Before(end) {
				return finish(err)
			}
			pause, until = min(pause, end.Sub(now)), end.Format(time.RFC3339Nano)
		}
		stderrf(stderr, "%s %v; applying again until %s\n", now.Format(time.RFC3339Nano), err, until)
		ended := c.Sleep(ctx, pause)
		if ended == nil {
			ended = ctx.Err()
		}
		if ended != nil {
			return finish(errors.Join(err, ended))
		}
	}
}

func authorizationRefusal(err error) bool {
	return errors.Is(err, nats.ErrAuthorization) || errors.Is(err, nats.ErrAuthExpired) ||
		errors.Is(err, nats.ErrAuthRevoked) || errors.Is(err, nats.ErrAccountAuthExpired)
}

func requestError(ctx context.Context, err error) error {
	if errors.Is(err, context.Canceled) && !errors.Is(context.Cause(ctx), context.Canceled) {
		return errors.Join(err, context.Cause(ctx))
	}
	return err
}

func printErrors(w io.Writer, program string, err error) {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, child := range joined.Unwrap() {
			printErrors(w, program, child)
		}
		return
	}
	stderrf(w, "%s: %v\n", program, err)
}

func printOutputError(stderr io.Writer, program, what string, err error) {
	if err != nil {
		stderrf(stderr, "%s: could not print %s: %v\n", program, what, err)
	}
}

func stderrf(stderr io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(stderr, format, args...)
}
