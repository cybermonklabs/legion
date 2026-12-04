package raw

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/signals"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// RemovalReasonsInput is the name Window.RawFiles holds the sha256 of the --removal-reasons file
// under: an input of the build that is no file of the raw directory, named by its flag.
const RemovalReasonsInput = "removal-reasons"

// BuildOptions configures how Build reads a raw window directory into a Window.
type BuildOptions struct {
	// RemovalReasonsPath is an optional path to a JSON array of RemovalReasonEntry objects
	// read from GitHub's GraphQL API outside collection.
	RemovalReasonsPath string
}

// Build reads the raw window directory rawDir, checks every file against raw.json's sha256
// manifest, rebuilds the recorded timeline, resolved priorities, merge queue stays and git
// verdicts, and returns the resulting Format-1 Window.
func Build(rawDir string, opts BuildOptions) (window.Window, error) {
	data, err := readRawDir(rawDir)
	if err != nil {
		return window.Window{}, fmt.Errorf("raw.Build: %w", err)
	}
	folds, err := data.foldRenamed()
	if err != nil {
		return window.Window{}, fmt.Errorf("raw.Build: %w", err)
	}
	renames := renamedRepositories(data.manifest.Renamed, folds)
	var removalReasons []RemovalReasonEntry
	var removalReasonsSum string
	if opts.RemovalReasonsPath != "" {
		removalReasons, removalReasonsSum, err = readRemovalReasons(opts.RemovalReasonsPath)
		if err != nil {
			return window.Window{}, fmt.Errorf("raw.Build: %w", err)
		}
	}

	manifest := data.manifest
	parts, err := resolveParts(manifest, data.logLines)
	if err != nil {
		return window.Window{}, fmt.Errorf("raw.Build: %w", err)
	}

	trace := buildTrace(manifest, parts, data.logLines, data.events)
	priorities := resolvePriorities(manifest.Project, manifest.From.UTC(), manifest.To.Add(time.Duration(manifest.After)).UTC(), trace.issues)

	// A repository GitHub renamed is one repository, and the window names it by the name it has
	// now: an issue whose events, or whose lines, name it by a name it had before names the
	// canonical one.
	for _, iss := range trace.issues {
		iss.repo = renames.canonical(iss.repo)
		for i := range iss.mergeStateReads {
			iss.mergeStateReads[i].Repo = renames.canonical(iss.mergeStateReads[i].Repo)
		}
	}

	killMatch, err := MatchKills(data.launcher, data.logLines)
	if err != nil {
		return window.Window{}, fmt.Errorf("raw.Build: %w", err)
	}

	w := window.Window{
		Format:          window.Format,
		Project:         manifest.Project,
		From:            manifest.From.UTC(),
		To:              manifest.To.UTC(),
		Before:          manifest.Before,
		After:           manifest.After,
		Parts:           parts,
		Caps:            mergeCaps(manifest.Caps, trace.caps),
		P0Bounds:        slices.Clone(manifest.P0Bounds),
		TickInterval:    manifest.TickInterval,
		GateSteps:       slices.Clone(manifest.GateSteps),
		Boots:           trace.boots,
		DownSpans:       trace.downSpans,
		Pauses:          trace.pauses,
		DefaultAssignee: manifest.DefaultAssignee,
		Issues:          make(map[string]*window.Issue, len(trace.issues)),
		RawFiles:        maps.Clone(manifest.Files),
		Collector:       manifest.Collector,
		Collectors:      slices.Clone(manifest.Collectors),
	}
	if removalReasonsSum != "" {
		if w.RawFiles == nil {
			w.RawFiles = make(map[string]string, 1)
		}
		w.RawFiles[RemovalReasonsInput] = removalReasonsSum
	}

	// Settings events -> DefaultAssignees course.
	if len(data.settings) > 0 {
		sortedSettings := slices.Clone(data.settings)
		slices.SortStableFunc(sortedSettings, func(a, b SettingsEvent) int {
			return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.ID, b.ID))
		})
		for _, ev := range sortedSettings {
			if ev.DefaultAssignee != "" {
				w.DefaultAssignees = append(w.DefaultAssignees, window.AssigneeAt{At: ev.At.UTC(), Assignee: ev.DefaultAssignee})
			}
		}
	}

	// Unreadable inputs: the trace's unplaced lines, each repository the collector read nothing
	// of, the ancestors whose history is missing, and, once the repositories are built, each
	// other input the collection could not read that the reader has not listed itself.
	w.Unreadable = append(w.Unreadable, trace.unplaced...)
	for _, skipped := range manifest.Skipped {
		entry := window.UnreadableInput{Kind: "repository", Subject: skipped.Repo, Reason: "skipped"}
		if len(skipped.Issues) > 0 {
			entry.Detail = "named by " + strings.Join(skipped.Issues, ", ")
		}
		w.Unreadable = append(w.Unreadable, entry)
	}
	w.Unreadable = append(w.Unreadable, renameInputs(manifest.Renamed, folds)...)
	missingSet := make(map[string]bool)
	for _, k := range manifest.MissingAncestors {
		missingSet[k] = true
	}
	for _, k := range priorities.missingAncestors() {
		missingSet[k] = true
	}
	if len(missingSet) > 0 {
		w.MissingAncestors = slices.Sorted(maps.Keys(missingSet))
		for _, anc := range w.MissingAncestors {
			detail := "ancestor events missing from raw directory"
			if below := priorities.lacking[anc]; len(below) > 0 {
				detail = fmt.Sprintf("ancestor events missing; needed for %s", strings.Join(below, ", "))
			}
			w.Unreadable = append(w.Unreadable, window.UnreadableInput{
				Kind:    "ancestor",
				Subject: anc,
				Reason:  "missing-history",
				Detail:  detail,
			})
		}
	}

	// Build each Issue and collect PR -> Issue attribution and SignalAsks. An issue the window
	// holds no fact of its own, which a child's filing named alone, is an ancestor above the
	// window's reach: it stands among the missing ancestors and is no issue of the window.
	prToIssue := make(map[prKey]string)
	var signalAsks []window.SignalAsk
	for _, key := range slices.Sorted(maps.Keys(trace.issues)) {
		iss := trace.issues[key]
		if !iss.inWindow() {
			continue
		}
		wi := buildWindowIssue(iss, priorities)
		w.Issues[key] = wi

		// Only the window's project's issues claim a pull request: one that another project's
		// issue links is that project's, and the window records it as such (types.go's
		// PullRequest).
		if iss.project == manifest.Project {
			for repo, prNum := range iss.linkedPullRequests {
				prToIssue[prKey{repo: renames.key(repo), num: prNum}] = key
			}
			for _, read := range iss.mergeStateReads {
				if read.Repo != "" && read.PullRequest > 0 {
					prToIssue[prKey{repo: strings.ToLower(read.Repo), num: read.PullRequest}] = key
				}
			}
			for _, attr := range iss.attributions {
				if attr.Repo == "" || attr.Number <= 0 {
					continue
				}
				rk := prKey{repo: renames.key(attr.Repo), num: attr.Number}
				if to, moved := trace.issues[attr.To]; moved && to.project == manifest.Project {
					prToIssue[rk] = attr.To
				} else {
					delete(prToIssue, rk)
				}
			}
		}
		for _, ask := range wi.Asks {
			signalAsks = append(signalAsks, window.SignalAsk{
				Issue:    key,
				ID:       ask.ID,
				Kind:     ask.Kind,
				AskedOf:  ask.AskedOf,
				Opened:   ask.Opened,
				Answered: ask.Answered,
				State:    ask.State,
			})
		}
	}

	// Build repositories, interning all paths & path sets.
	intern := window.NewPathInterner()
	var validationReasons []window.ValidationRemovalReason
	if len(data.repos) > 0 {
		w.Repositories = make(map[string]*window.Repository, len(data.repos))
		for _, repoName := range slices.Sorted(maps.Keys(data.repos)) {
			repoData := data.repos[repoName]
			wr, unreadable, valReasons, err := buildWindowRepo(repoName, repoData, manifest.Project, trace.issues, prToIssue, removalReasons, intern)
			if err != nil {
				return window.Window{}, fmt.Errorf("raw.Build: repository %s: %w", repoName, err)
			}
			w.Repositories[repoName] = wr
			w.Unreadable = append(w.Unreadable, unreadable...)
			validationReasons = append(validationReasons, valReasons...)
		}
	}
	w.Paths = intern.Paths
	w.PathSets = intern.PathSets

	// A window whose log holds no read of a pull request's merge state, as every window
	// recorded before the daemon's line for it does, gets one read at the end of each stretch
	// of work in which a head could conflict with its base (R2).
	buildStretchReads(&w)

	// Each input the collection could not read that the reader has not listed itself. One input
	// is one entry: where the reader reads the same input and says more of why it could not be
	// read — an ancestor whose events are missing, a ruleset history GitHub refused — its own
	// entry stands and the collection's is dropped, as is a cut history the directory's own
	// merges disprove.
	listed := make(map[string]bool, len(w.Unreadable))
	for _, entry := range w.Unreadable {
		listed[entry.Kind+"\x00"+entry.Subject] = true
	}
	reach := manifest.From.Add(-time.Duration(manifest.Before)).UTC()
	for _, entry := range manifest.Unread {
		if listed[entry.Kind+"\x00"+entry.Subject] || historyCoversTheReach(entry, data, reach) {
			continue
		}
		w.Unreadable = append(w.Unreadable, entry)
	}

	// Signals series: where the raw directory holds each signal, and the record of each.
	w.Signals = buildSignals(
		signalSpans(window.Span{From: reach, To: manifest.To.Add(time.Duration(manifest.After)).UTC()},
			len(data.logLines) > 0, len(data.launcher) > 0, data.provider),
		data.provider, killMatch, signalAsks, data.launcher != nil)

	// Validation section (only when removal reasons were matched/supplied).
	if len(validationReasons) > 0 {
		w.Validation = &window.Validation{RemovalReasons: validationReasons}
	}
	return w, nil
}

type prKey struct {
	repo string
	num  int
}

// repoRenames is the canonical name of each repository GitHub renamed, by the lower-case name an
// input of the window gives it: the renames the collection followed and recorded in the
// manifest, and the folds of a raw directory that holds one repository under two names, which a
// collection that followed none read twice.
type repoRenames map[string]string

// renamedRepositories is the renames the manifest records and the folds the raw directory gave.
func renamedRepositories(recorded []RawRenamed, folds []repoFold) repoRenames {
	renames := make(repoRenames, len(recorded)+len(folds))
	for _, rename := range recorded {
		renames[strings.ToLower(rename.From)] = rename.To
	}
	for _, fold := range folds {
		renames[strings.ToLower(fold.from)] = fold.to
	}
	return renames
}

// canonical is the name the window gives the repository: the one GitHub renamed it to where the
// name given is one it had before, else the name given.
func (r repoRenames) canonical(name string) string {
	if to, renamed := r[strings.ToLower(name)]; renamed {
		return to
	}
	return name
}

// key is the repository's canonical name as a pull request's key holds it, lower-case.
func (r repoRenames) key(name string) string {
	return strings.ToLower(r.canonical(name))
}

// renameInputs is each repository GitHub renamed among the window's inputs, by the name folded
// away: the renames the collection followed, and the folds of a directory that holds one
// repository under two names, which name how many pull requests both names hold, each kept once.
func renameInputs(recorded []RawRenamed, folds []repoFold) []window.UnreadableInput {
	inputs := make(map[string]window.UnreadableInput, len(recorded)+len(folds))
	for _, rename := range recorded {
		inputs[rename.From] = window.UnreadableInput{Kind: "repository", Subject: rename.From, Reason: "renamed",
			Detail: fmt.Sprintf("GitHub renamed it to %s, which the collection read it under", rename.To)}
	}
	for _, fold := range folds {
		pulls := "pull requests both names hold are"
		if fold.shared == 1 {
			pulls = "pull request both names hold is"
		}
		inputs[fold.from] = window.UnreadableInput{Kind: "repository", Subject: fold.from, Reason: "renamed",
			Detail: fmt.Sprintf("GitHub renamed it to %s; %d %s kept once", fold.to, fold.shared, pulls)}
	}
	listed := make([]window.UnreadableInput, 0, len(inputs))
	for _, from := range slices.Sorted(maps.Keys(inputs)) {
		listed = append(listed, inputs[from])
	}
	return listed
}

// readRemovalReasons reads the JSON array of RemovalReasonEntry objects at path, an input of the
// build beside the raw directory, and answers its lower-case hex sha256 beside it.
func readRemovalReasons(path string) ([]RemovalReasonEntry, string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, "", fmt.Errorf("read removal reasons %s: %w", path, err)
	}
	var entries []RemovalReasonEntry
	if err := json.Unmarshal(b, &entries); err != nil {
		return nil, "", fmt.Errorf("decode removal reasons %s: %w", path, err)
	}
	sum := sha256.Sum256(b)
	return entries, hex.EncodeToString(sum[:]), nil
}

// resolveParts snaps each configured RawPart's start to the first `legion daemon started` boot
// line at or after part.Start within the window's reach [Start, End], refusing any part that has
// no matching boot line in the reach.
func resolveParts(manifest RawManifest, logLines []LogLine) ([]window.Part, error) {
	if len(manifest.Parts) == 0 {
		return nil, errors.New("raw.json names no parts")
	}
	reachStart := manifest.From.Add(-time.Duration(manifest.Before)).UTC()
	reachEnd := manifest.To.Add(time.Duration(manifest.After)).UTC()

	var startedAt []time.Time
	for _, line := range logLines {
		if ds, ok := line.(DaemonStarted); ok {
			t := ds.Time.UTC()
			if !t.Before(reachStart) && !t.After(reachEnd) {
				startedAt = append(startedAt, t)
			}
		}
	}
	slices.SortFunc(startedAt, time.Time.Compare)

	parts := make([]window.Part, len(manifest.Parts))
	for i, rp := range manifest.Parts {
		if rp.Rule == "" {
			return nil, fmt.Errorf("part %d names no rule", i+1)
		}
		target := rp.Start.UTC()
		if i > 0 && target.Before(parts[i-1].From) {
			target = parts[i-1].From
		}
		idx := slices.IndexFunc(startedAt, func(t time.Time) bool { return !t.Before(target) })
		if idx < 0 {
			return nil, fmt.Errorf("part %d (%s, rule %s) starting at %s has no boot line in the window's reach [%s, %s]",
				i+1, rp.Release, rp.Rule, rp.Start.UTC().Format(time.RFC3339),
				reachStart.Format(time.RFC3339), reachEnd.Format(time.RFC3339))
		}
		parts[i] = window.Part{
			From:    startedAt[idx],
			Release: rp.Release,
			Commit:  rp.Commit,
			Rule:    rp.Rule,
		}
	}
	for i := range parts {
		if i+1 < len(parts) {
			parts[i].To = parts[i+1].From
		} else {
			parts[i].To = manifest.To.UTC()
		}
	}
	return parts, nil
}

func mergeCaps(configCaps, logCaps []window.CapAt) []window.CapAt {
	all := make([]window.CapAt, 0, len(configCaps)+len(logCaps))
	all = append(all, configCaps...)
	all = append(all, logCaps...)
	slices.SortStableFunc(all, func(a, b window.CapAt) int { return a.At.Compare(b.At) })
	var out []window.CapAt
	for _, c := range all {
		if len(out) > 0 && out[len(out)-1].Cap == c.Cap {
			continue
		}
		out = append(out, window.CapAt{At: c.At.UTC(), Cap: c.Cap})
	}
	return out
}

// issueWork is the phase moves and the work segments of the issue's visits, as a window holds
// them: one move for each visit the issue moved out of, and the work segment of each visit the
// trace gave one. Two readings take them: the issue a window is built from (buildWindowIssue),
// and the stretches of the issue's recorded work read from the daemon's lines alone
// (StretchEndsOfLines).
func issueWork(iss *issueTrace) ([]window.PhaseMove, []window.WorkSegment) {
	var moves []window.PhaseMove
	var segments []window.WorkSegment
	for _, v := range iss.visits {
		if v.out != nil {
			moves = append(moves, window.PhaseMove{
				At:           v.out.at,
				From:         string(v.out.from),
				To:           string(v.out.to),
				RecordedFrom: string(v.out.recordedFrom),
				RecordedTo:   string(v.out.recordedTo),
				Trigger:      string(v.out.trigger),
				Cause:        v.out.cause,
				Drop:         v.out.drop,
			})
		}
		if v.segment != nil {
			segments = append(segments, *v.segment)
		}
	}
	return moves, segments
}

func buildWindowIssue(iss *issueTrace, priorities resolvedPriorities) *window.Issue {
	wi := &window.Issue{
		Key:              iss.key,
		Project:          iss.project,
		Repo:             iss.repo,
		ResolvedPriority: priorities.courses[iss.key],
		Children:         iss.children,
		Gates:            iss.gates,
		Timeline: window.IssueTimeline{
			Entries:         iss.entries,
			Slots:           iss.slots,
			Turns:           iss.turns,
			Waits:           iss.waits,
			Pods:            iss.pods,
			Leaves:          iss.leaves,
			Lingers:         iss.lingers,
			Ready:           iss.ready,
			MergeForwards:   iss.mergeForwards,
			MergeStateReads: iss.mergeStateReads,
			QueueDrops:      iss.queueDrops,
			FreshRetries:    iss.freshRetries,
		},
	}

	wi.Timeline.Moves, wi.Timeline.Segments = issueWork(iss)

	// Holds from waits of kind "held".
	for _, w := range iss.waits {
		if w.Kind == window.WaitHeld {
			wi.Holds = append(wi.Holds, window.HoldSpan{
				Start:   w.Start,
				End:     w.End,
				EndedBy: w.EndedBy,
				From:    w.From,
				Role:    w.Role,
				Reason:  w.Reason,
			})
		}
	}

	// Courses over Dispatch events: priority, rank, status, labels, parent lifetimes, blocked_by lifetimes, asks.
	var (
		activeParent   string
		activeParentIx = -1
		activeBlockers = make(map[string]int) // blocker -> index in wi.BlockedBy
		asksByID       = make(map[string]int) // askID -> index in wi.Asks
	)

	for _, ev := range iss.dispatch {
		if ev.Issue != nil {
			st := ev.Issue
			prio := st.Priority.String()
			if len(wi.Priority) == 0 || wi.Priority[len(wi.Priority)-1].Priority != prio {
				wi.Priority = append(wi.Priority, window.PriorityAt{At: ev.At, Priority: prio})
			}
			if st.Rank != "" && (len(wi.Rank) == 0 || wi.Rank[len(wi.Rank)-1].Rank != st.Rank) {
				wi.Rank = append(wi.Rank, window.RankAt{At: ev.At, Rank: st.Rank})
			}
			if len(wi.Status) == 0 || wi.Status[len(wi.Status)-1].Status != st.Status {
				wi.Status = append(wi.Status, window.StatusAt{At: ev.At, Status: st.Status})
			}
			labels := slices.Clone(st.Labels)
			slices.Sort(labels)
			if len(wi.Labels) == 0 || !slices.Equal(wi.Labels[len(wi.Labels)-1].Labels, labels) {
				wi.Labels = append(wi.Labels, window.LabelsAt{At: ev.At, Labels: labels})
			}
			// Parent link lifetime.
			if st.Parent != activeParent {
				if activeParentIx >= 0 {
					wi.Parents[activeParentIx].To = ev.At
					activeParentIx = -1
				}
				activeParent = st.Parent
				if activeParent != "" {
					wi.Parents = append(wi.Parents, window.ParentLink{Parent: activeParent, From: ev.At})
					activeParentIx = len(wi.Parents) - 1
				}
			}
			// BlockedBy link lifetimes.
			current := make(map[string]bool, len(st.BlockedBy))
			for _, bKey := range st.BlockedBy {
				current[bKey] = true
				if _, open := activeBlockers[bKey]; !open {
					wi.BlockedBy = append(wi.BlockedBy, window.BlockLink{Blocker: bKey, From: ev.At})
					activeBlockers[bKey] = len(wi.BlockedBy) - 1
				}
			}
			for _, bKey := range slices.Sorted(maps.Keys(activeBlockers)) {
				if !current[bKey] {
					wi.BlockedBy[activeBlockers[bKey]].To = ev.At
					delete(activeBlockers, bKey)
				}
			}
		}
		if ev.Ask != nil {
			a := ev.Ask
			idx, ok := asksByID[a.ID]
			if !ok {
				wi.Asks = append(wi.Asks, window.Ask{
					ID:       a.ID,
					Kind:     a.Kind,
					Artifact: a.Artifact,
					AskedOf:  a.AskedOf,
					Opened:   ev.At,
					State:    a.State,
				})
				idx = len(wi.Asks) - 1
				asksByID[a.ID] = idx
			}
			ask := &wi.Asks[idx]
			if a.Kind != "" {
				ask.Kind = a.Kind
			}
			if a.Artifact != "" {
				ask.Artifact = a.Artifact
			}
			if a.AskedOf != "" {
				ask.AskedOf = a.AskedOf
			}
			if a.State != "" {
				ask.State = a.State
			}
			if ev.Type == "ask.answered" || ev.Type == "ask.resolved" {
				ask.Answered = ev.At
				ask.AnsweredBy = ev.Actor.ID
			}
		}
	}

	return wi
}

func buildWindowRepo(
	repoName string,
	r *rawRepoData,
	project string,
	issues map[string]*issueTrace,
	prToIssue map[prKey]string,
	removalReasons []RemovalReasonEntry,
	intern *window.PathInterner,
) (*window.Repository, []window.UnreadableInput, []window.ValidationRemovalReason, error) {
	wr := &window.Repository{}
	var unreadable []window.UnreadableInput
	var valReasons []window.ValidationRemovalReason

	// 1. Base commits and interned commit path sets.
	gitCommitPaths := make(map[string][]string, len(r.gitCommits))
	for _, c := range r.gitCommits {
		gitCommitPaths[c.SHA] = c.Paths
	}
	baseIndexBySHA := make(map[string]int)
	for _, m := range r.merges {
		if wr.BaseBranch == "" && m.Branch != "" {
			wr.BaseBranch = m.Branch
		}
		pathSet := -1
		if paths, ok := gitCommitPaths[m.SHA]; ok {
			pathSet = intern.Intern(paths)
		}
		baseIndexBySHA[m.SHA] = len(wr.BaseCommits)
		wr.BaseCommits = append(wr.BaseCommits, window.BaseCommit{
			SHA:       m.SHA,
			At:        m.At.UTC(),
			Committed: m.Committed.UTC(),
			Branch:    m.Branch,
			PR:        m.PR,
			Event:     m.Event,
			PathSet:   pathSet,
		})
	}
	for _, c := range r.gitCommits {
		if _, exists := baseIndexBySHA[c.SHA]; !exists {
			baseIndexBySHA[c.SHA] = len(wr.BaseCommits)
			wr.BaseCommits = append(wr.BaseCommits, window.BaseCommit{
				SHA:     c.SHA,
				Branch:  wr.BaseBranch,
				PathSet: intern.Intern(c.Paths),
			})
		}
	}

	// 2. Queue settings (from ruleset history or taken with refusal + MostGroupsAtOnce).
	for _, branch := range slices.Sorted(maps.Keys(r.rulesets)) {
		rs := r.rulesets[branch]
		if wr.BaseBranch == "" {
			wr.BaseBranch = branch
		}
		bq, hasQueue, err := ParseBranchRules(rs.BranchRules)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("branch rules for %s: %w", branch, err)
		}
		if !hasQueue {
			continue
		}
		in := SettingsInputs{Branch: bq, ReadAt: rs.ReadAt.UTC()}
		if len(rs.Ruleset) > 0 {
			parsedSet, err := ParseRuleset(rs.Ruleset)
			if err != nil {
				return nil, nil, nil, fmt.Errorf("ruleset for %s: %w", branch, err)
			}
			in.Ruleset = &parsedSet
		}
		for i, rawVer := range rs.HistoryVersions {
			ver, err := ParseRulesetVersion(rawVer)
			if err != nil {
				return nil, nil, nil, fmt.Errorf("ruleset history version %d for %s: %w", i+1, branch, err)
			}
			in.Versions = append(in.Versions, ver)
		}
		if rs.HistoryRefusal != "" {
			refusal, err := ParseRefusal([]byte(rs.HistoryRefusal))
			if err != nil {
				return nil, nil, nil, fmt.Errorf("ruleset history refusal for %s: %w", branch, err)
			}
			in.Refusal = &refusal
			unreadable = append(unreadable, window.UnreadableInput{
				Kind:    "ruleset-history",
				Subject: repoName + ":" + branch,
				Reason:  fmt.Sprintf("http-%d", refusal.Status),
				Detail:  refusal.Message,
			})
		}
		qs, err := ReadQueueSettings(in)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("read queue settings for %s: %w", branch, err)
		}
		for _, s := range qs {
			var params *window.QueueParams
			if s.Params != nil {
				p := window.QueueParams(*s.Params)
				params = &p
			}
			wr.QueueSettings = append(wr.QueueSettings, window.QueueSettings{
				Branch:         branch,
				From:           s.From,
				Params:         params,
				Source:         string(s.Source),
				ReadAt:         s.ReadAt,
				UnchangedSince: s.UnchangedSince,
			})
		}
		if most := MostGroupsAtOnce(r.mergeGroupRuns, branch); most.Count > 0 {
			wr.MostGroupsAtOnce = append(wr.MostGroupsAtOnce, window.GroupsAtOnce{Branch: branch, Count: most.Count, At: most.At})
		}
	}

	// 3. MergeGroups from merge_group Actions runs.
	wr.MergeGroups = buildMergeGroups(r.mergeGroupRuns)

	// 4. PullRequests.
	prNums := make(map[int]bool)
	for n := range r.pulls {
		prNums[n] = true
	}
	for n := range r.timelines {
		prNums[n] = true
	}
	for n := range r.gitPulls {
		prNums[n] = true
	}

	build := &repoBuild{
		repoName: repoName, lowerRepo: strings.ToLower(repoName), project: project,
		prRuns: indexRuns(r.pullRequestRuns), mgRuns: r.mergeGroupRuns,
		issues: issues, prToIssue: prToIssue, removalReasons: removalReasons,
		baseIndexBySHA: baseIndexBySHA, intern: intern, valReasons: &valReasons,
	}
	for _, num := range slices.Sorted(maps.Keys(prNums)) {
		pr := build.pullRequest(num, r.pulls[num], r.timelines[num], r.gitPulls[num])
		wr.PullRequests = append(wr.PullRequests, pr)
	}

	// 5. Pair verdicts (interning head SHAs into Repository.HeadSHAs).
	headIndex := make(map[string]int)
	internHead := func(sha string) int {
		if idx, ok := headIndex[sha]; ok {
			return idx
		}
		idx := len(wr.HeadSHAs)
		wr.HeadSHAs = append(wr.HeadSHAs, sha)
		headIndex[sha] = idx
		return idx
	}
	for _, pv := range r.pairVerdicts {
		wr.PairVerdicts = append(wr.PairVerdicts, window.PairVerdict{
			PR1:       pv.PR1,
			Head1:     internHead(pv.Head1),
			PR2:       pv.PR2,
			Head2:     internHead(pv.Head2),
			Conflict:  pv.Conflict,
			PathCount: pv.PathCount,
		})
	}

	// 6. Git missing inputs & pair missing inputs -> Unreadable.
	for _, m := range r.gitMissing {
		subject := repoName
		if m.PR > 0 {
			subject = fmt.Sprintf("%s#%d", repoName, m.PR)
		}
		if m.Head != "" {
			subject += "@" + m.Head
		}
		unreadable = append(unreadable, window.UnreadableInput{
			Kind:    "git",
			Subject: subject,
			Reason:  m.Reason,
			Detail:  m.Detail,
		})
	}
	for _, m := range r.pairMissing {
		unreadable = append(unreadable, window.UnreadableInput{
			Kind:    "git-pair",
			Subject: fmt.Sprintf("%s#%d+#%d", repoName, m.PR1, m.PR2),
			Reason:  m.Reason,
			Detail:  m.Detail,
		})
	}

	return wr, unreadable, valReasons, nil
}

func buildMergeGroups(runs []Run) []window.MergeGroup {
	byBranch := make(map[string]*window.MergeGroup)
	for _, run := range runs {
		if run.Group == nil {
			continue
		}
		mg, ok := byBranch[run.HeadBranch]
		if !ok {
			mg = &window.MergeGroup{
				PullRequest: run.Group.PullRequest,
				Base:        run.Group.Base,
				BaseSHA:     run.Group.BaseSHA,
				HeadBranch:  run.HeadBranch,
			}
			byBranch[run.HeadBranch] = mg
		}
		start := run.Started
		if start.IsZero() {
			start = run.Created
		}
		if mg.Start.IsZero() || start.Before(mg.Start) {
			mg.Start = start
		}
		if run.Updated.After(mg.End) {
			mg.End = run.Updated
		}
		mg.Runs = append(mg.Runs, toCheckRun(run))
	}
	out := make([]window.MergeGroup, 0, len(byBranch))
	for _, branch := range slices.Sorted(maps.Keys(byBranch)) {
		mg := byBranch[branch]
		slices.SortStableFunc(mg.Runs, func(a, b window.CheckRun) int {
			return cmp.Or(a.Created.Compare(b.Created), cmp.Compare(a.ID, b.ID))
		})
		mg.Conclusion = groupConclusion(mg.Runs)
		out = append(out, *mg)
	}
	slices.SortStableFunc(out, func(a, b window.MergeGroup) int {
		return cmp.Or(a.Start.Compare(b.Start), strings.Compare(a.HeadBranch, b.HeadBranch))
	})
	return out
}

func groupConclusion(runs []window.CheckRun) string {
	hasSuccess, hasCancelled := false, false
	last := ""
	for _, r := range runs {
		switch r.Conclusion {
		case "failure", "timed_out", "action_required":
			return r.Conclusion
		case "cancelled":
			hasCancelled = true
		case "success":
			hasSuccess = true
		}
		if r.Conclusion != "" {
			last = r.Conclusion
		}
	}
	if hasCancelled {
		return "cancelled"
	}
	if hasSuccess {
		return "success"
	}
	return last
}

func toCheckRun(r Run) window.CheckRun {
	return window.CheckRun{
		ID:         r.ID,
		Name:       r.Name,
		HeadSHA:    r.HeadSHA,
		Status:     r.Status,
		Conclusion: r.Conclusion,
		Attempt:    r.Attempt,
		Created:    r.Created,
		Started:    r.Started,
		Ended:      r.Updated,
	}
}

// runIndex is a repository's Actions runs by what a pull request matches them on: the places
// of the runs that name each pull request number, and the places of the runs of each head
// commit, each list ascending. One index is read for the repository, since every one of its
// pull requests asks the same runs.
type runIndex struct {
	runs   []Run
	byPull map[int][]int
	byHead map[string][]int
}

// indexRuns reads the runs into the index a pull request's checks are taken from.
func indexRuns(runs []Run) *runIndex {
	index := &runIndex{runs: runs, byPull: map[int][]int{}, byHead: map[string][]int{}}
	for at, run := range runs {
		for _, num := range run.PullRequests {
			index.byPull[num] = append(index.byPull[num], at)
		}
		index.byHead[run.HeadSHA] = append(index.byHead[run.HeadSHA], at)
	}
	return index
}

// matching is the places of the runs of that pull request: those that name its number and
// those of one of the heads given, each place once, in the order the runs stand in.
func (x *runIndex) matching(num int, heads map[string]int) []int {
	places := slices.Clone(x.byPull[num])
	for head := range heads {
		places = append(places, x.byHead[head]...)
	}
	slices.Sort(places)
	return slices.Compact(places)
}

// repoBuild is what the build of one repository's pull requests reads beside the facts of each
// pull request of its own: the repository's name as GitHub writes it and in lower case, the
// project the window is of, the runs of its pull requests and of its merge groups, the issues
// the trace holds with the issue each pull request is of, GitHub's own removal reasons, the
// place of each base commit, the window's paths, and the validation's removal reasons, which
// the build adds each comparison to.
type repoBuild struct {
	repoName, lowerRepo string
	project             string
	prRuns              *runIndex
	mgRuns              []Run
	issues              map[string]*issueTrace
	prToIssue           map[prKey]string
	removalReasons      []RemovalReasonEntry
	baseIndexBySHA      map[string]int
	intern              *window.PathInterner
	valReasons          *[]window.ValidationRemovalReason
}

// pullRequest is one pull request of the repository as the window holds it, from what GitHub
// served of it, its timeline, and git's reading of its heads.
func (b *repoBuild) pullRequest(num int, pull PullRequest, timeline []TimelineEvent, gitPull *GitPull) window.PullRequest {
	issue := b.prToIssue[prKey{repo: b.lowerRepo, num: num}]
	if issue == "" && strings.HasPrefix(pull.HeadRef, "legion/") {
		candidate := strings.TrimPrefix(pull.HeadRef, "legion/")
		if iss, ok := b.issues[candidate]; ok && iss.project == b.project {
			issue = candidate
		}
	}

	wpr := window.PullRequest{
		Number:       num,
		Issue:        issue,
		OtherProject: issue == "",
		State:        pull.State,
		Author:       pull.Author,
		Base:         pull.BaseRef,
		Created:      pull.Created,
		Closed:       pull.Closed,
		Merged:       pull.Merged,
		MergeCommit:  pull.MergeCommit,
	}
	if gitPull != nil {
		if wpr.Base == "" {
			wpr.Base = gitPull.Base
		}
		if wpr.MergeCommit == "" {
			wpr.MergeCommit = gitPull.Merge
		}
		wpr.BaseChanges = slices.Clone(gitPull.BaseChanges)
	}

	// Heads: from gitPull (with interned PathSet and base-index Verdicts), augmented with timeline
	// commits/force-pushes and pull.HeadSHA.
	headSeen := make(map[string]int)
	if gitPull != nil {
		for _, gh := range gitPull.Heads {
			pathSet := -1
			if gh.Read() {
				pathSet = b.intern.Intern(gh.Paths)
			}
			var verdicts []window.HeadVerdict
			for _, v := range gh.Verdicts {
				baseIdx, ok := b.baseIndexBySHA[v.Base]
				if !ok {
					continue
				}
				verdicts = append(verdicts, window.HeadVerdict{
					Base:      baseIdx,
					Conflict:  v.Conflict,
					PathCount: v.PathCount,
				})
			}
			headSeen[gh.SHA] = len(wpr.Heads)
			wpr.Heads = append(wpr.Heads, window.PRHead{
				SHA:       gh.SHA,
				At:        gh.At.UTC(),
				From:      gh.From,
				Tip:       gh.Tip,
				MergeBase: gh.MergeBase,
				PathSet:   pathSet,
				Verdicts:  verdicts,
			})
		}
	}
	for _, ev := range timeline {
		switch ev.Kind {
		case EventCommitted, EventForcePushed:
			if ev.Commit == "" {
				continue
			}
			if _, ok := headSeen[ev.Commit]; !ok {
				from := GitHeadCommit
				if ev.Kind == EventForcePushed {
					from = GitHeadForcePush
				}
				headSeen[ev.Commit] = len(wpr.Heads)
				wpr.Heads = append(wpr.Heads, window.PRHead{
					SHA:     ev.Commit,
					At:      ev.At.UTC(),
					From:    from,
					PathSet: -1,
				})
			}
		case EventReviewed:
			wpr.Reviews = append(wpr.Reviews, window.Review{
				ID:    ev.ID,
				At:    ev.At.UTC(),
				Actor: ev.Actor,
				Head:  ev.Commit,
				State: ev.State,
			})
		case EventMerged:
			if wpr.Merged.IsZero() {
				wpr.Merged = ev.At.UTC()
			}
			if wpr.MergeCommit == "" && ev.Commit != "" {
				wpr.MergeCommit = ev.Commit
			}
		case EventBaseChanged:
			if !slices.ContainsFunc(wpr.BaseChanges, ev.At.Equal) {
				wpr.BaseChanges = append(wpr.BaseChanges, ev.At.UTC())
			}
		}
	}
	if pull.HeadSHA != "" {
		if _, ok := headSeen[pull.HeadSHA]; !ok {
			headSeen[pull.HeadSHA] = len(wpr.Heads)
			wpr.Heads = append(wpr.Heads, window.PRHead{
				SHA:     pull.HeadSHA,
				At:      pull.Created.UTC(),
				PathSet: -1,
			})
		}
	}
	slices.SortStableFunc(wpr.Heads, func(a, b window.PRHead) int {
		return cmp.Or(a.At.Compare(b.At), strings.Compare(a.SHA, b.SHA))
	})
	slices.SortFunc(wpr.BaseChanges, time.Time.Compare)

	// Checks from pull_request runs matching this PR number or any of its head SHAs.
	for _, at := range b.prRuns.matching(num, headSeen) {
		wpr.Checks = append(wpr.Checks, toCheckRun(b.prRuns.runs[at]))
	}
	slices.SortStableFunc(wpr.Checks, func(a, b window.CheckRun) int {
		return cmp.Or(a.Created.Compare(b.Created), cmp.Compare(a.ID, b.ID))
	})

	// Queue stays from timeline added_to_merge_queue / removed_from_merge_queue events.
	wpr.QueueStays = b.queueStays(num, wpr.MergeCommit, timeline)
	return wpr
}

// queueStays is each stay of the pull request in the repository's merge queue its timeline
// shows, with the cause of each removal: GitHub's own reason where the window holds one, and
// the classifier's otherwise, with the two kept apart for the window's validation.
func (b *repoBuild) queueStays(pr int, prMergeCommit string, timeline []TimelineEvent) []window.QueueStay {
	var stays []window.QueueStay
	var open *window.QueueStay
	for _, ev := range timeline {
		switch ev.Kind {
		case EventAddedToQueue:
			stays = append(stays, window.QueueStay{Entered: ev.At.UTC()})
			open = &stays[len(stays)-1]
		case EventRemovedFromQueue:
			if open == nil {
				stays = append(stays, window.QueueStay{})
				open = &stays[len(stays)-1]
			}
			classifier := ClassifyRemoval(pr, ev, timeline, b.mgRuns, "")
			ghReason := matchRemovalReason(b.removalReasons, b.lowerRepo, pr, ev.ID, ev.At)

			open.Exited = ev.At.UTC()
			open.EventID = ev.ID
			if ghReason != "" {
				ghCause := ClassifyRemoval(pr, ev, timeline, b.mgRuns, ghReason)
				open.ExitCause = string(ghCause.Class)
				open.ExitCauseSource = window.ExitCauseGitHub
				open.GitHubReason = ghReason
				*b.valReasons = append(*b.valReasons, window.ValidationRemovalReason{
					Repo:            b.repoName,
					PR:              pr,
					EventID:         ev.ID,
					At:              ev.At.UTC(),
					GitHubReason:    ghReason,
					GitHubClass:     string(ghCause.Class),
					ClassifierClass: string(classifier.Class),
				})
			} else {
				open.ExitCause = string(classifier.Class)
				open.ExitCauseSource = window.ExitCauseClassifier
			}
			if open.ExitCause == string(RemovalMerged) {
				open.Merged = true
				open.MergeCommit = mergeCommitNear(timeline, ev.At, prMergeCommit)
			}
			open = nil
		}
	}
	return stays
}

func matchRemovalReason(entries []RemovalReasonEntry, lowerRepo string, pr int, eventID int64, at time.Time) string {
	for _, e := range entries {
		if strings.ToLower(e.Repo) != lowerRepo || e.PR != pr {
			continue
		}
		if e.EventID != 0 && eventID != 0 {
			if e.EventID == eventID {
				return e.Reason
			}
			continue
		}
		if !e.At.IsZero() && e.At.Sub(at).Abs() <= time.Second {
			return e.Reason
		}
	}
	return ""
}

func mergeCommitNear(timeline []TimelineEvent, at time.Time, fallback string) string {
	for _, ev := range timeline {
		if ev.Kind == EventMerged && ev.At.Sub(at).Abs() <= mergeAtRemoval && ev.Commit != "" {
			return ev.Commit
		}
	}
	return fallback
}

// signalSpans is where the raw directory holds each signal of R11, read from the inputs each
// signal is made of: the daemon's own lines carry the share of its slot holders standing idle,
// the wait of its merge queues and the asks of the project, which the collection gathers over
// the window's whole reach; the launcher's lines carry the memory guard's kills over that same
// reach; and the provider's own record carries its headroom over the minutes it holds, a minute
// it lacks inside them reading as a minute of no record. A signal the directory holds no input
// of is held nowhere, and a rule that admits by it reads no value there.
func signalSpans(reach window.Span, lines, launcher bool, provider []ProviderMinute) map[string][]window.Span {
	recorded := map[string][]window.Span{}
	if lines {
		for _, name := range []string{signals.Idle, signals.Queue, signals.Approvals} {
			recorded[name] = []window.Span{reach}
		}
	}
	if launcher {
		recorded[signals.Kills] = []window.Span{reach}
	}
	if len(provider) > 0 {
		first, last := provider[0].Minute.UTC(), provider[0].Minute.UTC()
		for _, minute := range provider[1:] {
			at := minute.Minute.UTC()
			first, last = earliest(first, at), latest(last, at)
		}
		recorded[signals.Provider] = []window.Span{{From: first, To: last.Add(time.Minute)}}
	}
	if len(recorded) == 0 {
		return nil
	}
	return recorded
}

// earliest and latest are the earlier and the later of two moments.
func earliest(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// historyCoversTheReach says whether entry is a cut history of a base branch whose own merges,
// which the raw directory holds, reach back past the window's reach. A collection wrote that
// entry whenever its walk ran to the bound of GitHub's listing, which the walk of any branch
// older than that bound does, so such an entry names no input the window lacks.
func historyCoversTheReach(entry window.UnreadableInput, data *rawDirData, reach time.Time) bool {
	if entry.Reason != "cut-history" {
		return false
	}
	name, branch, named := strings.Cut(entry.Subject, ":")
	repo := data.repos[name]
	if !named || repo == nil {
		return false
	}
	return slices.ContainsFunc(repo.merges, func(merge RawMerge) bool {
		return merge.Branch == branch && !walkedAt(merge).After(reach)
	})
}

// walkedAt is the moment the walk of a branch's history read a commit at: its committer's time,
// and its merge time where the directory holds no committer's time.
func walkedAt(merge RawMerge) time.Time {
	if merge.Committed.IsZero() {
		return merge.At
	}
	return merge.Committed
}

func buildSignals(
	recorded map[string][]window.Span,
	provider []ProviderMinute,
	killMatch KillMatch,
	asks []window.SignalAsk,
	hasLauncher bool,
) window.SignalSeries {
	s := window.SignalSeries{
		Recorded: recorded,
		Asks:     asks,
	}
	for _, m := range provider {
		minute := window.ProviderMinute(m)
		minute.Minute = minute.Minute.UTC()
		s.Provider = append(s.Provider, minute)
	}
	for _, k := range killMatch.Both {
		s.Kills = append(s.Kills, window.GuardKill{At: k.At, Pod: k.Pod, Role: k.Role, PID: k.PID, Source: "both"})
	}
	for _, k := range killMatch.LauncherOnly {
		s.Kills = append(s.Kills, window.GuardKill{At: k.At, Pod: k.Pod, Role: k.Role, PID: k.PID, Source: "launcher"})
	}
	for _, k := range killMatch.DaemonOnly {
		s.Kills = append(s.Kills, window.GuardKill{At: k.At, Pod: k.Pod, Role: k.Role, PID: k.PID, Source: "daemon"})
	}
	slices.SortStableFunc(s.Kills, func(a, b window.GuardKill) int { return a.At.Compare(b.At) })
	if hasLauncher || len(s.Kills) > 0 {
		s.KillMatch = &window.KillMatchSummary{
			Both:         len(killMatch.Both),
			LauncherOnly: len(killMatch.LauncherOnly),
			DaemonOnly:   len(killMatch.DaemonOnly),
		}
	}
	return s
}
