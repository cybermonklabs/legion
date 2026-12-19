// Package testlaunch is the rule of the launch adapter, the test instrumentation that runs the real
// `legion worker-shim` of a Sandbox launch on a host rather than in a pod
// (packages/daemon/internal/daemon/testdata/launch-adapter). The adapter's main and its tests
// (packages/daemon/internal/daemon/launch_adapter_test.go) both read it here, since a testdata main
// is a program no package can import.
//
// The start command the Sandbox runtime renders names the pod's own paths: the issue's volume under
// /legion, the image's plugins under /opt/legion, the launcher's private directory under
// /var/run/legion, and /usr/local/bin/bun in the start script that installs a plugin pair. A driver
// makes, for each role of each pod, a directory of the host that holds those paths, the pod root,
// and writes where it is in the mapping file (Mapping). The adapter puts that root in front of each
// pod path of the command (Rewrite), holds the rewritten command to that one change (Compare),
// writes the original and the rewritten command with every credential redacted (NewDiff, WriteDiff),
// and execs the rewritten command. The URLs, the credentials, the flags and every other value stay
// as they were. It computes no contract, reads no package manifest and chooses no extension path.
package testlaunch

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/redact"
)

// Command is a process's argv and environment, as exec takes them: the environment's entries are
// NAME=VALUE, in their order.
type Command struct {
	Argv []string `json:"argv"`
	Env  []string `json:"env"`
}

// Frame is one start command the Sandbox runtime rendered, as a fixture of the adapter's tests holds
// it (packages/daemon/internal/daemon/testdata/launch-adapter, written by the runtime's
// TestCaptureLaunchAdapterFrames): a header that says where it came from, then the argv and the
// environment the launcher was told (shimwire.LauncherStart's Argv and Env).
type Frame struct {
	Header FrameHeader `json:"header"`
	Command
}

// FrameHeader is what a frame says of itself: the shape of launch it is, the command that captured
// it, the commit of the code that rendered it, and what of it is redacted.
type FrameHeader struct {
	Shape    string `json:"shape"`
	Capture  string `json:"capture"`
	Head     string `json:"head"`
	Redacted string `json:"redacted"`
}

// podPrefixes are the directories of a pod whose paths the adapter moves under the pod root: the
// issue's volume (sandbox.TreeRoot), the worker image's own Legion files (its plugins,
// /opt/legion/pi-envoy and /opt/legion/pi-legion), and the launcher's run directory
// (launcher.FixedRoot, which holds the role's private directory). podBun is the one file it moves
// by itself, the bun a plugin install runs (installBlock, runtime/sandbox/plugins.go).
var podPrefixes = []string{"/legion/", "/opt/legion/", "/var/run/legion/"}

const podBun = "/usr/local/bin/bun"

// PrivateDir is the pod path of the role's private directory, sandbox.LauncherPrivateDir, which a
// start command names its boot token's and its prompt's files under. A pod root links it to the
// directory the launcher of that role writes them into (Pod.Private).
const PrivateDir = "/var/run/legion/private"

// PodPath is whether word is a path the adapter moves: one under /legion/, /opt/legion/ or
// /var/run/legion/, or /usr/local/bin/bun itself.
func PodPath(word string) bool {
	return word == podBun || slices.ContainsFunc(podPrefixes, func(prefix string) bool { return strings.HasPrefix(word, prefix) })
}

// scriptAt is whether argv[i] is the text of a start script: the word after `/bin/sh -c`, which
// the runtime's start wrapper is (startArgv, runtime/sandbox/plugins.go).
func scriptAt(argv []string, i int) bool {
	return i >= 2 && argv[i-2] == "/bin/sh" && argv[i-1] == "-c"
}

// scriptDelimiters are the characters a start script's words end at: blanks, both quotes, the
// shell's operators and expansions, `=` and `:`. Each path the runtime writes into a script is
// quoted (shellprefix.Literal), so a pod path there is a whole word between delimiters.
const scriptDelimiters = " \t\n'\"`=:;()|&<>{}$\\"

// scriptWords is script cut into its words and delimiters, in order: each run of characters that
// are no delimiter is one word, and each delimiter is a word of its own, so joining them gives the
// script back.
func scriptWords(script string) []string {
	var words []string
	start := 0
	for i := range len(script) {
		if strings.IndexByte(scriptDelimiters, script[i]) < 0 {
			continue
		}
		if start < i {
			words = append(words, script[start:i])
		}
		words, start = append(words, script[i:i+1]), i+1
	}
	if start < len(script) {
		words = append(words, script[start:])
	}
	return words
}

// moved is word with root in front of it where it is a pod path, and word as it is otherwise.
func moved(word, root string) string {
	if PodPath(word) {
		return root + word
	}
	return word
}

// rewriteScript is script with root in front of each of its words that is a pod path.
func rewriteScript(script, root string) string {
	var b strings.Builder
	for _, word := range scriptWords(script) {
		b.WriteString(moved(word, root))
	}
	return b.String()
}

// Rewrite is command as it runs on the host: argv[0] is legion, the real `legion` the adapter hands
// the launch to, in place of the adapter the launcher started, and root is put in front of each
// argument, each environment value and each word of a start script that is a pod path (PodPath).
// Nothing else changes.
func Rewrite(command Command, root, legion string) Command {
	argv := make([]string, len(command.Argv))
	for i, word := range command.Argv {
		switch {
		case i == 0:
			argv[i] = legion
		case scriptAt(command.Argv, i):
			argv[i] = rewriteScript(word, root)
		default:
			argv[i] = moved(word, root)
		}
	}
	env := make([]string, len(command.Env))
	for i, entry := range command.Env {
		env[i] = entry
		if name, value, ok := strings.Cut(entry, "="); ok && PodPath(value) {
			env[i] = name + "=" + root + value
		}
	}
	return Command{Argv: argv, Env: env}
}

// The kinds of an Offence.
const (
	// Changed is a token that differs from its original by more than the pod root in front of a
	// pod path.
	Changed = "changed by more than the pod root in front of a pod path"
	// Dropped is a token of the original that the rewritten command does not hold.
	Dropped = "dropped"
	// Added is a token of the rewritten command that the original does not hold.
	Added = "added"
	// NotLegion is a rewritten argv[0] that is not the real legion the mapping names.
	NotLegion = "not the real legion the mapping names"
	// Renamed is an environment entry whose variable's name changed.
	Renamed = "a variable's name changed"
)

// Offence is the first token of a rewritten command that breaks the rule, by its place and its
// kind (Changed, Dropped, Added, NotLegion, Renamed). It names no value, so a refusal prints no
// credential.
type Offence struct {
	At   string
	Kind string
}

func (o *Offence) Error() string { return o.At + ": " + o.Kind }

// Compare holds rewritten to original, token by token: rewritten's argv[0] is legion, the one
// boundary the instrumentation moves, and each other argument, each environment entry and each word
// of a start script is the original's, or the original with root in front of it where the original
// is a pod path. It answers the first token that breaks that rule as an *Offence, and nil where
// none does.
func Compare(original, rewritten Command, root, legion string) error {
	if len(original.Argv) == 0 || len(rewritten.Argv) == 0 {
		return &Offence{At: "argv[0]", Kind: cmpKind(len(original.Argv), len(rewritten.Argv))}
	}
	if rewritten.Argv[0] != legion {
		return &Offence{At: "argv[0]", Kind: NotLegion}
	}
	argv := func(i, j int) *Offence {
		o, r := original.Argv[i], rewritten.Argv[j]
		if !scriptAt(original.Argv, i) {
			return keeps(o, r, root, fmt.Sprintf("argv[%d]", j))
		}
		return compareTokens(scriptWords(o), scriptWords(r), func(k, l int, o, r string) *Offence {
			return keeps(o, r, root, fmt.Sprintf("argv[%d], word %d of its script", j, l))
		}, func(l int) string { return fmt.Sprintf("argv[%d], word %d of its script", j, l) })
	}
	if offence := compareTokens(original.Argv[1:], rewritten.Argv[1:], func(i, j int, _, _ string) *Offence { return argv(i+1, j+1) },
		func(j int) string { return fmt.Sprintf("argv[%d]", j+1) }); offence != nil {
		return offence
	}
	if offence := compareTokens(original.Env, rewritten.Env, func(_, j int, o, r string) *Offence {
		oName, oValue, _ := strings.Cut(o, "=")
		rName, rValue, _ := strings.Cut(r, "=")
		at := fmt.Sprintf("env[%d] (%s)", j, rName)
		if oName != rName {
			return &Offence{At: at, Kind: Renamed}
		}
		return keeps(oValue, rValue, root, at)
	}, func(j int) string { return fmt.Sprintf("env[%d]", j) }); offence != nil {
		return offence
	}
	return nil
}

// keeps is nil where r is o, or o with root in front of it where o is a pod path, and a Changed
// offence at at otherwise.
func keeps(o, r, root, at string) *Offence {
	if r == o || (PodPath(o) && r == root+o) {
		return nil
	}
	return &Offence{At: at, Kind: Changed}
}

// compareTokens compares o with r, the original's tokens with the rewritten's, pair by pair: check
// answers the offence of the pair at o[i] and r[j], or nil, and at names the place of r[j]. At the
// first pair check refuses, a list one token shorter or longer than the other whose rest pairs up
// once that one token is left out answers Dropped or Added there; any other answers check's
// offence. Lists whose every pair holds and of which one is longer answer Dropped or Added at the
// first token past the shorter.
func compareTokens(o, r []string, check func(i, j int, o, r string) *Offence, at func(j int) string) *Offence {
	holds := func(oFrom, rFrom int) bool {
		if len(o)-oFrom != len(r)-rFrom {
			return false
		}
		for k := range len(o) - oFrom {
			if check(oFrom+k, rFrom+k, o[oFrom+k], r[rFrom+k]) != nil {
				return false
			}
		}
		return true
	}
	for i := range min(len(o), len(r)) {
		offence := check(i, i, o[i], r[i])
		switch {
		case offence == nil:
			continue
		case len(o) == len(r)+1 && holds(i+1, i):
			return &Offence{At: at(i), Kind: Dropped}
		case len(r) == len(o)+1 && holds(i, i+1):
			return &Offence{At: at(i), Kind: Added}
		default:
			return offence
		}
	}
	if len(o) != len(r) {
		return &Offence{At: at(min(len(o), len(r))), Kind: cmpKind(len(o), len(r))}
	}
	return nil
}

// cmpKind is Dropped where the original holds more tokens than the rewritten command, and Added
// otherwise.
func cmpKind(original, rewritten int) string {
	if original > rewritten {
		return Dropped
	}
	return Added
}

// Redacted is what a diff holds in place of each credential.
const Redacted = "<redacted>"

var credentialName = regexp.MustCompile(`(?i)TOKEN|SECRET|PASSWORD|CREDENTIAL|KEY`)

// CredentialName is whether name, a variable's or a flag's, names a credential: it holds TOKEN,
// SECRET, PASSWORD, CREDENTIAL or KEY, in any case.
func CredentialName(name string) bool { return credentialName.MatchString(name) }

// credentialFlag is whether word is a flag whose name names a credential, with no value joined to
// it, so the argument after it is its value.
func credentialFlag(word string) bool {
	return strings.HasPrefix(word, "-") && !strings.Contains(word, "=") && CredentialName(word)
}

// redactCommand is command with every credential replaced: the value of each variable whose name
// names a credential (CredentialName), the argument after each flag whose name names one and the
// value joined to such a flag by `=` become Redacted, and every other argument and value is written
// by the daemon's rule for a URL's credentials (redact.URLCredentials), which takes the userinfo and
// the query out of each URL in it, a database's DSN among them.
func redactCommand(command Command) Command {
	argv := slices.Clone(command.Argv)
	for i, word := range argv {
		flag, _, joined := strings.Cut(word, "=")
		switch {
		case i > 0 && credentialFlag(command.Argv[i-1]):
			argv[i] = Redacted
		case joined && strings.HasPrefix(flag, "-") && CredentialName(flag):
			argv[i] = flag + "=" + Redacted
		default:
			argv[i] = redact.URLCredentials(word)
		}
	}
	env := slices.Clone(command.Env)
	for i, entry := range env {
		if name, _, ok := strings.Cut(entry, "="); ok && CredentialName(name) {
			env[i] = name + "=" + Redacted
		} else {
			env[i] = redact.URLCredentials(entry)
		}
	}
	return Command{Argv: argv, Env: env}
}

// Diff is what the adapter writes of one launch: the issue and role, the generation the launch
// starts (LEGION_GENERATION), the pod root, the original and the rewritten command, and each token
// the rewrite changed, all redacted (redactCommand).
type Diff struct {
	Issue      string   `json:"issue"`
	Role       string   `json:"role"`
	Generation string   `json:"generation"`
	Root       string   `json:"root"`
	Original   Command  `json:"original"`
	Rewritten  Command  `json:"rewritten"`
	Changed    []Change `json:"changed"`
}

// Change is one token the rewrite changed, by its place, before and after.
type Change struct {
	At   string `json:"at"`
	From string `json:"from"`
	To   string `json:"to"`
}

// NewDiff is the diff of the launch of pod that original started and the adapter rewrote, a pair
// Compare holds.
func NewDiff(pod Pod, original, rewritten Command) Diff {
	shownOriginal, shownRewritten := redactCommand(original), redactCommand(rewritten)
	diff := Diff{Issue: pod.Issue, Role: pod.Role, Root: pod.Root, Original: shownOriginal, Rewritten: shownRewritten, Changed: []Change{}}
	for _, entry := range original.Env {
		if name, value, _ := strings.Cut(entry, "="); name == "LEGION_GENERATION" {
			diff.Generation = value
		}
	}
	for i := range min(len(original.Argv), len(rewritten.Argv)) {
		at := fmt.Sprintf("argv[%d]", i)
		switch {
		case original.Argv[i] == rewritten.Argv[i]:
		case scriptAt(original.Argv, i):
			o, r := scriptWords(shownOriginal.Argv[i]), scriptWords(shownRewritten.Argv[i])
			for k := range min(len(o), len(r)) {
				if o[k] != r[k] {
					diff.Changed = append(diff.Changed, Change{At: fmt.Sprintf("%s, word %d of its script", at, k), From: o[k], To: r[k]})
				}
			}
		default:
			diff.Changed = append(diff.Changed, Change{At: at, From: shownOriginal.Argv[i], To: shownRewritten.Argv[i]})
		}
	}
	for i := range min(len(original.Env), len(rewritten.Env)) {
		if original.Env[i] != rewritten.Env[i] {
			name, _, _ := strings.Cut(original.Env[i], "=")
			diff.Changed = append(diff.Changed, Change{At: fmt.Sprintf("env[%d] (%s)", i, name), From: shownOriginal.Env[i], To: shownRewritten.Env[i]})
		}
	}
	return diff
}

// WriteDiff writes diff into dir as a file of its own, `<issue>-<role>-g<generation>-<random>.json`,
// and answers its path.
func WriteDiff(dir string, diff Diff) (string, error) {
	encoded, err := json.MarshalIndent(diff, "", "  ")
	if err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir, fmt.Sprintf("%s-%s-g%s-*.json", diff.Issue, diff.Role, diff.Generation))
	if err != nil {
		return "", fmt.Errorf("make the diff's file in %s: %w", dir, err)
	}
	_, err = f.Write(append(encoded, '\n'))
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", fmt.Errorf("write the diff %s: %w", f.Name(), err)
	}
	return f.Name(), nil
}

// MapVariable names the mapping file the adapter reads. The driver writes the file and sets the
// variable in its own environment, which the launcher it runs in its own process merges into the
// environment of every role process it starts, the adapter's.
const MapVariable = "LEGION_E2E_LAUNCH_ADAPTER_MAP"

// Mapping is the file MapVariable names, one JSON document the driver replaces whole (WriteMapping):
//
//	{
//	  "legion": "/work/bin/legion",
//	  "diffs": "/evidence/launch-adapter",
//	  "pods": [
//	    {"issue": "T1A2B3C4D5-1", "role": "implementer", "root": "/work/roots/r1", "private": "/work/private/1"}
//	  ]
//	}
//
// Legion is the real `legion` built from this checkout that every launch is handed to, Diffs the
// directory each launch's diff is written into, and Pods the pod root of each role of each pod by
// its issue and role (LEGION_ISSUE and LEGION_ROLE of the launch), one entry each: the entry of a
// replaced pod takes the place of the one before it.
type Mapping struct {
	Legion string `json:"legion"`
	Diffs  string `json:"diffs"`
	Pods   []Pod  `json:"pods"`
}

// Pod is one role of one pod: Root is the pod root its launches run in, and Private is the private
// directory of that role's launcher, which Root's PrivateDir links to.
type Pod struct {
	Issue   string `json:"issue"`
	Role    string `json:"role"`
	Root    string `json:"root"`
	Private string `json:"private"`
}

// Pod is the entry of issue's role, and false where the mapping holds none.
func (m Mapping) Pod(issue, role string) (Pod, bool) {
	at := slices.IndexFunc(m.Pods, func(p Pod) bool { return p.Issue == issue && p.Role == role })
	if at < 0 {
		return Pod{}, false
	}
	return m.Pods[at], true
}

// Put records pod, in place of the entry of the same issue and role where there is one.
func (m *Mapping) Put(pod Pod) {
	if at := slices.IndexFunc(m.Pods, func(p Pod) bool { return p.Issue == pod.Issue && p.Role == pod.Role }); at >= 0 {
		m.Pods[at] = pod
		return
	}
	m.Pods = append(m.Pods, pod)
}

// validate refuses a mapping the adapter cannot use as it is: a path that is not absolute and clean,
// an issue or a role that is empty or not one file name (a diff's file is named by both), a root
// that is the file system's own or that holds a script delimiter (a root put in front of a script's
// word must leave it one word), and a second entry of one issue and role.
func (m Mapping) validate() error {
	for _, field := range [][2]string{{"legion", m.Legion}, {"diffs", m.Diffs}} {
		if !absoluteClean(field[1]) {
			return fmt.Errorf("the mapping's %s, %q, is not an absolute, clean path", field[0], field[1])
		}
	}
	seen := map[[2]string]bool{}
	for _, pod := range m.Pods {
		for _, field := range [][2]string{{"issue", pod.Issue}, {"role", pod.Role}} {
			if value := field[1]; value == "" || value == "." || value == ".." || strings.ContainsAny(value, `/\`) {
				return fmt.Errorf("an entry's %s, %q, is no file name", field[0], value)
			}
		}
		key := [2]string{pod.Issue, pod.Role}
		if seen[key] {
			return fmt.Errorf("the mapping holds two entries for issue %q role %q", pod.Issue, pod.Role)
		}
		seen[key] = true
		if !absoluteClean(pod.Root) || pod.Root == "/" || strings.ContainsAny(pod.Root, scriptDelimiters) {
			return fmt.Errorf("the root of issue %q role %q, %q, is not an absolute, clean path other than / free of %q", pod.Issue, pod.Role, pod.Root, scriptDelimiters)
		}
		if !absoluteClean(pod.Private) {
			return fmt.Errorf("the private directory of issue %q role %q, %q, is not an absolute, clean path", pod.Issue, pod.Role, pod.Private)
		}
	}
	return nil
}

func absoluteClean(path string) bool { return filepath.IsAbs(path) && filepath.Clean(path) == path }

// ReadMapping reads the mapping file at path and refuses one validate refuses or that holds a field
// it does not know.
func ReadMapping(path string) (Mapping, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Mapping{}, fmt.Errorf("read the mapping: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var m Mapping
	if err := decoder.Decode(&m); err != nil {
		return Mapping{}, fmt.Errorf("decode the mapping %s: %w", path, err)
	}
	if err := m.validate(); err != nil {
		return Mapping{}, fmt.Errorf("the mapping %s: %w", path, err)
	}
	return m, nil
}

// WriteMapping replaces the mapping file at path whole with m: it writes a file of its own beside it
// and renames that into place, so an adapter that reads the file meanwhile reads the mapping before
// or after, never a part of one.
func WriteMapping(path string, m Mapping) error {
	if err := m.validate(); err != nil {
		return err
	}
	encoded, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	_, err = f.Write(append(encoded, '\n'))
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		return errors.Join(fmt.Errorf("write the mapping %s: %w", path, err), os.Remove(f.Name()))
	}
	return nil
}

// CheckPrivate refuses a pod whose root does not link PrivateDir to the private directory the
// mapping names: the start command names its boot token's and its prompt's files there, which the
// launcher wrote into that directory. It reads the link alone, never a file under it.
func (p Pod) CheckPrivate() error {
	link := filepath.Join(p.Root, PrivateDir)
	target, err := os.Readlink(link)
	if err != nil {
		return fmt.Errorf("read the link %s: %w", link, err)
	}
	if target != p.Private {
		return fmt.Errorf("%s links to %s, want the private directory %s the mapping names for issue %q role %q", link, target, p.Private, p.Issue, p.Role)
	}
	return nil
}
