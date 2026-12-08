package raw

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"time"
)

// SettingsSource is where a merge queue's settings come from.
type SettingsSource string

const (
	// SettingsHistory is settings read from a version of the ruleset's history, in force from that
	// version's time on.
	SettingsHistory SettingsSource = "history"
	// SettingsTaken is settings read at collection from the branch's rules, taken for the whole
	// window because GitHub refused the ruleset's history: the window names them as taken.
	SettingsTaken SettingsSource = "taken"
)

// QueueSettings is a merge queue's settings from a moment on, with their source. Params is nil
// where the queue's ruleset held no merge queue rule from then on.
type QueueSettings struct {
	// From is when the settings came into force: their version's time; zero for taken settings,
	// which stand for the whole window.
	From   time.Time
	Params *QueueParams
	Source SettingsSource
	// ReadAt is when the collector read taken settings, and UnchangedSince the ruleset's last change
	// as the collector read it, from which on they are known to have held; each zero for settings
	// of the history, and UnchangedSince zero where the ruleset was not read.
	ReadAt         time.Time
	UnchangedSince time.Time
}

// SettingsInputs is what the collector read of a merge queue's settings: each version of its
// ruleset's history read whole, or GitHub's refusal of the history; and the branch's merge queue
// rule read at ReadAt, with the ruleset where it was read too.
type SettingsInputs struct {
	Versions []RulesetVersion
	Refusal  *Refusal
	Branch   BranchQueue
	ReadAt   time.Time
	Ruleset  *Ruleset
}

// ReadQueueSettings is the merge queue's settings over time. Where the collector read the
// ruleset's history, they are the settings of each version from its time on, oldest first. Where
// GitHub refused the history, they are the settings of the branch's merge queue rule read at
// collection, named taken, known to hold from the ruleset's last change on where the ruleset was
// read. It refuses inputs that hold both versions and a refusal, or neither; a version not read
// whole; two versions of one time; and taken settings with no time of their read.
func ReadQueueSettings(in SettingsInputs) ([]QueueSettings, error) {
	switch {
	case in.Refusal != nil && len(in.Versions) > 0:
		return nil, errors.New("the queue's settings hold both versions of the ruleset's history and GitHub's refusal of it")
	case in.Refusal != nil:
		if in.ReadAt.IsZero() {
			return nil, errors.New("the queue's taken settings name no time they were read")
		}
		params := in.Branch.Params
		taken := QueueSettings{Params: &params, Source: SettingsTaken, ReadAt: in.ReadAt}
		if in.Ruleset != nil {
			taken.UnchangedSince = in.Ruleset.Updated
		}
		return []QueueSettings{taken}, nil
	case len(in.Versions) == 0:
		return nil, errors.New("the queue's settings hold no version of the ruleset's history and no refusal of it")
	}
	versions := slices.SortedFunc(slices.Values(in.Versions), func(a, b RulesetVersion) int { return a.Updated.Compare(b.Updated) })
	settings := make([]QueueSettings, 0, len(versions))
	for i, version := range versions {
		switch {
		case version.State == nil:
			return nil, fmt.Errorf("the version %d of the ruleset was not read whole, so its settings are not known", version.ID)
		case i > 0 && version.Updated.Equal(versions[i-1].Updated):
			return nil, fmt.Errorf("the versions %d and %d of the ruleset are of one time", versions[i-1].ID, version.ID)
		}
		settings = append(settings, QueueSettings{From: version.Updated, Params: version.State.MergeQueue, Source: SettingsHistory})
	}
	return settings, nil
}

// GroupsAtOnce is the most groups of a merge queue whose runs were in progress at one moment, and
// the first moment that many were: the evidence, beside taken settings, of the build limit that
// ran.
type GroupsAtOnce struct {
	Count int
	At    time.Time
}

// MostGroupsAtOnce is the most groups of the merge queue of base whose runs were in progress at
// one moment, from the merge_group runs: a group is in progress from the start of its first run to
// the last update of its last (Run.Group names the group), and a group that ends as another starts
// is not counted with it.
func MostGroupsAtOnce(runs []Run, base string) GroupsAtOnce {
	type span struct{ start, end time.Time }
	groups := make(map[string]span)
	for _, run := range runs {
		if run.Group == nil || run.Group.Base != base {
			continue
		}
		start := run.Started
		if start.IsZero() {
			start = run.Created
		}
		s, seen := groups[run.HeadBranch]
		if !seen || start.Before(s.start) {
			s.start = start
		}
		if run.Updated.After(s.end) {
			s.end = run.Updated
		}
		groups[run.HeadBranch] = s
	}
	type edge struct {
		at    time.Time
		delta int
	}
	edges := make([]edge, 0, 2*len(groups))
	for _, s := range groups {
		edges = append(edges, edge{s.start, 1}, edge{s.end, -1})
	}
	// At one moment an end comes before a start, so two groups that only touch are never counted
	// together.
	slices.SortFunc(edges, func(a, b edge) int { return cmp.Or(a.at.Compare(b.at), cmp.Compare(a.delta, b.delta)) })
	var most GroupsAtOnce
	count := 0
	for _, e := range edges {
		count += e.delta
		if count > most.Count {
			most = GroupsAtOnce{Count: count, At: e.at}
		}
	}
	return most
}
