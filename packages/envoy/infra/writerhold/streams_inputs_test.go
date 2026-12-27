package writerhold

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/flagerr"
	"github.com/sjawhar/envoy/infra/topologyrecord"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
)

// unopened are the Deps of a run that ends before it reaches the broker or the hub.
func unopened(t *testing.T) Deps {
	return Deps{
		Records: func(context.Context, HubFlags, bool) (*holdrecord.Client, error) {
			t.Error("the run opened the broker's hold routes")
			return nil, errors.New("no broker here")
		},
		Operator: func(context.Context, HubFlags) (*Operator, error) {
			t.Error("the run opened the hub")
			return nil, errors.New("no hub here")
		},
	}
}

func idleDeps() Deps {
	return Deps{
		Records:  func(context.Context, HubFlags, bool) (*holdrecord.Client, error) { return &holdrecord.Client{}, nil },
		Operator: func(context.Context, HubFlags) (*Operator, error) { return &Operator{}, nil },
	}
}

func runStreams(d Deps, args ...string) (code int, stdout, stderr string) {
	var out, diagnostics bytes.Buffer
	code = StreamsCommand(context.Background(), args, &out, &diagnostics, d)
	return code, out.String(), diagnostics.String()
}

// sharedInputs are the inputs each word but the census takes, less those it requires beside them.
const sharedInputs = `auth-deployment optional
auth-floor required
auth-placement-members optional
auth-target repeated
broker-url required
configmap optional
kube-namespace optional
nats repeated
notifications-allow-msg-ttl optional
paused-consumer-floor optional
session-max-age optional
signing-key-secret required
statefulset optional
verify-keys required
ENVOY_AUTH_SERVICES optional
ENVOY_TOPOLOGY_REPORT optional
`

// listed is sharedInputs with lanes, where it is not empty, and age as that input's kind.
func listed(lanes, age string) string {
	list := strings.Replace(sharedInputs, "session-max-age optional", "session-max-age "+age, 1)
	if lanes != "" {
		list = strings.Replace(list, "kube-namespace optional\n", "kube-namespace optional\nlanes "+lanes+"\n", 1)
	}
	return list
}

// wordInputs are each word's list, and the flags that only its command line gives.
var wordInputs = map[string]struct {
	list     string
	argvOnly []string
}{
	"update": {listed("optional", "optional"), []string{"barrier-capture", "daemon-consumer", "daemon-database", "dispatch-database-file",
		"family", "hold", "listener-machine-id", "probe-token-file", "reason", "retention-row", "token-file"}},
	"lower": {listed("", "optional"), []string{"barrier-capture", "daemon-consumer", "daemon-database", "dispatch-database-file",
		"family", "hold", "listener-machine-id", "probe-token-file", "reason", "token-file"}},
	wordLanes: {listed("required", "optional"), []string{"applier-credentials", "apply-by-caller", "commit", "probe-token-file",
		"program-dir", "reason", "stack", "token-file"}},
	wordSessionAge: {listed("optional", "required"), []string{"applier-credentials", "apply-by-caller", "commit", "probe-token-file",
		"program-dir", "reason", "stack", "token-file"}},
}

func listedNames(list string) []string {
	var names []string
	for line := range strings.Lines(list) {
		name, _, _ := strings.Cut(line, " ")
		names = append(names, name)
	}
	return names
}

// Each word prints its inputs with --list-inputs and does nothing else: it exits 0 though --inputs
// names no file and no required flag is given, and reaches neither the broker nor the hub. The list
// is the word's flags, less those that only the command line gives, and the report's name, so a flag
// added to a word fails here until it is one or the other. No list names a count of copies or a byte
// limit, which are the topology table's, and --help prints each flag listed.
//
// Controls: a word that opens the file, or judges its flags, before it prints; a flag that is
// neither listed nor the command line's.
func TestEachStreamsWordListsTheInputsItsFlagsTake(t *testing.T) {
	for word, want := range wordInputs {
		t.Run(word, func(t *testing.T) {
			code, stdout, stderr := runStreams(unopened(t), word, "--inputs", filepath.Join(t.TempDir(), "absent"), "--list-inputs")
			require.Zero(t, code, stderr)
			require.Equal(t, want.list, stdout)
			require.Empty(t, stderr)

			flags := flag.NewFlagSet(word, flag.ContinueOnError)
			o := streamsOptions{word: word}
			o.register(flags)
			var defined []string
			flags.VisitAll(func(f *flag.Flag) { defined = append(defined, f.Name) })
			names := listedNames(want.list)
			require.ElementsMatch(t, append(defined, authServicesInput, topologyrecord.Variable), append(slices.Clone(names), want.argvOnly...))
			for _, retired := range []string{"replicas", "stream-max-bytes"} {
				require.NotContains(t, defined, retired)
			}

			code, _, help := runStreams(unopened(t), word, "--help")
			require.Zero(t, code)
			for _, name := range defined {
				require.Contains(t, help, "\n  -"+name)
			}
		})
	}
}

// given is an inputs file of values, a name's values one line each.
func given(t *testing.T, values map[string][]string) string {
	t.Helper()
	var text strings.Builder
	for _, name := range slices.Sorted(maps.Keys(values)) {
		for _, value := range values[name] {
			text.WriteString(name + "=" + value + "\n")
		}
	}
	file := filepath.Join(t.TempDir(), "held-inputs")
	require.NoError(t, os.WriteFile(file, []byte(text.String()), 0o600))
	return file
}

// heldInputs are values of every input that word lists.
func heldInputs(word string) map[string][]string {
	values := map[string][]string{
		"auth-floor": {floorCommit}, "broker-url": {"https://broker.example"}, "configmap": {"hub-config"}, "kube-namespace": {"hub"},
		"nats": {"nats://127.0.0.1:1", "nats://127.0.0.1:2"}, "notifications-allow-msg-ttl": {"true"}, "paused-consumer-floor": {""},
		"session-max-age": {"3h"}, "signing-key-secret": {"projects/example/secrets/hold"}, "statefulset": {"hub"},
		"verify-keys": {"AAAA"}, topologyrecord.Variable: {"envoy/envoy-topology-report"},
		"auth-deployment": {"example-broker/envoy-broker"}, "auth-placement-members": {"envoy-broker,cipherd"}, authServicesInput: {"envoy-broker"},
		"auth-target": {`{"deployment":"envoy-broker","namespace":"example-broker","context":"hub"}`, `{"deployment":"cipherd","namespace":"example-cipher","context":"cipher"}`},
	}
	if word != "lower" {
		values["lanes"] = []string{"on"}
	}
	return values
}

// Each name a word lists is one its --inputs file gives, and no other is: a flag of the command line
// alone, or a name the word does not have, is refused before the run opens anything, as is a file that
// lacks a required name. The file's values reach the run as the flags' do.
//
// Controls: a word that takes a name it does not list; one that lists a name it refuses.
func TestEachStreamsWordTakesFromItsFileWhatItLists(t *testing.T) {
	t.Setenv(runIDEnv, "")
	for word, want := range wordInputs {
		t.Run(word, func(t *testing.T) {
			argv := func(values map[string][]string) []string {
				args := []string{word, "--inputs", given(t, values), "--token-file", "/dev/null", "--probe-token-file", "/dev/null", "--reason", "r"}
				if owesApply(word) {
					args = append(args, "--apply-by-caller", "--stack", "prod", "--commit", floorCommit)
				}
				return args
			}
			values := heldInputs(word)
			require.ElementsMatch(t, listedNames(want.list), slices.Collect(maps.Keys(values)))
			var hub HubFlags
			d := unopened(t)
			d.Records = func(_ context.Context, h HubFlags, _ bool) (*holdrecord.Client, error) {
				hub = h
				return nil, errors.New("the run has its inputs")
			}
			code, _, stderr := runStreams(d, argv(values)...)
			require.Equal(t, 1, code)
			require.Contains(t, stderr, "the run has its inputs")
			require.Equal(t, HubFlags{
				BrokerURL: "https://broker.example", TokenFile: "/dev/null", VerifyKeys: "AAAA", KeySecret: "projects/example/secrets/hold",
				NATS: flagerr.StringList{"nats://127.0.0.1:1", "nats://127.0.0.1:2"}, ProbeTokenFile: "/dev/null",
				Namespace: "hub", StatefulSet: "hub", ConfigMap: "hub-config",
				AuthDeployment: "example-broker/envoy-broker", AuthPlacementMembers: "envoy-broker,cipherd", AuthServices: "envoy-broker",
				AuthTargets: []string{`{"deployment":"envoy-broker","namespace":"example-broker","context":"hub"}`, `{"deployment":"cipherd","namespace":"example-cipher","context":"cipher"}`},
			}, hub)

			for _, name := range want.argvOnly {
				refused := maps.Clone(values)
				refused[name] = []string{"x"}
				code, _, stderr := runStreams(unopened(t), argv(refused)...)
				require.Equal(t, 2, code, name)
				require.Contains(t, stderr, "--"+name+" is given on the command line alone")
			}
			refused := maps.Clone(values)
			refused["stream-max-bytes"] = []string{"1024"}
			code, _, stderr = runStreams(unopened(t), argv(refused)...)
			require.Equal(t, 2, code)
			require.Contains(t, stderr, "names no input of this command")
			for line := range strings.Lines(want.list) {
				if name, kind, _ := strings.Cut(strings.TrimSpace(line), " "); kind == "required" {
					missing := maps.Clone(values)
					delete(missing, name)
					code, _, stderr := runStreams(unopened(t), argv(missing)...)
					require.Equal(t, 2, code, name)
					require.Contains(t, stderr, "--"+name+" is required")
				}
			}
		})
	}
}

// The report's ConfigMap comes from the file of a run given one, and from the environment of any
// other. A run with a file whose reason is left out names its word and the job's run id as the
// reason; without a run id, or without a file, a reason is still required.
//
// Controls: a run that reads the environment's report beside a file; one that makes a reason up for a
// person's run.
func TestAStreamsRunTakesItsReportAndItsReasonFromTheJob(t *testing.T) {
	parsed := func(args ...string) streamsOptions {
		t.Helper()
		o := streamsOptions{word: "update"}
		flags := flag.NewFlagSet("envoy-infra streams update", flag.ContinueOnError)
		o.register(flags)
		var stdout, stderr bytes.Buffer
		require.Equal(t, -1, o.parse(flags, args, &stdout, &stderr), stderr.String())
		return o
	}
	required := []string{authFloorInput, floorCommit, "--broker-url", "u", "--verify-keys", "k", "--signing-key-secret", "s"}
	t.Setenv(topologyrecord.Variable, "elsewhere/report")
	t.Setenv(runIDEnv, "1234")
	values := heldInputs("update")
	o := parsed("--inputs", given(t, values))
	require.Equal(t, "envoy/envoy-topology-report", o.report)
	require.Equal(t, "envoy-infra streams update, run 1234", o.reason)
	require.Equal(t, "the operator's", parsed("--inputs", given(t, values), "--reason", "the operator's").reason)
	delete(values, topologyrecord.Variable)
	require.Empty(t, parsed("--inputs", given(t, values)).report, "a file that names no report ran with the environment's")

	o = parsed(required...)
	require.Equal(t, "elsewhere/report", o.report)
	require.Empty(t, o.reason, "a run with no file was given a reason")
	t.Setenv(runIDEnv, "")
	require.Empty(t, parsed("--inputs", given(t, values)).reason)

	t.Setenv(topologyrecord.Variable, "report")
	code, _, stderr := runStreams(unopened(t), append([]string{"update", "--reason", "r", "--token-file", "t", "--probe-token-file", "p", "--nats", "nats://127.0.0.1:1"}, required...)...)
	require.Equal(t, 2, code)
	require.Contains(t, stderr, topologyrecord.Variable+" is not the <namespace>/<name> of a ConfigMap")
}

// An operation that owes an apply refuses to start without exactly one of its two forms, and with a
// flag of the other form, before it opens the broker or the hub, and so sets no hold; and the lanes'
// refuses without --lanes. The barrier's capture takes neither option of the whole update.
//
// Controls: an operation that takes neither form as either; one that lets --commit beside a checkout
// pass.
func TestAnOperationThatOwesAnApplySaysWhoMakesIt(t *testing.T) {
	hub := append([]string{"--reason", "r", "--nats", "nats://127.0.0.1:1", "--probe-token-file", "/dev/null", authFloorInput, floorCommit}, commonArgs...)
	program := []string{"--program-dir", "envoy-cluster", "--stack", "prod", "--applier-credentials", "applier.json"}
	caller := []string{"--apply-by-caller", "--stack", "prod", "--commit", floorCommit}
	const oneOf = "exactly one of --program-dir and --apply-by-caller"
	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"neither form":                  {nil, oneOf},
		"both forms":                    {append(slices.Clone(program), caller...), oneOf},
		"a checkout with no stack":      {slices.Concat(program[:2], program[4:]), "--stack is required"},
		"a checkout, no credentials":    {program[:4], "--applier-credentials is required with --program-dir"},
		"a checkout and a commit":       {append(slices.Clone(program), caller[3:]...), "--commit is not taken with --program-dir"},
		"the caller with no stack":      {slices.Concat(caller[:1], caller[3:]), "--stack is required"},
		"the caller with no commit":     {caller[:3], "--commit, the full id of the commit the caller applies, is required"},
		"the caller with a short id":    {append(slices.Clone(caller[:3]), "--commit", floorCommit[:12]), "--commit, the full id"},
		"the caller with a credentials": {append(slices.Clone(caller), program[4:]...), "--applier-credentials is not taken with --apply-by-caller"},
	} {
		for _, word := range [][]string{{wordLanes, "--lanes"}, {wordSessionAge, "--session-max-age", "3h"}} {
			t.Run(word[0]+", "+name, func(t *testing.T) {
				code, _, stderr := runStreams(unopened(t), slices.Concat(word, hub, c.args)...)
				require.Equal(t, 2, code)
				require.Contains(t, stderr, c.want)
			})
		}
	}
	for _, form := range [][]string{program, caller} {
		code, _, stderr := runStreams(unopened(t), slices.Concat([]string{wordLanes}, hub, form)...)
		require.Equal(t, 2, code)
		require.Contains(t, stderr, "--lanes is required")
		code, _, stderr = runStreams(unopened(t), slices.Concat([]string{wordSessionAge}, hub, form)...)
		require.Equal(t, 2, code)
		require.Contains(t, stderr, "--session-max-age is required")
	}
	for _, beside := range [][]string{{"--lanes"}, {"--retention-row", bus.Stream}} {
		code, _, stderr := runStreams(unopened(t), slices.Concat([]string{"update", "--barrier-capture"}, hub, beside)...)
		require.Equal(t, 2, code)
		require.Contains(t, stderr, "takes neither --lanes nor --retention-row")
	}
}

// --retention-row names a row of the topology table and never ENVOY_NOTIFICATIONS. Any other name is
// refused, unechoed, before the run sets a hold.
//
// Control: a run that takes any name, which would then change no retention and say nothing.
func TestTheRetentionRowIsOneOfTheTables(t *testing.T) {
	for _, name := range []string{bus.Stream, "ENVOY_NO_SUCH_ROW", kvStreamPrefix + bus.MergeStateBucket} {
		code, _, stderr := runStreams(idleDeps(), slices.Concat([]string{"update", "--reason", "r", "--nats", "nats://127.0.0.1:1", "--probe-token-file", "/dev/null",
			authFloorInput, floorCommit, "--retention-row", name}, commonArgs)...)
		require.Equal(t, 1, code, name)
		require.Contains(t, stderr, "--retention-row names one row of the topology table")
		if name != bus.Stream {
			require.NotContains(t, stderr, name)
		}
	}
}
