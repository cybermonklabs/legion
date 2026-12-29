package fanoutcmd

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

const marksConnectUsage = `  --servers is the hub's NATS URLs, comma-separated.
  --token-file holds an operator's token for the auth service, and --seed-file the nkey seed of a
    static user. Exactly one is required.
  --inbox-prefix is the prefix of the command's reply inboxes, where the user may take no other. With
    --token-file it is an operator's, ` + natsgrant.OperatorInbox + `, unless it is given.
  Exit codes: 0 the store holds what the command is for; 1 a refusal or a failure; 2 usage.
`

const marksEndUsage = `usage: envoy-infra fanout marks end --servers <urls> (--token-file <path> | --seed-file <path>) [--inbox-prefix <prefix>] [--look-again-after <duration>] <owner> <session>...
  ends the suspend of each session named, whose owner does not end it: the session loses the roles
    that its mark kept, and its owner starts its agent if it still runs. For each it prints the mark
    that it read, writes the end on the condition that the key is still the same, reads it back and
    prints what the store holds. A session without a mark gets an end too, since the servers can have
    lost the mark. Where the store does not take the end, it says so and what the store holds: run it
    again. It goes on after one that fails, and exits 1 then.
  Ten seconds after the last write it looks at each key once more. The servers can lose an end without a
    word, and a mark that was on its way can land in its place. Where a mark stands then, it says that
    the session is suspended again and exits 1: run it again.
  --look-again-after is how long after the last write that is.
` + marksConnectUsage

const marksCompleteUsage = `usage: envoy-infra fanout marks complete --owner-is-gone --servers <urls> (--token-file <path> | --seed-file <path>) [--inbox-prefix <prefix>] <owner>
  says in complete.<owner> that this owner never comes back. Only use it then: from then on a session
    of the owner without a mark is one that is not suspended, also where the servers have lost its
    mark. It can lose its roles, and nothing tells any more of mail that waits for it. A mark that
    stands goes on counting: the command prints each, for marks end. An owner that comes back all the
    same takes that word away in its first pass, and starts each agent that it has as suspended without
    its mark. Until then none of its agents can be suspended.
  --owner-is-gone is required: an owner that still runs writes the key itself, once its marks are
    right.
` + marksConnectUsage

// lookAgainAfter is how long after its write an operator's end is looked at once more.
const lookAgainAfter = 10 * time.Second

type marksCall struct {
	program        string
	words          []string
	store          *markstore.Store
	lookAgainAfter time.Duration
	stdout         io.Writer
	stderr         io.Writer
}

func (c marksCall) fail(err error) int {
	fmt.Fprintf(c.stderr, "%s: %v\n", c.program, err)
	return 1
}

func marksEnd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return marksCommand(ctx, "envoy-infra fanout marks end", marksEndUsage, []string{"owner", "session..."}, args, stdout, stderr, endMarks)
}

func marksComplete(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return marksCommand(ctx, "envoy-infra fanout marks complete", marksCompleteUsage, []string{"owner"}, args, stdout, stderr, writeComplete)
}

func marksCommand(ctx context.Context, program, usageText string, words, args []string, stdout, stderr io.Writer, act func(context.Context, marksCall) int) int {
	flags := flag.NewFlagSet(program, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	servers := flags.String("servers", "", "the hub's NATS URLs, comma-separated")
	tokenFile := flags.String("token-file", "", "the operator's token file")
	seedFile := flags.String("seed-file", "", "the static user's nkey seed file")
	inboxPrefix := flags.String("inbox-prefix", "", "the prefix of the reply inboxes")
	gone, again := false, lookAgainAfter
	isComplete := len(words) == 1
	if isComplete {
		flags.BoolVar(&gone, "owner-is-gone", false, "the owner never comes back")
	} else {
		flags.DurationVar(&again, "look-again-after", again, "how long after the last write each key is looked at once more")
	}
	usage := func(problem string) int {
		fmt.Fprintf(stderr, "%s: %s\n%s", program, problem, usageText)
		return 2
	}
	switch err := flags.Parse(args); {
	case errors.Is(err, flag.ErrHelp):
		fmt.Fprint(stderr, usageText)
		return 0
	case err != nil:
		return usage("a flag it does not take, or a value it cannot parse")
	case *servers == "":
		return usage("--servers is required")
	case (*tokenFile == "") == (*seedFile == ""):
		return usage("exactly one of --token-file and --seed-file is required")
	case isComplete && !gone:
		return usage("--owner-is-gone is required: an owner that runs writes its own complete key")
	case flags.NArg() < len(words), isComplete && flags.NArg() > len(words):
		return usage("after its flags it takes <" + strings.Join(words, "> <") + ">")
	}
	call := marksCall{program: program, words: flags.Args(), lookAgainAfter: again, stdout: stdout, stderr: stderr}
	conn, err := connectMarks(*servers, *tokenFile, *seedFile, *inboxPrefix)
	if err != nil {
		return call.fail(fmt.Errorf("connect: %w", err))
	}
	defer conn.Close()
	if call.store, err = markstore.New(conn, "envoy-infra", nil); err != nil {
		return call.fail(err)
	}
	return act(ctx, call)
}

func connectMarks(servers, tokenFile, seedFile, inboxPrefix string) (*nats.Conn, error) {
	options := []nats.Option{nats.Name("envoy-infra-marks"), nats.Timeout(10 * time.Second), nats.NoReconnect(), nats.ReconnectBufSize(-1)}
	if inboxPrefix == "" && tokenFile != "" {
		inboxPrefix = natsgrant.OperatorInbox
	}
	if inboxPrefix != "" {
		options = append(options, nats.CustomInboxPrefix(inboxPrefix))
	}
	if seedFile != "" {
		credential, err := nats.NkeyOptionFromSeed(seedFile)
		if err != nil {
			return nil, fmt.Errorf("--seed-file names a seed file that could not be read: %w", redact.File(err))
		}
		return natsconn.Connect(servers, append(options, credential)...)
	}
	token, err := natscred.ServiceFile(tokenFile, "--token-file").Read()
	if err != nil {
		return nil, err
	}
	return natsconn.Connect(servers, append(options, nats.UserInfo(natscred.ServiceUser, token))...)
}

func endMarks(ctx context.Context, call marksCall) int {
	code := 0
	var ended []string
	for _, session := range call.words[1:] {
		if failed := endMark(ctx, call, call.words[0], session); failed != 0 {
			code = failed
			continue
		}
		ended = append(ended, session)
	}
	if len(ended) == 0 {
		return code
	}
	select {
	case <-time.After(call.lookAgainAfter):
	case <-ctx.Done():
		return call.fail(fmt.Errorf("%w. Each end that is shown was written, and nobody has looked at it again", ctx.Err()))
	}
	for _, session := range ended {
		code = max(code, looksAgain(ctx, call, call.words[0], session))
	}
	return code
}

// looksAgain looks once more at the key of a session whose end the store has shown.
func looksAgain(ctx context.Context, call marksCall, owner, session string) int {
	reading, err := call.store.Read(ctx, owner, session)
	if err != nil {
		return call.fail(fmt.Errorf("the end of %s was written, and its key could not be read again: %w", session, err))
	}
	switch standing, _ := reading.Judge(marks.Owners{owner: {}}); {
	case standing == marks.Stands:
		return call.fail(fmt.Errorf("%s is suspended again: %s after the end, the store holds %s. Run the command again", session, call.lookAgainAfter, describe(reading)))
	case standing.Counts():
		return call.fail(fmt.Errorf("whether %s is suspended again is not known: %s after the end, the store holds %s", session, call.lookAgainAfter, describe(reading)))
	default:
		return 0
	}
}

func endMark(ctx context.Context, call marksCall, owner, session string) int {
	reading, err := call.store.Read(ctx, owner, session)
	if err != nil {
		return call.fail(fmt.Errorf("%w. Nothing was written: if %s is suspended, it still is", err, session))
	}
	fmt.Fprintf(call.stdout, "read: %s\n", describe(reading))
	if reading.Mark.Data == nil && !reading.Mark.IsUnreadable {
		fmt.Fprintf(call.stderr, "%s: warning: %s has no mark under this owner. An end is written all the same, for a suspend that its owner's record can still hold: check both names\n", call.program, session)
	}
	if _, err := call.store.End(ctx, reading, native.MarkEndOperator, time.Now()); err != nil {
		return refusedEnd(ctx, call, owner, session, err)
	}
	return readBack(ctx, call, owner, session)
}

func refusedEnd(ctx context.Context, call marksCall, owner, session string, refusal error) int {
	reading, err := call.store.Read(ctx, owner, session)
	if err != nil {
		return call.fail(fmt.Errorf("%w. Whether %s is still suspended is not known: %w", refusal, session, err))
	}
	state := describe(reading)
	if standing, _ := reading.Judge(marks.Owners{owner: {}}); standing.Counts() {
		state += ", and " + session + " is still suspended"
	}
	return call.fail(fmt.Errorf("%w. The store has not confirmed this end. It holds %s: run the command again", refusal, state))
}

func writeComplete(ctx context.Context, call marksCall) int {
	owner := call.words[0]
	reading, err := call.store.Read(ctx, owner, "")
	if err != nil {
		return call.fail(err)
	}
	entries, err := call.store.MarksOf(ctx, owner)
	if err != nil {
		return call.fail(err)
	}
	fmt.Fprintf(call.stdout, "read: %s\n", describe(reading))
	for _, entry := range entries {
		if standing, _ := entry.Judge(); standing.Counts() {
			fmt.Fprintf(call.stdout, "goes on counting: %s\n", describe(markstore.Reading{Owner: owner, Session: entry.Session, Mark: entry.Value}))
		}
	}
	if len(entries) == 0 && reading.Complete.Data == nil && !reading.Complete.IsUnreadable {
		fmt.Fprintf(call.stderr, "%s: warning: the store holds no key of %s. After a loss it holds none of any owner, but a wrong name shows the same: it has to be one of ENVOY_MARK_OWNERS\n", call.program, owner)
	}
	if reading.IsOwnerGone() {
		fmt.Fprintln(call.stdout, "nothing to write")
		return 0
	}
	if _, err := call.store.SetOwnerGone(ctx, reading); err != nil {
		return call.fail(err)
	}
	return readBack(ctx, call, owner, "")
}

func readBack(ctx context.Context, call marksCall, owner, session string) int {
	reading, err := call.store.Read(ctx, owner, session)
	if err != nil {
		return call.fail(fmt.Errorf("the write was taken, and could not be read back: %w", err))
	}
	fmt.Fprintf(call.stdout, "the store holds: %s\n", describe(reading))
	standing, _ := reading.Judge(marks.Owners{owner: {}})
	if session == "" && reading.IsOwnerGone() || session != "" && standing == marks.Ended {
		return 0
	}
	problem := "the write was taken, and the key does not read back as it was written: another write followed, or the server cannot read it"
	if session != "" && standing.Counts() {
		problem += ". " + session + " is still suspended: run the command again"
	}
	return call.fail(errors.New(problem))
}

func describe(reading markstore.Reading) string {
	if reading.Session == "" {
		switch {
		case reading.IsOwnerGone():
			return fmt.Sprintf("complete.%s names this store, %s, for an owner that is gone", reading.Owner, reading.Store)
		case reading.IsComplete():
			return fmt.Sprintf("complete.%s names this store, %s", reading.Owner, reading.Store)
		case reading.Complete.IsUnreadable:
			return fmt.Sprintf("complete.%s in this store, %s, which the server cannot read", reading.Owner, reading.Store)
		case reading.Complete.Data == nil:
			return fmt.Sprintf("no complete.%s in this store, %s", reading.Owner, reading.Store)
		default:
			return fmt.Sprintf("complete.%s does not name this store, %s", reading.Owner, reading.Store)
		}
	}
	key := fmt.Sprintf("mark.%s.%s", reading.Owner, reading.Session)
	standing, mark := reading.Judge(marks.Owners{reading.Owner: {}})
	switch {
	case reading.Mark.IsUnreadable:
		return key + ", which the server cannot read"
	case reading.Mark.Data == nil:
		return "no " + key
	case standing == marks.Unknown:
		return key + ", in a form that this release does not know"
	case standing == marks.Ended:
		return fmt.Sprintf("%s, ended at %s: %s", key, mark.At.UTC().Format(time.RFC3339), mark.Reason)
	default:
		return fmt.Sprintf("%s, stands since %s on host %s: %s", key, mark.At.UTC().Format(time.RFC3339), strconv.Quote(mark.Host), strconv.Quote(mark.Title))
	}
}
