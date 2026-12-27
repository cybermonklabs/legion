package memoryguard

import (
	"cmp"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/termsafe"
)

// The guard's log lines. Each starts with linePrefix and carries `key=value` fields: sizes in
// bytes, times in RFC 3339 UTC, and a process's name (processName) last and quoted, so a reader
// takes everything from `executable="` to the line's last quote whatever the name holds; the
// processesLine alone names its processes in JSON instead (below). No line prints a process's
// arguments. A process the guard cannot read has its unreadLine once, settings the launcher refuses
// their refusedLine, and a process the kill failed on its killFailedLine once, so a kill that fails
// is never retried unseen at every reading. A stop that repeats has its stoppedLine at most once in
// each stoppedEvery, and the line written counts in left_out the stopped lines left out since the
// one before it (stopRise).
//
// A process the guard cannot read is one whose stat, exe, ns/pid or smaps did not read (a scan's
// unread; a missing exe or ns/pid of a process that has not ended among them), or one the kill
// failed on: the guard never ends it, since it cannot tell what it is or rank it. The
// stoppedLine's last field, unread_processes, names each of them in pid order, comma-separated:
// `<pid>:<bytes>` for one whose stat reads a state other than Z and whose smaps reads, and `<pid>`
// for every other, whose smaps does not read, whose stat did not read, or whose stat reads Z (a
// zombie leader's smaps reads 0 under gVisor while a live thread holds the process's memory, and
// `<pid>:0` would read as a size); `none` where there is none (INFRA-3531 R3 of spec versions 29
// and 30). Its unread is the sum of the sizes that field names. The field comes after every field
// the line carried before it, so a reader of those fields reads them as it did.
//
// The sizes the guard reads at each reading in the band below the mark and after a kill write no
// line: they decide the order of the next kill (rank), whose endedLine names the process it ended,
// with the size it read of it at the reading it decided on: for a first kill of a rise that the
// band's held reads decided at the reading at the mark (endHeld), the band's last reading, unless
// the reading at the mark read that process's smaps (rereadHeld, startedSince, readOn), and for
// every other kill the reading it is sent at. The line's reading is always the one the kill is sent
// at. Its rule and sizes, which come before the executable so that the name stays last, say why
// that process was first (INFRA-3531 R3 of spec version 31): rule is the measure of the order of ends
// that put it first, or the urgent rule for a process ended beside the first at a reading at or
// above the urgent share, one that grew over the window or, where the decision holds a process that
// is not new to the stay, one of the sets the urgent rule ends for the stay, grown since the stay's
// first kill, started during the stay and no fork with memory of its own, or new to it with memory
// of its own, which at the reading at the mark the read-on after the first kill can read
// (ruleUrgent, spec versions 39, 41, 42, 43 and 46), or, at such a reading after a kill, one the
// guard read at the reading before that grew since that kill, which the reads again before the full
// read end (endKnown, spec version 43), or a first kill of a reading of the wait where those sets
// are the one reason to act and the order puts another process first (urgentFirst, spec version
// 46), or the agent rule for a role's agent, which an issue pod's guard ends where it would
// otherwise give the rise up (ruleAgent), or the since-stop rule for a process an issue pod's guard
// ended after it gave the rise up, at a reading 1% of the limit or more above the lowest since
// then, as the process it may end that grew the most since the give-up, by 1% of the limit or more
// (ruleSinceStop), or the warm-up rule for a process of the CodeGraph warm-up set that a decision
// the order of ends ranks ended first, in one batch, before every other process it ranks
// (ruleWarmUp), and sizes where the sizes the guard chose it by came from: the
// decision's for each kill of the reading, the reading's own for an agent's and for one of the
// since-stop rule.
// Its less_parent, after sizes, is how much of its size its rank did
// not count (INFRA-3531 R1 of spec version 33): for a fork that runs its parent's executable with
// its parent's arguments, its parent being one the guard has read in this stay, its parent's size
// at the guard's latest read of the parent, or its own size where that is less, so that size less
// less_parent is the size it ranked by where the order ranks it by size (candidate.lessParent); 0 for
// every other process and for a process the guest kernel killed. The line's size is always the
// process's own. An agent's ended line is still one stopped process to a reader that counts each
// line matching `^launcher: memory guard: ended pid=[0-9]+ role=[^ ]+ `, as agent-infra's
// infraPodGuardLogFilter does.
//
// Its new_read, after less_parent, says what the reads at the reading at the mark read of the
// processes new to the stay, those the band read once at its last reading and those started
// since it (INFRA-3531 R1 of spec versions 31, 32 and 34), for a first kill decided where no held
// process had grown by the band's reads, or at a reading at or above the urgent share, where the
// mark reads the band's growers again whatever the held reads show (endHeld, spec version 39),
// whatever its sizes: `<reached>:<own>`, how many of those processes they read the smaps of,
// and of them how many rank above nothing, holding memory of their own after the fork discount,
// their identity read again (newRead, reidentify); each process ended beside the first at an
// urgent reading carries the first's. A first kill sent before the search at an urgent reading,
// where a held process grew (endHeld, spec version 43), carries what every read at the mark read,
// the search's among them, since its line comes after every kill of the reading and the decision
// is one. At an urgent reading in a stay with history every kill of the reading at the mark
// carries the read-on's reads too, the reads after the first kill through the processes new to the
// stay that the reads before it did not reach, up to one interval from the reading (readOn, spec
// version 43): in the replay of `4g-t4latepool-r3` each of its six kills says `new_read=6:6`. So
// `new_read=3:0` reads that the mark read three processes new to the stay, each a fork whose
// parent's size covers its own, and growth since the stay's first kill or size decided, and `new_read=0:0` that it
// read none. It is `-` where the kill was decided on no read at the mark: a first kill on the
// band's held reads alone, one of them having grown by them, below the urgent share, every kill on
// a reading's own assessment (act), every kill after a kill of the rise among them, and a process
// the guest kernel killed.
//
// Its warm_up and first, after new_read, name the decision the kill is of, which the line has no
// field of its own for: its reading is a byte count, which two decisions can share.
// warm_up is the whole size, in bytes, of the largest CodeGraph warm-up set among the processes
// the decision ranked or chose from, each process at the size that decision read it at and a killed
// process that has not exited left out (leaveOut), taken before the decision's first kill, of
// equal sets the one whose warm-up has the lower pid, whether or not it holds the floor; `none`
// where none of those processes is of a set (warmUpNone), as at every decision of the controller
// pod's guard, whose classifier marks no set. It is the same on every line of the decision. first
// is `yes` on the line of the decision's first kill sent and `no` on every other line of it
// (firstYes, firstNo), so a reader tells two decisions at one reading apart, each with its own
// `first=yes`. The processes line names a running warm-up as `node`, and only warm_up tells that a
// decision passed over one. A process the guest kernel killed writes `-` for both, since no
// decision of the guard's chose it. The two come after every field before them and before the
// executable, so that the name stays last and the line's start is unchanged.
//
// The processesLine is the line of one scan of every process the pod shows, protected ones among
// them (scanLargest), written at the guard's reading after the scan ended (takeScan), or when Run
// returns for a scan that ended after its last reading, and one line more for each hour in which no
// hour scan finished, right after that hour's hourLine (closeWindow).
// Its fields: trigger, what started the scan (triggerHour and the rest, below); window, the start
// of the hour the scan started in; at, reading and limit, the reading it started at; named, how
// many processes its list names; rest_count and rest_bytes, the count and the sum of every other
// process the scan read, below processesFloor, past processesMost or past the room the line has
// (processesLineBytes); unread, the processes whose smaps it could not read and that had not
// ended, and the pids whose stat it could not read; left_out, the hour and band scans not started
// since the processesLine before it because a scan was running (startScans, hour), where a kill or
// a stopped scan that comes then waits for the slot instead and counts in none (wantScan). Its
// last three fields are JSON (encoding/json, compact, no HTML character escaped): no_role, the
// `{"count":…,"bytes":…}` of every process of no role the scan read; roles, an object from each
// role to the same over every process of that role the scan read, named or not; processes, an
// array of `{"pid":…,"role":…,"size":…,"cpu_ms":…,"executable":…}`, the scan's largest process
// first whatever its size, then each other of processesFloor or more, the largest first and of
// equal sizes the lower pid first, processesMost in all at most, and none that would make the line
// processesLineBytes long or longer. role is the classifier's, JSON null for no role and never in
// roles, so a role named `none`, a valid role name, and no role never share a total; the present
// lines keep their own `none` (roleName). cpu_ms is the process's CPU time in milliseconds since it
// started, user and system over all its threads, from the stat the scan listed it by
// (Process.cpuTicks), and JSON null where that stat's utime or stime did not parse, never 0.
// executable is processName's, at most shimwire.MemoryKillExecutableBytes, so it takes at most
// twice that in the array: 64 entries of names of 255 quotes, each with a role of 32 characters,
// the longest a role name may be (claim.IsRoleName), come to more than 40,000 bytes, and such a
// line names 63 and counts the 64th in the rest (processesLineOf). The list is the line's last
// field, and a reader parses each of those three fields as one JSON value, the list running to the
// line's end, so a name's quotes, backslashes, commas and spaces, which processName leaves as they
// are, read back as they are. An hourLine's processesLine is the last processesLine before it with
// its window and trigger hour, whose first process is the hourLine's largest; where no hour scan of
// that hour finished, it is the one after it, which names no process and gives the hour's high as
// its reading.
// processesLineOf writes the fields after limit, processesTail, after the guard's processesLine and
// after the guest watch's guestProcessesLine, each its own prefix and its own trigger, window, at,
// reading and limit, so a reader reads either line by one rule.
//
// The scanLine follows each processesLine a finished scan wrote, the loop's next line after it
// (takeScan), with that scan's trigger and at, so a reader joins the two by them: elapsed is how
// long the scan took by the guard's clock, from its goroutine's start to its end, the listing, the
// classifier and every process's smaps and descriptors among it, protected processes included, as
// a Go duration rounded to the millisecond. It follows the processesLine in the guard's own lines;
// in the container's log another writer's line, the census's or a role's, can come between the
// two. It is a line of its own rather than a field of the processesLine so that a reader of that
// line, which reads its fields in their order and its list to the line's end, reads it as before
// (dispatch://INFRA-9324). The processesLine no scan wrote, an hour's in which no hour scan
// finished (closeWindow), has none. The controller pod's guard writes it as an issue pod's does.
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

// The census's lines (Census), each behind linePrefix with `key=value` fields as the guard's own
// are, the root's name last and quoted. censusLine is one role at one census: window, the start of
// the UTC hour of the census; at, the census's start by its clock; role, the classifier's, and `-`
// for the processes of no role, and no_role, `yes` for those and `no` for every role, so a role
// named `none` or `-` and no role never share a series, as the processesLine's no_role and roles
// keep them apart; count, how many processes of the role the census listed, protected ones among
// them; largest_tree, how many processes the role's largest command tree holds (commandTrees), 0
// where the role has none; previous_count and previous_largest_tree, the role's highest count and
// largest tree at its censuses of the hour before this one, `-` at its first census of the hour;
// elapsed, how long this census took, from its start to the end of its counting, and
// hour_max_elapsed, the longest a census of the hour has taken so far, this one included, a
// running maximum and not the hour's final one, each a Go duration rounded to the millisecond;
// dropped, how many censusLines, the rows of the roles alone, the census dropped since the last one
// it queued for its writer, because the queue was full; and root_pid and root, the largest tree's
// root by its pid and its name (processName), 0 and "" where the role has no tree. A census writes
// it for a role at the role's first census of the hour and at each census where the role's count or
// its largest tree passes the hour's high, and for every role at a census that took longer than its
// rest of censusEvery, so a role whose processes hold or fall writes nothing while the censuses
// keep their time. censusUnreadLine is a census that could not list the processes, queued once
// until a listing reads again and tried again at the next failed listing where the queue was full,
// and censusOffLine a census that panicked, after which the census takes no other, queued where
// the queue has room within censusWriterWait. Both are best-effort: a writer held in a write can
// keep the queue full, and then they are lost.
const (
	censusLine = linePrefix + `census window=%s at=%s role=%s no_role=%s count=%d largest_tree=%d previous_count=%s previous_largest_tree=%s` +
		` elapsed=%s hour_max_elapsed=%s dropped=%d root_pid=%d root="%s"`
	censusUnreadLine = linePrefix + "census unread reason=%v"
	censusOffLine    = linePrefix + "census off reason=%s"
)

// The processesLine's trigger, what started its scan: triggerHour, a new high of the hour 1% of the
// limit above the high its last hour scan started at (hour), and an hour in which no hour scan
// finished (closeWindow); triggerBand, the first reading of a stay at or above the band's start and
// then one in each bandScanEvery while the stay lasts (startScans); triggerKill, the first kill of a
// rise or of a step after a give-up that was sent, once its lines are written (decideReading);
// triggerStopped, a stopped line the guard wrote, after its reads (stopRise). The guest watch's
// guestProcessesLine has two of them: triggerHour beside each of its hour lines
// (Guest.closeWindow), and triggerKill after each process the guest kernel killed, named or not
// (Guest.writeOwed).
const (
	triggerHour    = "hour"
	triggerBand    = "band"
	triggerKill    = "kill"
	triggerStopped = "stopped"
)

// processesFloor is the least size of a process the processesLine names beside its scan's largest,
// 16 MiB, and processesMost the most processes it names: the processes that hold a pod's resting
// level are of that size or more, an Oh My Pi daemon broker of about 79 MB and the test Postgres
// and `legion` of 50 MB to 110 MB each among them, and a small process of a fan-out counts in the
// rest; six roles of four such processes each are 24.
const (
	processesFloor = 16 << 20
	processesMost  = 64
)

// processesLineBytes is the length every processes line stays under: the longest record Cloud
// Logging was measured to give back whole as one entry ("The lines" in
// docs/kubernetes/the-memory-guard-in-an-issue-pod.md).
const processesLineBytes = 40000

// processEntry is one process of the processesLine's list as its JSON gives it: Role nil for a
// process of no role, and CPUMilliseconds nil for a process whose stat gave no CPU time, each of
// which the JSON writes null.
type processEntry struct {
	PID             int     `json:"pid"`
	Role            *string `json:"role"`
	Size            uint64  `json:"size"`
	CPUMilliseconds *uint64 `json:"cpu_ms"`
	Executable      string  `json:"executable"`
}

// roleTotal is how many processes of a role, or of no role, a processesLine counts, and the sum of
// their sizes.
type roleTotal struct {
	Count int    `json:"count"`
	Bytes uint64 `json:"bytes"`
}

// processesLineOf is the processes line of ps, the processes one scan read, in the order
// rankScanned leaves them (scanLargest, and the guest watch's Guest.sizeAll): head, the line's
// prefix and its fields up to limit, then processesTail with unread and leftOut. Its list names the
// first process whatever its size, then each other of processesFloor or more, processesMost in all
// at most, and stops before an entry that would make the line processesLineBytes long or longer,
// so long names and a long role cost the list its last entries and never the line its bound; each
// process it does not name counts in rest_count and rest_bytes. no_role and roles sum each role
// over every process of ps, named or not, the processes of no role apart. A scan that read none
// gives none named, an empty list and empty roles.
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

// rankScanned puts ps in the order a processes line lists them (processesLineOf): the largest
// first and of equal sizes the lower pid first, so the first is the scan's largest.
func rankScanned(ps []scannedProcess) {
	slices.SortFunc(ps, func(x, y scannedProcess) int {
		return cmp.Or(cmp.Compare(y.size, x.size), cmp.Compare(x.key.pid, y.key.pid))
	})
}

// jsonField is v as one of a line's JSON fields: compact, with no HTML character escaped, so a `<`
// in a name stays one byte, and no newline. encoding/json fails only on a value of a kind none of
// processesLineOf's holds, a channel, a function or a NaN among them.
func jsonField(v any) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return strings.TrimSuffix(b.String(), "\n")
}

// The two reasons a rise is given up on. A rise is given up with reasonNothingToEnd where, at the
// reading the guard would end a process at, the processes it may end hold less than the floor
// between them, or there are none. It is given up with reasonNotFallen where the wait after a
// kill has passed with the reading not below the reading at the kill, and either no process the
// guard may end has grown since that kill (grownSinceKill) and, at a reading at or above the urgent
// share in a stay with history, none is of the sets the urgent rule ends for the stay, grown since
// the stay's first kill, started during the stay and no fork with memory of its own, or new to it
// with memory of its own (urgentFirst), or they hold less than the floor: the guard goes on after a
// kill that lowered nothing only while one of them has grown since it (INFRA-3531 R1 of spec
// version 25) or, at such a reading, one is of those sets, which the urgent rule ends (spec
// versions 43 and 46, verification version 36). So below the urgent share a rise that is a
// protected process's own, which no kill of the guard's lowers, ends at most one process before
// this reason; at or above it, in a stay with history, it can also end each process of those sets,
// at the reading of that kill or at a later reading of the wait at or above that share.
const (
	reasonNotFallen    = "not fallen"
	reasonNothingToEnd = "nothing to end"
)

// The ended line's rule, the measure of the order of ends (rank) that put the ended process first:
// ruleGrew, it grew over growthWindow by growthNoise or more, the most of those that did; ruleNew,
// none grew so, and it added the most memory during this stay in the band as a process new to the
// stay, read at most once at the readings of the stay before the one decided on
// (candidate.newToStay), that holds memory of its own, by its rank size: a fork whose parent's size
// covers its own ranks at nothing and does not count as new, and its line names the measure that
// put it first (candidate.inNewTier, INFRA-3531 R1 of spec version 34); ruleGrewSinceKill, none
// grew so, and it added the most memory during the stay as a process the stay read before, by its
// growth since the first kill of this stay in the band, a stay that a dip below the mark in the
// band does not end (spec versions 34 and 37; candidate.sinceFirstKill), the two ranked together by
// what each added (candidate.addedInStay; dispatch://INFRA-9312, the owner's proxy's decision of
// 2026-12-19 11:39Z); ruleLargest, none of these applies and it is the largest. ruleUrgent is a
// process ended beside the first at a reading at or above the urgent share, the mark plus half the
// distance from the mark to the limit, where the guard ends every process the urgent rule ends
// (urgentEnds): each that grew over the window and, where the decision holds a process that is not
// new to the stay, each of the sets of the stay (endsInStay), each with its line, the first naming
// its own measure, or the warm-up rule for each of a warm-up set's batch
// that went first (ruleWarmUp), and each other this rule (endUrgent, INFRA-3531 R1 of
// spec versions 39, 41, 42 and 46, the last by INFRA-3368's architect's decisions of
// 2026-11-20T13:55Z, 14:00Z, 14:05Z and 14:58Z; `4g-latepool-4tpqx`, and `4g-r15latepool-r206`),
// and, at the reading at the mark, those the read-on after the first kill reads up to one interval
// from the reading (readOn, spec version 43; `4g-t4latepool-r3`). At such a reading after a kill
// the guard also ends by this rule, as it reads them again before the full read, the processes it
// read at the reading before that grew since that kill, and after the first of those kills each
// process it reads that the urgent rule ends (urgentEnds), but the first of its kills, whose line
// names its own rule of the order (endKnown, spec versions 43 and 46; the tester's run r17 at 41d4f45b). And
// where, at such a reading, those sets are the one reason to act, the first kill goes to the first
// process in the order that the urgent rule ends at that reading, one that grew over the window or
// one of those sets, and not to a process the rule does not end, as a pool's parent flat since
// before the stay's first kill; its line names this rule only where the order put such a process
// before it, and its own rule of the order otherwise (urgentFirst, spec version 46). Where every process is new
// to the stay, it ends the window's growers alone beside the first.
// ruleAgent is a role's agent, the Oh My Pi process its shim started, that an issue pod's guard
// ended where it would otherwise give the rise up: where the processes it may end held less than
// the floor, or where the wait after a kill had passed with the reading not fallen. It is the agent
// that grew the most since the base scan of the stay in the band, by the floor or more, of a role
// whose newest acknowledgement carried AgentKills, one at a reading (endAgent); its sizes are the
// reading's, and its report's cause is shimwire.MemoryKillCauseGuardAgent.
// ruleSinceStop is a process an issue pod's guard ended after it gave the rise up, while the
// reading stayed at or above the mark, at a reading 1% of the limit or more above the lowest since
// the give-up, where what it may end held less than the floor: the process it may end that grew the
// most over its size at the give-up, by 1% of the limit or more, whatever the others hold, a process
// the give-up's table did not list by its pid and start time counting its whole size, one at a
// reading (endSinceStop); its sizes are the reading's, and its report's cause is the guard's own.
// ruleKernel is a process the guest kernel killed (Guest), which the kernel chose by rules of its
// own.
// ruleWarmUp is a process of a CodeGraph warm-up set (Class.WarmUp) that a decision the order of
// ends ranks ended before every other process it ranks: the largest set among the decision's
// processes whose whole sizes hold the floor between them, of equal sets the one whose warm-up has
// the lower pid, ended in one batch, the warm-up first and the rest of the set in the decision's
// order (sendRanked). Every kill of that batch names it, the first's among them.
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

// The ended line's warm_up where none of the decision's processes is of a warm-up set
// (warmUpSet.field), and its first: firstYes for the decision's first kill sent, firstNo for every
// other kill of the decision (reportKills).
const (
	warmUpNone = "none"
	firstYes   = "yes"
	firstNo    = "no"
)

// The ended line's sizes, where the sizes the ended process was chosen by came from: sizesBand, the
// band's held reads alone, at the first reading at or above the mark (endHeld); sizesReread, those
// and the smaps of held processes read again at that reading (rereadHeld); sizesSearch, those and
// the smaps of processes started since the band's last reading that the reading at the mark found
// (startedSince); sizesReading, the assessment of the reading the kill is sent at (act), as every
// kill after a kill of the rise and every first kill the band's reads cannot decide has; at an
// urgent reading of the wait the smaps the guard reads again before the full read are among them,
// since that reading's assessment takes them (endKnown).
// sizesKernel is a process the guest kernel killed, by sizes of its own.
const (
	sizesBand    = "band"
	sizesReread  = "reread"
	sizesSearch  = "search"
	sizesReading = "reading"
	sizesKernel  = "kernel"
)

// The guest watch's lines (Guest). Each starts with guestPrefix and carries `key=value` fields as
// the guard's do, each figure the watch cannot read written `-`; a process the guest kernel killed
// has the guard's own endedLine, so a reader finds a process stopped for memory by one line,
// whichever stopped it. The start line names the cgroup's version, its directory, v2's
// memory.oom.group and the starting score; a watch with no readable kill counter has its
// guestKillsUnnamedLine once, and one with no readable starting score or /proc its guestOffLine
// once. Such a watch goes on scanning, so a step of it that panics later writes a second one, with
// the panic; a watch whose step panicked (Guest's step) writes nothing more. A watch that
// reads the kill counter and does not wake on the file-modified event of memory.events (Guest's
// wake) has its guestWakeOffLine once, with the reason: its cgroup is v1, whose memory.oom_control
// raises no such event, or the watch of the event could not start, or it ended, with the error
// that ended it; the watch then reads the counter at its scans alone. The kills of a burst of the
// counter's rises that no process was named for by the wait's end, since none showed the kernel's
// kill, or more showed it at one pass than kills were pending, or each that showed it was of a
// role whose session had ended (Guest's sessionEnded), and every kill of a rise where the watch
// reads no /proc, have one guestKilledUnnamedLine, which names no process: the count of those
// kills, the counter's total, and the pod's memory at the burst's first rise, the fields an
// endedLine gives it (reading, counter, shmem and limit). A process whose score write failed has
// its guestScoreFailedLine once, with the score the write would have set.
//
// The guestProcessesLine is the guard's processesLine with the watch's prefix, its fields in the
// same order (processesTail, processesLineOf), each from one read of every process the pod
// shows, made as it is written (Guest.writeProcesses). One comes right after each
// guestHourLine, trigger hour, and one after each process the guest kernel killed, trigger kill:
// after the kill's endedLine where the watch named it, and after the guestKilledUnnamedLine where
// it did not, one for each kill that line counts, all in the order of the kills. The watch's scan
// writes those once its own work is done, the scan whose pass wrote the kill or the first scan
// after the wake that did (Guest.writeOwed). window is the start of the hour the line is written
// for, the hour its hour line closes or the hour its kill's line is written in; at is the time of
// its read, and reading and limit are the cgroup's usage and limit read then, before the
// processes, each `-` where it does not read, as the hour line writes them. Each process's size is
// its RssAnon plus its RssShmem, its resident anonymous and shared memory (statusSize); unread
// counts the processes whose status did not read or lacks those lines, and the pids whose stat the
// read could not read; left_out is 0, since each line's read is made as it is written and none is
// left out. A watch that reads no /proc writes each line with no process.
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

// roleName is a class's role as a line names it: `none` outside every role.
func roleName(role string) string {
	if role == "" {
		return "none"
	}
	return role
}

// stamp is t as a line writes it.
func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// processName is how every line and every report names p: the base name of its executable, the
// `exe` link the scan read, or its stat name (comm) where the scan could not read that link,
// escaped and cut to shimwire.MemoryKillExecutableBytes (termsafe.Escaped). It holds none of p's arguments,
// and the guard masks nothing: an argument is text the process chose, and it may hold a credential
// no masking rule names, such as a positional password, while the role that started the process
// already has its arguments (dispatch://INFRA-3557, W4).
func processName(p *Process) string {
	name := p.Name
	if p.Exe != "" {
		name = filepath.Base(p.Exe)
	}
	return termsafe.Escaped(name, shimwire.MemoryKillExecutableBytes)
}
