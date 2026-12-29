//go:build catchupload

package loadrun

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"hash/fnv"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

const (
	fullFanout = "FULL_FANOUT"

	fullMailPrefix = "mail."
	fullLivePrefix = "live."
	fullLogPrefix  = "log."

	// The headers of a copy: the message that it came from, as <log>/<sequence>, and the number of the
	// copy before it.
	fullFromHeader   = "Full-From"
	fullBeforeHeader = "Full-Before"
	// fullToHeader is the header of a message in the log with its recipients, each a session and its rights.
	fullToHeader = "Full-To"

	fullLogFirst = 1_000_000_000

	fullMailboxBytes = 137_000_000_000
	fullPresent      = 21_700
	fullAway         = 4_250
	fullLongAway     = 50
	fullAwayUnread   = 116
	fullLongUnread   = 1_900
	// fullEmpty is the sessions of the empty mailbox for each of two settings, which cannot share them: once
	// one has a new copy its mailbox is not empty.
	fullEmpty  = 200
	fullOutage = 40
	// fullOldHeld is 4 GiB of the reader's memory. A copy that it holds takes 7,567 bytes of it, more than twice its size.
	fullOldHeld = 4 << 30 / 7567
	// fullOldHeldLeast is 2 GiB. There the worst case has no reserve: with four hours of mail, every row made anew and
	// answers that get lost it takes as long as a session may wait.
	fullOldHeldLeast = 2 << 30 / 7567
	// fullOldAhead is as many copies as a consumer brings in the 73 ms that a new one takes.
	fullOldAhead = 3300
	// fullOldNear is the mail of 4.6 hours at ten times today's traffic.
	fullOldNear  = 4_000_000
	fullNear     = 100_000
	fullStopping = 100
	// With +far fullFar sessions have fullFarCopies each that are older than the mail of the others. In production it is the
	// mail of days, too much to store for a run. The reader takes them for far ones by a border that lies nearer, and its
	// code is the same.
	fullFar        = 20
	fullFarCopies  = 1000
	fullBlockBytes = 8 << 20
	// The server forgets which subjects a block holds once nobody has asked for 2 minutes, and a restart
	// can leave it knowing all of them.
	fullForgets = 2*time.Minute + 15*time.Second

	// A writer renews its mark every 2 seconds, and another takes over once it has stood still for 7, as
	// fan-out's owners do.
	fullRenew     = 2 * time.Second
	fullLease     = 7 * time.Second
	fullFollowFor = 15 * time.Minute

	// fullAgain is how long a session waits behind a wrong search, and every session behind shifted numbers, before the
	// writer asks again.
	fullAgain = 30 * time.Second
	// fullOwnWait is how long a writer asks for its own newest copy. It has to have time for all of fullAsks at a slow
	// server.
	fullOwnWait = time.Minute

	fullTwoPasses = 4*time.Minute + 30*time.Second

	fullAllParts = "load,takeover,still,stop,kill,away,back"
	// fullSlow is the part of the busiest two minutes on slow disks. No full run waits for it.
	fullSlow = "slow"
	// fullSyncFloor is a synced write of production's disks in busy hours, and fullReadFloor their time for each MiB of a
	// block, 42 ms for one of 8 MiB.
	fullSyncFloor = 2600 * time.Microsecond
	fullReadFloor = 5200 * time.Microsecond

	// fullWriterProcs is how many processors a writer uses at most.
	fullWriterProcs = 4
	// A full run needs always alone, since production's servers sync every write. 2m is there to compare with.
	fullAllSettings   = "always"
	fullKnownSettings = "always,2m"
	fullAllControls   = "search,pace,condition,number,hold,message"

	// Without the pace, less than a quarter of the sessions that are through after so long says that the
	// limit of 40 minutes is missed for certain.
	fullPaceLook = 15 * time.Minute
)

// fullShares is who gets a copy: the share of the copies that go to a session whose last copy lies at
// least so many copies back.
var fullShares = [3]struct {
	back  float64
	share float64
}{{144_000, 0.063}, {864_000, 0.009}, {5_200_000, 0.0013}}

var (
	fullDisks    = flag.String("full.disk", "", "directories on disks that take the stores, one for all three servers or one for each, separated by commas; empty takes the temporary directory")
	fullScale    = flag.Float64("full.scale", 1, "the size of the mailbox, of its sessions, of the overwrites and of every distance, as a share of the full run's; below 1 a run is no result")
	fullTime     = flag.Float64("full.time", 1, "the length of each part, of a heartbeat and of each wait that is no bound, as a share of the full run's")
	fullRate     = flag.Float64("full.rate", 1, "the writes a second, as a share of the full run's")
	fullSync     = flag.String("full.sync", fullAllSettings, "sync_interval of the servers, one after the other on the same store: always, 2m or both separated by a comma")
	fullParts    = flag.String("full.parts", fullAllParts, "the parts that run with each setting: load is parts 1 and 2 with the busy session and the empty mailbox, back part 3, away part 4 with the ended copies, takeover part 5, still part 6, stop and kill part 7; back runs once every other part is over with all settings; slow, which no full run needs, is the busiest two minutes and the three after them")
	fullControls = flag.String("full.control", "", "what is broken on purpose, separated by commas, each run after the parts on the same store, also where these ended early: "+fullAllControls)
	fullPasses   = flag.Duration("full.passes", fullTwoPasses, "time between a restart and the steady load, long enough for two of the server's passes over its files, which it makes every 2 minutes whatever the length of a part")
	fullSeenFile = flag.String("full.seen", "", "the controls.tsv that the call with the controls wrote; without one that has each of them seen at full size, a full run does not end as passed")
	fullNearOf   = flag.Uint64("full.near", 0, "how many of the newest copies a replica reads itself, whatever the size of the run")
	fullHourOf   = flag.Int("full.outage", 0, "how many copies each session finds when all come back; 0 is an hour")
	fullBacks    = flag.String("full.backs", "", "how part 3 runs, one time after the other, separated by commas; each is copy, page or collect, what a session confirms; +even spreads first questions evenly over 200 seconds, +quiet has all sessions connect and ask a minute later, +wide gives each server 4 processors, +kill, +stops, +cut, +late and +far are KillReader, StopEarly, CutOldest, ServerLate and FarAway, the last one with neither +stops nor +cut; collect+writing, which takes no further word, has fan-out begin to write the hour as all sessions come back, where every other form has it stored before, and its times are reported and not judged")
	fullLook     = flag.Duration("full.look", fullPaceLook, "time after which the control of the pace ends where less than a quarter of the sessions are through; a full run takes no shorter one")
	fullReturn   = flag.Duration("full.return", fullReturnWithin, "how long the files of a server that part 7 stopped may take until they hold the mailbox; a full run takes no other one")
	fullHalted   = flag.Duration("full.halted", 0, "how long the server that part 7 stopped is halted as soon as NATS calls it current, so that also a small run has files that are late; 0 halts nothing")
	fullStops    = flag.Int("full.stops", 1, "clean stops of n1 in part 7 after which it has to fetch copies from the leader; where it fetches none a further one follows, up to twice as many less one")
	fullBreakOff = flag.Bool("full.break-off", false, "ends the parts in the middle of the kill, as an error of the program does, so that a small run shows that the controls still run")
	fullSlices   = flag.Int("full.slices", 64, "slices of fan-out, each of which stores its place once a second")
	fullReplicas = flag.Int("full.replicas", 12, "replicas of the read service")
	fullReceipts = flag.String("full.receipts", "collect", "what a session confirms: collect, as the libraries do, the newest copy that it got while its last receipt was open; copy, each copy one after the other; or page, the last one of each page")
	fullLose     = flag.Int("full.lose", 1000, "one live text in so many is lost on purpose, and one answer to a receipt")
	fullSeed     = flag.Uint64("full.seed", 1, "the seed of who gets a copy")
	fullSlowed   = flag.String("full.slow", "", "the servers, separated by commas, that run as -full.slow-server in the part slow")
	fullSlower   = flag.String("full.slow-server", "", "the nats-server whose synced writes take at least TESTER_SYNC_FLOOR_US")
	fullFloor    = flag.Duration("full.sync-floor", 0, "how long each synced write of a server in -full.slow takes at least")
	fullReading  = flag.Duration("full.read-floor", 0, "how long a server in -full.slow takes at least for each MiB of a block that it loads, one load after the other; its program has to know TESTER_READ_US_PER_MIB")
	fullDiskOnly = flag.Bool("full.read-disk-only", false, "a load that the machine's page cache answers does not wait for -full.read-floor")
	fullLeast    = flag.Duration("full.gate-least", 0, "how long after a group of writes to a stream the writer lets the next one go at the earliest")
	fullLater    = flag.Duration("full.gate-later", 0, "the same as -full.gate-least for the writer that takes over in the part takeover; 0 leaves it at that")
	fullStates   = flag.Duration("full.state-every", 0, "how often the key-value writes beside the copies go, all that wait together, as the presence service sends them; 0 sends each alone")
	fullProcs    = flag.Int("full.server-procs", plainServerProcs, "how many processors each server uses at most, from the restart before the parts on")
	fullSharers  = flag.Int("full.often", 0, "how many sessions share the copies that go to few of them, on top of the other sessions; 0 takes the full run's number times the size, which leaves each of them more copies a second than in a full run")
	fullWriters  = flag.Int("full.writer-procs", fullWriterProcs, "how many processors each writer uses at most")
	fullHeld     = flag.Int("full.old-held", fullOldHeld, "how many copies the reader of old copies holds before it reads no more until pages have gone out: 2 GiB at least, where the worst case has no reserve, or 0 for no limit")
	fullAhead    = flag.Int("full.old-ahead", fullOldAhead, "how many numbers ahead the next copy that somebody waits for can lie before the reader of old copies makes a new consumer there")
	fullNearest  = flag.Int("full.old-near", fullOldNear, "how many of the mailbox's newest numbers the first one that a session needs is among when the reader of old copies serves it before those that were away for longer")
	fullQueued   = flag.Duration("full.gate-queued", 0, "the same as -full.gate-least while a session has more than one copy waiting; 0 makes no difference for these")
	fullGates    = flag.Int("full.gates", 1, "how many gates the writer has for each stream, as so many processes would: 1, or 2 with -full.gate-most. All that belongs to a slice of fan-out goes through the same one. The writer that takes over in the part takeover has one")
	fullBursting = flag.Bool("full.takeover-burst", false, "the part takeover begins with the burst of many copies for one session, with the distance between two groups that the later writer has")
	fullLatest   = flag.Bool("full.takeover-latest", false, "the writer of the part takeover stands still right after it has renewed its mark, and the later one has looked at the mark right before that, so that it begins as late as it can")
	fullTogether = flag.Bool("full.takeover-keys-together", false, "a writer that takes over sends the owner keys of all slices at once, and not each after the answer to the one before")
	fullMost     = flag.Duration("full.gate-most", 0, "how long after a group of writes to a stream the writer lets the next one go at the latest, also where an answer is missing; 0 sends each write alone and at once")
)

// fullConfig is a run after its scale: every size and time below is the one that this run uses.
type fullConfig struct {
	Scale, Time, Rate          float64
	Bytes                      int64
	Present, Away, Long, Empty int
	Outage                     int
	Overwrites                 int
	Near                       uint64
	Slices, Replicas, Lose     int
	Receipts                   string
	Seed                       uint64
	CopyBytes, MessageBytes    int
	Copies, BusyCopies         float64
	Messages, BusyMessages     float64
	State                      float64
	Steady, Busy, After        time.Duration
	Heartbeat, Follow          time.Duration
	Lease, Renew               time.Duration
	Again, OwnWait             time.Duration
	BurstEvery, BurstFor       time.Duration
	Burst                      int
	OldHeld, OldAhead, OldNear int
	Drop                       time.Duration
	Passes, Pause, AwayFor     time.Duration
	Look, Return, Halted       time.Duration
	Stops                      int
	BreakOff                   bool
	// AnswerLate is how much later the replicas and the reader get the answer to each read of a copy.
	AnswerLate time.Duration
	// Slowed are the servers with a slow disk, each synced write of which takes at least Floor.
	Slowed []int
	Floor  time.Duration
	// ReadFloor is how long such a server takes at least for each MiB of a block that it loads. With DiskOnly
	// a load that the page cache answers does not wait.
	ReadFloor time.Duration
	DiskOnly  bool
	// GateLeast and GateMost are the times between two groups of the writer's writes to a stream. Without GateMost each
	// write goes alone. GateLater takes the place of GateLeast for the writer that takes over: two processes that write
	// share a stream's groups, and after the end of one the other keeps its own distance. GateQueued, where it is shorter,
	// takes its place while a session has more than one copy waiting, since each session gets one copy in a group. With two
	// Gates the first writer has the groups of two processes, each with that distance.
	GateLeast, GateMost, GateLater, GateQueued time.Duration
	Gates                                      int
	// BurstFirst has the part takeover begin with a burst.
	BurstFirst bool
	// Latest has the later writer of the part takeover begin as late as it can.
	Latest bool
	// KeysTogether has a writer that takes over send the owner keys of all slices at once.
	KeysTogether             bool
	ServerProcs, WriterProcs int
	// Often is how many sessions share the copies that go to few of them. At 0 their number falls with the size.
	Often int
	// StateEvery is how often the key-value writes beside the copies go, all that wait together. At 0 each goes alone.
	StateEvery time.Duration
	// KillReader has the reader of old copies die while it fetches, StopEarly the first fullStopping sessions find 200 copies
	// more and stop with their second page unhandled, and CutOldest the oldest fiftieth of the hour leave the mailbox.
	// FarAway has the first fullFar sessions have been away for longer than the others.
	KillReader, StopEarly, CutOldest, FarAway, ServerLate bool
}

func fullConfigOf(scale, duration, rate float64) fullConfig {
	size := func(whole, least int) int { return max(least, int(math.Round(float64(whole)*scale))) }
	long := func(whole time.Duration) time.Duration { return time.Duration(float64(whole) * duration) }
	return fullConfig{
		Scale: scale, Time: duration, Rate: rate,
		Bytes:   int64(fullMailboxBytes * scale),
		Present: size(fullPresent, 40), Away: size(fullAway, 8), Long: size(fullLongAway, 1), Empty: size(fullEmpty, 4),
		Outage: fullOutage, Overwrites: size(plainFullAgeing, 1000), Near: uint64(size(fullNear, 200)),
		Slices: *fullSlices, Replicas: *fullReplicas, Lose: *fullLose, Receipts: *fullReceipts, Seed: *fullSeed,
		CopyBytes: 3300, MessageBytes: 3250,
		Copies: 240 * rate, BusyCopies: 500 * rate, Messages: 270 * rate, BusyMessages: 700 * rate, State: 820 * rate,
		Steady: long(30 * time.Minute), Busy: long(2 * time.Minute), After: long(3 * time.Minute),
		Heartbeat: long(plainHeartbeat), Follow: long(fullFollowFor), Lease: fullLease, Renew: fullRenew, Again: fullAgain, OwnWait: fullOwnWait,
		BurstEvery: long(5 * time.Minute), BurstFor: 10 * time.Second, Burst: max(20, int(1000*rate)),
		OldHeld: *fullHeld, OldAhead: *fullAhead, OldNear: *fullNearest, Drop: 10 * time.Second,
		Passes: *fullPasses, Pause: 20 * time.Second, AwayFor: 40 * time.Minute, Look: *fullLook,
		Return: *fullReturn, Halted: *fullHalted, Stops: *fullStops, BreakOff: *fullBreakOff,
		Slowed: fullServersOf(*fullSlowed), Floor: *fullFloor, ReadFloor: *fullReading, DiskOnly: *fullDiskOnly, GateLeast: *fullLeast, GateMost: *fullMost, GateLater: *fullLater, GateQueued: *fullQueued, Gates: *fullGates,
		StateEvery: *fullStates, ServerProcs: *fullProcs, WriterProcs: *fullWriters, BurstFirst: *fullBursting, Latest: *fullLatest, KeysTogether: *fullTogether,
	}.sharedBy(*fullSharers)
}

// fullServersOf is the servers in a list of their names. validate refuses a name that no server has.
func fullServersOf(list string) (servers []int) {
	for i := range 3 {
		if slices.Contains(strings.Split(list, ","), plainMember(i)) {
			servers = append(servers, i)
		}
	}
	return servers
}

func fullConfigOfFlags() (fullConfig, error) {
	c := fullConfigOf(*fullScale, *fullTime, *fullRate)
	if *fullNearOf != 0 {
		c.Near = *fullNearOf
	}
	if *fullHourOf != 0 {
		c.Outage = *fullHourOf
	}
	return c, c.validate()
}

func (c fullConfig) validate() error {
	switch {
	case !(c.Scale > 0 && c.Scale <= 1) || !(c.Time > 0 && c.Time <= 1) || !(c.Rate > 0 && c.Rate <= 2):
		return fmt.Errorf("-full.scale %g and -full.time %g lie above 0 and at most at 1, and -full.rate %g at most at 2", c.Scale, c.Time, c.Rate)
	case len(c.Slowed) != 0 && (*fullSlower == "" || c.Floor <= 0):
		return errors.New("-full.slow needs -full.slow-server and -full.sync-floor")
	case c.ReadFloor < 0 || c.ReadFloor != 0 && len(c.Slowed) == 0 || c.DiskOnly && c.ReadFloor == 0:
		return errors.New("-full.read-floor is not below 0 and needs -full.slow, and -full.read-disk-only needs -full.read-floor")
	case min(c.GateLeast, c.GateLater, c.GateQueued) < 0 || max(c.GateLeast, c.GateLater, c.GateQueued) > c.GateMost:
		return fmt.Errorf("-full.gate-least %s, -full.gate-later %s and -full.gate-queued %s lie between 0 and -full.gate-most %s", c.GateLeast, c.GateLater, c.GateQueued, c.GateMost)
	case c.Gates != 1 && (c.Gates != 2 || c.GateMost == 0):
		return fmt.Errorf("-full.gates %d is 1, or 2 with -full.gate-most", c.Gates)
	case min(c.Often, c.OldHeld, c.OldAhead, c.OldNear) < 0:
		return fmt.Errorf("-full.often %d, -full.old-held %d, -full.old-ahead %d and -full.old-near %d are not below 0", c.Often, c.OldHeld, c.OldAhead, c.OldNear)
	case c.OldHeld != 0 && c.OldHeld < fullOldHeldLeast:
		return fmt.Errorf("-full.old-held %d is less than 2 GiB, %d copies", c.OldHeld, fullOldHeldLeast)
	case c.ServerProcs < 1 || c.WriterProcs < 1 || c.StateEvery < 0:
		return fmt.Errorf("-full.server-procs %d and -full.writer-procs %d are at least 1, and -full.state-every %s is not below 0", c.ServerProcs, c.WriterProcs, c.StateEvery)
	case c.Slices < 1 || c.Replicas < 1 || c.Lose < 1 || c.Stops < 1:
		return errors.New("-full.slices, -full.replicas, -full.lose and -full.stops are at least 1")
	case c.Receipts != "collect" && c.Receipts != "copy" && c.Receipts != "page":
		return fmt.Errorf("-full.receipts is collect, copy or page, not %q", c.Receipts)
	case c.Return <= 0 || c.Halted < 0:
		return fmt.Errorf("-full.return %s lies above 0, and -full.halted %s not below it", c.Return, c.Halted)
	}
	for _, list := range []struct{ name, given, known string }{
		{"-full.sync", *fullSync, fullKnownSettings},
		{"-full.parts", *fullParts, fullAllParts + "," + fullSlow},
		{"-full.slow", *fullSlowed, "n1,n2,n3"},
		{"-full.control", *fullControls, fullAllControls},
	} {
		for _, each := range strings.Split(list.given, ",") {
			if each != "" && !slices.Contains(strings.Split(list.known, ","), each) {
				return fmt.Errorf("%s names %q, and knows %s", list.name, each, list.known)
			}
		}
	}
	for _, form := range strings.Split(*fullBacks, ",") {
		if form != fullWriting && slices.Contains(strings.Split(form, "+"), "writing") {
			return fmt.Errorf("-full.backs names %q, and knows +writing only as %s", form, fullWriting)
		}
	}
	return nil
}

// fullHasAll says that given names each part or setting of all.
func fullHasAll(given, all string) bool {
	names := strings.Split(given, ",")
	return !slices.ContainsFunc(strings.Split(all, ","), func(name string) bool { return !slices.Contains(names, name) })
}

// whole says that nothing of the run is made smaller.
func (c fullConfig) whole() bool {
	return c.Scale >= 1 && c.Time >= 1 && c.Rate >= 1 && c.Passes >= fullTwoPasses && c.Look >= fullPaceLook &&
		c.Return == fullReturnWithin && c.Halted == 0 && !c.BreakOff &&
		c.weakServers() && c.WriterProcs <= fullWriterProcs && c.Often == 0 && !c.BurstFirst
}

// weakServers says that no server is stronger than one of production's: either nothing of them is changed, and the machine
// is judged before the run, or each of them has production's disk of busy hours at best and at most half of its processors.
func (c fullConfig) weakServers() bool {
	if len(c.Slowed) == 0 {
		return c.ServerProcs == plainServerProcs
	}
	return len(c.Slowed) == 3 && c.Floor >= fullSyncFloor && c.ReadFloor >= fullReadFloor && c.ServerProcs <= plainServerProcs/2
}

func (c fullConfig) sharedBy(sessions int) fullConfig {
	c.Often = sessions
	c.Present += sessions
	return c
}

func (c fullConfig) sessions() int { return c.Present + c.Away + c.Long + c.Empty }

// The sessions in the order of their index: those that are present, those that are away, the last of them
// for long, and those whose copies have all left the mailbox.
func (c fullConfig) name(session int) string {
	switch away := session - c.Present; {
	case away < 0:
		return presentSession(session)
	case away < c.Away+c.Long:
		return plainAwayName(away)
	default:
		return fmt.Sprintf("empty%06d", away-c.Away-c.Long)
	}
}

func (c fullConfig) index(name string) (int, error) {
	for _, kind := range []struct {
		prefix string
		from   int
	}{{"present", 0}, {"away", c.Present}, {"empty", c.Present + c.Away + c.Long}} {
		if number, ok := strings.CutPrefix(name, kind.prefix); ok {
			n, err := strconv.Atoi(number)
			if err != nil || n < 0 || kind.from+n >= c.sessions() || c.name(kind.from+n) != name {
				return 0, fmt.Errorf("%q names no session of the run", name)
			}
			return kind.from + n, nil
		}
	}
	return 0, fmt.Errorf("%q names no session of the run", name)
}

func (c fullConfig) isAway(session int) bool {
	return session >= c.Present && session < c.Present+c.Away+c.Long
}

// slice is the slice of fan-out that owns session.
func (c fullConfig) slice(session int) int { return session % c.Slices }

// fullRights is the last part of a session's subject: a hash that changes with its rights.
func fullRights(name string, generation int) string {
	hash := fnv.New32a()
	_, _ = fmt.Fprintf(hash, "%s/%d", name, generation)
	return fmt.Sprintf("%08x", hash.Sum32())
}

// fullLot draws one in lose for the message at sequence and a session, the same in every process that
// asks, and a second number of the same draw.
func fullLot(kind, name string, sequence uint64, lose int) (drawn bool, second uint64) {
	hash := fnv.New64a()
	_, _ = fmt.Fprintf(hash, "%s/%s/%d", kind, name, sequence)
	sum := hash.Sum64()
	sum ^= sum >> 31
	sum *= 0x9e3779b97f4a7c15
	sum ^= sum >> 29
	return sum%uint64(lose) == 0, sum / uint64(lose)
}

// fullStreams is the streams of the run. The mailbox is filled without its live texts, since for each the
// server looks up the copy before it.
func (c fullConfig) streams() []jetstream.StreamConfig {
	return []jetstream.StreamConfig{
		c.mailbox(false),
		{Name: plainMessages, Subjects: []string{fullLogPrefix + ">"}, Duplicates: 2 * time.Minute, FirstSeq: fullLogFirst},
		{Name: plainState, Subjects: []string{"$KV.plain_state.>"}, MaxMsgsPerSubject: 1, AllowRollup: true, Discard: jetstream.DiscardNew},
		{Name: plainPosition, Subjects: []string{"$KV.plain_position.>"}, MaxMsgsPerSubject: 1, AllowRollup: true, Discard: jetstream.DiscardNew},
		{Name: fullFanout, Subjects: []string{"fan.>"}, MaxMsgsPerSubject: 1, AllowRollup: true, AllowDirect: true, Discard: jetstream.DiscardNew},
	}
}

func (c fullConfig) mailbox(live bool) jetstream.StreamConfig {
	config := jetstream.StreamConfig{
		Name: plainMail, Subjects: []string{fullMailPrefix + ">"}, MaxBytes: c.Bytes, Discard: jetstream.DiscardOld,
		AllowDirect: true, Storage: jetstream.FileStorage, Replicas: 3,
	}
	if live {
		config.RePublish = &jetstream.RePublish{Source: fullMailPrefix + ">", Destination: fullLivePrefix + ">"}
	}
	return config
}

var fullLeaders = map[string]string{plainMail: "n1", plainPosition: "n1", plainMessages: "n2", plainState: "n3", fullFanout: "n3"}

func (c fullConfig) encode() string { return string(must(json.Marshal(c))) }

func fullDecode(text string) (c fullConfig, err error) {
	err = json.Unmarshal([]byte(text), &c)
	return c, err
}
