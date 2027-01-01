package main

import (
	"cmp"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	recordedFormat = "legion-recorded/1"
	recordedGate   = "recorded:nats-stop"
	recordedLead   = time.Second
)

var recordedBuildInfo = func(path string) (*debug.BuildInfo, error) { return buildinfo.ReadFile(path) }

type recordedCite struct {
	File       string `json:"file,omitempty"`
	Line       int    `json:"line,omitempty"`
	Col        int    `json:"col,omitempty"`
	Symbol     string `json:"symbol,omitempty"`
	Artifact   string `json:"artifact,omitempty"`
	Pointer    string `json:"pointer,omitempty"`
	Name       string `json:"name,omitempty"`
	Open       string `json:"open,omitempty"`
	Candidates int    `json:"candidates,omitempty"`
}

type recordedSource struct {
	Kind     string `json:"kind"`
	Run      string `json:"run"`
	Evidence string `json:"evidence"`
	At       string `json:"at"`
}

type recordedGroupOut struct {
	Key   string `json:"key"`
	Words string `json:"words"`
}

type recordedEnds struct {
	From []recordedCite `json:"from"`
	To   []recordedCite `json:"to"`
}

type recordedDetail struct {
	Process    string   `json:"process"`
	PID        string   `json:"pid"`
	Phase      string   `json:"phase"`
	Event      string   `json:"event"`
	Count      int      `json:"count"`
	FirstS     float64  `json:"first_s"`
	LastS      float64  `json:"last_s"`
	PrecisionS float64  `json:"precision_s"`
	BeforeT0   int      `json:"before_t0"`
	Messages   []string `json:"messages"`
	Evidence   []string `json:"evidence"`
}

type recordedLine struct {
	ID         string            `json:"id"`
	Kind       string            `json:"kind"`
	Gates      []string          `json:"gates"`
	From       string            `json:"from"`
	To         string            `json:"to"`
	Name       string            `json:"name"`
	Words      string            `json:"words"`
	Coupling   *string           `json:"coupling"`
	Group      *recordedGroupOut `json:"group"`
	Ends       recordedEnds      `json:"ends"`
	Direction  string            `json:"direction"`
	Crosses    any               `json:"crosses"`
	ResolvedBy string            `json:"resolvedBy"`
	Sources    []recordedSource  `json:"sources"`
	StandIn    *string           `json:"standIn"`
	Recorded   recordedDetail    `json:"recorded"`
}

type recordedMark struct {
	UTC      string  `json:"utc"`
	S        float64 `json:"s"`
	Evidence string  `json:"evidence"`
	Says     string  `json:"says"`
}

type recordedTally struct {
	Phase   string `json:"phase"`
	Message string `json:"message"`
	Count   int    `json:"count"`
	First   string `json:"first"`
}

type recordedProcessOut struct {
	Log      string          `json:"log"`
	Binary   string          `json:"binary"`
	Program  string          `json:"program"`
	Build    string          `json:"build"`
	Started  string          `json:"started"`
	Lines    int             `json:"lines"`
	FirstS   float64         `json:"first_s"`
	LastS    float64         `json:"last_s"`
	CommitIn string          `json:"commit_in"`
	NotDrawn []recordedTally `json:"not_drawn"`
}

type recordedRun struct {
	What      string               `json:"what"`
	By        string               `json:"by"`
	At        string               `json:"at"`
	Record    string               `json:"record"`
	Commit    string               `json:"commit"`
	T0        recordedMark         `json:"t0"`
	Back      recordedMark         `json:"back"`
	End       recordedMark         `json:"end"`
	Windows   string               `json:"windows"`
	Processes []recordedProcessOut `json:"processes"`
	Driver    []recordedTally      `json:"driver_not_drawn"`
}

type recordedUnresolved struct {
	What     string `json:"what"`
	Why      string `json:"why"`
	Evidence string `json:"evidence,omitempty"`
}

type recordedGenerator struct {
	Command string            `json:"command"`
	Flags   map[string]any    `json:"flags"`
	Version string            `json:"version"`
	Kinds   map[string]string `json:"kinds_words_from"`
}

type recordedDoc struct {
	Format     string               `json:"format"`
	Run        recordedRun          `json:"run"`
	Lines      []recordedLine       `json:"lines"`
	Unresolved []recordedUnresolved `json:"unresolved"`
	Generator  recordedGenerator    `json:"generator"`
}

type recordedList []string

func (l *recordedList) String() string     { return strings.Join(*l, ",") }
func (l *recordedList) Set(v string) error { *l = append(*l, v); return nil }

type recordedOptions struct {
	Run       string
	Processes []string
	NATS      string
	Driver    string
	Started   string
	Record    string
	Placement []string
	Forbid    []string
	By        string
	Out       string
	Version   string
	Kinds     []recordedKind
	Gaps      []recordedGap
	EndMsgs   []string
}

func recordedMain(args []string) error {
	fs := flag.NewFlagSet("arch-connect recorded", flag.ContinueOnError)
	var o recordedOptions
	var procs, places, forbid recordedList
	var repo, revision string
	fs.StringVar(&o.Run, "run", "", "the run's directory; the run paths below are relative to it")
	fs.Var(&procs, "process", "a program's log and the binary that wrote it, <log>=<binary> (repeat)")
	fs.StringVar(&o.NATS, "nats", "", "the nats-server log")
	fs.StringVar(&o.Driver, "driver", "", "the test driver's JSON lines")
	fs.StringVar(&o.Started, "started", "", "the harness's start list")
	fs.StringVar(&o.Record, "record", "", "the run's record (JSON)")
	fs.StringVar(&repo, "repo", "", "a Git checkout of Legion")
	fs.StringVar(&revision, "revision", "", "the commit the run's binaries were built from")
	fs.Var(&places, "placement", "a placement file whose programs are listed when they did not run (repeat)")
	fs.Var(&forbid, "forbid", "text the output must not contain, such as a host name (repeat)")
	fs.StringVar(&o.By, "by", "", "who made the run")
	fs.StringVar(&o.Out, "out", "", "output JSON file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || o.Run == "" || len(procs) == 0 || o.NATS == "" || o.Driver == "" || o.Started == "" || o.Record == "" || repo == "" || revision == "" || o.By == "" || o.Out == "" {
		fs.Usage()
		return errors.New("arch-connect recorded: missing or extra arguments")
	}
	o.Processes, o.Placement, o.Forbid = procs, places, forbid
	o.Kinds, o.Gaps, o.EndMsgs = recordedKinds, recordedGaps, recordedEndMsgs
	repoAbs, err := filepath.Abs(repo)
	if err != nil {
		return err
	}
	commit, err := git(repoAbs, "rev-parse", "--verify", "--end-of-options", revision+"^{commit}")
	if err != nil {
		return err
	}
	src, err := os.MkdirTemp("", "recorded-source-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(src)
	if err := extract(repoAbs, src, commit); err != nil {
		return err
	}
	o.Version, err = git(".", "log", "-1", "--format=%H", "--", ".")
	if err != nil {
		return fmt.Errorf("locate generator version: %w", err)
	}
	if o.Version == "" {
		o.Version = "uncommitted"
	}
	if dirty, err := git(".", "status", "--porcelain", "--", "."); err != nil {
		return fmt.Errorf("locate generator version: %w", err)
	} else if dirty != "" {
		o.Version += " with uncommitted changes"
	}
	o.Forbid = append(o.Forbid, repoAbs, src)
	doc, err := recordedBuild(o, src, commit)
	if err != nil {
		return err
	}
	return recordedWrite(o.Out, doc, o.Forbid)
}

type recordedProc struct {
	Log      string
	Binary   string
	Program  string
	Main     string
	Module   recordedModule
	Entries  []recordedEntry
	Start    recordedStart
	CommitIn string
}

func (p recordedProc) alive(t time.Time) bool {
	last := p.Entries[len(p.Entries)-1]
	return !t.Before(p.Start.Time) && !t.After(last.Time.Add(last.Precision))
}

type recordedAcc struct {
	Proc    int
	Phase   string
	Kind    int
	Entries []recordedEntry
	Before  int
}

func recordedBuild(o recordedOptions, root, commit string) (recordedDoc, error) {
	var doc recordedDoc
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return doc, err
	}
	run, err := filepath.Abs(o.Run)
	if err != nil {
		return doc, err
	}
	o.Forbid = append(o.Forbid, run)
	at := func(rel string) string {
		if filepath.IsAbs(rel) {
			return rel
		}
		return filepath.Join(run, filepath.FromSlash(rel))
	}
	mods, err := recordedModules(root)
	if err != nil {
		return doc, err
	}

	nats, err := recordedReadNATSLog(at(o.NATS))
	if err != nil {
		return doc, fmt.Errorf("%s: %w", o.NATS, err)
	}
	t0, back, err := recordedNATSMarks(nats)
	if err != nil {
		return doc, fmt.Errorf("%s: %w", o.NATS, err)
	}
	record, recordSum, err := recordedReadRecord(at(o.Record))
	if err != nil {
		return doc, err
	}
	if err := recordedCheckRecord(record, t0.Time, back.Time, commit); err != nil {
		return doc, fmt.Errorf("%s: %w", filepath.Base(o.Record), err)
	}

	starts, err := recordedReadStarts(at(o.Started))
	if err != nil {
		return doc, fmt.Errorf("%s: %w", o.Started, err)
	}
	var procs []recordedProc
	for _, spec := range o.Processes {
		p, err := recordedCheckProcess(spec, run, mods, starts, commit)
		if err != nil {
			return doc, err
		}
		procs = append(procs, p)
	}

	end, err := recordedEnd(procs, back.Time, o.EndMsgs)
	if err != nil {
		return doc, err
	}
	driver, err := recordedReadDriver(at(o.Driver), o.Driver)
	if err != nil {
		return doc, err
	}

	accs, notDrawn, driverNotDrawn, err := recordedMatchAll(o.Kinds, procs, driver, t0.Time, back.Time, end.Time)
	if err != nil {
		return doc, err
	}
	wordsOf := make([]string, len(accs))
	var refusals []error
	for i, a := range accs {
		k, p := o.Kinds[a.Kind], procs[a.Proc]
		ctx := recordedCtx{T0: t0.Time, Start: p.Start, Started: o.Started, Before: a.Before}
		if c, ok := strings.CutPrefix(k.Code, "const:"); ok {
			for _, e := range a.Entries {
				if !strings.Contains(e.Msg, c) {
					refusals = append(refusals, fmt.Errorf("kind %s: %s does not contain the constant %q its code end is looked up by", k.Key, recordedEvidence(e), c))
				}
			}
		}
		if k.Source == "log" && (k.Name != "" || k.Words != "") {
			refusals = append(refusals, fmt.Errorf("kind %s: a log line's name and words are the log's own; a log kind gives no Name or Words", k.Key))
			continue
		}
		var words string
		var err error
		if k.Source == "log" {
			_, words = recordedLogWords(k, a.Entries, ctx)
		} else {
			words, err = recordedRender(k.Words, a.Entries, ctx)
		}
		if err != nil {
			refusals = append(refusals, fmt.Errorf("kind %s in %s: %w", k.Key, p.Log, err))
			continue
		}
		if a.Phase == recordedStop && a.Before > 0 {
			if k.AlsoBefore == "" {
				refusals = append(refusals, fmt.Errorf("kind %s in %s: %d of its lines came before NATS stopped (first %s:%d), and the kind has no words for that", k.Key, p.Log, a.Before, p.Log, recordedFirstBefore(o.Kinds, a.Kind, p, t0.Time)))
				continue
			}
			more, err := recordedRender(k.AlsoBefore, a.Entries, ctx)
			if err != nil {
				refusals = append(refusals, fmt.Errorf("kind %s in %s: %w", k.Key, p.Log, err))
				continue
			}
			words = recordedSentences(words, more)
		}
		wordsOf[i] = words
	}
	if err := errors.Join(refusals...); err != nil {
		return doc, err
	}

	sites := map[string]map[string][]recordedSite{}
	for _, p := range procs {
		if _, ok := sites[p.Program]; ok {
			continue
		}
		wanted := recordedWanted{Exact: map[string]bool{}, Members: map[string]bool{}}
		for _, a := range accs {
			if procs[a.Proc].Program != p.Program {
				continue
			}
			k := o.Kinds[a.Kind]
			if member, ok := strings.CutPrefix(k.Code, "answer:"); ok {
				wanted.Members[member] = true
				continue
			}
			for _, l := range recordedLookups(k, a.Entries) {
				for _, key := range l.Keys {
					if key.Prefix {
						wanted.Prefixes = append(wanted.Prefixes, key.Text)
					} else {
						wanted.Exact[key.Text] = true
					}
				}
			}
		}
		slices.Sort(wanted.Prefixes)
		wanted.Prefixes = slices.Compact(wanted.Prefixes)
		found, err := recordedCodeSites(root, p.Module, p.Main, wanted)
		if err != nil {
			return doc, fmt.Errorf("code of %s: %w", p.Program, err)
		}
		sites[p.Program] = found
	}

	runID := "nats-stop@" + t0.Time.Format(time.RFC3339Nano)
	t0Mark := recordedMark{UTC: t0.Time.Format(time.RFC3339Nano), S: 0, Evidence: fmt.Sprintf("%s:%d", o.NATS, t0.Line), Says: t0.Text}
	backMark := recordedMark{UTC: back.Time.Format(time.RFC3339Nano), S: recordedSeconds(back.Time, t0.Time), Evidence: fmt.Sprintf("%s:%d", o.NATS, back.Line), Says: back.Text}
	endMark := recordedMark{UTC: end.Time.Format(time.RFC3339Nano), S: recordedSeconds(end.Time, t0.Time), Evidence: fmt.Sprintf("%s:%d", end.File, end.Line), Says: end.Msg}
	groupWords := map[string]string{
		recordedStop: fmt.Sprintf("While NATS was stopped (from T+0.0 s to T+%.1f s)", backMark.S),
		recordedBack: fmt.Sprintf("After NATS came back (from T+%.1f s to T+%.1f s, when the run began to stop)", backMark.S, endMark.S),
	}
	fromCite := map[string]recordedCite{
		recordedStop: {Artifact: o.NATS, Line: t0.Line, Name: fmt.Sprintf("NATS stopped: nats-server logged %q at %s", t0.Text, t0Mark.UTC)},
		recordedBack: {Artifact: o.NATS, Line: back.Line, Name: fmt.Sprintf("NATS came back: nats-server logged %q at T+%.1f s", back.Text, backMark.S)},
	}

	var held []recordedUnresolved
	for i, a := range accs {
		k, p := o.Kinds[a.Kind], procs[a.Proc]
		words := wordsOf[i]
		label := "NATS stopped: "
		if a.Phase == recordedBack {
			label = "NATS back: "
		}
		ctx := recordedCtx{T0: t0.Time, Start: p.Start, Started: o.Started, Before: a.Before}
		name, err := recordedRender(k.Name, a.Entries, ctx)
		if k.Source == "log" {
			name, _ = recordedLogWords(k, a.Entries, ctx)
		}
		if err != nil {
			return doc, fmt.Errorf("kind %s: name: %w", k.Key, err)
		}
		first, last := a.Entries[0], a.Entries[len(a.Entries)-1]
		codeEnd, hold := recordedCodeEnd(k, a.Entries, sites[p.Program])
		if hold != "" {
			held = append(held, recordedUnresolved{What: label + name + " (" + p.Program + ", " + filepath.Base(p.Log) + ")",
				Why: "Held, not drawn: " + hold + ".", Evidence: recordedEvidence(first)})
			continue
		}
		sources := []recordedSource{{Kind: "recorded", Run: runID, Evidence: recordedEvidence(first), At: recordedAt(first, t0.Time)}}
		if len(a.Entries) > 1 {
			sources = append(sources, recordedSource{Kind: "recorded", Run: runID, Evidence: recordedEvidence(last), At: recordedAt(last, t0.Time)})
		}
		var evidence, messages []string
		precision := time.Duration(0)
		for _, e := range a.Entries {
			evidence = append(evidence, recordedEvidence(e))
			m := e.Msg
			if k.Source == "driver" {
				m, _ = e.field("probe")
			}
			if !slices.Contains(messages, m) {
				messages = append(messages, m)
			}
			precision = max(precision, e.Precision)
		}
		from, fromEnd, direction := "thing:nats", fromCite[a.Phase], "from NATS's stop or return to what the program did"
		how := fmt.Sprintf("Read from the run's raw logs by arch-connect recorded: the %d line%s of %s whose %s, %s; which program wrote the log is from %s's build information (main package, commit %s, not modified) and the harness's start list.",
			len(a.Entries), recordedPlural(len(a.Entries)), recordedSourceName(k, p, o.Driver), recordedMatchWords(k), strings.ToLower(groupWords[a.Phase][:1])+groupWords[a.Phase][1:], p.Binary, commit[:12])
		if k.Source == "driver" {
			direction = "from NATS's stop or return to what the program answered the test driver's polls"
			how = fmt.Sprintf("Read from the test driver's poll records by arch-connect recorded: the %d record%s of %s whose %s, %s; the program that answered is the process of %s that was running at each poll (%s's build information: main package, commit %s, not modified; the harness's start list).",
				len(a.Entries), recordedPlural(len(a.Entries)), recordedSourceName(k, p, o.Driver), recordedMatchWords(k), strings.ToLower(groupWords[a.Phase][:1])+groupWords[a.Phase][1:], p.Log, p.Binary, commit[:12])
		}
		doc.Lines = append(doc.Lines, recordedLine{
			ID:         strings.Join([]string{recordedGate, p.Program, filepath.Base(p.Log), a.Phase, k.Key}, "|"),
			Kind:       recordedGate,
			Gates:      []string{recordedGate},
			From:       from,
			To:         p.Program,
			Name:       label + name,
			Words:      words,
			Group:      &recordedGroupOut{Key: recordedGate + "|" + a.Phase, Words: groupWords[a.Phase]},
			Ends:       recordedEnds{From: []recordedCite{fromEnd}, To: codeEnd},
			Direction:  direction,
			ResolvedBy: how,
			Sources:    sources,
			Recorded: recordedDetail{
				Process: p.Log, PID: p.Start.PID, Phase: a.Phase, Event: k.Key, Count: len(a.Entries),
				FirstS: recordedSeconds(first.Time, t0.Time), LastS: recordedSeconds(last.Time, t0.Time), PrecisionS: precision.Seconds(),
				BeforeT0: a.Before, Messages: messages, Evidence: evidence,
			},
		})
	}

	unresolved, err := recordedEvalGaps(o, run, o.Gaps, procs, starts, driver, nats, record, t0.Time, end.Time)
	if err != nil {
		return doc, err
	}
	placed, err := recordedPlacements(o.Placement, procs, starts, o.Started)
	if err != nil {
		return doc, err
	}
	unresolved = append(unresolved, placed...)
	unresolved = append(unresolved, held...)

	var procOut []recordedProcessOut
	for i, p := range procs {
		first, last := p.Entries[0], p.Entries[len(p.Entries)-1]
		procOut = append(procOut, recordedProcessOut{
			Log: p.Log, Binary: p.Binary, Program: p.Program,
			Build:    fmt.Sprintf("main package %s, vcs.revision %s, vcs.modified false", strings.TrimPrefix(p.Program, "prog:"), commit),
			Started:  fmt.Sprintf("%s:%d (pid %s, %s)", o.Started, p.Start.Line, p.Start.PID, recordedAtTime(p.Start.Time, 0, t0.Time)),
			Lines:    len(p.Entries),
			FirstS:   recordedSeconds(first.Time, t0.Time),
			LastS:    recordedSeconds(last.Time, t0.Time),
			CommitIn: p.CommitIn,
			NotDrawn: notDrawn[i],
		})
	}
	flags := map[string]any{"run": "the run's directory", "process": o.Processes, "nats": o.NATS, "driver": o.Driver, "started": o.Started,
		"record": filepath.Base(o.Record), "repo": "a checkout of cybermonklabs/legion", "revision": commit, "by": o.By, "out": filepath.Base(o.Out)}
	if len(o.Placement) > 0 {
		var names []string
		for _, p := range o.Placement {
			data, err := os.ReadFile(p)
			if err != nil {
				return doc, err
			}
			sum := sha256.Sum256(data)
			names = append(names, fmt.Sprintf("%s (sha256 %s)", filepath.Base(p), hex.EncodeToString(sum[:])))
		}
		flags["placement"] = names
	}
	doc.Format = recordedFormat
	doc.Run = recordedRun{
		What:      fmt.Sprintf("NATS was stopped for %.1f s on a test deployment of Legion at %s, and each program's raw log was kept.", backMark.S, commit[:12]),
		By:        o.By,
		At:        t0Mark.UTC,
		Record:    fmt.Sprintf("%s (sha256 %s)", filepath.Base(o.Record), recordSum),
		Commit:    commit,
		T0:        t0Mark,
		Back:      backMark,
		End:       endMark,
		Windows:   fmt.Sprintf("T0 is the nats-server line %q of the server that stopped; NATS came back at the next server's %q. A program line is in the stop window when it may have happened between %s before T0 and the server's return (whole-second lines count by their whole second), and in the return window from then until the first line, in any program's log, saying the run began to stop.", t0.Text, back.Text, recordedLead),
		Processes: procOut,
		Driver:    driverNotDrawn,
	}
	doc.Unresolved = unresolved
	doc.Generator = recordedGenerator{Command: "arch-connect recorded", Flags: flags, Version: o.Version,
		Kinds: map[string]string{"words": "recordedKinds in cmd/arch-connect/recorded_kinds.go", "unresolved": "recordedGaps in cmd/arch-connect/recorded_kinds.go"}}
	return doc, nil
}

func recordedNATSMarks(lines []recordedNATSLine) (t0, back recordedNATSLine, err error) {
	for i, l := range lines {
		if l.Text != "Initiating Shutdown..." {
			continue
		}
		for j := i + 1; j < len(lines); j++ {
			if lines[j].Text != "Starting nats-server" {
				continue
			}
			for _, r := range lines[j+1:] {
				if r.PID == lines[j].PID && r.Text == "Server is ready" {
					return l, r, nil
				}
			}
			return t0, back, fmt.Errorf("the server started at line %d never logged that it was ready", lines[j].Line)
		}
	}
	return t0, back, errors.New("no server shutdown is followed by a server start")
}

func recordedReadRecord(path string) (map[string]any, string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	var record map[string]any
	if err := json.Unmarshal(data, &record); err != nil {
		return nil, "", fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	sum := sha256.Sum256(data)
	return record, hex.EncodeToString(sum[:]), nil
}

func recordedCheckRecord(record map[string]any, t0, back time.Time, commit string) error {
	for _, c := range []struct {
		key  string
		want time.Time
	}{{"T0", t0}, {"nats_back", back}} {
		obj, _ := record[c.key].(map[string]any)
		s, _ := obj["utc"].(string)
		got, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return fmt.Errorf("%s.utc is not a time: %q", c.key, s)
		}
		if !got.Equal(c.want) {
			return fmt.Errorf("%s.utc is %s, but the NATS log says %s", c.key, got.Format(time.RFC3339Nano), c.want.Format(time.RFC3339Nano))
		}
	}
	pin, _ := record["pin"].(string)
	if len(pin) < 7 || !strings.HasPrefix(commit, pin) {
		return fmt.Errorf("pin %q is not the commit %s", pin, commit)
	}
	return nil
}

func recordedCheckProcess(spec, run string, mods []recordedModule, starts []recordedStart, commit string) (recordedProc, error) {
	logName, binName, ok := strings.Cut(spec, "=")
	if !ok || logName == "" || binName == "" {
		return recordedProc{}, fmt.Errorf("--process %q: want <log>=<binary>", spec)
	}
	p := recordedProc{Log: logName, Binary: binName}
	binPath := filepath.Join(run, filepath.FromSlash(binName))
	info, err := recordedBuildInfo(binPath)
	if err != nil {
		return p, fmt.Errorf("%s: %w", binName, err)
	}
	settings := map[string]string{}
	for _, s := range info.Settings {
		settings[s.Key] = s.Value
	}
	if settings["vcs.revision"] != commit {
		return p, fmt.Errorf("%s was built from %q, not %s", binName, settings["vcs.revision"], commit)
	}
	if settings["vcs.modified"] != "false" {
		return p, fmt.Errorf("%s was built from a modified tree (vcs.modified %q)", binName, settings["vcs.modified"])
	}
	mod, ok := recordedModuleOf(mods, info.Path)
	if !ok || mod.Path != info.Main.Path {
		return p, fmt.Errorf("%s: its main package %s is not in a module of the source tree", binName, info.Path)
	}
	p.Main, p.Module = info.Path, mod
	p.Program = "prog:" + recordedRepoDir(mod, info.Path)

	p.Entries, err = recordedReadLog(filepath.Join(run, filepath.FromSlash(logName)), logName)
	if err != nil {
		return p, err
	}
	if len(p.Entries) == 0 {
		return p, fmt.Errorf("%s is empty", logName)
	}
	first, last := p.Entries[0], p.Entries[len(p.Entries)-1]
	var cand []recordedStart
	for _, s := range starts {
		if len(s.Command) > 0 && s.Command[0] == binPath && !s.Time.After(first.Time.Add(time.Second)) {
			if len(cand) == 0 || s.Time.After(cand[0].Time) {
				cand = []recordedStart{s}
			} else if s.Time.Equal(cand[0].Time) {
				cand = append(cand, s)
			}
		}
	}
	if len(cand) != 1 {
		return p, fmt.Errorf("%s: %d start records of %s at the latest time before its first line, want 1", logName, len(cand), binName)
	}
	p.Start = cand[0]
	if gap := first.Time.Sub(p.Start.Time); gap < -time.Second || gap > 5*time.Second {
		return p, fmt.Errorf("%s: its first line is %s after the start record at line %d", logName, gap, p.Start.Line)
	}
	for _, s := range starts {
		if len(s.Command) > 0 && s.Command[0] == binPath && s.Time.After(p.Start.Time) && !s.Time.After(last.Time.Add(last.Precision)) {
			return p, fmt.Errorf("%s: another process of %s started (start list line %d) before the log's last line", logName, binName, s.Line)
		}
	}
	for _, e := range p.Entries {
		if strings.Contains(e.Msg, commit) {
			p.CommitIn = recordedEvidence(e)
			break
		}
		for _, k := range slices.Sorted(func(yield func(string) bool) {
			for k := range e.Fields {
				if !yield(k) {
					return
				}
			}
		}) {
			if v, _ := e.field(k); strings.Contains(v, commit) {
				p.CommitIn = recordedEvidence(e)
				break
			}
		}
		if p.CommitIn != "" {
			break
		}
	}
	if p.CommitIn == "" {
		return p, fmt.Errorf("%s: no line names the commit %s", logName, commit)
	}
	return p, nil
}

func recordedEnd(procs []recordedProc, back time.Time, msgs []string) (recordedEntry, error) {
	var end recordedEntry
	for _, p := range procs {
		for _, e := range p.Entries {
			if !e.Time.Before(back) && slices.Contains(msgs, e.Msg) && (end.File == "" || e.Time.Before(end.Time)) {
				end = e
			}
		}
	}
	if end.File == "" {
		return end, errors.New("no program logged that the run began to stop after NATS came back")
	}
	return end, nil
}

func recordedPhaseOf(t time.Time, precision time.Duration, t0, back, end time.Time) (string, error) {
	late := t.Add(precision)
	switch {
	case !late.After(t0.Add(-recordedLead)):
		return "", nil
	case t.Before(back) && late.After(back), t.Before(end) && late.After(end):
		return "", fmt.Errorf("its time %s spans a window's edge", t.Format(time.DateTime))
	case t.Before(back):
		return recordedStop, nil
	case t.Before(end):
		return recordedBack, nil
	}
	return "", nil
}

func recordedWhere(e recordedEntry, where map[string]string) bool {
	for k, want := range where {
		if v, ok := e.field(k); !ok || v != want {
			return false
		}
	}
	return true
}

func recordedMatchLog(kinds []recordedKind, e recordedEntry, phase string) []int {
	var out []int
	for i, k := range kinds {
		if k.Source != "log" || !slices.Contains(k.Phases, phase) {
			continue
		}
		if !slices.Contains(k.Msgs, e.Msg) && (k.Prefix == "" || !strings.HasPrefix(e.Msg, k.Prefix)) {
			continue
		}
		if recordedWhere(e, k.Where) {
			out = append(out, i)
		}
	}
	return out
}

func recordedMatchDriver(kinds []recordedKind, e recordedEntry, phase, program string) []int {
	probe, _ := e.field("probe")
	var out []int
	for i, k := range kinds {
		if k.Source != "driver" || !slices.Contains(k.Phases, phase) || "prog:"+k.Program != program || !slices.Contains(k.Probes, probe) {
			continue
		}
		if recordedWhere(e, k.Where) {
			out = append(out, i)
		}
	}
	return out
}

func recordedMatchAll(kinds []recordedKind, procs []recordedProc, driver []recordedEntry, t0, back, end time.Time) ([]*recordedAcc, [][]recordedTally, []recordedTally, error) {
	byKey := map[string]*recordedAcc{}
	var order []*recordedAcc
	acc := func(proc int, phase string, kind int) *recordedAcc {
		key := fmt.Sprintf("%d|%s|%d", proc, phase, kind)
		if a, ok := byKey[key]; ok {
			return a
		}
		a := &recordedAcc{Proc: proc, Phase: phase, Kind: kind}
		byKey[key] = a
		order = append(order, a)
		return a
	}
	notDrawn := make([][]recordedTally, len(procs))
	tally := func(list *[]recordedTally, phase, msg string, e recordedEntry) {
		for i := range *list {
			if (*list)[i].Phase == phase && (*list)[i].Message == msg {
				(*list)[i].Count++
				return
			}
		}
		*list = append(*list, recordedTally{Phase: phase, Message: msg, Count: 1, First: recordedEvidence(e)})
	}
	before := map[string]int{}
	for pi, p := range procs {
		for _, e := range p.Entries {
			phase, err := recordedPhaseOf(e.Time, e.Precision, t0, back, end)
			if err != nil {
				return nil, nil, nil, fmt.Errorf("%s: %w", recordedEvidence(e), err)
			}
			if phase == "" {
				if e.Time.Before(t0) {
					for _, k := range recordedMatchLog(kinds, e, recordedStop) {
						before[fmt.Sprintf("%d|%d", pi, k)]++
					}
				}
				continue
			}
			ks := recordedMatchLog(kinds, e, phase)
			switch len(ks) {
			case 0:
				tally(&notDrawn[pi], phase, e.Msg, e)
			case 1:
				a := acc(pi, phase, ks[0])
				a.Entries = append(a.Entries, e)
			default:
				return nil, nil, nil, fmt.Errorf("%s matches more than one kind", recordedEvidence(e))
			}
		}
	}
	probeProgram := map[string]string{}
	for _, k := range kinds {
		for _, pr := range k.Probes {
			if have, ok := probeProgram[pr]; ok && have != "prog:"+k.Program {
				return nil, nil, nil, fmt.Errorf("probe %q is given to two programs", pr)
			}
			probeProgram[pr] = "prog:" + k.Program
		}
	}
	var driverNotDrawn []recordedTally
	for _, e := range driver {
		phase, err := recordedPhaseOf(e.Time, 0, t0, back, end)
		if err != nil || phase == "" {
			continue
		}
		probe, ok := e.field("probe")
		if !ok {
			kind, _ := e.field("kind")
			msg := "driver line of kind " + kind
			if what, ok := e.field("what"); ok {
				msg += ", " + what
			}
			tally(&driverNotDrawn, phase, msg, e)
			continue
		}
		program, ok := probeProgram[probe]
		if !ok {
			tally(&driverNotDrawn, phase, probe+": a probe of no program", e)
			continue
		}
		var alive []int
		for pi, p := range procs {
			if p.Program == program && p.alive(e.Time) {
				alive = append(alive, pi)
			}
		}
		switch len(alive) {
		case 0:
			tally(&driverNotDrawn, phase, probe+": no process of "+program+" was running", e)
			continue
		case 1:
		default:
			return nil, nil, nil, fmt.Errorf("%s: two processes of %s were running", recordedEvidence(e), program)
		}
		ks := recordedMatchDriver(kinds, e, phase, program)
		switch len(ks) {
		case 0:
			status, _ := e.field("status")
			tally(&notDrawn[alive[0]], phase, fmt.Sprintf("%s: status %s (driver)", probe, cmp.Or(status, "none")), e)
		case 1:
			a := acc(alive[0], phase, ks[0])
			a.Entries = append(a.Entries, e)
		default:
			return nil, nil, nil, fmt.Errorf("%s matches more than one kind", recordedEvidence(e))
		}
	}
	for _, a := range order {
		if a.Phase == recordedStop && kinds[a.Kind].Source == "log" {
			a.Before = before[fmt.Sprintf("%d|%d", a.Proc, a.Kind)]
		}
	}
	slices.SortStableFunc(order, func(a, b *recordedAcc) int {
		return cmp.Or(cmp.Compare(procs[a.Proc].Program, procs[b.Proc].Program), cmp.Compare(a.Proc, b.Proc),
			cmp.Compare(slices.Index([]string{recordedStop, recordedBack}, a.Phase), slices.Index([]string{recordedStop, recordedBack}, b.Phase)),
			cmp.Compare(a.Kind, b.Kind))
	})
	return order, notDrawn, driverNotDrawn, nil
}

func recordedFirstBefore(kinds []recordedKind, kind int, p recordedProc, t0 time.Time) int {
	for _, e := range p.Entries {
		if e.Time.Before(t0) && slices.Contains(recordedMatchLog(kinds, e, recordedStop), kind) {
			return e.Line
		}
	}
	return 0
}

type recordedLookup struct {
	Says string
	Keys []recordedKey
}

type recordedKey struct {
	Text   string
	Prefix bool
}

func recordedLookups(k recordedKind, entries []recordedEntry) []recordedLookup {
	var out []recordedLookup
	add := func(says string, keys ...recordedKey) {
		if says == "" || slices.ContainsFunc(out, func(l recordedLookup) bool { return l.Says == says }) {
			return
		}
		out = append(out, recordedLookup{Says: says, Keys: keys})
	}
	switch {
	case k.Code == "":
	case k.Code == "msg":
		for _, e := range entries {
			if e.Stdlog {
				add(e.Msg, recordedKey{Text: e.Msg}, recordedKey{Text: e.Msg + " ", Prefix: true})
			} else {
				add(e.Msg, recordedKey{Text: e.Msg})
			}
		}
	case strings.HasPrefix(k.Code, "const:"):
		c := strings.TrimPrefix(k.Code, "const:")
		add(c, recordedKey{Text: c})
	case strings.HasPrefix(k.Code, "answer:"):
		member := strings.TrimPrefix(k.Code, "answer:")
		if !slices.ContainsFunc(entries, func(e recordedEntry) bool { return e.Fields["body."+member] != nil }) {
			break
		}
		for _, e := range entries {
			switch v := e.Fields["body."+member].(type) {
			case nil:
				if e.Fields["body.cut"] == true {
					add(fmt.Sprintf("%s (in a body cut before it)", member), recordedKey{Text: recordedAnswerKey(member, "")})
				}
			case string:
				add(fmt.Sprintf("%s:%q", member, v), recordedKey{Text: recordedAnswerKey(member, v)})
			default:
				add(member, recordedKey{Text: recordedAnswerKey(member, "")})
			}
		}
	default:
		for _, e := range entries {
			v, _ := e.field(k.Code)
			add(v, recordedKey{Text: v})
		}
	}
	return out
}

const recordedSiteNotResolved = "the log shows this; the code line is not resolved"

func recordedCodeEnd(k recordedKind, entries []recordedEntry, sites map[string][]recordedSite) ([]recordedCite, string) {
	if k.Code == "" {
		return []recordedCite{{Name: "open: " + k.Open}}, ""
	}
	lookups := recordedLookups(k, entries)
	if strings.HasPrefix(k.Code, "answer:") && len(lookups) == 0 {
		return nil, fmt.Sprintf("no answer the test driver recorded has the member %q, so no code that writes it can be looked up", strings.TrimPrefix(k.Code, "answer:"))
	}
	var out []recordedCite
	candidates := map[recordedSite]bool{}
	for _, l := range lookups {
		found := false
		for _, key := range l.Keys {
			for _, s := range sites[key.Text] {
				found = true
				if !candidates[s] {
					candidates[s] = true
					out = append(out, s.cite())
				}
			}
		}
		if !found {
			if strings.HasPrefix(k.Code, "answer:") {
				return nil, fmt.Sprintf("no literal in the packages the program links writes the answer member %s", l.Says)
			}
			out = append(out, recordedCite{Name: fmt.Sprintf("open: no call in the packages the program links has an argument that carries %q", l.Says)})
		}
	}
	if len(candidates) > 1 {
		return []recordedCite{{Name: "open: " + recordedSiteNotResolved, Open: "several candidates", Candidates: len(candidates)}}, ""
	}
	return out, ""
}

func recordedEvalGaps(o recordedOptions, run string, gaps []recordedGap, procs []recordedProc, starts []recordedStart, driver []recordedEntry, nats []recordedNATSLine, record map[string]any, t0, end time.Time) ([]recordedUnresolved, error) {
	var out []recordedUnresolved
	natsFirst := nats[0].Time
	for _, g := range gaps {
		var ev string
		switch g.Find {
		case "started":
			for _, s := range starts {
				if s.Time.Before(natsFirst.Add(-time.Second)) || s.Time.After(end) {
					continue
				}
				if slices.ContainsFunc(s.Command, func(w string) bool { return strings.HasSuffix(w, g.Contains) }) {
					ev = fmt.Sprintf("%s:%d", o.Started, s.Line)
					break
				}
			}
		case "restart":
			var seen []recordedProc
			for _, p := range procs {
				if p.Program == "prog:"+g.Contains {
					seen = append(seen, p)
				}
			}
			if len(seen) >= 2 {
				slices.SortFunc(seen, func(a, b recordedProc) int { return a.Start.Time.Compare(b.Start.Time) })
				ev = fmt.Sprintf("%s:%d", o.Started, seen[1].Start.Line)
			}
		case "log":
			for _, p := range procs {
				if !strings.HasSuffix(p.Log, g.File) {
					continue
				}
				for _, e := range p.Entries {
					if e.Msg != g.Msg || g.Before && !e.Time.Before(t0) {
						continue
					}
					if v, _ := e.field(g.Field); g.Field != "" && !strings.Contains(v, g.Contains) {
						continue
					}
					ev = recordedEvidence(e)
					break
				}
				if ev != "" {
					break
				}
			}
		case "driver":
			for _, e := range driver {
				if v, _ := e.field(g.Field); v == g.Contains {
					ev = recordedEvidence(e)
					break
				}
			}
		case "file":
			rel := filepath.ToSlash(filepath.Join(filepath.Dir(o.Driver), g.File))
			if st, err := os.Stat(filepath.Join(run, filepath.FromSlash(rel))); err == nil && st.Mode().IsRegular() {
				ev = rel
			}
		case "record":
			if _, ok := record[g.Field]; ok {
				ev = fmt.Sprintf("%s, key %s", filepath.Base(o.Record), g.Field)
			}
		case "nats":
			for _, l := range nats {
				if !l.Time.Before(t0) && strings.HasPrefix(strings.TrimSpace(l.Text), g.Contains) {
					ev = fmt.Sprintf("%s:%d", o.NATS, l.Line)
					break
				}
			}
		default:
			return nil, fmt.Errorf("gap %q: unknown find %q", g.What, g.Find)
		}
		if ev == "" {
			return nil, fmt.Errorf("gap %q: the run has no evidence for it (find %s)", g.What, g.Find)
		}
		out = append(out, recordedUnresolved{What: g.What, Why: g.Why, Evidence: ev})
	}
	return out, nil
}

func recordedPlacements(files []string, procs []recordedProc, starts []recordedStart, startedName string) ([]recordedUnresolved, error) {
	if len(files) == 0 {
		return nil, nil
	}
	listed := map[string]bool{}
	var out []recordedUnresolved
	ran := map[string]bool{}
	for _, p := range procs {
		ran[p.Program] = true
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		var pl struct {
			Programs []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"programs"`
		}
		if err := json.Unmarshal(data, &pl); err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Base(f), err)
		}
		if len(pl.Programs) == 0 {
			return nil, fmt.Errorf("%s lists no programs", filepath.Base(f))
		}
		for _, p := range pl.Programs {
			if listed[p.ID] {
				continue
			}
			listed[p.ID] = true
			if ran[p.ID] {
				continue
			}
			if s, ok := recordedStartOf(p.ID, starts); ok {
				return nil, fmt.Errorf("%s: the harness started %s (%s:%d), but no log of it was given", filepath.Base(f), p.ID, startedName, s.Line)
			}
			what := p.Name
			if what == "" {
				what = p.ID
			} else if p.ID != "prog:"+p.Name {
				what += " (" + p.ID + ")"
			}
			out = append(out, recordedUnresolved{What: what,
				Why:      "The harness did not start this production program and the run has no log of it, so what it does while NATS is stopped is not shown.",
				Evidence: filepath.Base(f) + "; " + startedName + " (no line starts it)"})
		}
	}
	for id := range ran {
		if !listed[id] {
			return nil, fmt.Errorf("%s ran, but no placement file lists it as a production program", id)
		}
	}
	slices.SortFunc(out, func(a, b recordedUnresolved) int { return strings.Compare(a.What, b.What) })
	return out, nil
}

func recordedStartOf(id string, starts []recordedStart) (recordedStart, bool) {
	name := strings.TrimPrefix(id, "prog:")
	bin, words := path.Base(name), []string(nil)
	if !strings.Contains(name, "/") {
		fields := strings.Fields(name)
		if len(fields) == 0 {
			return recordedStart{}, false
		}
		bin, words = fields[0], fields[1:]
	}
	for _, s := range starts {
		if len(s.Command) == 0 || path.Base(s.Command[0]) != bin || len(s.Command) < 1+len(words) {
			continue
		}
		if slices.Equal(s.Command[1:1+len(words)], words) {
			return s, true
		}
	}
	return recordedStart{}, false
}

type recordedCtx struct {
	T0      time.Time
	Start   recordedStart
	Started string
	Before  int
}

func recordedRender(tmpl string, entries []recordedEntry, ctx recordedCtx) (string, error) {
	var b strings.Builder
	whole := false
	for {
		open := strings.IndexByte(tmpl, '{')
		if open < 0 {
			b.WriteString(tmpl)
			break
		}
		closeAt := strings.IndexByte(tmpl[open:], '}')
		if closeAt < 0 {
			return "", fmt.Errorf("unclosed placeholder in %q", tmpl)
		}
		b.WriteString(tmpl[:open])
		ph := tmpl[open+1 : open+closeAt]
		v, err := recordedPlaceholder(ph, entries, ctx)
		if err != nil {
			return "", err
		}
		b.WriteString(v)
		if n := len(entries); n > 0 {
			switch ph {
			case "first":
				whole = whole || entries[0].Precision > 0
			case "last":
				whole = whole || entries[n-1].Precision > 0
			case "span":
				whole = whole || entries[0].Precision > 0 || entries[n-1].Precision > 0
			}
		}
		tmpl = tmpl[open+closeAt+1:]
	}
	if whole {
		return recordedSentences(b.String(), "The log gives these times to the whole second."), nil
	}
	return b.String(), nil
}

func recordedSentences(words, sentence string) string {
	if strings.HasSuffix(words, ".") {
		return words + " " + sentence
	}
	return words + ". " + sentence
}

func recordedPlaceholder(ph string, entries []recordedEntry, ctx recordedCtx) (string, error) {
	n := len(entries)
	op, arg, _ := strings.Cut(ph, ":")
	key, def, hasDef := strings.Cut(arg, "|")
	missing := func() (string, error) {
		if hasDef {
			return def, nil
		}
		return "", fmt.Errorf("{%s}: no line has %s", ph, key)
	}
	switch op {
	case "count":
		return strconv.Itoa(n), nil
	case "times":
		if n == 1 {
			return "once", nil
		}
		return strconv.Itoa(n) + " times", nil
	case "s":
		return recordedPlural(n), nil
	case "first":
		return recordedWhen(entries[0], ctx.T0), nil
	case "last":
		return recordedWhen(entries[n-1], ctx.T0), nil
	case "span":
		if n == 1 {
			return recordedWhen(entries[0], ctx.T0), nil
		}
		first, last := entries[0], entries[n-1]
		from := recordedAtTime(first.Time, 0, ctx.T0)
		to := recordedAtTime(last.Time.Add(last.Precision), 0, ctx.T0)
		if from == to {
			return "at " + from, nil
		}
		return "from " + from + " to " + to, nil
	case "n":
		if n == 1 {
			return "1 " + key, nil
		}
		if !hasDef {
			return "", fmt.Errorf("{%s}: want n:<one>|<many>", ph)
		}
		return strconv.Itoa(n) + " " + def, nil
	case "t0":
		return ctx.T0.Format(time.RFC3339Nano), nil
	case "before":
		return strconv.Itoa(ctx.Before), nil
	case "started":
		return fmt.Sprintf("%s (pid %s, start list line %d)", recordedWhen(recordedEntry{Time: ctx.Start.Time}, ctx.T0), ctx.Start.PID, ctx.Start.Line), nil
	case "field", "firstword":
		var vals []string
		for _, e := range entries {
			v, ok := e.field(key)
			if !ok {
				continue
			}
			if op == "firstword" {
				v, _, _ = strings.Cut(v, " ")
			}
			if !slices.Contains(vals, v) {
				vals = append(vals, v)
			}
		}
		if len(vals) == 0 {
			return missing()
		}
		if recordedHoldsID(vals) {
			return recordedIDCount(key, len(vals)), nil
		}
		return recordedJoin(vals), nil
	case "firstv":
		for _, e := range entries {
			if v, ok := e.field(key); ok {
				return v, nil
			}
		}
		return missing()
	case "max":
		best, found := math.Inf(-1), false
		for _, e := range entries {
			v, _ := e.field(key)
			if f, err := strconv.ParseFloat(v, 64); err == nil {
				best, found = math.Max(best, f), true
			}
		}
		if !found {
			return missing()
		}
		return strconv.FormatFloat(best, 'f', -1, 64), nil
	case "over":
		field, limit, ok := strings.Cut(arg, ":")
		lim, err := strconv.ParseFloat(limit, 64)
		if !ok || err != nil {
			return "", fmt.Errorf("{%s}: want over:<field>:<number>", ph)
		}
		count := 0
		for _, e := range entries {
			v, _ := e.field(field)
			if f, err := strconv.ParseFloat(v, 64); err == nil && f > lim {
				count++
			}
		}
		return strconv.Itoa(count), nil
	case "answers":
		var vals []string
		counts := map[string]int{}
		none := 0
		for _, e := range entries {
			v, ok := e.field(key)
			if !ok || v == "" {
				none++
				continue
			}
			if counts[v] == 0 {
				vals = append(vals, v)
			}
			counts[v]++
		}
		switch {
		case len(vals) == 0 && n == 1:
			return "it got no answer", nil
		case len(vals) == 0:
			return "none got an answer", nil
		}
		var parts []string
		for _, v := range vals {
			parts = append(parts, fmt.Sprintf("%s ×%d", v, counts[v]))
		}
		s := "answered with HTTP status " + recordedJoin(parts)
		if none > 0 {
			s += fmt.Sprintf("; %d got no answer", none)
		}
		return s, nil
	case "tally":
		var vals []string
		counts := map[string]int{}
		cut := 0
		for _, e := range entries {
			v, ok := e.field(key)
			if !ok && strings.HasPrefix(key, "body.") && e.Fields["body.cut"] == true {
				cut++
				continue
			}
			if !ok {
				if !hasDef {
					return "", fmt.Errorf("{%s}: %s has no %s", ph, recordedEvidence(e), key)
				}
				v = def
			}
			if counts[v] == 0 {
				vals = append(vals, v)
			}
			counts[v]++
		}
		var parts []string
		for _, v := range vals {
			parts = append(parts, fmt.Sprintf("%s ×%d", v, counts[v]))
		}
		s := recordedJoin(parts)
		if recordedHoldsID(vals) {
			s = recordedIDCount(key, len(vals))
		}
		if cut > 0 {
			cutWords := fmt.Sprintf("%d bodies cut before the field", cut)
			if cut == 1 {
				cutWords = "1 body cut before the field"
			}
			s = strings.TrimPrefix(s+", "+cutWords, ", ")
		}
		return s, nil
	}
	return "", fmt.Errorf("unknown placeholder {%s}", ph)
}

func recordedJoin(vals []string) string {
	if len(vals) > 6 {
		return strings.Join(vals[:6], ", ") + fmt.Sprintf(" and %d more", len(vals)-6)
	}
	return strings.Join(vals, ", ")
}

func recordedLogWords(k recordedKind, entries []recordedEntry, ctx recordedCtx) (name, words string) {
	var msgs []string
	counts := map[string]int{}
	for _, e := range entries {
		if counts[e.Msg] == 0 {
			msgs = append(msgs, e.Msg)
		}
		counts[e.Msg]++
	}
	n := len(entries)
	quoted := recordedQuote(msgs)
	name = recordedJoinWith(quoted, " / ")
	if k.Prefix != "" && len(msgs) > 1 {
		name = strconv.Quote(k.Prefix+" …") + " (" + strconv.Itoa(len(msgs)) + " messages)"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "logged %d line%s", n, recordedPlural(n))
	if len(msgs) == 1 {
		b.WriteString(" " + quoted[0])
	} else {
		var parts []string
		for i, m := range msgs {
			parts = append(parts, fmt.Sprintf("%d %s", counts[m], quoted[i]))
		}
		b.WriteString(": " + recordedJoin(parts))
	}
	var fields []string
	for _, spec := range recordedLogFields(k) {
		if s := recordedFieldWords(spec, entries); s != "" {
			fields = append(fields, s)
		}
	}
	if len(fields) > 0 {
		b.WriteString(" (" + strings.Join(fields, "; ") + ")")
	}
	span, _ := recordedPlaceholder("span", entries, ctx)
	b.WriteString(", " + span)
	words = b.String()
	if entries[0].Precision > 0 || entries[n-1].Precision > 0 {
		words = recordedSentences(words, "The log gives these times to the whole second.")
	}
	return name, words
}

func recordedLogFields(k recordedKind) []string {
	var out []string
	for key := range k.Where {
		out = append(out, key)
	}
	slices.Sort(out)
	for _, f := range append([]string{"error"}, k.Fields...) {
		key, _ := strings.CutSuffix(f, ":first")
		if !slices.ContainsFunc(out, func(o string) bool { o, _ = strings.CutSuffix(o, ":first"); return o == key }) {
			out = append(out, f)
		}
	}
	return out
}

func recordedFieldWords(spec string, entries []recordedEntry) string {
	key, firstWord := strings.CutSuffix(spec, ":first")
	label := key
	if firstWord {
		label += " (first word)"
	}
	var vals []string
	counts := map[string]int{}
	without := 0
	for _, e := range entries {
		raw, has := e.Fields[key]
		v, ok := recordedValue(raw)
		if !has || !ok || v == "" {
			without++
			continue
		}
		if _, isString := raw.(string); isString {
			if firstWord {
				v, _, _ = strings.Cut(v, " ")
			}
			v = strconv.Quote(v)
		}
		if counts[v] == 0 {
			vals = append(vals, v)
		}
		counts[v]++
	}
	if len(vals) == 0 {
		return ""
	}
	k, rest, _ := strings.Cut(label, " ")
	if rest != "" {
		rest = " " + rest
	}
	var s string
	switch {
	case recordedHoldsID(vals):
		s = recordedIDCount(k, len(vals))
	case len(vals) == 1:
		s = label + " " + vals[0]
	default:
		var parts []string
		for _, v := range vals {
			parts = append(parts, fmt.Sprintf("%s ×%d", v, counts[v]))
		}
		s = fmt.Sprintf("%d %s values%s: %s", len(vals), k, rest, recordedJoin(parts))
	}
	if without > 0 {
		s += fmt.Sprintf(", not in %d line%s", without, recordedPlural(without))
	}
	return s
}

func recordedJoinWith(vals []string, sep string) string {
	if len(vals) > 6 {
		return strings.Join(vals[:6], sep) + fmt.Sprintf(" and %d more", len(vals)-6)
	}
	return strings.Join(vals, sep)
}

func recordedPlural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func recordedSeconds(t, t0 time.Time) float64 {
	s := math.Round(t.Sub(t0).Seconds()*1000) / 1000
	if s == 0 {
		return 0
	}
	return s
}

func recordedTenths(s float64) string {
	r := math.Round(s*10) / 10
	if r == 0 {
		r = 0
	}
	return fmt.Sprintf("%+.1f", r)
}

func recordedAtTime(t time.Time, precision time.Duration, t0 time.Time) string {
	s := t.Sub(t0).Seconds()
	if precision == 0 {
		return "T" + recordedTenths(s) + " s"
	}
	return "T" + recordedTenths(s) + " s to T" + recordedTenths(s+precision.Seconds()) + " s"
}

func recordedAt(e recordedEntry, t0 time.Time) string {
	return recordedAtTime(e.Time, e.Precision, t0)
}

func recordedWhen(e recordedEntry, t0 time.Time) string {
	if e.Precision == 0 {
		return "at " + recordedAtTime(e.Time, 0, t0)
	}
	return "between " + recordedAtTime(e.Time, 0, t0) + " and " + recordedAtTime(e.Time.Add(e.Precision), 0, t0)
}

func recordedEvidence(e recordedEntry) string {
	return fmt.Sprintf("%s:%d", e.File, e.Line)
}

func recordedSourceName(k recordedKind, p recordedProc, driver string) string {
	if k.Source == "driver" {
		return driver + " (the test driver's polls of " + p.Program + " while the process of " + p.Log + " ran)"
	}
	return p.Log
}

func recordedMatchWords(k recordedKind) string {
	var w string
	switch {
	case k.Source == "driver":
		w = "probe is " + strings.Join(k.Probes, " or ")
	case k.Prefix != "":
		w = fmt.Sprintf("message starts %q", k.Prefix)
	default:
		w = "message is " + strings.Join(recordedQuote(k.Msgs), " or ")
	}
	var keys []string
	for key := range k.Where {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		w += fmt.Sprintf(" and %s is %q", key, k.Where[key])
	}
	return w
}

func recordedQuote(s []string) []string {
	var out []string
	for _, x := range s {
		out = append(out, strconv.Quote(x))
	}
	return out
}

func recordedWrite(path string, doc recordedDoc, forbid []string) error {
	var buf strings.Builder
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(doc); err != nil {
		return err
	}
	text := buf.String()
	if err := recordedCheckText(text, forbid); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".arch-connect-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0644); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.WriteString(text); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func recordedCheckText(text string, forbid []string) error {
	for _, bad := range append([]string{"/mnt/", "/home/", "sjawhar"}, forbid...) {
		if bad != "" && strings.Contains(text, bad) {
			return fmt.Errorf("the output would contain %q", bad)
		}
	}
	if id := recordedIDPattern.FindString(text); id != "" {
		return fmt.Errorf("the output would contain an id (%s…): a page may not show session or agent ids", id[:8])
	}
	for i := 0; ; {
		j := strings.Index(text[i:], "INFRA-")
		if j < 0 {
			return nil
		}
		i += j + len("INFRA-")
		if i < len(text) && text[i] >= '0' && text[i] <= '9' {
			return errors.New("the output would contain a private issue key (INFRA- and a number)")
		}
	}
}

var recordedIDPattern = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)

func recordedHoldsID(vals []string) bool {
	return slices.ContainsFunc(vals, recordedIDPattern.MatchString)
}

func recordedIDCount(key string, n int) string {
	return fmt.Sprintf("%d %s value%s, not shown: a value holds an id", n, key, recordedPlural(n))
}
