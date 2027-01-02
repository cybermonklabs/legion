package memoryguard

import (
	"cmp"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/termsafe"
)

const (
	linePrefix     = "launcher: memory guard: "
	startedLine    = linePrefix + "started act_percent=%d floor_percent=%d wait=%s interval=%s limit=%d reading=%d"
	settingsLine   = linePrefix + "settings act_percent=%d floor_percent=%d wait=%s interval=%s"
	noSettingsLine = linePrefix + "off: the daemon's acknowledgement carries no settings"
	refusedLine    = linePrefix + "settings refused: %v; nothing changes"
	endedLine      = linePrefix + `ended pid=%d role=%s size=%d reading=%d counter=%d shmem=%d limit=%d rule=%s sizes=%s less_parent=%d new_read=%s warm_up=%s first=%s executable="%s"`
	stoppedLine    = linePrefix + "stopped for this rise reason=%s reading=%d endable=%d protected=%d unread=%d unheld=%d limit=%d left_out=%d unread_processes=%s"
	hourLine       = linePrefix + "hour start=%s end=%s reading_high=%d reading_high_at=%s reading_low=%d counter_high=%d counter_low=%d" +
		` largest_pid=%d largest_role=%s largest_size=%d largest_executable="%s"`
	offLine        = linePrefix + "off reason=%s"
	unreadLine     = linePrefix + "unread pid=%d reason=%v"
	killFailedLine = linePrefix + "kill failed pid=%d reason=%v"
	processesLine  = linePrefix + "processes trigger=%s window=%s at=%s reading=%d limit=%d"
	processesTail  = " named=%d rest_count=%d rest_bytes=%d unread=%d left_out=%d no_role=%s roles=%s processes=%s"
	scanLine       = linePrefix + "scan trigger=%s at=%s elapsed=%s"
)

const (
	censusLine = linePrefix + `census window=%s at=%s role=%s no_role=%s count=%d largest_tree=%d previous_count=%s previous_largest_tree=%s` +
		` elapsed=%s hour_max_elapsed=%s dropped=%d root_pid=%d root="%s"`
	censusUnreadLine = linePrefix + "census unread reason=%v"
	censusOffLine    = linePrefix + "census off reason=%s"
)

const (
	triggerHour    = "hour"
	triggerBand    = "band"
	triggerKill    = "kill"
	triggerStopped = "stopped"
)

const (
	processesFloor = 16 << 20
	processesMost  = 64
)

const processesLineBytes = 40000

type processEntry struct {
	PID             int     `json:"pid"`
	Role            *string `json:"role"`
	Size            uint64  `json:"size"`
	CPUMilliseconds *uint64 `json:"cpu_ms"`
	Executable      string  `json:"executable"`
}

type roleTotal struct {
	Count int    `json:"count"`
	Bytes uint64 `json:"bytes"`
}

func processesLineOf(head string, ps []scannedProcess, unread, leftOut int) string {
	var noRole roleTotal
	roles := map[string]roleTotal{}
	var restBytes uint64
	for _, p := range ps {
		restBytes += p.size
		if p.class.Role == "" {
			noRole.Count++
			noRole.Bytes += p.size
			continue
		}
		total := roles[p.class.Role]
		total.Count++
		total.Bytes += p.size
		roles[p.class.Role] = total
	}
	noRoleField, rolesField := jsonField(noRole), jsonField(roles)
	tail := func(named int, restBytes uint64, list string) string {
		return fmt.Sprintf(processesTail, named, len(ps)-named, restBytes, unread, leftOut, noRoleField, rolesField, list)
	}
	var list []string
	listBytes := len("[]")
	for len(list) < len(ps) && len(list) < processesMost && (len(list) == 0 || ps[len(list)].size >= processesFloor) {
		p := &ps[len(list)]
		e := processEntry{PID: p.key.pid, Size: p.size, Executable: p.executable}
		if p.class.Role != "" {
			e.Role = &p.class.Role
		}
		if p.cpuRead {
			ms := p.cpuTicks * uint64(clockTick/time.Millisecond)
			e.CPUMilliseconds = &ms
		}
		entry := jsonField(e)
		grown := listBytes + len(entry)
		if len(list) > 0 {
			grown += len(",")
		}
		if len(head)+len(tail(len(list)+1, restBytes-p.size, ""))+grown >= processesLineBytes {
			break
		}
		list, listBytes, restBytes = append(list, entry), grown, restBytes-p.size
	}
	return head + tail(len(list), restBytes, "["+strings.Join(list, ",")+"]")
}

func rankScanned(ps []scannedProcess) {
	slices.SortFunc(ps, func(x, y scannedProcess) int {
		return cmp.Or(cmp.Compare(y.size, x.size), cmp.Compare(x.key.pid, y.key.pid))
	})
}

func jsonField(v any) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return strings.TrimSuffix(b.String(), "\n")
}

const (
	reasonNotFallen    = "not fallen"
	reasonNothingToEnd = "nothing to end"
)

const (
	ruleGrew          = "grew"
	ruleNew           = "new"
	ruleGrewSinceKill = "grew-since-kill"
	ruleLargest       = "largest"
	ruleUrgent        = "urgent"
	ruleAgent         = "agent"
	ruleSinceStop     = "since-stop"
	ruleKernel        = "kernel"
	ruleWarmUp        = "warm-up"
)

const (
	warmUpNone = "none"
	firstYes   = "yes"
	firstNo    = "no"
)

const (
	sizesBand    = "band"
	sizesReread  = "reread"
	sizesSearch  = "search"
	sizesReading = "reading"
	sizesKernel  = "kernel"
)

const (
	guestPrefix            = "launcher: guest memory: "
	guestStartLine         = guestPrefix + "start cgroup=%s dir=%s oom_group=%s score=%s"
	guestOffLine           = guestPrefix + "off reason=%s"
	guestKillsUnnamedLine  = guestPrefix + "kills unnamed reason=%v"
	guestWakeOffLine       = guestPrefix + "wake off reason=%s"
	guestKilledUnnamedLine = guestPrefix + "killed unnamed count=%d oom_kill=%d reading=%d counter=%d shmem=%d limit=%d"
	guestScoreFailedLine   = guestPrefix + "score failed pid=%d start_time=%d score=%d reason=%v"
	guestHourLine          = guestPrefix + "hour start=%s end=%s current=%s current_high=%s current_high_at=%s" +
		" working_set=%s working_set_high=%s working_set_high_at=%s anon=%s file=%s inactive_file=%s shmem=%s limit=%s" +
		" oom_kills=%s unnamed=%s raised=%s unraised=%s"
	guestProcessesLine = guestPrefix + "processes trigger=%s window=%s at=%s reading=%s limit=%s"
)

func roleName(role string) string {
	if role == "" {
		return "none"
	}
	return role
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func processName(p *Process) string {
	name := p.Name
	if p.Exe != "" {
		name = filepath.Base(p.Exe)
	}
	return termsafe.Escaped(name, shimwire.MemoryKillExecutableBytes)
}
