# Shared Actions proof reader

The native `tools/bazelci/cmd/ci-test-results` command runs fixed readers on bound GitHub Actions inputs.
The shared workflow is `.github/workflows/ci-proof-reader.yaml`, job `read`, on `refs/heads/main`.
It has one standard `ubuntu-24.04` job, a configured 10-minute timeout and only `actions: read` and `contents: read` permissions.
It starts only through `workflow_dispatch`; it adds no job to a consumer workflow or to `ci.yaml`.
A prepared workflow is not an executed proof: standing use requires its merge into main, authorization for the particular invocation, and the retained output of that actual run.

## Readers and boundaries

| Profile | Fixed source | Status |
| --- | --- | --- |
| `kept-go-v9` | Unchanged `kept.py` version 9, embedded here | Implemented for executed base/head Go reports. |
| `race-api-976` | Unchanged `go_legs.py` and `go_legs_groups.py` at `976cd88e15921d426577d38402f347fe4b63d36b`, embedded here | Implemented for the exact-head API model, three groups and parallelism eight. |
| `ci-reading-v18` | `ci-reading.py` version 18, its Dispatch citations written as markers and its issue keys as `ACME-<n>`, embedded here | Implemented for one merge-relative window, as below. |
| `ci-reading-v23` | `ci-reading.py` version 23, its Dispatch citations written as markers and its issue keys as `ACME-<n>`, embedded here | Implemented for one merge-relative window, with the train lines the private adapter reduces, as below. |

Run `ci-test-results profiles` to print the implemented profiles and exact reader hashes.
The executable embeds only the public kept and race sources unchanged, and the two readings changed only in their Dispatch citations and issue keys, not a second implementation of their algorithms.

| Asset | SHA256 |
| --- | --- |
| `kept.py` v9 | `8288496517dc353422c6d76309cd7c72ffb098e0c096dc76192c402c8dc1ed1c` |
| `go_legs.py` | `c85b13b768a97a2634e817ef8cfeeb39313595a164bc8a0f9180705fa8fbce25` |
| `go_legs_groups.py` | `c84060a4658139cf49ccefb53c9da2e6f87acab82ea5062ec722c5d1915dcbb3` |
| `ci-reading.py` v18 copy | `61d01c60ac2436ebbc1ffe73a3465ceb5fc60ea32522b563529a8929d054ae3b`, from version 18 at `d44a0e8e17d4aa443c112013744253fd5d1236f73be04951705db959010262d5` |
| `ci-reading.py` v23 copy | `296131373b7e83ca2ef18e95bf4635049b99bc2ad26b09f253f778e42ea4c2d6`, from version 23 at `172515a541f9d06235275bf624fd7989c357b8fcdd21f716e781f01e1fb0577d` |

This workflow reads only public GitHub inputs of this repository with its own job token, `actions: read` and `contents: read`.
It reaches no Dispatch, broker or private network, and its permissions carry no `id-token`.
A public run's artifacts are readable by anyone who can read the repository.
The manifest author must keep Dispatch keys and links out of submitted manifests and inputs, because this tool does not scan input text for them.

The stateful callout package, the Bun legacy-plus-Bazel reader and the provenance, fault and GCP computations are not profiles of this provider.
Each needs its own accepted reviewed source pin and input contract before it can be bound here.
The available public Bun reader candidate supports legacy reports, Bazel `test.xml`, nested names and target-relative resolution, but it needs a complete reader store and source checkout and does not itself reject cached results.
This command does not claim that the consumer's reviewed-pin criterion is satisfied.

The merge-queue window readings run here only as described in "Window readings" below: a public reading in Actions that reads no Dispatch, and a private adapter in the issue pod that adds what only Dispatch holds.
Version 25 is not bound, and no other reader or captured count substitutes for a version that is not.

### Window readings

Use `profile: "ci-reading-v18"` or `"ci-reading-v23"`, `options: {}`, a `binding` with only `consumer` and `population`, and `reading`.
`reading` holds exactly one merge-relative window: `end` and `days`, or `start` and `merges`, each time in UTC seconds.
The provider runs the embedded copy of that version once over the window, with those window arguments and every other option at the reader's default, under the job's own token.
Its core-budget floor is a third of the job token's hourly limit, read from `rate_limit` at the start, plus 5: the reader checks the budget it last saw against its floor before it takes one of its 4 call slots, so up to 4 calls in flight and the one it is about to make may be charged after that check, and what is left never drops below a third for the rest of CI.
Its GraphQL floor follows the same rule in points from the token's GraphQL limit, read at the same time: a third, rounded up, plus 40, since each of those 5 queries costs at most 8 points, the most any query of the reader cost in the pod's version 23 recordings.
The copy's own default GraphQL floor of 1,000 points is never used, so a token whose GraphQL limit is near 1,000 points can still read.

A reading does not fit the kept profile's limits.
In the pod, the version 23 train window from 2026-12-08T15:08:03Z (100 merges) took 1,413 s for 2,524 calls, and the version 18 window of 100 merges from 2026-12-05T00:04:25Z took 2,646 s for 3,949 calls, 0.67 s a call; a version 18 seven-day reading of about 7 times that needs about 5.1 hours.
So a window reading is dispatched with the workflow's `reading` input, which gives it its own limits: the reading may run 340 minutes, inside a 350-minute step and GitHub's 360-minute job limit; `proof` refuses a window reading without that input and any other profile with it.
A reading that stops below its floor (exit 3) or at its 340 minutes fails and publishes nothing, and a later dispatch starts it again from nothing.
No cache, raw API answer or job log leaves the runner: the reading's cache holds whole run lists, whose branch names carry this deployment's issue keys, and whole job logs, so it stays in the runner's temporary directory.
The uploaded directory holds only the manifest, `invocation.json`, `reading.json`, `report.txt`, `reader.stderr`, `diagnostic.log` and, when bound, `train-lines.txt`.
Each embedded copy is the Dispatch version of `ci-reading.py` with one mechanical transform in two parts, so the repository holds no key of this deployment's projects and no Dispatch link reaches public Actions.
First, each Dispatch citation, `dispatch://` followed by an issue key or by version 23's `{TRAIN_ISSUE}` with the rest of its path, becomes a neutral marker `[citation <n>]`, numbered in source order.
A comment id carried on in the next adjacent string literal belongs to its citation and leaves with it; the literals' break stays.
Then each issue key of this deployment's projects reads `ACME-<n>`.
Nothing else changes, and version 18 holds no other `dispatch://` text.
Version 23 keeps these texts, which name no Dispatch item:

- lines 70, 3557 and 3577: `<dispatch://…/artifact/<slug>>@<version>`, the syntax of `--background-terms-ref` in the usage, its help and its argument error;

- lines 97, 100 and 129: `"<dispatch:// artifact>"`, a placeholder in the usage's examples of the background files;

- line 2451: `artifact.startswith("dispatch://")` in `ctl_fixed`, the check that a contract-v9 evidence reference is a Dispatch artifact;

- lines 2456 and 2458: `ctl_terms_ref`'s docstring and the pattern that parses `--background-terms-ref`.

Lines 2451 and 2458 are code of the background-caller mode, which a window reading never runs, and a marker there would change that mode; the placeholders print only in `--help`, in an argument error or in that mode.

`report.txt` is the copy's own report.
`reading.json` keeps it with the exit status and the state (`complete`, `stopped` at exit 3 or at the limit, `pending` at exit 4, else `failed`), the window the report's first line names, the reading's run time in seconds, and the pull requests merged into `main` in that window.

The summary holds only numbers, text the copy's own source spells, the reduced train lines, and names read from GitHub's public API for this public repository, so its scan looks for what would be new in public.
Before anything is kept, it refuses the reading when a printed line holds any `dispatch://` text, with no exception, so even a placeholder that printed would publish nothing.
It also refuses an issue key or a session id that the copy's source does not spell; the Actions job cannot read the list of this deployment's projects, so it refuses every key-shaped text the copy does not spell, which is at least every key `check-private-names.sh` rule 6 would refuse.
It then runs `check-private-names.sh` in its public-only mode over the summary's lines, and refuses the reading if the script refuses them.
It refuses no hostname as such: the reports print test and workflow file names such as `code-pass.json`, `workflow-expressions.test.sh` and a job's `matrix.model.id`, which any hostname rule, even one bound to IANA's top-level domains, takes for hosts; the script's own host rules cover private and Tailscale hosts.

Version 23 reads the merge train's lines from the train issue's Dispatch comments.
The public run reads no Dispatch: a manifest may bind `reading.train_lines`, a file of this repository at the manifest's commit, with its `path`, `sha256` and `bytes`, which the private adapter wrote.
It holds only lines of exactly `READY #<n> <sha> <time>`, `STACKED #<n> <sha> <time>`, `READY #<n> <time>`, `STACKED #<n> <time>` and `WITHDRAW #<n> <time>`.
A READY or STACKED line without a SHA stands for a comment that names a pull request but no full head SHA, which version 23 counts as such.
The private adapter mirrors none of version 23's train patterns: it reads each comment with the pinned version 23 copy's own `train_lines`, run in the pod with the pod's Python over one comment at a time from the copy's hash-checked bytes, so v23's Unicode classes, its `strip()` and its integer conversion decide what each comment is.
It then writes the public line that stands for that result, with v23's pull request number in ASCII digits and v23's time.
A train comment that no public line can stand for refuses the whole file, and the refusal names each such comment with its link, so the window publishes nothing.
That is a comment that begins READY, STACKED or WITHDRAW and names no pull request, which v23 counts on its report's line 10 over every comment of the train issue; one whose pull request or time no public form can write, such as pull request 0 or a comment with no creation time; and one v23 cannot read at all.
The public provider refuses a bound file unless every line has one of those forms and no line holds an issue key, a Dispatch link, a hostname or a session id.
It seeds the copy's Dispatch cache with the file at the path that the copy's `TRAIN_ISSUE` names.

In the issue pod:

- `record` runs the Dispatch version itself, the capture `original` with the exact bytes `dispatch doc-read` gives, live over the manifest's window.
  It first requires the recorded hash of that version, and that both parts of the transform, with this deployment's projects from the capture `projects` (`dispatch api --path /api/v1/projects`), give the embedded copy byte for byte.
  It reads no Dispatch itself: for version 23 without train lines, the capture `train-comments`, the train issue's full Dispatch read, is seeded where the Dispatch version keeps that read.
  It records every gh call under a frozen clock into `--session`, gzipped, and writes `keys.json`, each marker with the citation it stands for and each `ACME-<n>` with its key.
  With `--cache-dir` it keeps the cache there: a recording that stops resumes into the same cache and session, with the clock it froze first; a call the pod's own hourly REST budget refused is not recorded.

- `diagnose` replays that session with the embedded copy.
  Given `original` and `keys` as captures too, it also replays the Dispatch version and requires the same exit and the same report once the copy's markers and keys are mapped back; `reading.json` names the result as `differential`.

- `train-lines --issue <key> --comments <file> --output <file>` reduces the train's comments, as `dispatch api` gives them, to the public file, as above, or writes nothing and names each comment that refuses it.

- `reading-report --summary <reading.json> --keys <keys.json> --concurrent <file> --output <file>` maps the copy's markers and keys back and adds the consumer's concurrent CI changes, one `#<pull request> <issue key>` a line, each of which must have merged into `main` in the window.
  With `--post-issue <key>` it posts the report as a comment on the consumer's issue.

Any other version is supported only once it is bound and qualified the same way.

## Submit an immutable invocation

Commit a reviewed JSON manifest in this same public repository.
Do not put secrets, private deployment identifiers or private source text in it.
Record its exact commit, blob path and SHA256 before requesting execution.
The provider fetches only that commit with native Git, reads the blob with `git cat-file`, and verifies the digest before interpreting it.
It does not check out or execute code from the manifest's commit.
The provider's own checkout SHA is recorded separately.

After the workflow merges and the invocation is authorized, the bounded route is:

```sh
gh workflow run ci-proof-reader.yaml --repo cybermonklabs/legion --ref main \
  -f source-commit="$MANIFEST_COMMIT" -f source-path="$MANIFEST_PATH" \
  -f manifest-sha256="$MANIFEST_SHA256"
```

This command is a route, not authorization to dispatch it.
The provider refuses live `proof` outside its main-only Actions workflow.
Only the read step receives `GH_TOKEN` and `GITHUB_TOKEN`, both from that job's `github.token`.
Checkout persists no credentials; setup-go uses `tools/go.mod`, the `go.dev` download base, an empty token and no setup cache.
The job requires Python 3 and PyYAML and builds the single native reader once.

The workflow has zero automatic runs per day, so it adds zero automatic runner-minutes and zero automatic compute dollars per day.
Each separately authorized dispatch adds one job with at most 10 configured runner-minutes.
At the [listed standard Linux gross price](https://docs.github.com/en/billing/reference/actions-runner-pricing) of $0.006 per minute, the configured compute envelope is $0.06 per dispatch, before storage.
This is an estimate from configuration, not a measured duration, billed usage or additional allocation.
The unfinished long-running consumer has no execution authorization from this limit.
Consumer-specific runner-job and configured-time approval still comes from that consumer's source workflow and approved run set.
In particular, the retention/provenance/fault/two-window package-split consumers do not gain new jobs, a new run population or permission to exceed their existing bounds by using this workflow.

## Manifest schema 1

Unknown fields and trailing JSON values are refused.
All commit identities are 40 lowercase hexadecimal characters; all SHA256 values are 64 lowercase hexadecimal characters.
All source identifiers are explicit: there is no latest-run, newest-artifact or guessed-attempt selection.

Top-level fields:

- `schema`: `1`.

- `repository`: `cybermonklabs/legion`.

- `profile`: `kept-go-v9` or `race-api-976`; any other profile is refused.

- `base_sha`, `head_sha`: actual comparison commits.
  Kept requires both; race requires only `head_sha`.

- `options`: typed reader options.
  Kept accepts only `packages`, the complete distinct changed-package list.
  Caller-supplied local `base` and `head` report paths are refused.

- `sources`: bound artifacts or job logs, described below.

- `reports`: one entry per individual native run or executed BEP result, never concatenated reports.

- `race`: required for `race-api-976`; contains `test_list`, `parallel_test` and `pass_log`.

- `binding`: the reviewed consumer and population declarations.

An input reference is `{"source":"source-key","member":"archive/member"}`.
A job-log reference has only `source`, with no archive member.
Member paths are relative slash-separated paths without parent traversal.
Every reference must name a declared source member with an expected SHA256 and length.

A source has `key`, `run_id`, `attempt`, `head_sha`, `job_id`, `job_name`, and exactly one of:

- `artifact`: `id`, exact `name`, archive `sha256`, archive `bytes`, and nonempty `members`.
  Each member has `path`, `sha256` and `bytes`.

- `log`: `sha256` and positive `bytes`; no `path`.
  The live reader downloads the exact job's uncompressed log.

Artifact ids must be distinct across `sources`, and `(run_id, attempt, job_id)` log sources must be distinct across `sources`.
A live source verifies the completed same-repository run and its named attempt, actual head, membership of the exact job in that attempt, job name and completion, and artifact id/name/run/head/length/expiry.
Artifact creation must fall within that job's execution interval.
GitHub's artifact listing does not supply a producing job id: the manifest declares that association, and the provider checks membership and time, rather than claiming a stronger API assertion.
Retained run metadata omits branch names and display titles, and retained job metadata omits runner labels; those fields can contain private identifiers and are not the execution identities this report binds.
Archive and individual member hashes and lengths must match before analysis.
Only declared regular ZIP members are extracted, to private generated paths.
Diagnostics check those same bytes but cannot establish live API identities.

A report has:

- `name`: unique within the invocation.

- `side`: `base` or `head`.

- `package`: the full Go import path present in its JSON events.

- `configuration`: the source execution configuration, and optional descriptive `flags` and `seed`.

- `format`: `go-json` or `test-log`.

- `data`: its bound input reference.

- Exactly one of `bep` or `native_command`.

Each report binds its own distinct physical source and member path; a repeated input is refused even under a second source key, so one captured run or result cannot stand in for several reports.

`native_command` records the actual producer's argument array, beginning `go`, `test`, and containing `-json` and `-count=1`.
It is never executed by this reader.
The provider rejects cached output, missing package terminals, mixed packages, package-level failures that carry no test-level `fail` event and test-level `fail` events whose package terminal is not `fail`.
It preserves the source configuration and command declarations; it does not infer service settings, flags, execution closure or approval from them.

`binding` requires `consumer` and `population`, a description of the complete reviewed population.
It optionally records `checkout_sha`, `original_base_sha`, `measurement_commit`, `sole_parent_sha`, `runner_jobs`, `seeds`, `counts` and bound `evidence` references.
A measurement declaration requires the original base, checkout and that base as sole parent.
The provider retains these declarations; it does not approve a measurement overlay or establish its source closure.
Each report's source head must still equal its actual declared comparison commit.
`runner_jobs` cannot exceed 98.
Supplied seeds are distinct and nonnegative; kept requires a report for every declared seed, package and side, so a 30-seed daemon population is not silently shortened.
Counts have names and nonnegative values.
The consumer reviewer remains responsible for the complete target, configuration, seed, fault and source-closure population, including whether a carried base is authorized.

### Kept native-report template

This is a schema template, not a record of real runs.
Replace every angle-bracket value, example id and length with the actual reviewed source identity.
Add every changed package, target, configuration, seed and individual report the consumer requires.

```json
{
  "schema": 1,
  "repository": "cybermonklabs/legion",
  "profile": "kept-go-v9",
  "base_sha": "<BASE_40_HEX>",
  "head_sha": "<HEAD_40_HEX>",
  "options": {"packages": ["internal/dispatch/api"]},
  "binding": {"consumer": "api-retention", "population": "all changed-package executions on both sides"},
  "sources": [
    {
      "key": "base-events", "run_id": 1, "attempt": 1,
      "head_sha": "<BASE_40_HEX>", "job_id": 11, "job_name": "<exact base job name>",
      "artifact": {"id": 101, "name": "<exact artifact name>", "sha256": "<ARCHIVE_64_HEX>", "bytes": 100,
        "members": [{"path": "api.jsonl", "sha256": "<MEMBER_64_HEX>", "bytes": 200}]}
    },
    {
      "key": "head-events", "run_id": 2, "attempt": 1,
      "head_sha": "<HEAD_40_HEX>", "job_id": 22, "job_name": "<exact head job name>",
      "artifact": {"id": 202, "name": "<exact artifact name>", "sha256": "<ARCHIVE_64_HEX>", "bytes": 100,
        "members": [{"path": "api.jsonl", "sha256": "<MEMBER_64_HEX>", "bytes": 200}]}
    }
  ],
  "reports": [
    {"name": "base-api", "side": "base", "package": "github.com/sjawhar/envoy/internal/dispatch/api",
      "configuration": "native-race", "flags": ["-race", "-count=1"], "format": "go-json",
      "data": {"source": "base-events", "member": "api.jsonl"},
      "native_command": ["go", "test", "-json", "-count=1", "-race", "./internal/dispatch/api/"]},
    {"name": "head-api", "side": "head", "package": "github.com/sjawhar/envoy/internal/dispatch/api",
      "configuration": "native-race", "flags": ["-race", "-count=1"], "format": "go-json",
      "data": {"source": "head-events", "member": "api.jsonl"},
      "native_command": ["go", "test", "-json", "-count=1", "-race", "./internal/dispatch/api/"]}
  ]
}
```

The comparator package list remains exactly as supplied: Envoy-relative names stay relative, and daemon full import paths stay full.
The provider does not strip a daemon module prefix or silently deduplicate packages.

### Individual BEP result binding

For a Bazel result, replace `native_command` with this binding and use `format: "test-log"` to convert its own raw log:

```json
{
  "stream": {"source": "head-bep", "member": "bep.json"},
  "result": {"label": "//packages/envoy/internal/dispatch/api:api_test", "configuration": "<opaque configuration id>", "run": 1, "shard": 0, "attempt": 1},
  "log": {"source": "head-bep", "member": "testlogs/packages/envoy/internal/dispatch/api/api_test/test.log"}
}
```

Declare both members and their actual lengths/hashes in `sources`.
`data` must equal that `log` reference for `test-log` conversion.
Use the actual result id and output URI; the example target is not a target selector.
The shared `bep.ReadFile` parser must find a complete invocation, configured Go test, completed target and the full result id.
For BEP reports, the declared full import path must match the target's package in the provider's known `packages/daemon`, `packages/envoy`, `packages/envoy/infra` or `tools` module layout.
Other historical or moved module layouts need their own explicit source binding rather than a guessed `test2json -p` value.
Aborted, missing, locally cached and remotely cached results are refused, as are BEP statuses other than `PASSED`, `FLAKY` and `FAILED`.
A BEP result has status `FAILED` exactly when its report's package terminal is `fail`; either direction of disagreement is refused.
The log's archive path must match the producer's `testlogs/<suffix after /testlogs/ in original URI>` layout, relative to the BEP member's directory.
When Bazel supplies an output digest or length, each supplied value must match.
No-digest uncached results remain supported through the explicit result/URI/member association.

The standard conversion is `go tool test2json -t -p <full import path>` per result.
It removes conversion-time `Time` fields and takes terminal package `Elapsed` from the BEP attempt duration, preserving each test's own `Elapsed`.
It does not rebuild or rerun the test.
The local conversion disables toolchain/module network downloads.
For original `go-json` events, `bep.executed` must additionally reference the producer's `bazel/<invocation>/executed.jsonl`, whose original full result id and report filename must match this one report.
Events, mapping, BEP and log must belong to the same source run, attempt and job.
A repeated result cannot supply independent evidence twice.

### API race model

Use `profile: "race-api-976"`, no `base_sha`, `options: {}`, and head-only individual passing executed API reports (`PASSED` or `FLAKY` BEP status, package terminal `pass` and zero failed tests).
Each report must have its own BEP binding and an exact `envoy-go-race-api` job-family name: the standalone job or a numbered `share` or `leg`, optionally inside a called-workflow prefix.
All API results in the supplied BEP streams need individual report bindings.
Include this top-level `race` field in the manifest, with each referenced artifact member declared and hash-bound:

```json
{
  "race": {
    "test_list": {"source": "head-list", "member": "api-list.txt"},
    "parallel_test": "<one actual listed parallel top-level test>",
    "pass_log": {"source": "head-bep", "member": "<that executed result's own test.log member>"}
  }
}
```

The test list comes from a bound exact-head artifact, not a new test-list build in this provider.
The pinned `go_legs.TEST_NAME` filters it.
The model calls the pinned `go_legs_groups.timings` and `deal(names, seconds, parallel, 3, 8)` and prints `sum(load.values())`.
Every listed test needs measured timing data: the algorithm's untimed median fallback is not accepted as proof.
Every terminal test JSON event needs its own `Elapsed`.
The named parallel test must have a parent `--- PASS` line in `pass_log`, and its `timings` seconds must equal the maximum raw `--- PASS` duration across that test and its subtests.
The comparison is the unrounded model at most `1265.0` seconds.
`race.json` retains names, timings, groups, loads, parallelism and the parity witness.
An unexecuted provider route does not establish that this bound passes on any consumer head.

## Outputs and failures

The workflow always attempts to upload `proof-reader-<runID>-<attempt>` with 90-day retention, including setup or reader failure.
The retained directory contains:

- `invocation.json`: provider and submitted manifest identities (including `expected_manifest_sha256` before blob fetch), mode, incremental actual source metadata, consumed/derived hash inventory, report associations, exact invocation, reader hashes, normal reader exit code, errors and incomplete state.

- `input.json`: the exact submitted manifest bytes once acquired, even when its digest is refused.

- `report.txt`: unchanged reader stdout.

- `reader.stderr`: unchanged reader stderr.

- `diagnostic.log`: incomplete/error information, plus workflow step outcomes after an early failure.

- `race.json`: complete detailed model only for an accepted race timing/parity input set.

The source ZIP files, raw job/test logs, BEP, individual JSONL inputs, pinned runtime copies and caches stay in the invocation's private temporary directory and are not uploaded.
Only that owned temporary directory is removed; caller-supplied diagnostic captures are never removed.
Normal nonzero reader exits remain nonzero workflow exits.
The leaf runner preserves the comparator's normal status, including comparison failure `1`.
Missing inputs, bad hashes, mixed packages, incomplete executions and launch/close errors do not become a successful report.
A completed diagnostic or a zero reader exit is not a consumer's whole acceptance decision.

## Separate tester invocation and offline diagnostics

An independent tester starts a new authorized dispatch with the same source commit, path and manifest hash, adding `-f independent-of-run="$AUTHOR_READER_RUN_ID"`.
The new dispatch has its own run id and artifact.
The field cannot equal the current run id and does not, by itself, prove tester independence.
A rerun of the author's same run, or relabelling its report, is not this separate invocation.

For decoding/analysis controls on real captured inputs, build the same native command and use:

```sh
ci-test-results diagnose --manifest "$MANIFEST" --manifest-sha256 "$MANIFEST_SHA256" \
  --captures "$CAPTURE_MAP" --output "$NEW_DIAGNOSTIC_DIRECTORY"
```

`CAPTURE_MAP` is a JSON object mapping every submitted source key to its local captured ZIP or uncompressed job-log path.
It must name exactly those sources.
The output directory must not already exist and must be separate from all captures.
`diagnose` makes no network calls, cannot use live source or independence arguments, and labels its result `diagnostic-only`.
Only the implemented kept/race readers run in this mode.
It verifies source bytes and reader logic, not API provenance, the production token path, standing reader placement or consumer acceptance.
Do not make fake-token or API-echo runs stand in for either route.
