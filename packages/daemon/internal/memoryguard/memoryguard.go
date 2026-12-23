// Package memoryguard ends a process it may end when a container nears its memory limit, the
// process that grew the most over its last few reads, else the one that added the most memory
// during its stay in the band, one new to the stay by its size and one read before by its growth
// since the stay's first kill, else the largest, a fork that still runs its parent's program
// counted by what it holds over its parent, so that the kernel does not end the whole sandbox
// instead (INFRA-3557, by the rules of INFRA-3531 and INFRA-9312); before all of them, a CodeGraph
// warm-up whose set holds the floor (below). Under gVisor the host
// kernel sees one sandbox and not its processes: a container that passes its limit loses every
// process at once, which in an issue pod is every role's turn.
//
// The guard reads the pod's anonymous memory, AnonPages of /proc/meminfo, and the container's
// limit, the cgroup's memory.limit_in_bytes, once each interval. The cgroup's counter,
// memory.usage_in_bytes, is not the reading: it counts the pages of mapped files, so a database's
// map raises it past any mark while AnonPages stays low, and one read of it costs about 18 ms
// under gVisor where a read of meminfo costs a fraction of one. The counter is read every few
// seconds for the hourly line, once the guard has decided on the reading (tick), and once for the
// kills of a reading, after every one of them is sent (reportKills), and never at each interval.
//
// At or above the act share of the limit (the mark), the guard acts on the processes it may end,
// by the sizes it reads of those alone, where their sizes sum to at least the floor share of the
// limit: it sends SIGKILL through a pidfd to the first of them in its order of ends, and, at a
// reading at or above the urgent share, the mark plus half the distance from the mark to the limit
// (87.5% at an issue pod's default act share of 75, 92.5% at the controller pod's of 85), to every
// other of them that grew over the window, and, where the decision also holds one that is not new
// to this stay in the band, to every other that grew since the stay's first kill by growthNoise or
// more, that started during the stay, is not a fork and holds memory of its own, or that is new to
// the stay and holds memory of its own, too, so near the limit one kill a reading does not have to
// absorb a burst of several growers (endUrgent, endsInStay, INFRA-3531 R1 of spec versions 39, 41,
// 42 and 46): growers started between the band's last reading and the mark have one read each and
// no growth over the window, and at a82a9f2c one kill there left the pod 26.5 MiB from the kill
// point (`4g-latepool-4tpqx`). A stay in the band
// begins at its first reading at or above the band's floor, and a process started during it is one
// that stay's first process table did not list by its pid and start time (keepStayTable,
// startedInStay). The sets of growth since the stay's first kill and of starts during the stay are
// INFRA-3531 R1 of spec version 46, by INFRA-3368's architect's decisions of 2026-11-20T13:55Z,
// 14:00Z, 14:05Z and 14:58Z (`4g-r15latepool-r206`; endsInStay). A process that the stay's first
// table listed, grew in the band before the stay's first kill and has been flat since, as r206's
// 2.4 GB parent, is in neither set, and nor is a sleeping fork that started during the stay, an
// orphaned one included, since a process stays a fork while it runs the program its fork's read
// found.
// At the first reading at the mark the reads that choose the first kill share half an interval and
// can reach only some of the processes new to the stay; where the decision holds one that is not
// new, the guard reads on after its kills through the ones those reads did not reach, up to one
// interval from the reading, and ends each with memory of its own or grown since the stay's first
// kill as it reads it (readOn, INFRA-3531 R1 of spec versions 43 and 46): at 4d6665d5 a slow
// reading at the mark read one of six growers before its kill and ended it alone, and the host
// ended the pod (`4g-t4latepool-r3`). Where every process is new to the stay, as at the guard's
// first reading or after a reading that crossed the band within one interval, being new tells no
// burst from the rest of the pod, and the urgent share adds the window's growers alone, none of the
// three sets of the stay. A fork whose parent's size covers its own is not ended for being new to
// the stay or for starting during it. Then
// it takes a reading at each interval. The order (rank, INFRA-3531 R1 of spec version 31, as
// INFRA-9312 changed it) is the most grown first: a process's growth is its size at this read less
// its size at its oldest read within the last growthWindow (300 ms), and growth under growthNoise
// (1 MiB) is none. Of those that did not grow over the window, those that added memory during this
// stay in the band follow, ranked together by what each added, the most first (addedInStay;
// dispatch://INFRA-9312, the owner's proxy's decision of 2026-12-19 11:39Z, which changes
// INFRA-3531 R1). A process new to the stay that holds memory of its own counts its size: a process
// the guard has read at most once since the band's second-to-last reading, at the readings before
// the one it decides on, has no earlier read to grow from, or one alone, and can be a runaway that
// began between two readings or just before the band's last one (newToStay); a fork whose parent's
// size covers its own ranks at nothing, is not a process the guard has learned anything from, and
// does not count as new (inNewTier, INFRA-3531 R1 of spec version 34). Every other process counts
// its growth since the first kill of this stay in the band, as sinceStayKill measures it, also from
// growthNoise; before the stay's first kill no process has any. Those that added nothing by either
// follow, largest first, so where none grew and none added memory the largest ends first.
// The processes new to the stay are in the order because this issue's tester measured, at
// e3a1923c, the latepool probe at 4 GiB (six growers starting together while a parent and three
// sleeping forks of a shared block held the pod at 84%) end a process that shares the block, a
// sleeping fork or the parent, first in 7 of 7 runs, the closest run's highest reading 2.4 MiB
// below the kernel's kill point; at 778c42de, where the order took as new only the processes the
// reading before had not read, the run `4g-latepool-zrr4d` lost a sleeping fork first, its growers
// started 5 ms before the band's last reading. Growth since the kill is in the order because a
// throttled pod reads 170 to over 300 ms apart, so the window can hold one read of each process: in
// the latepool and sharedpool probes under gVisor (INFRA-3531 T17) the guard went on after a kill
// by ending the largest, a sleeping fork, while the growers lived. It measures from the stay's
// first kill, not the previous one, since growers that step every 250 ms show no step in the 100 ms
// after the previous kill: at d22d8da3, `4g-latepool-kxv5k` and `4g-latepool-zxhnw` lost the
// probe's parent and a sleeping fork after a fall while the growers lived. The two rank together
// because at fe34fe7a, which put every process new to the stay before every process grown since the
// first kill, the guard in LINUX-3929's issue pod ended 24 small new commands of a role over 21 s
// while a python3.14 that grew in steps the window did not see reached 10.65 GB, and ended it 1.6 s
// before the kernel ended the pod. Under gVisor each forked process reports the pages it shares
// with its parent as its own, and no smaps field tells them apart, so the largest can be a sleeping
// fork whose end frees nothing while another process fills the pod; for the same reason a process
// with no earlier read in the window, a fresh fork among them, counts as not grown. Where the order
// ranks a process by its size, as new to the stay or among the largest, a process that runs its
// parent's executable with its parent's arguments, its parent read in this stay, is a fork that has
// not run a new program, and ranks by its size less its parent's at the guard's latest read of the
// parent, nothing where its size is less (INFRA-3531 R1 of spec version 33, discountForks): at
// 23fdd92f the order's tier of the new ended first a sleeping fork of a 2.4 GB parent in 2 of 7
// latepool runs at 4 GiB. The parent itself ranks whole. Each kill's line names the measure that
// chose it, or the urgent rule for a process ended beside the first at an urgent reading, where
// the sizes it was chosen by came from and how much of its size its rank did not count (INFRA-3531
// R3 of spec version 31; lines.go).
//
// Before every process the order ranks goes a CodeGraph warm-up's set: in an issue
// pod the classifier marks the warm-up a role's shim starts and every process under it as a set of
// its own (Class.WarmUp). At each decision the order of ends ranks, the reading at the mark's
// (endHeld), one on a reading's own assessment (act, but where the urgent rule chose the first in
// the wait, urgentFirst) and the first kill of an urgent reading of the wait (endKnown), the
// largest set whose processes hold the floor between them by their whole sizes, of equal sets the
// one whose warm-up has the lower pid, ends first, whatever the others' growth, tier or size, all
// of it in one batch, the warm-up first and each process by its own pidfd (sendRanked). A warm-up
// is a cache fill whose end costs one build at a later start, while each command of a role that
// the order puts first fails. The rest decides as with no set: the urgent rule ends beside the
// batch each process it ends with none, a second set's among them; a set is no reason to act in
// the wait; the give-up's ends (endAgent, endSinceStop) take no set first; and the next decision
// the order ranks takes the next set. The guard hands its sink no report of the kill of a process
// of a set, whatever rule ended it, and keeps each process's mark by pid and start time until it
// ends, so a process whose warm-up has ended, which the classifier no longer places under it,
// ranks as any process and still sends none (warmUps). Every kill's line names the decision's
// largest set and whether it is the decision's first kill (lines.go).
//
// So that it knows what grew when the reading reaches the mark, an armed guard reads those sizes
// at each interval already in the band, the bandPercent (10%) of the limit below the mark, keeps
// each process's reads by its pid and start time for the window, with how many readings of the
// stay in a row read it (keepSizes), keeps the least of each one's reads in the band of this stay
// and whether it grew between two of them (keepStays), and holds the processes each band reading's
// assessment found, at the sizes it read, for the next reading (held). At the first reading at or
// above the mark it decides on what the band holds, and sends the kill before it scans the process
// table, reads any descriptor or the counter, or starts the hour's scan for the largest process
// (tick): it orders the held processes at that reading's own time, each by its newest held read
// less its oldest held read within the window of that time, so a step older than the window is no
// growth there, or, where that window holds two held reads of no process while the band's own last
// window holds two of one, over that last window, since throttled band readings about 200 ms apart
// leave one held read in the window at the mark (orderHeld); it checks the held sizes against the
// floor; it opens the first by its pidfd, checks its start time and its exit, and kills it; and
// only then does it assess that reading, whose sizes are the window's newest reads (endHeld); a
// size as of the kill takes no read made after the kill but for a process the guard never read
// before it (keepKillSizes). Below the urgent share, where one of the held processes grew, it reads
// no smaps before the kill, and the kill's line and report carry the held size and that reading.
// Where none of them grew by the held reads, or at a reading at or above the urgent share, it reads
// again before the kill the smaps of the held processes that grew between two of their band reads
// of this stay or are new to it, keeps the rest at their held sizes, and orders them by those reads
// (rereadHeld): the step that takes the reading to the mark comes between the band's last reading
// and this one, and no held read shows it. Under gVisor the
// `shared` probe at 4 GiB, one grower stepping 64 MiB about every 250 ms beside three sleeping
// forks of a 1.5 GiB block, lost a sleeper first to a guard that decided on the held reads alone,
// since the grower's step before the crossing one was older than the window at the mark (INFRA-3531
// T17); a sleeping fork flat through the band is not read again, since its read changes no answer.
// With each smaps it reads again it reads again the executable and arguments of a held process the
// band read running its parent's program (reidentify): the band can read a process between its
// fork and its exec, as at 18c3c5bb in `4g-latepool-rjm8m`, where the probe's growers so read
// ranked at nothing as forks of the 2.4 GB parent and the parent ended first. A held process every
// read of which before the kill is a fork's read and whose newest read is no fork's, as where the
// band read it between its fork and its exec, has 0 as its size as of the kill (keepKillSizes, run
// r40 at 7512cc38), and so has one whose size as of the kill came from a fork's read and that is no
// fork at a later reading (keepGrowth). It reads the band's growers first, the most grown across
// the stay first, then those new to the stay that held memory of their own at their band read, the
// newest first (INFRA-3531 R1 of spec versions 31 and 38), for half the interval
// from the reading at the mark by its clock, the first of them always and none after the read in
// hand once that has passed, and those it has not read keep their held sizes: at 9d6d24df,
// `4g-latepool-lmnt5`'s six growers each had one band read, and reading all six again under the
// pod's CPU throttle put the first kill 100.68 ms after the reading at the mark. Where those
// reads show no growth either, or whatever they show at a reading at or above the urgent share,
// it looks for the processes started since the band's last reading, which no held read names
// (startedSince), and then reads the held processes new to the stay that ranked at nothing at
// their band read, forks whose parent's size covered their own (readHeldNew), each group the
// newest first, so the reads of sleeping forks do not spend the interval before a new process is
// read (INFRA-3531 R1 of spec version 38): at 43213c99, in `4g-latepool-rnr56`, three sleeping
// forks started inside the band were read first, each ranked at nothing, the search then read
// nothing, and the first kill went to their 2.4 GB parent 120.1 ms after the reading at the
// mark. At a reading at or above the urgent share where a held process grew, it sends the kill
// of the most grown before that search: a process the search finds has no growth over the window
// and cannot go before it, so the first kill waits for no search it does not need (INFRA-3531 R1
// of spec version 43).
// It counts as new to the stay, in the order, the processes new to it that it read at the mark:
// the held ones a read at the mark reached, at the sizes they read, and the ones it found started
// since. The largest of those ends, unless a held process grew more since the stay's first kill
// (rank); a held process new to the stay that no read at the mark reached ranks by its held size
// with the other held processes, the largest of which ends only where none of them added memory
// during the stay (settleNew). The six latepool growers of e3a1923c started after the
// band's last reading, and zrr4d's just before it. The search's reads before the kill are the
// listing of the processes, the identities of the newest new ones (their stat, exe, ns/pid and
// arguments) and their smaps, these two within the same budget; it takes the band's processes as
// the band read them, with no stat read, and leaves out a new process whose parent it cannot place.
// At f949e5ad two of seven latepool runs at 4 GiB put the first kill 196.3 and 128.2 ms after the
// reading at the mark while it read a stat of every held process and the identity of every new one
// before the kill. Whatever the budget, the guard reads at the mark at least one process new to the
// stay that it may end where one exists, and one that holds memory of its own (INFRA-3531 R1 of
// spec versions 32 and 34): where it has read none that does when the half interval has passed, it
// reads on past it through the same groups, the next of them in that order, until it has read one
// the guard may end that holds memory of its own, or has read one at all and one interval from the
// reading at the mark has passed; and once it has, the reads that choose the first kill read
// nothing more past the budget. Where that interval passes with only forks that rank at nothing
// read, none counts as new, and growth since the stay's first kill and size decide. The budget
// governs those reads alone: at a reading at or above the urgent share in a stay with history, the
// read-on after the kills reads up to one interval from the reading at the mark, whatever they read
// (readOn).
// So the first kill comes within one interval of the reading reaching the mark, also where the
// pod's CPU is throttled, and within two where a stall delays a read or the first kill must search
// for a process started after the band's last reading (INFRA-3531 R1 of spec version 35, T16):
// under gVisor, with six growers faulting their pages in, the host throttles the whole pod by its
// CFS quota, so a band reading that costs about 2 ms of work took 80 to 270 ms of wall time, and a
// read of a growing process's /proc files at times waits on its memory locks. This issue's
// tester measured 194 ms from the reading at the mark to the first kill, where R1 asks for one
// interval (100 ms), with a mark reading that read every size again; deciding on the band's reads
// brought 9 of 9 runs in 19 builds Jobs to 1.3 to 71.8 ms. The guard assesses the reading at the
// mark and acts on it as on any later reading where nothing is held (the reading crossed the whole
// band within one interval, or the reading before was not an armed guard's in the band), where the
// held first has exited or its pid names another process (its start time changed), or where the
// held sizes, or the sizes once read again, are under the floor or name no process: it never gives
// a rise up on held sizes alone. Below the band, while it is off and once it has given a rise up,
// it reads no size and keeps none, but for an issue pod's reading 1% of the limit or more above the
// lowest since the give-up (actAfterStop, below): a pod that sits below its band pays for nothing
// but its readings and its scans of the hour.
//
// After the kills of a reading the guard reads the sizes at each interval too, and waits only
// while a process it killed there has not exited (each one's Handle's Exited), and no longer than
// the wait (INFRA-3531 R1 of spec versions 25 and 39). The reading has fallen when it is below the
// reading at the kills by any amount, or below the mark (fell). A process it has killed the guard
// never ends or reports again: while it has not exited it is left out of what the guard may end,
// of their sum against the floor and of the growth since the kill (leaveOut). Once every one of
// them has exited or the wait has passed, the guard decides at each reading. Fallen and still at
// or above the mark, it ends the next in the same order, so a pool of forked workers (make -j, a
// Lean build), whose shared pages no one worker's kill frees, is ended one worker at a time. Not
// fallen, it ends the next in the order at once, at that reading, where a process it may end has
// grown since the previous kill of the rise and those processes hold the floor between them.
// Growth since the kill decides this, not the window that orders the processes, and a process has
// grown once its size is its size as of the kill plus growthNoise or more (atKill, keepKillSizes,
// grownSinceKill). By INFRA-3368's architect's decision of 2026-11-20 on INFRA-3531 R1 of spec
// version 43, a process's size as of a kill is the lowest of its reads of the program it runs now,
// from its last read that finished before the kill's reading up to the decision's read: the
// assessment of that reading in act, at the mark its held size, its read again or the search's
// read of it before the kill, and at an urgent reading of the wait its read again before the first
// early kill (endKnown). A read is of another program than a later one only where it was a fork's
// read, the process running its parent's executable with its parent's arguments, its parent read
// in this stay, and the later one is not: R1's own fork test, not the executable and arguments
// alone, since an argument rewrite, as setproctitle or process.title makes, is not an exec
// (anotherProgram; INFRA-3368's architect's decision of 2026-11-20T08:13Z on INFRA-3531 R1 of spec
// version 43). Where every read of it before the kill is of another program, as where the band read
// it between its fork and its exec, its size is 0. A size as of a kill from a fork's read counts
// only while the process is a fork, and a process read as a fork stays one, its parent gone or
// not, until its executable or arguments differ from what that read found (discountFork;
// INFRA-3368's architect's answer of 2026-11-20T09:24Z): at a reading that finds it no longer
// one, as where it exec'd after the kill's reading, its size as of the kill is 0, and all that
// program holds is growth since the kill once it is growthNoise or more, as any growth is
// (keepGrowth; INFRA-3368's architect's ruling of 2026-11-20,
// dispatch://INFRA-3531/comment/a81dfa03-66d1-4f14-a0c8-d5ad7af91df9). Only a process the guard
// never read before the kill takes its first read after it, since a fork reports its parent's
// shared pages as its own. So a step that lands after a process's last read before the kill's
// reading counts as growth since the kill: at 7356e0f6, in `8g-latepool-q56hm`, the growers
// stepped between the reading at the mark and the read after its kill, and a guard that kept that
// read saw no growth at the next two readings, not fallen and 28 MiB above the kill's reading, and
// waited; at 0028eb7d, in r31, the growers stepped between a reading and act's reads at it, and a
// guard that kept those reads ended nothing at the next reading, 155 MiB above the reading at the
// kill; and at 7512cc38, in r40, a guard that kept the read after the kill of a grower the band
// read before its exec saw no growth since, and after a fall ended the probe's parent by
// rule=largest while the grower lived. So a process that grows in steps wider than the window
// still counts, and six growers that together outrun what one kill frees, which this issue's
// tester measured ending a 4 GiB pod while the guard waited the whole wait, are ended one at each
// reading below the urgent share, and at a reading at or above it every one that grew over
// the window, after a kill every one the guard read at the reading before that grew since that
// kill (endKnown, below), and, where the decision holds a process that is not new to the stay,
// every one that grew since the stay's first kill, started during the stay and is no fork with
// memory of its own, or is new to it with memory of its own: at 8023d298 this issue's tester
// measured one kill a reading leave the pod 2.8 MiB from the kill point after a first reading at
// the mark of 93.88% (`4g-t4latepool-r2`), at a82a9f2c 26.5 MiB after one at 93.95% that read six
// growers once each (`4g-latepool-4tpqx`), and at 00405eb3 2.3 MiB after a reading of the wait at
// 93.95% that ended one of five growers that started inside the band (`4g-r15latepool-r206`). At a
// reading at or above the urgent share where the processes it may end hold one that is not new to
// the stay, one of them of those three sets is a reason to end the next as growth since the kill
// is, under the same floor: the urgent rule ends it at that reading though it has not grown since
// the kill, so the processes new to the stay that the read-on at the mark did not reach end at the
// next such reading; where those sets are the one reason, the first kill goes to the first process
// in the order that the urgent rule ends, so that no process outside them, as a parent flat since
// before the stay's first kill, ends for that reason (urgentFirst, INFRA-3531 R1 of spec versions
// 43 and 46, verification version 36). At a reading at or above the urgent share, once every
// killed process has exited or the wait has passed, the guard first reads again, one at a time,
// the smaps of the processes it read at the reading before, in the order that reading ranked them,
// and ends each one that grew since the previous kill as soon as it reads it, the first by its
// rule of the order, where those processes hold the floor with the sizes read again, and the rest by the urgent
// rule, one read before the first, at whose read they did not hold the floor, with that first
// kill; with that first kill it ends too each process that the urgent rule ends, the three sets of
// the stay where one of the processes it is to read again is not new to it and still runs, which
// it knows before its first read (urgentEnds): at once those it has read, and each it reads after
// it as it reads it. Only then does it list the processes, and that full read takes those reads in
// place of its own and decides only the rest, the urgent rule's kills (watchUrgent, endKnown,
// INFRA-3531 R1 of spec versions 43, 46 and 48, in the order verification version 36 states;
// INFRA-3368's architect, 2026-11-21T08:54Z, item 1). In the tester's run r17 at 41d4f45b the full
// read of the reading at 95.16%, after two readings that showed nothing grown since the kill, took
// 205 ms before the guard ended the four growers left, and the reading came 12.3 MiB from the 4 GiB
// kill point. Where none of these holds, the guard ends nothing and decides again at the next
// reading, until the wait has passed; then it gives the rise up with reason not fallen, so a rise
// that is a protected process's own, Oh My Pi's, in which nothing it may end grows, costs at most
// one kill below the urgent share (INFRA-3531 R1 of spec version 43); at or above it, in a stay
// with history, it can also cost each process of those three sets, which the urgent rule ends at
// the reading of that kill or at a later reading of the wait at or above that share. A rise given
// up, for that reason or because no process may be ended, has the guard log the sizes it saw and
// end nothing more for that rise, until the reading has gone below the mark; a stop that repeats is
// logged at most once a minute (stopRise).
//
// An issue pod's guard (Config.IssuePod) has two rules more for such a rise, and the controller
// pod's keeps the rules above. Where it would give the rise up, for either reason, it first ends
// the role's agent (Class.Agent) that grew the most since the stay's base scan, by the floor or
// more, of a role whose own newest acknowledgement carried AgentKills, one at a reading, and gives
// the rise up only where it finds none (endAgent): a role's Oh My Pi process is protected from the
// order of ends, and in the whole-pod kills read in issue pods it held the memory. And once it has
// given the rise up it acts again, while the reading stays at or above the mark, at each reading
// 1% of the limit or more above the lowest since the give-up: by the order of ends where what it
// may end holds the floor, else the process it may end that grew the most since the give-up by 1%
// of the limit or more, else such an agent; where it finds none of them it gives the rise up again
// and measures the next step from there (actAfterStop), since at an issue pod's act share of 75
// many pods rest above the mark.
//
// The order counts growth since the first kill of this stay in the band, measured the same
// way from the sizes as of that kill (atFirstKill), and not since the previous kill, which decides
// only whether the guard goes on (INFRA-3531 R1 of spec version 34): growers that step every 250 ms
// in step with each other show no step in 100 ms since the previous kill nor in the window over
// reads 100 ms apart, and at d22d8da3, in `4g-latepool-kxv5k` and `4g-latepool-zxhnw`, the two
// kills after a fall went to the largest, the probe's parent and a sleeping fork, while the growers
// rose from 90.6% to 95.9% of the limit, 7.3 and 40.9 MiB from the kill point. A reading below the
// mark that is in the band ends a rise and not its stay, so those sizes are kept across it and the
// band's readings measure from them, and they go where the stay ends, below the band, while the
// guard is off and where it gives a rise up (forgetSizes; INFRA-3531 R1 of spec version 37): at
// 15bdbd3c, in `8g-latepool-r2`, `8g-latepool-r3` and `8g-latefork2-r1`, one grower was left, the
// reading went about 2 MB below the mark and came back, and a guard that let them go below the mark
// saw no growth since the dip and ended the probe's 4.8 GB parent first, which freed about 6 MB.
// There alone, a process the guard never read before that kill counts from firstReadSince's
// size: from 0 where its first read after that kill is no fork's read, and from that first read
// where it is one, its parent read at that reading before or after it (firstReadSince;
// INFRA-3368's architect's decision of 2026-11-20T08:13Z on INFRA-3531 R1 of spec version 43, and
// its rule of 2026-11-21T16:43Z, item 1, by which the flag is that read's own): at 28732f65, in
// `8g-latepool-r2`, the guard first read five of six growers after the stay's first kill, kept
// those reads, saw none grown since, and its third kill ended the probe's 4.8 GB parent by
// rule=largest while four of them lived. The go-on keeps that first read, so below the urgent
// share a process that never grew still cannot make the guard go on.
//
// A process's size, by which the guard measures its growth and ranks it, is the sum of the
// `Anonymous:` lines of its smaps, the `Rss:` of its shared mappings of memory-backed files (a
// shared anonymous map, a memfd, POSIX or System V shared memory), and, for each memfd it holds
// open by a file descriptor and has not mapped, that memfd's size or the pod's Shmem reading,
// whichever is less, since its end frees that memfd's pages too and Shmem bounds them. A memfd
// that a process the guard read maps counts through that mapping's `Rss` alone, and one that
// several of them hold by a descriptor counts once, for the largest of them (smapsSize,
// heldMemfdBytes, addHeldMemfds).
// The scan leaves out a zombie and a dead process, which hold no memory, and reads nothing of
// either past its stat and status: under gVisor a zombie's exe link answers EACCES, which would
// otherwise count it unread. A process in either state whose status counts more than one thread
// is one whose main thread alone has exited, alive with all its memory, and is read as live. A
// process whose exe, ns/pid or smaps fails to read after its stat was read is left out the same
// way when its stat, read again, shows it gone or exited, since it may have exited in between.
//
// After each scan of every process, on a goroutine of its own that no reading or kill waits for,
// the guard writes a processes line that names each large process with its role, its size and its
// executable (processesLine; lines.go): at the hour's scans, at a stay's first reading at or above
// the band's start and then once in each bandScanEvery, after a rise's first kill and after each
// stopped line it writes (startScans, takeScan), and as its own next line a scan line with how
// long that scan took (scanLine).
//
// Beside the guard, an issue pod's launcher runs Census (census.go), which lists the processes
// with stat-level reads alone 2 seconds after each census ends, and logs each role's new hourly
// highs of its process count and of its largest command tree. It ends nothing and changes none of
// the guard's decisions; it shares the launcher's log writer and the classifier with the guard.
//
// What it may end is its caller's to say (Classifier): the launcher protects Legion's own
// processes and the agents', in an issue pod's container and, as process 1 of the controller's
// container, in the controller's pod (INFRA-3531), whose every process it reports as the
// controller's and whose guard it starts at ControllerDefaults, or, where the controller's pod runs
// the launcher's roles-dir form, at ControllerRolesDirStart. In an issue pod it marks each role's
// agent too (Class.Agent) and each warm-up's set (Class.WarmUp), and runs the guard as an issue
// pod's (Config.IssuePod), which it tells by the pod's roles and not by its form. The package
// protects only its own process.
//
// In a pod that runs in a GKE Sandbox microVM (INFRA-3729) the launcher runs Guest in place of the
// guard (guest.go). The microVM's kernel is the pod's own, and its out-of-memory killer stops one
// process rather than the whole sandbox, so Guest ends nothing. At each scan it raises to
// oom_score_adj 1000 every process of a role that the same Classifier does not protect, and sets
// each protected process that reads above the starting score back to it, so that the kernel stops
// a command before an agent. It names each process that the kernel stopped from a rise of the
// cgroup's oom_kill counter, writes the guard's own ended line for it and gives the sink a Kill,
// through the guard's own writer (writeKill), with one of the kernel's two causes, the second for
// a process the Classifier protects; and it logs the cgroup's memory each hour, with the guard's
// processes line, under its own prefix, after each hour line and after each process the kernel
// stopped, each process sized by the RssAnon and RssShmem of its status. Like the guard, it runs
// only where its launcher is the container's first process.
package memoryguard

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// Settings are what a guard runs by: the act share and the floor share of the limit, in percent,
// the act share setting the urgent share too (urgentShare), the longest wait after the kills of a
// reading for the killed processes to exit, after which the guard decides at each reading and,
// with the reading not fallen, nothing grown since the kills and, at a reading at or above the
// urgent share in a stay with history, no process of the sets the urgent rule ends for the stay
// (urgentFirst, endsInStay), gives the rise up (watch), and the time between two readings.
type Settings struct {
	ActPercent   int
	FloorPercent int
	Wait         time.Duration
	Interval     time.Duration
}

// Defaults are the settings an issue pod's guard runs by before anyone has said otherwise, the
// shimwire defaults, which the daemon's configuration defaults for issue pods are too: one change
// moves both. Its act share is shimwire.MemoryGuardIssueActDefault, 75, so its band starts at 65%
// of the limit and its urgent share is 87.5%.
func Defaults() Settings {
	return SettingsOf(shimwire.LauncherMemoryGuard{
		ActPercent:           shimwire.MemoryGuardIssueActDefault,
		FloorPercent:         shimwire.MemoryGuardFloorDefault,
		WaitSeconds:          shimwire.MemoryGuardWaitDefault,
		IntervalMilliseconds: shimwire.MemoryGuardIntervalDefault,
	})
}

// ControllerDefaults are the settings the controller pod's guard runs by before anyone has said
// otherwise, in the launcher's single-role form (INFRA-3531, R4): Defaults with the controller
// pod's own act share, shimwire.MemoryGuardControllerActDefault, 85, and its own wait after a
// kill, shimwire.MemoryGuardControllerWaitDefault, which the daemon's configuration default for
// `controller_pod` holds too.
func ControllerDefaults() Settings {
	s := Defaults()
	s.ActPercent = shimwire.MemoryGuardControllerActDefault
	s.Wait = shimwire.MemoryGuardControllerWaitDefault * time.Second
	return s
}

// ControllerRolesDirStart is what the controller pod's guard runs by before the controller's first
// acknowledgement where its pod runs the launcher's roles-dir form (under a session writer
// audience): Defaults, an issue pod's wait included, with the controller pod's act share,
// shimwire.MemoryGuardControllerActDefault, since the pod is the controller's though its form is
// an issue pod's. Its first acknowledgement then hands it `controller_pod`'s settings, as the
// single-role form's does.
func ControllerRolesDirStart() Settings {
	s := Defaults()
	s.ActPercent = shimwire.MemoryGuardControllerActDefault
	return s
}

// SettingsOf is the settings an acknowledgement's member carries. It does not check the ranges
// (shimwire.LauncherMemoryGuard.Validate does, and Apply calls it).
func SettingsOf(w shimwire.LauncherMemoryGuard) Settings {
	return Settings{
		ActPercent:   w.ActPercent,
		FloorPercent: w.FloorPercent,
		Wait:         time.Duration(w.WaitSeconds) * time.Second,
		Interval:     time.Duration(w.IntervalMilliseconds) * time.Millisecond,
	}
}

// Class is what a classifier says of one process: the role whose process it is, "" outside
// every role (a line names it `none`), and whether the guard must spare it.
//
// Session is a process whose end ends its role's session: the role's role-init, its shim, and
// every direct child of the shim. The classifier marks them by their place in the tree, the agent
// and the shim's other direct children (the secrets renewer, the jj of a workspace read, the
// CodeGraph warm-up) alike, a superset of the agent whose only cost is a kill left unnamed, never
// a wrong name (Guest). Oh My Pi's helpers are not session processes, since one can end alone. The
// guest watch reads it; the guard ignores it.
//
// Agent is a role's agent, the Oh My Pi process the role's shim started, one process of each role
// at most: the classifier marks it by the session peer's rule, the oldest direct child of the
// role's shim that runs the start's agent executable, and marks nothing else, no Legion process,
// no helper of the agent, no role-init, shim or test database. It is Protected too: the guard never
// ends it by the order of ends, and in an issue pod (Config.IssuePod) ends it only where it would
// otherwise give a rise up, the agent that grew the most since the stay's base scan, by the floor
// or more, of a role whose newest acknowledgement carried AgentKills (endAgent). The guest watch
// ignores it.
//
// WarmUp is the pid of the CodeGraph warm-up whose set the process is of, the warm-up's own pid
// for the warm-up itself, and 0 for a process of no warm-up set: the issue pod's classifier marks
// the warm-up a role's shim started, and each detached build of a task's working copy's index a
// role's `legion working-copy` started, with every process under each, from the tree of each
// scan, so a process whose warm-up has ended is of no set at the next scan. At a decision the
// order of ends ranks, the guard ends the largest set whose processes hold the floor between them
// before every other process, in one batch (warmUpSet, sendRanked), and it hands the sink no report
// of the kill of a process the classification it decided on or any earlier one marked, whatever
// rule ended it (warmUps, reportKills). The guest watch ignores it.
type Class struct {
	Role      string
	Protected bool
	Session   bool
	Agent     bool
	WarmUp    int
}

// Classifier says, for each process of a scan, whose it is and whether the guard may end it. It
// is called once a scan, from the guard's loop when it acts and from its scans of every process,
// which may run at the same time. A pid absent from the map is a process the guard may end, of no
// role.
type Classifier func(t *Table) map[int]Class

func (c Classifier) classes(t *Table) map[int]Class {
	if c == nil {
		return nil
	}
	return c(t)
}

// Kill is one process the guard ended: the report its role is sent, which names the process by
// processName and carries none of its arguments, and Role, the role whose process it was, ""
// outside every role. Rule is which rule of the order of ends put it first (rank: ruleGrew,
// ruleNew, ruleGrewSinceKill or ruleLargest), or ruleUrgent for a process the urgent rule ended at
// a reading at or above the urgent share: beside the first, one that grew over the window or,
// where the decision holds a process that is not new to the stay, one of the sets the urgent rule
// ends for the stay, grown since its first kill, started during it and no fork with memory of its
// own, or new to it with memory of its own (endUrgent, endsInStay, and readOn after the first kill
// at the mark, INFRA-3531 R1 of spec versions 39, 41, 42, 43 and 46), or, at such a reading after a
// kill, one the guard read at the reading before that grew since that kill (endKnown, spec version
// 43); and the first kill of a reading of the wait where those sets are the one reason to act and
// the order puts another process first (urgentFirst, spec version 46); or ruleAgent for a role's
// agent the guard ended where it would otherwise give the rise up, whose report's Cause is
// shimwire.MemoryKillCauseGuardAgent (endAgent); or ruleSinceStop for a process an issue pod's
// guard ended after it gave the rise up, at a reading 1% of the limit or more above the lowest
// since the give-up, as the one that grew the most since it, by 1% of the limit or more
// (endSinceStop); or ruleWarmUp for a process of the warm-up set a decision the order of ends ranks
// ended first, in one batch (sendRanked). Sizes is where the sizes it was chosen by
// came from (sizesBand, sizesReread, sizesSearch or sizesReading), each ruleKernel and sizesKernel
// for a process the guest kernel killed (INFRA-3531 R3 of spec version 31). LessParent is how much
// of its size its rank did not count, as a fork that runs its parent's program
// (candidate.lessParent), 0 for every other process and every kill of the guest kernel (INFRA-3531
// R1 of spec version 33).
// NewRead is what the reads at the reading at the mark read of the processes new to the stay, for
// a first kill those reads decided (newRead.field), and the same for each kill of the urgent rule
// beside it, which carries the first kill's: how many they read, and of those how many hold memory
// of their own, the read-on's reads among them (readOn); "" for every other kill, which the line
// writes as `-`. WarmUp is the whole size of the largest warm-up set among the processes of the
// decision that ended it, taken before that decision's first kill, or warmUpNone where none of them
// is of a set (warmUpSet.field), the same for every kill of the decision; and First is firstYes for
// the decision's first kill sent and firstNo for every other. Both are "" for a
// kill of the guest kernel, which no decision of the guard's chose and which the line writes as
// `-`. The ended line carries the six (writeKill); the report on the wire carries none of them.
type Kill struct {
	shimwire.LauncherMemoryKill
	Role       string
	Rule       string
	Sizes      string
	LessParent uint64
	NewRead    string
	WarmUp     string
	First      string
}

// Clock is the time a guard reads and waits on. After is called by the guard's loop alone, one
// wait at a time, so a clock may reuse one timer for every wait; Now is also called by the scan of
// every process, on its own goroutine, to time the scan (scanLargest).
type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

// Signaler is how a guard ends a process: Open holds the process by its pid, so that the signal
// the handle sends reaches that process or none, even when the pid is taken by another process
// after the scan read it.
type Signaler interface {
	Open(pid int) (Handle, error)
}

// Handle is one process a Signaler holds.
type Handle interface {
	Kill() error
	Exited() bool
	Close() error
}

// Config is what a guard reads, whom it asks, and where it reports.
type Config struct {
	Proc     string
	Cgroup   string
	Classify Classifier
	Sink     func(Kill)
	Logf     func(format string, args ...any)
	Clock    Clock
	Signal   Signaler
	Start    Settings
	IssuePod bool
	Observe  func(now time.Time, reading, limit uint64)
}

type phase int

const (
	armed phase = iota
	waiting
	stopped
)

type afterKill struct {
	kills    []killedProc
	reading  uint64
	at       time.Time
	deadline time.Time
	fallen   bool
}

type killedProc struct {
	handle Handle
	key    procKey
	exited bool
}

type sentKill struct {
	target candidate
	rule   string
	at     time.Time
	warmUp bool
}

const (
	bandPercent  = 10
	growthWindow = 300 * time.Millisecond
	growthNoise  = 1 << 20
)

type procKey struct {
	pid   int
	start uint64
}

type sizeRead struct {
	at   time.Time
	size uint64
}

type procReads struct {
	window      []sizeRead
	readings    int
	before      forkRead
	readBefore  bool
	firstTaken  bool
	atReading   []forkRead
	programs    []program
	parents     []readParent
	beforeKill  int
	forkProgram program
}

type readParent struct {
	key       procKey
	readThere bool
}

type forkRead struct {
	size uint64
	fork bool
}

type program struct {
	exe  string
	args []string
}

func programOf(p *Process) program { return program{exe: p.Exe, args: p.Args} }

func (p program) is(q program) bool { return p.exe == q.exe && slices.Equal(p.args, q.args) }

func anotherProgram(read, later bool) bool { return read && !later }

type bandStay struct {
	least uint64
	grew  bool
}

type window struct {
	start, end    time.Time
	readings      bool
	readingHigh   uint64
	readingLow    uint64
	readingHighAt time.Time
	highLimit     uint64
	counters      bool
	counterHigh   uint64
	counterLow    uint64
	scanned       bool
	scannedHigh   uint64
	scanTaken     bool
	largest       scannedProcess
}

type scannedProcess struct {
	key        procKey
	class      Class
	size       uint64
	executable string
	cpuTicks   uint64
	cpuRead    bool
}

type processScan struct {
	trigger        string
	window, at     time.Time
	reading, limit uint64
	processes      []scannedProcess
	unread         int
	elapsed        time.Duration
	panicked       string
}

const counterEvery = 5 * time.Second

const bandScanEvery = 10 * time.Second

const stoppedEvery = time.Minute

const noLimit = 1 << 62

// Guard is one memory guard. One runs in a launcher (Run), and the settings of each role's
// acknowledgement reach it from that role's connection (Apply).
type Guard struct {
	killWriter
	proc          string
	classify      Classifier
	clock         Clock
	signal        Signaler
	self          int
	issuePod      bool
	observe       func(now time.Time, reading, limit uint64)
	smapsRead     func(pid int)
	scanSmapsRead func(pid int)
	identityRead  func(pid int)
	argsRead      func(pid int)
	counterRead   func()
	memfdLink     string

	mu         sync.Mutex
	settings   Settings
	on         bool
	agentKills map[string]bool
	dead       bool

	meminfoFile, limitFile, counterFile heldFile
	meminfoData                         []byte
	smaps                               []byte
	phase                               phase
	wait                                afterKill
	window                              window
	counterAt                           time.Time
	unreadLogged                        map[int]bool
	killFailures                        map[int]uint64
	stoppedAt                           time.Time
	stoppedLeftOut                      int
	stop                                keptGiveUp
	memfds                              map[memfdID]bool
	again                               readAgain
	sizes                               map[procKey]procReads
	held                                []candidate
	heldTable                           *Table
	stays                               map[procKey]bandStay
	stayTable                           *Table
	atKill                              map[procKey]forkRead
	atFirstKill                         map[procKey]forkRead
	firstKillKept                       bool
	sent                                []sentKill
	sentWarmUp                          warmUpSet
	decided                             []candidate
	warmUps                             map[procKey]bool
	lastRead                            []candidate
	lastTable                           *Table

	scans       sync.WaitGroup
	scanMu      sync.Mutex
	scanBusy    bool
	scanDone    *processScan
	scanSmaps   []byte
	scanMemfds  map[memfdID]bool
	pendingScan string
	scanLeftOut int
	bandScanAt  time.Time
	bandStayAt  time.Time
	agentBases  map[procKey]uint64
	agentBased  bool
	cmdline     []byte
}

// New is a guard of cfg, at cfg.Start or the default settings and on, with an id of its own.
func New(cfg Config) *Guard {
	proc := cmp.Or(cfg.Proc, "/proc")
	cgroup := cmp.Or(cfg.Cgroup, "/sys/fs/cgroup/memory")
	g := &Guard{
		killWriter:   newKillWriter(cfg.Logf, cfg.Sink),
		proc:         proc,
		classify:     cfg.Classify,
		clock:        cfg.Clock,
		signal:       cfg.Signal,
		observe:      cfg.Observe,
		self:         os.Getpid(),
		issuePod:     cfg.IssuePod,
		settings:     cmp.Or(cfg.Start, Defaults()),
		on:           true,
		agentKills:   map[string]bool{},
		meminfoFile:  heldFile{path: filepath.Join(proc, "meminfo")},
		limitFile:    heldFile{path: filepath.Join(cgroup, "memory.limit_in_bytes")},
		counterFile:  heldFile{path: filepath.Join(cgroup, "memory.usage_in_bytes")},
		unreadLogged: map[int]bool{},
		killFailures: map[int]uint64{},
		memfdLink:    memfdPrefix,
		memfds:       map[memfdID]bool{},
		again:        readAgain{sizes: map[procKey]uint64{}, memfds: map[memfdID]bool{}},
		sizes:        map[procKey]procReads{},
		atKill:       map[procKey]forkRead{},
		atFirstKill:  map[procKey]forkRead{},
		stays:        map[procKey]bandStay{},
		scanMemfds:   map[memfdID]bool{},
		agentBases:   map[procKey]uint64{},
		warmUps:      map[procKey]bool{},
	}
	if g.clock == nil {
		g.clock = &wallClock{}
	}
	if g.signal == nil {
		g.signal = defaultSignal()
	}
	return g
}

func newWatchID() string {
	var id [8]byte
	_, _ = rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

type killWriter struct {
	id       string
	logf     func(format string, args ...any)
	sink     func(Kill)
	sequence uint64
}

func newKillWriter(logf func(format string, args ...any), sink func(Kill)) killWriter {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return killWriter{id: newWatchID(), logf: logf, sink: sink}
}

func (w *killWriter) writeKill(k Kill, shmem uint64, report bool) {
	w.sequence++
	k.Guard, k.Sequence = w.id, w.sequence
	w.logf(endedLine, k.PID, roleName(k.Role), k.SizeBytes, k.ReadingBytes, k.CounterBytes, shmem, k.LimitBytes, k.Rule, k.Sizes, k.LessParent,
		cmp.Or(k.NewRead, "-"), cmp.Or(k.WarmUp, "-"), cmp.Or(k.First, "-"), k.Executable)
	if report && w.sink != nil {
		w.sink(k)
	}
}

// ID is the guard's own id, random for each guard, which every kill report carries: with the
// report's sequence it names one kill, so a report sent twice is applied once.
func (g *Guard) ID() string { return g.id }

// Apply takes role's acknowledgement in place: w, the settings it carried, and agentKills, whether
// it carried AgentKills. No settings turn the guard off and a later acknowledgement that carries
// them turns it on again, each with one line; settings that differ from the ones it runs by replace
// them with one line, and the same settings again change nothing and log nothing, since every
// role's connection carries them. Off, the guard keeps its readings and its hourly lines and ends
// nothing. Settings outside shimwire's ranges change nothing, with one line. So the settings are
// the newest acknowledgement's of any role. agentKills is role's own: it is kept for role alone,
// whatever the settings are and whether or not they change, so the guard ends a role's agent only
// where that role's newest acknowledgement carried it (endAgent), and one that changes only
// AgentKills is taken and writes no line. A guard that has turned off for good takes nothing.
// Apply is safe to call from any goroutine.
func (g *Guard) Apply(role string, w *shimwire.LauncherMemoryGuard, agentKills bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.dead {
		return
	}
	g.agentKills[role] = agentKills
	if w == nil {
		if g.on {
			g.on = false
			g.logf(noSettingsLine)
		}
		return
	}
	if err := w.Validate(); err != nil {
		g.logf(refusedLine, err)
		return
	}
	s := SettingsOf(*w)
	if g.on && s == g.settings {
		return
	}
	g.on, g.settings = true, s
	g.logf(settingsLine, s.ActPercent, s.FloorPercent, s.Wait, s.Interval)
}

func (g *Guard) endsAgentsOf(role string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.agentKills[role]
}

// Run reads and acts until ctx ends. It logs its start line once, with the first reading; a guard
// that cannot read the pod, or cannot end a process on this system, logs one line instead and
// waits for ctx without reading again, and so does a guard whose loop panicked (step). It returns
// once its scans have ended, after the line of a scan that ended after the last reading, written
// once (takeScan), under step's recover as the loop's own work is.
func (g *Guard) Run(ctx context.Context) {
	defer func() {
		g.scans.Wait()
		g.step(g.takeScan)
	}()
	defer g.release()
	if !g.step(g.begin) {
		<-ctx.Done()
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-g.clock.After(g.interval()):
		}
		if !g.step(func() bool { return g.tick(false) }) {
			<-ctx.Done()
			return
		}
	}
}

func (g *Guard) step(run func() bool) (on bool) {
	defer func() {
		if p := recover(); p != nil {
			g.releaseSmaps()
			g.diePanicked(panicReason("panic", p))
			on = false
		}
	}()
	return run()
}

func (g *Guard) begin() bool {
	if g.signal == nil {
		g.die("this build has no pidfd kill; the memory guard runs on Linux alone")
		return false
	}
	if h, err := g.signal.Open(g.self); err == nil {
		_ = h.Close()
	} else if f := fault.ProcError(fault.ProcSignal, err); f.Code == fault.ProcUnsupported {
		g.die(fmt.Sprintf("pidfd_open is not supported here: %v", err))
		return false
	}
	return g.tick(true)
}

func (g *Guard) tick(first bool) bool {
	now := g.clock.Now()
	reading, limit, reason := g.sample()
	if reason != "" {
		g.die(reason)
		return false
	}
	if g.observe != nil {
		g.observe(now, reading, limit)
	}
	s, on := g.current()
	if first {
		g.logf(startedLine, s.ActPercent, s.FloorPercent, s.Wait, s.Interval, limit, reading)
		g.window = window{start: now, end: now.Add(time.Hour)}
	}
	if !g.rollWindow(now) {
		return false
	}
	g.decideReading(now, s, on, reading, limit)
	if g.isDead() {
		return false
	}
	g.startScans(now, s, reading, limit)
	g.hour(now, reading, limit)
	return true
}

func (g *Guard) sample() (reading, limit uint64, reason string) {
	data, err := g.meminfoFile.read()
	if err != nil {
		return 0, 0, fmt.Sprintf("no readable AnonPages in %s: %v", g.meminfoFile.path, err)
	}
	g.meminfoData = data
	reading, ok := meminfoBytes(data, "AnonPages")
	if !ok {
		return 0, 0, "no AnonPages line in " + g.meminfoFile.path
	}
	data, err = g.limitFile.read()
	if err != nil {
		return 0, 0, fmt.Sprintf("no readable limit in %s: %v", g.limitFile.path, err)
	}
	limit, ok = parseCount(data)
	switch {
	case !ok || limit == 0:
		return 0, 0, fmt.Sprintf("no readable limit in %s: it reads %q", g.limitFile.path, bytes.TrimSpace(data))
	case limit >= noLimit:
		return 0, 0, fmt.Sprintf("the limit %d in %s is no limit", limit, g.limitFile.path)
	}
	return reading, limit, ""
}

func (g *Guard) decideReading(now time.Time, s Settings, on bool, reading, limit uint64) {
	before := g.phase
	g.decide(now, s, on, reading, limit)
	if before != waiting && g.phase == waiting {
		g.stop.end()
		g.wantScan(triggerKill)
	}
}

func (g *Guard) decide(now time.Time, s Settings, on bool, reading, limit uint64) {
	mark := share(limit, s.ActPercent)
	if !on {
		g.endWait()
		g.forgetSizes()
		if g.phase == stopped {
			g.keepStopped(reading, mark)
		}
		return
	}
	switch g.phase {
	case stopped:
		if g.keepStopped(reading, mark) {
			g.actAfterStop(now, s, reading, limit)
			return
		}
	case waiting:
		if reading >= mark {
			g.watch(now, s, reading, limit, mark)
			return
		}
		g.endWait()
	}
	if reading < bandStart(limit, s.ActPercent) {
		g.forgetSizes()
		return
	}
	if reading >= mark && g.held != nil {
		sent := g.endHeld(now, s, reading, limit)
		g.held, g.heldTable = nil, nil
		if sent {
			if a, ok := g.assessAt(now, readAgain{}); ok {
				if g.sinceStayKill(a.endable, a.table) {
					rank(a.endable)
				}
				g.keepKillSizes()
				g.lastRead, g.lastTable = a.endable, a.table
			}
			return
		}
		if g.isDead() {
			return
		}
	}
	a, ok := g.assessAt(now, readAgain{})
	if !ok {
		return
	}
	g.keepStayTable(a.table)
	switch {
	case reading < mark:
		g.sinceStayKill(a.endable, a.table)
		g.held, g.heldTable = a.endable, a.table
		g.keepStays(a.endable, a.table)
	default:
		if g.sinceStayKill(a.endable, a.table) {
			rank(a.endable)
		}
		g.act(now, s, reading, limit, &a, 0, withHistory(a.endable))
	}
}

func (g *Guard) endHeld(now time.Time, s Settings, reading, limit uint64) bool {
	floor := share(limit, s.FloorPercent)
	grew, heldBytes := g.orderHeld(now)
	if len(g.held) == 0 || heldBytes < floor {
		return false
	}
	g.clearEndedSets(g.held, g.heldTable)
	sizes := sizesBand
	var readField string
	var read newRead
	var search startedSearch
	var cache argsCache
	urgent := reading >= urgentShare(limit, s.ActPercent)
	half, whole := now.Add(s.Interval/2), now.Add(s.Interval)
	sent := false
	if !grew || urgent {
		g.rereadHeld(now, half, &cache)
		grewSince := slices.ContainsFunc(g.held, func(c candidate) bool { return c.growth > 0 })
		g.discountForks(now, g.held, g.heldTable, &cache)
		read = g.heldNewRead(now)
		if grewSince && urgent {
			if sizeSum(g.held) < floor {
				return false
			}
			g.sinceStayKill(g.held, g.heldTable)
			set, cs := largestWarmUp(g.held), g.held
			if set.holds(floor) {
				for _, c := range g.held {
					if c.warmUp == set.leader {
						g.decided = append(g.decided, c)
					}
				}
				rank(g.decided)
				cs = g.decided
			}
			sent = g.sendRanked(now, s, reading, floor, set, cs, slices.MinFunc(g.held, orderOfEnds))
			clear(g.decided)
			g.decided = g.decided[:0]
			if !sent {
				return false
			}
		}
		if !grewSince || urgent {
			inBudget := func() bool { return g.clock.Now().Before(half) || g.readOnNew(read, whole) }
			batch := sent && g.sent[0].rule == ruleWarmUp
			take := func(c *candidate) bool { return inBudget() && (!batch || !g.triedHere(c)) }
			pastHalf := func() bool { return !g.clock.Now().Before(half) }
			g.readHeldNew(now, false, take, &read, &cache, nil)
			g.startedSince(&search, now, pastHalf, inBudget, &read, &cache, nil)
			g.readHeldNew(now, true, take, &read, &cache, nil)
		}
		reread := g.settleNew(now)
		if !sent && (len(g.held) == 0 || sizeSum(g.held) < floor) {
			return false
		}
		if reread {
			sizes = sizesReread
		}
		readField = read.field()
	} else {
		g.discountForks(now, g.held, g.heldTable, &cache)
	}
	if len(search.found) > 0 {
		g.held = append(g.held, search.found...)
		sizes = sizesSearch
	}
	g.sinceStayKill(g.held, g.heldTable)
	rank(g.held)
	if !sent && !g.sendRanked(now, s, reading, floor, largestWarmUp(g.held), g.held, g.held[0]) {
		return false
	}
	history := withHistory(g.held)
	g.endUrgent(s, reading, limit, g.held, history)
	if urgent && history {
		g.readOn(now, whole, &search, &read, &cache)
		readField = read.field()
	}
	g.reportKills(reading, limit, sizes, readField)
	return true
}

func sizeSum(cs []candidate) uint64 {
	var total uint64
	for _, c := range cs {
		total += c.size
	}
	return total
}

type newRead struct{ reached, own int }

func (r *newRead) add(c *candidate) {
	r.reached++
	if c.rankSize() > 0 {
		r.own++
	}
}

func (r newRead) field() string { return strconv.Itoa(r.reached) + ":" + strconv.Itoa(r.own) }

func (g *Guard) readOnNew(r newRead, whole time.Time) bool {
	return r.reached == 0 || r.own == 0 && g.clock.Now().Before(whole)
}

func (g *Guard) heldNewRead(now time.Time) newRead {
	var r newRead
	for i := range g.held {
		if c := &g.held[i]; c.newToStay && g.readAt(c, now) {
			r.add(c)
		}
	}
	return r
}

func (g *Guard) readAt(c *candidate, now time.Time) bool {
	r := g.sizes[procKey{pid: c.PID, start: c.StartTime}]
	return r.readAt(now)
}

func (r *procReads) readAt(at time.Time) bool {
	n := len(r.window)
	return n > 0 && r.window[n-1].at.Equal(at)
}

func (r *procReads) newToStayAt(at time.Time) bool {
	readings := r.readings
	if r.readAt(at) {
		readings--
	}
	return readings < 2
}

func (g *Guard) readHeldNew(now time.Time, forks bool, take func(c *candidate) bool, read *newRead, cache *argsCache, end func(c *candidate)) {
	defer g.releaseSmaps()
	kept := g.held[:0]
	for _, c := range g.held {
		if c.newToStay && c.nothingAtBand == forks && !g.readAt(&c, now) && take(&c) {
			size, err := g.size(c.PID, nil)
			if err != nil || !g.reidentify(c.Process, cache) {
				continue
			}
			c.size, c.unreached = size+c.descriptorBytes, false
			g.keepSize(now, &c)
			g.discountFork(now, &c, g.heldTable, cache)
			read.add(&c)
			if end != nil {
				end(&c)
			}
		}
		kept = append(kept, c)
	}
	g.held = kept
}

func (g *Guard) settleNew(now time.Time) (reread bool) {
	for i := range g.held {
		c := &g.held[i]
		at := g.readAt(c, now)
		c.unreached = c.newToStay && !at
		reread = reread || at
	}
	return reread
}

func (g *Guard) orderHeld(now time.Time) (grew bool, heldBytes uint64) {
	atMark, atBand := false, false
	for _, c := range g.held {
		reads := g.sizes[procKey{pid: c.PID, start: c.StartTime}].window
		if len(reads) == 0 {
			continue
		}
		atMark = atMark || len(reads)-windowStart(reads, now) >= 2
		atBand = atBand || len(reads)-windowStart(reads, reads[len(reads)-1].at) >= 2
	}
	bandWindow := !atMark && atBand
	for i := range g.held {
		c := &g.held[i]
		r := g.sizes[procKey{pid: c.PID, start: c.StartTime}]
		end := now
		if bandWindow && len(r.window) > 0 {
			end = r.window[len(r.window)-1].at
		}
		c.growth = growthOver(r.window[windowStart(r.window, end):], c.size)
		c.newToStay = r.newToStayAt(now)
		c.nothingAtBand = c.newToStay && c.rankSize() == 0
		grew = grew || c.growth > 0
		heldBytes += c.size
	}
	return grew, heldBytes
}

type startedSearch struct {
	listed  bool
	t       *Table
	pids    []int
	next    int
	started map[int]*Process
	left    bool
	found   []candidate
}

func (g *Guard) startedSince(sr *startedSearch, now time.Time, oneAtATime, goOn func() bool, read *newRead, cache *argsCache, end func(c *candidate)) {
	if !sr.listed {
		if !goOn() {
			return
		}
		sr.listed = true
		g.listStarted(sr)
	}
	t := sr.t
	if t == nil {
		return
	}
	defer g.releaseSmaps()
	cmdline := g.cmdlineBuffer()
	for {
		from := sr.next
		for ; !sr.left && sr.next < len(sr.pids); sr.next++ {
			if sr.next > from && oneAtATime() || !goOn() {
				break
			}
			pid := sr.pids[sr.next]
			if g.identityRead != nil {
				g.identityRead(pid)
			}
			p, err := readProcess(g.proc, pid, cmdline)
			if err != nil {
				if p == nil && (fault.ProcScanClass(err) == fault.Gone || errors.Is(err, errExited)) {
					continue
				}
				t.unread[pid] = err
			}
			if p != nil {
				sr.started[pid] = p
			}
		}
		if sr.next == from && !sr.left {
			break
		}
		sr.left = false
		placed := placeStarted(t, sr.started)
		for _, p := range placed {
			t.byPID[p.PID] = p
		}
		clear(t.children)
		t.linkChildren()
		g.applyKillFailures(t)
		classes := g.classify.classes(t)
		for _, p := range placed {
			if classes[p.PID].WarmUp != 0 {
				g.warmUps[procKey{pid: p.PID, start: p.StartTime}] = true
			}
		}
		slices.SortFunc(placed, func(x, y *Process) int {
			return cmp.Or(cmp.Compare(y.StartTime, x.StartTime), cmp.Compare(y.PID, x.PID))
		})
		var waiting []int
		for _, p := range placed {
			if !g.mayEnd(t, classes, p.PID) {
				continue
			}
			if !goOn() {
				sr.left = true
				break
			}
			delete(sr.started, p.PID)
			size, err := g.size(p.PID, nil)
			if err != nil {
				continue
			}
			c := candidate{Process: p, role: classes[p.PID].Role, size: size, warmUp: classes[p.PID].WarmUp}
			g.keepSize(now, &c)
			g.discountFork(now, &c, t, cache)
			read.add(&c)
			for i := range sr.found {
				if f := &sr.found[i]; f.PPID == c.PID {
					own := f.rankSize() > 0
					g.discountFork(now, f, t, cache)
					if own && f.rankSize() == 0 {
						read.own--
					}
				}
			}
			sr.found = append(sr.found, c)
			if end == nil {
				continue
			}
			waiting = slices.DeleteFunc(waiting, func(i int) bool {
				if sr.found[i].PPID != c.PID {
					return false
				}
				end(&sr.found[i])
				return true
			})
			_, parentWaits := sr.started[c.PPID]
			if parentWaits && g.mayEnd(t, classes, c.PPID) && g.sameProgram(c.Process, t.byPID[c.PPID], cache) {
				waiting = append(waiting, len(sr.found)-1)
			} else {
				end(&sr.found[len(sr.found)-1])
			}
		}
		for _, i := range waiting {
			end(&sr.found[i])
		}
		if !goOn() {
			break
		}
	}
}

func (g *Guard) listStarted(sr *startedSearch) {
	band := g.heldTable
	if band == nil {
		return
	}
	entries, err := os.ReadDir(g.proc)
	if err != nil {
		return
	}
	t := &Table{proc: g.proc, byPID: make(map[int]*Process, len(band.byPID)), children: map[int][]*Process{}, unread: map[int]error{}}
	var newPIDs []int
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 {
			continue
		}
		p, held := band.byPID[pid]
		reason, unread := band.unread[pid]
		if !held && !unread {
			newPIDs = append(newPIDs, pid)
			continue
		}
		if held {
			t.byPID[pid] = p
		}
		if unread {
			t.unread[pid] = reason
		}
	}
	if len(newPIDs) == 0 {
		return
	}
	slices.SortFunc(newPIDs, func(x, y int) int { return cmp.Compare(y, x) })
	sr.t, sr.pids, sr.started = t, newPIDs, map[int]*Process{}
}

func (g *Guard) mayEnd(t *Table, classes map[int]Class, pid int) bool {
	_, unread := t.unread[pid]
	return !unread && pid != g.self && !classes[pid].Protected
}

func placeStarted(t *Table, started map[int]*Process) []*Process {
	placed := make(map[int]bool, len(started))
	for again := true; again; {
		again = false
		for pid, p := range started {
			if _, listed := t.byPID[p.PPID]; !placed[pid] && (listed || placed[p.PPID]) {
				placed[pid], again = true, true
			}
		}
	}
	out := make([]*Process, 0, len(placed))
	for pid, p := range started {
		if placed[pid] {
			out = append(out, p)
		}
	}
	return out
}

func (g *Guard) rereadHeld(now, deadline time.Time, cache *argsCache) {
	defer g.releaseSmaps()
	slices.SortFunc(g.held, func(x, y candidate) int {
		xTier, xGrowth := g.rereadOrder(x)
		yTier, yGrowth := g.rereadOrder(y)
		return cmp.Or(cmp.Compare(xTier, yTier), cmp.Compare(yGrowth, xGrowth),
			cmp.Compare(y.StartTime, x.StartTime), cmp.Compare(y.PID, x.PID))
	})
	kept := g.held[:0]
	read, passed := false, false
	for _, c := range g.held {
		if tier, _ := g.rereadOrder(c); !passed && tier < notReread {
			passed = read && !g.clock.Now().Before(deadline)
			if !passed {
				read = true
				size, err := g.size(c.PID, nil)
				if err != nil || !g.reidentify(c.Process, cache) {
					continue
				}
				c.size = size + c.descriptorBytes
				held := c.growth
				g.keepSize(now, &c)
				c.growth = max(c.growth, held)
			}
		}
		kept = append(kept, c)
	}
	g.held = kept
}

func (g *Guard) reidentify(p *Process, cache *argsCache) bool {
	parent, listed := g.heldTable.byPID[p.PPID]
	if !listed || !g.sameProgram(p, parent, cache) {
		return true
	}
	dir := filepath.Join(g.proc, strconv.Itoa(p.PID))
	exe, err := os.Readlink(filepath.Join(dir, "exe"))
	if err != nil {
		return false
	}
	p.Exe, p.Args, p.argsWhole = exe, nil, false
	buf := g.cmdlineBuffer()
	if cmdline, err := readHead(filepath.Join(dir, "cmdline"), buf); err == nil {
		p.Args, p.argsWhole = splitCmdline(cmdline), len(cmdline) < len(buf)
	}
	return true
}

func (g *Guard) cmdlineBuffer() []byte {
	if g.cmdline == nil {
		g.cmdline = make([]byte, classifierArgsBytes)
	}
	return g.cmdline
}

const (
	grewInTheBand = iota
	newToTheStay
	notReread
)

func (g *Guard) rereadOrder(c candidate) (tier int, growth uint64) {
	switch stay := g.stays[procKey{pid: c.PID, start: c.StartTime}]; {
	case stay.grew:
		return grewInTheBand, c.size - min(stay.least, c.size)
	case c.newToStay && !c.nothingAtBand:
		return newToTheStay, 0
	}
	return notReread, 0
}

func (g *Guard) watch(now time.Time, s Settings, reading, limit, mark uint64) {
	w := &g.wait
	exited := true
	for i := range w.kills {
		k := &w.kills[i]
		k.exited = k.exited || k.handle.Exited()
		exited = exited && k.exited
	}
	w.fallen = w.fallen || fell(w.reading, reading, mark)
	passed := !now.Before(w.deadline)
	if (exited || passed) && reading >= urgentShare(limit, s.ActPercent) {
		g.watchUrgent(now, s, reading, limit, exited, passed)
		return
	}
	if a, ok := g.assessAt(now, readAgain{}); ok {
		g.decideWait(now, s, reading, limit, &a, exited, passed)
	}
}

func (g *Guard) decideWait(now time.Time, s Settings, reading, limit uint64, a *assessment, exited, passed bool) {
	w := &g.wait
	for _, k := range w.kills {
		if !k.exited {
			a.leaveOut(k.key)
		}
	}
	grown := g.grownSinceKill(a.endable, a.table)
	rank(a.endable)
	floor := share(limit, s.FloorPercent)
	switch {
	case !exited && !passed:
	case w.fallen || grown && a.endableBytes >= floor:
		g.endWait()
		g.act(now, s, reading, limit, a, 0, withHistory(a.endable))
		return
	default:
		history := withHistory(a.endable)
		if first := g.urgentFirst(s, reading, limit, a.endable, history); first >= 0 && a.endableBytes >= floor {
			g.endWait()
			g.act(now, s, reading, limit, a, first, history)
			return
		}
		if passed {
			g.endWait()
			g.giveUp(now, s, reasonNotFallen, reading, limit, a)
			return
		}
	}
	g.lastRead, g.lastTable = a.endable, a.table
}

func (g *Guard) watchUrgent(now time.Time, s Settings, reading, limit uint64, exited, passed bool) {
	clear(g.again.sizes)
	clear(g.again.memfds)
	sent, history, left := g.endKnown(now, s, reading, limit, g.again)
	a, ok := g.assessAt(now, g.again)
	if !ok || g.isDead() {
		if sent {
			g.reportKills(reading, limit, sizesReading, "")
		}
		return
	}
	if !sent {
		g.decideWait(now, s, reading, limit, &a, exited, passed)
		return
	}
	for _, key := range left {
		a.leaveOut(key)
	}
	for _, k := range g.wait.kills {
		a.leaveOut(k.key)
	}
	g.sinceStayKill(a.endable, a.table)
	rank(a.endable)
	g.endRest(s, reading, limit, &a, history || withHistory(a.endable))
}

type readAgain struct {
	sizes  map[procKey]uint64
	memfds map[memfdID]bool
}

func (g *Guard) endKnown(now time.Time, s Settings, reading, limit uint64, again readAgain) (sent, history bool, left []procKey) {
	defer g.releaseSmaps()
	floor := share(limit, s.FloorPercent)
	known := slices.DeleteFunc(slices.Clone(g.lastRead), func(c candidate) bool { return g.triedHere(&c) })
	g.clearEndedSets(known, g.lastTable)
	history = slices.ContainsFunc(known, func(c candidate) bool {
		r := g.sizes[procKey{pid: c.PID, start: c.StartTime}]
		return !r.newToStayAt(now) && g.stillRuns(c.Process)
	})
	var cache argsCache
	kept := known[:0]
	var before []killedProc
	swept := 0
	defer func() {
		if sent {
			for _, k := range before {
				_ = k.handle.Close()
			}
		}
	}()
	batched := false
	for i, c := range known {
		if sent && g.triedHere(&c) {
			continue
		}
		key := procKey{pid: c.PID, start: c.StartTime}
		size, err := g.size(c.PID, again.memfds)
		if err != nil {
			continue
		}
		again.sizes[key] = size
		c.size = size + c.descriptorBytes
		g.keepSize(now, &c)
		g.discountFork(now, &c, g.lastTable, &cache)
		c.sinceFirstKill = g.growthSinceStayKill(&c)
		kept = append(kept, c)
		if !sent && keepGrowth(g.atKill, &c) > 0 && sizeSum(kept)+sizeSum(known[i+1:]) >= floor {
			before = slices.Clone(g.wait.kills)
			var set warmUpSet
			cs := kept
			if ofSet := func(c candidate) bool { return c.warmUp != 0 }; slices.ContainsFunc(kept, ofSet) || slices.ContainsFunc(known[i+1:], ofSet) {
				g.decided = append(append(g.decided[:0], kept...), known[i+1:]...)
				cs, set = g.decided, largestWarmUp(g.decided)
			}
			if batched {
				g.sentWarmUp = set
				sent = !g.triedHere(&c) && g.sendFirst(now, s, reading, c)
			} else {
				batched = set.holds(floor)
				sent = g.sendRanked(now, s, reading, floor, set, cs, c)
			}
			clear(g.decided)
			g.decided = g.decided[:0]
		}
		if !sent {
			continue
		}
		for ; swept < len(kept); swept++ {
			if p := &kept[swept]; !g.triedHere(p) && (keepGrowth(g.atKill, p) > 0 || g.urgentEnds(p, history)) {
				g.sendBeside(*p, ruleUrgent)
			}
		}
	}
	if sent {
		for _, k := range before {
			if !k.exited {
				left = append(left, k.key)
			}
		}
	}
	return sent, history, left
}

func (g *Guard) stillRuns(p *Process) bool {
	dir := filepath.Join(g.proc, strconv.Itoa(p.PID))
	stat, err := os.ReadFile(filepath.Join(dir, "stat"))
	if err != nil {
		return false
	}
	read, err := parseStat(stat)
	return err == nil && read.StartTime == p.StartTime && !exited(dir, read.state)
}

func (g *Guard) clearEndedSets(cs []candidate, t *Table) {
	for i := range cs {
		leader := cs[i].warmUp
		if leader == 0 || slices.ContainsFunc(cs[:i], func(c candidate) bool { return c.warmUp == leader }) {
			continue
		}
		if p, listed := t.byPID[leader]; listed && g.stillRuns(p) {
			continue
		}
		for j := i; j < len(cs); j++ {
			if cs[j].warmUp == leader {
				cs[j].warmUp = 0
			}
		}
	}
}

func (g *Guard) urgentFirst(s Settings, reading, limit uint64, cs []candidate, history bool) int {
	if reading < urgentShare(limit, s.ActPercent) || !history || !slices.ContainsFunc(cs, func(c candidate) bool { return g.endsInStay(&c) }) {
		return -1
	}
	return slices.IndexFunc(cs, func(c candidate) bool { return g.urgentEnds(&c, history) })
}

func bandStart(limit uint64, act int) uint64 {
	mark, band := share(limit, act), share(limit, bandPercent)
	if band > mark {
		return 0
	}
	return mark - band
}

func urgentShare(limit uint64, act int) uint64 {
	mark := share(limit, act)
	return mark + (limit-mark)/2
}

func (g *Guard) assessAt(now time.Time, again readAgain) (assessment, bool) {
	a, err := g.assess(now, again)
	g.releaseSmaps()
	if err != nil {
		g.die(fmt.Sprintf("cannot list the processes in %s: %v", g.proc, err))
		return assessment{}, false
	}
	return a, true
}

func fell(atKill, reading, mark uint64) bool { return reading < atKill || reading < mark }

func (g *Guard) act(now time.Time, s Settings, reading, limit uint64, a *assessment, first int, history bool) {
	floor := share(limit, s.FloorPercent)
	if len(a.endable) == 0 || a.endableBytes < floor {
		g.giveUp(now, s, reasonNothingToEnd, reading, limit, a)
		return
	}
	set := largestWarmUp(a.endable)
	if first == 0 {
		if !g.sendRanked(now, s, reading, floor, set, a.endable, a.endable[0]) {
			return
		}
	} else {
		g.sentWarmUp = set
		if !g.sendFirst(now, s, reading, a.endable[first]) {
			return
		}
		g.sent[0].rule = ruleUrgent
	}
	g.endRest(s, reading, limit, a, history)
}

func (g *Guard) endRest(s Settings, reading, limit uint64, a *assessment, history bool) {
	g.endUrgent(s, reading, limit, a.endable, history)
	g.finishReadingKills(reading, limit, a)
}

func (g *Guard) finishReadingKills(reading, limit uint64, a *assessment) {
	g.reportKills(reading, limit, sizesReading, "")
	g.keepKillSizes()
	g.lastRead, g.lastTable = a.endable, a.table
}

func (g *Guard) giveUp(now time.Time, s Settings, reason string, reading, limit uint64, a *assessment) {
	if g.endSinceStop(now, s, reading, limit, a) || g.endAgent(now, s, reading, limit, a) {
		return
	}
	g.stopRise(now, reason, reading, limit, a)
}

func (g *Guard) endAgent(now time.Time, s Settings, reading, limit uint64, a *assessment) bool {
	if len(g.agentBases) == 0 {
		return false
	}
	classes := a.classes
	agentBase := func(p *Process) (uint64, bool) {
		class := classes[p.PID]
		base, based := g.agentBases[procKey{pid: p.PID, start: p.StartTime}]
		_, unread := a.table.unread[p.PID]
		if !class.Agent || !based || unread || p.PID == g.self || !g.endsAgentsOf(class.Role) {
			return 0, false
		}
		return base, true
	}
	eligible := false
	for _, p := range a.table.byPID {
		if _, ok := agentBase(p); ok {
			eligible = true
			break
		}
	}
	if !eligible {
		return false
	}
	shmem, _ := meminfoBytes(g.meminfoData, "Shmem")
	read, _ := g.sizeEvery(a.table, &g.smaps, g.memfds, shmem, g.smapsRead)
	g.releaseSmaps()
	chosen := grewMost(read, share(limit, s.FloorPercent), func(c *candidate) (uint64, bool) {
		return agentBase(c.Process)
	})
	if chosen == nil {
		return false
	}
	chosen.role = classes[chosen.PID].Role
	if g.endChosen(now, s, reading, limit, a, *chosen, ruleAgent) {
		delete(g.agentBases, procKey{pid: chosen.PID, start: chosen.StartTime})
	}
	return true
}

func (g *Guard) endChosen(now time.Time, s Settings, reading, limit uint64, a *assessment, c candidate, rule string) bool {
	g.sentWarmUp = largestWarmUp(a.endable)
	if !g.sendFirst(now, s, reading, c) {
		return false
	}
	g.sent[0].rule = rule
	g.finishReadingKills(reading, limit, a)
	return true
}

func (g *Guard) keepStopped(reading, mark uint64) bool {
	if reading < mark {
		g.stop.end()
		g.phase = armed
		return false
	}
	if g.stop.kept() {
		g.stop.low = min(g.stop.low, reading)
	}
	return true
}

func (g *Guard) actAfterStop(now time.Time, s Settings, reading, limit uint64) {
	if !g.stop.kept() || reading-g.stop.low < limit/100 {
		return
	}
	a, ok := g.assessAt(now, readAgain{})
	if !ok {
		return
	}
	g.keepStayTable(a.table)
	g.act(now, s, reading, limit, &a, 0, withHistory(a.endable))
	if g.phase != waiting {
		g.forgetSizes()
	}
}

func (g *Guard) endSinceStop(now time.Time, s Settings, reading, limit uint64, a *assessment) bool {
	chosen := grewMost(a.endable, limit/100, g.stop.base)
	if chosen == nil {
		return false
	}
	g.endChosen(now, s, reading, limit, a, *chosen, ruleSinceStop)
	return true
}

func grewMost(cs []candidate, least uint64, base func(*candidate) (uint64, bool)) *candidate {
	var chosen *candidate
	var most uint64
	for i := range cs {
		c := &cs[i]
		b, ok := base(c)
		if !ok || c.size < b || c.size-b < least {
			continue
		}
		if growth := c.size - b; chosen == nil || growth > most || growth == most && c.PID < chosen.PID {
			chosen, most = c, growth
		}
	}
	return chosen
}

func (g *Guard) sendFirst(now time.Time, s Settings, reading uint64, first candidate) bool {
	h := g.signalKill(first)
	if h == nil {
		return false
	}
	g.phase = waiting
	g.wait = afterKill{
		kills:    append(g.wait.kills[:0], killedProc{handle: h, key: procKey{pid: first.PID, start: first.StartTime}}),
		reading:  reading,
		at:       now,
		deadline: now.Add(s.Wait),
	}
	g.sent = append(g.sent[:0], sentKill{target: first, rule: first.rule(), at: g.clock.Now(), warmUp: g.ofWarmUp(&first)})
	return true
}

type warmUpSet struct {
	leader int
	bytes  uint64
}

func largestWarmUp(cs []candidate) warmUpSet {
	var largest warmUpSet
	for i := range cs {
		leader := cs[i].warmUp
		if leader == 0 || slices.ContainsFunc(cs[:i], func(c candidate) bool { return c.warmUp == leader }) {
			continue
		}
		set := warmUpSet{leader: leader}
		for _, c := range cs[i:] {
			if c.warmUp == leader {
				set.bytes += c.size
			}
		}
		if largest.leader == 0 || set.bytes > largest.bytes || set.bytes == largest.bytes && leader < largest.leader {
			largest = set
		}
	}
	return largest
}

func (w warmUpSet) holds(floor uint64) bool { return w.leader != 0 && w.bytes >= floor }

func (w warmUpSet) field() string {
	if w.leader == 0 {
		return warmUpNone
	}
	return strconv.FormatUint(w.bytes, 10)
}

func (g *Guard) sendRanked(now time.Time, s Settings, reading, floor uint64, set warmUpSet, cs []candidate, first candidate) bool {
	g.sentWarmUp = set
	if !set.holds(floor) {
		return g.sendFirst(now, s, reading, first)
	}
	return g.sendWarmUp(now, s, reading, set.leader, cs) || !g.triedHere(&first) && g.sendFirst(now, s, reading, first)
}

func (g *Guard) sendWarmUp(now time.Time, s Settings, reading uint64, leader int, cs []candidate) bool {
	sent := false
	send := func(c *candidate) {
		if g.triedHere(c) {
			return
		}
		if sent {
			g.sendBeside(*c, ruleWarmUp)
			return
		}
		if sent = g.sendFirst(now, s, reading, *c); sent {
			g.sent[0].rule = ruleWarmUp
		}
	}
	for i := range cs {
		if cs[i].PID == leader && cs[i].warmUp == leader {
			send(&cs[i])
		}
	}
	for i := range cs {
		if cs[i].warmUp == leader && cs[i].PID != leader {
			send(&cs[i])
		}
	}
	return sent
}

func (g *Guard) ofWarmUp(c *candidate) bool {
	return c.warmUp != 0 || g.warmUps[procKey{pid: c.PID, start: c.StartTime}]
}

func (g *Guard) endUrgent(s Settings, reading, limit uint64, cs []candidate, history bool) {
	if reading < urgentShare(limit, s.ActPercent) {
		return
	}
	for i := range cs {
		if c := &cs[i]; !g.triedHere(c) && g.urgentEnds(c, history) {
			g.sendBeside(*c, ruleUrgent)
		}
	}
}

func (g *Guard) urgentEnds(c *candidate, history bool) bool {
	return c.growth > 0 || history && g.endsInStay(c)
}

func withHistory(cs []candidate) bool {
	return slices.ContainsFunc(cs, func(c candidate) bool { return !c.newToStay })
}

func (g *Guard) endsInStay(c *candidate) bool {
	return !c.unreached && (c.inNewTier() || c.sinceFirstKill > 0 || !c.fork && c.rankSize() > 0 && g.startedInStay(c))
}

func (g *Guard) startedInStay(c *candidate) bool {
	return g.stayTable != nil && !lists(g.stayTable, procKey{pid: c.PID, start: c.StartTime})
}

func (g *Guard) sendBeside(c candidate, rule string) {
	if h := g.signalKill(c); h != nil {
		g.wait.kills = append(g.wait.kills, killedProc{handle: h, key: procKey{pid: c.PID, start: c.StartTime}})
		g.sent = append(g.sent, sentKill{target: c, rule: rule, at: g.clock.Now(), warmUp: g.ofWarmUp(&c)})
	}
}

func (g *Guard) readOn(now, whole time.Time, sr *startedSearch, read *newRead, cache *argsCache) {
	before := func() bool { return g.clock.Now().Before(whole) }
	take := func(c *candidate) bool { return before() && !g.triedHere(c) }
	end := func(c *candidate) {
		if g.firstKillKept {
			c.sinceFirstKill = g.growthSinceStayKill(c)
		}
		if g.urgentEnds(c, true) {
			g.sendBeside(*c, ruleUrgent)
		}
	}
	g.readHeldNew(now, false, take, read, cache, end)
	oneAtATime := func() bool { return true }
	g.startedSince(sr, now, oneAtATime, before, read, cache, end)
	g.readHeldNew(now, true, take, read, cache, end)
}

func (g *Guard) triedHere(c *candidate) bool {
	key := procKey{pid: c.PID, start: c.StartTime}
	if start, failed := g.killFailures[c.PID]; failed && start == c.StartTime {
		return true
	}
	return slices.ContainsFunc(g.wait.kills, func(k killedProc) bool { return k.key == key })
}

func (g *Guard) reportKills(reading, limit uint64, sizes, newRead string) {
	shared := Kill{
		LauncherMemoryKill: shimwire.LauncherMemoryKill{
			ReadingBytes: reading,
			CounterBytes: g.readCounter(g.clock.Now()),
			LimitBytes:   limit,
			Cause:        shimwire.MemoryKillCauseGuard,
		},
		Sizes:   sizes,
		NewRead: newRead,
		WarmUp:  g.sentWarmUp.field(),
		First:   firstNo,
	}
	shmem, _ := meminfoBytes(g.meminfoData, "Shmem")
	for i, k := range g.sent {
		kill := shared
		kill.PID = k.target.PID
		kill.Executable = processName(k.target.Process)
		kill.SizeBytes = k.target.size
		kill.At = k.at
		kill.Role = k.target.role
		kill.Rule = k.rule
		if k.rule == ruleAgent {
			kill.Cause = shimwire.MemoryKillCauseGuardAgent
		}
		if i == 0 {
			kill.First = firstYes
		}
		kill.LessParent = k.target.lessParent
		g.writeKill(kill, shmem, !k.warmUp)
	}
}

func (g *Guard) signalKill(target candidate) Handle {
	h, err := g.signal.Open(target.PID)
	if err != nil {
		g.killFailed(target.Process, err)
		return nil
	}
	if start, err := ReadStartTime(g.proc, target.PID); err != nil || start != target.StartTime {
		_ = h.Close()
		return nil
	}
	if h.Exited() {
		_ = h.Close()
		return nil
	}
	if err := h.Kill(); err != nil {
		_ = h.Close()
		g.killFailed(target.Process, err)
		return nil
	}
	return h
}

func (g *Guard) killFailed(p *Process, err error) {
	f := fault.ProcError(fault.ProcSignal, err)
	switch {
	case f != nil && f.Code == fault.ProcUnsupported:
		g.die(fmt.Sprintf("pidfd is not supported here: %v", err))
	case f != nil && f.Class == fault.Gone:
	default:
		g.noteKillFailure(p, err)
	}
}

var errKillFailed = errors.New("the kill failed")

func (g *Guard) noteKillFailure(p *Process, err error) {
	g.killFailures[p.PID] = p.StartTime
	g.logf(killFailedLine, p.PID, err)
}

func (g *Guard) applyKillFailures(t *Table) {
	for pid, start := range g.killFailures {
		if p, listed := t.byPID[pid]; listed && p.StartTime == start {
			t.unread[pid] = errKillFailed
		} else {
			delete(g.killFailures, pid)
		}
	}
}

type candidate struct {
	*Process
	role            string
	size            uint64
	growth          uint64
	newToStay       bool
	unreached       bool
	nothingAtBand   bool
	fork            bool
	sinceFirstKill  uint64
	descriptorBytes uint64
	lessParent      uint64
	warmUp          int
}

func (c *candidate) rankSize() uint64 { return c.size - c.lessParent }

func (c *candidate) inNewTier() bool { return c.newToStay && !c.unreached && c.rankSize() > 0 }

func (c *candidate) addedInStay() uint64 {
	if c.inNewTier() {
		return c.rankSize()
	}
	return c.sinceFirstKill
}

func (g *Guard) discountForks(now time.Time, cs []candidate, t *Table, cache *argsCache) {
	for i := range cs {
		g.discountFork(now, &cs[i], t, cache)
	}
}

func (g *Guard) discountFork(now time.Time, c *candidate, t *Table, cache *argsCache) {
	c.lessParent, c.fork = 0, false
	var parent procKey
	if p, listed := t.byPID[c.PPID]; listed && g.sameProgram(c.Process, p, cache) {
		parent = procKey{pid: p.PID, start: p.StartTime}
		if r := g.sizes[parent]; len(r.window) > 0 {
			c.lessParent, c.fork = min(r.window[len(r.window)-1].size, c.size), true
		}
	}
	key := procKey{pid: c.PID, start: c.StartTime}
	r, kept := g.sizes[key]
	if !kept {
		return
	}
	if c.fork {
		if p := programOf(c.Process); !r.forkProgram.is(p) {
			r.forkProgram = p
			g.sizes[key] = r
		}
	} else {
		c.fork = r.forkProgram.exe != "" && r.forkProgram.is(programOf(c.Process))
	}
	if r.readAt(now) {
		i := len(r.atReading) - 1
		r.atReading[i].fork, r.parents[i].key = c.fork, parent
	}
}

type argsCache map[procKey][]byte

func (g *Guard) sameProgram(p, parent *Process, cache *argsCache) bool {
	if p.Exe == "" || p.Exe != parent.Exe || len(p.Args) == 0 || !slices.Equal(p.Args, parent.Args) {
		return false
	}
	if p.argsWhole && parent.argsWhole {
		return true
	}
	own := g.wholeArgs(p, cache)
	return own != nil && bytes.Equal(own, g.wholeArgs(parent, cache))
}

func (g *Guard) wholeArgs(p *Process, cache *argsCache) []byte {
	key := procKey{pid: p.PID, start: p.StartTime}
	if data, read := (*cache)[key]; read {
		return data
	}
	if g.argsRead != nil {
		g.argsRead(p.PID)
	}
	data, err := os.ReadFile(filepath.Join(g.proc, strconv.Itoa(p.PID), "cmdline"))
	if err != nil {
		data = nil
	}
	if *cache == nil {
		*cache = argsCache{}
	}
	(*cache)[key] = data
	return data
}

func (c *candidate) rule() string {
	switch {
	case c.growth > 0:
		return ruleGrew
	case c.inNewTier():
		return ruleNew
	case c.sinceFirstKill > 0:
		return ruleGrewSinceKill
	}
	return ruleLargest
}

type assessment struct {
	table        *Table
	classes      map[int]Class
	endable      []candidate
	endableBytes uint64
	leftOut      []int
	leftOutBytes uint64
}

func (a *assessment) leaveOut(key procKey) {
	for i, c := range a.endable {
		if c.PID == key.pid && c.StartTime == key.start {
			a.endableBytes -= c.size
			a.endable = slices.Delete(a.endable, i, i+1)
			a.leftOut = append(a.leftOut, c.PID)
			a.leftOutBytes += c.size
			return
		}
	}
}

func (g *Guard) assess(now time.Time, again readAgain) (assessment, error) {
	t, err := Scan(g.proc)
	if err != nil {
		return assessment{}, err
	}
	g.applyKillFailures(t)
	classes := g.classify.classes(t)
	a := assessment{table: t, classes: classes}
	clear(g.memfds)
	maps.Copy(g.memfds, again.memfds)
	for key := range g.warmUps {
		p, listed := t.byPID[key.pid]
		_, unread := t.unread[key.pid]
		if listed && p.StartTime != key.start || !listed && !unread {
			delete(g.warmUps, key)
		}
	}
	for _, p := range t.Processes() {
		class := classes[p.PID]
		if class.WarmUp != 0 {
			g.warmUps[procKey{pid: p.PID, start: p.StartTime}] = true
		}
		if !g.mayEnd(t, classes, p.PID) {
			continue
		}
		size, reread := again.sizes[procKey{pid: p.PID, start: p.StartTime}]
		if !reread {
			var err error
			if size, err = g.size(p.PID, g.memfds); err != nil {
				if fault.ProcScanClass(err) != fault.Gone && !endedSince(filepath.Join(g.proc, strconv.Itoa(p.PID)), p.StartTime) {
					t.unread[p.PID] = fmt.Errorf("read the smaps: %w", err)
				}
				continue
			}
		}
		a.endable = append(a.endable, candidate{Process: p, role: class.Role, size: size, warmUp: class.WarmUp})
	}
	shmem, _ := meminfoBytes(g.meminfoData, "Shmem")
	addHeldMemfds(a.endable, g.proc, g.memfdLink, g.memfds, shmem)
	g.keepSizes(now, a.endable, t)
	var cache argsCache
	g.discountForks(now, a.endable, t, &cache)
	rank(a.endable)
	a.endableBytes = sizeSum(a.endable)
	g.logUnread(t)
	return a, nil
}

func (g *Guard) keepSizes(now time.Time, cs []candidate, t *Table) {
	for i := range cs {
		g.keepSize(now, &cs[i])
	}
	for key, r := range g.sizes {
		switch {
		case r.readAt(now):
			g.settleForks(now, key, r)
		case !lists(t, key):
			delete(g.sizes, key)
		case r.readings != 0:
			r.readings = 0
			g.sizes[key] = r
		}
	}
}

func (g *Guard) settleForks(now time.Time, key procKey, r procReads) {
	latest := r.forkProgram
	for i := range r.parents {
		p := &r.parents[i]
		if p.key == (procKey{}) {
			continue
		}
		if !r.atReading[i].fork {
			parent := g.sizes[p.key]
			p.readThere = parent.readAt(now)
		}
		if r.atReading[i].fork || p.readThere {
			latest = r.programs[i]
		}
	}
	if !r.forkProgram.is(latest) {
		r.forkProgram = latest
		g.sizes[key] = r
	}
}

func (g *Guard) keepSize(now time.Time, c *candidate) {
	key := procKey{pid: c.PID, start: c.StartTime}
	r := g.sizes[key]
	again := r.readAt(now)
	if !again {
		r.readBefore = len(r.window) > 0
		if r.readBefore {
			r.before = r.read(len(r.atReading) - 1)
		} else {
			r.atReading, r.programs, r.parents = make([]forkRead, 0, 2), make([]program, 0, 2), make([]readParent, 0, 2)
		}
		r.atReading, r.programs, r.parents, r.beforeKill, r.firstTaken = r.atReading[:0], r.programs[:0], r.parents[:0], 0, false
	}
	if !g.wait.at.Equal(now) {
		r.beforeKill++
	}
	r.atReading, r.programs, r.parents = append(r.atReading, forkRead{size: c.size}), append(r.programs, programOf(c.Process)), append(r.parents, readParent{})
	c.newToStay = r.newToStayAt(now)
	reads := r.window[:copy(r.window, r.window[windowStart(r.window, now):])]
	if again {
		reads = reads[:len(reads)-1]
		r.readings--
	}
	c.growth = growthOver(reads, c.size)
	r.window, r.readings = append(reads, sizeRead{at: now, size: c.size}), r.readings+1
	g.sizes[key] = r
}

func (g *Guard) keepStays(cs []candidate, t *Table) {
	for _, c := range cs {
		key := procKey{pid: c.PID, start: c.StartTime}
		stay, known := g.stays[key]
		if known && c.size >= stay.least+growthNoise {
			stay.grew = true
		}
		if !known || c.size < stay.least {
			stay.least = c.size
		}
		g.stays[key] = stay
	}
	for key := range g.stays {
		if !lists(t, key) {
			delete(g.stays, key)
		}
	}
}

func (g *Guard) keepStayTable(t *Table) {
	if g.stayTable == nil {
		g.stayTable = t
	}
}

func windowStart(reads []sizeRead, now time.Time) int {
	i := 0
	for i < len(reads) && now.Sub(reads[i].at) > growthWindow {
		i++
	}
	return i
}

func growthOver(reads []sizeRead, size uint64) uint64 {
	if len(reads) > 0 && size >= reads[0].size+growthNoise {
		return size - reads[0].size
	}
	return 0
}

func (g *Guard) forgetSizes() {
	clear(g.sizes)
	clear(g.stays)
	g.held, g.heldTable = nil, nil
	g.stayTable = nil
	if g.firstKillKept {
		clear(g.atFirstKill)
		g.firstKillKept = false
	}
}

func (g *Guard) keepKillSizes() {
	first := !g.firstKillKept
	g.firstKillKept = true
	clear(g.atKill)
	for key, r := range g.sizes {
		asOf, afterKill := r.asOfKill(g.wait.at)
		g.atKill[key] = asOf
		switch {
		case first && afterKill:
			g.takeFirstSince(key, r)
		case first:
			g.atFirstKill[key] = asOf
		case r.firstTaken:
			g.takeFirstSince(key, r)
		}
	}
}

func (r *procReads) asOfKill(at time.Time) (asOf forkRead, afterKill bool) {
	newest := len(r.atReading) - 1
	if !r.readAt(at) {
		return r.read(newest), false
	}
	if !r.readBefore && r.beforeKill == 0 {
		return r.read(0), true
	}
	fork := r.read(newest).fork
	found := r.readBefore && !anotherProgram(r.before.fork, fork)
	if found {
		asOf = r.before
	}
	for i := range r.beforeKill {
		if read := r.read(i); !anotherProgram(read.fork, fork) && (!found || read.size < asOf.size) {
			asOf, found = read, true
		}
	}
	return asOf, false
}

func (r *procReads) read(i int) forkRead {
	read := r.atReading[i]
	for j := 0; !read.fork && j < len(r.atReading); j++ {
		read.fork = (r.atReading[j].fork || r.parents[j].readThere) && r.programs[j].is(r.programs[i])
	}
	return read
}

func (r *procReads) firstReadSince() forkRead {
	if read := r.read(0); read.fork {
		return read
	}
	return forkRead{}
}

func (g *Guard) grownSinceKill(cs []candidate, t *Table) bool {
	g.sinceStayKill(cs, t)
	dropEnded(g.atKill, t)
	grew := false
	for i := range cs {
		grew = keepGrowth(g.atKill, &cs[i]) > 0 || grew
	}
	return grew
}

func (g *Guard) sinceStayKill(cs []candidate, t *Table) bool {
	if !g.firstKillKept {
		return false
	}
	dropEnded(g.atFirstKill, t)
	for i := range cs {
		cs[i].sinceFirstKill = g.growthSinceStayKill(&cs[i])
	}
	return true
}

func (g *Guard) growthSinceStayKill(c *candidate) uint64 {
	key := procKey{pid: c.PID, start: c.StartTime}
	r := g.sizes[key]
	if _, known := g.atFirstKill[key]; !known || r.firstTaken {
		g.takeFirstSince(key, r)
	}
	return keepGrowth(g.atFirstKill, c)
}

func (g *Guard) takeFirstSince(key procKey, r procReads) {
	g.atFirstKill[key] = r.firstReadSince()
	if !r.firstTaken {
		r.firstTaken = true
		g.sizes[key] = r
	}
}

func dropEnded(kept map[procKey]forkRead, t *Table) {
	for key := range kept {
		if !lists(t, key) {
			delete(kept, key)
		}
	}
}

func lists(t *Table, key procKey) bool {
	p, listed := t.byPID[key.pid]
	return listed && p.StartTime == key.start
}

func keepGrowth(kept map[procKey]forkRead, c *candidate) uint64 {
	key := procKey{pid: c.PID, start: c.StartTime}
	asOf, known := kept[key]
	if !known {
		kept[key] = forkRead{size: c.size, fork: c.fork}
		return 0
	}
	if anotherProgram(asOf.fork, c.fork) {
		asOf.size = 0
	}
	if c.size >= asOf.size+growthNoise {
		return c.size - asOf.size
	}
	return 0
}

func addHeldMemfds(cs []candidate, proc, link string, counted map[memfdID]bool, shmem uint64) {
	rank(cs)
	for i := range cs {
		cs[i].descriptorBytes = heldMemfdBytes(filepath.Join(proc, strconv.Itoa(cs[i].PID)), link, counted, shmem)
		cs[i].size += cs[i].descriptorBytes
	}
	rank(cs)
}

func rank(cs []candidate) { slices.SortFunc(cs, orderOfEnds) }

func orderOfEnds(x, y candidate) int {
	return cmp.Or(cmp.Compare(y.growth, x.growth), cmp.Compare(y.addedInStay(), x.addedInStay()),
		cmp.Compare(y.rankSize(), x.rankSize()), cmp.Compare(y.StartTime, x.StartTime), cmp.Compare(y.PID, x.PID))
}

func (g *Guard) logUnread(t *Table) {
	for pid := range g.unreadLogged {
		_, listed := t.byPID[pid]
		_, unread := t.unread[pid]
		if !listed && !unread {
			delete(g.unreadLogged, pid)
		}
	}
	for _, pid := range slices.Sorted(maps.Keys(t.unread)) {
		if _, failed := g.killFailures[pid]; !failed && !g.unreadLogged[pid] {
			g.unreadLogged[pid] = true
			g.logf(unreadLine, pid, t.unread[pid])
		}
	}
}

func (g *Guard) stopRise(now time.Time, reason string, reading, limit uint64, a *assessment) {
	defer g.releaseSmaps()
	g.phase = stopped
	g.forgetSizes()
	if g.issuePod {
		g.stop.keep(reading, a)
	}
	if !g.stoppedAt.IsZero() && now.Sub(g.stoppedAt) < stoppedEvery {
		g.stoppedLeftOut++
		return
	}
	var protected, unread uint64
	counted := make(map[int]bool, len(a.endable)+len(a.leftOut))
	for _, c := range a.endable {
		counted[c.PID] = true
	}
	for _, pid := range a.leftOut {
		counted[pid] = true
	}
	for pid := range a.table.byPID {
		if _, isUnread := a.table.unread[pid]; counted[pid] || isUnread {
			continue
		}
		if size, err := g.size(pid, nil); err == nil {
			protected += size
		}
	}
	var named []byte
	for _, pid := range slices.Sorted(maps.Keys(a.table.unread)) {
		if len(named) > 0 {
			named = append(named, ',')
		}
		named = strconv.AppendInt(named, int64(pid), 10)
		if p, listed := a.table.byPID[pid]; !listed || p.state == 'Z' {
			continue
		}
		if size, err := g.size(pid, nil); err == nil {
			unread += size
			named = strconv.AppendUint(append(named, ':'), size, 10)
		}
	}
	unreadProcesses := "none"
	if len(named) > 0 {
		unreadProcesses = string(named)
	}
	endable := a.endableBytes + a.leftOutBytes
	unheld := int64(reading) - int64(endable+protected+unread)
	g.logf(stoppedLine, reason, reading, endable, protected, unread, unheld, limit, g.stoppedLeftOut, unreadProcesses)
	g.stoppedAt, g.stoppedLeftOut = now, 0
	g.wantScan(triggerStopped)
}

type keptGiveUp struct {
	table *Table
	low   uint64
	sizes map[procKey]uint64
}

func (k *keptGiveUp) keep(reading uint64, a *assessment) {
	k.table, k.low = a.table, reading
	if k.sizes == nil {
		k.sizes = make(map[procKey]uint64, len(a.endable))
	}
	clear(k.sizes)
	for _, c := range a.endable {
		k.sizes[procKey{pid: c.PID, start: c.StartTime}] = c.size
	}
}

func (k *keptGiveUp) end() {
	clear(k.sizes)
	k.table, k.low = nil, 0
}

func (k *keptGiveUp) kept() bool { return k.table != nil }

func (k *keptGiveUp) base(c *candidate) (base uint64, based bool) {
	if k.table == nil {
		return 0, false
	}
	if size, read := k.sizes[procKey{pid: c.PID, start: c.StartTime}]; read {
		return size, true
	}
	if p, listed := k.table.byPID[c.PID]; listed {
		return 0, p.StartTime != c.StartTime
	}
	_, unread := k.table.unread[c.PID]
	return 0, !unread
}

func (g *Guard) endWait() {
	if g.phase != waiting {
		return
	}
	for _, k := range g.wait.kills {
		_ = k.handle.Close()
	}
	g.wait = afterKill{kills: g.wait.kills[:0]}
	clear(g.atKill)
	g.lastRead, g.lastTable = nil, nil
	g.phase = armed
}

func (g *Guard) rollWindow(now time.Time) bool {
	if !g.takeScan() {
		return false
	}
	if !now.Before(g.window.end) {
		g.closeWindow()
		start, end := nextWindow(g.window.end, now)
		g.window = window{start: start, end: end}
	}
	return true
}

func (g *Guard) hour(now time.Time, reading, limit uint64) {
	w := &g.window
	first := !w.readings
	if first || reading > w.readingHigh {
		w.readingHigh, w.readingHighAt, w.highLimit = reading, now, limit
	}
	if first || reading < w.readingLow {
		w.readingLow = reading
	}
	w.readings = true
	if (first && g.counterAt.Before(now)) || now.Sub(g.counterAt) >= counterEvery {
		g.readCounter(now)
	}
	if reading == w.readingHigh && (!w.scanned || reading >= w.scannedHigh+limit/100) {
		if g.startScan(triggerHour, now, reading, limit) {
			w.scanned, w.scannedHigh = true, reading
		} else {
			g.scanLeftOut++
		}
	}
}

func nextWindow(end, now time.Time) (time.Time, time.Time) {
	start := end.Add(now.Sub(end).Truncate(time.Hour))
	return start, start.Add(time.Hour)
}

func (g *Guard) closeWindow() {
	w := g.window
	if !w.readings {
		return
	}
	g.logf(hourLine, stamp(w.start), stamp(w.end), w.readingHigh, stamp(w.readingHighAt), w.readingLow,
		w.counterHigh, w.counterLow, w.largest.key.pid, roleName(w.largest.class.Role), w.largest.size, w.largest.executable)
	if !w.scanTaken {
		g.writeProcesses(&processScan{trigger: triggerHour, window: w.start, at: w.readingHighAt, reading: w.readingHigh, limit: w.highLimit})
	}
}

func (g *Guard) readCounter(now time.Time) uint64 {
	if g.counterRead != nil {
		g.counterRead()
	}
	g.counterAt = now
	data, err := g.counterFile.read()
	if err != nil {
		return 0
	}
	n, ok := parseCount(data)
	if !ok {
		return 0
	}
	w := &g.window
	if !w.counters || n > w.counterHigh {
		w.counterHigh = n
	}
	if !w.counters || n < w.counterLow {
		w.counterLow = n
	}
	w.counters = true
	return n
}

func (g *Guard) startScans(now time.Time, s Settings, reading, limit uint64) {
	if g.pendingScan != "" && g.startScan(g.pendingScan, now, reading, limit) {
		g.pendingScan = ""
	}
	if reading < bandStart(limit, s.ActPercent) {
		g.bandScanAt, g.bandStayAt = time.Time{}, time.Time{}
		clear(g.agentBases)
		g.agentBased = false
		return
	}
	if g.bandStayAt.IsZero() {
		g.bandStayAt = now
	}
	if !g.bandScanAt.IsZero() && now.Sub(g.bandScanAt) < bandScanEvery {
		return
	}
	if g.startScan(triggerBand, now, reading, limit) {
		g.bandScanAt = now
	} else {
		g.scanLeftOut++
	}
}

func (g *Guard) wantScan(trigger string) { g.pendingScan = trigger }

func (g *Guard) startScan(trigger string, now time.Time, reading, limit uint64) bool {
	g.scanMu.Lock()
	defer g.scanMu.Unlock()
	if g.scanBusy {
		return false
	}
	shmem, _ := meminfoBytes(g.meminfoData, "Shmem")
	g.scanBusy = true
	g.scans.Add(1)
	go g.scanLargest(processScan{trigger: trigger, window: g.window.start, at: now, reading: reading, limit: limit}, shmem)
	return true
}

func (g *Guard) takeScan() bool {
	g.scanMu.Lock()
	done := g.scanDone
	g.scanMu.Unlock()
	if done == nil {
		return true
	}
	if done.panicked != "" {
		if !g.isDead() {
			g.diePanicked(done.panicked)
		}
		return false
	}
	g.writeProcesses(done)
	g.logf(scanLine, done.trigger, stamp(done.at), done.elapsed.Round(time.Millisecond))
	g.keepAgentBases(done)
	if w := &g.window; done.trigger == triggerHour && done.window.Equal(w.start) {
		w.largest, w.scanTaken = scannedProcess{}, true
		if len(done.processes) > 0 {
			w.largest = done.processes[0]
		}
	}
	g.scanMu.Lock()
	g.scanDone, g.scanBusy = nil, false
	g.scanMu.Unlock()
	return true
}

func (g *Guard) keepAgentBases(sc *processScan) {
	if !g.issuePod || g.agentBased || g.bandStayAt.IsZero() || sc.at.Before(g.bandStayAt) {
		return
	}
	g.agentBased = true
	for _, p := range sc.processes {
		if p.class.Agent {
			g.agentBases[p.key] = p.size
		}
	}
}

func (g *Guard) writeProcesses(sc *processScan) {
	head := fmt.Sprintf(processesLine, sc.trigger, stamp(sc.window), stamp(sc.at), sc.reading, sc.limit)
	g.logf("%s", processesLineOf(head, sc.processes, sc.unread, g.scanLeftOut))
	g.scanLeftOut = 0
}

func (g *Guard) scanLargest(found processScan, shmem uint64) {
	defer g.scans.Done()
	began := g.clock.Now()
	defer func() {
		if p := recover(); p != nil {
			found = processScan{panicked: panicReason("panic in the scan for the largest process", p)}
		} else {
			found.elapsed = g.clock.Now().Sub(began)
		}
		g.scanSmaps = keepSmaps(g.scanSmaps)
		g.scanMu.Lock()
		g.scanDone = &found
		g.scanMu.Unlock()
	}()
	t, err := Scan(g.proc)
	if err != nil {
		return
	}
	classes := g.classify.classes(t)
	read, unread := g.sizeEvery(t, &g.scanSmaps, g.scanMemfds, shmem, g.scanSmapsRead)
	found.unread = unread
	found.processes = make([]scannedProcess, len(read))
	for i, c := range read {
		found.processes[i] = scannedProcess{key: procKey{pid: c.PID, start: c.StartTime}, class: classes[c.PID], size: c.size, executable: processName(c.Process),
			cpuTicks: c.cpuTicks, cpuRead: c.cpuRead}
	}
	rankScanned(found.processes)
}

func (g *Guard) sizeEvery(t *Table, smaps *[]byte, counted map[memfdID]bool, shmem uint64, readHook func(pid int)) (read []candidate, unread int) {
	clear(counted)
	read = make([]candidate, 0, len(t.byPID))
	for _, p := range t.Processes() {
		if readHook != nil {
			readHook(p.PID)
		}
		data, err := readAll(g.smapsPath(p.PID), *smaps)
		*smaps = data
		if err != nil {
			if fault.ProcScanClass(err) != fault.Gone && !endedSince(filepath.Join(g.proc, strconv.Itoa(p.PID)), p.StartTime) {
				unread++
			}
			continue
		}
		read = append(read, candidate{Process: p, size: smapsSize(data, counted)})
	}
	unread += t.unlistedUnread()
	addHeldMemfds(read, g.proc, g.memfdLink, counted, shmem)
	return read, unread
}

func (g *Guard) size(pid int, mapped map[memfdID]bool) (uint64, error) {
	if g.smapsRead != nil {
		g.smapsRead(pid)
	}
	data, err := readAll(g.smapsPath(pid), g.smaps)
	g.smaps = data
	if err != nil {
		return 0, err
	}
	return smapsSize(data, mapped), nil
}

func (g *Guard) releaseSmaps() { g.smaps = keepSmaps(g.smaps) }

func keepSmaps(buf []byte) []byte {
	if cap(buf) > maxHeldFile {
		return nil
	}
	return buf
}

func (g *Guard) smapsPath(pid int) string {
	return filepath.Join(g.proc, strconv.Itoa(pid), "smaps")
}

func (g *Guard) die(reason string) {
	g.logf(offLine, reason)
	g.mu.Lock()
	g.dead = true
	g.mu.Unlock()
	g.endWait()
}

func (g *Guard) diePanicked(reason string) {
	defer func() {
		if recover() != nil {
			g.mu.Lock()
			g.dead = true
			g.mu.Unlock()
			g.wait, g.phase = afterKill{}, armed
		}
	}()
	g.die(reason)
}

func panicReason(what string, p any) string {
	return fmt.Sprintf("%s: %v at %s", what, p, panicSite())
}

func panicSite() string {
	var pcs [32]uintptr
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs[:])])
	pastPanic := false
	for {
		f, more := frames.Next()
		if pastPanic && !strings.HasPrefix(f.Function, "runtime.") {
			return fmt.Sprintf("%s (%s:%d)", f.Function, filepath.Base(f.File), f.Line)
		}
		pastPanic = pastPanic || f.Function == "runtime.gopanic"
		if !more {
			return "an unknown place"
		}
	}
}

func (g *Guard) isDead() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.dead
}

func (g *Guard) current() (Settings, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.settings, g.on
}

func (g *Guard) interval() time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.settings.Interval
}

func (g *Guard) release() {
	g.endWait()
	g.meminfoFile.close()
	g.limitFile.close()
	g.counterFile.close()
}

func share(limit uint64, percent int) uint64 {
	p := uint64(percent)
	return limit/100*p + limit%100*p/100
}

type wallClock struct{ timer *time.Timer }

func (*wallClock) Now() time.Time { return time.Now() }

func (c *wallClock) After(d time.Duration) <-chan time.Time {
	if c.timer == nil {
		c.timer = time.NewTimer(d)
	} else {
		c.timer.Reset(d)
	}
	return c.timer.C
}
