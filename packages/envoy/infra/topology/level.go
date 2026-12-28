package topology

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/staticcensus"
)

// loginLevels is what a run is told of the login level, the number from which on each login service
// that signs a client in denies it the protected families it is no writer of. Its fields are set
// together. The zero value knows no level, so each row that adds a protected capture is owed.
type loginLevels struct {
	// denying is the first level that denies the family of a row, 0 where none does.
	denying func(row staticcensus.Family) int
	// setting is the level that the stack's setting names, 0 where it names none.
	setting int
	// servers reads the level that each server of the hub enforces, by the server's name, for
	// captures that need the level needed. An error is no reading, and says why there is none: a
	// client still open that a login service below needed signed in is a reason too.
	servers func(ctx context.Context, needed int) (map[string]int, error)
}

func (l loginLevels) known() bool { return l.denying != nil }

// levelWait is what families still wait for, with why ending where their names follow. The zero
// value waits for nothing.
type levelWait struct {
	why      string
	families []string
	// unread is whether the wait is for a reading of the servers, not for a higher level in one.
	unread bool
}

func (w levelWait) waits() bool { return w.why != "" }

func (w levelWait) String() string { return w.why + strings.Join(w.families, ", ") }

func (w levelWait) naming(family string) string {
	if slices.Contains(w.families, family) {
		return w.why + family
	}
	return w.String()
}

const (
	levelWaiting  = "waiting for the auth service: "
	noLevelReason = levelWaiting + "this release cannot read that it denies "
)

func (l loginLevels) needed(table familyTable, family string) int {
	if !l.known() {
		return 0
	}
	needed := 0
	for _, row := range table.families {
		if !contracts.FilterCovers(row.Capture, family) {
			continue
		}
		level := l.denying(row)
		if level <= 0 {
			return 0
		}
		needed = max(needed, level)
	}
	return needed
}

// ofSetting returns the level that families need together, and what they wait for by the stack's
// setting alone.
func (l loginLevels) ofSetting(table familyTable, families []string) (int, levelWait) {
	needed := 0
	var undenied, above []string
	for _, family := range families {
		level := l.needed(table, family)
		switch {
		case level == 0:
			undenied = append(undenied, family)
		case level > l.setting:
			above = append(above, family)
		}
		needed = max(needed, level)
	}
	switch {
	case len(undenied) > 0:
		return needed, levelWait{why: noLevelReason, families: undenied}
	case len(above) > 0:
		return needed, levelWait{families: above,
			why: fmt.Sprintf("%sthe stack's setting names login level %d, and it takes login level %d to deny ", levelWaiting, l.setting, needed)}
	}
	return needed, levelWait{}
}

func (l loginLevels) ofServers(ctx context.Context, needed int, families []string) levelWait {
	servers, err := l.servers(ctx, needed)
	if err == nil && len(servers) == 0 {
		err = errors.New("it holds no server")
	}
	if err != nil {
		return levelWait{families: families, unread: true,
			why: fmt.Sprintf("%sno reading of the login level that the hub's servers enforce (%v), and it takes login level %d to deny ", levelWaiting, err, needed)}
	}
	var below []string
	for _, server := range slices.Sorted(maps.Keys(servers)) {
		if servers[server] < needed {
			below = append(below, fmt.Sprintf("%s enforces login level %d", server, servers[server]))
		}
	}
	if len(below) > 0 {
		return levelWait{families: families,
			why: fmt.Sprintf("%sof the hub's servers, %s, and it takes login level %d to deny ", levelWaiting, strings.Join(below, ", "), needed)}
	}
	return levelWait{}
}

func (l loginLevels) wait(ctx context.Context, table familyTable, families []string) levelWait {
	needed, wait := l.ofSetting(table, families)
	if wait.waits() {
		return wait
	}
	return l.ofServers(ctx, needed, families)
}

// captureJudge judges the captures a row adds (reconcile.Withholding), for apply and check alike.
type captureJudge struct {
	levels loginLevels
	deny   *denyRead
	cut    bool
}

func newCaptureJudge(levels loginLevels, pod podInput, configMap func(configMapName) configMaps) captureJudge {
	return captureJudge{levels: levels, cut: pod.expect == postCut,
		deny: &denyRead{table: releasedFamilies(), pod: pod, configMap: configMap}}
}

func (j captureJudge) judge(ctx context.Context, captures []string) reconcile.Verdict {
	families := gatedBy(captures)
	if len(families) == 0 {
		return reconcile.Verdict{}
	}
	needed, wait := j.levels.ofSetting(j.deny.table, families)
	if wait.waits() {
		return reconcile.Verdict{Outcome: reconcile.CapturesOwed, Why: wait.String()}
	}
	faults := faultsOf(j.deny.judge(ctx, captures))
	// The servers are read last, since a server can come back at a lower level while the deny read
	// waits for the cluster's API.
	if wait := j.levels.ofServers(ctx, needed, families); wait.waits() {
		outcome := reconcile.CapturesAwaited
		if wait.unread && j.cut {
			outcome = reconcile.CapturesOwed
		}
		return reconcile.Verdict{Outcome: outcome, Why: wait.String()}
	}
	if faults != "" {
		return reconcile.Verdict{Outcome: reconcile.CapturesRefused, Why: faults}
	}
	return reconcile.Verdict{}
}

// faultsOf names each distinct fault once, with its families: an unset input is a fault of them all.
func faultsOf(verdicts []familyVerdict) string {
	var faults []string
	families := map[string][]string{}
	for _, verdict := range verdicts {
		if len(verdict.reasons) == 0 {
			continue
		}
		fault := strings.Join(verdict.reasons, "; ")
		if len(families[fault]) == 0 {
			faults = append(faults, fault)
		}
		families[fault] = append(families[fault], verdict.family)
	}
	for i, fault := range faults {
		faults[i] = "no capture of " + strings.Join(families[fault], ", ") + ": " + fault
	}
	return strings.Join(faults, "; ")
}
