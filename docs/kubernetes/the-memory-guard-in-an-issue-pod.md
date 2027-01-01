# The memory guard in an issue pod

An issue pod's roles share one memory limit, and under gVisor the host kernel sees the pod's sandbox and not the processes in it:
a container that passes its limit is stopped whole, `OOMKilled`, and every role's turn ends with it ([Liveness rules](liveness-rules.md#liveness-rules)).
The memory guard in the pod's launcher, where the deployment runs it (it is on by default), acts before that point.
When the pod's anonymous memory reaches the guard's mark, it sends a signal to processes it may end: `SIGTERM` to a client backend of the pod's test PostgreSQL, `SIGKILL` to other selected processes.
At a ranked decision, the largest CodeGraph warm-up set holding the floor goes first.
A set is one warm-up and its descendants.
The ordinary order still ranks the other processes: growth over the window, then memory added during the stay, then size.
At or above the urgent share, the guard also ends eligible processes by the urgent rule ("What it ends", below).
The daemon tells a role why its process ended.
It sends no role note for a warm-up process or a test database backend.
The rest of the pod goes on: the guard never ends a role's shim or its `role-init`, and ends a role's agent only where it would otherwise give a rise up and that agent grew by the floor or more ("What it ends where it would give a rise up", below), so no role's turn ends for the kill of a command, and the command that was ended fails in the turn that ran it.
After each scan of all the pod's processes the guard writes a `processes` line that names each large process with its role, its size and its executable ("The lines", below).
Beside the guard, the launcher runs a census of the pod's processes that counts each role's processes and its largest command tree 2 seconds after each census ends and logs each new high of the hour; the census ends nothing ("The process census", below).
The guard is `packages/daemon/internal/memoryguard`, and the launcher runs it with the issue pod's rules (`serveMemoryGuard` and `podClassifier`, `packages/daemon/internal/launcher/memoryguard.go`).

Measured on 2026-11-14 in gVisor test pods with memory limits of 4, 8 and 19 GiB, in the tester's `wc-gvisor` result at `bebc420b` (dispatch://INFRA-3557, from the Jobs of dispatch://INFRA-3557/artifact/wc-gvisor-jobs-md):
with the guard off, the kernel stopped the sandbox when `AnonPages` was 95.5% to 99.4% of the limit;
with the guard on at the defaults of that release, an act share of 85, each growing process — 64 MiB every 0.25 s, 256 MiB every 0.25 s, shared anonymous memory, a memfd written and never mapped, and a grower beside an unwritten 16 GiB memfd or with about 1 MiB of arguments — was ended when the reading was 85.0% to 90.0% of the limit, 8.8 to 14.7 ms after the guard's first reading at the mark, and the pod went on.
The earlier runs of those Jobs, recorded in the same issue's `wc-gvisor` results, put the kernel's lowest kill point at 95.4% (the tester's run at `bde5a751`) and took up to 36.9 ms to decide (the implementer's 8 GiB run of shared anonymous memory at `d6f81bbf`).

**Where it runs.**
Only a launcher that is its container's first process, PID 1, runs the guard: the `legion launcher` of an issue pod's `roles` container ([Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod)).
Only that process sees every process of the container, and every process that no `role-init` holds is its own; the rules below rest on both.
A launcher started any other way writes one `off` line and runs no guard.
The launcher of the controller's pod runs a guard with rules of its own ([The memory guard in the controller's pod](the-memory-guard-in-the-controllers-pod.md#the-memory-guard-in-the-controllers-pod)).
That guard knows the controller's processes as this one knows a role's, over the controller's `role-init`, but it is the controller pod's guard: the launcher tells its pod by its one role, `controller`, so that guard starts at the controller pod's act share of 85, takes the settings the daemon hands the controller's pod, ends no agent and takes no step after a give-up (`serveMemoryGuard`).
A microVM issue pod's launcher runs no guard: the pod's own kernel stops one process rather than the whole pod, and the launcher runs the guest watch in the guard's place ([Memory in a microVM pod](memory-in-a-microvm-pod.md#memory-in-a-microvm-pod)).

**What it reads.**
At each reading the guard reads two files: `AnonPages` of `/proc/meminfo`, the pod's anonymous memory, which is its reading, and the cgroup's `memory.limit_in_bytes`, the container's limit.
It takes a reading each interval, `interval_milliseconds` (100 ms by default), and less often far below the mark ("The wait between two readings", below).
Each of the two reads took 0.025 to 0.044 ms at the median in the read-cost Job of dispatch://INFRA-3557/artifact/wc-gvisor-jobs-md (`infra-3557-19g-readcost-fbf6z`, 2026-11-14).
A read of `AnonPages` can take longer than the interval where processes allocate memory:
in INFRA's controller pod, a gVisor pod of 8 GiB, on 2026-12-27 with `AnonPages` of 2.3 to 2.4 GB, 60 reads of `/proc/meminfo` took 117 to 169 ms at the median and 497 ms at the most, while a read of the limit took 0.10 ms.
The guard never acts on the cgroup's counter, `memory.usage_in_bytes`, because the counter also counts the pages of the files a process maps, which the kernel can take back:
in the tester's `wc-gvisor` result at `bebc420b` a file mapped and read raised the counter to 97.2% to 105.4% of the limit, and an LMDB map larger than the limit raised it to 107.4% to 134.9%, while `AnonPages` stayed under 11% and the guard ended neither process.
One read of the counter took about 18 ms at the median in a running INFRA issue pod of six roles, measured on 2026-11-14, and 0.04 ms in that read-cost Job, so the guard reads it every 5 seconds for its hourly line and once at each kill, never between a reading and the kill it sends at that reading, and never each interval.
In the band below the mark, at or above the mark and after a kill it also lists the container's processes and reads the sizes of those it may end, by which it chooses what to end ("What it ends", below);
at the first reading at or above the mark, where the band read sizes, it reads before its kill at most the `smaps` of the processes the band found, with the `exe` link and arguments of those the band read running their parent's program, and, where those show no growth or the reading is late ("What it ends", below) or at or above the urgent share, one listing of the processes and, within half an interval, the files of the newest of those started since the band's last reading, and it reads every size only after its kill.
At or above the urgent share, where the processes it may end at that reading hold one that is not new to the stay, it reads on after its kills, up to one interval from the reading at the mark, the files and `smaps` of the processes new to the stay that those reads did not reach ("What it ends", below).
At or above the urgent share after a kill, once the processes it killed have exited or the wait has passed, it reads the `smaps` of the processes it read at the reading before first, and lists the processes and reads the rest only after the kills those reads send ("After a kill: the rise rule", below).
At a reading where an issue pod's guard would give a rise up, it reads the `smaps` of every process the pod shows, on its loop, to size the agents ("What it ends where it would give a rise up", below).
Each scan of every process for a `processes` line runs on a goroutine of its own, which no reading and no kill waits for ("The lines", below).
Where `AnonPages` or the limit cannot be read, where the limit reads as no limit (2^62 bytes or more), where the system has no `pidfd_open`, through which the guard ends a process, or where the guard cannot list the processes of `/proc`, the guard writes one `off` line and does nothing more while the launcher runs.

**The wait between two readings.**
After each reading the guard waits one interval, `interval_milliseconds`, before the next (`nextWait`, `memoryguard.go`).
It waits longer only while all of these hold: it is on, it waits on no kill, it has not given the rise up, and its last reading is below the band's start, 65% of the limit at an issue pod's default ("What it ends", below).
The wait is then the time in which a rise of 11 GiB a second goes from that reading to the band's start, less one interval, but never less than the interval and never more than 1 second.
An interval above 1 second is the wait at every reading.

In a pod of 16 GiB at the defaults the band starts at 10.4 GiB, and the guard waits 755 ms after a reading of 1 GiB, 664 ms after 2 GiB, 300 ms after 6 GiB, and its interval from 8.2 GiB up.
In the guard's test a quiet minute at 1 GiB of 16 GiB has 81 readings, where a wait of one interval gives 601.
In a pod of 4 GiB the band starts at 2.6 GiB, and the guard waits at most 136 ms, and its interval from 0.4 GiB up, so a small pod saves little.
It waits the whole second only after a reading 12.1 GiB or more below the band's start, so never in a pod of 16 GiB at the defaults.

It waits longer there because the read of `/proc/meminfo` is nearly all that a reading below the band costs:
one read took 12 ms in a gVisor pod that was nearly empty and about 52 ms in one with 4 GB in use, so at one read each 100 ms the launcher is in that read for a tenth to a third of the time.
At one read a second, a read of 52 ms is 5% of the time, and a longer wait could save no more than that.
The most it waits is 1 second also because the guard takes new settings at its next reading.

The rise it reckons with is 11 GiB a second because the guard must come to the band as if it had read each interval:
the first reading in the band comes at most one interval after the memory passes the band's start, and the readings in the band then come each interval and find what grew.
The 1.5 GiB a second of the tester's six growers ("What it ends", below) is the pace those growers set themselves, 64 MiB each and then a sleep of a quarter of a second, and not the most a pod can do.
The table is the record of 23 runs in one gVisor pod of 16 GiB, whose processes see 2 CPUs, on 2026-12-30.
In each run every process mapped new anonymous memory and wrote all of it with one `memset`.
The rate of one process is its bytes over the time of its write, and the rate of several is the bytes of all over the time from the first one's start to the last one's exit.

| Processes at once | Each wrote | GiB a second, run by run |
|---|---|---|
| 1 | 1 GiB | 6.40, 6.77, 6.48, 6.79, 6.54, 6.35 |
| 1 | 2 GiB | 6.41, 6.23, 6.45, 6.31, 6.64 |
| 2 | 1 GiB | 9.66, 9.61, 9.39, 9.73, 9.99, 10.66 |
| 4 | 512 MiB | 9.53, 10.00, 9.60, 7.60, 9.54, 10.86 |

So 11 GiB a second is above each of these runs, the fastest of which rose by 10.86 GiB a second.
They do not say how fast a pod with more CPUs can rise.
The interval it takes off is for the time the reading itself takes and for a wait that ends late:
where the wait is longer than the interval, it ends 1.3 seconds or more before a rise of 1.5 GiB a second comes to the band, and 0.1 seconds or more before a rise of 10.9 GiB a second does.
A read of `/proc/meminfo` that takes longer than that ("What it reads", above) can end after the rise has passed the band's start, as it can at a wait of one interval.
At the lowest `interval_milliseconds`, 50, the interval it takes off just does not cover a read of 52 ms.
A rise faster than 11 GiB a second, which no run above reached, can pass the band's start before the wait ends.
From 14 GiB a second in a pod of 16 GiB, and from 13.4 GiB a second at the least in a larger one, the first reading in the band can then come later than at a wait of one interval:
in a pod of 16 GiB with reads of 52 ms, a rise of 15 GiB a second can be read there first at 13.5 GiB rather than at 12.7 GiB at the latest, so past the mark of 12 GiB.
From 16.1 GiB a second in that pod the latest kill comes later too: at 17 GiB a second, at a reading of 15.3 GiB rather than 14.6 GiB.

Nothing changes in the band and above it.
A longer wait comes only after a reading below the band, where the guard keeps no size, so it puts no gap in the 300 ms window and makes no first reading at the mark late ("What it ends", below).

Below the band each of these waits for the next reading, so it can come up to 1 second after it is due, or one interval where that is longer:
new settings, the `hour` line after the hour's end, the line of a scan that ended, the start of a `kill` or `stopped` scan that waited for a running one, and the read of the counter once 5 seconds have passed since its last ("The lines", below).
The highest and the lowest reading of an `hour` line are of the readings the guard took, so a rise and fall that fits between two of them is not in the line.
Such a peak stayed below the band unless the memory rose by more than 11 GiB a second.

**What it ends.**
The mark is `act_percent` of the limit, 75 by default in an issue pod and 85 in the controller's pod ("The settings", below), and the band is the 10% of the limit below the mark, from 65% to 75% of the limit at an issue pod's default.
In an issue pod the guard also ends, where it would otherwise give a rise up, a role's grown agent, and after a give-up it acts again at each further rise of 1% of the limit ("What it ends where it would give a rise up", below).
At each reading in the band or above it, before a kill and after one, the guard lists every process of the container, finds the ones it may end (below) and reads their sizes.
On its loop it reads no size below the band, none while it is off, and none after it has given a rise up until the reading goes below the mark, but for an issue pod's reading 1% of the limit or more above the lowest since the give-up: a pod below its band pays for its readings and its scans of the hour alone.
The scans of every process for the `processes` lines run on their own goroutine whether the guard is on or off and after a give-up ("The lines", below).
The list leaves out a zombie or a dead process, state `Z` or `X` in its `stat`, whose `status` counts one thread or none:
it holds no memory, and under gVisor its `exe` link answers `EACCES`, which would otherwise count it unread.
A process in either state whose other threads still run is one whose main thread alone has exited: the guard keeps it in the list as a live process, and counts it unread, since its `exe` does not read ("What it does not do", below).
It measures each process it may end from its `/proc/<pid>/smaps`: the sum of its `Anonymous:` lines, plus the resident size (`Rss:`) of each of its shared maps of memory-backed files, which are `/dev/zero (deleted)` (shared anonymous memory), `/memfd:…`, `/dev/shm/…` and `/SYSV…` (`smapsSize`, `proc.go`).
Shared anonymous memory and a memfd raise `AnonPages` while their pages read 0 in `Anonymous:`, so without the second term a process that grows that way would not be seen.
It also adds each memfd the process holds open by a file descriptor and has not mapped shared, at its size as `stat` reads it through that descriptor or the pod's `Shmem` reading at the decision, whichever is less (`heldMemfdBytes`, `proc.go`):
ending the process frees that memfd's pages too, and no line of its smaps shows them.
`Shmem`, the pages of the pod's memory filesystems and memfds, bounds those pages where the size does not: an unwritten memfd made large with `ftruncate` has its size and no pages, and under gVisor neither its size nor its block count shows its pages, so in an 8 GiB gVisor pod on 2026-11-14 the holder of an unwritten 16 GiB memfd, counted at that size, was ended first and freed nothing, and the kernel stopped the sandbox.
A memfd counts once: one that a process the guard measures maps shared counts through that map's `Rss:` alone, and one that several of them hold by a descriptor counts for the largest of them by its smaps.
A map of a file on disk adds nothing, which is why a process that maps a database is not ended for its map.
A region that several processes map counts in each of them, since gVisor gives no `Pss` that would divide it.
The guard keeps the sizes it reads of each process for 300 ms, by the process's pid and start time, so a process that takes the pid of one that ended has no earlier read.
Each CodeGraph warm-up and its descendants form a separate set.
A ranked decision chooses by the order below, rather than a separate urgent or give-up selector.
At a ranked decision at or above the mark, the guard ends the largest set holding at least the floor first.
It sums the whole sizes described above, including shared memory-backed maps and descriptor-held memfds, without the fork discount.
Equal totals choose the set whose warm-up leader has the lower PID.

The leader precedes the other observed members, which keep their ordinary relative order.
Each member receives an individual pidfd signal in one decision batch, before another memory reading or an unrelated kill.
The batch bypasses no safety check: protected, unread, reused or already-ended processes are never signalled.
A failed signal does not prevent signals to the other members.

Only the selected set gets this priority.
At each later ranked decision, the guard chooses again from surviving candidates, excluding earlier kills that have not exited.
At or above the urgent share, the urgent sweep can end eligible members of another set beside the selected batch.
A warm-up set adds no reason to act during the wait after a kill.
The give-up can still end a grown agent while another warm-up set stands.

When no warm-up set holds the floor, the ordinary order decides.
In that order, the most grown process comes first.
A process's growth over the window is its size at this reading less its size at its oldest read in the last 300 ms, and a growth under 1 MiB is none.
The first reading at or above the mark is late where it comes more than 300 ms after the band's last reading, the one just before it in the same stay, as it can under gVisor ("What it reads", above).
At a late reading the window begins at the band's last reading:
a process has grown by its size less its size there, and one that started since, or that the band read there as a fork and that has run a program of its own since, by all it holds, a fork less its parent's size (below).
That growth counts as growth over the window everywhere below, so at the urgent share several long builds that each grew by 1 MiB since the band's last reading all end.
Below the urgent share, where the guard decides before it has read every size, it counts only where it accounts for the rise:
the largest such growth is the floor or more, or at least the part of the rise since the band's last reading that the growth of no process it read accounts for.
Otherwise a process it did not read can have grown more, or one it may not end has, and the order counts only the growth of the band's own last 300 ms, as if the reading were not late.
A process that shrank or ended since the band's last reading makes the rise smaller, so a growth can then count where a process the guard did not read grew more.
At any other reading, a process with no earlier read in the window, a fresh fork among them, has not grown.
Of the processes that did not grow over the window, the ones that added memory during this stay in the band come next, ranked together by what each added, the most first.
A process new to the stay that holds memory of its own counts its size, a fork its size less its parent's (below); every other process counts its growth since the stay's first kill (below).
A stay in the band is the guard's readings in a row in the band, at the mark and after a kill, since it last read no size (below the band, while it was off or after it gave a rise up), and a process is new to it where the two readings before the one the guard decides at did not both read it: the guard has read it at most once since the band's second-to-last reading.
Such a process has no earlier read to grow from, or one alone, and can be a runaway that began between two readings or just before the band's last one.
Where the stay holds fewer than two readings before the one decided at, every process is new to it, which leaves the order by size; at the first reading at or above the mark, a process counts as new only where a read at that reading reached it (below).
A process new to the stay that ranks at nothing, a fork whose parent's size covers its own (below), does not count as new: it has told the guard nothing of its own, and the order ranks it by its growth since the stay's first kill or, with none, by its size.
A process the stay read before counts its growth since the first kill of this stay in the band where that growth is 1 MiB or more; before the stay's first kill no process has grown since one.
A process's growth since that kill is its size at this reading less its size at the reading the first kill was sent at.
For a process the guard first read only after that kill, it is its size less 0 where that first read is not a fork's read (below), and less that first read where it is one, so a fork has not grown at that first read.
A process the guard read before that kill has its size as of it by the same test, each read with its own flag ("After a kill: the rise rule", below).
By INFRA-3368's architect's decision of 2026-11-20T08:13Z on INFRA-3531 R1 of spec version 43, such a process holds memory of its own, and growth since that kill is in the order so that a grower comes before a process that never grew:
at `28732f65`, in `8g-latepool-r2`, the guard first read five of six growers after the stay's first kill, took those first reads as their sizes as of that kill, saw none grown since, and its third kill ended the probe's 4.8 GB parent by `rule=largest` while four of them lived.
Whether the guard goes on after a kill (below) still takes such a first read as the process's size as of the kill.
It is measured from the stay's first kill, not the previous one, because growers that step every 250 ms in step with each other show no step in the 100 ms after the previous kill:
at `d22d8da3`, in `4g-latepool-kxv5k` and `4g-latepool-zxhnw`, the two kills after a fall went by `rule=largest` to the probe's parent and a sleeping fork while the growers rose from 90.6% to 95.9% of the limit, 7.3 MiB and 40.9 MiB below that wave's kill point (dispatch://INFRA-3531/artifact/t17k-2026-11-18-tar-gz).
A reading below the mark that is still in the band ends a rise and not the stay, so a rise that follows such a dip measures from the stay's first kill, which a rise before it sent; the stay ends, and with it those sizes, only below the band, while the guard is off or where it gives a rise up.
It counts across such a dip because at `15bdbd3c`, which let those sizes go at any reading below the mark, in `8g-latepool-r2`, `8g-latepool-r3` and `8g-latefork2-r1` one grower was left, the reading sat about 2 MB below the mark and came back, and the first kill of that second rise, seeing no growth since the dip, ended the probe's 4.8 GB parent by `rule=largest sizes=reread new_read=0:0` (dispatch://INFRA-3531/artifact/tester-evidence-15bdbd3c-2026-11-18-tar-gz).
At `43213c99`, which keeps them across such a dip, `8g-latepool-spqk2`'s reading dipped 1.9 MiB below the mark and stayed in the band, and the first kill of its second rise ended the grower by `rule=grew sizes=reread`, as three more second rises of that wave ended growers (dispatch://INFRA-3531/artifact/t17p-2026-11-18-tar-gz).
A reading that cannot read a process the pod still runs, its `smaps` or its `exe` unreadable at that reading, takes none of these from it: the process keeps its sizes as of the kills, its reads in the stay and its reads in the window, and its growth is measured from them when the guard reads it again, though it counts as new to the stay until two readings in a row have read it.
Only a process that has ended, or whose pid now names another process, loses them, since otherwise a grower whose one read failed would count as not grown, behind a larger process that never grew.
The two measures rank together by the owner's proxy's decision of 2026-12-19 11:39Z on dispatch://INFRA-9312, which changes INFRA-3531's R1.
Until then every process new to the stay with memory of its own ranked before every process that grew since the stay's first kill, whatever their sizes.
In LINUX-3929's issue pod on 2026-12-19, that order let the guard end 24 small new commands of the implementer, 1.1 to 35 MB each, by `rule=new` over 21 seconds, while the implementer's `python3.14`, which grew in steps the window did not see, reached 10.65 GB; the guard ended it by `rule=grew-since-kill` 1.6 seconds before the kernel's kill ended the container (dispatch://INFRA-9312).
Ranked by what each added, a runaway new to the stay still goes before a process that grew a little since the first kill, which is why new processes are in the order, and a grower goes before the new commands once it has added more than the largest of them holds (`TestMemoryGuardEndsAGrowerAtTheSecondKillWhileARoleStartsSmallNewCommands`).
The processes that added nothing by either measure come last, largest first, so where none grew and none added memory during the stay the guard ends the largest.
Where the order ranks a process by its size, as new to the stay or among the last, a process that runs its parent's executable with its parent's arguments, read whole, where the guard has read that parent in this stay, is a fork that has not run a program of its own:
it ranks by its size less its parent's size at the guard's latest read of the parent, and by nothing where its parent's size is the larger.
Under gVisor such a fork reports the pages it shares with its parent as its own, so a sleeping fork ranks near nothing, and a fork that grows ranks by what it holds over its parent.
A fork that ranks at nothing does not count as new to the stay, however new it is (above).
A fork whose parent the guard has not read in this stay (a protected parent, or one no reading of this stay could read), and one that runs another executable or the same one with other arguments, rank at their whole size.
The guard compares the arguments whole: where the first 4 KiB it reads of the two lists are equal and either was cut there, a list of exactly 4 KiB included, it reads both `/proc/<pid>/cmdline` files whole at that decision, once for each parent however many forks it has, and a file it cannot read is no match.
At the first reading at or above the mark, with each `smaps` it reads again of a process the band found running its parent's program, its parent among the band's processes, the guard reads that process's `exe` link and arguments again before the discount applies, within the same half interval and one interval as those reads (below).
A process that has run another program since the band read it ranks at its whole size, and one whose `exe` link cannot be read is left out of that decision, as one whose `smaps` cannot be read is; the listing after the kill reads it.
A process the band found keeps the program the band read unless the reading at the mark reads its `smaps` again.
Where one grew by the band's sizes below the urgent share, the guard reads nothing before the kill, but at a late reading.
Growth orders the ordinary candidates there, and the fork discount orders only processes of equal growth.
It reads the program again because the band can read a process between its fork and its exec, while it still runs its parent's program and reports its parent's pages:
at `18c3c5bb`, `4g-latepool-djcvt` ended a grower the band had read so with its whole size taken off (`rule=grew sizes=reread less_parent=31051776`), and `4g-latepool-rjm8m`'s first kill ended the probe's 2.4 GB parent by `rule=largest sizes=reread` 115.1 ms after the reading at the mark, while the growers the band had read so ranked at nothing (dispatch://INFRA-3531/artifact/t17n-2026-11-18-tar-gz).
The parent itself ranks at its whole size, so where nothing grew and no process new to the stay holds memory of its own, a pool's parent can be ended before its forks by `largest`, and its end frees nothing while the forks hold the pages, as a fork's end did before.
Growth over the window and since a kill, the floor and the `ended` line's `size` count each process's own size whole: the discount only orders.
It is there because at `23fdd92f` INFRA-3531's implementer measured the new tier end first one of three sleeping forks of a 2.4 GB parent, started between the band's last two readings or after the last, in 2 of 7 `latepool` runs at 4 GiB (`4g-latepool-v5s8l` and `4g-latepool-6gd5t`, each `rule=new sizes=search`; dispatch://INFRA-3531/artifact/t17i-2026-11-18-tar-gz).
Processes new to the stay are in the order because at `e3a1923c` INFRA-3531's tester's `latepool` probe at 4 GiB, six processes that started growing together while a parent and three sleeping forks of a shared block held the pod at 84%, had its first kill end a process that shares the block, a sleeping fork or the parent, in 7 of 7 runs, since the growers had no earlier read:
the closest run's highest reading was 2.4 MiB below the kernel's measured kill point (dispatch://INFRA-3531/comment/3a8abb30-1441-40c0-b80e-6122fe1dcf0d, and the tester's handoff of the test phase, version 3).
At `778c42de`, whose order took only the processes the reading before had not read, the run `4g-latepool-zrr4d` still ended a sleeping fork first: its growers had started 5 ms before the band's last reading, which read each of them once at a few MiB (dispatch://INFRA-3531/artifact/t17h-2026-11-17-tar-gz).
Growth since a kill is in the order because a pod short of CPU takes its readings 170 to more than 300 ms apart, so the window can hold one read of each process and show no growth at all:
at `a55c6e50`, before growth since a kill was in the order, 8 kills after a kill in INFRA-3531's runs ended a sleeping fork or a parent while a grower lived (dispatch://INFRA-3531/comment/13452df7-caa9-462a-9d26-49614851a66b).
At an `interval_milliseconds` above 300, no process has an earlier read in the window, so none grows over it but at the first reading at or above the mark, which is late.
At the other readings the ordinary order then ranks by the memory each process added during the stay, the most first: a new process with memory of its own by its rank size, and every other process by its growth since the stay's first kill where that is 1 MiB or more.
Where neither measure gives any process anything, it chooses the largest.
Of two processes of the same growth and size as ranked it ends the newer, since of a parent and a child it forked that has run a program of its own, which read the same, the child is the one started for the work.
Growth leads the ordinary order because under gVisor a forked child reports the pages it shares with its parent as its own.
No `smaps` line distinguishes those pages.
The largest process can be a sleeping fork whose end frees nothing while another process fills the pod.
INFRA-3531's tester measured that on 2026-11-17 in gVisor pods of 4 GiB and 8 GiB (dispatch://INFRA-3531/comment/487c6241-44e5-4be8-8fcf-394c3eb67209):
a Python parent wrote a block of 3/8 of the limit and forked three children that only sleep, and a separate Python process then grew beside them.
Each sleeper read larger than the grower, so the guard, which then ended the largest first, ended one sleeper at 4 GiB and two at 8 GiB, freed almost nothing and never ended the grower, and both pods ended `OOMKilled`.
The guard reads the sizes in the band so that it knows what grew when the reading reaches the mark: the fastest rise the tester measured, six growers at once at about 1.5 GiB a second, crosses the band of a 4 GiB limit, about 410 MiB, in about 267 ms, which is two readings or more at the default interval.
The longer wait below the band ends before that rise comes to the band ("The wait between two readings", above).
At the first reading at or above the mark, the guard chooses by the band's sizes and the few reads below.
It sends the selected warm-up batch or ordinary first kill before reading every size.
After reading `/proc/meminfo`, it puts the processes in order and signals through pidfds with start-time checks.
Only then does it list the processes and read their sizes.
Those reads give a size as of the kill only to a process not previously read.
A fork's read still makes each read of that process at that reading a fork's read ("After a kill: the rise rule", below).
Where one of the processes the band found grew by the band's sizes and the reading is below the urgent share (below) and not late, it reads no `smaps` before the kill.
Where none of them grew, or where the reading is late or at or above the urgent share, it first reads again the `smaps` of those that grew by 1 MiB or more between two of the readings in the band since the guard last read no size, or that are new to the stay (the band read them at its last reading and not at the one before) and held memory of their own at that read, and of no other process in this first step:
it lists no process, asks no rule of "What it protects, and why" and reads no descriptor there, and to each size read again it adds the memfds that process's descriptors held as the band's reading counted them.
It reads them one at a time: first those that grew in the band, the most grown first, by the band's last size of each less the least size the band read of it; then those new to the stay that held memory of their own at their band read, the newest first, since the newest is the likeliest runaway, one that began just before the band's last reading.
It reads them for half an interval from the reading at the mark (50 ms at the default interval): it always reads the first, and once half an interval has passed it stops after the read in hand.
At a late reading that half interval, and the one interval that bounds the reads past it (below), start once the reading's own read of `AnonPages` has ended, since that read alone can take longer than both.
So a late reading's first kill comes up to half an interval after that read, or up to one interval where the reads found no process new to the stay with memory of its own, each past it by the read in hand; at the urgent share a process the band found that shows growth is ended before the search.
At a late reading or one at or above the urgent share it reads them so also where one of them grew by the band's sizes, and each it reads keeps the larger of its growth by the band's sizes and its growth with the size read at the mark, since a grower whose step came between the band's last reading and the reading at the mark shows that step only in a read at the mark, and near the limit the guard ends every process that grew (below).
A read again of a process the band read running its parent's program also reads its `exe` link and arguments (above), and those reads count against the same half interval.
Each process it did not read again keeps the size the band read, and so does each other process the band found, read twice or more there with no growth between, but at a late reading:
there, once it has searched for the processes started since (below), it reads those again too, while that half interval has not passed, and then takes each fork's parent at its newest size.
A process new to the stay that no read at the mark reached does not count as new there: it ranks by the size the band read, with the other processes the band found.
The order there is taken at the time of the reading at the mark: a process's growth is its newest size, the band's last or the one read again, less its oldest size kept in the window that ends at the reading at the mark, so a rise older than that window is no growth, and the floor below is read on those sizes.
Where the 300 ms before the reading at the mark hold two sizes of no process the band found, while the 300 ms that end at the band's last reading hold two of at least one, each process's growth by the band's sizes is measured over those 300 ms that end at the band's last reading instead, since band readings throttled to about 200 ms apart leave one size in the window at the mark.
It reads the `smaps` again where none grew because the step that takes the reading over the mark comes between the band's last reading and the reading at the mark, so no size the band read shows it:
at `a55c6e50`, which decided on the band's sizes alone, INFRA-3531's `shared` probe, a process that grew in steps beside three sleeping forks of a shared block, had its first kill end a sleeping fork rather than the grower at 4 GiB and at 8 GiB (dispatch://INFRA-3531/comment/13452df7-caa9-462a-9d26-49614851a66b).
A process new to the stay may have started between the band's last two readings and be a grower the band has not yet seen grow, and a process the band read twice or more with no growth between is not read again where the reading is not late, since its size read again changes no choice.
The guard measures over the band's own last 300 ms, and reads only those processes again, because at `afb73f19`, which measured over the window at the mark alone and read every process the band found again, two first kills came 201 ms (a pod of 1 CPU) and 101.75 ms (8 GiB) after the reading at the mark, more than one interval:
throttled band readings had left one size in that window, so no growth showed and the guard read every process again under the throttle (dispatch://INFRA-3531/artifact/t17b-2026-11-17-tar-gz).
It stops at half an interval because at `9d6d24df`, which read every such process again, the six growers of `4g-latepool-lmnt5` had one band read each, and reading all six again under the throttle put the first kill 100.68 ms after the reading at the mark (dispatch://INFRA-3531/artifact/t17c-2026-11-17-tar-gz).
Where the sizes read again show no growth either, or where the reading is late or at or above the urgent share whatever they show, it lists the processes of `/proc` once.
At a late reading below the urgent share it lists none and searches for none where a process the band found has grown by the floor or more, so that kill waits for no listing.
At or above the urgent share it looks for the processes started since the band's last reading, and reads the processes the band found new to the stay (below), whether or not a process grew, within the same half interval as the reads again and past it as below, since there the guard ends beside the first every process new to the stay that holds memory of its own on the condition below for the three sets of the stay, and a process started since the band's last reading is read nowhere else before the kill.
There, where a process the band found shows growth after the reads again, the guard sends the ranked first end before the search.
A qualifying warm-up set among those held processes precedes the grower.
Otherwise the grower is first whatever the search finds, since near the limit its end does not wait for the search.
The decision uses the floor read on the sizes read again, and the search then decides only the kills beside that first end.
A kill so sent carries the line of the whole decision, the search's `sizes` and `new_read` included, written once every kill of that reading is sent.
At `bd8bb44c`, which looked for them there only where no process it held had grown, and counted the band's growth of a process the reads again had dropped, INFRA-3531's tester saw the first kill of `4g-latepool-r5`, at a reading at the mark at 93.96%, end the probe's 2.4 GB parent by `rule=largest sizes=reread new_read=0:0`, with no process searched, while its six growers lived; the guard ended them at the next reading (dispatch://INFRA-3531/artifact/tester-evidence-bd8bb44c-2026-11-18-tar-gz).
It takes each process the band's last listing held as the band read it, and reads nothing of it: a pid that another process took within one interval is improbable, and the kill reads its target's start time before it signals, so a pid taken since is never signalled, and the guard then lists the processes and reads their sizes at that reading.
Of each other process, one started since the band's last reading, it reads the `stat`, the `exe` link, `ns/pid` and the arguments, the highest pid first, so the newest first, within the same half interval from the reading at the mark: once it has passed, it stops after the read in hand, and reads on past it only as below.
It applies the rules of "What it protects, and why" to the new processes it read with the ones the band listed, so a helper of Oh My Pi started since stays protected.
A new process whose parent is neither one of the band's processes nor a new process it read and placed is left out of this decision, since those rules place a process by its ancestors; the listing after the kill reads it.
It reads the `smaps` of the new ones it may end, the newest first and no descriptor, within the same half interval, and past it only as below.
Then, within the same half interval, it reads again the `smaps` of the processes the band found new to the stay that ranked at nothing at their band read, forks whose parent's size covered their own, the newest first, with their programs read again (above), and past it only as below.
In the ordinary order, a process new to the stay that a read at the mark reached and that holds memory of its own counts its rank size as the memory it added, whether the band found it and the mark read it again or it started since.
A process new to the stay that no read at the mark reached does not count as new at that decision: it ranks with the band's other processes, by its growth since the stay's first kill or by its held size.
The reached new processes' rank sizes and the other processes' growth since the stay's first kill, where that is 1 MiB or more, compete together, the most added first; size alone decides only where neither measure gives any process anything.
Before the stay's first kill no process has grown since one, so the largest reached new process ends, and where the reads reached none such, the largest process the guard may end, a fork at its rank size.
Whatever the half interval, the guard reads at the mark at least one process new to the stay that it may end, where one exists, and it reads on until it has read one that holds memory of its own, also at or above the urgent share where a process the band found grew, since a grower is not new to the stay:
where the half interval has passed and it has read none such, it reads on past it in the same order, the processes the band found new to the stay with memory of their own at their band read that it has not read, then the processes started since, then the forks that ranked at nothing at their band read, each the newest first.
It reads on, one process at a time, until it has read one it may end that holds memory of its own, or, once it has read any, until one interval from the reading at the mark has passed, and stops after the read in hand; past the half interval the reads that choose the first kill read nothing more, the listing of the processes included, and the reads after the first kill at or above the urgent share are below.
Where that interval passes with only forks that rank at nothing read, none counts as new, and growth since the stay's first kill and size decide.
It reads on for memory of its own because at `d22d8da3`, in `4g-latepool-54nzl` and `4g-latepool-zxhnw`, the reads at the mark reached one sleeping fork of the probe's 2.4 GB parent, which spent the half interval and ranked at nothing, the search read nothing, and the fork ended first by `rule=new sizes=reread` with `less_parent` its whole size, while six growers that started after the band's last reading lived (dispatch://INFRA-3531/artifact/t17k-2026-11-18-tar-gz).
It reads those forks after the processes started since because at `43213c99`, which read them before the search, `4g-latepool-rnr56`'s reads at the mark read the probe's three sleeping forks first, each with one band read and ranked at nothing at it, read on to one interval, and the search read nothing, so the first kill ended the probe's 2.4 GB parent by `rule=largest sizes=reread new_read=3:0` 120.1 ms after the reading at the mark (dispatch://INFRA-3531/artifact/t17p-2026-11-18-tar-gz).
It looks for processes started since because the `latepool` probe's six growers at `e3a1923c` started between the band's last reading and the reading at the mark, so the band held no size of them, and `zrr4d`'s just before the band's last reading, which read them once.
It reads nothing of the band's processes there, and the new ones' files within half an interval, because at `f949e5ad`, which read the start time of every process the band found and the four files of every new one before the kill, two of seven `latepool` runs at 4 GiB put the first kill 196.3 ms and 128.2 ms after the reading at the mark:
each of those reads can wait out a stall of the pod's throttled CPU (dispatch://INFRA-3531/artifact/t17g-2026-11-17-tar-gz).
It chooses by the band's sizes because under gVisor, with six processes growing at once, the host throttles the whole pod's CPU, and a band reading that costs about 2 ms of work at times took 80 to 270 ms:
INFRA-3531's tester measured 194 ms from the reading at the mark to the kill where that reading read every size again, and choosing by the band's sizes put the kill 1.3 to 71.8 ms after the reading in 9 of 9 runs (dispatch://INFRA-3531/comment/76e592d0-e3ea-4d22-96d1-b27738dd8e5a).
So the first kill comes within one interval of the reading reaching the mark, past it by no more than the read in hand where the guard reads on for a process with memory of its own, and within two where a stall of the throttled pod's CPU delays one of the guard's reads, or where the first kill must search for a process started after the band's last reading.
INFRA-3531's implementer measured stalls of 100 to 200 ms on 2026-11-17, and no build can rule them out; in 13 first kills at 4 GiB that searched, in the waves of 2026-11-18 at `7356e0f6` to `1c9d541d`, the search took 13.5 to 108.4 ms (dispatch://INFRA-3531/artifact/t17o-2026-11-18-tar-gz), and the kill point is about 317 ms after the mark at the fastest rise measured, so two intervals leave room.
Where the band has no usable decision, the guard lists the processes and reads their sizes at the mark, as at later readings.
This covers an empty band assessment, sizes below the floor, or no successful warm-up-batch or ordinary first signal.
It never gives a rise up on the band's sizes alone.
The guard acts only when the processes it may end hold at least `floor_percent` of the limit between them (10 by default): below that, the memory is mostly in processes it may not end, and ending one of the rest frees too little to matter.
It holds each selected process through a pidfd and reads its start time again before sending the signal.
The start time must match the scan, so a PID that another process took is never signalled.
Nor is a process that exited by itself after the scan, whether its parent has reaped it yet or not: its pidfd reads it as exited, and the guard writes no `ended` line and sends no report for it, since an exited process that is not reaped keeps its start time, and a kill of it answers no error.
A process whose `stat`, `exe`, `ns/pid` or `smaps` the guard cannot read is not ended, is counted apart (unread), and is logged once; a `stopped for this rise` line names it ("The lines", below).
When such a read fails, the guard reads the process's `stat` again first: a process that has ended meanwhile (gone, its pid taken by another, or now a zombie or dead process with no thread left) is left out with no line, since under gVisor a read of a process that has just exited answers `EACCES` rather than `ENOENT`.
An `exe` or `ns/pid` that answers `ENOENT` is read the same way, and the process counts unread unless it has ended, since on Linux, by the kernel's source, the `exe` of a process whose main thread alone has exited answers `ENOENT` while its other threads hold its memory.
A kill that fails, for a reason other than the end of the process, is logged once, that process counts as unread for as long as it lives, and the guard ends the next in the order: at that same reading, by its own sizes, where it chose the process before it listed the processes, and otherwise at the next reading.
The urgent share is the mark plus half the distance from the mark to the limit.
It is 87.5% of the limit at an issue pod's default `act_percent` of 75, and 92.5% at the controller pod's 85.
`act_percent` sets it, with no setting of its own.
At a kill at or above that share, the guard also ends every other eligible process that grew over the window by 1 MiB or more.
Those processes end most grown first, then the eligible processes of the three sets of the stay below, in the ordinary order.
Each uses its own pidfd and start-time check, with an `ended` line and, unless it is a warm-up process, a report.
The three sets of the stay are the processes it may end that grew by 1 MiB or more since the stay's first kill, as the order measures that growth; those that started during the stay, are not forks and hold memory of their own; and those new to the stay that hold memory of their own (INFRA-3531 R1 of spec version 46, by INFRA-3368's architect's decisions of 2026-11-20T13:55Z, 14:00Z, 14:05Z and 14:58Z).
A stay in the band begins at its first reading in the band or above it, and a process started during it is one that the process table of that first reading did not list by its pid and start time, so a process that started in the interval just before that reading did not start during the stay.
A fork there is a process that runs its parent's program by the fork test above, and it stays one while it runs the program its fork's read found ("After a kill: the rise rule", below), so a sleeping fork that started during the stay is not in the second set, whether it ranks at nothing, at the little it holds over its parent or, its parent ended, at its whole size, while a fork that has run a program of its own is.
At the reading of the stay's first kill, and before it, no process has grown since that kill, since the sizes as of it are that reading's own.
A process that was running at the stay's first reading, grew in the band before the stay's first kill and has been flat since, as a pool's parent, is in none of the three.
A fork that ranks at nothing, whose parent's size covers its own, is not ended for being new to the stay or for starting during it, a fork the search found beside its found parent included, since the search's read of the parent is a read of it in this stay.
Only when the decision has a process not new to the stay does the urgent sweep end members of the three sets.
This condition uses the candidates left after unread or already-ended processes are excluded.
Where the stay has fewer than two preceding readings, every process is new to it.
This includes the guard's first reading and a reading that crosses the band within one wait.
There the urgent sweep adds only processes that grew over the window, none of the three sets, including processes started during the stay.
The selected warm-up batch still ends together, but an ordinary burst without prior band readings costs one kill a reading beyond the growers.
That holds at every reading it kills at, the first reading at or above the mark, a reading after a kill and a reading it decides on by its own sizes, but one: at the urgent reading of the wait where its reads again before the full read end a process, they take it before they read, from a process they are to read again that is not new to the stay and still runs by its `stat`, so a process whose `smaps` then cannot be read still gives it, for their kills and the full read's ("After a kill: the rise rule", below).
At such a reading after a kill, once the earlier victims have exited or the wait has passed, the guard rereads known processes first.
Growth since the previous kill and the floor still trigger the first end.
A qualifying warm-up set precedes the triggering grower, which then ends through the urgent sweep.
The sweep also ends each eligible known process, before the full process listing adds the eligible kills for the rest ("After a kill: the rise rule", below).
Without a warm-up batch or an eligible urgent process beside the first, the guard ends one process.
At the first reading at or above the mark the half interval, and the reads on past it for memory of its own, bound only the reads that choose the first kill, so those reads can reach only some of the processes new to the stay.
So at or above the urgent share, where the decision holds a process that is not new to the stay, the guard reads on once the first kill and the kills beside it that those reads chose are sent, one process at a time, through the processes new to the stay that no read at the mark has reached, in the order of those reads:
the processes the band found new to the stay with memory of their own at their band read, then the processes started since, listed there where the search did not list them, then the forks that ranked at nothing at their band read, each the newest first.
It reads no process once one interval has passed since the reading at the mark, and ends the one whose read is in hand.
It ends each process it so reads that grew over the window, holds memory of its own or, by that read, grew since the stay's first kill, by `urgent`, and sends that kill as soon as it has read the process, before its next read:
a fork whose read parent covers it is not ended, a fork whose parent the same step reads after it waits for that read, a process it protects or cannot place is neither read nor ended, and the floor is not read again.
Below the urgent share, or where every process is new to the stay, the guard performs no read-on after the first kill or warm-up batch.
It reads on because at `4d6665d5`, in INFRA-3531's tester's run `4g-t4latepool-r3`, six growers started after the band's last reading, the first reading at the mark was at or above the urgent share, and its search started after half an interval with each `smaps` read taking 22 ms, so it read one grower before the kill, the guard ended that one alone, and the host ended the pod with the highest reading 25.5 MiB below the kill point (INFRA-3531 R1 of spec version 43).
The read-on itself is bounded by that interval: in INFRA-3531's tester's replay of that run with each `smaps` read taking 22 ms after the first kill too, it reached one grower more within one interval, and the guard ends the four it did not reach at the next reading at or above the urgent share, as "After a kill: the rise rule" below says (dispatch://INFRA-3531/artifact/tester-evidence-41d4f45b-2026-11-19-tar-gz, INFRA-3531 R1 of spec version 43).
The floor is read once, on all the processes it may end, before the decision's first kill.
A process that has ended or whose PID now names another process is skipped with no line.
A failed kill is logged and counts unread as above while the other selected processes still go.
If no member of a selected warm-up batch can be signalled, the guard tries the ordinary first process unless it already failed.
A process receives at most one successful signal in each decision.
If no first signal succeeds, the guard decides again as above.
It sends every kill of the reading before it reads the cgroup's counter and `Shmem` and writes the kills' lines and reports, in the order of the kills, since a counter read can take about 18 ms under gVisor and the kills beside the first would otherwise wait behind it.
It ends them all because near the limit one kill a reading cannot absorb a burst of several growers: at `8023d298`, in INFRA-3531's tester's run `4g-t4latepool-r2`, a reading came 148 ms late on a pod of 1.5 CPU, so six growers' first 64 MiB steps landed before the first reading at the mark, which read 93.88% of the limit, and one kill a reading then left the pod 2.8 MiB from the kill point (dispatch://INFRA-3531/comment/c8c0822e-4ee4-429b-ae24-a017d4a0d962, dispatch://INFRA-3531/artifact/tester-evidence-8023d298-2026-11-18-tar-gz).
It ends the processes new to the stay too because a grower that started between the band's last reading and the reading at the mark has one read and so, where that reading is not late, no growth over the window: at `a82a9f2c`, in INFRA-3531's implementer's run `4g-latepool-4tpqx`, six growers started so, none showed growth at the first reading at the mark, which read 93.95% of the limit, the guard ended one of them there, and the pod came 26.5 MiB from the kill point (dispatch://INFRA-3531/artifact/t17u-2026-11-18-tar-gz).
It ends the three sets of the stay because a grower that started during the stay and was read at several readings, not yet stepped, is neither new to the stay nor grown over the window: at `00405eb3`, in INFRA-3531's implementer's run `4g-r15latepool-r206`, four growers that started together inside the band, read three times and not yet stepped, were in no set the urgent rule ended at a reading of 93.95% after a kill, which ended the one grower that had stepped, and the four then stepped together within one 131 ms gap and brought the pod to 2.3 MiB from the kill point (INFRA-3531 R1 of spec version 46).

**After a kill: the rise rule.**
After a kill the guard takes a reading each interval, and lists the processes and reads their sizes at each one.
It waits only while a process it killed at that reading has not exited, and no longer than `wait_seconds` (5 by default) from that reading: until every one of them has exited or the wait has passed it ends nothing, since the reading can still fall as their memory goes.
A killed process that has not exited is never ended or reported again: the guard leaves it out of its order, of the sum it holds against the floor and of the growth since the kill (below).
A reading below the mark ends the rise.
Once every process killed at that reading has exited, or once the wait has passed where one has not, the guard decides at each reading by that reading's sizes, in the order of "What it ends" above.
The reading has fallen when it is below the reading at the kill by any amount, at that reading or at an earlier one since the kill.
When it has fallen and is still at or above the mark, the guard ends the next process in its order.
Without a qualifying warm-up set, a pool of forked workers that share their parent's pages is ended one worker at a time.
Each counts those pages whole (`make -j`, `lake build`), so the guard continues while the reading stays at the mark.
At or above the urgent share, eligible workers end together under the urgent rule ("What it ends", above).
When it has not fallen, the guard ends the next process in its order at once, but only while the processes it may end hold at least the floor between them and one of them has grown by 1 MiB or more since the previous kill or, at a reading at or above the urgent share where they hold one that is not new to the stay, one of them is of the three sets of the stay ("What it ends", above).
Where a process of those sets is the only reason to act, the urgent selector chooses the first eligible process in the ordinary order.
If that is not the order's first process, no warm-up set precedes it, and its line names `urgent`.
Otherwise the decision is ranked and a qualifying warm-up set goes first.
The other eligible urgent kills follow.
A process's growth since the kill is its size at this reading less its size as of the kill.
By the decision of INFRA-3368's architect of 2026-11-20 on INFRA-3531 R1 of spec version 43 (dispatch://INFRA-3531/comment/b3d48079-f88b-4b86-838b-dd06ccb53837), a process's size as of a kill is the lowest of its reads of the program it runs now, from its last read that finished before the kill's reading up to the read the decision used: for a kill chosen at the mark, the band's last read of it, its `smaps` read again at the mark or the search's read of it; for a later kill, that reading's read of it, or its read again before the first kill of an urgent reading (below).
Every read of it at the kill's reading before the kill counts: where the reads again at the mark send no kill and the guard then reads every process at that reading and ends one, the lower of the two reads of its program counts.
A read is of another program than a later one only where it was a fork's read and the later one is not, by the same architect's decision of 2026-11-20T08:13Z (dispatch://INFRA-3531/comment/edff1f51-8c59-4078-adb2-51bef12c5f47):
a fork's read is one where the process runs its parent's executable with its parent's arguments, its parent read in this stay (the fork test of "What it ends", above).
After such a read the process stays a fork until its executable or arguments differ from what that read found, whether its parent still runs or not, by that architect's answer of 2026-11-20T09:24Z:
a fork whose parent the guard has ended still runs its parent's program and still reports their shared pages under gVisor, so it keeps its size as of the kill.
An argument rewrite, as `setproctitle` or `process.title` makes, is not a new program:
a process that was not a fork keeps its size as of a kill whatever its executable or arguments become, and only a fork that rewrites its arguments counts from 0, with its parent's shared pages under gVisor, the risk the decision accepts.
Each read has its own flag, by INFRA-3368's architect's rule of 2026-11-21T16:43Z (dispatch://INFRA-3531/comment/4c8b69b6-6047-4b2b-9380-55e6536809aa, item 1):
a read is a fork's read where the program it found is its parent's program, as read anywhere at the same reading or earlier in the stay, and its flag is never taken from a read of another program.
So a read made before its parent's first read is a fork's read where it found its parent's program and a later pass of the same reading reads the parent, as where a search reads a fork before its parent and stops and the full read after the kill reads the parent, whether or not that full read reads the fork again, and whatever program it finds the fork running.
Only the parent's read at that same reading counts so: a parent first read at a later reading makes it no fork's read.
A read is a fork's read too where it found the program of a read at the same reading that is one.
A fork that runs a program of its own between two reads of the kill's reading takes its size as of the kill from its read of that program, no fork's read:
at `6b8c4d9b`, which gave each read of the kill's reading the flag of any of them, the deep review's probe of round 6 had such a fork's 150 MiB counted from 0, so the guard saw 150 MiB of growth since the kill where nothing grew and ended the fork by `rule=grew-since-kill`.
Where every read of it before the kill is of another program, its size as of the kill is 0: the band read it between its fork and its exec, at its parent's size under gVisor, and all that its program holds came after.
A size as of a kill from a fork's read counts only while the process is still a fork, by the ruling of INFRA-3368's architect of 2026-11-20 (dispatch://INFRA-3531/comment/a81dfa03-66d1-4f14-a0c8-d5ad7af91df9): at a reading that finds it running another program, as where it ran its own program only after the kill's reading, its size as of the kill is 0 there, and all that program holds is growth since the kill once it is 1 MiB or more, as any growth is.
Only a process the guard never read before the kill takes its first read after it as its size as of the kill, and has not grown at that read, since a fork reports its parent's shared pages as its own; the order's growth since the stay's first kill alone counts such a process from 0, and only where that first read is not a fork's read ("What it ends", above).
So a step that lands after a process's last read before the kill's reading counts as growth since the kill, however late the guard's reads come.
At `7356e0f6`, which took that size from a read after the kill, `8g-latepool-q56hm`'s growers stepped between the reading at the mark and that read, so the next two readings, not fallen and 28 MiB above the kill's, showed no growth, and the guard went on one reading late (dispatch://INFRA-3531/artifact/t17l-2026-11-18-tar-gz).
In INFRA-3531's tester's run r31 at `0028eb7d`, the guard's reads at a reading came after that reading and four growers stepped 64 MiB in between, so a guard that took those reads as the sizes as of the kill it sent there ended nothing at the next reading, 155 MiB above the reading at the kill.
In run r40 at `7512cc38`, the band read a grower between its fork and its exec, and a guard that took the grower's read after the kill, 69.15 MiB, as its size as of the kill saw no growth since it, and after a fall ended the probe's 2.4 GB parent by `rule=largest` while the grower lived (dispatch://INFRA-3531/comment/0aa53120-89cf-498a-aac5-75d0727c9991).
In the deep review's probe of run r40's shape at `c1c86b9e` (dispatch://INFRA-3531/artifact/review5-probes-c1c86b9e-tar-gz), the search at a later mark read a fork before its parent and stopped before the parent, and a guard that took the search's read by the flag the search's own pass set on it, no fork's, kept the fork's 305 MiB, its parent's shared pages, as a size that counts whatever it runs, so once the fork ran a program of its own that came to hold 140 MiB, the guard saw no growth since the kill and did not go on.
At `6a1d8e2f`, which took that read for a fork's read only where a later read of the fork at that reading found the same program, the simplify pass's probe had the fork run a program of its own before the full read after the kill, so its 305 MiB again counted whatever it ran and its program's growth since the kill was hidden; its one read before the kill is of another program, so its size as of the kill is 0.
Growth since the kill decides this, not the 300 ms window, so a process that grows in steps wider than the window counts as grown, and several processes that together grow faster than one kill frees are ended one after another below the urgent share, each once the one before has exited, and at or above it at one reading, where they grew over the window or since the kill, or are of the three sets of the stay on the condition "What it ends" above states for them (below).
The order ranks by growth since the stay's first kill instead ("What it ends", above), so where the readings come more than 300 ms apart, or a grower's steps fall between the reads after a kill, or the reading dips below the mark in the band and comes back, a process that grew since that first kill still comes before a larger one that never grew; growth since the previous kill decides only whether the guard goes on.
At a reading at or above the urgent share where the processes it may end hold one that is not new to the stay, the urgent rule ends each process of the three sets of the stay though it has not grown since the kill ("What it ends", above), so the processes new to the stay that the read-on at the mark did not reach end at the next such reading, and so do growers that started during the stay and have not stepped since the kill: at `4d6665d5`, in `4g-t4latepool-r3`, the next reading read 92.55% of the limit with no grower grown since the kill, so the guard waited there and the host ended the pod a reading later (INFRA-3531 R1 of spec versions 43 and 46).
Where none of these holds, the guard ends nothing at that reading and reads again, and once the wait has passed it gives the rise up with a `stopped for this rise` line, `reason=not fallen`, where an issue pod's guard first ends a grown agent if it finds one ("What it ends where it would give a rise up", below).
So a rise that is a protected process's own, such as an agent's, in which nothing the guard may end grows, costs at most one kill below the urgent share, and in an issue pod one more for each agent that grew by the floor or more; at or above it, where the processes the guard may end hold one that is not new to the stay, it can also cost every process of the three sets of the stay, which the urgent rule ends at the reading of that kill or at a later reading of the wait at or above that share ("What it ends", above).
It gives the rise up with `reason=nothing to end` when the processes it may end hold less than the floor at a reading it would end one at, and in an issue pod no agent grew by the floor either.
A stop that repeats writes that line at most once a minute ("The lines", below), and once a rise is given up the controller pod's guard ends nothing more for it:
it acts again only after the reading has gone below the mark, where an issue pod's guard acts again at each further rise of 1% of the limit ("What it ends where it would give a rise up", below).
At or above the urgent share, once the earlier victims have exited or the wait has passed, the guard rereads the previous reading's processes.
It reads their `smaps` one at a time, in their previous order, before listing the processes.
The first process grown by 1 MiB or more since the previous kill triggers a decision once those known processes hold the floor.
Their total uses the sizes read again so far and the retained sizes of those not yet read.
A qualifying warm-up set ends first in one batch, followed by the grower and the other eligible urgent processes.

Without that batch, the grower ends first by its ordinary rule, and the others by `urgent`.
The sweep includes an earlier reread grower whose read had not yet made the floor hold.
It also ends known processes that grew over the window and, with the history below, eligible members of the three sets of the stay.
They know whether one of those processes is not new to the stay and still runs before their first read, by the readings in a row that read it and by its `stat`, which must still show its start time and no exit, so the kills of the three sets do not wait for the full read wherever the order puts that process, and a process that has ended by that reading counts for nothing, by INFRA-3368's architect's ruling of 2026-11-21T08:54Z (item 1) on the deep review of `c1c86b9e` and its probes (dispatch://INFRA-3531/artifact/review5-probes-c1c86b9e-tar-gz).
Only then does it list the processes and read the `smaps` of those it did not read again, and that reading's sizes decide the rest: it adds the kills "What it ends" above asks for beside them, of the processes that grew over the window and, where the processes it may end hold one that is not new to the stay, of those of the three sets of the stay.
The sizes as of these kills are taken as above: a read again before the first of them counts, and that reading's later reads give a size only to a process the guard never read before, though a fork's read among them makes each read of its process at that reading that found the same program a fork's read, and a read of a fork's parent among them makes each earlier read of the fork there that found that parent's program one.
Warm-up selection uses these `smaps` reads.
The history check adds the `stat` read of a process not new to the stay, or a few where earlier candidates have ended.
Before this decision, the guard also checks each retained warm-up leader's `stat` once.
A leader that ended, has an unreadable `stat`, or whose PID names another process gives its surviving members no ranking priority.
The guard does not repeat that check after signals begin, so ending the leader does not interrupt its own batch.
It reads them first because in INFRA-3531's tester's probe run r17 at `41d4f45b` the two readings after the kill at 89.96% of the limit showed nothing grown since that kill, the growers stepped before the next reading, 95.16%, and the guard read every process there for 205 ms before it ended the four growers left; the reading came 12.3 MiB from the 4 GiB kill point.
Where none of them grew since the kill, or below the urgent share, the guard decides at that reading as above.

**What it ends where it would give a rise up.**
In an issue pod, and not in the controller's pod, the guard has two rules more, both of dispatch://INFRA-7466, about a rise it would otherwise give up (`memoryguard.Config.IssuePod`, which `serveMemoryGuard` sets by the pod's roles).

The first ends a role's agent, its Oh My Pi process (`rule=agent`, `endAgent`).
For a start without a launch report, the agent is the oldest direct child of the role's shim whose executable matches the one the launcher expects for that generation (`resolveAgentExecutable`, `roleAgent`).
For a marked Oh My Pi installation wrapper, the expected executable is the `omp.real` beside the wrapper where that file is compiled, or where the launcher, not root and on Linux, may execute that file but not read it.
Where the launcher reads that file and it is not compiled, as where it is a second wrapper script, the expected executable is the compiled `omp.real` beside the entry the start names, which the launcher must be able to read.
So a start wrapper that has not run `exec` yet is no agent, and a Claude Code role has none: its shim's child is `legion claude-bridge`, a Legion process.
Where the entry the start names resolves to no such file, because a file the launcher checks is missing or unsafe, or is replaced while the launcher checks it in each of three checks in a row (after a replacement, as in an upgrade, it checks again), because the launcher cannot read the entry, cannot read the `omp.real` beside the wrapper and may not take it as execute-only (as root, or where an ACL or a security module refuses the read), or cannot read the `omp.real` beside the entry where it checks that file, or because neither file is compiled, the launcher expects no executable, and that role has no agent either.
A start with a launch report, where `/opt/omp/bin/omp` links to the installed outer wrapper that a manifest pins with the second wrapper, the reaper and the session helper, has its agent by that report and not by its place under the shim (`reportedIdentity`, `packages/daemon/internal/launcher/memoryguard.go`).
The launcher expects the same executable there; the shim's direct child is the launch slot, and the agent is the child the slot forks.
The slot prepares that child, and from the prepare on the launcher holds the child by its PID descriptor (`launchState`, `launchstate_linux.go`).
At each scan that child is the agent while its descriptor and the slot's name live processes, its parent is still the slot, the slot is a direct child of the shim, and the child runs the executable the launcher expects: so it is while the report has not decided yet, once the child committed, and after the report fell back.
A report falls back when the slot does not arm within 30 minutes of the generation's start (`armWindow`), when 2 s pass after the arm before the child commits (`reportWindow`), or when the report's stream or the generation ends first.
Where the report was refused, because the prepared child sent a report the launcher rejected or committed when it was no longer live or no longer the slot's child, where the slot prepared no child, or where that child is gone, has another parent or runs another program, the generation has no agent at that scan.
No other process takes the agent's place there: not a direct child of the shim that runs the agent's executable, nor another child of the slot.
Nothing else is an agent: no helper of Oh My Pi nor its eval kernel, the CodeGraph warm-up, the agent-secrets renewer, a process the launcher holds, the test database, a `role-init`, a shim, or a command that runs the agent's executable.
The agent stays protected ("What it protects, and why", below): the order of ends never chooses it, and this rule alone ends it.
Its base is its size in the stay's base scan, the first scan of every process, of any trigger, that started in the stay and finished ("The lines", below), counted as that scan counts a size, its `smaps` with the memfds it holds by a descriptor and no process maps, whatever the `processes` line's floor and cap leave out.
The stay begins at its first reading at or above the band's start and ends at its first reading below it, so neither a dip below the mark in the band nor a give-up ends it, and its bases go with it.
An agent with no base, one that scan did not read or that started after it, is never ended: no base is 0, an earlier stay's or a later reading's.
At or above the mark, at each place where the guard would give a rise up, where the processes it may end hold less than the floor and where the wait after a kill has passed with the reading not fallen and no kill chosen, whatever those processes hold, it first sizes every process the pod shows as a scan of every process does, on its loop.
It ends the agent whose size grew the most over its base, where that growth is the floor or more, `floor_percent` of the limit (819.2 MiB at 8 GiB by default): a smaller agent that grew more goes first, and of equal growth the lower pid.
It ends only an agent that this reading read and could end, of a role whose own newest answer carried `agentKills` ("The report and the note", below).
It ends one agent at a reading, through its pidfd with its start time checked, as any first kill: the wait after a kill follows, and the guard decides again at the next reading.
Where it finds no agent so grown, it gives the rise up as before.
This agent rule never ends an agent that grew by less than the floor, a helper of the agent, a Legion process, a test database process, a `role-init` or a shim.
The floor is the growth that marks the agent as the place of the rise: an idle agent moved by 2 MB to 70 MB over 25 to 58 hours, and the agents of the whole-pod kills dispatch://INFRA-7466 read grew by about 3 GB to 4 GB.
Its `ended` line names `rule=agent` and `sizes=reading`, and its report carries the cause `guard-agent` ("The report and the note", below).
The end of the agent ends the role's shim and `role-init`, and with them every process of the role: the launcher reports the generation's exit, and the daemon takes back the task the turn was running, counts one failed launch and starts the same session again with that task, or fails the claim at the limit of failed launches.
The pod and every other role go on.

The second acts again after a give-up (`actAfterStop`).
Once the guard has given a rise up, for either reason, it keeps the lowest reading since, while the reading stays at or above the mark, and at each reading 1% of the limit or more above that lowest (81.9 MiB at 8 GiB), a step, it assesses the pod again and ends, in this order:

1. where the processes it may end hold the floor between them, a ranked decision as at any reading at the mark ("What it ends", above).
   A qualifying warm-up set goes first with `rule=warm-up`, otherwise the ordinary first process ends by the rule of the order that ranked it.

2. else the process it may end that grew the most since the give-up, where it grew by 1% of the limit or more, whatever the others hold, with `rule=since-stop` and `sizes=reading`.
   Its growth is its size at the step less its size where the give-up's assessment read it, and a process that started since the give-up, one the give-up's table did not list by its pid or listed with another start time, counts its whole size.
   A process the give-up listed and did not size, its `smaps` or its `stat` unread there, protected then, or killed and not yet exited, has no base until a later give-up gives it one, so this choice does not choose it, and nor does it choose a process the step could not read;

3. else the agent the first rule chooses, by the floor.

A kill at a step is a kill of the rise: the wait after a kill follows, as after any kill, its `processes` line of trigger `kill` follows ("The lines", below), and what the guard kept of the give-up goes.
A step that ends nothing gives the rise up again with `reason=nothing to end`, its `stopped for this rise` line under that line's bound of one a minute, and the next step is measured from that reading and from that assessment's sizes.
A reading below the lowest since the give-up becomes that lowest and does nothing more, a reading less than a step above it assesses nothing and reads no `smaps`, and a reading below the mark ends the rise and what the guard kept of the give-up.
It acts again because at an act share of 75 many pods rest above the mark, one of INFRA's at 75.8% of its limit for an hour, and where spared memory holds a rise the guard gives it up, after which a command that starts would grow with nothing to end it.
The floor does not hold back the second choice: in a pod that rests at 77% of its limit in spared memory, a command held to the floor would have to reach 819.2 MiB at 8 GiB, the pod then at 87%, above the kill points of busy pods.
The fastest single rise measured under gVisor, 43 MiB in one interval, crosses a step in about two intervals, and the mark at 75% is about ten steps below the lowest kill point read in INFRA's issue pods, 85.24% of the limit.

**What it protects, and why.**
The guard never ends a process whose end would cost a role its turn, or cost every role theirs: ending an agent ends that role's turn, and ending a command the agent ran does not.
Its one exception is an issue pod's rule for a role's agent that grew by the floor or more, where the guard would otherwise give a rise up ("What it ends where it would give a rise up", above): that end costs that role its turn, and the role starts again in its own session.
The launcher knows each protected process by its place in the process tree first, and by its executable and its arguments second, so a program that copies a name (an `omp` or a `worker-shim` that a command starts) is not protected (`podClassifier`).
Outside every role it protects:

- the launcher itself, which serves every role;

- each process the launcher runs for a step of its own (the test database's start script, the jj and git of a workspace restore, the leak-check install's run of the check, and each cache trimmer sweep's deleter, which its `pidGuard` holds), with every process under it;

- the test database's postmaster, the launcher's direct child whose executable is `postgres` and whose working directory is the test database's data directory, and its descendants other than recognised client backends:
  the guard ranks a direct child whose client title has plain single-word user and database names and names `127.0.0.1(<port>)` or `[local]`.
  A title with a second host field stays protected because a word in a name can look like the host.
  PostgreSQL's native maintenance workers and the launcher's bootstrap-superuser socket sessions for setup and reset stay protected.
  It sends `SIGTERM` to each selected backend's PID, never to the postmaster or a process group.
  Other sessions can continue.
  `SIGKILL` to a backend would make the postmaster reset its children ([A test database in the pod](a-test-database-in-the-pod.md#a-test-database-in-the-pod)).

- the init of the pod's watchman, which the launcher holds as a server, and each direct child of it that runs watchman or jj, watchman and the jj and watchman clients of its first steps, but nothing under those:
  a command a trigger has watchman start is the work of the client that registered the trigger, and stays endable as that client's own command would be ([Watchman in the pod](watchman-in-the-pod.md#watchman-in-the-pod)).
  So does a process such a command leaves running when it ends: in a gVisor pod it passes to the init, the first process of its PID namespace, as a direct child, and only its executable tells it from the init's own.

In each role it protects:

- the role's `role-init`, the init of the role's namespaces, and not the processes under it;

- the role's shim, the oldest direct child of that `role-init` that is the launcher's own executable run as `worker-shim`;

- every direct child of the shim but the CodeGraph warm-up: the agent, whether its start wrapper has run `exec` yet or not, and the agent-secrets renewer;
  in a generation with a launch report, the launch slot, but not a direct child of the shim that runs the agent's executable, which is no agent there;

- in a generation with a launch report, the agent, the slot's prepared child, at each scan where it is the agent ("What it ends where it would give a rise up", above);

- Oh My Pi's helpers, each reached from the agent through a chain of helpers:
  a process that runs the agent's own executable with a first argument that starts `__omp_worker_`, except `__omp_worker_js_eval_process`, the kernel of Oh My Pi's JavaScript eval tool, which runs the code the agent writes, and whose parent is the agent or another such helper.
  A helper starts helpers of its own: in an issue pod on 2026-11-14 the agent's `__omp_worker_daemon_broker` was the parent of `__omp_worker_lsp_mux`, which runs `gopls`;

- for a role that runs Claude Code, `claude`, the child of `legion claude-bridge`, and Claude Code's MCP server, the child of `claude` whose first argument ends with `/claude-envoy/dist/envoy-channel.js`.

Every other process may be ended: a command the agent ran and what that command started, a helper's name under such a command, which no chain of helpers reaches, what a helper runs that is no helper (`gopls`), a Python kernel, the JavaScript eval kernel wherever it runs and what it starts, a shell that `kubectl exec` started with what it runs, and the CodeGraph warm-up with all it starts.
The shim starts the warm-up during its agent's session load, and its end ends no session: the next start runs it again or finds the index its last build left.
A role that the launcher runs has the warm-up under a `role-init` of its own, as a command of the launcher (`legion worker-shim host warm-codegraph-pod-run`).
The guard protects that `role-init` and that command, and may end the `codegraph` build below them: the command then records the build as `killed`, and the agent runs on.
The classifier tells the shim's warm-up from the agent by its command, the image's `codegraph` script under its shell, or the script's bundled `node` on `codegraph.js` once the script has run `exec` (`codegraphWarmUp`, `packages/daemon/internal/launcher/memoryguard.go`).
It still counts the warm-up, like every direct child of the shim, as a session process.

Each warm-up and its descendants get a set mark, with a separate set for every warm-up, including several under one shim.
The mark never includes a protected process or a `codegraph` command the agent runs.
Once the leader ends, a surviving orphan loses set priority and the ordinary order ranks it.
Its report remains suppressed, as "The report and the note" below explains.

A process is a role's when that role's `role-init` is its ancestor by the parent chain, and otherwise when it shares that `role-init`'s PID namespace; any other process is no role's, `role=none` in a line.
The ancestor comes first because a process can make a PID namespace of its own inside a role, as a sandboxed Chromium does.
In a microVM pod, whose guest watch asks this classifier ([Memory in a microVM pod](memory-in-a-microvm-pod.md#memory-in-a-microvm-pod)), every `role-init` runs in the launcher's PID namespace, which the launcher's own processes, a `kubectl exec` shell and the orphans PID 1 adopts share with every role, so there no `role-init` names a role by its PID namespace and the ancestor alone decides: `role-init` is the child subreaper of its role's processes, so none leaves its subtree while it lives (`podClassifier.classify`, `packages/daemon/internal/launcher/memoryguard.go`).

**The settings.**

```yaml
runtime:
  kubernetes:
    memory_guard:
      issue_pods:
        enabled: true
        act_percent: 75
        floor_percent: 10
        wait_seconds: 5
        interval_milliseconds: 100
```

Those are the defaults, and the guard is on under `runtime: kubernetes` wherever the file says nothing.
An issue pod's default `act_percent` is 75, where the controller pod's is 85 ([The memory guard in the controller's pod](the-memory-guard-in-the-controllers-pod.md#the-memory-guard-in-the-controllers-pod)): in INFRA's busy gVisor issue pods the host ended the sandbox while the guard's last reading was 85.24% to 89.65% of the limit, charging about 0.8 GB to more than 1.2 GB that no reading in the sandbox shows, and two more pods lived with `AnonPages` at 75% or more until their kill, so 75% is the highest share below every kill point read (R1 of dispatch://INFRA-7466).
At 75 the band starts at 65% of the limit and the urgent share is 87.5%.
A project whose pods have a larger limit loses more room at 75% than it needs, and sets its own `act_percent`: a value the file sets is kept, whatever the default.
Where the file sets no `act_percent`, the daemon sends 75 only to a launcher whose hello says that its guard acts again after a give-up (`actsAfterGiveUp` in `launcher_hello`), and 85 to every other issue pod launcher.
A pod made with an earlier image keeps its launcher until a launch replaces it, and that launcher's guard has no steps after a give-up ("What it ends where it would give a rise up", above): it reads nothing after a give-up while the reading stays at or above the mark, so at 75 it would give a rise up and then leave a busy pod resting above the mark with nothing to end.
A value the file sets is sent to every issue pod launcher, whatever its hello says.
The pod's kind is told by its role, so a controller's pod keeps the controller pod's 85 and its rules (`serveMemoryGuard`).
The block configures the guard of gVisor issue pods alone, and does not turn off the guest watch of a microVM issue pod ([Memory in a microVM pod](memory-in-a-microvm-pod.md#memory-in-a-microvm-pod)).
The ranges are 50 to 90 for `act_percent`, 1 to 50 for `floor_percent`, 1 to 60 for `wait_seconds` and 50 to 5000 for `interval_milliseconds`, and the loader refuses a value outside its range by its whole key (`runtime.kubernetes.memory_guard.issue_pods.act_percent must be between 50 and 90`).
`act_percent` stops at 90 so that the urgent share (below), halfway from it to the limit, is at most 95% of the limit: at 95 it would be 97.5%, above the lowest kill point INFRA-3531's tester measured at 4 GiB, 96.88% of the limit, where the guard's kills at one reading could not come before the host ends the pod.
`act_percent` also sets the urgent share, halfway from the mark to the limit (87.5% of the limit at 75, 92.5% at 85), at or above which a kill ends every process that grew over the window and, where the decision also holds a process it may end that is not new to the stay, every process of the three sets of the stay: grown since the stay's first kill, started during the stay and no fork with memory of its own, or new to the stay with memory of its own ("What it ends", above); the urgent share has no setting of its own, and no line prints it.
The mapping is keyed by the kind of pod: `controller_pod` beside `issue_pods` is the block of the controller's pod ([The memory guard in the controller's pod](the-memory-guard-in-the-controllers-pod.md#the-memory-guard-in-the-controllers-pod)), and the loader refuses any other member as it refuses any other unknown key.
Each block is settled from its own members and its own defaults, so a value under one never moves the other.
`interval_milliseconds` is the wait between two readings in the band and above it, after a kill, after a give-up and while the guard is off, and the shortest wait below the band ("The wait between two readings", above).
The launcher checks the settings against the same ranges on its own side but `act_percent`'s, which goes up to 95 there, so it still takes the settings a daemon of an earlier release sends; settings outside them change nothing and write one `settings refused` line.

The daemon hands the settings to the guard on its answer to each role's hello (`memoryGuard` in `launcher_hello_ack`), so a change reaches a running pod at its next connection, which every daemon restart gives it, and replaces no pod.
The guard takes the settings of the newest answer of any role, and writes one `settings` line when they change.
It takes `agentKills` from each role's own newest answer, for that role alone ("The report and the note", below).
Before the first answer it runs at the defaults, an act share of 75, so the pod is guarded while the daemon is away.
Under `enabled: false` the daemon's answer carries no settings, the same answer a daemon built before the guard gives: the guard turns off with one line, and a later answer that carries settings turns it on again.
Off, the guard still takes a reading each interval and writes its hourly lines, and it ends nothing.
A dropped connection leaves the settings in force.

**The lines.**
Every line of the guard starts `launcher: memory guard: ` in the `roles` container's log and carries `key=value` fields (`packages/daemon/internal/memoryguard/lines.go`):
sizes in bytes, times in RFC 3339 UTC, `wait`, `interval`, `elapsed` and `hour_max_elapsed` as Go durations (`5s`, `100ms`), and a process's name last and in quotes, but in the `processes` line, whose last three fields are JSON (below).
A line names a process by the base name of its executable, the target of its `/proc/<pid>/exe` link, or by its `comm`, the name in its `stat`, where that link cannot be read (`processName`).
Each character of the name that does not print is escaped (`\n`, `\x1b`, `\u202e`), and the name is cut to 256 bytes with `…` where it was cut.
No line prints an argument of a process, because an argument is text the process chose, and it may hold a credential that no masking rule names, such as a positional password.
The role that started the process already has its arguments.
The guard's own lines carry no role prefix, since it watches every role's processes and the launcher's together, and `role=none` names a process of no role, but in the `census` line, which writes `role=- no_role=yes` for it ("The process census", below).

```text
launcher: memory guard: started act_percent=<n> floor_percent=<n> wait=<d> interval=<d> limit=<bytes> reading=<bytes>
launcher: memory guard: settings act_percent=<n> floor_percent=<n> wait=<d> interval=<d>
launcher: memory guard: off: the daemon's acknowledgement carries no settings
launcher: memory guard: settings refused: <why>; nothing changes
launcher: memory guard: ended pid=<pid> role=<role> size=<bytes> reading=<bytes> counter=<bytes> shmem=<bytes> limit=<bytes> rule=<warm-up|grew|new|grew-since-kill|largest|urgent|agent|since-stop> sizes=<band|reread|search|reading> less_parent=<bytes> new_read=<-|reached:own> warm_up=<bytes|none> first=<yes|no> executable="<name>"
launcher: memory guard: stopped for this rise reason=<not fallen|nothing to end> reading=<bytes> endable=<bytes> protected=<bytes> unread=<bytes> unheld=<bytes> limit=<bytes> left_out=<n> unread_processes=<none|pid[:bytes][,pid[:bytes]]…>
launcher: memory guard: hour start=<time> end=<time> reading_high=<bytes> reading_high_at=<time> reading_low=<bytes> counter_high=<bytes> counter_low=<bytes> largest_pid=<pid> largest_role=<role> largest_size=<bytes> largest_executable="<name>"
launcher: memory guard: off reason=<why>
launcher: memory guard: unread pid=<pid> reason=<why>
launcher: memory guard: kill failed pid=<pid> reason=<why>
launcher: memory guard: processes trigger=<hour|band|kill|stopped> window=<time> at=<time> reading=<bytes> limit=<bytes> named=<n> rest_count=<n> rest_bytes=<bytes> unread=<n> left_out=<n> no_role=<JSON> roles=<JSON> processes=<JSON>
launcher: memory guard: scan trigger=<hour|band|kill|stopped> at=<time> elapsed=<d>
launcher: memory guard: census window=<time> at=<time> role=<role|-> no_role=<yes|no> count=<n> largest_tree=<n> previous_count=<n|-> previous_largest_tree=<n|-> elapsed=<d> hour_max_elapsed=<d> dropped=<n> root_pid=<pid> root="<name>"
launcher: memory guard: census unread reason=<why>
launcher: memory guard: census off reason=<why>
```

`started` comes once, with the first reading, and `settings` once for each change of the settings.
`ended` comes once for each kill: `size` is the size the guard chose the process by, `counter` is the cgroup's counter just after the kill, read once for all the kills of a reading once every one of them has been sent, and `shmem` the pod's `Shmem` of `/proc/meminfo`, the pages of its memory filesystems and memfds.
For a first kill chosen at the mark, `size` is the size the band's last reading read, unless the reading at the mark read that process's `smaps` again: then it is that read plus the memfds its descriptors held as the band's reading counted them.
For a process started since the band's last reading it is the `smaps` the reading at the mark read, with no memfd its descriptors hold.
`rule` names the selection rule ("What it ends", above):
`warm-up`, a member of the largest warm-up set holding the floor, selected before the ordinary order in one batch;
`grew`, it grew the most over the window, which at a late reading also counts a process started since the band's last reading;
`new`, none grew so, and it added the most memory during the stay, counted as a process new to the stay that holds memory of its own, by its size;
`grew-since-kill`, none grew so, and it added the most memory during the stay, counted as a process the stay read before, by its growth since the first kill of this stay in the band, which a dip below the mark that stays in the band does not end;
`largest`, none of these applies and it is the largest.
`urgent`, an eligible process ended by the urgent sweep, or the first end where the urgent selector skipped an ineligible process.
The sweep ends processes that grew over the window, known processes that grew since the preceding kill, and eligible members of the three sets of the stay.
Members of the selected warm-up batch keep `rule=warm-up`, even at an urgent reading.
`agent`, a role's agent that an issue pod's guard ended where it would otherwise give the rise up ("What it ends where it would give a rise up", above).
`since-stop`, a process an issue pod's guard ended at a step after a give-up as the one that grew the most since it, by 1% of the limit or more (the same section).
`sizes` says where the sizes it was chosen by came from:
`band`, the band's sizes alone, at the first reading at or above the mark;
`reread`, those and the `smaps` read again at that reading;
`search`, those and the processes started since the band's last reading that the reading at the mark found;
`reading`, the sizes of the reading the kill is sent at, as every kill after a kill of the rise has, every first kill the band's sizes cannot decide, and every kill of `agent` or `since-stop`.
`less_parent` is how much of its size the order did not count: for a fork that runs its parent's program, its parent's size at the guard's latest read of the parent, or its own size where that is less ("What it ends", above), and 0 for every other process.
So `size` less `less_parent` is the size it ranked by where the order ranks it by size, and `size` is always the process's own.
`new_read` says what the reads at the reading at the mark read of the processes new to the stay that the guard may end, for a first kill decided where no process the band found had grown by the band's sizes, or at a reading that is late or at or above the urgent share, where those reads always read the band's growers again and can look for the processes started since: `<reached>:<own>`, how many of them they read the `smaps` of (the band's processes new to the stay that they reached, and the processes started since that the search found), and of those how many rank above nothing, with memory of their own after the fork discount and their program read again.
So `new_read=3:0` reads that the mark read three such processes, each a fork whose parent's size covers its own, and growth since the stay's first kill or size decided, and `new_read=0:0` that it read none.
It is `-` where the kill was decided on no read at the mark: a first kill on the band's sizes alone, one of the processes the band found having grown by them below the urgent share, and every kill on a reading's own sizes (`sizes=reading`), every kill after a kill of the rise among them.
Every line of one decision carries the same `sizes` and `new_read`, including warm-up members and urgent kills beside them.
At or above the urgent share, where the guard reads on after the first kill at the mark ("What it ends", above), the `new_read` of every kill of that reading counts those reads too: in the replay of `4g-t4latepool-r3` each of its six kills says `new_read=6:6`.

`warm_up` is the largest observed warm-up set's whole size in bytes among the processes the decision ranked or chose from.
It uses each process's decision size, excludes earlier kills that have not exited, and is captured before the first successful signal.
It names that total even below the floor, or `none` if the decision has no warm-up set.
Every line of that decision shares the captured value, even if later reads no longer contain the victims.
The `processes` line names a running warm-up by its executable, `node`, so `warm_up` is the only field that shows that a decision passed over a warm-up.

`first` is `yes` only for the decision's first successful signal and `no` for every other one.
Suppressing a report does not change which line has `first=yes`.
Two decisions with equal byte readings remain separate, each with its own `first=yes`.
These two fields follow `new_read` and precede the final quoted `executable`, so the name stays last.

`stopped for this rise` says where the reading's memory is: in the processes the guard may end, in the protected ones and in the ones it could not read, and `unheld` is the reading less those three.
`endable` counts the processes the guard may end at their own sizes, the memfds their descriptors hold included and no fork's parent size taken off;
`protected` and `unread` count their processes' smaps alone, since the line reads none of their descriptors.
A positive `unheld` is memory no process holds, such as the pages of a memory filesystem, or that only a descriptor of a protected or unread process holds, such as a memfd it has not mapped, and a negative one is what the sizes counted more than once, such as the pages a parent shares with the child it forked.
`unheld` also holds the memory of a process the guard counts unread whose `smaps` does not show it ("What it does not do", below).
`unread_processes` names each process the guard could not read, in pid order and separated by commas: `<pid>:<bytes>` where the process's `stat` reads a state other than `Z` and its `smaps` reads, with the size its `smaps` gives; a bare `<pid>` where its `smaps` or its `stat` does not read, or its `stat` reads `Z`; and `none` where there is none.
`unread` is the sum of the sizes the field names.
A process whose `stat` reads `Z` is written as a bare `<pid>` even where its `smaps` reads, since under gVisor the `smaps` of a process whose main thread has exited reads 0 while a live thread holds its memory.
The field comes after every field the line carried before it, so a reader of those fields reads them as before.
A stop that repeats
— the rise given up, the reading below the mark and back above it, the rise given up again —
writes this line at most once a minute by the guard's clock, and leaves the stops in between out of the log:
the next line written carries in `left_out` how many stops it left out since the line before it, and `left_out=0` when it left out none.
The sizes of the protected and unread processes, and the list of `unread_processes`, are read and built only for a line written, so a reading that keeps crossing the mark does not read them at every crossing;
the process scan and the smaps of the processes the guard may end still run at each reading in the band, at or above the mark and after a kill, since they decide whether it acts and what it ends.
In an issue pod, where a stay has agent bases and an eligible agent is listed, the guard also sizes every process at each give-up to find a grown agent (`endAgent`).
`hour` comes once an hour from the guard's start, with the highest and lowest readings and counters of that hour, the time of the highest reading, and the largest process the guard saw, protected processes included: the first process of that hour's last finished hour scan, whose `processes` line is the last one of the hour's `window` and trigger `hour` before it.
The guard scans every process again for it, in a goroutine of its own that delays no reading, each time a new high of the hour is at least 1% of the limit above the high its last hour scan started at, and a start that finds a scan running is tried again at the next reading at the hour's high.
It takes the reading into the hour's highest and lowest, reads the counter every 5 seconds and starts that scan only once it has decided on the reading, so none of them comes between a reading at the mark and its kill.
`off reason=` turns the guard off while the launcher runs, for one of the reasons in "What it reads" above, and a launcher that is not its container's first process writes it as `off reason=the launcher is pid <n>, not the container's first process, …`.
A panic on the guard's loop writes `off reason=panic: <value> at <function> (<file>:<line>)`, and one in its measure of the largest process writes `off reason=panic in the scan for the largest process: <value> at …` at the next reading, before the guard decides on it; either turns the guard off for good as an unreadable pod does, so the panic ends the guard rather than the launcher, the pod's first process.
`unread` comes once for each process the guard could not read, and `kill failed` once for each process a kill failed on, which counts unread from then on; the guard ends no such process, and each is in the `unread_processes` of a `stopped for this rise` line written while it lives.
Read a pod's hourly lines with `kubectl logs <pod> -c roles | grep '^launcher: memory guard: hour '`.

`processes` comes after each scan of every process the pod shows, protected ones among them, at the guard's first reading after that scan ended, and when the guard stops for a scan that ended after its last reading (`processesLine`, `takeScan`).
`trigger` says what started the scan:
`hour`, the first reading of the hour and each new high of it 1% of the limit or more above the high the hour's last scan started at;
`band`, the first reading of each stay at or above the band's start, 65% of the limit at an issue pod's default, and then a reading of the stay 10 seconds or more after the stay's last `band` scan started, whether the guard is on or off, where the stay ends only at a reading below the band's start;
`kill`, the first kill of a rise once its lines are written, and the first kill of a step after a give-up, but no kill that found its process gone;
`stopped`, each `stopped for this rise` line written, after that line's own reads, and no stop it left out.
No scan starts between a reading at or above the mark and its kills: each starts once the reading's decision, its kills and their lines are done.
One scan runs at a time, on a goroutine of its own that no reading and no kill waits for, and its slot stays busy until its line is written.
An `hour` or `band` start that finds the slot busy starts no scan and counts in the next line's `left_out`.
A `kill` or `stopped` start that finds it busy waits as the one pending start, a newer one replacing it and the one replaced counting in nothing, and starts at the first reading after the running scan's line is written.
So each first kill of a rise and each `stopped` line written has a `processes` line: the first line of trigger `kill` or `stopped` after it.
`window` is the start of the hour the scan started in, and `at`, `reading` and `limit` are the reading it started at: its time, `AnonPages` and the limit.
An `hour` line's own `processes` line is the last one of its `window` and trigger `hour` before it; where no hour scan of the hour finished, one line of trigger `hour` follows the `hour` line, names no process, gives the hour's high as its reading and counts the scans left out, and a scan that ends after its hour is written with its own `window` and is no `hour` line's.
`processes`, the last field, is a JSON array of `{"pid":…,"role":…,"size":…,"cpu_ms":…,"executable":…}`: the scan's largest process first whatever its size, then each other process of 16 MiB (16,777,216 bytes) or more, the largest first and of equal sizes the lower pid first, at most 64 in all, and none that would make the line 40,000 bytes long or longer.
`size` is the size "What it ends" above counts, over every process the scan read; `role` is the classifier's, JSON `null` for a process of no role, since `none` is a valid role name, where the other lines keep `none`; and `executable` is the name the other lines give, which a JSON parser reads back as it is, a quote, a backslash, a comma or a space in it included.
`cpu_ms` is the process's CPU time in milliseconds since it started, user and system over all its threads: the `utime` plus the `stime` of the `/proc/<pid>/stat` the scan listed it by, in clock ticks of 10 ms, and JSON `null` where either does not read as a number, never 0.
`named` is how many processes the list names, and `rest_count` and `rest_bytes` the count and the sum of every other process the scan read, below 16 MiB, past the 64 or past the 40,000 bytes.
`unread` counts the processes whose `smaps` the scan could not read and that had not ended, and the pids whose `stat` it could not read, none of them named or summed.
`left_out` counts the `hour` and `band` scans not started since the `processes` line before it because a scan was running.
`no_role` is `{"count":…,"bytes":…}` over every process of no role the scan read, and `roles` an object from each role to the same over every process of that role the scan read, named or not, so a role named `none` and no role never share a total.
The processes that hold a pod's resting level are 16 MiB or more, an Oh My Pi daemon broker of about 79 MB and the test database and `legion` of 50 MB to 110 MB each among them, so a small process of a fan-out counts in the rest, and six roles of four such processes each are 24 of the 64.
A name is at most 256 bytes and its JSON at most twice that, with no HTML character escaped, and a role name is at most 32 characters.
So the list stops before an entry that would make the line 40,000 bytes or more, and that process and every one after it count in `rest_count` and `rest_bytes`: 64 entries of names of 255 quotes and a role of 32 characters would make a line of about 40,090 bytes, so such a line names 63, where the same entries of the role `tester` make about 38,400 and are all named.
containerd splits a log record longer than 16,384 bytes, and on 2026-12-02 Cloud Logging gave back lines of 16,385, 20,000 and 40,000 bytes from a gVisor pod of INFRA's issue pods' cluster each as one entry of its whole length (dispatch://INFRA-7466).
Read the fields up to `left_out` as the other lines' fields, and then each of `no_role`, `roles` and `processes` as one JSON value, `processes` running to the line's end: never split those three on spaces, since a name may hold one.
A `kill` line's scan starts after the kill is sent, and a killed process took up to 138 ms to exit in the controller pod's measured runs ("What gVisor measured" in [The memory guard in the controller's pod](the-memory-guard-in-the-controllers-pod.md#the-memory-guard-in-the-controllers-pod)), so that line may name the ended process or not; the `band` lines before it and the kill's `ended` line name it.
Under gVisor a fork reports the pages it shares with its parent as its own, so the sizes can sum to more than the reading, which the line gives beside them.
Read a pod's `processes` lines with `kubectl logs <pod> -c roles | grep '^launcher: memory guard: processes '`.

`scan` follows each `processes` line that a finished scan wrote, as the guard's next line, with that scan's `trigger` and `at`, so a reader joins the two lines by those two fields (`scanLine`, `takeScan`).
It follows that line in the guard's own lines; in the container's log a line of another writer, the census's or a role's, can come between the two.
`elapsed` is how long the scan took by the guard's clock, from its start to its end: the listing, the classifier, and every process's `smaps` and descriptors, as a Go duration rounded to the millisecond.
It is a proxy for the cost of the guard's full pass at the pod's process count, which dispatch://INFRA-9324 had to infer for INFRA-8499's pod from its readings: a scan reads of every process what the pass reads of each process it may end, but it also sizes the protected processes, which the pass leaves out, and it keeps none of the history by which the pass ranks.
It is a line of its own, and not a field of the `processes` line, so that a reader of that line, which reads its fields in their order and its list to the line's end, reads it as before.
The `processes` line that follows an `hour` line where no hour scan of the hour finished comes from no scan and has no `scan` line.
The controller pod's guard writes `scan` lines too, under gVisor, though its launcher runs no census.

The launcher writes four lines of its own about the reports below, each behind the role's `<role>: ` prefix:

```text
<role>: launcher: memory guard: report dropped sequence=<n> pid=<pid> reason=32 reports already wait for a connection, the most a role keeps
<role>: launcher: memory guard: report dropped sequence=<n> pid=<pid> reason=this connection's acknowledgement carries no memory guard settings, so the daemon behind it may not know the report
<role>: launcher: memory guard: report dropped sequence=<n> pid=<pid> reason=this connection's acknowledgement carries no agentKills, so the daemon behind it may not know the report
<role>: launcher: memory guard: report unsent sequence=<n> pid=<pid> reason=<why>; the next connection carries it
```

**The report and the note.**
For each process of a role that it ends, except a warm-up process, the guard gives a report to that role's part of the launcher.
The launcher sends it to the daemon as one `launcher_memory_kill` frame on the role's connection:
the guard's own id, its count of kills, the pid, the process's name as its lines give it (`executable`, at most 256 bytes and no argument), the process's size, the reading, the counter and the limit.
A report of a role's agent carries the cause `guard-agent`, which the guard's other reports leave out.
The launcher sends a report only on a connection whose answer carried settings, since a daemon built before the guard closes a connection on a frame it does not know, and it drops a report waiting for any other connection with a line.
A report of a role's agent goes only on a connection whose own answer carried `agentKills` besides, which a daemon of the daemon API contract entry 20261203014205 or later sets on its answer to every issue pod's launcher, whatever `memory_guard` says, and on no controller pod's.
On any other connection the launcher drops it with a line and still sends the reports behind it, each report read against the connection that sends it, so one queued across a reconnect goes by the new connection's answer.
The guard ends a role's agent only where that role's own newest answer carried `agentKills`, so a launcher that meets a daemon of an earlier release ends no agent, and a launcher of an earlier release ignores the member.
Up to 32 reports wait while the role has no connection, and a 33rd drops the oldest with a line, or the next oldest while the oldest is being written.
A process of no role has its `ended` line and no report.

No warm-up-process kill sends a report or a note, whatever rule ended it.
The guard retains that suppression by PID and start time across decisions until the process exits, even through an unreadable scan.
A surviving orphan therefore sends no report after its leader ends, although it no longer has ranking priority.
Its `ended` line and kill count remain, so report sequence numbers can have gaps.

The daemon applies each report once, under the event id `memory-guard-kill:<guard>:<sequence>`, so a report sent twice tells the role once.
It credits the report to the issue, the role and the pod that the connection authenticated as, and never to anything the report says.

Valid reports with a receiver wait in the daemon's own queue, in receipt order for each launcher, while its other frames keep serving.
The queue keeps the original report and authenticated identity across connection closure, redial and replacement, for issue pods and the controller's pod alike.
Each receiver call has a 30-second bound; a failed call logs one warning naming the issue, pod, guard, sequence, pid, attempt number and error, then waits with capped backoff before another attempt.
Retries end on success, daemon shutdown or 24 hours from that report's arrival at the daemon, including time spent behind an earlier report, and shutdown or expiry cancels an in-flight call.
The report's own timestamp does not set this deadline.
Each report still pending at shutdown or expiry has one identified `pending kill report lost` warning with its last attempt number (0 if no receiver call began); the queue is in memory and does not survive a daemon restart.

Supervision cleanup joins the report workers and their loss warnings after cancelling the runtime, even if boot failed before observation started.
On the normal serving path, the daemon's existing outer stop budget bounds how long it waits for cleanup.
Early boot failures call cleanup synchronously, with no timeout on the join.

On a successful application, the daemon queues one message to that role's topic, `notifications.role.<role token>` (`memoryGuardNote`, `packages/daemon/internal/workflow/engine_memory.go`), with the sizes in binary units (`3.13 GiB`).
The message names the process as the lines do, by its executable's base name or its `comm`, escaped and cut, and prints no argument, since an argument may hold a credential that no masking rule names, and the role that started the process already has its arguments:

```text
The launcher's memory guard stopped one of your processes with SIGKILL because the pod was near its memory limit: `<name>` (pid <pid>) held <size> of anonymous memory while the pod's anonymous memory read <reading> of its <limit> limit. The pod's other processes and your session go on. Run heavy work where your deployment instructions say, not in this pod.
```

For a report of the cause `guard-agent` the note is `guardAgentKillNote`'s, and the daemon logs `workflow: the role whose agent the memory guard stopped is told why`:

```text
The launcher's memory guard stopped your agent with SIGKILL because the pod stayed near its memory limit: `<name>` (pid <pid>) held <size> of anonymous memory while the pod's anonymous memory read <reading> of its <limit> limit. Your agent had grown by the guard's floor (floor_percent of the limit) or more since the pod's memory first came near the limit, and ending your commands would not have freed that memory: they held too little of it, or none of them grew while the memory went on rising. Your turn ended with your agent, and so did every other process of your role. The daemon then starts the same session again and sends again any task that the turn was running. It counts each such exit of a role's process as a failed launch, and at the limit of failed launches it fails your claim instead. Run heavy work where your deployment instructions say, not in this pod.
```

That note does not say that the session goes on: the end of the agent ends the role's generation, which the daemon reads as the role's process gone (`died`, `packages/daemon/internal/supervise/machine.go`), and like the `kernel-protected` note of a microVM pod's agent it may reach nobody, since the daemon has the dead session's registration deleted before the same session starts again ("The report and the note" in [Memory in a microVM pod](memory-in-a-microvm-pod.md#memory-in-a-microvm-pod)).

A note can be lost in each of these cases, and in each the `ended` line stays in the container's log:

- The launcher dropped the report, with one of its lines above:
  32 reports already waited, or the connection's answer carried no settings, or, for a report of a role's agent, no `agentKills`.

- The launcher wrote the report, but the connection ended before the daemon read the frame:
  the launcher counts a report as sent once it is written, and does not send it again.
  A report the daemon already queued survives a closed or replaced connection.

- The daemon refused the report because it failed the frame's own checks or had no receiver for that pod kind:
  it warns, drops that report without retry and keeps the connection open.

- The report was still queued when its 24-hour arrival deadline or daemon shutdown ended retries:
  the daemon logs that report as lost, including its issue, pod, guard, sequence and pid.
  The launcher counted the report as sent once it was written, so it does not send it again.

- The workflow dropped the report, with a line in the daemon's log, because the daemon records no such issue.

- The role's session held no topic when the outbox row ran, so the message was not delivered:
  the outbox finishes the row with one log line (`roleMessage`, `packages/daemon/internal/daemon/outbox.go`).

**The process census.**
Beside the guard, an issue pod's launcher runs a census of the pod's processes (`memoryguard.Census`, `packages/daemon/internal/memoryguard/census.go`, dispatch://INFRA-9324).
The census ends nothing: it has no way to signal a process, and it changes no rule, order or threshold of the guard.
It runs under gVisor in an issue pod alone, on a goroutine of its own beside the guard's loop; the controller's pod and a microVM pod run none.
It takes a census when the launcher starts and then 2 seconds after each one ends, so a slow census is followed by its full rest and no census overlaps another.
Each census lists the pod's processes with the guard's own listing (`Scan`): of each process its `stat`, the first 4 KiB of its `cmdline`, and its `exe` and `ns/pid` links, and no `smaps` and no descriptor.
So it costs four small reads a process for each census: at 1,700 processes about 6,800 reads, which at the 0.025 to 0.044 ms median of a small read measured in gVisor ("What it reads", above) is an estimated 0.2 to 0.3 seconds on a CPU that the host does not throttle.
Each `census` line gives how long its census took, and the slowest census of the hour, so the lines measure that cost in the pod.
It shares the pod's CPU with the guard and the roles, and two things more with the guard.
The guard's lines and the census's go through one log writer, the launcher's, which holds its lock while it writes a line, so a census line being written can make a guard line wait for that one write, as a role's output already can.
And the classifier copies each role's running generation and the launcher's held processes under their locks at each census, as at each of the guard's scans, for as long as the copy takes.
The census queues its lines for a writer of its own, and its per-role rows never wait for room in that queue: where 64 lines already wait it drops a role's row and counts it.
After a panic it waits up to 1 second to queue its off line, which is best-effort, and when the launcher stops it waits up to 1 second more for its writer to write what it queued, leaving a writer still held in a write to end with the launcher's process.
Those waits bound the census's own join of its writer and nothing else: the guard and the launcher's other goroutines can still wait on the shared log writer, and a census in progress when the launcher stops is not cut short, so they give the launcher's stop no bound of 1 second.
It knows each process's role, and whether the guard protects it, by the guard's classifier ("What it protects, and why", above).

For each role it counts the role's processes, protected ones included, and finds the role's largest command tree.
A command tree's root is a process the guard may end whose parent is protected (a `role-init`, a shim, an agent or an Oh My Pi helper) or is not in the listing, and the tree is the root and its descendants that are not protected: the walk stops at each protected process, and an unprotected child of one roots a tree of its own.
So a command the agent ran roots a tree, `gopls` under Oh My Pi's LSP multiplexer roots its own, and an orphan that `role-init` adopted roots a tree of what it still runs, not of the command that left it.
A protected process counts in its role's count and roots no tree, and a tree is its root's role's.

`census` comes for a role at the role's first census of each UTC hour, and at each census where the role's `count` or its `largest_tree` passes the highest of that hour; no line comes while neither rose.
A census that took longer than its 2 second rest writes every role's line, whether or not anything rose, so an overrun shows in the log.
`window` is the start of that UTC hour, and `at` is the time the census started.
`role` is the classifier's role, and `-` for the processes of no role, the launcher's own among them; `no_role` is `yes` for those and `no` for every role, so a role named `none` or `-` and no role never share a series, as the `processes` line keeps them apart in its `no_role` and `roles` fields.
`count` is how many processes of the role the census listed, protected ones included.
`largest_tree` is how many processes the role's largest command tree holds, and `root_pid` and `root` name its root as the other lines name a process, by its executable's base name or its `comm`, never by an argument.
Of two equal trees the line names the one whose root has the lower pid, and a role with no tree writes `largest_tree=0 root_pid=0 root=""`.
`previous_count` and `previous_largest_tree` are the role's highs in the hour before this census, and `-` at the role's first census of the hour.
`elapsed` is how long this census took, from its start to the end of its counting, and `hour_max_elapsed` the longest a census of the UTC hour has taken so far, this one included: a running maximum through this census, not the hour's final one, since a later census slower than that but within its rest writes no line unless something rose.
Each is a Go duration rounded to the millisecond.
`dropped` is how many role lines (`census` rows) the census dropped since the last one it queued, because 64 lines already waited for its writer; the highs of a census whose line was dropped still count, so the next line's `previous_*` gives them.
`census unread` comes once when a census cannot list the processes, and not again until a listing reads; where the queue was full when it was due, the next census whose listing fails tries it again.
`census off` comes once when a census panics, and the launcher then takes no other census and goes on; where the queue is full it waits up to 1 second for room.
Both are best-effort: a writer held in a write can keep the queue full, and then they are lost.
A panic in the census's writer ends the writer alone: the census's lines wait in the queue until it is full, and each line after that is dropped.

These lines are there to size a later bound on processes, a ceiling for each role and one for each command tree, checked from this listing (dispatch://INFRA-9324/artifact/infra-9324-study-md).
No other line counts a command tree's processes, and the `roles` field of a `processes` line counts a role's processes only at the scans that memory highs start.
Read them with `kubectl logs <pod> -c roles | grep '^launcher: memory guard: census '`.

**What it does not do.**

- It does not end memory that Oh My Pi holds in its own process, its embedded shell engine's included, but by an issue pod's rule for a grown agent ("What it ends where it would give a rise up", above).
  An agent that grew by less than the floor since the stay's base scan, or that no scan of the stay read, is never ended, nor an agent whose role's answer carried no `agentKills`, and the controller pod's guard ends no agent.

- It does not free the pages of the pod's memory filesystems (tmpfs): `AnonPages` counts them and no kill frees them, so they show in a `stopped for this rise` line as `unheld`.

- It does not count a deleted file in `/dev/shm` that a process holds open by a descriptor and has not mapped shared.
  Its pages raise `Shmem` and `AnonPages`, no smaps line shows them, and of a process's descriptors the guard reads only those that hold a memfd, so that memory shows in a `stopped for this rise` line as `unheld`.

- It does not tell the pages of one held memfd from another's.
  Where a process holds a written memfd and an unwritten one, or two processes hold different ones, each counts up to the whole `Shmem` reading, so their sizes may together count the same pages more than once.
  The guard can then end a holder whose end frees less than its size said.

- It does not act again while memory it may not end holds the pod above the mark, or once the wait after a kill has passed with the reading not fallen, nothing it may end grown since that kill and, at a reading at or above the urgent share where it may end a process that is not new to the stay, no process of the three sets of the stay ("What it ends", above), but for an issue pod's agent rule and its steps after a give-up ("What it ends where it would give a rise up", above).
  When the processes it may end hold less than the floor, it writes `reason=nothing to end`; when a kill freed nothing and nothing it may end grew since it or, at such a reading, is of those sets, or what it may end holds less than the floor, `reason=not fallen`.
  Either way it ends nothing more until the reading has gone below the mark, or in an issue pod until a step 1% of the limit above the lowest reading since: a process that grows meanwhile by less than a step is not ended, nor at a step an agent that grew by less than the floor, and the kernel can still stop the sandbox before then.
  dispatch://INFRA-7466 accepts that risk for an agent, since ending one for a rise of 1% of the limit would end agents whose memory only moves up and down.
  A reading that keeps crossing the mark has at most one such line a minute, with the stops left out counted in `left_out`, and a crossing at which the processes it may end hold the floor is still acted on at once.

- It does not bound how many processes a role starts.
  No kernel mechanism bounds one role in a gVisor pod: every role runs as the launcher's uid, the launcher cannot make a cgroup for each role, and `oom_score_adj` does nothing under gVisor (dispatch://INFRA-9324/artifact/infra-9324-study-md).
  The process census ("The process census", above) counts each role's processes and command trees and ends nothing.
  On 2026-12-19 a fan-out of lazy git fetches in INFRA-8499's pod took the implementer from 471 processes at 23:13:00Z to 1,686 at 23:18:55Z; the guard ended one process, wrote nothing for about 2.5 minutes, and the kernel ended the `roles` container at 23:21:42Z.
  The study on dispatch://INFRA-9324 infers that each of the guard's passes over every process's `smaps` took tens of seconds at that count.

- It does not stop a fill faster than its margin.
  A rise faster than 11 GiB a second can also pass the band in one wait below it, and then the guard chooses with no size from the band ("The wait between two readings", above).
  Between the mark and the point where the kernel stops the sandbox, measured at 95.5% to 99.4% of the limit in the tester's result at `bebc420b` and as low as 95.4% in an earlier run (above), the guard must take a reading at or above the mark and end the process.
  A process that crosses that margin before the guard's kill is not stopped in time: the container ends `OOMKilled` and every role's turn ends with it, as before the guard.
  Where several processes cross it together, the guard ends one of them a reading below the urgent share, and at or above it every one that grew over the window, or, after a kill, grew since that kill, or is of the three sets of the stay at that reading on the condition "What it ends" above states for them ("After a kill: the rise rule", above), so near the limit a burst of growers costs one reading and not one each.
  That time is one interval and the band reading's scan before the reading at the mark, with, where none of the processes the band found grew or where the reading is late or at or above the urgent share, the `smaps` of those it reads again, with the `exe` link and arguments of those the band read running their parent's program, and, where those show no growth or the reading is late or at or above the urgent share, one listing of the processes, the files of the newest of those started since the band's last reading and the `smaps` of the forks new to the stay that ranked at nothing at their band read, and, where the band held no size, that reading's own scan before its kill.
  Of those reads at the mark, the `smaps` read again with the programs read again, the new processes' files and their `smaps` stop after the read in hand once half an interval from the reading at the mark has passed; past it the guard reads only the first `smaps` read again and, where it has read none yet that it may end and that holds memory of its own, processes new to the stay, one at a time, in the order of those reads, each group the newest first, up to one interval from the reading at the mark once it has read any ("What it ends", above).
  The listing of the processes has no bound of its own, and the guard skips it once the half interval has passed with such a process read, and at a late reading below the urgent share also where a process the band found has grown by the floor or more; a stall of the throttled pod's CPU that delays one of those reads, or a search for processes started since the band's last reading, can still put the first kill past one interval, though within two.
  In INFRA's controller pod on 2026-12-27, with 139 processes started since and four busy loops on its 2 CPUs, that listing with the reads of the first such process took 1.0 ms at the median and 1.9 ms at the most in seven runs, where a read of `/proc/meminfo` took 199 ms and a pass over every process's `smaps` 290 ms at the median.
  At or above the urgent share, where the processes it may end hold one that is not new to the stay, the guard reads on after the first kill through the processes new to the stay that those reads did not reach, up to one interval from the reading at the mark, and ends each with memory of its own or grown since the stay's first kill as it reads it ("What it ends", above): those reads come after the first kill and do not delay it.
  After a kill, at or above the urgent share, the guard ends each process it read at the reading before that grew since that kill as it reads it again, before it lists the processes, so the time it takes to read the others does not delay those kills ("After a kill: the rise rule", above).
  A reading can also come late: in one gVisor test run at 8 GiB, of shared anonymous growth on 2026-11-14 (the tester's at `8c24499c`), the longest gap between two readings was 1082 ms, where the longest gap of any growth run was 115.8 ms in the tester's result at `bebc420b` and 228.9 ms in the implementer's result at that head;
  the kill still came at 85.23% of the limit, below every kill point measured in those results (95.4% and above).

- It does not bound the reads of its sizes by what a process holds.
  Each reading in the band, at or above the mark and after a kill walks the descriptors of every process the guard may end, to find the memfds they hold, at about 12.5 µs a descriptor in a gVisor pod (measured on 2026-11-14), so a process holding 20,000 descriptors adds about 250 ms to each of those readings.
  At the first reading at or above the mark that walk comes after the kill where the band's sizes chose the process, since the `smaps` it reads again there add the memfds the band counted, and a process started since the band's last reading is read with no descriptor, but the band reading's walk before it still delays that reading.
  It reads each such process's `smaps` whole as well, and under gVisor `vm.max_map_count` reads 2147483647, so the kernel's mapping limit does not bound that read either.
  What it does bound is a process's arguments: it reads at most their first 4 KiB, more than the rules of "What it protects, and why" read of them, and prints none of them; it reads a list whole only to tell a fork that runs its parent's program, where both lists' first 4 KiB are equal and one was cut there.

- It does not end a process it cannot read, and under gVisor three kinds of process read so.
  A process counts unread where its `stat`, `exe`, `ns/pid` or `smaps` does not read, or where a kill of it failed ("What it ends", above); the guard never ends one, since it cannot tell what the process is or rank it, and a `stopped for this rise` line names it in `unread_processes`.
  INFRA-3531's implementer measured the three kinds under gVisor on 2026-11-17, in a Job at `8f4ff73f` whose PID 1 ran as uid 1000 with the launcher's two nested role namespaces (dispatch://INFRA-3531/artifact/unread-probe-8f4ff73f-2026-11-17-tar-gz).
  The first is a process whose main thread has exited while another thread holds its memory.
  Its `stat` reads `Z` with `Threads: 2` in its `status`, so the guard does not take it for an exited process; its `exe` and `ns/pid` answer `EACCES`, and its `smaps` reads no anonymous memory while it holds 256 MiB.
  Its live thread's `/proc/<tid>` would read it whole, but nothing the guard can read names that thread: no entry of the main thread's holds the thread's id, `/proc` lists no thread, and the listing of its `task/` answers `ENOENT`, so the guard does not read it.
  The second is a process that is not dumpable (`PR_SET_DUMPABLE` 0) in the container's own user namespace, outside the role namespaces, such as what a `kubectl exec` shell runs.
  Its `exe` and `smaps` answer `EACCES`, because the launcher runs unprivileged and holds no `CAP_SYS_PTRACE` there; the same process inside a role's namespaces reads, because the launcher owns them.
  The third is a process being killed, for a few milliseconds (0.2 to 5.5 ms measured) before its `stat` reads `Z`.
  The first two hold memory that a `stopped for this rise` line counts in no sum but `unheld`.
  A survey of the guard's lines in 784 pod logs of the `legion` namespace on 2026-11-17 found 11 `unread` lines in 8 pods, none naming a process the guard had ended, and every stop after them read `unread=0`.
