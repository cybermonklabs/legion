package heldinputs_test

import (
	"bytes"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/flagerr"
	"github.com/sjawhar/envoy/infra/internal/heldinputs"
)

const (
	goesOn    = -1
	reportEnv = "ENVOY_TOPOLOGY_REPORT"
	secret    = "s3cr3t-value"
	needed    = "auth-floor=4f2a\nheld-delete-key=7\n"
)

type values struct {
	Floor, Reason, Row, Key, Report string
	NATS                            flagerr.StringList
	Lanes                           bool
	Copies                          int
}

type command struct {
	values
	flags  *flag.FlagSet
	inputs *heldinputs.Inputs
}

func newCommand(required ...string) *command {
	c := &command{flags: flag.NewFlagSet("envoy-infra streams lanes", flag.ContinueOnError)}
	c.flags.StringVar(&c.Floor, "auth-floor", "", "")
	c.flags.StringVar(&c.Reason, "reason", "the default", "")
	c.flags.StringVar(&c.Row, "retention-row", "", "")
	c.flags.Var(&c.NATS, "nats", "")
	c.flags.BoolVar(&c.Lanes, "lanes", false, "")
	c.flags.IntVar(&c.Copies, "copies", 0, "")
	c.inputs = heldinputs.New(c.flags)
	c.inputs.FileVar(&c.Key, "held-delete-key")
	c.inputs.EnvVar(&c.Report, reportEnv)
	c.inputs.ArgvOnly("retention-row")
	c.inputs.Required(required...)
	return c
}

func laneCommand() *command { return newCommand("auth-floor", "held-delete-key") }

func (c *command) run(args ...string) (code int, stdout, stderr string) {
	var out, errs bytes.Buffer
	code = c.inputs.Parse(args, "lanes", "usage: the command's own\n", &out, &errs)
	return code, out.String(), errs.String()
}

func saved(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "held-inputs")
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
	return path
}

func newSeed(t *testing.T) string {
	t.Helper()
	user, err := nkeys.CreateUser()
	require.NoError(t, err)
	seed, err := user.Seed()
	require.NoError(t, err)
	return string(seed)
}

func TestTheFileFillsTheCommandsInputs(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		file string
		args []string
		want values
	}{
		"each kind of input": {
			file: needed + "nats=nats://a:4222\nlanes=on\nnats=nats://b:4222\ncopies=3\n" + reportEnv + "=envoy/report\n",
			want: values{Floor: "4f2a", Key: "7", Reason: "the default", NATS: flagerr.StringList{"nats://a:4222", "nats://b:4222"},
				Lanes: true, Copies: 3, Report: "envoy/report"},
		},
		"a last line with no newline": {
			file: needed + "reason=the last",
			want: values{Floor: "4f2a", Key: "7", Reason: "the last"},
		},
		"a value holding = and spaces": {
			file: needed + "reason= a = b  c \n",
			want: values{Floor: "4f2a", Key: "7", Reason: " a = b  c "},
		},
		"a value holding shell syntax": {
			file: needed + "reason=\"$(id)\" $HOME # c\n",
			want: values{Floor: "4f2a", Key: "7", Reason: "\"$(id)\" $HOME # c"},
		},
		"empty values": {
			file: needed + "reason=\nlanes=\n" + reportEnv + "=\n",
			want: values{Floor: "4f2a", Key: "7"},
		},
		"the other inputs on the command line": {
			file: "held-delete-key=7\n",
			args: []string{"--auth-floor", "4f2a", "--retention-row", "KV_x", "--lanes", "--nats", "nats://a:4222"},
			want: values{Floor: "4f2a", Key: "7", Reason: "the default", Row: "KV_x", Lanes: true, NATS: flagerr.StringList{"nats://a:4222"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			lanes := laneCommand()
			code, stdout, stderr := lanes.run(append(c.args, "--inputs", saved(t, c.file))...)
			require.Equal(t, goesOn, code, stderr)
			require.Empty(t, stdout+stderr)
			require.Equal(t, c.want, lanes.values)
		})
	}
}

func TestTheFlagSetShowsWhichFlagsTheFileGave(t *testing.T) {
	t.Parallel()
	lanes := laneCommand()
	code, _, stderr := lanes.run("--retention-row", "KV_x", "--inputs", saved(t, needed+"copies=0\n"))
	require.Equal(t, goesOn, code, stderr)
	var given []string
	lanes.flags.Visit(func(f *flag.Flag) { given = append(given, f.Name) })
	require.Equal(t, []string{"auth-floor", "copies", "inputs", "retention-row"}, given)
}

func TestTheFileIsRefusedNamingTheLineOrTheName(t *testing.T) {
	t.Parallel()
	seed := newSeed(t)
	for name, c := range map[string]struct {
		refused, accepted         string
		refusedArgs, acceptedArgs []string
		names                     []string
		never                     string
	}{
		"an unknown name": {
			refused: needed + "retention-rows=" + secret + "\n", accepted: needed + "reason=" + secret + "\n",
			names: []string{"line 3"}, never: secret,
		},
		"a value broken across lines, whose rest reads as an unknown name": {
			refused: needed + "reason=first\n" + secret + "==\n", accepted: needed + "reason=first" + secret + "==\n",
			names: []string{"line 4"}, never: secret,
		},
		"a line with no =": {
			refused: needed + secret + "\n", accepted: needed + "reason=" + secret + "\n",
			names: []string{"line 3"}, never: secret,
		},
		"a blank line": {
			refused: "auth-floor=4f2a\n\nheld-delete-key=7\n", accepted: needed,
			names: []string{"line 2"}, never: "4f2a",
		},
		"a line with no name": {
			refused: needed + "=" + secret + "\n", accepted: needed + "reason=" + secret + "\n",
			names: []string{"line 3"}, never: secret,
		},
		"a trailing carriage return": {
			refused: needed + "reason=" + secret + "\r\n", accepted: needed + "reason=" + secret + "\n",
			names: []string{"line 3", "--reason"}, never: secret,
		},
		"a carriage return between two lines": {
			refused: needed + "reason=" + secret + "\rcopies=3\n", accepted: needed + "reason=" + secret + "\ncopies=3\n",
			names: []string{"line 3", "--reason"}, never: secret,
		},
		"a second line for a name that is not repeated": {
			refused: needed + "reason=first\nreason=" + secret + "\n", accepted: needed + "nats=first\nnats=" + secret + "\n",
			names: []string{"line 4", "--reason", "line 3"}, never: secret,
		},
		"a second line whose first was empty": {
			refused: needed + "reason=\nreason=" + secret + "\n", accepted: needed + "reason=" + secret + "\n",
			names: []string{"line 4", "--reason", "line 3"}, never: secret,
		},
		"a name on the command line too": {
			refused: needed + "reason=" + secret + "\n", refusedArgs: []string{"--reason", "first"},
			accepted: needed, acceptedArgs: []string{"--reason", "first"},
			names: []string{"line 3", "--reason", "the command line"}, never: secret,
		},
		"a repeated name on the command line too": {
			refused: needed + "nats=" + secret + "\n", refusedArgs: []string{"--nats", "first"},
			accepted: needed, acceptedArgs: []string{"--nats", "first", "--nats", "second"},
			names: []string{"line 3", "--nats", "the command line"}, never: secret,
		},
		"a flag that only the command line carries": {
			refused:  needed + "retention-row=" + secret + "\n",
			accepted: needed, acceptedArgs: []string{"--retention-row", secret},
			names: []string{"line 3", "--retention-row"}, never: secret,
		},
		"--list-inputs": {
			refused: needed + "list-inputs=on\n", accepted: needed,
			names: []string{"line 3", "--list-inputs"}, never: "4f2a",
		},
		"a required flag that is missing": {
			refused: "held-delete-key=" + secret + "\n", accepted: "auth-floor=4f2a\nheld-delete-key=" + secret + "\n",
			names: []string{"--auth-floor is required"}, never: secret,
		},
		"a required name with no flag that is missing": {
			refused: "auth-floor=" + secret + "\n", accepted: "auth-floor=" + secret + "\nheld-delete-key=7\n",
			names: []string{"held-delete-key is required"}, never: secret,
		},
		"a required name with an empty value": {
			refused: "auth-floor=\nheld-delete-key=" + secret + "\n", accepted: "auth-floor=4f2a\nheld-delete-key=" + secret + "\n",
			names: []string{"--auth-floor is required"}, never: secret,
		},
		"a required name with an empty value on the command line": {
			refused: "held-delete-key=" + secret + "\n", refusedArgs: []string{"--auth-floor", ""},
			accepted: "held-delete-key=" + secret + "\n", acceptedArgs: []string{"--auth-floor", "4f2a"},
			names: []string{"--auth-floor is required"}, never: secret,
		},
		"a value its flag cannot parse": {
			refused: needed + "copies=" + secret + "\n", accepted: needed + "copies=3\n",
			names: []string{"line 3", "--copies"}, never: secret,
		},
		"a flag with no value that is neither on nor empty": {
			refused: needed + "lanes=true\n", accepted: needed + "lanes=on\n",
			names: []string{"line 3", "--lanes"}, never: "4f2a",
		},
		"an nkey seed inside a value": {
			refused: needed + "nats=nats://operator:" + seed + "@hub.example:4222\n", accepted: needed + "nats=nats://hub.example:4222\n",
			names: []string{"line 3", "--nats", "nkey seed"}, never: seed[:20],
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			code, stdout, stderr := laneCommand().run(append(c.refusedArgs, "--inputs", saved(t, c.refused))...)
			require.Equal(t, 2, code, "the refused file: %s", stderr)
			require.Empty(t, stdout)
			for _, named := range c.names {
				require.Contains(t, stderr, named)
			}
			require.NotContains(t, stderr, c.never, "the refusal printed a value")

			code, _, stderr = laneCommand().run(append(c.acceptedArgs, "--inputs", saved(t, c.accepted))...)
			require.Equal(t, goesOn, code, "the accepted file: %s", stderr)
		})
	}
}

func TestARefusalNamesEveryProblemAndNoInputThatALineGave(t *testing.T) {
	t.Parallel()
	code, _, stderr := laneCommand().run("--inputs", saved(t, "auth-floor=4f2a\r\ncensus=x\n"))
	require.Equal(t, 2, code)
	require.Contains(t, stderr, "line 1")
	require.Contains(t, stderr, "line 2")
	require.Contains(t, stderr, "held-delete-key is required")
	require.NotContains(t, stderr, "--auth-floor is required")
}

func TestAFileThatCannotBeReadIsRefusedWithNoPath(t *testing.T) {
	t.Setenv(reportEnv, "envoy/from-the-environment")
	directory := filepath.Join(t.TempDir(), "a-pasted-token")
	require.NoError(t, os.Mkdir(directory, 0o700))
	for name, path := range map[string]string{
		"a missing file": filepath.Join(t.TempDir(), "a-pasted-token"),
		"a directory":    directory,
		"an empty path":  "",
	} {
		t.Run(name, func(t *testing.T) {
			optional := newCommand()
			code, stdout, stderr := optional.run("--inputs", path)
			require.Equal(t, 2, code)
			require.Empty(t, stdout)
			require.Contains(t, stderr, "--inputs")
			require.NotContains(t, stderr, "a-pasted-token")
			require.Empty(t, optional.Report)
		})
	}
}

func TestAnEmptyFileFillsNothing(t *testing.T) {
	t.Parallel()
	optional := newCommand()
	code, stdout, stderr := optional.run("--inputs", saved(t, ""))
	require.Equal(t, goesOn, code, stderr)
	require.Empty(t, stdout+stderr)
	require.Equal(t, values{Reason: "the default"}, optional.values)

	code, _, stderr = laneCommand().run("--inputs", saved(t, ""))
	require.Equal(t, 2, code)
	require.Contains(t, stderr, "--auth-floor is required")
	require.Contains(t, stderr, "held-delete-key is required")
}

func TestARequiredInputIsRequiredWithNoFile(t *testing.T) {
	t.Parallel()
	code, _, stderr := newCommand("auth-floor").run("--reason", "r")
	require.Equal(t, 2, code)
	require.Contains(t, stderr, "--auth-floor is required")

	code, _, stderr = newCommand("auth-floor").run("--auth-floor", "4f2a")
	require.Equal(t, goesOn, code, stderr)
}

func TestTheEnvironmentIsReadOnlyWithNoFileAndOnlyWhereDeclared(t *testing.T) {
	const fromEnvironment = "envoy/from-the-environment"
	t.Setenv(reportEnv, fromEnvironment)
	t.Setenv("held-delete-key", "9")
	t.Setenv("auth-floor", "4f2a")

	bare := newCommand()
	code, _, stderr := bare.run()
	require.Equal(t, goesOn, code, stderr)
	require.Equal(t, values{Reason: "the default", Report: fromEnvironment}, bare.values)

	silent := newCommand()
	code, _, stderr = silent.run("--inputs", saved(t, "reason=r\n"))
	require.Equal(t, goesOn, code, stderr)
	require.Equal(t, values{Reason: "r"}, silent.values)

	named := newCommand()
	code, _, stderr = named.run("--inputs", saved(t, reportEnv+"=envoy/from-the-file\n"))
	require.Equal(t, goesOn, code, stderr)
	require.Equal(t, "envoy/from-the-file", named.Report)

	required := newCommand(reportEnv)
	code, _, stderr = required.run()
	require.Equal(t, goesOn, code, stderr)
	t.Setenv(reportEnv, "")
	code, _, stderr = newCommand(reportEnv).run()
	require.Equal(t, 2, code)
	require.Contains(t, stderr, reportEnv+" is required")

	seed := newSeed(t)
	t.Setenv(reportEnv, seed)
	code, _, stderr = newCommand().run()
	require.Equal(t, 2, code)
	require.Contains(t, stderr, reportEnv)
	require.NotContains(t, stderr, seed[:20])
}

const laneList = `auth-floor required
copies optional
lanes optional
nats repeated
reason optional
ENVOY_TOPOLOGY_REPORT optional
held-delete-key required
`

func TestTheListReadsNoFileAndChecksNoOtherFlag(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "written-later")
	for name, args := range map[string][]string{
		"alone":                          {"--list-inputs"},
		"after a file that is not there": {"--inputs", missing, "--retention-row", "KV_x", "--list-inputs"},
		"before a file":                  {"--list-inputs", "--inputs", missing},
		"beside values that do not parse": {
			"--copies", "none", "--lanes=perhaps", "--list-inputs"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			lanes := laneCommand()
			code, stdout, stderr := lanes.run(args...)
			require.Equal(t, 0, code, stderr)
			require.Equal(t, laneList, stdout)
			require.Empty(t, stderr)
			require.Equal(t, values{Reason: "the default"}, lanes.values)
		})
	}
}

func TestARunThatDoesNotAskForTheListPrintsNone(t *testing.T) {
	t.Parallel()
	named := newCommand()
	code, stdout, stderr := named.run("--reason", "--list-inputs")
	require.Equal(t, goesOn, code, stderr)
	require.Empty(t, stdout)
	require.Equal(t, "--list-inputs", named.Reason)

	for name, args := range map[string][]string{
		"a flag the command does not take": {"--list-inputs", "--program-dir=d"},
		"a stray word":                     {"--list-inputs", "stray"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			code, stdout, _ := newCommand().run(args...)
			require.Equal(t, 2, code)
			require.Empty(t, stdout)
		})
	}
}

type brokenPipe struct{}

func (brokenPipe) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

func TestAListThatIsNotWrittenFails(t *testing.T) {
	t.Parallel()
	var stderr bytes.Buffer
	require.Equal(t, 1, laneCommand().inputs.Parse([]string{"--list-inputs"}, "lanes", "", brokenPipe{}, &stderr))
	require.Contains(t, stderr.String(), "broken pipe")
}

func TestTheFileTakesEachListedNameAndNoOther(t *testing.T) {
	t.Parallel()
	_, listed, _ := laneCommand().run("--list-inputs")
	value := map[string]string{"copies": "3", "lanes": "on"}
	var file strings.Builder
	names := map[string]bool{}
	for line := range strings.Lines(listed) {
		name, kind, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		names[name] = true
		given := name + "=" + value[name] + "\n"
		if value[name] == "" {
			given = name + "=v\n"
		}
		file.WriteString(given)
		if kind == "repeated" {
			file.WriteString(given)
		}
	}
	lanes := laneCommand()
	code, _, stderr := lanes.run("--inputs", saved(t, file.String()))
	require.Equal(t, goesOn, code, stderr)
	require.Equal(t, values{Floor: "v", Reason: "v", Key: "v", Report: "v", NATS: flagerr.StringList{"v", "v"}, Lanes: true, Copies: 3}, lanes.values)

	unlisted := []string{}
	lanes.flags.VisitAll(func(f *flag.Flag) {
		if !names[f.Name] {
			unlisted = append(unlisted, f.Name)
		}
	})
	require.Equal(t, []string{"inputs", "list-inputs", "retention-row"}, unlisted)
	for _, name := range unlisted {
		code, _, _ := laneCommand().run("--inputs", saved(t, file.String()+name+"=on\n"))
		require.Equal(t, 2, code, "%s is not listed, and the file took it", name)
	}
}

func TestAMisdeclaredInputPanics(t *testing.T) {
	t.Parallel()
	for name, declare := range map[string]func(*command){
		"required, of no input":               func(c *command) { c.inputs.Required("auth-flor") },
		"required, of a repeated input":       func(c *command) { c.inputs.Required("nats") },
		"argv-only, of no flag":               func(c *command) { c.inputs.ArgvOnly("retention-rows") },
		"argv-only, of an input with no flag": func(c *command) { c.inputs.ArgvOnly("held-delete-key") },
		"an input with no flag, of a flag's name": func(c *command) {
			var twice string
			c.inputs.FileVar(&twice, "reason")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Panics(t, func() { declare(newCommand()) })
		})
	}
}
