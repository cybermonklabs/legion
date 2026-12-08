# Notes for the tool fallback proof's steps

The derivations and the history of `.github/workflows/ci-job-tool-fallback.yaml`, which points
into this file. Each `# why:` line of that workflow names the section below that holds the
derivation or the record its step, its job or its key rests on, and the sections stand in the
order their comment blocks stood in the workflow file. A value's own arithmetic stays beside the
value, and a comment inside a `run:` body stays beside its command, in the script that body is
now in.
In the text moved here, "this file" refers to the workflow,
`.github/workflows/ci-job-tool-fallback.yaml`.

## The steps of ci.yaml's tool-fallback job, in a file of their own

The steps of `.github/workflows/ci.yaml#tool-fallback` job, in a file of its own.
ci.yaml's job of the same id calls this file, and that caller keeps `needs: [changes, ci-images]`
and the whole `if:` that decides whether these steps run, so this file carries no `if:` of its
own. The notes on that job,
.github/ci-notes/ci.md#the-tool-fallback-proof-what-it-drives-what-it-only-reasons-about-and-how-to-read-it-when-it-is-red,
say what the proof is and why it is permanent.

The split is for the filters. The tool_fallback filter names this file beside ci.yaml, so a
change to these steps selects this job alone, where a change to ci.yaml selects every job.

The job id here is the one ci.yaml calls this file under, and it has to stay: a composite
action reads `github.job` as the id of the job that called it, and .github/actions/setup-bun
passes no-cache for every job whose id starts with `tool-fallback`, which is what keeps every
case of this job a reading of an install rather than of the Actions cache.

## The job's budget, and the bound every install step carries

The budget, added up from the slowest run this job can have, the way the
tool-fallback-arm job of .github/workflows/ci-job-tool-fallback-arm.yaml adds up its own:
the job's set-up, the two checkouts, the runner's download of the actions and, on a merge group,
the step that finds the base for the second checkout (1), the two
steps that read the package and the manifest, and `stage`, which fetches the tool payloads over
the real sources while the network is whole and so keeps the pinned ladder (2), the
jj-primary case, which runs before the fault (1), the fault and its two probes, the second
before the cold bootstrap of ORAS, whose two requests each are bounded at 15 s (1), the one case
that keeps the ladder, the head's own
`install-crane`, which measured 64 s and which `--retry-max-time 60` bounds at a minute in
which a new attempt may start plus one last attempt of the row's `max_time` of 60 s (2),
the other steps whose primary the fault or a dead port holds, each now about a second
because the stand-in shortens them: job 129874475871 made 65 fetches through the stand-in,
and 29 of them were shortened — 19 of github.com, 9 of the dead address and 1 of
get.pulumi.com behind the base-pulumi control's dead proxy. The other 36 kept the pinned
ladder: the kept case's own fetch at 63 s, the probe's reserved control name, and the
honest fetches of the package, npm, PyPI, get.pulumi.com and the local origin, none of
which took more than a second (1), the bytes the installs and the thirty cases move,
over npm, PyPI, get.pulumi.com, the package and loopback, the two 107 MB Bun tarballs
and two reads of mise's 205 MB binary among them (4), the readings, the `ladder-report`
step, the stop-fault step and the report (1), the three install-jj steps that meet the
fault with no mise in place — base-jj, the head's own and jj-second-source — each of which
carries `jdx/mise-action`'s six attempts at github.com before .github/actions/install-mise's
fallback reads mise's copy: the fault refuses each attempt at once, the action's back-off
between them is at most 2 + 4 + 8 + 16 + 30 = 60 s (`download-retry.ts` at the action's pin),
and the stand-in shortens none of it, since the action's curl carries no `--retry` for the
stand-in's bound to cut, so 66 s at most each and 198 s for the three (4), and mise's own
attempts at the golangci-lint, ShellCheck, Conftest, ORAS and jv release assets, which the
stand-in shortens neither, since mise fetches with a client of its own (3). The earlier two
tools took 8.0 s and 7.6 s behind a refused connection at mise 2026.12.4, including the lock's
`url_api`, which install-mise sends to a closed port. The budget allows about 8 s per tool
install under the fault: five in the head's own install-mise, five controls, five
second-source cases and the cold bootstrap of ORAS, or 128 s, plus about 3 s in each of the five
primary checksum cases, or about 143 s. That rounds up to three minutes.
The pre-matrix sum was 20 minutes under its healthy-network staging assumption.
The 29-minute limit then left nine minutes over that estimate, not over the final matrix.
The current transfer inventory and the different arm sizing assumption are stated below.
A selected job cut off at its limit reports `cancelled` and fails ci-ok.
The first item's minute holds the base step. The set-up and the two checkouts take about 13 s.
The base step's fetch, the first pass of edited-migrations-base.sh's, took 9 s to 20 s where the
changes and text-checks jobs ran that pass on dispatches of four branches, the slowest in
text-checks, whose checkout restores no cache of `.git`, as this job's restores none. A merge
group's base needs that one pass, since the group is a few commits above main, so the item's work
takes about half a minute. The step's own bound is one minute, three times the slowest pass, and a
fetch that bound ends fails the step and the job there, rather than run on into the job's limit.
This budget replaces 65 minutes with a limit of 75, and 45 of those 65 were the twenty-one
steps whose primary the fault holds, allowed at 126 s each. That 126 s is what a negative
control costs, because it drives two ladders; the other fourteen of those steps drive one
and cost about 64 s, so the old allowance was about twice what two thirds of them could
cost. What one ladder costs, and how it is derived, is in the comment above ci_tools_curl
of .github/scripts/ci-tools.sh.
What the change did: job 129743677408 ran 1,994 s and job 129885098900 ran 284 s, and the
one case that still drives the real ladder measured 63 s inside it.

THIS CHANGE ADDS TEN STEPS TO THAT SUM, AND NINE OF THEM COST NOTHING A READER WOULD
NOTICE: eight marks, one before each install with nowhere to go, each a single `echo`
which measured 0 s in jobs 130015112773, 129940828354 and 129966328215 and at most 1 s
in job 130289341628 at the merge of main, and the watch's report, 0 s in all four. The
tenth is the watch's start, which spawns the sampler and reads the file system it will
watch: 3 s, 5 s and 4 s in those three jobs and 9 s in job 130306447638, so it is the
one added step whose cost a reader can see, and the item above allows for it. The watch
itself is a sampler beside the job rather than a step of it, so those two steps are its
whole cost to this budget (dispatch://INFRA-2605).

THE HELM ROW ADDS SEVEN STEPS TO THAT SUM AND NO MINUTE: the head's own `install-helm`,
and the corrupt, install and report steps of cases 17 and 18. Its tarball is 17,455,249
bytes (read at get.helm.sh on 2026-11-22), and four steps read it, about 70 MB in all:
`stage` while the network is whole (the 320 MB above counts it), the head's install from
the package, and each helm case from the origin on loopback. That is less than one of the
two Bun tarballs the bytes item already carries. Its two fetches of get.helm.sh under the
fault are shortened like every fetch of a host FAULT_HOSTS holds, so each takes about a
second, as the other shortened fetches of that item do.

The gotestsum row adds a faulted install, a timed install with nowhere to go and two
corrupted-payload cases. Its tarball is 2,622,918 bytes: `stage`, the faulted install
and the two corrupted cases move about 10.5 MB in all. The arranged network failures
use the shortened ladder. The extra work fitted the budget of that change, 12 minutes plus 10
minutes of headroom.

THE RAISE OF mise TO 2026.12.4 ADDS THE NEXT-TO-LAST ITEM AND A MINUTE OF BYTES. mise now comes
through .github/actions/install-mise, whose `jdx/mise-action` downloads it with its own retries
before the fallback reads the row, and the mise row's copy is the release's bare binary,
205,213,040 bytes, where it was the 37,439,195-byte tarball. `stage` fetches it once over the
real sources, so that item's 323 MB is now about 491 MB, and two installs read it whole: the
head's own install-jj from the package and jj-second-source from the origin on loopback, about
336 MB more than the tarball cost. The minute the bytes item gains is that, and the sum was 17
minutes plus 10 of headroom, for a 27-minute limit.

THE golangci-lint AND shellcheck ROWS ADD THE LAST ITEM AND TWENTY-TWO STEPS: the head's own
install-mise with `tools: rows`, the two controls with their removal and mark steps and the
step that reads them, and the four cases of 21 to 24 with the two steps that put each tool's
install back. Their tarballs are 15,585,535 bytes (golangci-lint) and 2,559,196 bytes
(ShellCheck), read at the release on 2026-12-07, so `stage`, the head's install from the
package and the four cases from the origin move about 73 MB in all, which the bytes item's
minute already holds beside its 491 MB. The fetches of their primary that ci_tools_fetch makes
under the fault, six of them, and the two dead copies of the controls are shortened like every
fetch this job arranges to fail, so they fall in the item of about a second each. What no
stand-in shortens is mise's own attempts, the last item, and the sum is 18 minutes plus 10 of
headroom, for a 28-minute limit.

Conftest adds ten steps: its removal, mark and negative-control install, the corrupt/install/report
steps of cases 25 and 26, and the step that restores its install.
Its linux-x64 tarball is 22,868,063 bytes, read from the release on 2026-12-07.
The four reads by stage, the faulted install and the two cases move about 91.5 MB.
The four-minute bytes allowance remains; the extra mise attempts raise the final item to two
minutes and the job limit to 29 minutes, including the same ten minutes of headroom.
Conftest's tarball holds LICENSE, README.md and conftest at its root; install-mise strips no
directory component for that repository, while the other two archives need one stripped.

THE ORAS AND jv ROWS AND THE COLD BOOTSTRAP OF ORAS ADD TWENTY-SIX STEPS AND A MINUTE TO THE
SUM, AND NO MINUTE TO THE LIMIT. Each row brings the removal, mark and install of its negative
control, the corrupt, install and report steps of its two cases and the step that restores its
install, cases 27 to 30 between them, and the cold bootstrap brings six: the removal of ORAS's
install, the step that hides every OCI client, a probe, the install, the step that puts the
clients back and the reading.
Their tarballs are 6,030,754 bytes (ORAS) and 5,918,074 bytes (jv), read from the release on
2026-12-07. `stage`, the head's install from the package, the two cases of each from the origin
and the cold bootstrap's install of ORAS from the package move about 54 MB, which the bytes
item's four minutes hold.
Their primaries under the fault and the controls' dead copies are shortened like every fetch this
job arranges to fail, and the cold bootstrap's probe is the second the fault's item holds. What
no stand-in shortens is mise's own attempts at each tool, the last item, now three minutes.
Those additions made the pre-matrix estimate 20 minutes against the unchanged 29-minute limit.
That nine-minute difference is not a measured margin for the model, single-source and consumer
cases now added.
Both archives hold LICENSE and the executable at their root, so install-mise strips no directory
component for either, and jv's executable is jv, which the action's layout table names, since
its release repository is santhosh-tekuri/jsonschema.

EVERY INSTALL STEP OF THIS JOB AND OF tool-fallback-arm DECLARES `timeout-minutes: 11`,
and the installs whose controls accept a failure are timed as well, against
the seconds .github/scripts/ci-tools-proof.sh holds every timed install to: a step the
runner ends at its own bound leaves `outcome=failure` behind it, which those controls
accept, so the wall time is the only reading that tells a hang from the refusal the case
expects.
The eleven minutes is derived from the installs as they ran before the ladders stopped
sleeping: over the green runs of these two jobs between 2026-11-09T19:38Z and
2026-11-10T10:51Z, 2422 install steps — the sixteen-install shape this job carried for
part of that window counted as well as the thirty-two-install shape it carried for the
rest — gave a median of
64 s, a 99th percentile of 128 s and a maximum of 326 s, which is `install-jj` on five
slow runs. Eleven minutes is twice that maximum, rounded up to the minute the key takes,
so no step that would have finished is ended by it. Since the ladders stopped sleeping
every install sits under that 99th percentile: the slowest in job 130289341628 is the
head's own `install-crane`, the one kept ladder, at 65 s.
THE BOUND WOULD HAVE CHANGED NOTHING IN THE INCIDENT THAT ASKED FOR IT, because a bound
the runner enforces needs a runner that is alive. It is here for the other failure: a
command that hangs while the runner answers, where without it the job's own ceiling is
the only thing that ends it, and the ceiling costs the merge queue the pull request it
holds.
That the runner does enforce it on a `uses:` step of a composite action is measured and
not assumed: on this change's own first run, an action sleeping 180 s under
`timeout-minutes: 1` was ended after 72.5 s and the steps after it ran. The job record of
that step (job 129786363688, step 3) gives the wall time, 10:57:03Z to 10:58:16Z, and
`conclusion: success`, and holds no `outcome` at all; its log gives `The action has timed
out.`; and the `outcome=failure` the caller's later steps read was measured in job
129872208213, where a later step printed `steps.<id>.outcome`. The runner is about
twelve seconds late, so a bound is a ceiling and not a stopwatch.

## Why the merge base is checked out

The merge base, for the negative control the seven `base-*` steps run: a second tree of this same repository,
whose seven installs that control drives with nowhere left to go.
.github/ci-notes/ci-job-tool-fallback.md#the-negative-control-and-why-it-does-not-expire
says what keeps this checkout here.
On a pull request it is the event's `base.sha`.
On a merge group it is main's commit under the group, which the step before the checkout finds
with .github/scripts/edited-migrations-base.sh, and not the event's `base_sha`, the head of the
group ahead: every step that checks a merge group's change against a base reads that one commit
(.github/ci-notes/ci.md#the-commit-a-change-is-measured-against).

## Why the package's blob is read for every mirrored row

The package holds the blob of every mirrored row, asked for with no credential at all
and at the address .github/scripts/ci-tools.sh builds, which is how an install asks for
it: this step reads the blob an install reads, through the same CI_TOOLS_GHCR_BASE
seam, and writes no address of its own.
This rule is the opposite of the filler's, on purpose. .github/scripts/mirror-ci-tools.sh
leaves a cold row green, because an asset that does not answer is the outage the copy
exists to survive and a red ci-ok during that outage helps nobody. Here a cold row is a
refusal, because this job records a pass for a fallback it drove, and a pass recorded for
a row whose second source does not exist yet is a pass for nothing.

## Comparing the manifest with actual installations

`ci-tools-proof.sh inventory` reads the manifest and mise.lock, then emits each required
row/architecture/caller tuple in manifest order.
The current inventory has 43 tuples: 25 on x86_64 and 18 on aarch64.
Apalache's one archive is installed on both machines, and Quint and its evaluator have separate
tuples for the model action's Java and non-Java forms.
The two single-source entries remain separate from the two-source rows.

After each successful install, `tool-fallback-installed-versions.sh` reads that caller's
installed object and version answer, or `model-tools` reads the model action's footprint.
They pass the action step's own outcome to the rig's `record` verb.
That verb checks the real file, mode and executable state, holds the row's own bytes to its
digest or checks the installed tool's version, and writes the existing six-field install record.
For jv and the evaluator, whose executable has no release-version answer, it compares the installed
binary with the member of a staged archive held to the manifest digest.
The source comes from the origin's served-route log or the primary refusal in the proxy log,
not a source label supplied by the workflow.
An install with neither observation is refused rather than given its primary's word: read
from the real hosts, a primary outage its real alternate covered leaves no local trace.
So each healthy install whose caller takes the rig's seams reads its primary through the
origin's github route, from the payload `stage` verified.
oven-sh/setup-bun's own release download and install-jj's two third-party downloads
(jdx/mise-action's mise and mise's jj) take no seam and expose no source output, so their
healthy installs are read for their bytes and versions and record nothing; their tuples are
proved by the installs under the fault, whose refused primaries the proxy logs.
On x86_64 the healthy baseline Bun avoids that gap by sending the upstream download to a dead
proxy, so its record names the npm route the origin served.
A file that predates the preceding record window cannot prove a fresh installation.
Expected failures write no successful record; their existing refusal and final-state checks
still decide them.

`matrix-report` defaults to the runner's own machine and fails if any of its tuples is unproved.
`--machine all` retains the gathered-record comparison for the harness.
The harness deliberately omits a model row and a jv row on each machine; neither omission passes.
A parsed manifest digest, package HEAD, textual caller match or warm existing installation
does not prove a tuple.

## Model actions and their consumers

Both jobs clear the model tools directory before each real Java/non-Java composite action,
once healthy and once under the release-host fault.
Staging fetches each architecture's verified model payloads once.
Healthy actions exercise the primary through the origin's github route.
Faulted actions, direct installer runs and models consumers use its ghcr route.
Neither route repeats network preparation.

`model-tools` checks ordered stdout assignments, separate stderr diagnostics, the documented
Quint/evaluator/JRE/Apalache paths, mode 755 executables, the Apalache jar and digest markers.
It executes Quint, Java and the Apalache version script.
It also runs the real Apalache-reader child shell and requires exactly the version on stdout
and nothing on stderr.
The installer itself still never executes Java.

Each job prepares Go once through actions/setup-go, using the model replay job's download
route, and builds the models command once.
The real `models tools` consumer runs with and without Java in fresh directories.
The direct installer is held to the same exact assignments for each directory.
A warm rerun must reuse every marker and make no origin request.
A disposable checkout appends a diagnostic to the real installer's stdout; the real consumer
must reject it and print no assignments.
The proof harness also runs the real installer against a mismatched Quint pairing and confirms
it refuses before creating an install directory or calling curl.

## Baseline Bun, single-source tools and zsh

The x86_64 job temporarily binds a cpuinfo copy without `avx2` over /proc/cpuinfo.
Both setup-bun's existing host detection and its upstream action read that file, so the real
action selects baseline Bun without a new action input.
The baseline action's HTTPS primary is unavailable through a dead proxy, and the origin's
npm route serves the selected baseline row; the record must observe that route.
The job executes that binary, verifies its own row's digest and bunx pairing, restores cpuinfo
even on failure, and removes the pair before the existing nowhere controls.

Before the release-host fault, the x86_64 job runs install-omp and release-push.sh's
credential-free `leak-engine` entry.
The latter calls the existing leak guard over fixed harmless text; it makes no GitHub write
and needs no publish or deploy credential.
The record reads the verified gitleaks cache archive the guard leaves.
These remain single-source installs: no alternate is invented.
For each checksum control, a curl stand-in delegates the actual download, changes one received
byte, and requires the actual action/script to fail within the existing refusal bound.
No OMP executable or gitleaks cache may remain accepted from that refusal.
The known-good gitleaks cache is restored afterward.

The arm job moves any runner zsh off PATH before calling install-zsh.
That action's actual timeout child downloads and verifies both pinned packages.
The job reads the installed packages and executes zsh, calls the action again, and confirms
the same binary and bytes remain with no new package installation.

## Measured preparation and unchanged limits

Pre-matrix branch run 47949075350 at bd3579e9 measured 753 seconds wall time for x86_64 job
147090628770 (742 seconds in its steps), and 184 seconds for arm job 147090628752
(180 seconds in its steps).
The same run's formal-models setup-go and models build steps took 6 seconds each on arm64
(job 147088444297).
These readings are from this issue's branch before the matrix additions.
They are neither integration-base comparisons nor results for the added steps.

The added x86_64 model payloads total 380,479,030 bytes: Quint 135,268,632, evaluator 981,428,
Apalache 192,038,403 and JRE 52,190,567.
The arm64 set totals 380,411,368 bytes.
Fresh healthy Java/non-Java actions make six loopback transfers from the verified staging set,
and the remaining model installs also use loopback copies.
The cold ORAS reading reuses its staged verified archive rather than fetching it again.

The job limits remain 29 and 61 minutes, each install step remains 11 minutes, and the
independent refusal bound remains 600 seconds.
The arm sizing scenario charges a 124-second ladder per potentially slow payload transfer.
Its final external inventory, excluding the separately budgeted Bun pair, is:

| Route | Payload transfers |
| --- | ---: |
| Staging crane, changie, gotestsum, elan, five mise tools and four model payloads | 13 |
| Healthy install-jj downloads through no seam: mise and jj | 2 |
| Faulted crane, changie, gotestsum, elan; mise plus jj; five mise tools from the copies | 11 |
| Cold ORAS bootstrap | 1 |
| Total | 27 |

The healthy crane, changie, gotestsum, elan and mise-tool installs read the staged payloads
through the origin's github route, so they move no further external bytes.
The payload subtotal is `27 × 124 = 3348` seconds, or 55 minutes 48 seconds.
The retained allowances are 15 minutes for the Bun pair and its setup/readback, 2 minutes for
jdx/mise-action's refused-download backoff, 1 for mise's refused requests, 4 for seven bounded
probe pairs and 1 for existing readback.
Together these give 78 minutes 48 seconds before the added Go, zsh and readback work.
The two zsh package children have their own combined ceiling of 46 seconds.
This arithmetic follows the final transfer inventory; it is not a measured complete-job time
or a promise that every network schedule finishes within 61 minutes.

The x86 derivation uses a different assumption: its staging/read allowance assumes a healthy
network rather than charging a ladder to every payload.
Final x86 staging has 21 payload transfers.
Applying a whole 124-second ladder to each would cost 43 minutes 24 seconds for staging alone;
the old 16 already cost 33 minutes 4 seconds under that scenario, above 29 minutes.
The matrix therefore does not newly break an x86 all-fetches-slow guarantee.

A job cut off before its last cases fails; it is not successful coverage or an expected control.
Complete final-head CI jobs and representative cold, warm and fallback comparisons with the
recorded integration base remain required.
A required-case failure or measured regression needs an implementation fix, not a larger bound,
omitted case or waiver.
Local gVisor measurements below do not replace those CI and integration-base readings.

The local head installer took 6.274 seconds without Java and 9.282 seconds with Java, each into
a fresh directory with stdout and stderr kept apart.
Warm marker/footprint readings took 1.424 and 2.386 seconds.
Building the actual models command took 5.580 seconds; its real `go run ./cmd/models tools`
consumers took 3.856 seconds without Java and 14.665 seconds with Java into fresh directories.
These are gVisor pod readings, not runner timings.

The prepared snapshot of recorded integration base `730d57e110651cab209dd2baa16dc3eb5927b6fa`
was also exercised in the same gVisor pod.
Its installer script is byte-identical to the head's; each uses its own checkout's fetch helper
and manifest.
The exported snapshot has no Git metadata, so its commit identity comes from the preparation
record rather than a local `git rev-parse`.

| Java installer path | Prepared integration-base snapshot | Head |
| --- | ---: | ---: |
| Fresh primary install | 19.161 s | 9.282 s |
| Direct warm marker reuse | 0.798 s | 1.005 s |
| Fresh declared GHCR fallback | 36.207 s | 33.294 s |

Each command exited 0.
The fallback runs refused the primary at a closed loopback address through the existing
shortened ladder, then fetched all four payloads from the real declared GHCR copies.
These are single local readings with real network transfers, not controlled runner benchmarks
or complete-job timings.

## What the machine watch records, and what it cannot show

What the machine had, every second from here to the report of the `Report what this job ran on` step: free disk, the memory
the kernel reports available, and the one-minute load, one line per second, then the
worst each of them reached (.github/scripts/disk_watch.py, which envoy-smoke drives
around its live-tests step and which prints the series there too).
The job record times every step boundary, so a reader lines any step of this job up
against the second it ran in. That is what this job could not answer on 2026-11-10,
when one of its runs lost its hosted runner and GitHub's annotation named starvation of
CPU or memory as one of three causes (dispatch://INFRA-2605).
WHAT IT DOES NOT SHOW is the loss itself: a runner that stops answering stores no log at
all, so the series ends where the log ends and says nothing about the second after it.
It is the headroom of every run that does store a log, and the reading for a command
that hangs while the runner is alive.
It starts before the fault, so the two tools `start` asks to name a directory are not
routed through a proxy that refuses them. The report prints and never fails the job:
this is the measurement, not a new gate.

## Case 5 of 30, and why it runs before the fault

Case 5 of 30 of the corrupted payloads runs before the fault: the jj binary in mise's
install directory is one byte changed.
That directory is where .github/actions/install-jj reads an installed jj from, so a
changed binary there is the primary path's own mismatch: `mise install` finds the tool
installed, the action holds the binary mise points at to the jj row, and refuses it.
It was put before the fault because mise 2026.8.12's `mise install` resolved the tool's
version list over api.github.com even when the install directory already held it, and the
fault that the `Start the fault in front of GitHub's release assets` step starts holds every
host under github.com. Under the fault that resolve failed, the action took its second source
instead, and this case read the fallback rather than the primary — which is what happened at
1725f7ce before this step moved.
mise 2026.12.4 resolves it through mise-versions.jdx.dev, which the fault does not hold: with
the seeded directory in place its `mise install` exits 0 as "already installed", having
downloaded nothing, and makes two GETs of that host and none of api.github.com, with a token
set or none (measured on 2026-12-07, which `.github/scripts/ci-tools-proof.sh#seed_mise_jj`
records). What keeps the case before the fault now is the other tool it installs: install-jj
installs mise first, through .github/actions/install-mise, and before the fault that is
`jdx/mise-action`'s download of the release itself, so the case reads no copy of either tool
and its reading stays the primary path's.
Here it needs no release asset for jj either: the rig seeds mise's directory from the payload
it staged, so a release-asset outage, which is what this whole job is about, leaves this
case's reading of jj exactly as it is.

## Why mise's install directory is taken away again

What that case seeded goes, so nothing of it reaches the later installs of this job: the head's own
install-jj meets an empty mise directory, as a fresh runner would.
At mise 2026.12.4 this is what decides that install. mise resolves jj through
mise-versions.jdx.dev, which the fault does not hold, so with this directory left here
`mise install` would find the seeded jj installed, download nothing, and the head's install
would refuse that one-byte-changed binary instead of reading the copy; mise 2026.8.12 resolved
jj over api.github.com (CI run 42507815176), which the fault holds, and failed either way.
It takes mise itself away too: `jdx/mise-action` puts mise in bin/ of this directory (its
`mise_dir` default) and skips its download where a binary is there (`needsInstall` in its
src/index.ts at the pin), so without this removal no later install-mise would fetch mise, and
none under the fault would read mise's copy.

## The stand-in curl, what it shortens, and why it is installed at this position

The stand-in curl every step after this one runs, which shortens only a fetch this job
arranged to fail. Every case of this job is a refusal this rig arranged, and each of
those refusals rode a retry ladder nobody reads: job 129743677408 ran 1994 s and spent
1952 s in the steps that pay for them.
Every other fetch keeps the pinned ladder, so that ladder still rides out a flap of
npm, PyPI, get.pulumi.com or the local origin, each of which this job reaches through
the fault proxy and none of which it faults. No case reading of this job counts
requests or durations, so a shortened ladder takes no statement away: what a case
proves is which source served its bytes and that the digest held, and the stand-in
changes neither. The ladder-report step is the one reading of durations.
One case keeps the pinned ladder, the head's own install-crane (the step whose `env:` sets `CI_TOOLS_PROOF_FULL_LADDER: crane-head`), and the
ladder-report step at the end of this job reads what that one measured. That install
carries no seam, so its primary is the real faulted host and its second source the real
package copy, and it drives the whole claim the shortened cases give up: a real ladder,
then a second source, then the digest check. The negative controls cannot be that case,
because a control ends in failure and proves no fall-through. The head's installs
cannot move before the controls either, because .github/actions/setup-bun takes its
existing-install branch when a Bun of the pinned version is already on the runner,
which is exactly what the base-bun control must not find.
It runs here, immediately before the fault comes up, and the window it may run in is
the one between `stage` and that step. It cannot run before `stage`, because `stage`
fetches about 303 MB from the real sources while the network is whole and must keep
the pinned ladder for them, and because $GITHUB_PATH reaches the steps after the step
that writes it and not that step itself.
It cannot stay straight after `stage` either, which is where it ran before: the
jj-primary case runs in that window, and its install-jj makes a real fetch of
github.com which succeeds, now `jdx/mise-action`'s download of mise, which runs the `curl`
it finds on PATH. github.com is one of the hosts this rig
faults, so a stand-in installed before that case shortened a fetch this job means to
succeed and took the pinned ladder off it, while the fault that makes the shortening
true was not up yet. In job 129841257239 that fetch is the first one the ladder-report
step printed, `github.com: shortened, curl exit 0, 0s`: 2 attempts over 1 s where the
pinned ladder gives 7 over 63 s, so one short failure of github.com would redden this
required job where the pinned ladder rode it out.
The step after this one starts the fault, so every fetch made from here goes through
it and no fetch this job did not arrange to fail is ever shortened. The ladder-report
step refuses the job for exactly that reading — a fetch that was shortened and then
served the bytes — which is what holds this step at this position.
The remedy is the position and not a guard in the stand-in on a state file the fault
writes: a position cannot drift out of the truth it states, while such a guard can.

## The fault, and the routing of every later step through it

The fault, and the routing of every later step through it, in one step: the rig starts
.github/scripts/ci-fault-proxy.py over the release hosts its own FAULT_HOSTS names, and
writes the four spellings of the two proxy variables and the two emptied bypass lists
to $GITHUB_ENV itself. Those hosts and those variables are written there and in no step
of this file, so a release host that moves again is one edit in one place.
The runner resolves and downloads an action with its own environment rather than a
step's, so every action this job uses is already on disk when the fault starts, and the
fault is met only by what an action fetches.

## The negative control, and why it does not expire

The negative control, under the same fault: nine installs with nowhere to go. Seven
use the merge base's actions, with a dead port for their second source or proxy.
The docker provider plugin and gotestsum use the head's actions because the original
merge base has neither action. Each has its second source on a dead port. All nine
must fail.
Five more, of the golangci-lint, shellcheck, conftest, oras and jv rows, run after the head's own
installs, for the reason
.github/ci-notes/ci-job-tool-fallback.md#the-negative-control-of-the-mise-rows-and-why-it-runs-after-the-heads-own-installs
gives, and a control step of their own reads them, so the job has fourteen.
What it asserts is a property of this change and not a fact about history: an install
whose primary meets the fault and whose second source cannot be reached fails. That is
what makes the passes of the head's own installs a reading of the second source rather than of a cache, of a
tool the runner image already carries, or of a proxy that let the asset through.
The merge base's seven fail for two reasons, and which one is each install's depends on
whether that install already read the helper there. Its crane, changie, jj and Bun do,
so their primary meets the fault and the ghcr and npm seams send them to a dead port.
Its elan, uv and Pulumi CLI read no seam at all, each being a `curl` of its own: elan's
and uv's one source is the release asset this fault holds, and the CLI's is
get.pulumi.com, which this fault does not hold, so that step carries a dead proxy of its
own instead.
Once this change is on main the base is this tree. The fault and the dead ports
still leave the nine installs with no reachable source.
The merge base's jj control reads the head's install-mise once install-mise is on main: a
`uses: ./…` inside a composite action resolves from the workspace, which is this job's head
checkout, so the base's install-jj, whose first step is `uses: ./.github/actions/install-mise`,
installs mise with the head's action. The control keeps its meaning: mise's install directory
was taken away before it, `jdx/mise-action`'s download meets the fault, install-mise's fallback
reads the mise row through ci_tools_fetch, whose primary meets the fault too, and the ghcr seam
sends its second source to the dead port, so the control fails at mise's copy, after the
action's own attempts, and never reaches jj. A base older than install-mise fetches mise in its
own install-jj step and fails at the same copy.
A control that leaned on the merge base having one source each would expire the day this
change lands on main: the base would then be this tree, each primary would meet the
fault, each second source would reach the real ghcr — whose blobs redirect to
pkg-containers.githubusercontent.com, which this fault leaves alone on purpose — or the
real npm, PyPI or get.pulumi.com, every one of them would succeed, and this step would
fail every pull request and merge group that selects this job. On a workflow_dispatch
the `ref:` of the `Check out the merge base the negative control installs from` step falls through to github.sha, the head itself, so that control is wrong
already.
A dead port rather than a manifest with its `second_source` rows deleted: a row with no
second source makes ci_tools__second_source refuse the empty field, so the install would
fail for the wrong reason — it would prove the helper rejects an empty field, not that
the install had nowhere to go, and a negative control must fail for the reason the check
names. A base that does not have the helper ignores both variables and fails as it
always did.
The merge-base checkout stays. It is this repository's only caller of the rule
.github/scripts/check-image-trigger-paths.sh keeps about a local `uses:` under a second
checkout of this same repository, and that check's own comment names this job for it.
After this change is on main the checkout is redundant to the dead ports (`http://127.0.0.1:1`) of the controls' `env:`, which
drive the control by themselves, so a later reader who deletes the merge base's seven
steps is deleting that caller too and should move the rule's exercise rather than lose
it.

## Why each install with nowhere to go carries a mark step

When the install a mark step names started (`mark-base-crane` for `base-crane`, and so on). Each of the fourteen with nowhere to go carries a mark step
of its own, and the control step after the nine and the one after the five read every one, because a bound that fires
on one of them is otherwise silent: each carries `continue-on-error` and the control
accepts a step whose `outcome` is `failure`, which is exactly what the runner leaves
behind when it ends a step at its bound. The clock is the one signal that tells the two
apart, since GitHub gives a later step nothing that says an earlier one was cut.
$GITHUB_OUTPUT rather than $GITHUB_ENV: a step of a job that writes $GITHUB_ENV or
$GITHUB_PATH makes ci_filter_coverage.py's job_reason non-empty for the whole job.

## Why elan is taken away before the control installs

elan's one source at the merge base is the release asset this fault holds. The removal
before it is what every elan step of this job carries: .github/actions/install-elan
exits 0 when $RUNNER_TEMP/elan/bin/elan is executable, and $RUNNER_TEMP is one path for
the whole job, so an elan step without it reads the elan the step before it installed
and installs nothing at all.

## Which seam sends uv's control to a dead port

uv's second source is PyPI, which .github/scripts/ci-tools.sh reads through
CI_TOOLS_URL_BASE and not through either seam the controls before it set (CI_TOOLS_GHCR_BASE, CI_TOOLS_NPM_BASE), so that is the one this control
sends to a dead port.

## The docker provider plugin's control, and why it does not expire

The docker provider plugin has no action at the merge base at all, so its control is the
head's own action with its second source on a dead port: its primary meets this fault
and get.pulumi.com is nowhere to go.
This control does not expire the day this change lands on main, which is the fault
.github/ci-notes/ci-job-tool-fallback.md#the-negative-control-and-why-it-does-not-expire
names in the controls that lean on the merge base: it reads nothing of the
base tree, and the property it states — an install whose primary is faulted and whose
second source cannot be reached fails — is a property of the head itself.

## The gotestsum control

The original merge base has no install-gotestsum action. As for the docker provider
plugin, the control uses the head's action. The fault stops the release download.
`CI_TOOLS_GHCR_BASE` points to a dead port, so the copy cannot answer either.
The control reads the outcome and elapsed time, so a timeout cannot count as a refusal.

## The Pulumi CLI's control, and the two proxy spellings it carries

The Pulumi CLI is the row whose primary this job does not fault: get.pulumi.com is where
the docker plugin row's second source is, and faulting it would take that source down
inside the job that proves it.
So this control carries a proxy of its own on a dead port instead. The merge base's
action is a bare `curl` to get.pulumi.com and that is the one source it has, and a base
that reads the seams has its second source, the release asset, behind the same dead
proxy, so either way the install has nowhere to go.
The two lower-case spellings and no more: curl reads `http_proxy` in lower case only and
prefers the lower-case `https_proxy` to the upper-case one, and a step `env:` map that
held two spellings of one name is a workflow GitHub refuses to start at all, which is
why the rig writes the four spellings of the fault through $GITHUB_ENV.

## Why the control step reads the clock as well

A bound belongs only where firing it is loud, and on these fourteen it is not: each carries
`continue-on-error`, and this step's test, .github/scripts/tool-fallback-nowhere-controls.sh, accepts a step whose `outcome` is `failure`,
which is what the runner leaves when it ends a step at its bound. So this step reads the
clock as well. Without it an install that hung would satisfy its own control and leave
the job green, where before those bounds the same hang held the job to its own ceiling,
which cancels it and fails ci-ok, so somebody looked.

## The head's own installs under the fault

The head's own installs, under the same fault and with no continue-on-error: each must
succeed, and those whose primary the fault holds do it through the second source
their row names, with no seam of any kind. The Pulumi CLI, whose primary this fault does
not hold, is read by the case at the end of this list instead.
install-jj meets an empty mise data directory here, mise's own binary taken away with it,
since nothing warmed one before the fault. It proves two second sources in turn. First mise's:
`jdx/mise-action`'s download of mise meets the fault and fails after its own attempts, and
.github/actions/install-mise's fallback reads the mise row through ci_tools_fetch, whose
primary meets the fault too, so the package's copy of the binary serves mise. Then jj's: its
`mise install` must reach the release asset mise fetches jj from, which the fault holds, so
that install fails and the action reads the copy. This step is therefore the proof of both
copies, rather than a warm directory answering for either.

## Why the faulted elan install must read the copy

elan's release asset is behind the fault, so this install must read the copy its row
names. The removal before it is the one every elan step carries, for the reason
.github/ci-notes/ci-job-tool-fallback.md#why-elan-is-taken-away-before-the-control-installs
gives.

## Why the faulted uv install reads the wheel PyPI serves

uv's release tarball is behind the fault, so this install must read the wheel PyPI
serves, which packages the same binary. Another provider and not another GitHub host is
the whole reason that row's second source is PyPI.

## Why the faulted docker provider plugin install reads get.pulumi.com

The docker provider plugin's release asset is behind the fault, so this install must
read get.pulumi.com, which serves that tarball byte for byte. The step carries an id
because the reading of the `Check every tool is the version its row pins` step is of the tarball it hands back.

## The Pulumi CLI's own fallback, and why the origin serves its second source

The Pulumi CLI's own fallback, which is a case rather than a plain install: its primary
is get.pulumi.com, and this job does not fault that host, so the seam puts the primary
on a dead port and the install must read its second source — the pulumi/pulumi release
asset, served here by the origin from the bytes `stage` fetched from that very release
before the fault and held to the row's digest.
It is the origin and not the real github.com because this job faults github.com for
every step after the fault started: inside this job the origin is what can serve a
`github-release` second source at all, and what it serves is that release's own bytes,
staged and verified.

## Why the faulted helm install reads the copy

helm's one primary is get.helm.sh, which FAULT_HOSTS in .github/scripts/ci-tools-proof.sh
holds as it holds GitHub's release hosts, so this install must read the copy of the tarball
in the package, with no seam of any kind. It runs after the head's other installs, but for
the install-mise after it, and before the `Check every tool is the version its row pins` step,
which holds the helm it put
on PATH to the row's version and reads the fault proxy's 504s for get.helm.sh. The runner
image carries a helm of its own (Helm 3.22.1 on ubuntu-24.04 image 20261116.376.1, read
2026-11-23), so the version is also what tells the helm this install wrote from the image's.
.github/actions/install-helm finds no helm already installed and fetches every time, so this
step, unlike the elan steps, takes nothing away before it.

## Why the faulted golangci-lint, ShellCheck, Conftest, ORAS and jv install reads the copies

The head's own .github/actions/install-mise with `tools: rows`, which installs golangci-lint,
ShellCheck, Conftest, ORAS and jv as the lint job does. It finds the mise the head's own install-jj put in place from
its copy, so `jdx/mise-action` skips its download (`needsInstall` in its src/index.ts at the
pin) and no attempt of its meets the fault. The tool step's own `mise install --locked` of each
tool must then reach the release asset the lock names, which the fault holds, so it fails with
none of the words the step stops on in its output, and the step calls ci_tools_fetch of the
tool's row, whose primary meets the fault too: the package's copy of each tarball serves, is
held to the row's digest, which check:tool-pins holds to mise.lock's checksum, and is unpacked
and given to `mise link`. None of the five tools is installed yet, since mise's data directory
was taken away before the head's install-jj.
The `Check every tool is the version its row pins` step runs each through mise with the row's
own spec (the rig's `mise-spec` verb), and never as a bare `mise x -- <tool>`: inside this
checkout that would first install every missing tool of the root mise.toml, actionlint among
them, which is unrelated preparation this proof does not need.
jv prints no release version (`jv --version` prints its Go module's build information), so that
step reads it by what it does: it must pass an instance a schema allows and refuse one that schema
does not. Which release it is, is the tarball's digest, which its install held.

## The negative control of the mise rows, and why it runs after the head's own installs

One install with nowhere to go for each of golangci-lint, ShellCheck, Conftest, ORAS and jv: the
head's install-mise with `tools: rows` and `CI_TOOLS_GHCR_BASE` on a dead port, so mise's own install
meets the fault, ci_tools_fetch's primary meets it too, and the copy cannot answer. The
original merge base has no install-mise, so these use the head's action, as gotestsum's and the
docker provider plugin's controls do, and for the same reason they do not expire.
Each must fail at its own tool's copy and not at mise's, so each runs with mise's binary in
place, which `jdx/mise-action` then finds and does not download, with its own install absent and
every tool installed before it still present. That state exists only after the head's install-mise,
which leaves mise from its copy and all five tools installed, so the controls run after it and after
the step that reads its versions, and not beside the nine before the head's installs, where no
mise is in place: putting mise back there would need mise taken away again before the head's
install-jj, or that install would skip its download and stop proving mise's copy.
The tool step installs golangci-lint, then ShellCheck, Conftest, ORAS and jv. The controls run in
reverse: jv first while the four earlier tools remain installed, then ORAS, then Conftest, then
ShellCheck while golangci-lint remains installed, then golangci-lint, which fails before it
reaches any other tool.
A tool's install is taken away with the rig's `take-mise-install`, which keeps it under the
rig's own directory, since a tool an earlier step installed would make its control pass where
it must fail, and since the steps after the cases read the head's install again
(.github/ci-notes/ci-job-tool-fallback.md#cases-21-to-30-the-golangci-lint-shellcheck-conftest-oras-and-jv-sources).
The control step after the five reads every outcome and window with
.github/scripts/tool-fallback-nowhere-controls.sh, as the step after the nine reads theirs: each
window runs from its own mark to the next mark, so one step over all fourteen would put the head's
installs inside the last window of the nine.

## The thirty corrupted payloads, and case 1 of them

Case 1 of 30: crane's primary serves one byte changed, and the second source must stay
untried — a digest mismatch is a supply-chain signal, never a reason to read elsewhere.

## Case 6 of 30, and what the case before it left

Case 6 of 30: the copy of the jj binary serves one byte changed, with mise unable to
install the tool at all.
Its data directory goes, so `mise install` must reach the faulted host and fails, which
is what sends the action to the second source. mise's own binary goes with that directory,
so .github/actions/install-mise must fetch mise first: `jdx/mise-action`'s download meets the
fault, and the fallback's ci_tools_fetch of the mise row, whose primary meets it too, reads the
copy through the origin's ghcr route. Only jj is corrupted, so that copy of mise serves whole.
Case 5, which ran before the fault, left ~/.local/bin/jj as it found it: install-jj
verifies the binary where mise put it and copies only after that passes, so a refused
jj never reaches that path.

## Case 7 of 30, and the branch setup-bun takes for it

Case 7 of 30: the installed Bun is one byte changed and still answers the pinned revision,
so setup-bun's third step takes the branch that installs nothing — a Bun of the pinned
version is already at ~/.bun/bin/bun, and the first step found it there, so the word this
one writes for it is `existing-install` — and the fourth step refuses those bytes.
Measured on 2026-11-08: the 107308936-byte binary of the bun-linux-x64 row answers
`--revision 1.4.4+38afee6c8` with its final byte changed, as it does whole, so the
branch this case needs is the branch it takes. The `Change the last byte of the installed Bun` step reads that answer again
and refuses the case rather than proving another one, should a later Bun read its own
last byte.

## Case 8 of 30, and why it takes the Bun pair away itself

Case 8 of 30: with no Bun of the pinned version on this runner, setup-bun's third step
must read the second source, and the npm package serves one byte changed.
This case takes the pair away itself rather than leaning on the case before it. That
case's refusal does remove the bun and the bunx it refused from ~/.bun/bin — setup-bun's
fourth step says so — but a case that must read the second source is held to its own
state and not to the one the case before it happened to leave.

## Case 11 of 30, and the digest the changed byte trips

Case 11 of 30: uv's primary serves one byte changed, and PyPI must stay untried.
What the changed byte trips here is the row's `primary_digest`, the sha256 of the
tarball GitHub serves, which is read before the binary is taken out of it: the row's own
`digest` is of that binary, so the archive carries a digest of its own and this is the
refusal this case is about.

## Case 12 of 30, where the changed byte is, and how each archive refuses it

Case 12 of 30: PyPI's wheel serves one byte changed, after the primary — the real host,
which the fault holds — did not serve the tarball at all.
The byte the origin changes here is inside the wheel's own member, and the rig says
why: a zip's last byte is in its end-of-directory record, which a reader taking a
member out never looks at, so a wheel changed there would hand the pinned binary back
whole and this case would install it. The member is what this row's digest answers for.
A corrupted wheel is then refused when its member is read and not by the digest:
`unzip -p` hands the member over and then exits nonzero where the member's CRC-32 no
longer matches the archive's own header (exit 2 in the planner's probe, after it had
written bytes). .github/scripts/ci-tools.sh removes what unzip wrote and refuses with
unzip's exit and its own words, and says no more about the cause: only unzip's exit 11,
its documented answer for a member the archive does not hold, is named as that.
The bun npm case meets the same byte differently: there the change breaks the gzip
framing, and `tar -xO` answers a damaged stream, an absent member and a destination
that filled up with one exit, so that refusal names no cause at all — it names the
member and the archive and quotes tar's own words.
Either way nothing unverified is installed, which is what the case is for.

## Case 14 of 30, and the one payload the origin serves on two routes

Case 14 of 30: get.pulumi.com serves the plugin's tarball with one byte changed, after
the release asset — the real host, which the fault holds — did not serve it at all.
Pulumi serves one file at both addresses, so the origin serves one payload under one
name on its two routes, and which route a case read is what its report prints.

## Case 15 of 30, and why the untried reading is a reading

Case 15 of 30: the Pulumi CLI's primary serves one byte changed, and the release asset
must stay untried. This row's two sides are cases 11 to 14 of 30 reversed: its primary
is get.pulumi.com, so the seam that puts a corrupted primary in front of it is the URL
one, and the GitHub seam is here so that the untried reading is a reading: with it the
origin can serve this row's second source, and what the case says is that it was never
asked to. Without it that source would be the faulted real host, which answers nothing
whether the rule holds or not.

## Case 16 of 30, and why it is a dead port rather than the fault

Case 16 of 30: the Pulumi CLI's second source, the pulumi/pulumi release asset, serves
one byte changed, after its primary found a dead port where get.pulumi.com is.
The dead port and not the fault, because this job leaves get.pulumi.com alone; the
origin stands in for the release asset, as it does in the install that must succeed
(the Pulumi CLI's own fallback), and here it serves those bytes with one changed.

## Case 17 of 30, and the seam a helm-releases primary is read through

Case 17 of 30: helm's primary serves its tarball with one byte changed, and the copy must
stay untried. A `helm-releases` side of a row is read through CI_TOOLS_URL_BASE, as a
`pypi` or `pulumi-releases` side is, so that seam puts the origin in front of the primary;
the ghcr seam is here so that the untried reading is a reading, for the reason case 15
gives. The row's digest is of the whole tarball, so the changed byte is refused by that
digest before install-helm takes anything out of it.
Case 18 is case 2's shape on this row: get.helm.sh is faulted, so the primary serves
nothing and the copy serves the changed byte.

## Cases 19 and 20: the two gotestsum sources

Case 19 serves a corrupted gotestsum tarball from the primary. The install must refuse
the tarball without asking the copy for bytes. Case 20 faults the primary and serves
the corrupted tarball from the copy. Both cases check the digest before extraction,
so neither can replace the gotestsum the faulted install put on PATH.

## Cases 21 to 30: the golangci-lint, ShellCheck, Conftest, ORAS and jv sources

Two cases for each of the five tools .github/actions/install-mise installs with mise, each run
through the head's install-mise with `tools: rows`, with mise's binary in place and the tool's
own install taken away first (the rig's `take-mise-install`), so the step's own
`mise install --locked` of that tool is the one that meets the corrupted bytes. golangci-lint's
two cases run first, since the step installs golangci-lint first, and the rig then puts back the
golangci-lint the head's install left before ShellCheck's two; ShellCheck is restored before
Conftest's cases, Conftest before ORAS's and ORAS before jv's, so each install reaches the tool
that case targets.
Cases 21, 23, 25, 27 and 29 serve the primary with one byte changed: CI_TOOLS_GITHUB_BASE puts the origin in
front of github.com, which install-mise passes to mise as MISE_URL_REPLACEMENTS, so mise fetches
the release tarball from the origin and refuses it against mise.lock's checksum with its own
`Checksum mismatch`, and the step reads those words, refuses and reads no copy. The ghcr seam is
here so that the untried reading is a reading, for the reason case 15 gives, and
`--expect-once` is what says the refusal is the step's reading of mise's words: a step that read
any other failure of mise there would call ci_tools_fetch, which fetches the same primary from
the origin a second time and refuses the same bytes by the row's digest, with no copy read
either, so only the count of the origin's GETs of that address tells the two apart.
Cases 22, 24, 26, 28 and 30 are case 2's shape on these rows: the fault holds github.com, so mise's own
install and then ci_tools_fetch's primary serve nothing, and the copy serves the changed byte,
which ci_tools_fetch refuses by the row's digest before anything is unpacked or linked.
After each tool's two cases the rig's `return-mise-install` puts back the install the head's
own install-mise left, which the tool's control took away, and refuses where mise holds an
install of the tool again, since every install since it was taken away refused.

## What this runner holds after the thirty refusals

What this runner holds after the thirty refusals, said plainly: no corrupted byte was
installed, and what the installs themselves left is what this step reads.
.github/scripts/ci-tools.sh verifies the bytes before it puts them at their destination,
so every refused fetch of the thirty cases left nothing behind, and the two installs that meet a
binary a third party put there refuse it without leaving it either. install-jj verifies
the binary where mise left it and copies to ~/.local/bin/jj only after that passes, so
the jj here is the pinned one the head's own install under the fault wrote and neither
jj case moved it. setup-bun removes the bun and the bunx it refused from ~/.bun/bin,
which is on this job's PATH, so the bun-primary case took away the Bun it refused; the
case after it took that pair away again before its own install and then refused the npm
bytes before anything was written in their place: this runner ends with no bun at all.
crane, changie, gotestsum and helm are held to the version they answer because their rows
pin the release tarball rather than the binary inside it. Each action extracts only after
the fetch verifies the tarball, so the corrupted cases do not replace the binaries the
head's installs wrote. jj is held to its row's own digest, which is of the installed binary.
golangci-lint, ShellCheck, Conftest and ORAS answer through mise, with each row's spec, and jv
passes and refuses as its reading asks, from the installs the head's own install-mise made of
their copies: the rig kept each aside while its control and its two cases ran, and put it back
only after it read that none of them left an install of the tool.

## The cold bootstrap of ORAS

ORAS installed on a runner that holds no client of a registry, with its primary behind the fault:
the bootstrap of the one OCI client this repository installs must not lean on that client, or on
another, to read its own copy. It runs after the reading above, so that reading is of the head's
installs, and it changes nothing a later step reads but ORAS's install, which it replaces with one
of its own copy.
The rig's `take-mise-install` takes ORAS's install away, so mise holds every tool `tools: rows`
installs but ORAS, and mise's own binary, from its copy, stays in place. Its
`hide-oci-clients` moves every oras, crane, regctl and skopeo that PATH finds out of PATH and
prints that none resolves; crane is the one the head's install-crane put there, and a runner
image may carry the others in a directory only root writes, which the rig moves with sudo. A
probe then reads the fault, as before the faulted installs, and marks the proxy's log.
install-mise with `tools: rows` must then install ORAS: mise's own install meets the fault and
names none of the failures the tool step stops on, so the step calls ci_tools_fetch of the oras
row, whose primary meets the fault too, and .github/scripts/ci-tools.sh's own curl reads the
copy in the package, holds it to the row's digest, and the step unpacks it and links it.
The rig's `restore-oci-clients` puts every hidden client back whatever that install did, and the
reading holds what it installed: `oras version` answers the row's version, the proxy refused a
request to github.com after the probe, and the rig's `held-member` holds the installed binary,
byte for byte, to the `oras` member of the payload `stage` fetched, which it holds to the row's
digest again first.
It installs with no seam, as the head's own installs do, and it carries no `continue-on-error`:
it must succeed, so it is none of the timed installs, and a failure of it fails the job there.
The tool-fallback-arm job runs the same case on arm64 after its own faulted install-mise.
Its reading uses the archive staged before the fault, so proving the installed member adds
no repeated network preparation.

## What the reading of the stand-in curl refuses

The reading of what the stand-in curl measured, before the fault stops, so that its own
refusal is this job's. It refuses the job for a stand-in that never reached PATH, which
leaves an empty log; for a job where no case kept the pinned ladder, or where more than
one did; for a kept measurement outside the window the rig holds it to; for more
fetches carrying CI_TOOLS_PROOF_FULL_LADDER than the bound the rig holds that count to,
which is a second step's `env:` carrying that variable, or a kept case that makes more
requests than it did; for a fetch that stayed on the ladder, spent one and then
failed, which is a fault shape the stand-in's rule did not recognise; and for a fetch
the stand-in shortened that then served the bytes, which is the reading that holds the
shorten-ladder step at its position. Every run of it that reads the log through prints
that count beside the bound, whether the reading passes or refuses.

## Why the fault stops before the last steps

The proxy stops with this job, and the steps after this one must not be routed through
it: the ci-ok-report step, `Report ci-ok when this job decides a merge-group run`, runs ./.github/actions/ci-ok-report, whose ci-ok-report.sh can read the run's jobs and post a check run with gh, which would otherwise
go through a proxy that is about to go. The rig writes the emptied variables, as it
wrote the proxy ones.
