package daemon

// The reads the wake pacing driver's first-start case (wake_pacing_first_start_live_test.go) makes,
// kept apart from the live run so the package's ordinary build tests them: each project's settings
// copy loaded through the daemon's own config loader, what an old daemon's boot left owed at its
// stop, that inventory joined to a new boot's wakes, and the busiest minute of a list of moments.

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/config"
)

const wakePluginRestored = "wake: restored a held catch-up into the pacing"
const wakePluginRan = "supervise: wake ran"

// wakeFirstStartParked and wakeFirstStartDropped begin the lines of a launch that joins the wake
// pacing to wait for its turn and of a waiting launch the daemon drops (supervise's wakeQueued and
// dropLoggedWake); each line goes on to say why.
const (
	wakeFirstStartParked  = "supervise: this launch waits for its turn in the wake pacing"
	wakeFirstStartDropped = "supervise: the launch waiting for its turn in the wake pacing was dropped"
)

// wakeFirstStartSettingsEnv names the directory of the settings copies the first-start case reads:
// SOURCE, and the rendered legion.yaml of each project of wakeFirstStartProjects, named
// <token>-legion.yaml. A copy holds a deployment's private names, so the directory is a private
// input of the run, and nothing of it is kept in the repository.
const wakeFirstStartSettingsEnv = "LEGION_E2E_WAKE_SETTINGS_DIR"

// wakeFirstStartProjects are the four projects whose first daemon start the case measures, by the
// token each copy's file is named for and the project its `project:` names.
var wakeFirstStartProjects = []struct{ token, project string }{
	{"infra", "INFRA"}, {"bet", "BET"}, {"ossv", "OSSV"}, {"linux", "LINUX"},
}

// wakeFirstStartLoaded are the top-level keys of a copy that the case reads through
// config.LoadForValidation, in a document of their own beside a project, a state directory and a
// database: the wake pacing's two keys and the other keys a first start reads. A key the copy
// leaves out stays out of that document, so the build under test decides its value.
var wakeFirstStartLoaded = []string{
	"worker_wakes_per_minute", "worker_wake_burst", "admission_cap", "admission_p0_bound",
	"worker_boot_timeout_seconds", "launch_failure_limit", "controller_session_max_age_hours",
	"pod_update_max_open_rounds", "pod_update_rounds_per_minute", "pod_update_grace_minutes",
	"production_check_hours",
}

// wakeFirstStartSettings is one project's settings copy as the case reads it: the file and its
// SHA-256, the lines of SOURCE that name no file, the project, the document the loader read, each
// key the case applies as the copy writes it, the loaded keys the copy leaves out, what the copy
// says that the rig keeps its own value for, and every other top-level key by name alone, since
// the rig keeps its own value for each.
type wakeFirstStartSettings struct {
	Token     string                  `json:"token"`
	File      string                  `json:"file"`
	SHA256    string                  `json:"sha256"`
	Source    []string                `json:"source"`
	Project   string                  `json:"project"`
	Document  string                  `json:"document"`
	Applied   map[string]any          `json:"applied"`
	Absent    []string                `json:"absent"`
	Kept      map[string]any          `json:"kept"`
	RigBound  []string                `json:"rigBound"`
	Effective wakeFirstStartEffective `json:"effective"`
}

// wakeFirstStartEffective is what a copy sets for a first start, as the build under test settles
// it: the loader's values for wakeFirstStartLoaded, and `controller`, which the loader reads only
// beside keys the rig keeps its own of, read as YAML. Durations are their text.
type wakeFirstStartEffective struct {
	Rate                     int                     `json:"rate"`
	Burst                    int                     `json:"burst"`
	AdmissionCap             int                     `json:"admissionCap"`
	AdmissionP0Bound         *int                    `json:"admissionP0Bound"`
	WorkerBootTimeout        string                  `json:"workerBootTimeout"`
	LaunchFailureLimit       int                     `json:"launchFailureLimit"`
	ControllerSessionMaxAge  string                  `json:"controllerSessionMaxAge"`
	PodUpdateMaxOpenRounds   *int                    `json:"podUpdateMaxOpenRounds"`
	PodUpdateRoundsPerMinute *int                    `json:"podUpdateRoundsPerMinute"`
	PodUpdateGrace           string                  `json:"podUpdateGrace"`
	ProductionCheckBound     string                  `json:"productionCheckBound"`
	ControllerLaunch         config.ControllerLaunch `json:"controller"`
	loaded                   config.Config
}

// apply sets on cfg what the copy says of a first start: the wake pacing's rate and burst, the
// admission cap and P0 bound, the boot timeout, the launch failure limit, the controller session
// age, the pod update bounds, the production check bound and who launches the controller. Every
// other setting stays the rig's.
func (e wakeFirstStartEffective) apply(cfg *config.Config) {
	cfg.WorkerWakesPerMinute, cfg.WorkerWakeBurst = e.loaded.WorkerWakesPerMinute, e.loaded.WorkerWakeBurst
	cfg.AdmissionCap, cfg.AdmissionP0Bound = e.loaded.AdmissionCap, e.loaded.AdmissionP0Bound
	cfg.WorkerBootTimeout, cfg.LaunchFailureLimit = e.loaded.WorkerBootTimeout, e.loaded.LaunchFailureLimit
	cfg.ControllerSessionMaxAge = e.loaded.ControllerSessionMaxAge
	cfg.PodUpdateMaxOpenRounds, cfg.PodUpdateRoundsPerMinute = e.loaded.PodUpdateMaxOpenRounds, e.loaded.PodUpdateRoundsPerMinute
	cfg.PodUpdateGrace, cfg.ProductionCheckBound = e.loaded.PodUpdateGrace, e.loaded.ProductionCheckBound
	cfg.ControllerLaunch = e.ControllerLaunch
}

// wakeFirstStartReadSettings reads the copy of each project of wakeFirstStartProjects from dir:
// its SHA-256 must be the one SOURCE names for it and its `project:` the project its name says.
// The loaded keys go through config.LoadForValidation in a document written under scratch; the
// rest is read as YAML. It answers an error that names the variable when dir is empty.
func wakeFirstStartReadSettings(dir, scratch string) ([]wakeFirstStartSettings, error) {
	if dir == "" {
		return nil, fmt.Errorf("%s is unset: it must name the directory holding SOURCE and the four settings copies {infra,bet,ossv,linux}-legion.yaml", wakeFirstStartSettingsEnv)
	}
	source, err := os.ReadFile(filepath.Join(dir, "SOURCE"))
	if err != nil {
		return nil, fmt.Errorf("%s: read SOURCE: %w", wakeFirstStartSettingsEnv, err)
	}
	sums, notes := wakeFirstStartSource(string(source))
	copies := make([]wakeFirstStartSettings, 0, len(wakeFirstStartProjects))
	for _, p := range wakeFirstStartProjects {
		s, err := wakeFirstStartReadCopy(dir, scratch, p.token, p.project, sums)
		if err != nil {
			return nil, err
		}
		s.Source = notes
		copies = append(copies, s)
	}
	return copies, nil
}

// wakeFirstStartSource reads SOURCE: a line `<file> ... sha256 <hex> ...` names the SHA-256 of
// that file, and every other line that is not blank is a note on where the copies came from.
func wakeFirstStartSource(body string) (sums map[string]string, notes []string) {
	sums = map[string]string{}
	for line := range strings.Lines(body) {
		fields := strings.Fields(line)
		at := slices.Index(fields, "sha256")
		if at > 0 && at+1 < len(fields) {
			sums[fields[0]] = strings.ToLower(fields[at+1])
			continue
		}
		if note := strings.TrimSpace(line); note != "" {
			notes = append(notes, note)
		}
	}
	return sums, notes
}

func wakeFirstStartReadCopy(dir, scratch, token, project string, sums map[string]string) (wakeFirstStartSettings, error) {
	name := token + "-legion.yaml"
	s := wakeFirstStartSettings{Token: token, File: name, Applied: map[string]any{}, Kept: map[string]any{}}
	body, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return s, fmt.Errorf("%s: %w", wakeFirstStartSettingsEnv, err)
	}
	sum := sha256.Sum256(body)
	s.SHA256 = hex.EncodeToString(sum[:])
	if want, named := sums[name]; !named || want != s.SHA256 {
		return s, fmt.Errorf("%s: %s has SHA-256 %s, and SOURCE names %q for it", wakeFirstStartSettingsEnv, name, s.SHA256, want)
	}
	var root yaml.Node
	if err := yaml.Unmarshal(body, &root); err != nil {
		return s, fmt.Errorf("%s: %s: %w", wakeFirstStartSettingsEnv, name, err)
	}
	top := wakeFirstStartMapping(&root)
	if top == nil {
		return s, fmt.Errorf("%s: %s holds no mapping", wakeFirstStartSettingsEnv, name)
	}
	keys, values := wakeFirstStartPairs(top)
	if node := values["project"]; node == nil || node.Value != project {
		return s, fmt.Errorf("%s: %s names project %q, want %s", wakeFirstStartSettingsEnv, name, wakeFirstStartScalar(node), project)
	}
	s.Project = project

	document := &yaml.Node{Kind: yaml.MappingNode}
	add := func(key string, value *yaml.Node) {
		document.Content = append(document.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: key}, value)
	}
	add("project", &yaml.Node{Kind: yaml.ScalarNode, Value: project})
	add("state_dir", &yaml.Node{Kind: yaml.ScalarNode, Value: "./state"})
	add("postgres_dsn", &yaml.Node{Kind: yaml.ScalarNode, Value: "postgres://legion@127.0.0.1:5432/legion"})
	for _, key := range wakeFirstStartLoaded {
		value := values[key]
		if value == nil {
			s.Absent = append(s.Absent, key)
			continue
		}
		var written any
		if err := value.Decode(&written); err != nil {
			return s, fmt.Errorf("%s: %s: %s: %w", wakeFirstStartSettingsEnv, name, key, err)
		}
		s.Applied[key] = written
		add(key, value)
	}
	text, err := yaml.Marshal(document)
	if err != nil {
		return s, fmt.Errorf("%s: %s: write the loaded document: %w", wakeFirstStartSettingsEnv, name, err)
	}
	s.Document = string(text)
	path := filepath.Join(scratch, token+"-first-start.yaml")
	if err := os.WriteFile(path, text, 0o600); err != nil {
		return s, err
	}
	cfg, err := config.LoadForValidation(path, func(string) string { return "" })
	if err != nil {
		return s, fmt.Errorf("%s: %s: the daemon's loader refused the copy's first-start keys: %w", wakeFirstStartSettingsEnv, name, err)
	}

	launch := config.ControllerLaunchOperator
	if node := values["controller"]; node != nil {
		switch config.ControllerLaunch(node.Value) {
		case config.ControllerLaunchOperator, config.ControllerLaunchDaemon:
			launch = config.ControllerLaunch(node.Value)
			s.Applied["controller"] = node.Value
		default:
			return s, fmt.Errorf("%s: %s: controller %q is neither %s nor %s", wakeFirstStartSettingsEnv, name, node.Value, config.ControllerLaunchOperator, config.ControllerLaunchDaemon)
		}
	} else {
		s.Absent = append(s.Absent, "controller")
	}
	// The rig keeps its own idle release, which releases no pod while the case runs: a pod the copy's
	// release would take while the overlapping run sets the other projects up is no part of a first
	// start's load.
	if release := wakeFirstStartPath(top, "runtime", "kubernetes", "idle_release"); release != nil {
		var written any
		if err := release.Decode(&written); err != nil {
			return s, fmt.Errorf("%s: %s: runtime.kubernetes.idle_release: %w", wakeFirstStartSettingsEnv, name, err)
		}
		s.Kept["runtime.kubernetes.idle_release"] = written
	}
	for _, key := range keys {
		if key != "project" && key != "controller" && !slices.Contains(wakeFirstStartLoaded, key) {
			s.RigBound = append(s.RigBound, key)
		}
	}
	s.Effective = wakeFirstStartEffective{
		Rate: cfg.WorkerWakesPerMinute, Burst: cfg.WorkerWakeBurst, AdmissionCap: cfg.AdmissionCap, AdmissionP0Bound: cfg.AdmissionP0Bound,
		WorkerBootTimeout: cfg.WorkerBootTimeout.String(), LaunchFailureLimit: cfg.LaunchFailureLimit,
		ControllerSessionMaxAge: cfg.ControllerSessionMaxAge.String(), PodUpdateMaxOpenRounds: cfg.PodUpdateMaxOpenRounds,
		PodUpdateRoundsPerMinute: cfg.PodUpdateRoundsPerMinute, PodUpdateGrace: cfg.PodUpdateGrace.String(),
		ProductionCheckBound: cfg.ProductionCheckBound.String(), ControllerLaunch: launch, loaded: cfg,
	}
	return s, nil
}

// wakeFirstStartMapping is the mapping a parsed document holds, or nil.
func wakeFirstStartMapping(root *yaml.Node) *yaml.Node {
	if root.Kind == yaml.DocumentNode && len(root.Content) == 1 {
		root = root.Content[0]
	}
	if root.Kind != yaml.MappingNode {
		return nil
	}
	return root
}

// wakeFirstStartPairs is a mapping's keys in order and the value of each.
func wakeFirstStartPairs(mapping *yaml.Node) ([]string, map[string]*yaml.Node) {
	var keys []string
	values := map[string]*yaml.Node{}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		key := mapping.Content[i].Value
		keys = append(keys, key)
		values[key] = mapping.Content[i+1]
	}
	return keys, values
}

// wakeFirstStartPath is the value under the nested keys of mapping, or nil.
func wakeFirstStartPath(mapping *yaml.Node, keys ...string) *yaml.Node {
	node := mapping
	for _, key := range keys {
		if node == nil || node.Kind != yaml.MappingNode {
			return nil
		}
		_, values := wakeFirstStartPairs(node)
		node = values[key]
	}
	return node
}

func wakeFirstStartScalar(node *yaml.Node) string {
	if node == nil {
		return ""
	}
	return node.Value
}

// wakeFirstStartLine is one line of a daemon's log as the case reads it: when the rig kept it, its
// message and its fields as the rig's recording log decodes them (decodeAttr).
type wakeFirstStartLine struct {
	At      time.Time      `json:"at"`
	Message string         `json:"message"`
	Fields  map[string]any `json:"fields"`
}

// wakeFirstStartOwed is a claim whose launch was waiting for its turn in an old boot's wake pacing
// when that boot stopped: its last join line had no wake line after it. A drop line after the
// last join is kept with its cause, and the launch stays owed: the claim's start stays owed in
// the store, and the new boot's wakes show whether it raised the launch again.
type wakeFirstStartOwed struct {
	Claim    string    `json:"claim"`
	Kind     string    `json:"kind"`
	ParkedAt time.Time `json:"parkedAt"`
	Dropped  string    `json:"dropped,omitempty"`
}

// wakeFirstStartHeld is a catch-up row an old boot held in its wake pacing at its stop.
type wakeFirstStartHeld struct {
	Row      int64     `json:"row"`
	Issue    string    `json:"issue"`
	HeldFrom time.Time `json:"heldFrom"`
}

// wakeFirstStartInventory is what an old boot left owed at its stop: the launches that waited for
// their turn, the stale-plugin refreshes that did (which a new daemon may never raise again), and
// the catch-up rows it held.
type wakeFirstStartInventory struct {
	Launches  []wakeFirstStartOwed `json:"launches"`
	Refreshes []wakeFirstStartOwed `json:"refreshes"`
	Held      []wakeFirstStartHeld `json:"held"`
}

// wakeFirstStartOwedAtStop reads an old boot's lines, oldest first, for each claim whose last join
// of the wake pacing had no wake line after it: launches of kind launch, and refreshes of kind
// plugin-refresh. Each list is in the order of the joins.
func wakeFirstStartOwedAtStop(lines []wakeFirstStartLine) (launches, refreshes []wakeFirstStartOwed) {
	owed := map[string]*wakeFirstStartOwed{}
	for _, line := range lines {
		token, _ := line.Fields["claim"].(string)
		if token == "" {
			continue
		}
		switch {
		case strings.HasPrefix(line.Message, wakeFirstStartParked):
			kind, _ := line.Fields["kind"].(string)
			owed[token] = &wakeFirstStartOwed{Claim: token, Kind: kind, ParkedAt: line.At}
		case strings.HasPrefix(line.Message, wakeFirstStartDropped):
			if o := owed[token]; o != nil {
				o.Dropped, _ = line.Fields["cause"].(string)
			}
		case line.Message == wakePluginRan:
			delete(owed, token)
		}
	}
	for _, o := range owed {
		if o.Kind == "plugin-refresh" {
			refreshes = append(refreshes, *o)
		} else {
			launches = append(launches, *o)
		}
	}
	byJoin := func(a, b wakeFirstStartOwed) int {
		if c := a.ParkedAt.Compare(b.ParkedAt); c != 0 {
			return c
		}
		return strings.Compare(a.Claim, b.Claim)
	}
	slices.SortFunc(launches, byJoin)
	slices.SortFunc(refreshes, byJoin)
	return launches, refreshes
}

// wakeFirstStartWake is one wake line of a boot (supervise's wakeRan, and the outbox's for a
// catch-up): the claim, the kind, the row a catch-up names, when the rig kept it, and every field.
type wakeFirstStartWake struct {
	Claim  string         `json:"claim"`
	Kind   string         `json:"kind"`
	Row    int64          `json:"row,omitempty"`
	At     time.Time      `json:"at"`
	Fields map[string]any `json:"fields"`
}

func wakeFirstStartWakeOf(line wakeFirstStartLine) wakeFirstStartWake {
	w := wakeFirstStartWake{At: line.At, Fields: line.Fields}
	w.Claim, _ = line.Fields["claim"].(string)
	w.Kind, _ = line.Fields["kind"].(string)
	if row, ok := line.Fields["row"].(float64); ok {
		w.Row = int64(row)
	}
	return w
}

// wakeFirstStartMatch is an owed launch or refresh and the new boot's wake that raised it.
type wakeFirstStartMatch struct {
	Owed wakeFirstStartOwed `json:"owed"`
	Wake wakeFirstStartWake `json:"wake"`
}

// wakeFirstStartRestore is a held row, the new boot's line that restored it into the pacing and
// the catch-up's wake line that names it, each nil where the boot wrote none.
type wakeFirstStartRestore struct {
	Held    wakeFirstStartHeld  `json:"held"`
	Restore *wakeFirstStartLine `json:"restore"`
	Wake    *wakeFirstStartWake `json:"wake"`
}

// wakeFirstStartJoin is an inventory joined to a new boot's lines: every wake of the boot and every
// launch that waited for its turn in it; each owed launch matched to the boot's first wake of its
// claim that starts a process within the bound, or unmatched; each owed refresh so raised again or
// forgotten; each held row with its restore line and its wake; and the wakes of claims the
// inventory did not owe.
type wakeFirstStartJoin struct {
	Wakes     []wakeFirstStartWake    `json:"wakes"`
	Waits     []wakeFirstStartLine    `json:"waits"`
	Matched   []wakeFirstStartMatch   `json:"matched"`
	Unmatched []wakeFirstStartOwed    `json:"unmatched"`
	Refreshed []wakeFirstStartMatch   `json:"refreshed"`
	Forgotten []wakeFirstStartOwed    `json:"forgotten"`
	Restored  []wakeFirstStartRestore `json:"restored"`
	Extra     []wakeFirstStartWake    `json:"extra"`
}

// wakeFirstStartJoinBoot joins inventory to lines, the new boot's lines from its boot at booted
// on. An owed launch or refresh is raised again by a wake of kind launch or plugin-refresh of its
// claim no later than within after booted.
func wakeFirstStartJoinBoot(inventory wakeFirstStartInventory, lines []wakeFirstStartLine, booted time.Time, within time.Duration) wakeFirstStartJoin {
	var join wakeFirstStartJoin
	restores := map[int64]wakeFirstStartLine{}
	for _, line := range lines {
		switch {
		case line.Message == wakePluginRan:
			join.Wakes = append(join.Wakes, wakeFirstStartWakeOf(line))
		case strings.HasPrefix(line.Message, wakeFirstStartParked):
			join.Waits = append(join.Waits, line)
		case line.Message == wakePluginRestored:
			if row, ok := line.Fields["row"].(float64); ok {
				if _, seen := restores[int64(row)]; !seen {
					restores[int64(row)] = line
				}
			}
		}
	}
	raised := func(owed wakeFirstStartOwed) (wakeFirstStartWake, bool) {
		for _, w := range join.Wakes {
			if w.Claim == owed.Claim && (w.Kind == "launch" || w.Kind == "plugin-refresh") && !w.At.After(booted.Add(within)) {
				return w, true
			}
		}
		return wakeFirstStartWake{}, false
	}
	owedClaims := map[string]bool{}
	for _, owed := range inventory.Launches {
		owedClaims[owed.Claim] = true
		if w, ok := raised(owed); ok {
			join.Matched = append(join.Matched, wakeFirstStartMatch{Owed: owed, Wake: w})
		} else {
			join.Unmatched = append(join.Unmatched, owed)
		}
	}
	for _, owed := range inventory.Refreshes {
		owedClaims[owed.Claim] = true
		if w, ok := raised(owed); ok {
			join.Refreshed = append(join.Refreshed, wakeFirstStartMatch{Owed: owed, Wake: w})
		} else {
			join.Forgotten = append(join.Forgotten, owed)
		}
	}
	heldRows := map[int64]bool{}
	for _, held := range inventory.Held {
		heldRows[held.Row] = true
		restore := wakeFirstStartRestore{Held: held}
		if line, ok := restores[held.Row]; ok {
			restore.Restore = &line
		}
		for _, w := range join.Wakes {
			if w.Kind == "catch-up" && w.Row == held.Row {
				restore.Wake = &w
				break
			}
		}
		join.Restored = append(join.Restored, restore)
	}
	for _, w := range join.Wakes {
		if !owedClaims[w.Claim] && (w.Kind != "catch-up" || !heldRows[w.Row]) {
			join.Extra = append(join.Extra, w)
		}
	}
	return join
}

// wakeFirstStartWindow is the busiest minute among a list of moments: of the moments in
// [From, To], sorted, the most that fall in one window [Start, Start+60 s), and its Start, the
// zero time when no moment fell in [From, To].
type wakeFirstStartWindow struct {
	From   time.Time   `json:"from"`
	To     time.Time   `json:"to"`
	Count  int         `json:"count"`
	Start  time.Time   `json:"start"`
	Events []time.Time `json:"events"`
}

func wakeFirstStartWindowOf(events []time.Time, from, to time.Time) wakeFirstStartWindow {
	w := wakeFirstStartWindow{From: from, To: to, Events: []time.Time{}}
	for _, at := range events {
		if !at.Before(from) && !at.After(to) {
			w.Events = append(w.Events, at)
		}
	}
	slices.SortFunc(w.Events, func(a, b time.Time) int { return a.Compare(b) })
	end := 0
	for i, at := range w.Events {
		for end < len(w.Events) && w.Events[end].Before(at.Add(time.Minute)) {
			end++
		}
		if n := end - i; n > w.Count {
			w.Count, w.Start = n, at
		}
	}
	return w
}

// wakeFirstStartUnion is the busiest minute of several projects' moments taken together, with each
// project's share of the moments in that minute.
type wakeFirstStartUnion struct {
	wakeFirstStartWindow
	Shares map[string]int `json:"shares"`
}

func wakeFirstStartUnionOf(events map[string][]time.Time, from, to time.Time) wakeFirstStartUnion {
	var all []time.Time
	for _, moments := range events {
		all = append(all, moments...)
	}
	union := wakeFirstStartUnion{wakeFirstStartWindow: wakeFirstStartWindowOf(all, from, to), Shares: map[string]int{}}
	if union.Count == 0 {
		return union
	}
	end := union.Start.Add(time.Minute)
	for project, moments := range events {
		for _, at := range moments {
			if !at.Before(union.Start) && at.Before(end) && !at.After(to) {
				union.Shares[project]++
			}
		}
	}
	return union
}

// wakeFirstStartSpan is how far apart the earliest and the latest of moments are, and false where
// a moment is the zero time, a start the log never named, or there is none.
func wakeFirstStartSpan(moments []time.Time) (time.Duration, bool) {
	if len(moments) == 0 || slices.ContainsFunc(moments, time.Time.IsZero) {
		return 0, false
	}
	first, last := slices.MinFunc(moments, time.Time.Compare), slices.MaxFunc(moments, time.Time.Compare)
	return last.Sub(first), true
}

// ---- the reads' own tests -------------------------------------------------------------------------

// wakeFirstStartAt is a moment s seconds after a fixed start, for the tests' made-up lines.
func wakeFirstStartAt(s float64) time.Time {
	return time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC).Add(time.Duration(s * float64(time.Second)))
}

func wakeFirstStartLineOf(s float64, message string, fields map[string]any) wakeFirstStartLine {
	return wakeFirstStartLine{At: wakeFirstStartAt(s), Message: message, Fields: fields}
}

// A launch whose last join has no wake line after it is owed at the stop, a drop line after the
// join is kept with its cause, a refresh is listed apart, and a launch that ran or a line of no
// claim owes nothing.
func TestWakeFirstStartOwedAtStopKeepsTheJoinsNoWakeFollowed(t *testing.T) {
	t.Parallel()
	parked := wakeFirstStartParked + "; the wake gate parked this launch"
	lines := []wakeFirstStartLine{
		wakeFirstStartLineOf(0, wakePluginRan, map[string]any{"claim": "ran-at-once", "kind": "launch"}),
		wakeFirstStartLineOf(1, parked, map[string]any{"claim": "ran-later", "kind": "launch"}),
		wakeFirstStartLineOf(2, parked, map[string]any{"claim": "owed", "kind": "launch"}),
		wakeFirstStartLineOf(3, parked, map[string]any{"claim": "dropped", "kind": "launch"}),
		wakeFirstStartLineOf(4, parked, map[string]any{"claim": "stale", "kind": "plugin-refresh"}),
		wakeFirstStartLineOf(5, wakePluginRan, map[string]any{"claim": "ran-later", "kind": "launch"}),
		wakeFirstStartLineOf(6, wakeFirstStartDropped+"; the due time it was given will not come", map[string]any{"claim": "dropped", "kind": "launch", "cause": "stop"}),
		wakeFirstStartLineOf(7, parked, map[string]any{"kind": "launch"}),
		wakeFirstStartLineOf(8, "legion daemon stopping", map[string]any{"claims": float64(4)}),
	}
	launches, refreshes := wakeFirstStartOwedAtStop(lines)
	want := []wakeFirstStartOwed{
		{Claim: "owed", Kind: "launch", ParkedAt: wakeFirstStartAt(2)},
		{Claim: "dropped", Kind: "launch", ParkedAt: wakeFirstStartAt(3), Dropped: "stop"},
	}
	if !slices.Equal(launches, want) {
		t.Fatalf("owed launches = %+v, want %+v", launches, want)
	}
	if wantRefresh := []wakeFirstStartOwed{{Claim: "stale", Kind: "plugin-refresh", ParkedAt: wakeFirstStartAt(4)}}; !slices.Equal(refreshes, wantRefresh) {
		t.Fatalf("owed refreshes = %+v, want %+v", refreshes, wantRefresh)
	}
	if launches, refreshes := wakeFirstStartOwedAtStop(nil); launches != nil || refreshes != nil {
		t.Fatalf("an empty read owes %+v and %+v, want nothing", launches, refreshes)
	}
}

// Each owed launch is matched to the new boot's first wake of its claim that starts a process
// within the bound, and is unmatched with no such wake or with one after the bound; an owed refresh
// with no wake is forgotten; a held row is listed with its restore line and its catch-up's wake, or
// without either; and a wake of a claim nothing owed is an extra.
func TestWakeFirstStartJoinMatchesTheOwedToTheNewBootsWakes(t *testing.T) {
	t.Parallel()
	inventory := wakeFirstStartInventory{
		Launches: []wakeFirstStartOwed{
			{Claim: "matched", Kind: "launch"}, {Claim: "late", Kind: "launch"}, {Claim: "never", Kind: "launch"},
		},
		Refreshes: []wakeFirstStartOwed{{Claim: "forgotten", Kind: "plugin-refresh"}},
		Held:      []wakeFirstStartHeld{{Row: 7, Issue: "P-11"}, {Row: 8, Issue: "P-11"}, {Row: 9, Issue: "P-11"}},
	}
	parked := wakeFirstStartParked + "; the wake gate parked this launch"
	lines := []wakeFirstStartLine{
		wakeFirstStartLineOf(1, wakePluginRestored, map[string]any{"row": float64(7), "issue": "P-11"}),
		wakeFirstStartLineOf(1.5, wakePluginRestored, map[string]any{"row": float64(8), "issue": "P-11"}),
		wakeFirstStartLineOf(2, "legion daemon started", map[string]any{}),
		wakeFirstStartLineOf(3, wakePluginRan, map[string]any{"claim": "matched", "kind": "launch", "paced": false}),
		wakeFirstStartLineOf(3.5, wakePluginRan, map[string]any{"claim": "matched", "kind": "launch", "paced": false}),
		wakeFirstStartLineOf(4, wakePluginRan, map[string]any{"claim": "architect", "kind": "catch-up", "row": float64(7)}),
		wakeFirstStartLineOf(5, parked, map[string]any{"claim": "extra", "kind": "launch"}),
		wakeFirstStartLineOf(6, wakePluginRan, map[string]any{"claim": "extra", "kind": "launch"}),
		wakeFirstStartLineOf(7, wakePluginRan, map[string]any{"claim": "never", "kind": "catch-up"}),
		wakeFirstStartLineOf(9, wakePluginRan, map[string]any{"claim": "architect", "kind": "catch-up", "row": float64(9)}),
		wakeFirstStartLineOf(200, wakePluginRan, map[string]any{"claim": "late", "kind": "launch"}),
	}
	join := wakeFirstStartJoinBoot(inventory, lines, wakeFirstStartAt(0), 2*time.Minute)
	if len(join.Wakes) != 7 || len(join.Waits) != 1 {
		t.Fatalf("the join read %d wakes and %d waits, want 7 and 1", len(join.Wakes), len(join.Waits))
	}
	if len(join.Matched) != 1 || join.Matched[0].Owed.Claim != "matched" || !join.Matched[0].Wake.At.Equal(wakeFirstStartAt(3)) {
		t.Fatalf("matched = %+v, want the launch of matched at its first wake, 3 s in", join.Matched)
	}
	if unmatched := join.Unmatched; len(unmatched) != 2 || unmatched[0].Claim != "late" || unmatched[1].Claim != "never" {
		t.Fatalf("unmatched = %+v, want late (its wake came after the bound) and never (its one wake starts no process)", unmatched)
	}
	if len(join.Refreshed) != 0 || len(join.Forgotten) != 1 || join.Forgotten[0].Claim != "forgotten" {
		t.Fatalf("refreshed %+v, forgotten %+v: want the refresh forgotten", join.Refreshed, join.Forgotten)
	}
	if len(join.Restored) != 3 {
		t.Fatalf("restored = %+v, want each of the three held rows", join.Restored)
	}
	both, unwoken, unlogged := join.Restored[0], join.Restored[1], join.Restored[2]
	if both.Restore == nil || both.Wake == nil || both.Wake.Row != 7 {
		t.Fatalf("row 7 = %+v, want its restore line and its catch-up's wake", both)
	}
	if unwoken.Restore == nil || unwoken.Wake != nil {
		t.Fatalf("row 8 = %+v, want its restore line and no wake", unwoken)
	}
	if unlogged.Restore != nil || unlogged.Wake == nil {
		t.Fatalf("row 9 = %+v, want its wake and no restore line", unlogged)
	}
	if len(join.Extra) != 1 || join.Extra[0].Claim != "extra" {
		t.Fatalf("extra = %+v, want the launch of extra alone", join.Extra)
	}
}

// A read of no line matches nothing: every owed launch is unmatched and every held row lacks both
// its lines, so a case that read no log cannot pass as one whose launches all ran.
func TestWakeFirstStartJoinOfAnEmptyReadMatchesNothing(t *testing.T) {
	t.Parallel()
	inventory := wakeFirstStartInventory{Launches: []wakeFirstStartOwed{{Claim: "a", Kind: "launch"}}, Held: []wakeFirstStartHeld{{Row: 1}}}
	join := wakeFirstStartJoinBoot(inventory, nil, wakeFirstStartAt(0), time.Minute)
	if len(join.Wakes) != 0 || len(join.Matched) != 0 || len(join.Unmatched) != 1 {
		t.Fatalf("an empty read joined to %+v, want the launch unmatched", join)
	}
	if len(join.Restored) != 1 || join.Restored[0].Restore != nil || join.Restored[0].Wake != nil {
		t.Fatalf("an empty read restored %+v, want the row with neither line", join.Restored)
	}
}

// The busiest minute counts the moments in [t, t+60 s) from each moment t inside the read's
// bounds: a moment exactly 60 s on falls in the next window, and a moment outside the bounds in
// none. A read of no moment counts 0 and names no start.
func TestWakeFirstStartWindowCountsTheBusiestMinute(t *testing.T) {
	t.Parallel()
	events := []time.Time{wakeFirstStartAt(70), wakeFirstStartAt(10), wakeFirstStartAt(11), wakeFirstStartAt(12), wakeFirstStartAt(-5), wakeFirstStartAt(400)}
	w := wakeFirstStartWindowOf(events, wakeFirstStartAt(0), wakeFirstStartAt(300))
	if w.Count != 3 || !w.Start.Equal(wakeFirstStartAt(10)) || len(w.Events) != 4 {
		t.Fatalf("window = %+v, want 3 moments from 10 s and the 4 moments inside the bounds", w)
	}
	edge := wakeFirstStartWindowOf([]time.Time{wakeFirstStartAt(0), wakeFirstStartAt(60)}, wakeFirstStartAt(0), wakeFirstStartAt(60))
	if edge.Count != 1 {
		t.Fatalf("moments 0 s and 60 s = %+v, want 1 in each window: a window is [t, t+60 s)", edge)
	}
	empty := wakeFirstStartWindowOf(nil, wakeFirstStartAt(0), wakeFirstStartAt(60))
	if empty.Count != 0 || !empty.Start.IsZero() || empty.Events == nil {
		t.Fatalf("no moment = %+v, want a count of 0, no start and an empty list", empty)
	}
}

// The union's busiest minute takes every project's moments together, and each project's share is
// its moments inside that minute.
func TestWakeFirstStartUnionSharesTheBusiestMinute(t *testing.T) {
	t.Parallel()
	events := map[string][]time.Time{
		"infra": {wakeFirstStartAt(5), wakeFirstStartAt(6)},
		"bet":   {wakeFirstStartAt(7), wakeFirstStartAt(100)},
		"ossv":  {wakeFirstStartAt(64)},
		"linux": nil,
	}
	union := wakeFirstStartUnionOf(events, wakeFirstStartAt(0), wakeFirstStartAt(200))
	want := map[string]int{"infra": 2, "bet": 1, "ossv": 1}
	if union.Count != 4 || !union.Start.Equal(wakeFirstStartAt(5)) || len(union.Shares) != len(want) {
		t.Fatalf("union = %+v, want 4 moments from 5 s shared %v", union, want)
	}
	for project, n := range want {
		if union.Shares[project] != n {
			t.Fatalf("shares = %v, want %v", union.Shares, want)
		}
	}
}

// The span of four starts is from the earliest to the latest, and a start the log never named,
// the zero time, or no start at all gives no span.
func TestWakeFirstStartSpanNeedsEveryStart(t *testing.T) {
	t.Parallel()
	span, ok := wakeFirstStartSpan([]time.Time{wakeFirstStartAt(3), wakeFirstStartAt(1), wakeFirstStartAt(50), wakeFirstStartAt(20)})
	if !ok || span != 49*time.Second {
		t.Fatalf("span = %s, %t, want 49s", span, ok)
	}
	if _, ok := wakeFirstStartSpan([]time.Time{wakeFirstStartAt(1), {}}); ok {
		t.Fatal("a start the log never named gave a span")
	}
	if _, ok := wakeFirstStartSpan(nil); ok {
		t.Fatal("no start gave a span")
	}
}

// writeWakeFirstStartCopies writes a settings directory: SOURCE naming each file's SHA-256 and the
// four copies, each body its project's line and then extra's entry for its token, or extra's entry
// alone where that entry writes a project line of its own.
func writeWakeFirstStartCopies(t *testing.T, extra map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	source := "source: copies made by the test\n"
	for _, p := range wakeFirstStartProjects {
		name := p.token + "-legion.yaml"
		body := extra[p.token]
		if !strings.HasPrefix(body, "project:") {
			body = "project: " + p.project + "\n" + body
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte(body))
		source += name + " blob 0 sha256 " + hex.EncodeToString(sum[:]) + "\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "SOURCE"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// Each copy's first-start keys go through the daemon's loader as the copy writes them, a key it
// leaves out is listed absent and left to the build, `controller` is read as YAML, the idle release
// is kept as written, and every other key is named as the rig's.
func TestWakeFirstStartSettingsLoadsEachCopysFirstStartKeys(t *testing.T) {
	t.Parallel()
	dir := writeWakeFirstStartCopies(t, map[string]string{
		"infra": "daemon_url: http://daemon.example:13370\ncontroller: daemon\nworker_wakes_per_minute: 5\nworker_wake_burst: 2\nadmission_cap: 157\nlaunch_failure_limit: 20\n" +
			"runtime:\n  kubernetes:\n    namespace: legion\n    idle_release:\n      idle_minutes: 30\n      backstop_minutes: 60\n",
		"bet":   "admission_cap: 71\nproduction_check_hours: 504\n",
		"ossv":  "admission_cap: 51\nadmission_p0_bound: 23\npod_update_grace_minutes: 240\n",
		"linux": "admission_cap: 12\nworker_boot_timeout_seconds: 600\n",
	})
	copies, err := wakeFirstStartReadSettings(dir, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(copies) != 4 || copies[0].Token != "infra" || copies[3].Token != "linux" {
		t.Fatalf("copies = %+v, want infra, bet, ossv and linux in order", copies)
	}
	if notes := copies[0].Source; len(notes) != 1 || notes[0] != "source: copies made by the test" {
		t.Fatalf("SOURCE notes = %q, want its one line that names no file", notes)
	}
	infra := copies[0]
	if e := infra.Effective; e.Rate != 5 || e.Burst != 2 || e.AdmissionCap != 157 || e.LaunchFailureLimit != 20 || e.ControllerLaunch != config.ControllerLaunchDaemon {
		t.Fatalf("infra's effective settings = %+v, want rate 5, burst 2, cap 157, limit 20 and the daemon's controller", e)
	}
	if infra.Applied["worker_wakes_per_minute"] != 5 || infra.Applied["controller"] != "daemon" {
		t.Fatalf("infra applied %v, want the rate and the controller as written", infra.Applied)
	}
	if kept, ok := infra.Kept["runtime.kubernetes.idle_release"].(map[string]any); !ok || kept["idle_minutes"] != 30 {
		t.Fatalf("infra kept %v, want its idle release as written", infra.Kept)
	}
	if !slices.Equal(infra.RigBound, []string{"daemon_url", "runtime"}) {
		t.Fatalf("infra's rig-bound keys = %v, want daemon_url and runtime", infra.RigBound)
	}
	if !strings.Contains(infra.Document, "worker_wakes_per_minute: 5") || strings.Contains(infra.Document, "daemon.example") {
		t.Fatalf("infra's loaded document = %q, want its first-start keys and nothing the rig keeps", infra.Document)
	}

	// The rate and burst a copy leaves out are the loader's own for a document that sets neither.
	bare := filepath.Join(t.TempDir(), "legion.yaml")
	if err := os.WriteFile(bare, []byte("project: BET\nstate_dir: ./state\npostgres_dsn: postgres://legion@127.0.0.1:5432/legion\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	defaults, err := config.LoadForValidation(bare, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	bet := copies[1]
	if bet.Effective.Rate != defaults.WorkerWakesPerMinute || bet.Effective.Burst != defaults.WorkerWakeBurst || bet.Effective.ProductionCheckBound != (504*time.Hour).String() {
		t.Fatalf("bet's effective settings = %+v, want the loader's rate %d and burst %d with no key, and 504h", bet.Effective, defaults.WorkerWakesPerMinute, defaults.WorkerWakeBurst)
	}
	if !slices.Contains(bet.Absent, "worker_wakes_per_minute") || !slices.Contains(bet.Absent, "worker_wake_burst") || !slices.Contains(bet.Absent, "controller") {
		t.Fatalf("bet's absent keys = %v, want the rate, the burst and the controller", bet.Absent)
	}
	if bet.Effective.ControllerLaunch != config.ControllerLaunchOperator {
		t.Fatalf("bet's controller = %q, want the loader's default %q", bet.Effective.ControllerLaunch, config.ControllerLaunchOperator)
	}
	if p0 := copies[2].Effective.AdmissionP0Bound; p0 == nil || *p0 != 23 {
		t.Fatalf("ossv's P0 bound = %v, want 23", p0)
	}
	var cfg config.Config
	copies[3].Effective.apply(&cfg)
	if cfg.AdmissionCap != 12 || cfg.WorkerBootTimeout != 600*time.Second || cfg.WorkerWakesPerMinute != defaults.WorkerWakesPerMinute {
		t.Fatalf("linux applied = cap %d, boot %s, rate %d; want 12, 10m0s and the loader's rate", cfg.AdmissionCap, cfg.WorkerBootTimeout, cfg.WorkerWakesPerMinute)
	}
}

// The case refuses a settings directory it cannot trust: none named, a copy missing, a copy whose
// SHA-256 is not the one SOURCE names, a copy of another project, and a first-start key the
// daemon's loader refuses.
func TestWakeFirstStartSettingsRefusesACopyItCannotTrust(t *testing.T) {
	t.Parallel()
	if _, err := wakeFirstStartReadSettings("", t.TempDir()); err == nil || !strings.Contains(err.Error(), wakeFirstStartSettingsEnv) {
		t.Fatalf("no directory = %v, want an error naming %s", err, wakeFirstStartSettingsEnv)
	}
	missing := writeWakeFirstStartCopies(t, nil)
	if err := os.Remove(filepath.Join(missing, "ossv-legion.yaml")); err != nil {
		t.Fatal(err)
	}
	if _, err := wakeFirstStartReadSettings(missing, t.TempDir()); err == nil || !strings.Contains(err.Error(), "ossv-legion.yaml") {
		t.Fatalf("a missing copy = %v, want an error naming it", err)
	}
	changed := writeWakeFirstStartCopies(t, nil)
	if err := os.WriteFile(filepath.Join(changed, "bet-legion.yaml"), []byte("project: BET\nadmission_cap: 9\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := wakeFirstStartReadSettings(changed, t.TempDir()); err == nil || !strings.Contains(err.Error(), "SOURCE names") {
		t.Fatalf("a copy SOURCE does not name = %v, want the SHA-256 refusal", err)
	}
	wrong := writeWakeFirstStartCopies(t, map[string]string{"linux": "project: OTHER\n"})
	if _, err := wakeFirstStartReadSettings(wrong, t.TempDir()); err == nil || !strings.Contains(err.Error(), "want LINUX") {
		t.Fatalf("a copy of another project = %v, want the project refusal", err)
	}
	refused := writeWakeFirstStartCopies(t, map[string]string{"infra": "worker_wakes_per_minute: -1\n"})
	if _, err := wakeFirstStartReadSettings(refused, t.TempDir()); err == nil || !strings.Contains(err.Error(), "loader refused") {
		t.Fatalf("a rate below 0 = %v, want the loader's refusal", err)
	}
}
