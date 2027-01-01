package render

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/infra/aws/rendering"
	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/flagerr"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

const usageText = `usage: envoy-infra render {nats-start-script|webhook-listener-env|metric-filters} [flags]

  nats-start-script     the authorized NATS startup script with no trailing newline; give
                        --member-config to render the script for an AWS ECS member
  webhook-listener-env  aws:WebhookListener's non-secret container environment, one KEY=value line
                        per variable in the container's order; the secrets ECS injects are not printed
  metric-filters        a component's log metric filters (aws:NatsService's, aws:WebhookListener's or
                        aws:Dispatch's) as a JSON array: each one's logicalName, pattern, metricName
                        and metricNamespace

Each flag's help names the component input it sets, and a value the component refuses is refused
here, naming the flag. "envoy-infra render <subcommand> --help" lists a subcommand's flags. Exit
codes: 0 printed; 1 stdout refused the rendering, as "<command>: could not print the rendering:
<reason>"; 2 refused, as "refused: --<flag>: <reason>", or a usage error.

`

type stringList []string

func (l *stringList) String() string { return strings.Join(*l, " ") }

func (l *stringList) Set(value string) error {
	*l = append(*l, value)
	return nil
}

type subcommand struct {
	fs         *flag.FlagSet
	stderr     io.Writer
	flags      map[string]string
	printUsage func()
}

func newSubcommand(name, synopsis string, stderr io.Writer, flags map[string]string) *subcommand {
	fs := flag.NewFlagSet("envoy-infra render "+name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	s := &subcommand{fs: fs, stderr: stderr, flags: flags}
	s.printUsage = func() {
		stderrf(stderr, "usage: envoy-infra render %s %s\n\n", name, synopsis)
		fs.SetOutput(stderr)
		fs.PrintDefaults()
		fs.SetOutput(io.Discard)
	}
	return s
}

func (s *subcommand) usage(problem string) int {
	stderrf(s.stderr, "%s: %s\n", s.fs.Name(), problem)
	s.printUsage()
	return 2
}

func (s *subcommand) parse(args []string, required ...string) (map[string]bool, int, bool) {
	if err := s.fs.Parse(args); err != nil {
		switch {
		case errors.Is(err, flag.ErrHelp):
			s.printUsage()
			return nil, 0, true
		case strings.HasPrefix(err.Error(), "flag needs an argument: -"):
			return nil, s.usage(err.Error()), true
		}
		if name := flagerr.Malformed(s.fs, err); name != "" {
			return nil, s.usage("--" + name + ": a malformed value (not echoed: a seed may have been pasted there)"), true
		}
		return nil, s.usage("a flag this command does not take, or a malformed one (not echoed: a seed may have been pasted there)"), true
	}
	given := map[string]bool{}
	var seeded []string
	s.fs.Visit(func(f *flag.Flag) {
		given[f.Name] = true
		if bus.HoldsSeed(f.Value.String()) {
			seeded = append(seeded, "--"+f.Name)
		}
	})
	if len(seeded) > 0 {
		stderrf(s.stderr, "refused: %s: an nkey seed, which is never an argument (not echoed)\n", strings.Join(seeded, ", "))
		return nil, 2, true
	}
	if s.fs.NArg() > 0 {
		return nil, s.usage("unexpected arguments after the flags"), true
	}
	for _, name := range required {
		if !given[name] {
			return nil, s.usage("--" + name + " is required"), true
		}
	}
	return given, 0, false
}

func (s *subcommand) refused(name string, err error) int {
	stderrf(s.stderr, "refused: --%s: %v\n", name, err)
	return 2
}

func (s *subcommand) print(stdout io.Writer, text string) int {
	_, err := io.WriteString(stdout, text)
	return s.printResult(err)
}

func (s *subcommand) printResult(err error) int {
	if err != nil {
		stderrf(s.stderr, "%s: could not print the rendering: %v\n", s.fs.Name(), err)
		return 1
	}
	return 0
}

func stderrf(stderr io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(stderr, format, args...)
}

func (s *subcommand) refusedInput(err error) int {
	var refused *core.InputError
	if !errors.As(err, &refused) {
		panic(fmt.Sprintf("%s: a refusal that names no input: %v", s.fs.Name(), err))
	}
	name, ok := s.flags[refused.Input]
	if !ok {
		panic(fmt.Sprintf("%s: no flag sets the refused input %s: %v", s.fs.Name(), refused.Input, err))
	}
	return s.refused(name, err)
}

func Command(args []string, stdout, stderr io.Writer) int {
	usage := func(problem string) int {
		stderrf(stderr, "envoy-infra render: %s\n", problem)
		stderrf(stderr, "%s", usageText)
		return 2
	}
	if len(args) == 0 {
		return usage("a subcommand is required")
	}
	switch args[0] {
	case "-h", "-help", "--help":
		stderrf(stderr, "%s", usageText)
		return 0
	case "nats-start-script":
		return natsStartScript(args[1:], stdout, stderr)
	case "webhook-listener-env":
		return webhookListenerEnv(args[1:], stdout, stderr)
	case "metric-filters":
		return metricFilters(args[1:], stdout, stderr)
	default:
		return usage("the subcommand is nats-start-script, webhook-listener-env or metric-filters")
	}
}

func natsStartScript(args []string, stdout, stderr io.Writer) int {
	s := newSubcommand("nats-start-script",
		"--authorization-file <json> [--config-header <line>]... [--server-arg <arg>]... --config-path <path> [--member-config <json>]", stderr,
		map[string]string{
			"authorization":         "authorization-file",
			"configHeader":          "config-header",
			"serverArgs":            "server-arg",
			"configPath":            "config-path",
			"primaryServerName":     "member-config",
			"maxFileStoreGb":        "member-config",
			"syncAlways":            "member-config",
			"cloudMapNamespaceName": "member-config",
			"cluster":               "member-config",
		})
	var authorizationFile, configPath, memberFile string
	var header, serverArgs stringList
	s.fs.StringVar(&authorizationFile, "authorization-file", "",
		"authorization: a JSON file holding the component's authorization input, keyed as the schema's aws:Authorization type")
	s.fs.Var(&header, "config-header", "configHeader: one header line of the rendered configuration; give it once per line, in order")
	s.fs.Var(&serverArgs, "server-arg", "serverArgs: one argument nats-server runs with; give it once per argument, in order")
	s.fs.StringVar(&configPath, "config-path", "", "configPath: where the script writes the configuration")
	s.fs.StringVar(&memberFile, "member-config", "",
		"JSON file with name, primary, and optional maxFileStoreGb, cluster, routes, websocketHost and syncAlways. A cluster member requires maxFileStoreGb.")
	flags, code, stop := s.parse(args, "authorization-file", "config-path")
	if stop {
		return code
	}

	var settings *rendering.NatsAuthorization
	if err := readRenderInput(authorizationFile, &settings); err != nil {
		return s.refused("authorization-file", err)
	}
	authorization, err := settings.Core()
	if err != nil {
		return s.refusedInput(err)
	}
	launch, err := rendering.NatsLaunch(authorization, header, serverArgs, configPath)
	if err != nil {
		return s.refusedInput(err)
	}
	if flags["member-config"] {
		var member *rendering.NatsMemberConfig
		if err := readRenderInput(memberFile, &member); err != nil {
			return s.refused("member-config", err)
		}
		if member == nil {
			return s.refused("member-config", errors.New("an AWS member configuration is required"))
		}
		launch, err = launch.Member(*member)
		if err != nil {
			return s.refusedInput(err)
		}
	}
	return s.print(stdout, launch.Script)
}

func readRenderInput(path string, value any) error {
	text, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := fileSeed(text); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(text))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("holds something after its JSON value")
	}
	return spelledAsSchema(text, value)
}

func webhookListenerEnv(args []string, stdout, stderr io.Writer) int {
	s := newSubcommand("webhook-listener-env",
		"--machine-id <id> --nats-url <url>... --listen-host <h> --nats-replicas <n> [--webhook <name>]... [options]", stderr,
		map[string]string{
			"machineId":               "machine-id",
			"natsUrls":                "nats-url",
			"webhooks":                "webhook",
			"reviewerAppId":           "reviewer-app-id",
			"verdictAppId":            "verdict-app-id",
			"mentionTrigger":          "mention-trigger",
			"listenHost":              "listen-host",
			"natsReplicas":            "nats-replicas",
			"senderMessagesPerMinute": "sender-messages-per-minute",
			"senderMessageBurst":      "sender-message-burst",
			"mergeWindowAppId":        "merge-window-app-id",
			"mergeBotAppId":           "merge-bot-app-id",
			"webhookBodyBudget":       "webhook-body-budget",
			"githubRepositoryRenames": "github-repository-renames",
			"ciLane":                  "ci-lane",
			"ciVerify":                "ci-verify",
			"githubCICopies":          "github-ci-copies",
			"githubBodies":            "github-bodies",
			"githubRepositoryCache":   "github-repository-cache",
			"githubMergeStateForm":    "github-merge-state-form",
		})
	var machineID, reviewerAppID, verdictAppID, mentionTrigger, listenHost string
	var natsURLs, webhooks stringList
	var natsReplicas, senderMessagesPerMinute, senderMessageBurst int
	s.fs.StringVar(&machineID, "machine-id", "", "machineId: the listener's name, ENVOY_MACHINE_ID")
	s.fs.Var(&natsURLs, "nats-url", "natsUrls: one NATS server's URL; give it once per URL, in order")
	s.fs.Var(&webhooks, "webhook", "webhooks: github, slack, or one flag for each; leave unset for no webhooks")
	s.fs.StringVar(&reviewerAppID, "reviewer-app-id", "", "reviewerAppId: legacy ENVOY_REVIEWER_APP_ID, used when --verdict-app-id is absent")
	s.fs.StringVar(&verdictAppID, "verdict-app-id", "", "verdictAppId: ENVOY_VERDICT_APP_ID, required for GitHub unless --reviewer-app-id is set")
	s.fs.StringVar(&mentionTrigger, "mention-trigger", "", "mentionTrigger: ENVOY_GITHUB_MENTION_TRIGGER, defaults to @legion for GitHub")
	s.fs.StringVar(&listenHost, "listen-host", "", "listenHost: ENVOY_LISTEN_HOST")
	s.fs.IntVar(&natsReplicas, "nats-replicas", 0, fmt.Sprintf("natsReplicas: ENVOY_NATS_REPLICAS, the deployment's replica count, 1 to %d", bus.MaxReplicas))
	s.fs.IntVar(&senderMessagesPerMinute, "sender-messages-per-minute", 0, fmt.Sprintf(
		"senderMessagesPerMinute: %s, the messages each agent session may send a minute, 1 to %d; leave it out for no limit",
		bus.SenderMessagesPerMinuteEnvVar, bus.MaxSenderMessagesPerMinute))
	s.fs.IntVar(&senderMessageBurst, "sender-message-burst", 0, fmt.Sprintf(
		"senderMessageBurst: %s, the messages each agent session may send at once, at least 1 and only with --sender-messages-per-minute; leave it out for a burst of the rate",
		bus.SenderMessageBurstEnvVar))
	var webhookSettings core.ListenerWebhooks
	mergeWindowAppID := s.fs.String("merge-window-app-id", "", "GitHub App ID that supplies merge-window checks")
	mergeBotAppID := s.fs.String("merge-bot-app-id", "", "GitHub App ID that supplies merge-bot checks")
	bodyBudget := s.fs.Int("webhook-body-budget", 0, "Positive number of bytes available across webhook request bodies")
	s.fs.StringVar(&webhookSettings.GitHubRepositoryRenames, "github-repository-renames", "", "Comma-separated former=canonical GitHub repository name pairs")
	s.fs.BoolVar(&webhookSettings.CILane, "ci-lane", false, "Store GitHub workflow events on the CI lane")
	s.fs.BoolVar(&webhookSettings.CIVerify, "ci-verify", false, "Verify GitHub CI settlements through Dispatch")
	s.fs.BoolVar(&webhookSettings.GitHubCICopies, "github-ci-copies", false, "Publish whole GitHub CI deliveries as copies")
	s.fs.BoolVar(&webhookSettings.GitHubBodies, "github-bodies", false, "Include GitHub body projections")
	s.fs.BoolVar(&webhookSettings.GitHubRepositoryCache, "github-repository-cache", false, "Publish GitHub repository cache updates")
	s.fs.BoolVar(&webhookSettings.GitHubMergeStateForm, "github-merge-state-form", false, "Publish merge-state copies on their own subjects")
	given, code, stop := s.parse(args, "machine-id", "listen-host", "nats-replicas")
	if stop {
		return code
	}

	if given["merge-window-app-id"] {
		webhookSettings.MergeWindowAppID = mergeWindowAppID
	}
	if given["merge-bot-app-id"] {
		webhookSettings.MergeBotAppID = mergeBotAppID
	}
	if given["webhook-body-budget"] {
		webhookSettings.BodyBudget = bodyBudget
	}

	env := rendering.ListenerEnv{
		MachineID:       machineID,
		NatsUrls:        natsURLs,
		ListenHost:      listenHost,
		NatsReplicas:    natsReplicas,
		Webhooks:        webhooks,
		WebhookSettings: webhookSettings,
	}
	if given["reviewer-app-id"] {
		env.ReviewerAppId = &reviewerAppID
	}
	if given["verdict-app-id"] {
		env.VerdictAppId = &verdictAppID
	}
	if given["mention-trigger"] {
		env.MentionTrigger = &mentionTrigger
	}
	if given["sender-messages-per-minute"] {
		env.SenderMessagesPerMinute = &senderMessagesPerMinute
	}
	if given["sender-message-burst"] {
		env.SenderMessageBurst = &senderMessageBurst
	}
	if err := env.Check(); err != nil {
		return s.refusedInput(err)
	}
	variables, err := env.Variables()
	if err != nil {
		return s.refusedInput(err)
	}
	for _, variable := range variables {
		if _, err := fmt.Fprintln(stdout, variable); err != nil {
			return s.printResult(err)
		}
	}
	return 0
}

func metricFilters(args []string, stdout, stderr io.Writer) int {
	s := newSubcommand("metric-filters",
		"--component nats-service|webhook-listener|dispatch --metric-namespace <ns> --logical-name-prefix <p> [--broker] --json", stderr, nil)
	var component, namespace, prefix string
	var asJSON, broker bool
	s.fs.StringVar(&component, "component", "", "nats-service (aws:NatsService), webhook-listener (aws:WebhookListener) or dispatch (aws:Dispatch)")
	s.fs.StringVar(&namespace, "metric-namespace", "", "metricNamespace: the namespace the filters' metrics are in")
	s.fs.StringVar(&prefix, "logical-name-prefix", "",
		"what the filters' logical names start with: a NatsService's metricFilterLogicalNamePrefix, a WebhookListener's or a Dispatch's own name")
	s.fs.BoolVar(&broker, "broker", false, "broker: set for a Dispatch whose broker input is set, which adds its broker-caller filter")
	s.fs.BoolVar(&asJSON, "json", false, "print JSON, the one output format")
	given, code, stop := s.parse(args, "component", "metric-namespace", "logical-name-prefix", "json")
	if stop {
		return code
	}
	if !asJSON {
		return s.usage("--json is required: JSON is the one output format")
	}

	var filters []rendering.MetricFilter
	switch component {
	case "nats-service":
		filters = rendering.NatsMetricFilters(prefix, namespace)
	case "webhook-listener":
		filters = rendering.ListenerMetricFilters(prefix, namespace)
	case "dispatch":
		filters = rendering.DispatchMetricFilters(prefix, namespace, broker)
	default:
		return s.usage("--component is nats-service, webhook-listener or dispatch")
	}
	if given["broker"] && component != "dispatch" {
		return s.usage("--broker is a dispatch flag: a " + component + " has no broker input")
	}
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(filters); err != nil {
		panic(fmt.Sprintf("%s: encoding the filters: %v", s.fs.Name(), err))
	}
	return s.print(stdout, out.String())
}

func spelledAsSchema(text []byte, decoded any) error {
	canonical, err := json.Marshal(decoded)
	if err != nil {
		return err
	}
	var given, want any
	if err := json.Unmarshal(text, &given); err != nil {
		return err
	}
	if err := json.Unmarshal(canonical, &want); err != nil {
		return err
	}
	return sameKeys("", given, want)
}

func sameKeys(path string, given, want any) error {
	switch g := given.(type) {
	case map[string]any:
		w, ok := want.(map[string]any)
		if !ok {
			return fmt.Errorf("%s: object does not match the schema", path)
		}
		keys := slices.Sorted(maps.Keys(g))
		for _, key := range keys {
			if _, ok := w[key]; !ok {
				at := ""
				if path != "" {
					at = path + ": "
				}
				for spelled := range w {
					if strings.EqualFold(spelled, key) {
						return fmt.Errorf("%skey %q is spelled %q in the schema", at, key, spelled)
					}
				}
				return fmt.Errorf("%skey %q is not in the schema", at, key)
			}
		}
		for _, key := range keys {
			next := key
			if path != "" {
				next = path + "." + key
			}
			if err := sameKeys(next, g[key], w[key]); err != nil {
				return err
			}
		}
	case []any:
		w, ok := want.([]any)
		if !ok || len(g) != len(w) {
			return fmt.Errorf("%s: array does not match the schema", path)
		}
		for i := range g {
			if err := sameKeys(fmt.Sprintf("%s[%d]", path, i), g[i], w[i]); err != nil {
				return err
			}
		}
	}
	return nil
}

func fileSeed(text []byte) error {
	var value any
	if json.Unmarshal(text, &value) == nil {
		if path, key, ok := seedAt("", value); ok {
			prefix := ""
			if path != "" {
				prefix = path + ": "
			}
			if key {
				return errors.New(prefix + "a key holding an nkey seed (not echoed)")
			}
			return errors.New(prefix + "an nkey seed, which the file never holds (not echoed)")
		}
	}
	if bus.HoldsSeed(string(text)) {
		return errors.New("an nkey seed, which the file never holds (not echoed)")
	}
	return nil
}

func seedAt(path string, value any) (string, bool, bool) {
	switch v := value.(type) {
	case string:
		return path, false, bus.HoldsSeed(v)
	case []any:
		for i, element := range v {
			if at, key, ok := seedAt(fmt.Sprintf("%s[%d]", path, i), element); ok {
				return at, key, true
			}
		}
	case map[string]any:
		for _, name := range slices.Sorted(maps.Keys(v)) {
			if bus.HoldsSeed(name) {
				return path, true, true
			}
			next := name
			if path != "" {
				next = path + "." + name
			}
			if at, key, ok := seedAt(next, v[name]); ok {
				return at, key, true
			}
		}
	}
	return "", false, false
}
