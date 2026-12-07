package selection

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// InputVersion is the selection input's own schema_version.
const InputVersion = 1

// The kinds of base a generator run measures its tree's change against: the tree itself, an
// event's base, and none for a committed filters file a revision held before the generator.
const (
	BaseSelf      = "self"
	BaseEvent     = "event"
	BaseCommitted = "committed"
)

// The files of one generator run's directory, as the fixture contract names them: the output
// the run wrote (<out>), its two computed files beside it, $GITHUB_OUTPUT's lines, the log and the
// run's record.
const (
	OutFile          = "ci-filters.yaml"
	ComputedFile     = "ci-filters.computed.yaml"
	ComputedInputs   = "ci-filters.computed.yaml.inputs"
	GitHubOutputFile = "github-output"
	LogFile          = "generator.log"
	RunFile          = "run.json"
)

// environmentKeys are the variables ci-filters-generate.sh reads.
var environmentKeys = []string{"CI_FILTERS_BASE", "CI_FILTERS_LIMIT", "CI_FILTERS_BASE_COMPUTED"}

// GeneratorBlobs are the git blob hashes of the generator's three files in the tree it ran in.
type GeneratorBlobs struct {
	Generate string `json:"ci-filters-generate.sh"`
	Check    string `json:"check-ci-filters.sh"`
	Coverage string `json:"ci_filter_coverage.py"`
}

// Toolchain is what the generator ran with.
type Toolchain struct {
	Go     string `json:"go_version"`
	Bun    string `json:"bun_version"`
	Python string `json:"python3_version"`
	Runner string `json:"runner_image"`
}

// Need is the identity of the need a generator run answers, by which a selection resolves it:
// its kind, the repository, the recorded run and attempt it is for, the source-(4) candidate's
// input-set digest, and the tree and base it ran over.
type Need struct {
	Kind       string  `json:"kind"`
	Repository string  `json:"repository"`
	Run        *int64  `json:"run"`
	Attempt    *int    `json:"attempt"`
	InputSet   *string `json:"input_set"`
	Tree       string  `json:"tree"`
	Base       *string `json:"base"`
}

// The need kinds: the final head's own run, a candidate copy's run against its reversed base, a
// recorded run's execution tree, a source-(4) candidate's merged tree, a queue-created event with
// no counterpart evaluated on its own tree, and the two fixtures a test reads the generator's
// fail-open and partial FORCED shapes from.
const (
	NeedFinalHead       = "final_head"
	NeedCopy            = "copy"
	NeedRecorded        = "recorded_run"
	NeedCandidate       = "candidate"
	NeedNoCounterpart   = "no_counterpart"
	NeedFailOpenFixture = "fail_open_fixture"
	NeedForcedFixture   = "forced_fixture"
)

// RunRecord is a generator run's run.json, the members a selection reads. The file itself is
// kept whole beside it.
type RunRecord struct {
	TreeCommit     string             `json:"tree_commit"`
	TreeHash       string             `json:"tree_hash"`
	BaseCommit     *string            `json:"base_commit"`
	BaseTreeHash   *string            `json:"base_tree_hash"`
	BaseKind       string             `json:"base_kind"`
	GeneratorBlobs *GeneratorBlobs    `json:"generator_blobs"`
	Toolchain      *Toolchain         `json:"toolchain"`
	Environment    map[string]*string `json:"environment"`
	ExitStatus     *int               `json:"exit_status"`
	PrecisionLabel string             `json:"precision_label"`
	Seconds        *float64           `json:"seconds"`
	Need           *Need              `json:"need"`
}

var runMembers = []string{"tree_commit", "tree_hash", "base_commit", "base_tree_hash", "base_kind", "generator_blobs",
	"toolchain", "environment", "exit_status", "precision_label", "seconds", "need"}

// ParseRunRecord reads a run.json: every member the record has, each of them present (a null
// where the fixture contract allows one), and its own consistency (RunRecord.validate).
func ParseRunRecord(data []byte) (RunRecord, error) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(data, &members); err != nil {
		return RunRecord{}, fmt.Errorf("run.json: %w", err)
	}
	for _, name := range runMembers {
		if _, held := members[name]; !held {
			return RunRecord{}, fmt.Errorf("run.json lacks %s", name)
		}
	}
	var record RunRecord
	if err := json.Unmarshal(data, &record); err != nil {
		return RunRecord{}, fmt.Errorf("run.json: %w", err)
	}
	return record, record.validate()
}

func (r RunRecord) validate() error {
	if !isCommit(r.TreeCommit) || r.TreeHash == "" {
		return errors.New("run.json names no tree commit or tree hash")
	}
	if r.Need == nil || r.Need.Kind == "" || r.Need.Tree == "" {
		return errors.New("run.json names no need it answers")
	}
	switch r.PrecisionLabel {
	case Precise, Forced, FailOpen, Committed:
	case "":
		return errors.New("run.json has no precision label")
	default:
		return fmt.Errorf("run.json has the precision label %q, none of precise, forced, fail_open or committed", r.PrecisionLabel)
	}
	switch r.BaseKind {
	case BaseSelf:
		if r.BaseCommit == nil || *r.BaseCommit != r.TreeCommit || r.BaseTreeHash == nil || *r.BaseTreeHash != r.TreeHash {
			return errors.New("a self run's base is not its tree")
		}
	case BaseEvent:
		if r.BaseCommit == nil || !isCommit(*r.BaseCommit) || r.BaseTreeHash == nil {
			return errors.New("an event run names no base")
		}
		if *r.BaseCommit == r.TreeCommit {
			return errors.New("an event run's base is its own tree")
		}
	case BaseCommitted:
		if r.PrecisionLabel != Committed || r.BaseCommit != nil || r.GeneratorBlobs != nil || r.ExitStatus != nil || r.Seconds != nil {
			return errors.New("a committed filters file names a base, a generator, an exit status or a time")
		}
		return nil
	default:
		return fmt.Errorf("run.json has the base kind %q, none of self, event or committed", r.BaseKind)
	}
	if r.PrecisionLabel == Committed {
		return errors.New("a generator run is labelled committed")
	}
	if r.GeneratorBlobs == nil || r.Toolchain == nil || r.ExitStatus == nil || r.Environment == nil {
		return errors.New("a generator run lacks its generator blobs, toolchain, environment or exit status")
	}
	for _, key := range environmentKeys {
		if _, held := r.Environment[key]; !held {
			return fmt.Errorf("a generator run's environment lacks %s", key)
		}
	}
	return nil
}

// Identity is every value of a generator run that decides what it writes: the two trees, the
// generator's blobs, the toolchain and the environment. Two needs with one identity share a run;
// nothing else makes two runs the same.
func (r RunRecord) Identity() string {
	base := ""
	if r.BaseTreeHash != nil {
		base = *r.BaseTreeHash
	}
	values := []string{"tree=" + r.TreeHash, "base=" + base, "kind=" + r.BaseKind}
	if r.GeneratorBlobs != nil {
		values = append(values, "generate="+r.GeneratorBlobs.Generate, "check="+r.GeneratorBlobs.Check, "coverage="+r.GeneratorBlobs.Coverage)
	}
	if r.Toolchain != nil {
		values = append(values, "go="+r.Toolchain.Go, "bun="+r.Toolchain.Bun, "python3="+r.Toolchain.Python, "runner="+r.Toolchain.Runner)
	}
	for _, key := range environmentKeys {
		value, held := r.Environment[key]
		switch {
		case !held:
			values = append(values, key+" absent")
		case value == nil:
			values = append(values, key+" unset")
		default:
			values = append(values, key+"="+*value)
		}
	}
	return strings.Join(values, "\n")
}

// PlanRuns groups needs by the generator run each takes: needs of one identity share one run,
// in the order the first of them came.
func PlanRuns(needs []RunRecord) [][]int {
	var plan [][]int
	index := map[string]int{}
	for i, need := range needs {
		identity := need.Identity()
		at, held := index[identity]
		if !held {
			index[identity] = len(plan)
			plan = append(plan, []int{i})
			continue
		}
		plan[at] = append(plan[at], i)
	}
	return plan
}

// Entry is one generator run of the selection input, kept whole: its directory, its run.json's
// bytes, <out>, the computed filters and their inputs list, $GITHUB_OUTPUT's lines and the log.
// A committed filters file has only its record and <out>.
type Entry struct {
	Computed     *string  `json:"computed"`
	Directory    string   `json:"directory"`
	GitHubOutput []string `json:"github_output"`
	Inputs       *string  `json:"inputs"`
	Log          *string  `json:"log"`
	Out          string   `json:"out"`
	RunJSON      string   `json:"run_json"`
}

// SelectionInput is the selection input: every generator run a replay reads, by directory.
type SelectionInput struct {
	Entries       []Entry `json:"entries"`
	SchemaVersion int     `json:"schema_version"`
}

// Record is the entry's run.json, read.
func (e Entry) Record() (RunRecord, error) { return ParseRunRecord([]byte(e.RunJSON)) }

// validate holds an entry to its record: a generator run's label agrees with <out>'s first line
// and its files are all held; a committed file has none of them.
func (e Entry) validate() (RunRecord, error) {
	record, err := e.Record()
	if err != nil {
		return RunRecord{}, fmt.Errorf("%s: %w", e.Directory, err)
	}
	if record.PrecisionLabel == Committed {
		if e.Computed != nil || e.Inputs != nil || e.GitHubOutput != nil || e.Log != nil {
			return RunRecord{}, fmt.Errorf("%s: a committed filters file holds a generator's files", e.Directory)
		}
		if _, err := ParseFilters(e.Out, Committed); err != nil {
			return RunRecord{}, fmt.Errorf("%s: %w", e.Directory, err)
		}
		return record, nil
	}
	if e.Computed == nil || e.GitHubOutput == nil || e.Log == nil {
		return RunRecord{}, fmt.Errorf("%s: a generator run lacks its computed filters, $GITHUB_OUTPUT or log", e.Directory)
	}
	// The generator writes its inputs list only beside filters it computed: a fail-open run has none.
	if e.Inputs == nil && record.PrecisionLabel != FailOpen {
		return RunRecord{}, fmt.Errorf("%s: a %s generator run lacks its computed inputs list", e.Directory, record.PrecisionLabel)
	}
	if _, err := ParseFilters(e.Out, record.PrecisionLabel); err != nil {
		return RunRecord{}, fmt.Errorf("%s: %s is labelled %s: %w", e.Directory, OutFile, record.PrecisionLabel, err)
	}
	if _, err := ParseGitHubOutput(e.GitHubOutput); err != nil {
		return RunRecord{}, fmt.Errorf("%s: %w", e.Directory, err)
	}
	return record, nil
}

// Replayable refuses an entry a replay may not read: a fail-open run, which a replay runs again.
func (e Entry) Replayable() error {
	record, err := e.Record()
	if err != nil {
		return err
	}
	if record.PrecisionLabel == FailOpen {
		return fmt.Errorf("%s: a fail_open generator run is run again, never replayed", e.Directory)
	}
	return nil
}

// Filters is the entry's <out> as the paths filter reads it.
func (e Entry) Filters() (FilterFile, error) {
	record, err := e.Record()
	if err != nil {
		return FilterFile{}, err
	}
	return ParseFilters(e.Out, record.PrecisionLabel)
}

// Find is the entry that answers need, matched on every member the need names: no other
// candidate's run stands in for a missing one. A committed filters file answers a recorded
// run's need alone, since every other need is a generator run's.
func (in SelectionInput) Find(need Need) (*Entry, error) {
	for i := range in.Entries {
		record, err := in.Entries[i].Record()
		if err != nil {
			return nil, err
		}
		if record.Need == nil || !sameNeed(*record.Need, need) {
			continue
		}
		if record.PrecisionLabel == Committed && need.Kind != NeedRecorded {
			return nil, fmt.Errorf("%s holds a committed filters file, and a %s need takes a generator run", in.Entries[i].Directory, need.Kind)
		}
		return &in.Entries[i], nil
	}
	return nil, fmt.Errorf("no generator run answers the need %s", describeNeed(need))
}

func sameNeed(a, b Need) bool {
	same := func(x, y *string) bool { return x == nil && y == nil || x != nil && y != nil && *x == *y }
	sameInt := func(x, y *int64) bool { return x == nil && y == nil || x != nil && y != nil && *x == *y }
	sameAttempt := a.Attempt == nil && b.Attempt == nil || a.Attempt != nil && b.Attempt != nil && *a.Attempt == *b.Attempt
	return a.Kind == b.Kind && a.Repository == b.Repository && a.Tree == b.Tree && same(a.Base, b.Base) &&
		same(a.InputSet, b.InputSet) && sameInt(a.Run, b.Run) && sameAttempt
}

func describeNeed(n Need) string {
	parts := []string{n.Kind, n.Repository, "tree " + n.Tree}
	if n.Base != nil {
		parts = append(parts, "base "+*n.Base)
	}
	if n.Run != nil {
		parts = append(parts, fmt.Sprintf("run %d", *n.Run))
	}
	if n.Attempt != nil {
		parts = append(parts, fmt.Sprintf("attempt %d", *n.Attempt))
	}
	if n.InputSet != nil {
		parts = append(parts, "input set "+*n.InputSet)
	}
	return strings.Join(parts, ", ")
}

// BuildSelectionInput reads each generator run under dir, one directory holding a run.json
// apiece, in the order of their names, and refuses any it does not hold whole.
func BuildSelectionInput(dir string) (SelectionInput, error) {
	listing, err := os.ReadDir(dir)
	if err != nil {
		return SelectionInput{}, err
	}
	in := SelectionInput{SchemaVersion: InputVersion, Entries: []Entry{}}
	for _, item := range listing {
		if !item.IsDir() {
			continue
		}
		at := filepath.Join(dir, item.Name())
		runJSON, err := os.ReadFile(filepath.Join(at, RunFile))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return SelectionInput{}, err
		}
		out, err := os.ReadFile(filepath.Join(at, OutFile))
		if err != nil {
			return SelectionInput{}, fmt.Errorf("%s: %w", item.Name(), err)
		}
		entry := Entry{Directory: item.Name(), RunJSON: string(runJSON), Out: string(out)}
		optional := func(name string) (*string, error) {
			data, err := os.ReadFile(filepath.Join(at, name))
			if errors.Is(err, os.ErrNotExist) {
				return nil, nil
			}
			if err != nil {
				return nil, err
			}
			text := string(data)
			return &text, nil
		}
		if entry.Computed, err = optional(ComputedFile); err != nil {
			return SelectionInput{}, err
		}
		if entry.Inputs, err = optional(ComputedInputs); err != nil {
			return SelectionInput{}, err
		}
		if entry.Log, err = optional(LogFile); err != nil {
			return SelectionInput{}, err
		}
		output, err := optional(GitHubOutputFile)
		if err != nil {
			return SelectionInput{}, err
		}
		if output != nil {
			entry.GitHubOutput = strings.Split(strings.TrimSuffix(*output, "\n"), "\n")
			if *output == "" {
				entry.GitHubOutput = []string{}
			}
		}
		in.Entries = append(in.Entries, entry)
	}
	return in, in.validate()
}

func (in SelectionInput) validate() error {
	if in.SchemaVersion != InputVersion {
		return fmt.Errorf("selection input: schema_version %d, want %d", in.SchemaVersion, InputVersion)
	}
	if in.Entries == nil {
		return errors.New("selection input: no entries list")
	}
	if !slices.IsSortedFunc(in.Entries, func(a, b Entry) int { return strings.Compare(a.Directory, b.Directory) }) {
		return errors.New("selection input: entries are not in the order of their directories")
	}
	seen := map[string]string{}
	for i, entry := range in.Entries {
		if i > 0 && in.Entries[i-1].Directory == entry.Directory {
			return fmt.Errorf("selection input: two entries of %s", entry.Directory)
		}
		record, err := entry.validate()
		if err != nil {
			return fmt.Errorf("selection input: %w", err)
		}
		key := describeNeed(*record.Need)
		if other, held := seen[key]; held {
			return fmt.Errorf("selection input: %s and %s answer one need (%s)", other, entry.Directory, key)
		}
		seen[key] = entry.Directory
	}
	return nil
}

func encodeSelectionInput(in SelectionInput) ([]byte, error) {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(in); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// WriteSelectionInput writes in as strict, indented JSON through window.WriteFile's atomic
// replacement and answers its digest, the SHA-256 of its bytes (selection_input_digest).
func WriteSelectionInput(path string, in SelectionInput) (string, error) {
	if err := in.validate(); err != nil {
		return "", err
	}
	data, err := encodeSelectionInput(in)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	err = window.WriteFile("selection input", path, func(file io.Writer) error {
		_, err := file.Write(data)
		return err
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(sum[:]), nil
}

// ReadSelectionInput reads a selection input strictly: no member its schema lacks, nothing after
// it, every entry whole, and bytes that are exactly the ones WriteSelectionInput writes for it,
// so the file round-trips byte for byte.
func ReadSelectionInput(path string) (SelectionInput, string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return SelectionInput{}, "", err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var in SelectionInput
	if err := decoder.Decode(&in); err != nil {
		return SelectionInput{}, "", fmt.Errorf("selection input: %w", err)
	}
	if err := in.validate(); err != nil {
		return SelectionInput{}, "", err
	}
	again, err := encodeSelectionInput(in)
	if err != nil {
		return SelectionInput{}, "", err
	}
	if !bytes.Equal(again, data) {
		return SelectionInput{}, "", errors.New("selection input: the file is not the canonical encoding of its entries")
	}
	sum := sha256.Sum256(data)
	return in, hex.EncodeToString(sum[:]), nil
}

func isCommit(sha string) bool {
	if len(sha) != 40 {
		return false
	}
	for i := range len(sha) {
		c := sha[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
