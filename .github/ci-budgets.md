# CI budgets, and the notes behind them

The arithmetic every retried step and job of this repository's CI is budgeted by, and the derivations behind the budgets whose figures dispatch://INFRA-1545 set.
These notes were moved out of `.github/workflows/ci.yaml` when that file neared GitHub's 500 KB cap; since main's #3675 the derivations and histories of each workflow's own jobs and steps are in `.github/ci-notes/<workflow>.md` (`.github/ci-notes/README.md` says how), the router's own notes - how it selects jobs, what it caches and which runner a job takes - among them in `.github/ci-notes/ci.md`.
What stays here is what many files cite: the Retries note and the Budgets note, and the budgets whose arithmetic is derived once for several steps or jobs.
Each step's and each job's own arithmetic stays on its line in the workflow file, where a reader judging that budget sees it.

In these notes `this file` and `this workflow` mean `.github/workflows/ci.yaml`, where this text was written, and so does a bare `below` or `above` wherever the thing it points at is a step, a job or a comment of that workflow.
A job's steps now sit in the reusable workflow `.github/workflows/ci-job-<id>.yaml` that ci.yaml's job of that id calls (main's #2945), so a step or a step's comment such a pointer names is in that job's own file.
A pointer that means a passage of this note says so in its own words - `of this note`, `this section`, `further down` - rather than relying on this paragraph, because a legend read by a hundred pointers is only as true as its least checked one, and this one has been wrong in both directions already.

## The Retries note

Retries: every step below that gets something over the network makes five bounded attempts rather than one, the last starting 150 s after the first (dispatch://INFRA-1545, R1).
A transient fault (a dropped connection, a timeout, a 5xx, a 408, a 429) is retried at that floor, and one that lasts still fails the step after the last attempt; an answer no retry can change (a 404, a 401, a 403 that is no rate limit, a file of another sha256, a registry's manifest unknown, denied or unauthorized) ends the fetch at the attempt that got it, one request, or one download where a digest is checked, and the failure names the answer.
The loop lives in one place, .github/scripts/ci-retry.sh, which a step sources and then calls as `retry_fetch <what> <per-attempt bound in seconds> -- <command...>`;
that file's own header says why it is sourced rather than run, why each attempt is bounded on its own, and which line of each tool's standard error is an answer no retry changes (its default pattern, each line captured in .github/scripts/testdata/permanent-answers/).
The shared helper sends TERM at the attempt's bound and KILL after a five-second grace if needed.
GNU timeout's forced kill is reported as 124 only when its isolated diagnostic proves it sent KILL; BusyBox keeps its signal-derived status and the same bounded grace.
Where the verb is curl no helper is needed:
`--retry 7 --retry-all-errors --max-time <bound>` beside `-sSL` and `-w '%{http_code}'` makes 8 attempts whose last starts 127 s after the first for a transient fault and one for a 404 or a 403, and any status but a 2xx then removes what curl wrote and fails; `.github/scripts/ci-tools.sh#ci_tools_curl` carries the one full explanation of that spelling, the 5xx curl does not repeat and its `--retry-max-time 300` included:
every tool install of .github/ci-tools.yaml fetches through it, and the actions that fetch anything else write the options themselves in the same shape.
What retries is the download and never the work after it:
a job's Go modules come down in a `go mod download` step of its own, so no `go build`, `go test`, `go vet` or `go run` is ever re-run by a retry.
Write that step after the job's cache restore and before its first Go step, which is where it does the work;
every job that compiles Go carries such a step, whether its own `run:` body compiles Go or it compiles Go only through a script it calls or a composite action:
each job carries the step because a reader put it there, and review round 17 of dispatch://INFRA-1545 found two jobs that lacked the step.
A `go install` or `go run` of a `module@version` is not covered by that step at all, whatever the job downloaded first:
it builds from that module's own go.mod and reads no go.work, so it is a download site of its own and retries where it is written (review round 18 of the same issue).
The workflow steps use these bounds for each kind of fetch (dispatch://INFRA-1545):
a `gh api` read is bounded at 30 s an attempt, which is ten times the about 3 s one takes;
a release asset or release archive at 60 s, a download of tens of megabytes, the Bun release zip measured at 51,794,595 bytes;
a `bun install` or `bun add` at 180 s, unless its step sets a shorter bound through `.github/scripts/install-frozen-bun.sh`, against 20.70 s measured cold on a pod and 11 s in CI over 180 observations;
and a `go mod download` at 180 s, 1.6 times the 113 s of the slowest cold run measured (packages/envoy/infra;
packages/daemon 81 s, packages/envoy 77 s, each on an empty module cache on 2026-11-07).
That last bound is the tightest of the four against its measurement, and it is the one that can afford to be:
an attempt its bound kills leaves what it fetched in the module cache and the next attempt resumes from there, so a `go mod download` heals itself across a retry where a tarball fetch starts its bytes over.
Every other bound is derived from its own step's measured maximum and names it beside the call.
.github/actions/install-tmux, which the daemon-go and pi-envoy jobs' tmux steps call, and the zsh install of .github/workflows/dispatch-unit-repeat.yaml retry both apt phases through .github/scripts/ci-retry.sh, in e2e.yaml's spelling for the same runner image and the same indexes: five attempts, the last starting 150 s after the first.
.github/actions/install-zsh, which the claude-envoy and dispatch-ui-harness jobs call, runs no apt: it fetches two pinned packages through `.github/scripts/ci-tools.sh#ci_tools_curl`, whose ladder its own comment prices.
What bounds an attempt is the inner `sudo timeout`, not `timeout sudo`, so the signal reaches apt-get itself rather than a sudo holding it;
retry_fetch's own bound sits five seconds above it and backstops the sudo alone.
90 s for the index read and 120 s for one package of a few megabytes, both derived in .github/workflows/e2e.yaml's own apt step, which names the jobs those rates were measured in;
that derivation was .github/scripts/playwright-install.sh's head until the browser suite moved into an image this repository builds and took the script with it (cybermonklabs/legion#2938), and e2e.yaml is where it lives now.
Those apt installs cite it rather than repeating it.
The unpack after the download takes no network and stays bare, so an attempt the bound kills never stops a dpkg run part way.
The index read carries `-o APT::Update::Error-Mode=any`, which makes a failed index read fail the command instead of warning and exiting 0:
without it retry_fetch has nothing to retry.
A bound is per attempt, so a step's `timeout-minutes` is a sum of them fitted within its job's limit, as the Budgets note of this note sets out.
.github/workflows/ci-caches.yaml, which fills the families the Caches paragraph of .github/ci-notes/ci.md#the-router-every-check-a-pull-request-or-the-merge-queue-runs lists, carries the same rule at every download of its own.
Each surviving native `bun install --frozen-lockfile` step retries through `.github/scripts/ci-retry.sh` at 180 s per attempt.
Two lanes prove all of it against the fault it answers, rather than by reading, the jobs of .github/workflows/ci-job-download-retry.yaml, which ci.yaml's one download-retry job calls:
download-retry runs each of those sites — a curl of a release asset, install-omp's curl of its release archive through `retry_fetch` (a `mise install` until main's #4877), `bun add`, `bun install --frozen-lockfile`, `go mod download`, `bunx playwright install` and a `gh api` read
— behind .github/scripts/ci-fault-proxy.py, once with the proxy refusing for 60 s and then serving, where every site must recover, and once with it accepting the connection and sending nothing, where every site must end at its own bound instead of hanging;
download-retry-images, download-retry-images-apk and download-retry-images-worker do the same for the inline retries of the four Dockerfiles: download-retry-images builds the Envoy and held-port images and the browser image in its `browser` and `browser-apt` runs, download-retry-images-apk builds the Envoy and held-port images on alpinelinux.org alone as the legs of one matrix (`envoy-apk` and `heldport-apk`), and download-retry-images-worker builds the worker image once for each leg of its matrix.
The lanes are one ci.yaml job, gated on the download_retry output, and each lane is gated in that file on an input its caller fills from its own output, download_retry_sites or download_retry_images:
ci.yaml already calls close to as many unique reusable workflows as `.github/scripts/check-workflow-files.sh#CALL_LIMIT` allows, and a separate file for each lane would spend another call under that limit.
Their step-file declaration (target //.github/ci/jobs:download-retry_steps in .github/ci/jobs/BUILD.bazel) holds the retry loop, the fault proxy, the rig, the composite actions, the four Dockerfiles, and runtime inputs such as packages/envoy/go.mod.
That declaration records what the jobs read; it does not admit the manual-only caller through Bazel graph reach.
The job that proves a version is the one that builds with it.
The lanes, 118.6 minutes at the 90th percentile of the successful runs of dispatch://INFRA-1545's pull request (.github/ci-notes/ci.md#which-lane-a-job-runs-in-the-pull-request-or-the-merge-queue), run in a hand-started run alone, since R3 of dispatch://INFRA-4858/spec bars a pull-request job of 45 minutes or more:
`gh workflow run ci.yaml --repo cybermonklabs/legion --ref <branch> -f download-retry=true` starts all four jobs, with ci.yaml and ci-job-download-retry.yaml as they stand at that ref, and off main its ci-ok reports as `ci-ok (dispatch)`.
download_retry, download_retry_sites and download_retry_images are 'true' there and 'false' on every other run, whatever the change touches or the labels say: a pull request, `lane:download_retry` on it included, a large pull request's approval-time run (`pull_request_review`), a merge group, ci.yaml's daily scheduled run (`schedule`), and a dispatch without that input, `every-job=true` and a dispatch of main or a tag among them
(.github/ci-notes/ci.md#the-four-jobs-that-prove-the-retries-run-only-in-a-hand-started-run).
download-retry took 116.5 minutes at the head of dispatch://INFRA-1545's pull request, and a queue that waited for its two hours would hold every group behind it that long.
A change to a bound or a budget is proved against the fault by a hand-started run at its head, about two hours of it; at a pull request's head that run drives checks #0946ed09, #23856666 and #55bc6685 (dispatch://INFRA-1545, T7).
The test is in those outputs rather than in the job's `if:` because an `if:` that declines a run leaves the job selected and skipped, and .github/scripts/ci-ok.sh fails a selected job whose result is not success, reading that skip as a disagreement between the filter and the `if:` the author must fix;
it admits a skip only for a job `changes` did not select, which is what 'false' makes this one.

## The Budgets note

A job's limit comes from `main`, never from its steps' retry arithmetic (R7 of dispatch://INFRA-4858/spec; owner's answer dispatch://INFRA-1310/ask/8be4b3c9-459a-4af9-96e8-6bb82a1e7114):

- Every job's `timeout-minutes` and `JOB_TIMEOUT_MINUTES` equal `main`'s limit, matched by job id whatever file the job lives in. For a matrix job whose limit is a per-row field (`.github/workflows/e2e.yaml#proof` from `.github/e2e-scripts.json#timeout_minutes`, and `.github/workflows/dispatch-unit-repeat.yaml#repeat`), each row keeps `main`'s row.
- A new job, one with no job of its id on `main`, that runs on a pull request, a merge group or a push to `main` takes at most 45 minutes (`.github/workflows/ci-caches.yaml#bun` takes 45; `bun-superseded`, already under 45, keeps 26).
- The four hand-run jobs of .github/workflows/ci-job-download-retry.yaml (download-retry, download-retry-images, download-retry-images-apk, download-retry-images-worker) keep their limits, and their steps keep their own retry arithmetic.

Every retried step carries its own `timeout-minutes` (and `STEP_TIMEOUT_MINUTES` where it reaches `.github/scripts/gh-read.sh`), sized from its own retry arithmetic and fitted inside its job's limit:

- A retried download's worst case is five attempts at its own bound plus five seconds of kill grace each, with the helper's waits of 10, 20, 40 and 80 s between them, `5 x (<bound> + 5) + 150 s`; or, where curl makes the attempts itself, eight at its own bound with curl's waits doubling from one second, `8 x <bound> + 127 s`.
- A third worst case comes from `.github/scripts/ci-tools.sh`: `.github/scripts/ci-tools.sh#ci_tools_curl` and `.github/scripts/ci-tools.sh#ci_tools__curl_held` pass `--max-time "$max_time"`, the manifest row's own field. One failing `ci_tools_fetch` of a ghcr-mirror row with a release asset runs each of those two curls twice, `2 x 427 = 854 s` each, giving `1708 s` in all (four ladders: the release asset, the ghcr token, the package blob request and the redirect target read, each priced at the ceiling the `--retry-max-time` block of .github/scripts/ci-tools.sh derives). A site naming one `ci_tools_fetch` is charged `1708 s` whichever row it reads (arm64 rows included).
- Two composite-action sums follow from that figure: `.github/actions/setup-bun` sources the helper in two steps (`2 x 1708 = 3416 s -> 57 min`), and `.github/actions/install-jj` adds its `mise install` `retry_fetch` (`3416 + 475 = 3891 s -> 65 min`). One call on its own is `1708 s -> 29 min`. A script that loops over rows sums its rows' calls.
- A step's own retry arithmetic limit is the next whole minute strictly above the sum of its calls plus whatever unretried work it holds (`floor(seconds / 60) + 1`). Equal is not enough: in run 42386541065's job 128445139635 a 300 s `gh api` ladder under `timeout-minutes: 5` beat the runner's kill by four milliseconds (17:22:16.7444966Z against 17:22:16.7483230Z), so a step needs at least one second over its arithmetic to report its own `::error::` line before GitHub cancels it.
- The step rule, once: a retried step's `timeout-minutes` is a whole number of minutes, `min(arithmetic, max(most that fits, floor), job limit)`. That is its own retry arithmetic limit where that fits inside its job's limit less the job's other measured work; else the most that fits there, `floor((job_limit_s - other_work_max_s) / 60)` whole minutes, but never below the step's floor; and never above the job's limit. Step limits are not job ceilings, so a step limit may rise inside its job, up to the job's limit.
- The floor is the next whole minute strictly above the step's longest successful run in 7 days (where no run in those 7 days ran it, its longest measured run) plus the whole ladder of its slowest-recovering call against a host that answers at once, so the full ladder (five attempts, the last at least 120 s after the first) runs inside the step and the measured minute of HTTP 504 passes. The ladder is the helper's waits and five failed attempts, `150 + 5 x a` (the same for the inline retry of a Docker build), or curl's waits and eight failed attempts, `127 + 8 x a`. `a` is one failed attempt's time against a host that answers 504 at once, the longest of its kind in the fault lanes' recovering runs (run 47321750565's sites job 145010608718): 55.89 s for `bun install`, and for a package manager or an image pull the lanes do not fault; 7.79 s for a Go module download; 2.47 s for Playwright's install; 1.73 s for `bun add`; 0.24 s at most for a one-file HTTP read (curl, gh, crane, npm view). So the ladder is 429.5 s, 188.9 s, 162.4 s, 158.7 s, 150.6 to 151.2 s, and 128.0 s for curl's eight attempts. Where the floor passes the job's limit, the step takes the job's limit: a fault there can stop the job at its limit, which the owner accepted (dispatch://INFRA-1310/ask/f15b87c1-8250-48d3-b38c-7d7325ae2d65). A host that holds every attempt open is a sustained outage, which the step's limit and the job's limit stop.
- A step that no run has measured has no floor and takes the most that fits until a run measures it; a job that no run has measured has its whole limit as room. `.github/e2e-scripts.json#run_timeout_minutes` stays at least one minute under its row's `timeout_minutes`, which `.github/scripts/select-e2e-proofs.sh` holds it strictly below.
- Each step's comment names the term that decides its limit: its own arithmetic; the most that fits (cut to fit, with the job's other measured work and its run); or its floor (its longest run, with its job id, and its ladder), capped at the job's limit where the floor passes it.

The ci-ok report allows one minute more than the next whole minute strictly above its retry arithmetic:
its arithmetic is `ci-ok-report.sh`'s two `gh api` reads (the run's jobs and the tip of the queue's branch) and `post-check-run.sh`'s POST of the check run, `3 x (5 x (30 + 5) + 150) = 975 s`, plus two calls of `.github/scripts/runner-shutdown.sh#runner_shutdown_kills` (`2 x (325 + 505) = 1660 s`, each one check-runs read at `5 x (30 + 5) + 150 = 325 s` and an annotations loop bounded at `180 + 325 = 505 s`): `2635 s` in all. Its full arithmetic limit is 45 minutes (`2700 s`, one minute over 44 so the report posts the required `ci-ok` check rather than losing it between ladders), fitted inside each job by the step rule above, with `STEP_TIMEOUT_MINUTES` set equal to that step's `timeout-minutes`.
A stated limit (also in `gh-read.sh`'s header): a rate-limit wait on one call is held to the step's limit with that call's own ladder and 30 s after it, not with later calls, so a wait followed by 5xx answers on later calls can still reach the step's limit, which the runner reports as a step timeout and never as a pass.
The `ci-ok` verdict step in `ci.yaml` sources `runner-shutdown.sh` alone and makes one call (`325 + 505 = 830 s`), so its arithmetic limit and `STEP_TIMEOUT_MINUTES` are 14 minutes.
## The ci-images job's ceiling and the tool copy

THE RULE, ONCE.
A script in the ci-images job that loops over manifest rows takes a part, and one helper, the one reading of the split, gives each part its rows: `.github/scripts/ci_images.py#mirror_part_rows` (`.github/scripts/ci_images.py#IMAGE_COPY_PARTS` = 3) for the image copy, and `.github/scripts/ci-tools.sh#ci_tools_mirror_rows` (3 parts per machine) for the tool copy.
Parts are contiguous chunks in the manifest's own order: with n rows and N parts, part p (1..N) takes rows `(p - 1) * ceil(n / N) .. p * ceil(n / N) - 1`, so no part holds more than `ceil(n / N)` rows and every row goes to exactly one part.
Each helper refuses a part outside its range and a part whose chunk is empty, naming the part given and the range in a `::error::` line, so a step can never read nothing in silence.
Each copy step's retry arithmetic is priced at a cold fill of its own part's rows, and each step's `timeout-minutes` is fitted inside the job's 25-minute `main` limit less the job's other measured work (`.github/ci-budgets.md#the-budgets-note`).
The comments beside each copy step in `.github/workflows/ci-job-ci-images.yaml` cite this section with a `# why:` line and state the step's arithmetic and its fit inside the job.

THE IMAGE COPY (`.github/scripts/mirror-ci-images.sh`).
Each copied row of `.github/ci-images.yaml` costs: its unretried initial `crane digest`, bounded at 60 s (`timeout 60`), because go-containerregistry's default transport sets dial and TLS-handshake timeouts with no response-header timeout; `crane copy` at `5 x (300 + 5) + 150 = 1675 s`; and the read-back `crane digest` at `5 x (60 + 5) + 150 = 475 s` — `60 + 1675 + 475 = 2210 s` per copied row.
A `built` row counts in the split and costs 0 s, because this script copies nothing and reads no registry for it.
Each tagged `library/golang` row adds one `crane config` ladder of `5 x (60 + 5) + 150 = 475 s`, read in either the held branch or the copied branch, never both.
The rows are the `.github/ci-images.yaml#images` list, and `.github/scripts/ci_images.py#mirror_part_rows` gives each part its rows.
Each image-copy step's sum beside its key in `.github/workflows/ci-job-ci-images.yaml` names its part's rows and prices them, so a row added to that file moves the sum of each part whose rows it changes, and no figure here.
One step for every row would wait, cold, for the parts' sums together, past the 360-minute hosted-job limit.

THE TOOL COPY (`.github/scripts/mirror-ci-tools.sh`).
Every request `.github/scripts/mirror-ci-tools.sh` makes rides the one ladder `.github/scripts/ci-tools.sh` holds (dispatch://INFRA-1545, R2), and each costs the ceiling `.github/scripts/ci-tools.sh` derives for that request's own bound in the block on its `--retry-max-time`
— 397 s at the 30 s a request carrying no asset bytes is given, 427 s at the `max_time: 60` of a request that carries them — and this paragraph derives neither.
A ghcr-mirror row a run fills costs nine requests, none of its HEADs following a redirect
— the two HEADs that read its state, the asset, the layer's POST and PUT, the config's POST and PUT, the manifest and the read-back, two of them carrying the asset's bytes
— which is `2 x 427 + 7 x 397 = 3633 s`.
Each step adds its one `pull,push` token request, 427 s.
Which rows a step fills is read by `.github/scripts/ci-tools.sh#ci_tools_mirror_rows`, the one reading of both the machine split and the part split:
an `-aarch64` row is aarch64's and any other x86_64's, as the install actions read it from `uname -m`, and an asset the row's copy is filled from that names a machine must name that one, as release assets do.
A row whose asset names no machine, where both machines run the same bytes, is machine-neutral when its name is no `-aarch64` row's: it is x86_64's alone, so one copy and one digest serve both machines, and no aarch64 step fills or checks it.
It refuses, by name and in every run, a ghcr-mirror row the two readings do not agree on, a row whose name or asset names a third machine (riscv64, s390x, ppc64le, i386, armv7 and the other words its THIRD list holds), and a machine no row is built for.
The tool-fallback job's two blob checks call it with no part to read each machine's whole list; `.github/scripts/mirror-ci-tools.sh` passes the part.
At this head x86_64 holds 11 ghcr-mirror rows (crane, changie, gotestsum, mise, jj, elan, quint, quint-evaluator, apalache, temurin-jre and helm) and aarch64 holds 9 (the `-aarch64` rows of crane, changie, gotestsum, mise, jj, elan, quint, quint-evaluator and temurin-jre; helm has no arm64 row, and apalache's asset, `apalache.tgz`, names no machine, so its one row is machine-neutral).
One step for x86_64 alone would wait, cold, for `427 + 11 x 3633 = 40390 s`, and one for aarch64 alone for `427 + 9 x 3633 = 33124 s`, both past the 360-minute (21600 s) hosted-job limit.
Two parts would give x86_64 a part of `ceil(11 / 2) = 6` rows, `427 + 6 x 3633 = 22225 s`, which is past that limit on its own; three parts give no part more than `ceil(11 / 3) = 4` rows, and `1500 + 14959 = 16459 s` is under it.
Both machines take the one count of parts.
In three parts per machine (six steps):
x86_64 part 1 takes 4 rows (crane, changie, gotestsum, mise), `427 + 4 x 3633 = 14959 s` -> 250 min;
x86_64 part 2 takes 4 rows (jj, elan, quint, quint-evaluator), `427 + 4 x 3633 = 14959 s` -> 250 min;
x86_64 part 3 takes 3 rows (apalache, temurin-jre, helm), `427 + 3 x 3633 = 11326 s` -> 189 min;
aarch64 part 1 takes 3 rows (crane-aarch64, changie-aarch64, gotestsum-aarch64), `427 + 3 x 3633 = 11326 s` -> 189 min;
aarch64 part 2 takes 3 rows (mise-aarch64, jj-aarch64, elan-aarch64), `427 + 3 x 3633 = 11326 s` -> 189 min;
aarch64 part 3 takes 3 rows (quint-aarch64, quint-evaluator-aarch64, temurin-jre-aarch64), `427 + 3 x 3633 = 11326 s` -> 189 min.

THE JOB CEILING AND THE PACKAGE READ.
The `ci-images` job keeps `main`'s 25-minute limit (1500 s, above the 25 s measured maximum of its image half alone), and every retried step in `.github/workflows/ci-job-ci-images.yaml` carries its arithmetic where it fits or is cut to the most that fits inside 25 minutes less the job's other measured work.
A run where several copy steps meet an unresponsive registry is a sustained outage, which the job's 25-minute limit stops.
The package read step's own arithmetic is beside its key in `.github/workflows/ci-job-ci-images.yaml`: its reads are urllib's and subprocess's inside `.github/scripts/check-ci-images.sh`.

## The tool-fallback-arm job

The same two halves of the Bun install, proved again on an arm64 runner. .github/actions/setup-bun's bun-second-source step selects a row from `uname -m` — `bun-linux-aarch64` here
— and reads .github/ci-tools.yaml through .github/scripts/ci-tools.sh, which needs python3 with PyYAML.
Every job of ci.yaml that runs on ubuntu-24.04-arm and installs Bun makes that same read, so a runner image without PyYAML fails all of them;
what this job adds is the second half, the install from npm when the release asset serves nothing, which no other arm64 job drives and which the arm64 leg of .github/workflows/release-envoy-listener.yaml would otherwise meet first, on a push to main and so only after a merge.
It proves both halves: the healthy path, where the release asset serves Bun and the action's setup-bun step holds it to the aarch64 row, and the npm path, under the fault the tool-fallback job uses, where the release hosts answer nothing and the second source serves the same binary.
Each half ends in a reading of what this runner holds, printed for a person reading the run:
the machine, the version, the path, the row's own pins, and what ci_tools_verify reads that binary as against the row.
The npm half says which source served it as well, because neither the version nor the digest can:
the release asset and the npm package are one binary by design, so a run where the release host answered after all would read exactly as a run where npm served.
What says it is the fault proxy's own 504 for github.com after the probe, the refusal that sent the install to its second source.
The `ci-tools:` line the install wrote would say it too, and no step can read it:
a composite action writes that line to the job's log, which no later step reads.
The tool-fallback job's comment about the Actions cache holds here too:
the wrapper passes no-cache for every job whose id starts with `tool-fallback`, so no call of it in this job can be served by the cache either, on any event and any ref.
The npm half takes ~/.bun/bin away before its install all the same, so no Bun the healthy half left behind satisfies it.
The `tool_fallback` output selects this job as it selects `tool-fallback`: both drive the same actions over the same manifest through the same helper, so one output decides both and neither can drift from the other.
This job's `if:` tests that output and no other, which is where ci-ok reads its class (.github/scripts/ci-ok-classes.jq), and its Bazel unit `tool-fallback-arm/tool-fallback-arm` declares `//.github/ci/jobs:tool-fallback-arm_steps`.
After the Bun halves it proves the other arm64 rows the same way (main's #4313, and main's #5988 for gotestsum-aarch64): crane-aarch64, changie-aarch64, gotestsum-aarch64, mise-aarch64, jj-aarch64 and elan-aarch64, each installed once from its release asset and once under the fault, where each must read its ghcr copy and each install's own 504 is read after a probe of its own (the called file's comments say how).
Those faulted installs read the copies the ci-images job fills, so this job needs that job for order and carries `!cancelled()`, as tool-fallback does and for the reason that job's comment gives.

The job keeps `main`'s 45-minute limit (`.github/ci-budgets.md#the-budgets-note`).
Measured runs sit far inside 45 minutes: in five green runs on 2026-11-10 with the Bun halves alone, it took 41 to 50 s (jobs 129726973920, 129733754662, 129745140461, 129743510021 and 129721254112); in run 44073112404 (2026-11-17) with the arm64 rows' cases it took 76 s; in run 46174465045 (2026-11-28, job 141072607517) with the gotestsum-aarch64 cases it took 71 s; and in the runs of dispatch://INFRA-1545's pull request it took at most 278 s.
The faulted Bun install reads `ci_tools_fetch_fallback` (`.github/actions/setup-bun/action.yml#ci_tools_fetch_fallback "$row" "$HOME/.bun/bin/bun"`), which reads the second source alone and tries no primary (`.github/scripts/ci-tools.sh#ci_tools_fetch_fallback()`), so in job 129743510021 only the faulted setup-bun (32 s for the 107 MB npm download) took more than 3 s.
The Bun halves run before this job's stand-in curl and serve as the control for the stand-in curl the tool-fallback job uses.

Each retried step carries its own retry arithmetic where that fits inside 45 minutes less the job's other measured work (29 minutes for one `ci_tools_fetch`), or is cut to the most that fits (40 minutes for `setup-bun`, `install-jj`, and the ci-ok report).
None of the install steps carries `continue-on-error`, so a held install fails loudly at its step limit and uploads the job log.

## The download-retry job's rig

Proves the retries of this workflow against the two faults they answer:
a host that refuses for a while and then serves, and one that accepts the connection and sends nothing.
Both are injected by .github/scripts/ci-fault-proxy.py in front of one step at a time, and every site below is the real composite action or the real install command, never a copy of one:
a copy would prove a loop, and what is under test is the site (dispatch://INFRA-1545, T7, checks #0946ed09 and #55bc6685).

Each site is three steps: one that starts a proxy of its own, probes it and prints its address, the site itself with that address in its own `env:` and nowhere else, and one that reads the proxy's log and prints which site it was, how many attempts reached the proxy, how far apart the first and the last were, and the seconds the step took against its budget (.github/scripts/download-retry-proof.sh).
The proxy variables are each step's own because a job-wide pair would reach every JavaScript action after it, the actions/upload-artifact inside .github/actions/ci-ok-report among them;
the step before the report checks that this job's environment holds none of them.

The one proxy variable this job does write for every step is the bypass, emptied: the first step below writes `no_proxy=` and `NO_PROXY=` to $GITHUB_ENV.
A pod of this build carries `no_proxy=*` and `NO_PROXY=*`, and a star is every host:
a client honouring either one fetches from the real host with the proxy sitting there untouched, so the site passes in about no time having met no fault, which is exactly what this job exists to prove it meets.
A GitHub runner leaves both unset today, so nothing here changes what the sites read;
what the step buys is that nothing a runner image ever sets can void the whole job in silence.

$GITHUB_ENV and not each step's own `env:`, for three reasons.
An `env:` map may hold one spelling of a name and not two (the run that proved it is named further down), and one spelling does not answer for the other:
a runner applies the map case-sensitively, so a `no_proxy: ''` beside an inherited `NO_PROXY=*` leaves the bypass live for every client that reads the upper-case one, Go's among them.
An `unset` written into a `run:` cannot reach the six sites that are `uses:` steps of a composite action.
And the probe runs in a step of its own in ci.yaml, so only a clearing the whole job carries makes its reading evidence about the step that follows it.
An emptied variable is no proxy and routes nothing, which is why the `clear` step before the ci-ok report refuses a proxy variable that carries a value and accounts for an emptied one rather than refusing it.

Clearing the bypass is necessary and not sufficient
— a client with a proxy configuration of its own bypasses with those variables cleared
— so each site's proxy is probed before the site runs, in the step that starts it:
one request to a host the fault names, which must be refused, and one to that same host under the reserved `.invalid` suffix, which the proxy must answer itself.
The pair is printed as it was read, the proxy's own log line for each request beside it, and the step fails naming which of the two was wrong.
A bypass then shows in the evidence whatever caused it:
a bypassed request reaches the real host and leaves no line in the proxy's log at all, so no reader has to reason about which client honours which variable.
The report step prints that pair again beside its own result, with the proxy's own line for the site's first faulted and first answered request.

Each step sets the lower-case pair alone.
GitHub reads an `env:` key case-insensitively and refuses a map that holds two spellings of one name, so http_proxy and HTTP_PROXY together do not start the workflow at all:
run 42367176473 of this repository failed before any job, with no job record of its own.
The upper-case pair is not needed, measured on 2026-11-07 against ci-fault-proxy.py with the lower-case pair alone set:
`bun install` answered `ProxyConnectFailed (504)`, `gh api` answered `Gateway Timeout`, and `go mod download` answered `Gateway Timeout` for proxy.golang.org.
curl reads the lower-case spelling for a plain-HTTP fetch and either for an HTTPS one, so one pair serves every client here.
That refusal is the parser reading one `env:` map, which is why the bypass this paragraph describes is cleared through $GITHUB_ENV instead:
an environment file is lines and not a map, so it carries both spellings of no_proxy without the workflow refusing to start.

A proxy per site, not one per job: a recovery window is counted from the proxy's first moment, so a second site under the first site's proxy would run after that window closed and would meet no fault.
install-changie, install-omp and the Go download run once per outage of their call's chain instead, each run faulting its outage's host, most of them with a window of its own (the `--per-host-window` option of ci-fault-proxy.py) which the site's own first request opens and the rig's probe never does, and the proxy.golang.org run with one window over every host, so that `|direct` cannot answer for the retry:
one window from the proxy's start had closed before those calls first reached release-assets.githubusercontent.com behind github.com's redirect, and storage.googleapis.com and sum.golang.org behind proxy.golang.org (round 63 of dispatch://INFRA-1545), and faulting a chain's hosts together made the calls meet their windows as a series no real outage is (round 64).
.github/ci-notes/ci-job-download-retry.md, "The sites lane's arms with a window per host", derives each run's budget and says what its report checks beyond the rest.

Every site carries continue-on-error, and its report step is what passes or fails the job:
under the stalling fault a site is supposed to fail, after five bounded attempts, and under the recovering one it is supposed to succeed.
Only the report knows which, so only the report decides.
The stall half's `::error::` annotations are the retry helper saying it exhausted its attempts, which is the behaviour under test.

The recover half runs first, on a runner whose caches are empty, and one step then empties what it filled, as a step between the Go runs empties the module cache for each:
a download that reads a warm cache never reaches the network, and a fault no download meets proves nothing.
The stall half's reports hold that cleaning to account — a site that fetched nothing ends in seconds, under the floor its attempts' sleeps alone cost.

No matrix, though two lanes would halve the wall time:
ci-ok's report is one artifact per job id (`ci-ok-<job>-<run attempt>-<status>`, .github/actions/ci-ok-report), so two lanes would upload one name twice, and ci-ok.sh fails a reported job that is in none of ci-ok's classes, which a lane's name can never be: the classes are read off the `if:` of each job of ci.yaml (.github/scripts/ci-ok-classes.jq), and a lane is a job of the file that job calls.

The four hand-run jobs of `.github/workflows/ci-job-download-retry.yaml` keep their limits (280, 282, 135 and 356 minutes) so their injected recover and stall arms finish; each retried step inside them carries its own arithmetic limit, which fits inside its job's limit.
Each site's budget in that job carries 20 s more than it did before the probe:
`report` measures a site from the moment its proxy started, and the probe's two requests are made between the two, each bounded at 10 s by the rig's PROBE_BOUND.
Only a stalling fault spends a whole bound
— a 504 and the proxy's own 502 are both immediate
— but the term is the bound either way, since what a budget may not do is depend on the fault answering quickly.

A recover site's budget is the ladder its own retry guarantees, the same figure its stall twin carries:
every attempt at its bound plus the shared helper's five-second kill grace, the sleeps between them, the probe and a minute.
The six runs of one outage each, install-changie's two, install-omp's two and the Go download's two, carry their ladder's sleeps, the call measured at fbcc6647 and the probe instead (153, 178 and 310 s).
THE RECOVER ARM CHECKS THAT THE RETRY RECOVERS - the step succeeds through the fault - AND NOT HOW FAST A SITE RECOVERS, nor that each attempt holds its bound, which the stall arms check;
each run of one faulted host also checks that its site met that host and that the call passed on a retry, before its last attempt.
Its report also holds the step's time to this budget, and in the four arms that carry their stall twin's figure that can never fire:
the faulted step's own `timeout-minutes` and the 20 s probe come to no more than the budget (install-claude-code and the workspace install 1100 s against 1155 s; Playwright 1700 s against 1755 s; the gh read 380 s against 405 s), so the step's own key ends it first.
The six runs' budgets are under their steps' keys with the probe, install-changie's 1760 s, install-omp's 500 s and the Go download's 1100 s, so their reports can fail them first.

The rule the recover arms' budgets were written to until round 30 of dispatch://INFRA-1545 was that an attempt in flight when the window closes runs to its bound and the next one succeeds, so each carried two bounds.
Two readings of the workspace install broke it:
250 s at round 29's head, one hung attempt more than that model allows, and 616 s in run 43357362345, where attempts 1, 2 and 3 each reached their 180 s bound
— attempts 2 and 3 having started after the fault had cleared, on a healthy network
— and attempt 4 installed.
The step succeeded both times, so the retry held; what was false was the arm's model of recovery.
All seven recover arms carried that rule; four now carry their stall twin's budget, and the other three are the six runs of one outage each.

Each stall site ends at its own bound plus the shared helper's bounded kill grace instead of hanging: five attempts of the helper's loop, or curl's eight bounded transfers, and then the step fails.
The floor is what the sleeps between the attempts cost on their own (10 + 20 + 40 + 80 for the helper, curl's 127 for its eight), so a step that ended under it did not make its attempts;
the budget is the attempts at their bounds plus the shared helper's kill graces, those sleeps, the probe's two bounded requests and a minute, so a step that ended over it did not hold those bounds and graces.
The probe is in the budget because `report` measures a site from the moment its proxy started, and the probe is made between the two;
under the stalling fault its faulted request spends its whole 10 s bound, which is the reading
— a host that answers at once is the proxy bypassed.

## The ten stalls of install-changie

Ten stalls, and they are TWO LADDERS OF FIVE rather than one ladder of ten:
install-changie fetches through `ci_tools_fetch`, which reads the release asset first and the copy in the package second, and the stalling fault meets both halves (the asset on github.com, the blob behind ghcr.io's redirect to pkg-containers.githubusercontent.com, faulted by suffix in .github/scripts/ci-fault-proxy.py).
Against a host that spends every attempt's whole bound each ladder is five attempts, at 0, 62, 124, 188 and 256 s, the set .github/scripts/ci-tools.sh's own block derives;
against the RECOVERING fault an attempt ends the instant the proxy answers, so all eight are made, which is what the recovering arm reads.
THE STEP'S ASSERTIONS ARE READ FROM A RUN UNDER THE 300 s BOUND, not the 120 s bound's:
ten reaches from +15 s to +586 s and 646 s of step (run 43202546798, job 131129681795), against a floor of 640 s and the budget its own rule's 710 s.

640 s is the mechanism's own minimum and not a measurement, which is why it sits a few seconds under the readings and is no timing bet.
Every term of it is a bound this fault forces to be spent in full - the probe's faulted request to its 10 s PROBE_BOUND, then each stalled attempt to its `max_time` and each wait between them - so the floor is 10 + 2 x (5 x 60 + 15) s:
two ladders of five attempts, with 1 + 2 + 4 + 8 s of waits inside each.
What trips this floor is a run that ends EARLY: fewer attempts, or attempts that do not reach their bounds, which is exactly the regression it exists to catch.
The readings sit just above it, as they must, and they are read on two clocks that must not be confused:
`report` measures from the proxy's own start and so includes the probe, while a step's own duration does not.
On report's clock, which is the one this floor is compared with, run 43202546798's job 131129681795 reached the proxy ten times, from +15 s to +586 s, and the step ran 646 s.

THE FOUR THIS SECTION ASSERTED UNTIL ROUND 28 OF dispatch://INFRA-1545 WERE THE 120 s BOUND'S, and they are kept here because they are what makes the floor's purpose plain.
At `--retry-max-time 120` a stalling host gets two attempts a ladder, 61 s apart, so the whole drive was four stalls ending at about 258 s:
run 42573254973's job 129015393389 read them at +15, +76, +137 and +198 s, and a drive of this action's body on this issue's pod read 255 s on report's clock and 244 s on the step's own.
At `--retry-max-time 300` the same host gets five a ladder, at 0, 62, 124, 188 and 256 s.
So the assertions that were right at the old bound PASS THE OLD BOUND AND NOTHING ELSE:
four stalls and a floor of 252 s are met by a revert to 120, which is what made this arm a tautology once the bound moved, and why it now asserts ten and 640.
Both halves of that were driven against `report` before round 28 pushed:
with four stalls at 258 s it refuses, naming `the proxy was reached 4 time(s), fewer than the 10 attempts the retry makes` and `it ended after 258s, under the 640s its attempts' sleeps alone cost`, and with this head's ten at 646 s it passes.

An earlier reading of the old run called those four one ladder and asserted 2 with a 123 s floor.
That number passes a step whose retry is gone, because the fallback's own single attempt is the second stall:
it was the fixture of this site, which has one source, that made the mutation look as though it bit.

So the mutation is driven on the step itself.
On this issue's pod, with this action's own body run under a `--mode stall` proxy at the 120 s bound:
as it shipped then, the proxy is reached 4 times, at +11s, +72s, +133s and +194s, the step ends at 244 s and the report prints `as this mode promises` and exits 0;
with the retry taken out of `ci_tools_curl` in a scratch copy (`curl -fsSL --max-time "$max_time"`), the proxy is reached twice, at +11s and +72s - one attempt per source - and the report refuses it.
The pod reads the same stalls the runner does, which is also what settles the earlier account of a figure that differed by machine:
it differed by how many of the two ladders the drive ran.

## The download-retry-images job's rig

The same recovering fault, inside the four Dockerfiles whose network RUN lines carry the inline retry (dispatch://INFRA-1545, T7, check #23856666).
The rig spans three jobs: download-retry-images builds the Envoy and held-port images and the browser image in its `browser` and `browser-apt` runs, download-retry-images-apk builds the Envoy and held-port images on alpinelinux.org alone as the legs of one matrix (`envoy-apk` and `heldport-apk`), and download-retry-images-worker builds the worker image once for each leg of its matrix, each leg a runner job of its own. One job holding even the Envoy, held-port, browser (`browser` and `browser-apt`) and worker builds would come to 1400 + 4442 + 3539 + 3022 + 3022 + 18693 = 34118 s (its base pulls, smoke build and rig steps, then each build's report budget, every inline ladder in them priced at `5 x (<bound> + 5) + 150 s`), above the 360 minutes GitHub gives a job on a hosted runner; .github/ci-notes/ci-job-download-retry.md#each-image-builds-budget-the-gates-price-for-that-build derives each budget and the three keys.
Each build's proxy runs ci-fault-proxy.py with `--coalesce-outage-gap <G>`: the first request of a listed host opens an outage that answers 504 for 60 s, a host first reached while it is open joins it, a host first reached less than G s after it ended is passed on, and the first host reached G s or more after it ended opens the next outage, however late in the build that comes.
A call that meets listed hosts one after another meets one outage, as a real outage is, where a window per host (round 63) spent its ladder on each in turn.
G is 190 s for the Envoy image, 290 for the held-port image, 380 for the browser image and 230 for the worker image: 80 s, the inline retry's last sleep, plus the longest single attempt of a retried call in that arm's own builds, rounded up to the next whole 10 s.
Every RUN line of a Dockerfile that reaches a listed host is meant to meet a fault in some run of its arm, which is why each image is built in more than one run (the Envoy and held-port images once in download-retry-images and once in their leg of download-retry-images-apk's matrix, the browser image in its `browser` and `browser-apt` runs, and the worker image once for each leg of download-retry-images-worker's matrix), and the lines no run faulted at the head the note names are stated: .github/ci-notes/ci-job-download-retry.md#the-image-arms-outages-and-their-coverage.
Each report prints, beside the requests its proxy passed on by host, the requests it faulted by host, with the second each host's first request came after the proxy started, and the outages the proxy opened and the hosts it left within G.
Each report also reads its build's own log, BuildKit's plain progress, which `build` keeps beside the job log, and the rig builds the committed Dockerfiles themselves, never a copy of them:
each inline retry() prints `retry: <what>: attempt <k> of 5 failed` on stderr for each attempt that fails, from an echo in the one definition of it each of those Dockerfiles writes, and the report prints each call that failed an attempt with the last attempt it reached.
THE ATTEMPT CHECK OF AN IMAGE BUILD fails a build where a call's attempt 4 of 5 failed, since its last attempt then ran, and where a ladder printed `<what> failed after 5 attempts`, except for each such address of a fetch() that it lets through (below);
and where the log holds no attempt line at all, since then the fault reached no retried call of the build.
The attempt check lets through an address of a fetch() that tries several in turn (the worker image's tar stage) that ran out on a host for which the arm's proxy refused or stalled no request, where the RUN printed that it moved on and a later address of the same call then passed with an attempt to spare: a host down for hours that the proxy did not fault says nothing about whether a ladder outlasted the injected minute, and the report names each such address in a line of its own, with each failed attempt's seconds and curl's error.
An address on a host the arm faulted, the last address of a fetch(), and an address whose later address passed on its last attempt fail the check as any other call does.
A build reads none of the runner's environment, so each one is passed the proxy as http_proxy and https_proxy build arguments:
those are Docker's own predefined build arguments, which BuildKit sets as environment variables of every RUN and keeps out of the cache key, so no Dockerfile names a proxy anywhere.

How a build reaches the proxy: a RUN runs in a network namespace of its own, where 127.0.0.1 is the build container and not the runner, so the proxy binds to the docker bridge's gateway (ci-fault-proxy.py's --bind, resolved by `start --bind docker-bridge`) and the build is given that address.
The gateway is the build container's default route and needs no entitlement, where `--network=host` would need one the default docker driver does not grant.

What is faulted is what each build fetches, and never ghcr.io:
a FROM is resolved by the daemon, which reads its own configuration and not these build arguments, so no base image pull meets the fault.
download-retry-images pulls its builds' bases first, unfaulted, and builds the smoke image the held-port wrapper builds on first too, with no proxy at all;
download-retry-images-apk and download-retry-images-worker let BuildKit pull their builds' bases inside the build, as worker-image.yaml's own build does.
Every one of those bases is an image this repository publishes, so a failed pull is seen and not retried over.
Each faulted build is --no-cache, since a reused layer fetches nothing and would meet no fault, and exports nothing (--output type=cacheonly), since nothing reads its image.
The unfaulted smoke build alone is --load into the runner's own daemon, because the held-port builds take that image as their base.
Nothing is pushed, and no registry credential is held.

The builds are run through .github/scripts/download-retry-proof.sh rather than written into these steps, because .github/scripts/check-image-trigger-paths.sh refuses any image build it can read in a run step and cannot be told otherwise, and docker/build-push-action
— the one form it reads — would hold this job's trigger paths to everything the four builds read, which is the wide filter this narrow gate exists to avoid.
That check still proves the triggers of the builds that publish: worker-image.yaml's, ci-image-build.yaml's and the envoy-smoke job's.

The filter names the four Dockerfiles, the retry, the fault and the rig, and no source file of anything the builds compile:
worker-image, ci-image-build and envoy-smoke prove the builds, this job proves the retry inside them, and no source file changes that behaviour.

Each build's proxy is probed before the build runs, in the step that starts it, as the download-retry job's sites are:
a request to a host the fault names must be refused and one to that host under the reserved `.invalid` suffix must be answered by the proxy itself, and the step fails naming which reading was wrong.
A build reads none of the runner's environment, so no bypass of this job's own can carry a build past the fault;
what the probe answers for here is the proxy, which binds to the docker bridge gateway rather than to localhost
— a fault nothing can reach refuses nothing, and a build that fetched freely for 45 minutes would read like a build that survived one.
Each job clears the bypass for its own steps all the same, since the probe is one of them and a client honouring `no_proxy=*` would read past the proxy it is probing.

## The proof-sdk-offline job

The proof that no install of this repository fetches the proof editor's upstream sources over the network:
packages/proof-editor/package.json installs proof-sdk-upstream from the tarball committed beside it, so a frozen install reads those bytes out of the checkout and asks no host for them.
This job runs that install behind a proxy that answers HTTP 504 for the hosts of the old route, `github:sjawhar/proof-sdk` with a hash and a commit sha after it - api.github.com, where Bun asks for a `github:` dependency's tarball, and codeload.github.com and objects.githubusercontent.com, which that request redirects to, and every subdomain of the three - and fails when the proxy's log holds a single refusal, on a cold install and on a warm one.
It refuses the behaviour rather than the text:
a gate on the string `github:sjawhar/proof-sdk` would pass the same dependency spelled another way, and this one asks what the install actually reaches.
It is permanent because a reintroduced remote dependency necessarily moves bun.lock, which the proof_sdk_offline filter selects on, and the install then asks the proxy for one of those hosts:
the refusal count goes above zero and the verdict step fails, printing every refused line.

github.com itself is not faulted, and that is measured rather than assumed.
A cold runner install makes one request to github.com and one to release-assets.githubusercontent.com, and none to any of the three hosts this section names further up (job 128647167946's own tally).
That pair is a release asset, which is how a dependency's install script fetches a prebuilt binary;
it is not this route, and faulting github.com turned the job red on it (job 128643900648).
The host this route has to use is api.github.com, which the merge-base drive showed, failing on https://api.github.com/repos/sjawhar/proof-sdk/tarball/dc6a852 with six refusals on that host and none on the others.
These three are the hosts this issue's check names.
The last step's tally of what the proxy passed through is where every other host the installs reach shows.

## The pi-legion job's ceiling

The budget, added up part by part from slow runs of the pi-legion job rather than copied from another job, includes the typecheck and the pack that pi-legion-build, the other job of `.github/workflows/ci-job-pi-legion.yaml`, runs (main's #5175):
the job's set-up with the NATS service started and the checkout (15 s), setup-bun (2), install-jj (3), install-omp (6), setup-go and the go-daemon cache restore (26), the workspace install and contracts' build (14), the lint and the typecheck (16), an allowance for the test step (520: its two commands, below), the pack, the upload and the ci-ok report (4), the post steps with the containers stopped (5), and the seconds the job's own clock holds over the sum of its steps (5).
That is 616 s, 10 m 16 s, with the typecheck and the pack.
It is no ceiling: the longest pi-legion job of the record that packages/pi-legion/package.json's test:score note names (each job that concluded success and started from 2026-11-27T20:47Z to 2026-12-02T09:03Z) took 1 085 s (run 46835106710, job 143301957264), its bun install 529 s, and that note sizes that command's guard inside 40 minutes less that run and the 20 s that command adds.
The test step's first command, the package's `test:main` script, runs the package's files but score.test.ts in four workers, one per CPU of this runner (`bun test --parallel=4 --timings=test-timings.json`, package.json, main's #5096, #5680 and #5878; README.md, "Development", says why the count is fixed and why the slowest files start first), so it lasts as long as its slowest worker.
That is the one that runs scripts/skill-scenarios/rig.test.ts, whose row "a notice kept before the launch reaches a child owner's RPC session as a card and starts its turn, and one kept for another role does not" runs one rig batch of two cells (main's #7114): a child owner's whole run, the labels' one build included, and then its control's one run, which waits out its 10 s bound; both owners claim their role 1 s after claims/ready.
When it ran two batches in series (the label's build in the child owner's run since main's #5461, the control's one run since main's #5878), both owners claimed at the plugin's 30 s first-turn bound and the control waited out a 60 s bound: the row took 243 s to 328 s, and the file ended 306 s to 398 s into steps of 308 s to 398 s, in the five runs of probe run 46049571159 (2026-11-27, jobs 140677236784, 140677236930, 140677236584, 140677236787 and 140677236872), and 500 of the 520 above is over the slowest of them.
Those readings are of the two batches; the one batch is unmeasured here, and its shorter bounds move the row's time down rather than up, so the 520 stands.
The earlier single Test pi-legion command took 442 s (run 46871977679, job 143429515410), also under 500 s.
Before the control's three runs became one, the step took a median 492 s and at most 567 s on the 37 green merge groups of that day.
Three runs are no worst case. Run one after another, the files took a median 774 s on 2026-11-22.
The step's second command, `test:score`, runs score.test.ts alone (main's #6254), which gives the other 20: in main's merge-group runs 45723571545, 45721434343 and 45721301880 the file took at most 20 s inside the single `--parallel` run of the test step, which had no second command.
The row takes the file's 1,025 s limit (`packages/pi-legion/scripts/skill-scenarios/rig.test.ts#rowWaits`), so a row that reaches it still leaves the job under `main`'s 40-minute limit.
A job its own limit cuts off reports `cancelled`, which ci-ok fails; 40 minutes gives `test:score`'s guard its room while keeping `main`'s ceiling.
Each retried step of the pi-legion job in `.github/workflows/ci-job-pi-legion.yaml` carries its own arithmetic where it fits inside 40 minutes less the job's other measured work (18 minutes for `go mod download` and for `bun install`, 8 for `install-omp`), or is cut to the most that fits (28 minutes for `setup-bun`, `install-jj` and the ci-ok report).
The 2 s above is a cold-Bun figure; setup-bun restores `~/.bun/bin` from a key of its own on every ref, moving that term down rather than up.
## The size a workflow file may be

GitHub starts no run of a workflow file above a size, and the failure says nothing:
the run it creates holds zero jobs and concludes failure at once, so every required check of it is absent rather than red.
`.github/scripts/ci_workflow_rules.py` refuses any file of `.github/workflows/` above 500,000 bytes for that reason, which is the figure the documentation states.
What this repository measured is a bracket around GitHub's own threshold rather than the threshold itself:
a run STARTED at 501,500 bytes (run 42710088044) and STARTED NOTHING at 525,100 (run 42739729814).
So the gate sits below a size GitHub was seen to tolerate, deliberately, and the margin between 500,000 and 501,500 is not somewhere to spend.
`ci.yaml` reached 500,593 bytes merged with main during dispatch://INFRA-1545 and took three of its own jobs red with it, which is why the background behind the budgets of that file and of the job workflows it calls lives in notes:
`ci.yaml`'s priced sentences are in `.github/ci-notes/ci.md`, in the sections its `# why:` lines name, and a job workflow keeps a step's own priced sentence beside its key, where the reader of that step needs it, with the measurements, run ids and reasoning behind it in this note or in `.github/ci-notes/<workflow>.md`.

## The tool-fallback job's budget, part by part

The `tool-fallback` job keeps `main`'s 22-minute limit (`.github/ci-budgets.md#the-budgets-note`).
Measured runs sit inside 22 minutes: with the stand-in curl shortening the arranged refusals (job 129874475871 made 65 fetches through the stand-in and shortened 29 of them), job 129885098900 ran 284 s (against 1,994 s in job 129743677408 without the stand-in), and the runs of dispatch://INFRA-1545's pull request took at most 764 s across all 95 retried steps (including the helm and gotestsum rows).
Each retried step carries its own `timeout-minutes` fitted inside 22 minutes less the job's other measured work: 9 minutes for most steps (and 11 minutes for the head's `install-crane` steps), holding each step's floor for transient faults while stopping a sustained outage inside the 22-minute job ceiling.
The staging step loops over eleven staged rows (thirty-three ladders, 14091 s arithmetic) and is cut to 9 minutes, the most that fits inside the 22-minute job limit.

## What the tool-fallback job's install limits are derived from

Over the green runs of `tool-fallback` and `tool-fallback-arm` between 2026-11-09T19:38Z and 2026-11-10T10:51Z, 2422 install steps gave a median of 64 s, a 99th percentile of 128 s and a maximum of 326 s (`install-jj` on five slow runs), which set `main`'s eleven-minute step bound (twice 326 s rounded up).
With the stand-in curl shortening arranged refusals, the slowest timed install is 42 s (the Bun second-source case, job 130289341628).
Under the job's 22-minute limit, `main`'s as every job's is (`.github/ci-budgets.md#the-budgets-note`), every timed install step of `tool-fallback` carries 9 minutes (540 s, or 11 minutes for the head's three `install-crane` steps), and `.github/scripts/ci-tools-proof.sh#INSTALL_BOUND` is 480 s (60 s under 540 s) so a step ended by its `timeout-minutes` (which leaves `outcome=failure` under `continue-on-error: true`) cannot pass as an expected refusal.
Runner enforcement on a composite action `uses:` step is measured: an action sleeping 180 s under `timeout-minutes: 1` ended after 72.5 s (job 129786363688, step 3), reporting `The action has timed out.`, and `outcome=failure` was observed in job 129872208213.
`contents: read` is for the two checkouts; `actions: read` and `checks: write` are for `ci-ok-report`; package reads are anonymous, so this job needs no `packages` scope.
## The stand-in curl, and the one case that keeps the pinned ladder

The stand-in curl every step after this one runs, which shortens only a fetch this job arranged to fail:
every case here is a refusal this rig arranged, and those refusals rode retry ladders nobody reads (job 129743677408 ran 1994 s and spent 1952 s in the steps that pay for them).
Every other fetch keeps the pinned ladder, so a flap of npm, PyPI, get.pulumi.com or the local origin — none of them faulted — is still ridden out.
No case reading counts requests or durations, so a shortened ladder takes no statement away:
a case proves which source served its bytes and that the digest held, and the ladder-report step is the one reading of durations.
ONE CASE KEEPS THE PINNED LADDER, the head's own install-crane below, and it drives the whole claim the shortened cases give up:
a real ladder, a second source, then the digest check.
A negative control cannot be that case, since a control ends in failure and proves no fall-through, and the head's installs cannot move above the controls, because .github/actions/setup-bun takes its existing-install branch when a Bun of the pinned version is already on the runner
— which is what the base-bun control must not find.
It runs here, immediately before the fault comes up, and the window it may run in is the one between `stage` and that step.
It cannot run above `stage`, because `stage` fetches about 303 MB from the real sources while the network is whole and must keep the pinned ladder for them, and because $GITHUB_PATH reaches the steps after the step that writes it and not that step itself.
It cannot stay straight after `stage` either, which is where it ran before:
the jj-primary case runs in that window, and its install-jj makes a real fetch of github.com through mise which succeeds.
github.com is one of the hosts this rig faults, so a stand-in installed above that case shortened a fetch this job means to succeed and took the pinned ladder off it, while the fault that makes the shortening true was not up yet.
In job 129841257239 that fetch is the first one the ladder-report step printed, `github.com: shortened, curl exit 0, 0s`:
2 attempts over 1 s where the pinned ladder gives 8 over 127 s under the `--retry-max-time 300` that `.github/scripts/ci-tools.sh#ci_tools_curl` writes (7 over 63 s when that job ran, at the 60 s bound), so one short failure of github.com would redden this required job where the pinned ladder rode it out.
The step after this one starts the fault, so every fetch made from here goes through it and no fetch this job did not arrange to fail is ever shortened.
The ladder-report step refuses the job for exactly that reading
— a fetch that was shortened and then served the bytes — which is what holds this step at this position.
The remedy is the position and not a guard in the stand-in on a state file the fault writes:
a position cannot drift out of the truth it states, while such a guard can.

