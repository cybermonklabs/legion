# Shared Actions proof reader

The native `tools/bazelci/cmd/ci-test-results` command runs fixed readers on bound GitHub Actions inputs.
The shared workflow is `.github/workflows/ci-proof-reader.yaml`, job `read`, on `refs/heads/main`.
It has one standard `ubuntu-24.04` job and only `actions: read` and `contents: read` permissions.
The four source profiles have a configured 10-minute job timeout; a window reading has a 360-minute job, a 350-minute step and a 340-minute reading limit.
It starts only through `workflow_dispatch`; it adds no job to a consumer workflow or to `ci.yaml`.
A prepared workflow is not an executed proof: standing use requires its merge into main, authorization for the particular invocation, and the retained output of that actual run.

## Readers and boundaries

| Profile | Fixed source | Status |
| --- | --- | --- |
| `kept-go-v9` | Unchanged `kept.py` version 9, embedded here | Implemented for executed base/head Go reports. |
| `race-api-976` | The leg helper and group dealer of `.github/scripts/` at `976cd88e15921d426577d38402f347fe4b63d36b`, their citations of files this repository no longer holds left out, embedded here from `tools/bazelci/cmd/ci-test-results/pinned/` | Implemented for the exact-head API model, three groups and parallelism eight. |
| `same-suite-v1` | This command's own comparison, identified by the recorded provider SHA | Implemented: each moved test passes at the head in the suite that ran it at the base, for Bazel units with the same race setting and tags, and for native reports as a `DECLARED` row naming each side's producing step. |
| `runs-recorded-v1` | This command's own comparison, identified by the recorded provider SHA | Implemented: the pull request's current head and merge base, and each bound run's claimed commit, event, route, selection, inputs, counted jobs' checked-out trees and executed reports. |
| `ci-reading-v18` | `ci-reading.py` version 18, its Dispatch citations written as markers and its issue keys as `ACME-<n>`, embedded here | Implemented for one merge-relative window, as below. |
| `ci-reading-v23` | `ci-reading.py` version 23, its Dispatch citations written as markers and its issue keys as `ACME-<n>`, embedded here | Implemented for one merge-relative window, with the train lines the private adapter reduces, as below. |
| `kept-bun-v1` | Unchanged `bun_test_reports.py` and `bun_test_record.py` of `.github/scripts/` in the same tree, copied into `tools/bazelci/cmd/ci-test-results/pinned/` and embedded here | Implemented: each test of a required changed Bun file that passed at the base passes at the head, under its own file and name or the ones a declared move gives it, read from executed Bazel `bun_test` results and wrapper reports. |

Run `ci-test-results profiles` to print the implemented profiles and exact reader hashes.
The executable embeds only the public kept, race and Bun sources unchanged, and the two readings changed only in their Dispatch citations and issue keys, not a second implementation of their algorithms.
No earlier reader computes the same-suite or run-provenance checks, so those two profiles are this command's own code.
The Bun profile's input checks and its comparison of the two reads are this command's own code too.
`kept-bun-v1` follows the repository's own Bun reader, `.github/scripts/bun_test_reports.py` and the record module it imports, `.github/scripts/bun_test_record.py`: its copies in `tools/bazelci/cmd/ci-test-results/pinned/` are pinned to the tree, not to a commit, so a command built from a commit runs the Bun reader of that commit.
`profiles` gives each copy's version as `same-tree`, its source as its `.github/scripts/` path and its SHA-256, and each invocation's `invocation.json` records the same under `readers`; this guide holds no Bun hash of its own.
`//tools/bazelci/cmd/ci-test-results:ci-test-results_test` fails when a copy differs from its script by one byte or a pin's hash is not its script's (`TestBunReaderCopiesAreTheTreesScripts`), so a change to either script copies it here and sets its pin's hash in `readers.go` in the same pull request; that check stays for as long as the profile embeds the reader.
`.github/scripts/ci_run_reading.py`, the reading of one or two runs and of one commit, loads the version 23 copy, refuses it unless its hash is the pin below, and reads GitHub through that copy's own functions, so the copy stays while that script reads through it.
`kept.py` version 10 is beside version 9 in `tools/bazelci/cmd/ci-test-results/pinned/`, for a reader who runs the comparator itself over two runs' reports.
It reads a percent-encoded time in a subtest's name as version 9 reads a plain one, so a subtest named by a URL that carries the run's own time is not read as lost; it changes no other line.
`//tools/bazelci/cmd/ci-test-results:kept_v10_test` holds it to that, with version 9 over the same reports as each case's control.
No profile serves version 10: the `kept-go-v9` profile embeds version 9, and a manifest that names a profile is unchanged.

| Asset | SHA256 |
| --- | --- |
| `kept.py` v9 | `8288496517dc353422c6d76309cd7c72ffb098e0c096dc76192c402c8dc1ed1c` |
| Leg helper, `tools/bazelci/cmd/ci-test-results/pinned/go_legs.py` | `3184428c8d43c18a002a678fbbe56df8cb2868de4faa2367a83d51fef03db5bd`, from the file at `976cd88e` with `c85b13b768a97a2634e817ef8cfeeb39313595a164bc8a0f9180705fa8fbce25` |
| Group dealer, `tools/bazelci/cmd/ci-test-results/pinned/go_legs_groups.py` | `1bd9c97afe9ef9447360f3af815eee7eae621009a2dc6ed6a4a286a1f6a5453d`, from the file at `976cd88e` with `c84060a4658139cf49ccefb53c9da2e6f87acab82ea5062ec722c5d1915dcbb3` |
| `ci-reading.py` v18 copy | `61d01c60ac2436ebbc1ffe73a3465ceb5fc60ea32522b563529a8929d054ae3b`, from version 18 at `d44a0e8e17d4aa443c112013744253fd5d1236f73be04951705db959010262d5` |
| `ci-reading.py` v23 copy | `296131373b7e83ca2ef18e95bf4635049b99bc2ad26b09f253f778e42ea4c2d6`, from version 23 at `172515a541f9d06235275bf624fd7989c357b8fcdd21f716e781f01e1fb0577d` |
| `kept.py` v10, `tools/bazelci/cmd/ci-test-results/pinned/kept-v10.py` | `c6cc2bf6da2f3719898c275a6d7cb58ff2e57f72d0de56fabc6ff164434b199c` |

This workflow reads only public GitHub inputs of this repository with its own job token, `actions: read` and `contents: read`.
It reaches no Dispatch, broker or private network, and its permissions carry no `id-token`.
A public run's artifacts are readable by anyone who can read the repository.
The manifest author must keep Dispatch keys and links out of submitted manifests and inputs, because this tool does not scan input text for them.

The stateful callout package, provenance readings other than `runs-recorded-v1` and the fault and GCP computations are not profiles of this provider.
Each needs its own accepted reviewed source pin and input contract before it can be bound here.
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
After the pinned reader succeeds, the provider lists the window's merges into `main` with the same GraphQL floor.
It reads the remaining points before that inventory and from every page's `rateLimit`, and reserves 8 points before each next page.
If that page could spend below the floor, a page leaves fewer points than the floor, a page's budget information is missing or invalid, or the reading's 340 minutes end during the inventory, the reading fails without writing `reading.json` or a reading report.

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

The summary holds only numbers, text the copy's own source spells, the reduced train lines, and names read from GitHub's public API for this public repository.
Before anything is kept, it runs `check-private-names.sh` in its public-only mode over the summary's lines, and refuses the reading if the script refuses them.
An issue key, a `dispatch://` link and a session id pass this scan, except those the script's first rule refuses (the deployment repository's project key, an issue key of that project, and a session id or link that holds that name): the rest are the company's own names, not private ones.
It refuses no hostname as such: the reports print test and workflow file names such as `code-pass.json`, `workflow-expressions.test.sh` and a job's `matrix.model.id`, which any hostname rule, even one bound to IANA's top-level domains, takes for hosts; the script's own host rule covers private hosts.

Version 23 reads the merge train's lines from the train issue's Dispatch comments.
The public run reads no Dispatch: a manifest may bind `reading.train_lines`, a file of this repository at the manifest's commit, with its `path`, `sha256` and `bytes`, which the private adapter wrote.
It holds only lines of exactly `READY #<n> <sha> <time>`, `STACKED #<n> <sha> <time>`, `READY #<n> <time>`, `STACKED #<n> <time>` and `WITHDRAW #<n> <time>`.
A READY or STACKED line without a SHA stands for a comment that names a pull request but no full head SHA, which version 23 counts as such.
The private adapter mirrors none of version 23's train patterns: it reads each comment with the pinned version 23 copy's own `train_lines`, run in the pod with the pod's Python over one comment at a time from the copy's hash-checked bytes, so v23's Unicode classes, its `strip()` and its integer conversion decide what each comment is.
It then writes the public line that stands for that result, with v23's pull request number in ASCII digits and v23's time.
A train comment that no public line can stand for refuses the whole file, and the refusal names each such comment with its link, so the window publishes nothing.
That is a comment that begins READY, STACKED or WITHDRAW and names no pull request, which v23 counts on its report's line 10 over every comment of the train issue; one whose pull request or time no public form can write, such as pull request 0 or a comment with no creation time; and one v23 cannot read at all.
The public provider refuses a bound file unless every line has one of those forms, which leave no room for any other text.
It seeds the copy's Dispatch cache with the file at the path that the copy's `TRAIN_ISSUE` names.

In the issue pod:

- `record` runs the Dispatch version itself, the capture `original` with the exact bytes `dispatch doc-read` gives, live over the manifest's window.
  It first requires the recorded hash of that version, and that both parts of the transform, with this deployment's projects from the capture `projects` (`dispatch api --path /api/v1/projects`), give the embedded copy byte for byte.
  It reads no Dispatch itself: for version 23 without train lines, the capture `train-comments`, the train issue's full Dispatch read, is seeded where the Dispatch version keeps that read.
  It records every gh call under a frozen clock into `--session`, gzipped, and writes `keys.json`, each marker with the citation it stands for and each `ACME-<n>` with its key.
  With `--cache-dir` it keeps the cache there: a recording that stops resumes into the same cache and session, with the clock it froze first.
  A call that the session REST budget of a pod made by an earlier release refused is not recorded, and neither is a call that a reading's stop interrupted: the stop marks the recording stopped, which each call checks before it is kept, then ends the whole process group of the reader, or of the merge listing's call after it, before the command returns, so a resumed recording asks each such call again.

- `diagnose` replays that session with the embedded copy.
  Given `original` and `keys` as captures too, it also replays the Dispatch version and requires the same exit and the same report once the copy's markers and keys are mapped back; `reading.json` names the result as `differential`.

- `train-lines --issue <key> --comments <file> --output <file>` reduces the train's comments, as `dispatch api` gives them, to the public file, as above, or writes nothing and names each comment that refuses it.

- `reading-report --summary <reading.json> --keys <keys.json> --concurrent <file> --output <file>` maps the copy's markers and keys back and adds the consumer's concurrent CI changes, one `#<pull request> <issue key>` a line, each of which must have merged into `main` in the window.
  With `--post-issue <key> --invocation <invocation.json>` it attaches the report to the consumer's issue as the file `ci-reading-<run id>.txt`, named after the run that the invocation records once the invocation inventories the summary's exact bytes; a pod qualification, which ran in no Actions run, is named `ci-reading-pod-<the summary's sha256, first 12 digits>.txt`.
  It then posts one comment: a line that links that file, then the report's own lines, each as the file holds it, with each long table run and list run cut.
  Dispatch takes at most 32,000 UTF-16 units in one block of a comment and at most 32,768 blocks, and reads a body that weighs more than 65,536 elements as no markdown, so a seven-day reading's whole report does not fit in a comment.
  The cut reads lines, not Markdown, in the shapes the reading's printers write a table row and a list item in, one a line: a table run is consecutive lines that start with `|` at column 0, and its row lines are those after its first two; a list run is consecutive item lines, lines that start, after spaces, with `- `, `* ` or digits and `. `.
  A table run of more than 100 row lines keeps its first two lines and 100 row lines, a list run of more than 100 item lines keeps its first 100, and a line under each cut run says how many lines the report holds, so each total is a count of the report's own lines, whatever Markdown makes of them: a nested `- - x` is one item line, an empty `-` is none, and lines in a fence that have these shapes are cut as any others.
  Every other line stays whole, and the command adds no line but the first one, the note under each cut run and the blank lines that set them apart.
  Before it writes or attaches anything, the command puts the comment through Dispatch's own check (`dispatchbody.Check`) and refuses with Dispatch's refusal, which names the block and its size; where the upload's answer names the file under another slug, it builds and checks the comment again before it posts.
  Where the issue already holds the file's name with the report's text, the command links that file and uploads nothing, so a run that attached the report but posted no comment can run again with the same arguments; where it holds other text, the command refuses with both sha256 digests and posts nothing.
  A comment that fails after the upload leaves the file attached, and the refusal names it.
  The report of a summary that `diagnose` wrote begins with a line that calls it a pod qualification and names the replayed session's hash and size, its frozen clock, and its differential against the Dispatch version or that it has none.
  The report of a summary that `record` wrote begins with a line that calls it a pod qualification and names only its frozen clock.
  Each such line says the reading is no Actions proof and no consumer reading; a proof summary's report has no such line.

Any other version is supported only once it is bound and qualified the same way.

## Submit an immutable invocation

Commit a reviewed JSON manifest in this same public repository.
Do not put secrets, private deployment identifiers or private source text in it.
Record its exact commit, blob path and SHA256 before requesting execution.
The provider fetches that commit with native Git, reads the blob with `git cat-file`, and verifies the digest before interpreting it.
It does not check out or execute code from the manifest's commit.
The provider's own checkout SHA is recorded separately.

After the workflow merges and the invocation is authorized, the bounded route is:

```sh
gh workflow run ci-proof-reader.yaml --repo cybermonklabs/legion --ref main \
  -f source-commit="$MANIFEST_COMMIT" -f source-path="$MANIFEST_PATH" \
  -f manifest-sha256="$MANIFEST_SHA256"
```

A window invocation adds `-f reading=true`.

This command is a route, not authorization to dispatch it.
The provider refuses live `proof` outside its main-only Actions workflow.
Only the read step receives `GH_TOKEN` and `GITHUB_TOKEN`, both from that job's `github.token`.
Checkout persists no credentials; setup-go uses `tools/go.mod`, the `go.dev` download base, an empty token and no setup cache.
The job requires Python 3 and PyYAML and builds the single native reader once.

### The provider identity a proof enforces

A proof runs only from this workflow on `refs/heads/main`.
The workflow's "Require the provider workflow on main" step checks `GITHUB_REF` and `GITHUB_WORKFLOW_REF`, and the `proof` command checks them again with the event, repository and token.
A dispatch with another `--ref` runs that ref's copy of the workflow: an unchanged copy fails at that step, before any source is read, and its retained `invocation.json` stays `incomplete`.
A copy changed on another ref is not this provider, so a consumer accepts only an invocation whose recorded `workflow_ref` is `cybermonklabs/legion/.github/workflows/ci-proof-reader.yaml@refs/heads/main`.
The provider is whatever `main` holds when the dispatch starts.
`invocation.json` records that commit as `provider_sha` (the run's `GITHUB_SHA`), with `workflow_ref`, `run_id` and `attempt`, from the job's first step, so even a failed run keeps them.
No input names an expected provider commit, and the provider compares its own commit with none.
A consumer that needs a particular provider reads `provider_sha` from the retained report after the run; a different commit is a different provider, not that one.
`source-commit` binds the manifest's commit, not the provider's.

The workflow has zero automatic runs per day, so it adds zero automatic runner-minutes and zero automatic compute dollars per day.
Each separately authorized dispatch adds one job: at most 10 configured runner-minutes for the four source profiles, or 360 for a window reading, including its 350-minute step and 340-minute reading limit.
At the [listed standard Linux gross price](https://docs.github.com/en/billing/reference/actions-runner-pricing) of $0.006 per minute, the configured compute envelope is $0.06 for a source-profile dispatch or $2.16 for a window-reading dispatch, before storage.
These are configured estimates, not measured durations, billed usage or additional allocation.
Neither envelope authorizes execution of the unfinished long-running consumer.
Consumer-specific runner-job and configured-time approval still comes from that consumer's source workflow and approved run set.
In particular, the retention/provenance/fault/two-window package-split consumers do not gain new jobs, a new run population or permission to exceed their existing bounds by using this workflow.

## Manifest schema 1

Unknown fields and trailing JSON values are refused.
All commit identities are 40 lowercase hexadecimal characters; all SHA256 values are 64 lowercase hexadecimal characters.
All source identifiers are explicit: there is no latest-run, newest-artifact or guessed-attempt selection.

Top-level fields:

- `schema`: `1`.

- `repository`: `cybermonklabs/legion`.

- `profile`: `kept-go-v9`, `race-api-976`, `same-suite-v1`, `runs-recorded-v1`, `ci-reading-v18`, `ci-reading-v23` or `kept-bun-v1`; any other profile is refused.

- `base_sha`, `head_sha`: actual comparison commits.
  Kept and same-suite require both; runs-recorded and Bun kept require two distinct commits; race requires only `head_sha`.

- `options`: typed reader options.
  Kept accepts only `packages`, the complete distinct changed-package list; the other profiles take none.
  Caller-supplied local `base` and `head` report paths are refused.

- `sources`: bound artifacts or job logs, described below.

- `reports`: one entry per individual native run or executed BEP result, never concatenated reports.
  Every source-based profile but Bun kept requires at least one; window readings take no sources or reports, and Bun kept reads its wrapper artifacts with no report entry.

- `race`: required for `race-api-976`; contains `test_list`, `parallel_test` and `pass_log`.

- `reading`: required for `ci-reading-v18` and `ci-reading-v23` and refused elsewhere; the window and optional bound train file described above.

- `moves`: required for `same-suite-v1`, optional for `kept-bun-v1` and refused elsewhere; each is `{"test", "from", "to"}`, described below.

- `require_files`: required for `kept-bun-v1` and refused elsewhere; the distinct changed Bun test files, from the repository's root, each a file of `base_sha`, whose entries the read of each side whose commit holds it needs: list a renamed file by its base path and carry it by its moves, and list no added file, which holds no test that passed at the base.

- `pull_request`: required for `runs-recorded-v1` and refused elsewhere; `{"number", "base_ref"}` names the candidate pull request and the branch it merges into.

- `suites`: required for `runs-recorded-v1` and refused elsewhere; each is `{"suite"}`, a `ci.yaml` job the consumer's check needs, described below.

- `input_exceptions`: optional for `runs-recorded-v1` and refused elsewhere; each is `{"reports", "keys"}`, described below.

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
Retained job metadata keeps each job's steps by name and conclusion, names the public workflow files give them.
Archive and individual member hashes and lengths must match before analysis.
Only declared regular ZIP members are extracted, to private generated paths.
Diagnostics check those same bytes but cannot establish live API identities.

A report has:

- `name`: unique within the invocation.

- `side`: `base` or `head`.

- `package`: the full Go import path present in its JSON events; for a `bun-junit` report, its target's Bazel package.

- `configuration`: the source execution configuration, and optional descriptive `flags` and `seed`.

- `format`: `go-json` or `test-log`; `bun-junit` for `kept-bun-v1`, which takes no other.

- `data`: its bound input reference.

- Exactly one of `bep` or `native_command`.

Each report binds its own distinct physical source and member path; a repeated input is refused even under a second source key, so one captured run or result cannot stand in for several reports.

`native_command` records the actual producer's argument array, beginning `go`, `test`, and containing `-json` and `-count=1`.
It is never executed by this reader.
The provider rejects cached output, missing package terminals, mixed packages, package-level failures that carry no test-level `fail` event and test-level `fail` events whose package terminal is not `fail`.
An event with no `Package` stands only as the `build-output` or `build-fail` event that `go test -json` writes for the package's test binary, with `ImportPath` the report's package, `<package>.test` or `<package> [<package>.test]`; it counts as no test event, and kept.py ignores it.
A test binary that fails to build therefore still fails as a package failure with no test-level `fail` event.
It preserves the source configuration and command declarations; it does not infer service settings, execution closure or approval from them.
No profile reads a native report's race setting or tags from this declared command: `same-suite-v1` prints it in a `DECLARED` row with the step that ran it.

`binding` requires `consumer` and `population`, a description of the complete reviewed population.
It optionally records `checkout_sha`, `original_base_sha`, `measurement_commit`, `sole_parent_sha`, `runner_jobs`, `seeds`, `counts` and bound `evidence` references.
A measurement declaration requires the original base, checkout and that base as sole parent.
The provider retains these declarations; it does not approve a measurement commit or establish its source closure, but it does classify the measurement's diff, below.
A head report's source head must equal `head_sha`.
A base report's source head must equal `base_sha`, or the bound `measurement_commit`.
For a base report from the measurement commit, the provider requires `original_base_sha` to equal `base_sha` and reads the commit itself: its only parent must be `base_sha`.
It also lists every file the measurement commit changes against `base_sha`, with no rename or copy detection, and classifies each file from its parsed contents at both commits.
A file that is added, deleted or of another type, or whose mode changes or is not `100644`, is `other`, also when its text change alone would be allowed.
A `BUILD.bazel` or `BUILD` file, parsed with Bazel's `buildtools` `build` package, is `external-tag` only when the head file, with each allowed addition taken out, prints exactly as the base file.
An allowed addition is the string `"external"` added to the `tags` list of a test rule, a rule whose kind ends in `_test` or holds `_test_`, or a new `tags = ["external"]` argument on a test rule.
Each addition may bring at most one Gazelle `# keep` marker, and only at the end of the tag's line: on the added element, on a new `tags` argument or on the `tags` list.
Any number of test rules in one file may gain the tag, such as both of a package's test rules.
Both files print whole, without buildifier's rewrite, which sorts lists and shortens labels: every statement and argument counts, and so does every comment except that one marker, a whole-line `# keep` above or after the tags and a comment at the end of another statement's line or on the line after it included; only layout does not.
The provider also lists every comment of each file in source order, read from every node of the parsed tree and from the file itself before anything is taken out of the head.
The head's list must be the base's plus the trailing markers of the additions, at most one for each, so a comment on any part of an addition that is taken out, such as one after the `tags` name, on the line of its `=` or inside a new list, is `other` too, with a reason that names the comments.
The tag on a rule that is not a test, a tag that replaces another, an addition with another comment or a second marker, and any other change are `other`, with a reason that names the first rule or statement that differs.
Every other file is `other`.
Any `other` file refuses a base report from the measurement commit before any comparison, and fails a runs-recorded measurement row, naming each such file and why.
`runner_jobs` cannot exceed 98.
Supplied seeds are distinct and nonnegative; kept requires a report for every declared seed, package and side, except the base side of a package the provider found absent at the base, so a 30-seed daemon population is not silently shortened.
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

### A package new at the head

Kept needs an executed head report for every listed package.
A listed package with no base report stands only where the provider's own reading of the base commit shows that the package had no test target there.
The provider reads the package's directory in the tree of `base_sha`, and of `original_base_sha` where the binding names another commit.
A `_test.go` file in that directory, or a `BUILD.bazel` or `BUILD` file there that names `go_test`, is a test target, and the invocation fails as `UNKNOWN <pkg> base` before kept.py runs.
So does a package the provider's known module layout does not place.
An omitted, unreadable, aborted or cached base report of a package that had a test target therefore still fails.
With no test target at the base, the package stays in `--packages` and has no base report; unchanged kept.py prints its own `UNKNOWN <pkg> base` line and exits 1.
`invocation.json` lists each such package, its directory and the commits read under `absent_base`.
The provider invents no base events and drops no package.

Besides the manifest's commit, the provider reads the base, head, measurement, checked-out and run-creation commits a profile names with native Git from the public repository, with no token.
It fetches each such commit's trees alone, and only the files it reads (`BUILD` files, a measurement's changed ones among them, and `ci.yaml`), into a repository in its private temporary directory; a measurement's blobs come in one fetch.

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
The shared `bep.ReadFile` parser must find a complete invocation, a `TargetConfigured` event of the result's label of kind `go_test rule` or `sh_test rule`, its completed target and the full result id.
An `sh_test rule` result is a Go test only as a wrapped `go_test`'s public test (`bazel/go/defs.bzl`), which runs its inner test `<label>_inner` under the public label.
The BEP names no inner, and a shell harness is an `sh_test` too, so an `sh_test` result is read only with `format: "test-log"`, and its converted log must hold at least one test's result of the declared package; a log that is no Go test output is refused, naming the report and the label.
For BEP reports, the declared full import path must match the target's package in the provider's known `packages/daemon`, `packages/envoy`, `packages/envoy/infra` or `tools` module layout.
Other historical or moved module layouts need their own explicit source binding rather than a guessed `test2json -p` value.
The converted report must have exactly one package terminal result.
`test2json -p` labels its events with that declared package; the log text alone does not prove which package's binary wrote it.
The target-label and source bindings establish the package association, and an `sh_test` must also show an individual test result: a shell log that merely prints `PASS` is not accepted.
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
Each report must have its own BEP binding, read from the artifact of a leg of `ci.yaml`'s `test-arm64` job, whose legs run the API's race tests: the job named `test-arm64 (<leg>)` and its artifact `bazel-bep-test-arm64-<leg>`, the one that leg uploads (`ordinary/bep.json`, and `fresh/bep.json` where the leg ran the daily pair, each with its logs under `testlogs/` beside it).
A report from any other job, or from another leg's artifact, is refused.
An API result of kind `sh_test rule`, such as the `with_tools_test` wrapper `api_test`, binds under its own label through its own converted `test.log` with `format: "test-log"`, as the BEP binding section says; a `go_test rule` result binds with either format.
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
The pinned leg helper's `TEST_NAME` filters it.
The model calls the pinned group dealer's `timings` and `deal(names, seconds, parallel, 3, 8)` and prints `sum(load.values())`.
Every listed test needs measured timing data: the algorithm's untimed median fallback is not accepted as proof.
Every terminal test JSON event needs its own `Elapsed`.
The named parallel test must have a parent `--- PASS` line in `pass_log`, and its `timings` seconds must equal the maximum raw `--- PASS` duration across that test and its subtests.
The comparison is the unrounded model at most `1265.0` seconds.
`race.json` retains names, timings, groups, loads, parallelism and the parity witness.
An unexecuted provider route does not establish that this bound passes on any consumer head.

### Same-suite model

Use `profile: "same-suite-v1"`, both `base_sha` and `head_sha`, `options: {}`, executed base and head reports, and `moves`.
Each move is a test the change moves to another package: `test` is its exact `go test` name, `from` its package at the base and `to` its package at the head, named as kept names packages.
The moves are the consumer's `LOST` lines that it excuses as moved; the provider does not choose them.
Each base report's package must be some move's `from`, and each head report's some move's `to`.

A report's suite is the caller job of `ci.yaml`: its Actions job name up to the first ` / `.
Its unit is its BEP artifact's name for a Bazel unit, or its job name for a native step.
A Bazel report's race setting and tags come from the canonical command line of the invocation that ran it, rules_go's `go/config:race` and `go/config:tags` settings, which `--config=race` and the tag configurations expand to.
The provider also reads the target package's `BUILD` file at the report's own commit and refuses a rule that sets `race` or `gotags`, which the command line would not show.
A native report's race setting and tags are not read: no bound input holds a native step's `go test` arguments, since its events carry none and its job log shows only the step's script.
Instead the provider names the step that ran the report's declared `native_command`, read from the job log the manifest binds for the report's own run, attempt and job.
The name is `<workflow path>:<job>:<step>`.
The workflow path comes from the log's `Uses: cybermonklabs/legion/<path>@<ref> (<commit>)` line.
The step is the one step whose header group prints the declared command, its arguments joined by single spaces, in its script.
Inside a composite action the step is the display name of the action's `##[start-action display=<name>;...]` line; otherwise it is the log's own `Run <first script line>` group header, the only name a job log gives a run step.
A consumer finds that step's source at both commits from this name: the workflow file at that path, the job, and the step whose script begins with that first line or the composite action's step of that display name.
A report has no step identity when its job has no bound log, the log has no `Uses:` line, or no step or more than one prints the command.

For each move, every base report whose package is `from` and where the test passed or failed names a suite and, for a Bazel unit, a race setting and tag set that ran it; the native base reports of one suite form one native pair.
For each of these, the head reports of that suite, and for a Bazel pair of that race setting and tag set, whose package is `to` must hold a `pass` of the test and no `fail`.
A native pair also needs a step identity for every report; like a Bazel pair, it may run in another unit of the suite at the head.
`report.txt` prints one line for each pair:

- `SAME` for a passing Bazel pair, with `unit=changed` where the units differ.

- `DECLARED <test> suite=<suite> unit="<unit>" native_command="<declared command>" step="<step>" base=<commit> head=<commit>` for a passing native pair, adding `head_unit=` where the test runs in another unit of the suite at the head, and `head_native_command=` or `head_step=` where the head's differ.
  A `DECLARED` row passes and claims no flag read: the consumer reads the named step's source at both commits and records that read.

- `MISSING` with `result=` the head's result (`absent`, `fail`, `skip` or `unfinished`) where the test does not pass there; a native pair's line adds each base report's `base_step=`.

- `NOSTEP` for a native pair with a report that has no step identity, naming why.

- `NOBASE` for a move no base report ran.

The last line is `SAME-SUITE moves=<n> failed=<n> declared=<n>`, counting failed moves and `DECLARED` rows, and the exit status is 0 only when no move failed.
`same-suite.json` keeps each move's pairs with their status, suite, flags, and base and head units, and each native report's declared command and step or the reason it has none.

### Run-provenance model

Use `profile: "runs-recorded-v1"`, distinct `base_sha` and `head_sha`, `options: {}`, `pull_request`, `suites`, the run sources and the executed reports those runs supplied.
Each run attempt that a source names is one row.
Its commit is its sources' `head_sha`, which a proof checks against the live run and job: `head_sha` makes it a head run, `base_sha` a base run and the bound `measurement_commit` a measurement run.
Any other commit fails the row.

The first line is the candidate.
A proof reads the pull request with its job token: its current head and the branch it merges into, and the merge base that GitHub's comparison of that branch with the head names.
A diagnostic reads the same from the local repository: `refs/pull/<number>/head`, `refs/remotes/origin/<base_ref>` as a fetch left them, and their `git merge-base`.
`CANDIDATE pr=<number> base_ref=<branch> head=<commit> merge_base=<commit>` is `ok` only when the pull request merges into `base_ref`, `head_sha` is its current head and `base_sha` is the actual merge base, so an older head or another base fails the invocation.

`suites` names each suite the consumer's check needs, and the `SUITES` line prints them.
A report's suite is the `ci.yaml` job that ran it: its job name without the matrix suffix GitHub gives a matrix job, so the suite of `test-arm64 (7)` is `test-arm64`.
A report from a suite outside `suites` fails its row.

Each run needs two artifacts of its `targets` job, each bound by a source of the row's run and attempt; without either, the row fails.
`event-fields`, member `event-fields.json`, records the run's event, the commit it checked out (`GITHUB_SHA`, a pull request's merge commit), its ref, its pull request's number or `null`, and its dispatch inputs.
`ci.yaml` writes it on each `pull_request` run and each `workflow_dispatch` run.
`ci-targets`, member `selection.json`, is the selection the run applied: the run, attempt and commit it was written in, the route `.github/scripts/ci-route.sh` gave the run, and the test jobs that route `started`.
The selection must be the run's own: of its run, of its attempt or an earlier one, and of the commit its event fields record.
An earlier attempt's selection stands because a re-run of failed jobs runs no `targets` job that succeeded, so the legs it re-runs read the selection an earlier attempt wrote, as `.github/scripts/ci-leg.sh` checks it.
GitHub lists in a re-run attempt a copy of each job it did not run again, with that job's own times, so a proof binds both artifacts to the row's attempt through that attempt's copy of `targets`.
A proof also compares the event fields' event with the live run's and requires a run of `.github/workflows/ci.yaml`.

The provider accepts one route, the one-job dispatch.
A one-job dispatch is a `workflow_dispatch` of a branch other than `main`, at the row's commit, whose event fields record no pull request, on the `named` route, whose one started job is the job its `job` input requested and the suite of each report it supplied.
The ref is compared exactly, as `ci-route.sh` compares it: `refs/heads/main` and a ref that is not a branch fail, and `refs/heads/Main` is a branch other than `main`.
The provider reads the ref for this rule only.
A head run is a one-job dispatch of the head, and a base or measurement run is a one-job dispatch of that commit.
A `pull_request` run supplies no head evidence: it fails on every side, as do a merge group, the schedule, the `full`, `group` and `release` routes and any other event.

Every suite's head report comes from a one-job dispatch of the head that named that suite; a requested `job` input alone, with no `selection.json` that started that job, proves nothing.
No rule fails an executed job outside the declared suites, because every run also runs jobs outside them, such as its `targets` job.
A proof keeps every job of the attempt in `runs.json`, and the `RUN` line prints `executed_jobs=<n>`, the jobs that did not conclude `skipped`; a diagnostic has no job listing and prints `executed_jobs=unread`.

Each run's effective inputs are the `on.workflow_dispatch.inputs` that `ci.yaml` declares at the run's creation commit, each with its declared default (empty where it declares none), overridden by the dispatch inputs its event fields record.
The creation commit is the commit the event fields name: a dispatch's own commit, or a pull-request run's merge commit, whose `ci.yaml` that run read; a pull-request run records no dispatch inputs and runs with the defaults.
A head run and a base or measurement run that supply reports of one suite need equal effective inputs, but for `request_id`: `legion gh` gives each dispatch its own, and it only titles the run.
A row whose `ci.yaml` inputs cannot be read fails.
A difference stands only in the keys an `input_exceptions` entry names for a report, which may be only `migration-base`: a manifest whose entry names another key, `job` included, is refused.
An exception names each report of a pair whose inputs differ, the baseline's report included: the reader checks the base or measurement run's reports and the head run's alike, and a report that no entry names with every key that differs fails the head row.
A `job` difference always fails, since the head run and the base or measurement run that supply one suite's reports each requested that suite as their one job.
A failing difference names the report, the keys and the base run.

Each job-log source is a counted job: every commit actions/checkout printed in it must have the tree of its run's commit, and a log with none fails.
A run with no job-log source fails, each report's job needs its own job-log source, each counted job must supply an executed report, and a report's side must match its run.
A proof also fails a row whose attempt or counted job did not conclude `success`.
Every report is executed evidence, as the report rules above require: a reused BEP result or a native command without `-count=1` is refused before any row.
A measurement run's commit must have `base_sha` as its only parent, its diff must have no `other` file, as above, and the binding must name `base_sha` as its original base and sole parent.
A proof row also keeps the run's path, event and creation time.
`report.txt` prints the `CANDIDATE` line, the `SUITES` line and one `RUN` line for each row, `ok` or `FAIL` with its reasons, and last `RUNS-RECORDED runs=<n> failed=<n>`, counting the candidate and each row that failed; the exit status is 0 only when nothing failed.
`runs.json` keeps the candidate, the declared suites and each row with its event fields (event, commit, pull request number and inputs, but not the ref, which can name a private branch), its applied selection (run, attempt, commit, route and started jobs), and its creation commit as `inputs_commit` and its `effective_inputs`.

The profile does not read the run's title: that is a metadata read the consumer makes itself, and a title can hold a private identifier.

### Bun kept model

Use `profile: "kept-bun-v1"`, distinct `base_sha` and `head_sha`, `options: {}`, `require_files`, the Bun artifacts of both sides as `sources`, a `bun-junit` report for each Bazel result of a `bun_test` target that is no harness, and optional `moves`.
Each source is an artifact of `head_sha`, read on the head side, or of `base_sha` or the bound `measurement_commit`, read on the base side.
It is a wrapper artifact named `bun-test-reports-<its job_id>`, a Bazel leg's `bazel-bep-*` artifact that declares the build events of at least one run (the member `bep.json`, `ordinary/bep.json` or `fresh/bep.json`), or the `bazel-bep-*` artifact of a leg of a validated empty part, which declares `empty-part` and no run's build events.
Any other source refuses the manifest, with a reason that names its case.
The cases are a `bazel-results-*` or `bazel-cache-*` artifact, a per-invocation Bazel results or cache artifact, which no `ci.yaml` job uploads and the reader does not read; a `bun-test-reports-<n>` whose `n` is not its `job_id`; a `bazel-bep-*` artifact that declares none of those three members and no `empty-part`; and an artifact of any other name.
Two sources of one side may not share an artifact name, since a side's store holds one directory for each name.
For the same reason an artifact name is one path component, with no `/`, `\` or NUL, that names something after its prefix: `bun-test-reports-<its job_id>`, or `bazel-bep-` and the leg, which keeps the older `bazel-bep-<job>-<unit>-<leg>` valid.
Any other name refuses the manifest.

A Bazel leg's artifact holds its Bazel runs in one of two layouts.
A current leg uploads `bazel-bep-<job>-<leg>` (`.github/scripts/ci-leg.sh`, `.github/scripts/leg-evidence.sh`), such as `bazel-bep-test-x86_64-3` of the job `test-x86_64 (3)`, with a directory for each Bazel run: `ordinary/`, and `fresh/` on a run that owes the daily pair.
A run directory holds the run's build events `<run>/bep.json`, each target's `test.xml` and `test.log` under `<run>/testlogs/`, and the run's Go ledger, whose `<run>/go-test-events/bazel/<the artifact's name after bazel-bep->/targets.txt` lists the labels the run requests.
The ledger also holds a copy of the run's build events, which the reader never reads.
An older leg uploaded `bazel-bep-<job>-<unit>-<leg>`, with one run's `bep.json`, `targets.txt` and `testlogs/` at its root.
The reader reads the artifact's root as a run where the archive holds a `bep.json` or a `targets.txt` there, or no entry under `ordinary/` or `fresh/` and is no empty part's leg, and reads each of `ordinary/` and `fresh/` that holds an entry as a run of its own.
A leg of a validated empty part runs no test and uploads only `empty-part` (`.github/scripts/ci-leg.sh`): an archive that holds that file and no other entry gives the reader no run, and it prints nothing for it.
A manifest that binds every `bazel-bep-*` artifact of a run binds such a leg by its `empty-part`: the store holds that file alone, the leg gives a `REPORT` line and no test row or `UNSUPPORTED` row, and one whose archive also holds any other entry, a directory included, is refused, since the reader then reads its root as a run.
No current job uploads a wrapper artifact, but the profile still reads one of an older run, whole.

A `bun-junit` report binds one result of one run of its leg.
Its `data` is the result's `test.xml` in the same artifact, and its `bep` has `stream`, that run's build events in that artifact (`bep.json`, `ordinary/bep.json` or `fresh/bep.json`, never the ledger's copy), and `result`, the full result id, with no `log` or `executed`.
Its `package` is the target's Bazel package, and its side is its artifact's.
This report binds a result of the ordinary run of a current leg, from the source `head-test-x86_64-3`, whose artifact is `bazel-bep-test-x86_64-3`:

```json
{
  "name": "head-contracts", "side": "head", "package": "packages/contracts", "configuration": "bun", "format": "bun-junit",
  "data": {"source": "head-test-x86_64-3", "member": "ordinary/testlogs/packages/contracts/bun_test/test.xml"},
  "bep": {
    "stream": {"source": "head-test-x86_64-3", "member": "ordinary/bep.json"},
    "result": {"label": "//packages/contracts:bun_test", "configuration": "<opaque configuration id>", "run": 1, "shard": 1, "attempt": 1}
  }
}
```

The provider checks each side's sources before the reader runs.
A refusal is an `UNSUPPORTED <side> <source or report>: <reason>` row, not an invocation error, and leaves its artifact out of the side's store.
It checks a leg run by run, for each run the reader reads of it, as above.
A run whose build events the archive does not hold, such as a run directory with no `<run>/bep.json`, is refused with a reason that names the run, since the reader reads it all the same.
So is a run whose build events the source does not declare, such as a `fresh/` run of a source that binds only `ordinary/bep.json`, so a failure in a run the manifest leaves out never reads as `KEPT`.
An archive that holds an entry under `fresh/` and none under `ordinary/` is refused, since a leg's ordinary run holds the tests the leg took.
Each run's `bep.json` must be a complete invocation, and hold no event id, or id an event announces, of other than one key, which the reader refuses.
The reader reads every result of a label named as a `bun_test` target is, `bun_test` or `bun_test_<lane>`, but a harness's.
A target whose `targetConfigured` event carries the tag `bun-runner`, which `bazel/bun/defs.bzl` gives every Bun test target but the public test of a `bun_test` with services, or whose kind is `service_test rule` or `timed_service_test rule`, that public test's kinds, is never a harness.
Any other target is a harness only where its package's BUILD file, or a `.bzl` file of the main repository that BUILD file loads, gives its name as a literal string to a call of another function and to no `bun_test` call, and no `bun_test` call of those files gives a name that is no literal string, since a list comprehension's or a macro's call can name any target.
A report that binds a harness's result is refused, since the reader prints no line of it.
A `bun_test` call is a call of `bun_test`, or of a name a `load` of the same file binds to it.
So the harness `//.github/scripts:bun_test_reports_test`, which `.github/scripts/families/ci_run.bzl` declares, is left out, and the untagged public target of a `bun_test` with services, which a literal `bun_test` call declares, is read.
Each result the reader reads of a run needs a report of its own, and no two such results of one run may share a label, run, shard and attempt under two configurations, since the reader names a result without its configuration.
Each such label that a `targetCompleted`, `testSummary` or `testResult` id of the run, an event's or one an event announces, names in a configuration must have a result in that configuration, so a result in one configuration never stands for another that holds none.
A result of a harness needs no report, since the reader leaves it out.
Each report's result must be a `PASSED`, `FLAKY` or `FAILED` result of a target named as a `bun_test` target is, with its completed build, configured as one of the kinds a `bun_test`'s public test has (`bazel/bun/defs.bzl`): `sh_test rule`, or for a test with services `service_test rule`, or `timed_service_test rule` where it also has a deadline.
An aborted, missing or reused result (`cachedLocally`, or `executionInfo.cachedRemotely`) is refused.
A report's `test.xml` member path must be the producer's `testlogs/<suffix after /testlogs/ in the output's URI>` in the directory of its run's `bep.json`, and where Bazel supplies the output's digest or length, each must match.
An output URI that is no `file:///` URI, or holds a percent escape, a `..` segment, a `?` or a `#`, is refused, since the reader takes the URI as written where Go would decode, fold or cut it, or read what follows `file://` as a host, and so name another file.
A run's targets file, `targets.txt` at the root or the ledger's `targets.txt` in a run directory, and a `test.xml.t` pattern beside a report's `test.xml`, must be bound where the archive holds them, since the reader reads them.
A refusal of one run refuses the whole artifact.
Every entry of a wrapper artifact's archive must be bound, since the reader reads every run it holds.
A base source of the measurement commit needs the measurement checks above before anything is read.

Each side's offline store holds `jobs.json`, `artifacts.json` and one directory for each accepted artifact, with only the bound members the reader reads, each at its path in the artifact: each run's `bep.json` and targets file, each report's `test.xml` and pattern, an empty part's `empty-part`, and a wrapper artifact whole.
It never holds the ledger's copy of a run's build events.
Each file of a store or root is written at its path under it, and a path that leaves it is an invocation error.
`jobs.json` lists the job of each of the side's sources with its attempt, conclusion, steps, start and end, from the live job listing of its attempt that a proof reads with its job token.
No other profile records a job's steps.
A diagnostic has no job listing: its jobs have no conclusion, steps or times, so the reader matches no artifact to a job, prints an unknown line for each artifact that holds a run, and the result fails.
Each side's root holds the `BUILD.bazel` and `BUILD` files, at that side's `base_sha` or `head_sha`, of the package of each label named as a `bun_test` target in any run of its accepted legs, and each `.bzl` file of the main repository that BUILD file loads: they tell the reader the directory bun ran each target in, and which such names another rule declares.
A measurement commit changes only `external` tags, so `base_sha`'s files stand for it.
The provider runs `python3 -I bun_test_reports.py --store <store> --offline --root <root>` once for each side, with no token in its environment, and with `--require-file` for each file of `require_files` at the base and each the head holds, and each move's `from` file at the base and `to` file at the head.
So a renamed test file is kept by its moves, and the base passes of a move's `from` file count as passes of required files; an entry of `require_files` that `base_sha` does not hold is an invocation error.
`kept-bun.json` records the files each side's read required, and `invocation.json`'s `side_arguments` records each side's exact reader command.

Each unknown line the reader prints is an `UNSUPPORTED <side> reader:` row with that line.
A side whose store holds no accepted artifact, since the checks above refused each of its sources, gets the reader's unknown line for a store of no artifact too.
A row the reader marks with `execution`, a reused result's row that the checks above refuse first, is an `UNSUPPORTED <side> reused:` row.
The reader exits 1 exactly when it prints an unknown line: an exit 1 with none, a traceback, any other exit, or a line that is neither a test's row nor an unknown line leaves the invocation incomplete.

The provider then compares the reports the reader printed on the side, each row's and each unknown line's `report`, with the inputs the side's store holds, so a difference between its checks and the reader's fails at one place.
It names an accepted result as the reader does, `<artifact> <label>` or `<artifact>/<run> <label>`, then ` (run <n>, shard <n>, attempt <n>)` unless all three are 1, and an accepted wrapper artifact, whose lines name the reports inside it, by its job.
Each printed report of no accepted input, and each accepted input of which the reader printed no line, is an `UNSUPPORTED <side>` row, but for a result whose `test.xml` declares no test (a `tests` count of one to 64 ASCII zeros), of which the reader prints nothing.
A line whose `report` is null names a job's or a leg's whole record, and stays out of the comparison.

A test is `<file>: <name>`, as the reader prints its file, from the repository's root, and its name, the describe blocks and its own joined by ` > `.
A test of a required file with a `pass` row at the base is kept where a head row of it passes and none fails, and lost otherwise.
A Bun move is `{"from": "<file>: <name at the base>", "to": "<file>: <name at the head>"}`, with no `test`: the base test is then kept by its head rows under the new file and name.
Each `from` appears once; the moves are the consumer's renames, and the provider does not choose them.
`report.txt` prints:

- `REPORT side=<side> run=<run>/<attempt> job=<job> commit=<commit> artifact=<artifact>` for each input a store holds, followed by `wrapper` for a wrapper artifact, `empty-part` for a leg of a validated empty part, and for a report by its run's build events, its name and its executed result: `events=<member> report=<name> result=<label> configuration=<id> bazel_run=<n> shard=<n> bazel_attempt=<n> executed`.
  So the inputs of the `ordinary/` and `fresh/` runs of one leg differ in `events`.

- Each `UNSUPPORTED` row.

- `KEPT "<test>"`, or for a moved test `KEPT "<from>" -> "<to>" moved head_reports="<reports>"`, naming the reader's reports that hold its pass at the head.
  The reader names a report of a run at the root `<artifact> <label>`, and one of a run directory `<artifact>/<run> <label>`, such as `bazel-bep-test-x86_64-3/ordinary //packages/contracts:bun_test`.

- `LOST "<test>" head=<statuses>`, or for a moved test `LOST "<from>" -> "<to>" moved head=<statuses>`, with `absent` where the head has no row of it.

- `MOVE-UNUSED` for a move whose `from` has no `pass` row of a required file at the base; it fails nothing.

The last line is `KEPT-BUN base_pass=<n> kept=<n> lost=<n> unsupported=<n>`, and the exit status is 0 only with no `LOST` and no `UNSUPPORTED` row.
`kept-bun.json` keeps each side's inputs, each Bazel input with its `events`, the files its read required, `UNSUPPORTED` rows and reader exit, and each test's result, head statuses and head reports.

## Outputs and failures

The workflow always attempts to upload `proof-reader-<runID>-<attempt>` with 90-day retention, including setup or reader failure.
The retained directory contains:

- `invocation.json`: provider and submitted manifest identities (including `expected_manifest_sha256` before blob fetch), mode, incremental actual source metadata, consumed/derived hash inventory, report associations, packages found absent at the base, exact invocation (for `kept-bun-v1`, each side's reader command with its own `--require-file` list, under `side_arguments`), reader hashes, normal reader exit code, errors and incomplete state.

- `input.json`: the exact submitted manifest bytes once acquired, even when its digest is refused.

- `report.txt`: unchanged reader stdout.

- `reader.stderr`: unchanged reader stderr.

- `diagnostic.log`: incomplete/error information, plus workflow step outcomes after an early failure.

- `race.json`: complete detailed model only for an accepted race timing/parity input set.

- `same-suite.json`, `runs.json` and `kept-bun.json`: the same-suite, run-provenance and Bun kept models.

- `bun-base.jsonl`, `bun-base.stderr`, `bun-head.jsonl` and `bun-head.stderr`: each Bun read's unchanged stdout and stderr.

- `reading.json` and, when bound, `train-lines.txt`: the window summary and reduced public train lines described above.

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
  --captures "$CAPTURE_MAP" --output "$NEW_DIAGNOSTIC_DIRECTORY" \
  --source-repository "$GIT_DIR"
```

`CAPTURE_MAP` is a JSON object mapping every submitted source key to its local captured ZIP or uncompressed job-log path.
It must name exactly those sources.
The output directory must not already exist and must be separate from all captures.
`--source-repository` names a local Git directory that holds the commits a profile reads; it is needed only where one does, and `proof` refuses it.
`diagnose` makes no network calls, and Git runs with `GIT_NO_LAZY_FETCH=1`, so a missing object fails rather than fetches; it cannot use live source or independence arguments, and labels its result `diagnostic-only`.
All seven profiles run in this mode; the window profiles take the recording captures described in "Window readings".
It verifies source bytes and reader logic, not API provenance, the production token path, standing reader placement or consumer acceptance.
Do not make fake-token or API-echo runs stand in for either route.
