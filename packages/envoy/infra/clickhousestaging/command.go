package clickhousestaging

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

const usageText = `usage: envoy-infra clickhouse-staging create --servers <urls> --token-file <path> --start <RFC3339> [--admit-wait <duration>] [--replace]
  create makes the staging event store's durables of production's streams:
    clickhouse-notifications-staging on ENVOY_NOTIFICATIONS and clickhouse-ci-staging on
    ENVOY_CI_EVENTS. Each takes the settings of production's ClickHouse durable of its stream,
    but delivers from --start. A durable that exists with these settings is left as it is. A
    durable that differs is left as it is, and each setting that differs is printed on its own
    line, named by its JSON key; with --replace, it is deleted and made again instead.
  It prints one line for each durable: its name, its stream, the start and what it did.
  It reads, makes and deletes no other consumer, production's clickhouse-notifications and
    clickhouse-ci among them.
  --servers is the hub's NATS URLs, comma-separated.
  --token-file holds the token of the clickhouse-staging-consumers service for the auth service.
    The command connects as the CONNECT user service with the inbox prefix
    _INBOX_envoy._clickhouse_staging_consumers.
  --start is the time of the first message each durable delivers, in RFC 3339
    (2026-12-20T00:00:00Z).
  --admit-wait defaults to 0. Authorization refusals are logged with the time and retried every
    10 seconds until this duration passes. Any other connection error ends the command at once.
  --replace deletes a durable that differs and makes it again from --start. The new durable
    delivers again every message from --start that the old one had delivered.
  --help prints this help.
  Exit codes: 0 every durable made, replaced or equal; 1 a durable that differs, a refusal or a
    failed request; 2 usage.
`

const admissionInterval = 10 * time.Second

const requestTimeout = 10 * time.Second

func Command(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	word := ""
	if len(args) > 0 {
		word = args[0]
	}
	switch word {
	case "-h", "-help", "--help":
		stderrf(stderr, "%s", usageText)
		return 0
	case "create":
	default:
		stderrf(stderr, "envoy-infra clickhouse-staging: the subcommand is create\n")
		stderrf(stderr, "%s", usageText)
		return 2
	}
	const program = "envoy-infra clickhouse-staging create"
	flags := flag.NewFlagSet(program, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	servers := flags.String("servers", "", "the hub's NATS URLs, comma-separated")
	tokenFile := flags.String("token-file", "", "the clickhouse-staging-consumers service's token file")
	startText := flags.String("start", "", "the time of the first message each durable delivers")
	admitWait := flags.Duration("admit-wait", 0, "the bound on waiting for authorization")
	replace := flags.Bool("replace", false, "delete a durable that differs and make it again")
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
	if *servers == "" {
		return usage("--servers is required")
	}
	if *tokenFile == "" {
		return usage("--token-file is required")
	}
	if *startText == "" {
		return usage("--start is required")
	}
	start, err := time.Parse(time.RFC3339, *startText)
	if err != nil {
		return usage("--start must be a time in RFC 3339, such as 2026-12-20T00:00:00Z")
	}
	if *admitWait < 0 {
		return usage("--admit-wait must be 0 or greater")
	}

	work, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	handler := nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
		if errors.Is(err, nats.ErrPermissionViolation) {
			cancel(err)
		}
	})
	conn, err := awaitAdmission(work, clock.Real(), *servers, natscred.ServiceFile(*tokenFile, "--token-file"), *admitWait, stderr, handler)
	if err != nil {
		stderrf(stderr, "%s: connect: %v\n", program, err)
		return 1
	}
	defer conn.Close()
	code := 0
	for _, durable := range bus.ClickHouseStagingDurables(start) {
		outcome, differences, err := ensure(work, conn, durable, *replace)
		for _, difference := range differences {
			if !printLine(stdout, stderr, program, durable.Config.Durable+" on "+durable.Stream+": "+difference) {
				return 1
			}
		}
		if err != nil {
			stderrf(stderr, "%s: %s on %s: %v\n", program, durable.Config.Durable, durable.Stream, requestError(work, err))
			return 1
		}
		if !printLine(stdout, stderr, program, durable.Config.Durable+" on "+durable.Stream+" from "+start.Format(time.RFC3339Nano)+": "+outcome) {
			return 1
		}
		if len(differences) > 0 && !*replace {
			code = 1
		}
	}
	return code
}

const (
	outcomeMade     = "made"
	outcomeEqual    = "equal, left as it is"
	outcomeDiffers  = "differs, left as it is"
	outcomeReplaced = "replaced"
)

func ensure(ctx context.Context, conn *nats.Conn, durable bus.StreamDurable, replace bool) (string, []string, error) {
	deployed, found, err := consumerInfo(ctx, conn, durable)
	if err != nil {
		return "", nil, err
	}
	if !found {
		return outcomeMade, nil, create(ctx, conn, durable)
	}
	differences := Differences(durable.Config, deployed)
	switch {
	case len(differences) == 0:
		return outcomeEqual, nil, nil
	case !replace:
		return outcomeDiffers, differences, nil
	}
	if err := deleteConsumer(ctx, conn, durable); err != nil {
		return "", differences, err
	}
	return outcomeReplaced, differences, create(ctx, conn, durable)
}

type apiError struct {
	Error *nats.APIError `json:"error,omitempty"`
}

func request(ctx context.Context, conn *nats.Conn, subject string, body []byte, answer any) (*nats.APIError, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	msg, err := conn.RequestWithContext(ctx, subject, body)
	if err != nil {
		return nil, err
	}
	var refused apiError
	if err := json.Unmarshal(msg.Data, &refused); err != nil {
		return nil, fmt.Errorf("the answer to %s is not JSON: %w", subject, err)
	}
	if refused.Error != nil {
		return refused.Error, nil
	}
	if answer == nil {
		return nil, nil
	}
	if err := json.Unmarshal(msg.Data, answer); err != nil {
		return nil, fmt.Errorf("the answer to %s cannot be read: %w", subject, err)
	}
	return nil, nil
}

func consumerSubject(verb string, durable bus.StreamDurable) string {
	return "$JS.API.CONSUMER." + verb + "." + durable.Stream + "." + durable.Config.Durable
}

func consumerInfo(ctx context.Context, conn *nats.Conn, durable bus.StreamDurable) (nats.ConsumerConfig, bool, error) {
	var info nats.ConsumerInfo
	refused, err := request(ctx, conn, consumerSubject("INFO", durable), nil, &info)
	switch {
	case err != nil:
		return nats.ConsumerConfig{}, false, err
	case refused != nil && refused.ErrorCode == nats.JSErrCodeConsumerNotFound:
		return nats.ConsumerConfig{}, false, nil
	case refused != nil:
		return nats.ConsumerConfig{}, false, fmt.Errorf("read: %w", refused)
	}
	return info.Config, true, nil
}

type createRequest struct {
	Stream string               `json:"stream_name"`
	Config *nats.ConsumerConfig `json:"config"`
	Action string               `json:"action"`
}

func create(ctx context.Context, conn *nats.Conn, durable bus.StreamDurable) error {
	body, err := json.Marshal(createRequest{Stream: durable.Stream, Config: &durable.Config, Action: "create"})
	if err != nil {
		return err
	}
	refused, err := request(ctx, conn, consumerSubject("CREATE", durable), body, nil)
	if err != nil {
		return err
	}
	if refused != nil {
		return fmt.Errorf("create: %w", refused)
	}
	return nil
}

func deleteConsumer(ctx context.Context, conn *nats.Conn, durable bus.StreamDurable) error {
	refused, err := request(ctx, conn, consumerSubject("DELETE", durable), nil, nil)
	if err != nil {
		return err
	}
	if refused != nil {
		return fmt.Errorf("delete: %w", refused)
	}
	return nil
}

func Differences(declared, deployed nats.ConsumerConfig) []string {
	var found []string
	add := func(key string, declared, deployed any) {
		want, held := show(declared), show(deployed)
		if want != held {
			found = append(found, key+" is "+held+", declared "+want)
		}
	}
	add("filter_subjects", filters(declared), filters(deployed))
	add("deliver_subject", declared.DeliverSubject, deployed.DeliverSubject)
	add("ack_policy", declared.AckPolicy, deployed.AckPolicy)
	add("deliver_policy", declared.DeliverPolicy, deployed.DeliverPolicy)
	add("opt_start_time", startOf(declared), startOf(deployed))
	add("replay_policy", declared.ReplayPolicy, deployed.ReplayPolicy)
	add("max_deliver", declared.MaxDeliver, deployed.MaxDeliver)
	add("max_ack_pending", declared.MaxAckPending, deployed.MaxAckPending)
	add("ack_wait", declared.AckWait.String(), deployed.AckWait.String())
	return found
}

func filters(config nats.ConsumerConfig) []string {
	all := slices.Clone(config.FilterSubjects)
	if config.FilterSubject != "" {
		all = append(all, config.FilterSubject)
	}
	slices.Sort(all)
	return all
}

func startOf(config nats.ConsumerConfig) string {
	if config.OptStartTime == nil {
		return "none"
	}
	return config.OptStartTime.UTC().Format(time.RFC3339Nano)
}

func show(value any) string {
	text, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprint(value)
	}
	return string(text)
}

func connect(servers string, reader natscred.TokenReader, handler nats.Option) (*nats.Conn, error) {
	token, err := reader.Read()
	if err != nil {
		return nil, err
	}
	return nats.Connect(servers, nats.Name("envoy-infra-clickhouse-staging"), nats.CustomInboxPrefix(natsgrant.ClickHouseStagingConsumersInbox),
		nats.Timeout(10*time.Second), nats.MaxReconnects(0), handler, nats.UserInfo(natscred.ServiceUser, token))
}

func awaitAdmission(ctx context.Context, c clock.Clock, servers string, reader natscred.TokenReader, wait time.Duration, stderr io.Writer, handler nats.Option) (*nats.Conn, error) {
	end := c.Now().Add(wait)
	ended := func(err error) error {
		return fmt.Errorf("admission wait of %s ended; last refusal: %w", wait, err)
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		conn, err := connect(servers, reader, handler)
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
		remaining := end.Sub(c.Now())
		if remaining <= 0 {
			return nil, ended(err)
		}
		if err := c.Sleep(ctx, min(admissionInterval, remaining)); err != nil {
			return nil, err
		}
		if !c.Now().Before(end) {
			return nil, ended(err)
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

func printLine(stdout, stderr io.Writer, program, line string) bool {
	if _, err := fmt.Fprintln(stdout, line); err != nil {
		stderrf(stderr, "%s: could not print %q: %v\n", program, line, err)
		return false
	}
	return true
}

func stderrf(stderr io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(stderr, format, args...)
}
