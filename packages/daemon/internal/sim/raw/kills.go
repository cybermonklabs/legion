package raw

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// GuardKillEvent is one process kill by an issue pod's memory guard, from either the launcher's
// log or the daemon's GuardKill log line.
type GuardKillEvent struct {
	At   time.Time
	Pod  string
	Role string
	PID  int
}

// KillMatch matches launcher memory guard kills against daemon GuardKill lines kill by kill.
type KillMatch struct {
	Both         []GuardKillEvent
	LauncherOnly []GuardKillEvent
	DaemonOnly   []GuardKillEvent
}

// killMatchWithin is the maximum time gap allowed between the launcher's kill line and the
// daemon's logged receipt of that kill.
const killMatchWithin = time.Minute

// MatchKills matches launcher memory guard `ended` lines against daemon GuardKill lines with empty
// Cause (the memory guard's own cause) by pod, role, pid and time within killMatchWithin.
func MatchKills(launcher []LauncherLine, logLines []LogLine) (KillMatch, error) {
	var lKills []GuardKillEvent
	for i, line := range launcher {
		guard, ok, err := ParseMemoryGuard(line.Text)
		if err != nil {
			return KillMatch{}, fmt.Errorf("launcher line %d: %w", i+1, err)
		}
		if !ok || !guard.Kill() {
			continue
		}
		pid, _ := guard.PID()
		lKills = append(lKills, GuardKillEvent{At: line.Time.UTC(), Pod: line.Pod, Role: guard.Role(), PID: pid})
	}
	slices.SortStableFunc(lKills, func(a, b GuardKillEvent) int { return a.At.Compare(b.At) })

	var dKills []GuardKillEvent
	for _, line := range logLines {
		told, ok := line.(GuardKill)
		if !ok || told.Cause != "" {
			continue
		}
		pod := claimPod(told.Claim.Token, string(told.Claim.Role))
		dKills = append(dKills, GuardKillEvent{At: told.Time.UTC(), Pod: pod, Role: string(told.Claim.Role), PID: told.PID})
	}
	slices.SortStableFunc(dKills, func(a, b GuardKillEvent) int { return a.At.Compare(b.At) })

	type identity struct {
		pod, role string
		pid       int
	}
	unmatched := make(map[identity][]int)
	for i, k := range dKills {
		id := identity{k.Pod, k.Role, k.PID}
		unmatched[id] = append(unmatched[id], i)
	}
	taken := make([]bool, len(dKills))
	var match KillMatch
	for _, k := range lKills {
		id := identity{k.Pod, k.Role, k.PID}
		nearest, gap := -1, killMatchWithin
		for _, i := range unmatched[id] {
			if apart := dKills[i].At.Sub(k.At).Abs(); !taken[i] && apart <= gap {
				nearest, gap = i, apart
			}
		}
		if nearest < 0 {
			match.LauncherOnly = append(match.LauncherOnly, k)
			continue
		}
		taken[nearest] = true
		match.Both = append(match.Both, k)
	}
	for i, k := range dKills {
		if !taken[i] {
			match.DaemonOnly = append(match.DaemonOnly, k)
		}
	}
	return match, nil
}

// claimPod extracts the pod name from a role claim token (`legion-<project>-<issue>-<role>` ->
// `legion-<project>-<issue>`).
func claimPod(token, role string) string {
	if role != "" {
		if pod, ok := strings.CutSuffix(token, "-"+role); ok {
			return pod
		}
	}
	return token
}
