# The deployment's capability report

`packages/daemon/internal/capabilities` is the one list of what a Legion worker can do (every
worker is a full agent), 22 rows, each checked at one site.
The image rows (`eval-js`, `eval-python`, `browser`, `lsp`, `codegraph`, `skills`, `toolchain`, `claude-code`) are `legion probe-image`'s ([The image is probed before it publishes](the-image-is-probed-before-it-publishes.md#the-image-is-probed-before-it-publishes)), `present` once the probe passed;
the live rows (`subagents`, `web-search`, `mcp`, `repository-extensions`, `dispatch-envoy-tools`, `github`) are measured by each claimed session while it runs, inside its own Oh My Pi, and reported on a `claims/ready` of its own, and the daemon renders each from what its live sessions reported (LEGION-663, INFRA-927;
the paragraphs after the deployment rows);
the withheld rows carry the decision that keeps them from every worker (`network`:
dispatch://LEGION-5, the pod is the boundary, except a workload a role starts where its deployment's cluster admits it and the Service fronting it ([Running a workload in the cluster from a role](running-a-workload-in-the-cluster-from-a-role.md#running-a-workload-in-the-cluster-from-a-role));
`operator-setup`: dispatch://LEGION-200, Legion owns its dependencies;
`production-identities`: dispatch://LEGION-551 and dispatch://LEGION-205);
and the five deployment rows are the daemon's to measure, from its own configuration, its own boot and its repository caches' health, since neither the image probe nor a session's own check can show them:

- `secrets`: `runtime.kubernetes.agent_secrets` is configured and the daemon's broker token login is `issued`.
  Under tmux it is open unless decided: no process is enrolled with the broker.

- `model-fallback`: the pod's Oh My Pi has `retry.modelFallback` true, as the probe's OK line's `model-fallback` mark reports it;
  under tmux the plugin gate reads the host's Oh My Pi once the gate has passed.
  The example overlay turns it on ([Operator configuration](operator-configuration.md#operator-configuration)).
  The mark reads `unread` when the probe could not read `retry.modelFallback` under the pod's Oh My Pi settings (the probe pod's log says why), and the daemon's report shows the row open.

- `resource-limits`: the issue pod — and the controller's pod, under `controller: daemon` — reserves CPU and memory (`config.Reservation.Reserved`:
  `runtime.kubernetes.resources.issue` and `.controller` or the daemon's default, a limit with a request no greater than it, [Issue sizing](issue-sizing-one-reservation-per-pod.md#issue-sizing-one-reservation-per-pod)), which a loaded Kubernetes configuration always satisfies;
  open, the detail would read `no CPU and memory requests and limits under
  runtime.kubernetes.resources for <pods>`.
  Present, it says each pod's QoS class: `every pod has
  CPU and memory requests and limits under runtime.kubernetes.resources, each request equal to its
  limit, so every pod is Guaranteed`, or `every pod has CPU and memory requests and limits under
  runtime.kubernetes.resources; Burstable (a request below the limit): <pods>; every other pod is
  Guaranteed`, `<pods>` being `the issue pod`, `the controller's pod`, or `the issue pod and the
  controller's pod`, so `legion state --json` shows which pods reserve less than they may use.
  Under tmux it is open unless decided: a pane has no requests or limits.

- `pool-capacity`: the cluster's nodes had room for the image probe pod's own 500m / 1Gi reservation at boot — the probe pod scheduled at its first attempt.
  While it did not (`stuck`, `internal/runtime/sandbox/probe.go`:
  the pod `Pending` with `PodScheduled=False Unschedulable` for longer than `worker_boot_timeout_seconds`), the daemon stays up and retries without exiting ([Issue sizing](issue-sizing-one-reservation-per-pod.md#issue-sizing-one-reservation-per-pod), "The bound"), and once the probe passes the row is open, saying how many attempts waited and the scheduler's last reason (`the image
  probe pod was Unschedulable <n> time(s) at boot before it scheduled: <reason>; the pool had no
  room for its 500m / 1Gi reservation`), unless `capabilities.decided.pool-capacity` names a reason.
  The daemon measures it from the probe's own run (`bootprobe.ImageReport.CapacityWaits`), so `legion config check` never prints it.
  Under tmux it is present: no probe pod runs.

- `repository-cache-room`: no repository cache reports a failure for lack of space on its volume.
  The daemon measures it from each cache's last `/healthz` answer ([The repository cache](the-repository-cache.md#the-repository-cache)), which the daemon reads every minute, so the row's `source` is `caches` and `legion config check` never prints it.
  The row is open while the last answer of a cache carries `fetchOutOfSpaceAt` or `repackOutOfSpaceAt`, unless `capabilities.decided.repository-cache-room` names a reason.
  The open detail names each such cache: its repository, its volume's size, its claim, the bytes available, its clone's bytes, and each step that failed with the time of that failure.
  Then it gives the remedy, for example `1 of 3 repository caches ran out of room: acme/widgets on a 20.0 GiB volume (claim cache-legion-acme-cache-acme-widgets-1234abcd) with 0.1 GiB available, its clone 19.4 GiB; its repack failed for lack of space at 2026-11-19T02:15:33Z. Room comes from growing the cache's claim in place and raising runtime.kubernetes.repository_cache.volume`.
  Sizes are in GiB with one decimal, and times are in RFC 3339 UTC.
  Where the cache could not read its volume, the detail says `on a volume (claim <claim>) whose room it could not read (<error>)` in place of the figures.
  The present detail counts the caches, for example `no repository cache reports a failure for lack of space (3 caches read, 1 sends no room figures, 1 unread)`.
  A cache on an older worker image sends no room figures, and a cache that is not Ready or whose read failed is unread.
  Neither of the two opens the row.
  A cache of a repository the cache set no longer names counts like any other cache until the daemon deletes it.
  Under tmux the row is present (`the tmux runtime runs no repository cache`), and so is a Kubernetes deployment that runs no cache (`no repository cache is running`).
  "Room on the cache's volume" in [The repository cache](the-repository-cache.md#the-repository-cache) gives the remedy and the standard signals.

A deployment row is `present` when the deployment satisfies it, `decided` when `legion.yaml`'s `capabilities.decided.<name>: "<reason>"` records a decision on it (the report shows the reason in the gap's place;
a decision on a satisfied row is moot and the row reads present), and `open` otherwise, carrying the line that records one.
A name that is not one of the five is refused at load naming them; a blank reason too.

A live row is measured by each claimed session while it runs.
The Legion extension measures the six inside Oh My Pi (`packages/pi-legion/src/capability-report.ts`) on a 5 s interval of its own, beside the session's activity interval (`CAPABILITY_TICK_MS`), under the rule in `packages/pi-legion/src/capability-schedule.ts`: at a tick at which it is idle and no measurement of its own is running, first at the sixth tick for the architect and one tick later for each following role of `LEGION_ROLES` (the merger's is the eleventh, 55 s), and at the twelfth (60 s) for a role outside `LEGION_ROLES`, such as a role an issue's plan defines, so the six roles of `LEGION_ROLES` in one pod start their attempts on different ticks and the other roles in it share their first tick;
each role counts those ticks from its own interval, which starts at its own boot, and a role busy at its due tick measures at its first idle tick instead, so the offset spreads the first attempts rather than keeping two roles' measurements from ever overlapping;
it sends each report on a `claims/ready` of its own (`capabilities`:
`measuredAt`, `elapsedMs` and `rows[{name, ok, detail}]`), each check within 8 s and the whole report within 10 s, the budgets unchanged.
A measurement whose rows are not all present, a report the daemon refuses and a call that fails are each followed by another attempt five ticks later, for at most three measurements in the life of the process;
a session whose accepted report had every row present measures no more, and a report measured while a turn starts is held and sent at the next idle tick.
So a role's rows read `unchecked` from its ready until its first idle measurement (30 s to 55 s for a role of `LEGION_ROLES` that is not prompted, 60 s for another role that is not prompted, and until the first idle tick after its turn for one that is), where before this change a check that lost the boot race read `open` for the session's life (INFRA-927).
A check that fails, throws or runs past its budget is a failing row carrying the reason, never a stopped session, and the daemon normalises what arrives (a live row the session left out reads `not
reported by this session`, a name the table has no live row for is dropped, a detail is one line with every credential it quotes redacted, cut at 1024 bytes) and never refuses a ready for what it reports.
The state route requires a valid daemon credential.
The extension still cleans each detail before it sends the report, and the daemon cleans each report it reads from the store at boot.
The cleaning covers the fixed list of shapes in `packages/contracts/fixtures/capability-redaction.json` and nothing else:
after a `Bearer` or an API-key label the word up to the next whitespace or quote is masked, whatever its shape, except a trailing run of backslashes, closing brackets and `,;:.!?`, which stays outside the word where only whitespace, a quote or the line's end follows it;
such a run that any other character follows is masked with the word;
a secret that no named pattern marks, such as a positional argument (`mysql -p hunter2`, `curl -u user:pw`), is not masked.
A boot's ready and the ready after a regained Envoy role carry no report at all, and the controller measures nothing and sends none.
Each row's check, and the fact a passing one reports:

- `subagents`: `pi.agents` is exposed, the `task` tool is registered, and every agent the registration's `promptAgents` names (the task agents the role's prompts dispatch) is resolved by `discoverAgents` in the workspace and none is in `task.disabledAgents` — `task resolves <n>
  agents, every one the prompts dispatch`.

- `web-search`: `web_search` is registered and one `runSearchQuery` for `jujutsu version control` is answered by a provider
  — `web_search registered; provider <name> answered in <n> ms`.

- `mcp`: every server the workspace's `.mcp.json` or `.omp/mcp.json` or the Oh My Pi profile configures is connected, measured through a second, short-lived client per server that the check disconnects (the session's own clients are the host's), so a server that admits one client reads open with its error; a server configured `lazy: true`, which Oh My Pi connects only at its first tool call, passes unconnected while Oh My Pi has recorded no error for it, and one with a recorded error fails the row as a server that is not connected does
  — `connected: <name> (<config file>), …`, then `; lazy: <name> (<config file>), …` for the lazy servers not connected (`lazy: <name> (<config file>), …` alone when no server is connected), or `no MCP server configured`.

- `repository-extensions`: every `.omp/extensions/` module, `.omp/skills/*/SKILL.md` and `.claude/skills/*/SKILL.md` the workspace carries is among what Oh My Pi discovers
  — `discovered: <paths>`, or `the repository carries no .omp/extensions, .omp/skills or
  .claude/skills`.

- `dispatch-envoy-tools`: the eleven Envoy tools (the ten `envoy_*` tools and `slack_post`) are registered and `dispatch read --issue <issue>` answers, which is why the row's summary reads "reaches Dispatch through the `dispatch` command and Envoy through the pi-envoy tools" — `11
  Envoy tools registered; dispatch read <issue> answered from <path>`.

- `github`: `gh api graphql -f query='{ viewer { login } }'` answers the role's App login under the role's token file (REST `GET /user` is not a call an App installation token may make, so the row never reads it), and runs from `/`, a directory that is no git repository, so a workspace whose remotes name two owners (a fork checkout) cannot turn the row into the `legion gh` wrapper's refusal — `gh viewer login: <login>`.
  The row hands `legion gh` a step file in a directory of mode 0700 of its own (`LEGION_GH_STEP_FILE`), where `legion gh` writes the step it is in as each starts (`config`, `help`, `check`, `visibility`, `rules`, then `gh`), and its own deadline (`LEGION_GH_DEADLINE`, in Unix milliseconds), so the leak guard waits for no rate-limit reset the row would not see.
  A call still running at the row's 8 s, or failing at or after it, reads `did not finish within 8 s; at <step>, <ms> ms after legion gh started`, the step from that file, or `did not finish within 8 s; legion gh wrote no step` where the file holds no step.
  Under a cooperative budget, `legion gh` refuses a local routing or configuration read that would start after that deadline with exit 2, but waits for one already running and keeps the final gh child's own exit status.
  The leak guard's children and its private-name GraphQL lookup still run under cancellable bounds and can be stopped by the budget.
  The budget does not bound journal settlement (10 s), cache finalization (5 s), `close()` waiting for relay children, or a TLS probe's own bound.

  - A call whose real gh, or whose leak guard's own gh read, meets Go's `net/http: TLS handshake timeout` writes one more line on `legion gh`'s standard error, at that moment, or for the leak guard's own gh read once the call is over, and in that pod, and `agent-secrets` and `legion`'s own HTTP clients (named at the end of this item) write the same line for theirs:
    `<client>: tls handshake timeout recorded: host=<host> event=<event> go_dns_s=… go_connect_s=… go_tls_start_s=… go_tls_done_s=… go_tls_version=… go_tls_curve=… go_error="…" curl_namelookup_s=… curl_connect_s=… curl_appconnect_s=… curl_total_s=… curl_exit=… proc_user_s=… proc_sys_s=… [child_user_s=… child_sys_s=…] cpu_quota_us=… cpu_period_us=… cpu_usage_s=… pids=… bound_s=… at=<RFC 3339 UTC>`, where `<client>` is `legion-gh`, `agent-secrets` or `legion`.
    `<event>` is `handshake_timeout` for Go's own timeout, the only event `agent-secrets` and `legion`'s HTTP clients write.
    `legion gh` and `legion leak-check pre-push` also write the line, with `guard_bound`, where the leak guard's own 8 s bound stops its gh read before GitHub sent any answer (gh printed no HTTP status line): the real gh prints its timeout only when net/http's 10 s handshake timeout runs out, so the guard, which then reads the visibility with `curl`, stops gh before gh can print it.
    A gh read that the guard's bound stops after GitHub's status line, or that the caller's own deadline, a signal or a cancel stops, writes no line, and neither does one stopped by a bound the caller's deadline made shorter than 8 s (that deadline less 5 s, kept for `curl`), such as the `github` row's: its read goes on to `curl` as before, since a few seconds is a time a busy CPU alone can take.
    It names the host and port alone, never a path, query, header or token.
    `legion gh` reads gh's line off gh's standard error, which it passes on whole as gh writes it; where its own standard error is a terminal, it leaves that terminal to gh and records nothing of gh's.
    Its `go_` figures are a fresh Go handshake to that host, each the moment a phase ended from the record's start, and its `curl_` figures one `curl` handshake to it, run with no credential of the call and, of the environment, only `PATH`, `HOME`, `TMPDIR` and the proxy variables that carry no password; each probe is bounded at 5 s, so a record adds at most about 6 s to the call it follows, and the line is at most 2048 bytes.
    Its CPU figures are the process's own user and system time, the real gh's beside them for a call's real gh alone, and the cgroup's CPU quota, period and usage and its process count (cgroup v1 or v2), since `/proc/loadavg` reads zeros under gVisor; a figure that could not be read is `-`.
    It is written at most once a minute for each client on a machine (a stamp in `legion-tls-timeout` under `$TMPDIR`, else `/tmp`; a record that finds its lock held writes nothing, at once), and it changes neither the call's error or exit status nor what the leak guard allows.
    A record of the leak guard's own gh read can follow a call or a push that succeeded, since that read goes on to `curl` after either event; it is written once the call is over, so the guard's curl and `ls-remote` reads wait for no probe.
    A role's command's standard error stays in the role's transcript, where the agent that ran the command reads it, and does not reach Cloud Logging, which holds a roles container's launcher and worker shim lines alone; the launcher's own records, those of its token exchanges, are among them.

  - The HTTP clients that write the line: `agent-secrets`' calls to the broker, trades, sign-in and machine identity exchanges, and its read of Google's userinfo endpoint for `--owner me`; the daemon's GitHub REST client and its agent-secrets login; the trades at the secrets broker that the daemon and `legion controller start` make, with their machine identity's exchanges; the launcher's and the session proxy's token exchanges; workspace-init's downloads from the repository cache's bucket; the CLI's reads of the daemon's API; and the Claude bridge's turn reports.

The daemon renders a live row from its live sessions' reports.
A live session is a claim that is ready, working or idle whose report came from its current process (the report's `incarnation` is the claim's locator's), so a claim relaunched or stopped since its session reported keeps no row open until the new process reports.
The row is `present` when no live session fails it and at least one proved it, its detail `proved by <N> live session(s); latest pod
<sandbox>/<container> (<role>, <issue>) measured <RFC 3339 time>: <fact>` (the latest measurement;
`pane <window>:<pane>` in place of the pod under tmux);
`open` when any live session fails it, its detail naming each failing session as `pod <sandbox>/<container> (<role>, <issue>):
<fact>`, `; `-joined, the first three then ` +N more`, and carrying no `configLine` — no `capabilities.decided` line exists for a live row, since a session's failing check is a fact to fix (the operator's, or the issue's architect's), not a deployment decision, and `legion config check` says nothing of live rows;
and `unchecked` before any live session has reported, its detail `no session has reported yet (<decision>): <summary>`, where the decision is the issue whose check proves the row (`repository-extensions`:
dispatch://LEGION-629; `github`: dispatch://LEGION-631; the other four: dispatch://LEGION-663).
A process measures at most three times.
So a session whose three measurements all fell in a Dispatch, GitHub or search-provider outage reads open until its next boot.

The report appears in four places.
The daemon's log: at each ready that carries a report, one `capabilities: session reported` line (`claim`, `role`, `issue`, `locator`, `incarnation`, `elapsedMs` and the `rows` as JSON) and one `capability <name> is open: <fact>` warning per row the session's check failed, the session in the same attributes;
and one warning per open row at boot and again at the first controller tick after the set of open rows changed (the tick asks only when it wakes the controller
— one registered, no tick pending — and the broker login reaching `issued` and a live session's report of a row its check failed are the changes a running daemon sees), as `capability <name> is open: <detail>; to record a decision, add to legion.yaml:
capabilities.decided.<name>: "<reason>"` on a deployment row and `capability <name> is open: pod
<sandbox>/<container> (<role>, <issue>): <fact>` — the row's rendered detail — on a live one.
`legion state --json`: under `capabilities` every row as `{name, status, detail, decision?,
configLine?, source?}`, `status` one of `present`, `unchecked`, `withheld`, `decided` or `open` (daemon API contract 16 added the list, contract 21 dropped `live` from it and contract 25 dropped `installed`, which nothing has emitted since LEGION-629;
the image rows are `present` once the probe passed and `unchecked` before it or under tmux), `source` (`configuration` or `boot`, contract
25, and `caches`, contract 213) on a deployment row alone — what legion.yaml alone decides, what boot measured, or what the repository caches' last health reads said of their room
— never on a live row, and under each claim's `capabilities` (`issues.<KEY>.claims.<token>.claim`,
`issues.<KEY>.architect` or `issues.<KEY>.workers.<role>.claim`) that claim's latest report
— `measuredAt`, `incarnation`, `ok` (the names its checks passed) and `open[{name, detail}]` — whatever process sent it;
compare its `incarnation` with the claim's `locator.incarnation` to tell the running process's report from a predecessor's.
A plugin from contract 25 to 212 accepts only `configuration` or `boot` as a `source`, and refuses the whole state for any other word.
So a caller below contract 213 is served each row whose `source` is `caches` without its `source`, with every other field of the row (`withoutUnadmittedCapabilitySources` in `internal/api/shaping.go`), where a value follows the contract the caller states in `Legion-Plugin-Contract`, else the lowest contract its pod's claims record.
The controller's `tick` notice, whose `openCapabilities` names the open rows, live rows beside the deployment gaps, so the day's report names each (the controller's role prompt).
And `legion config check`, which prints after its OK line the rows the file alone leaves open.
Nothing refuses to start over a gap: a daemon that would not run its pods would itself keep workers from working, so a deployment gap is the operator's to close or to decide, by name and with the reason, and a live gap is the session's environment to fix.
The example `legion.yaml` (`deploy/kubernetes/daemon/legion.yaml.example`) leaves its `resources` block commented out, so the daemon's defaults reserve CPU and memory for every role, and decides `secrets`.
