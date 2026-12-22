# One session load at a time in an issue pod

An issue pod's roles share one memory limit, and an Oh My Pi process that resumes a long session peaks at about 3.6 to 4.3 GiB for some tens of seconds while it loads, then falls to about 1.2 to 1.5 GiB.
Two such loads at once can pass an 8 GiB pod's limit, where the memory guard finds no command to end, since every byte is in agents' own processes, and can end a loading agent only where it grew by the floor since the stay's base scan, which costs that role its turn ([The memory guard in an issue pod](the-memory-guard-in-an-issue-pod.md#the-memory-guard-in-an-issue-pod)); otherwise the kernel stops the whole pod.
So the daemon starts the roles of one issue pod one at a time (`PodStarts`, `internal/supervise/podstart.go`):
a role's process starts only when no other role of that pod is loading its session and no role ahead of it waits.

- **Waiting** runs from the moment the daemon asks for a role's start into the pod until its process starts, its launch fails, or its claim is suspended or retired.
  The wait sits in the daemon's own start path, before the runtime is called, and not in the pod's launch turn, which a suspension and a release take too and which never waits for a load.
  A waiting launch is parked on its claim, written as launching with no process, as a launch the wake pacing holds over no process is, so nothing that reads or stops the claim waits for it, and the outbox row that asked for the start is done.
  A launch that replaces a running process, as a relaunch after a stall or onto a new plugin does, stops that process before it parks, so the old process neither runs nor holds memory while the other role loads.
  A suspension, a release, a close or a retirement of a waiting role, or a pause's stop of it, ends its wait at once, and its process is never started.
  A waiting start that the gate lets through while the project is paused starts no process either: the pause holds its launch and stops the role for the pause, owed a launch at the resume, as it holds every launch asked during a pause, and the next role's start goes on.

- **Loading** runs from the role's process start until 30 seconds after the agent registers, or until its launch fails, its process ends, or its claim is suspended or retired.
  The registration alone is too early: the plugin registers inside Oh My Pi's `session_start`, and in two resumes read every half second in an issue pod, of a 4.7 MB and a 75 MB transcript, the process's memory went on rising after it and peaked 6.7 and 16.4 seconds later.
  The daemon keeps the 30 seconds itself.

- **The bound** is two minutes from the start of the load of the role waited for, and it holds only until that role's agent registers:
  a load whose agent has not registered by then lets the next role start all the same, and that start's line says so;
  a load whose agent has registered ends 30 seconds after the registration, however late it came, since a load that registers late is the one whose peak is late.

- **The order:**
  The first start to reach an empty gate starts at once, regardless of its role or what raised it.
  Among starts waiting behind a load, the earliest start raised by a request goes first. A task, a message or an operator's start can raise that request. The other starts then follow in the order they were requested.
  If no request has led the queue and no start raised by a request is waiting, the role working the issue's current phase goes first among waiting starts. This includes a roles container restart, a pod replacement in an update round, and the boot of claims that a project release stopped.
  No role takes first place for the phase in `admitted` or `accepting`. The remaining built-in roles start in the order architect, planner, implementer, tester, reviewer, merger. All other agents, including those in roles the issue's plan defines, start in the order their starts were requested.

The rule holds under `runtime: kubernetes` for every role of an issue pod, whatever starts it: a fresh session, a resume, an operator's start, a start the wake pacing exempts, and with or without a wake pace.
The controller's own pod is not an issue pod and never waits.

Each process start into an issue pod logs `supervise: started a role's process in its issue pod` with its claim, `pod` and `generation`;
a start that waited also names `waitedFor`, `waited` and `waitEndedBy`
(`load end`, `failed launch`, `process end`, `suspension`, `retirement` or `bound`).
Each load's end logs `supervise: a role's session load in its issue pod ended` with its claim, `pod`, `generation`, `loaded` (from the process start) and `endedBy`
(`registration`, the same end the next start names `load end`, or `process end`, `suspension` or `retirement`);
a load whose agent registered also carries `registered`, the time from the process start to the registration, and a load the bound released carries `releasedByBound=true`.
