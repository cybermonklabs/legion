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
	// copy before it, or fullDirectly for the one that lies directly before it.
	fullFromHeader   = "Full-From"
	fullBeforeHeader = "Full-Before"
	fullDirectly     = "="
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
	// fullOldBlocks is how many old blocks the reader reads a second. Its pass goes back for late sessions in
	// its first 2 minutes: a session that returns asks at once, or at the latest at its next heartbeat after
	// 90 seconds.
	fullOldBlocks  = 14
	fullNear       = 100_000
	fullBlockBytes = 8 << 20
	// The server forgets which subjects a block holds once nobody has asked for 2 minutes, and a restart
	// can leave it knowing all of them.
	fullForgets = 2*time.Minute + 15*time.Second

	// A writer renews its mark every 2 seconds, and another takes over once it has stood still for 7, as
	// fan-out's owners do.
	fullRenew     = 2 * time.Second
	fullLease     = 7 * time.Second
	fullFollowFor = 15 * time.Minute

	// The server holds back another write of a session until it has stored the last message of a batch that
	// carries the condition. fullGuardEnds puts it on the first copy and on the last, so that holds for the
	// whole batch, and fullGuardFirst on the first alone. Both name every subject of the session: the server
	// refuses a condition on a subject that the same batch has already written.
	fullGuardFirst = "first"
	fullGuardEnds  = "ends"

	fullTwoPasses = 4*time.Minute + 30*time.Second

	fullAllParts = "load,takeover,still,stop,kill,away,back"
	// A full run needs always alone, since production's servers sync every write. 2m is there to compare with.
	fullAllSettings   = "always"
	fullKnownSettings = "always,2m"
	fullAllControls   = "search,pace,condition,number,hold,message,first"
	// fullBatchControl is the one that TestFullRivals runs at a size of its own.
	fullBatchControl = "batch"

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
	fullParts    = flag.String("full.parts", fullAllParts, "the parts that run with each setting: load is parts 1 and 2 with the busy session and the empty mailbox, back part 3, away part 4 with the ended copies, takeover part 5, still part 6, stop and kill part 7; back runs once every other part is over with all settings")
	fullControls = flag.String("full.control", "", "what is broken on purpose, separated by commas, each run after the parts on the same store: "+fullAllControls+". The last one is part 5 with sound writers and the condition on the first copy of a batch alone, which is reported and need not be seen")
	fullPasses   = flag.Duration("full.passes", fullTwoPasses, "time between a restart and the steady load, long enough for two of the server's passes over its files, which it makes every 2 minutes whatever the length of a part")
	fullSeenFile = flag.String("full.seen", "", "the controls.tsv that the call with the controls wrote; without one that has each of them seen at full size, a full run does not end as passed")
	fullLook     = flag.Duration("full.look", fullPaceLook, "time after which the control of the pace ends where less than a quarter of the sessions are through; a full run takes no shorter one")
	fullSlices   = flag.Int("full.slices", 64, "slices of fan-out, each with one batch of numbers a second and at most 8 open batches of copies")
	fullReplicas = flag.Int("full.replicas", 12, "replicas of the read service")
	fullReceipts = flag.String("full.receipts", "copy", "what a session confirms of a page that it read: copy, each of its copies one after the other, or page, its last one alone")
	fullGuard    = flag.String("full.guard", fullGuardEnds, "the copies of a batch that carry its condition: ends for the first and the last, or first for that one alone")
	fullLose     = flag.Int("full.lose", 1000, "one live text in so many is lost on purpose, and one answer to a receipt")
	fullSeed     = flag.Uint64("full.seed", 1, "the seed of who gets a copy")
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
	Receipts, Guard            string
	Seed                       uint64
	CopyBytes, MessageBytes    int
	Copies, BusyCopies         float64
	Messages, BusyMessages     float64
	State                      float64
	Steady, Busy, After        time.Duration
	Heartbeat, Follow          time.Duration
	Lease, Renew               time.Duration
	BurstEvery, BurstFor       time.Duration
	Burst                      int
	OldBlocks                  float64
	OldBack                    int
	Drop                       time.Duration
	Passes, Pause, AwayFor     time.Duration
	Look                       time.Duration
}

func fullConfigOf(scale, duration, rate float64) fullConfig {
	size := func(whole, least int) int { return max(least, int(math.Round(float64(whole)*scale))) }
	long := func(whole time.Duration) time.Duration { return time.Duration(float64(whole) * duration) }
	return fullConfig{
		Scale: scale, Time: duration, Rate: rate,
		Bytes:   int64(fullMailboxBytes * scale),
		Present: size(fullPresent, 40), Away: size(fullAway, 8), Long: size(fullLongAway, 1), Empty: size(fullEmpty, 4),
		Outage: fullOutage, Overwrites: size(plainFullAgeing, 1000), Near: uint64(size(fullNear, 200)),
		Slices: *fullSlices, Replicas: *fullReplicas, Lose: *fullLose, Receipts: *fullReceipts, Guard: *fullGuard, Seed: *fullSeed,
		CopyBytes: 3300, MessageBytes: 3250,
		Copies: 240 * rate, BusyCopies: 500 * rate, Messages: 270 * rate, BusyMessages: 700 * rate, State: 820 * rate,
		Steady: long(30 * time.Minute), Busy: long(2 * time.Minute), After: long(3 * time.Minute),
		Heartbeat: long(plainHeartbeat), Follow: long(fullFollowFor), Lease: fullLease, Renew: fullRenew,
		BurstEvery: long(5 * time.Minute), BurstFor: 10 * time.Second, Burst: max(20, int(1000*rate)),
		OldBlocks: fullOldBlocks, OldBack: size(fullOldBlocks*120, 20), Drop: 10 * time.Second,
		Passes: *fullPasses, Pause: 20 * time.Second, AwayFor: 40 * time.Minute, Look: *fullLook,
	}
}

func fullConfigOfFlags() (fullConfig, error) {
	c := fullConfigOf(*fullScale, *fullTime, *fullRate)
	return c, c.validate()
}

func (c fullConfig) validate() error {
	switch {
	case !(c.Scale > 0 && c.Scale <= 1) || !(c.Time > 0 && c.Time <= 1) || !(c.Rate > 0 && c.Rate <= 2):
		return fmt.Errorf("-full.scale %g and -full.time %g lie above 0 and at most at 1, and -full.rate %g at most at 2", c.Scale, c.Time, c.Rate)
	case c.Slices < 1 || c.Replicas < 1 || c.Lose < 1:
		return errors.New("-full.slices, -full.replicas and -full.lose are at least 1")
	case c.Receipts != "copy" && c.Receipts != "page":
		return fmt.Errorf("-full.receipts is copy or page, not %q", c.Receipts)
	case c.Guard != fullGuardFirst && c.Guard != fullGuardEnds:
		return fmt.Errorf("-full.guard is first or ends, not %q", c.Guard)
	}
	for _, list := range []struct{ name, given, known string }{
		{"-full.sync", *fullSync, fullKnownSettings},
		{"-full.parts", *fullParts, fullAllParts},
		{"-full.control", *fullControls, fullAllControls},
	} {
		for _, each := range strings.Split(list.given, ",") {
			if each != "" && !slices.Contains(strings.Split(list.known, ","), each) {
				return fmt.Errorf("%s names %q, and knows %s", list.name, each, list.known)
			}
		}
	}
	if *fullControls != "" && fullHasAll(*fullParts, "back") {
		return errors.New("-full.control needs sessions whose last copy is old, and after the part back none is left: name the parts without it, or none")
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
	return c.Scale >= 1 && c.Time >= 1 && c.Rate >= 1 && c.Passes >= fullTwoPasses && c.Look >= fullPaceLook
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
		{Name: fullFanout, Subjects: []string{"fan.>"}, MaxMsgsPerSubject: 1, AllowRollup: true, AllowAtomicPublish: true, AllowDirect: true, Discard: jetstream.DiscardNew},
	}
}

func (c fullConfig) mailbox(live bool) jetstream.StreamConfig {
	config := jetstream.StreamConfig{
		Name: plainMail, Subjects: []string{fullMailPrefix + ">"}, MaxBytes: c.Bytes, Discard: jetstream.DiscardOld,
		AllowAtomicPublish: true, AllowDirect: true, Storage: jetstream.FileStorage, Replicas: 3,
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
