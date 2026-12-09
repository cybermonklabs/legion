---
title: The simulator
description: legion-sim, the dev tool that runs a recorded window of a project's work again under admission, merge and priority rules picked by name, with how to collect a window, how to build, score, run, fit and forecast it, what each measure means, and what each run assumes.
sidebar:
  order: 7
---

`legion-sim` runs a recorded window of a Legion project's work again on a simulated clock, under one admission rule, one merge rule and one priority rule that you pick by name.
It is how a rule change is measured on the record before it runs live.

This page is for the person who collects a window and runs it: it gives every step as a command, says what each measure of a run means, and lists what each run assumes.

## What it is, and what it is not

`legion-sim` is a development tool of its own.
It is not a command of the `legion` CLI, and the CLI neither holds it nor imports it.

A run changes nothing.
It starts no agent, runs no daemon, opens no database and reaches no network.
All of its state is in memory, and it reads one window file.
The one part that reads a network is the collection, and every request it sends is a GET.

A run is not a prediction of what a rule would have done.
It is the record played again under another rule, under the assumptions this page lists, and a measure is only as good as the assumption it rests on.

## Build it

From the repository root:

```sh
cd packages/daemon
go build -o "$TMPDIR/legion-sim" ./cmd/legion-sim
"$TMPDIR/legion-sim" --help
```

## Collect a window

A window is one file: everything a run reads about a span of a project's work.
Seven steps make one window, and an eighth writes the capacity input that goes beside it.
Five gather what the tool reads and give each read its token, and the last three run the tool.

The export, the fetch and the read of the removal reasons stand outside the tool because each sends a POST to the system it reads: reading Cloud Logging is a POST, a git fetch sends `POST …/git-upload-pack`, and GitHub serves a merge queue removal's own reason over GraphQL alone, which is a POST.
`legion-sim collect` sends Dispatch and GitHub GET requests only, and every git command it runs reads a local clone with no transport at all (`protocol.allow=never`, `GIT_NO_LAZY_FETCH=1`).

Each command below names a repository, an owner, a cloud project, a namespace and a container as `<placeholders>`.
Fill in your deployment's own.
Work in a directory under `$TMPDIR`, never in a checkout, since a window's inputs are gigabytes:

```sh
mkdir -p "$TMPDIR/window" && cd "$TMPDIR/window"
```

### 1. Export the daemon's and the launcher's lines

The collection reads the daemon's lines from local files, one JSON object a line or one JSON array a file, gzipped or not.
Export one file for each hour of the window's reach, and write one manifest of sha256 digests a day, which the collection checks each file against.
Include the earlier gate history and slot grants and releases of issues that already exist when the reach begins.
For each tree's current generation, the collection keeps the last registration of each design step and its later gate changes.
A root's generation starts at a `todo` that is its first status and at each `todo` written over a status out of the workflow (`triage`, `backlog`, `icebox` or `done`); a `todo` written over a status in the workflow, the retry of a held root among them, starts none.
It writes those original lines with their source digests in `carried/gates.jsonl`, apart from `log.jsonl`.
For each issue, it also keeps the latest pre-reach slot grant with no later pre-reach release, in recorded time order.
Canonical slot lines and the grants and releases of each admission pass count; candidates passed over do not.
It writes the selected issue keys with each original grant payload and its complete gathered-source digest in `carried/slots.jsonl`, storing a shared pass payload once.
The carried records are JSONL objects with `sourceSha256` and `line`; a slot record also has an `issues` list selecting the surviving grants.
`line` is the original JSON object, or a JSON string of its exact bytes when a multiline payload needs quoting to keep the record on one line.
`collect.json` names both carried files when present, and `raw.json` checks their digests.
The reader seeds a carried slot at `From - Before`, with `Before=true`, after ordinary inputs have identified its issue.
A grant of an admission pass keeps the kind the pass gave it.
A canonical `slot taken` line carries no kind: its kind comes from an earlier line that the carry does not keep.
A grant whose issue is absent becomes an unreadable input with its identity, not an invented issue.
No other work before the reach enters the window, and neither carry changes caps, parts, boots, down spans or kept-message types.


The daemon's own lines:

```sh
filter='resource.type="k8s_container" AND resource.labels.namespace_name="<namespace>" AND resource.labels.container_name="<daemon container>"'
for day in 2026-11-21 2026-11-22; do
  mkdir -p "logs/$day"
  for hour in $(seq -w 0 23); do
    next=$(date -u -d "$day $hour:00:00 UTC + 1 hour" +%Y-%m-%dT%H:%M:%SZ)
    gcloud logging read "$filter AND timestamp>=\"${day}T${hour}:00:00Z\" AND timestamp<\"$next\"" \
      --project '<project>' --order asc --format json | jq -c '.[]' | gzip -9 > "logs/$day/$hour.jsonl.gz"
  done
  (cd logs && sha256sum "$day"/*.jsonl.gz > "manifest-$day.sha256")
done
```

The launcher's memory guard lines, which carry the kills signal, go to a prefix of their own, with the same two loops and `textPayload=~"^launcher: memory guard: "` added to the filter.
A manifest names each file by its path from the manifest's own directory, which is what `sha256sum` writes above.
An hour with no line leaves a file with no line in it, and that is how a reader tells a quiet hour from a missing one.

An export of several days is slow and can stop part way.
Run the loop again for the day it stopped on: an hour exported twice is the same bytes, and the manifest is written last.

### 2. Give each read its token

The collection reads Dispatch at the base URL `--dispatch-url` names, which `DISPATCH_URL` sets.
It sends the token in the file `--dispatch-token-file` names, which `DISPATCH_TOKEN_FILE` sets.

A pod whose Dispatch credential comes from the secrets broker (`DISPATCH_TOKEN_BROKER=1`) holds no token file.
There, run the collection under `dispatch proxy`, which sends each of its reads on to Dispatch with the session's broker token:

```sh
dispatch proxy --socket "$(mktemp -d)/sock" -- "$TMPDIR/legion-sim" collect …
```

The proxy runs the command with `DISPATCH_PROXY_SOCKET` set to its socket, which `--dispatch-proxy-socket` defaults to.
The collection then sends each read to that socket with no token, and the proxy sends it to the Dispatch its session resolves, so `--dispatch-url` is not read.
The proxy starts the command with its own environment, so a `DISPATCH_TOKEN_FILE` the pod holds reaches the collection too; the socket wins, and the collection neither needs nor reads that file.
A socket that does not answer fails the collection once its retries, about a minute of them, are spent, and the collection never falls back to `--dispatch-url` or the token file.
Put `dispatch proxy --socket "$(mktemp -d)/sock" --` in front of each command below that reads Dispatch, `collect git-wants` in step 3 and the collection in step 6, ahead of the scripts of this step.

The collection reads GitHub with one token for each owner whose repositories the window touches.
The secrets broker releases the token of one owner in a run, so each owner takes a run of its own, nested around the command.
Write one script for each level, so that no token is ever an argument and none is printed:

```sh
mkdir -p scripts
cat > scripts/tokens-outer.sh <<'SH'
#!/bin/sh
# Run a legion-sim command with one GitHub read token for each owner, each from its own
# agent-secrets run. No token is printed.
# Usage: tokens-outer.sh <binary> <reason> <legion-sim arguments...>
bin=$1 reason=$2; shift 2
exec agent-secrets GITHUB_READ --target '<owner-1>' --wait 120s --reason "$reason (<owner-1>)" -- \
  sh "$(dirname "$0")/tokens-mid.sh" "$bin" "$reason" "$@"
SH
cat > scripts/tokens-mid.sh <<'SH'
#!/bin/sh
bin=$1 reason=$2; shift 2
GH_1=$GITHUB_READ; export GH_1; unset GITHUB_READ
exec agent-secrets GITHUB_READ --target '<owner-2>' --wait 120s --reason "$reason (<owner-2>)" -- \
  sh "$(dirname "$0")/tokens-inner.sh" "$bin" "$@"
SH
cat > scripts/tokens-inner.sh <<'SH'
#!/bin/sh
bin=$1; shift
GH_2=$GITHUB_READ; export GH_2; unset GITHUB_READ
exec "$bin" "$@" --github-token-env '<owner-1>=GH_1' --github-token-env '<owner-2>=GH_2'
SH
chmod +x scripts/tokens-outer.sh scripts/tokens-mid.sh scripts/tokens-inner.sh
```

Add one middle script for each further owner, each holding its token in a variable of its own.
A repository whose owner no flag names is one the collection reads nothing of: it prints `not read: <owner>/<repo> (no GitHub token of <owner> was given)` and lists the repository among the inputs the window lacks.

### 3. Clone each repository the window's pull requests live in

The collection reads git from local bare clones, one for each repository, and fetches nothing itself.
Which repositories those are comes from the window, not from a list made by hand: ask the tool first.
It takes the window's own flags, reads Dispatch and GitHub, and writes nothing:

```sh
sh scripts/tokens-outer.sh "$TMPDIR/legion-sim" 'read what a recorded window needs of git' collect git-wants \
  --project '<PROJECT>' --from 2026-11-21T19:26:24Z --to 2026-11-25T06:01:15Z --before 168h --after 5h \
  --tick-interval 1h --collector "$(git -C '<the legion checkout>' rev-parse HEAD)" \
  --census-repository '<owner>/<repo>' \
  --log logs --git-dir '<owner>/<repo>=git/<owner>__<repo>.git' > wants.txt
```

It prints one line for each repository, commit and merge the clones given do not answer:

- `clone <owner>/<repo>`: a repository whose pull requests the window names and no `--git-dir` clone holds, so no repository of the window is left out of the clones without a word.

- `<owner>/<repo> <commit>` and `<owner>/<repo> <commit> #<n>`: a base commit, or a commit of the pull request `<n>`, that the clone of that repository does not hold.
  The commits of a pull request are its heads, and the commit GitHub records it merged as where the window holds no commit of its base branch: the first parent of that commit is the tip its heads are read against.

- `merge <owner>/<repo> <a> <b>`: a merge the collection's git phase will make in a clone made without file contents, whose blobs the fetch below brings in.
  Such a clone takes `--raw`, below: which merges those are rests on the window's own reading of the work the record holds, and without it the tool refuses the clone and names nothing of any repository.
  `--merges-left` names them for every clone given, one holding its file contents and one made without them alike, and counts them on standard error by repository, the merges of a head with a base commit of its chain apart from those of a pair of heads: the merges the git phase of the `--raw` directory still has to make, which are the merges a `--resume` of it runs.
  With `--merges <N>` beside it, it names only the merges a collection of that directory under that cap makes, so a cap is counted before it is chosen (step 6).

Clone each repository it names and fetch the heads of its pull requests:

```sh
mkdir -p git
git clone --bare "https://github.com/<owner>/<repo>.git" "git/<owner>__<repo>.git"
git -C "git/<owner>__<repo>.git" fetch origin '+refs/pull/*/head:refs/pull/*/head'
```

`git clone --bare` writes no fetch refspec, so the second command names the refspec itself.
Most of the commits the tool then names are heads a force push replaced, which `refs/pull/<n>/head` no longer names and that fetch of the pull requests does not bring in; GitHub serves each of them by its sha all the same.
Fetch every commit the tool names for one repository in one command, each into a ref of its own under `refs/sim-wants/`, and run the tool again until it names none:

```sh
awk '$1 ~ "/" && !seen[$1 " " $2]++ { refs[$1] = refs[$1] " +" $2 ":refs/sim-wants/" $2 }
     END { for (repo in refs) print repo refs[repo] }' wants.txt |
while read -r repo refspecs; do
  dir="git/$(printf '%s' "$repo" | sed 's|/|__|').git"
  git -C "$dir" fetch --quiet origin $refspecs
done
```

The `awk` reads the commit lines alone: a `clone` or a `merge` line begins with a word that is no repository.
Each commit needs a ref of its own because git removes an object no ref reaches, and a head a force push replaced is reached by none.
The fetch only reads from GitHub, as the clone does: it brings those commits into the clone and writes nothing anywhere.
A commit no fetch brings in stays an input the window lacks, which the collection counts and names.
It is no failure of the collection.

A repository too large to clone whole is cloned without its file contents, with the filter on the clone and on the fetch of its pull requests' heads:

```sh
git clone --bare --filter=blob:none "https://github.com/<owner>/<repo>.git" "git/<owner>__<repo>.git"
git -C "git/<owner>__<repo>.git" fetch --filter=blob:none origin '+refs/pull/*/head:refs/pull/*/head'
```

Such a clone holds every commit and tree of the refs it fetched and no file contents, and it fetches a blob from GitHub as a command reads one.
Leave it out of the `git-wants` above: without `--raw` the tool refuses a clone made without file contents, and then names nothing of any repository.
With no `--git-dir` for it, the tool names the repository as `clone`, with each of its commits, every time it runs, so leave those lines out of the loop above, as `grep -v '^<owner>/<repo> ' wants.txt | awk …` does, and run the tool again until it names nothing else.
Give the clone to the collection of step 6 with the others.
The collection reaches no remote, so each commit the clone lacks is an input the window lacks, as it is of any clone, and so is each of its merges that reads a blob the clone lacks, of the reason `git-error`, naming the object git could not read.
The commits and blobs such a clone lacks are fetched from what `git-wants --raw` names once that collection has written its raw directory, below.

The merges the tool names rest on the window's own reading of the work the record holds, so it names them for a window whose reads of Dispatch and GitHub are done, with `--raw <the raw directory>` of that collection, which it reads and never writes:

```sh
sh scripts/tokens-outer.sh "$TMPDIR/legion-sim" 'read what a recorded window needs of git' collect git-wants \
  --project '<PROJECT>' --from 2026-11-21T19:26:24Z --to 2026-11-25T06:01:15Z --before 168h --after 5h \
  --tick-interval 1h --collector "$(git -C '<the legion checkout>' rev-parse HEAD)" \
  --census-repository '<owner>/<repo>' \
  --log logs --git-dir '<owner>/<repo>=git/<owner>__<repo>.git' --raw raw/w1 > wants.txt
```

It then sends no request for a file that directory holds whole, and the merges it names are the ones the collection that carries that directory on will make: a repository whose git file that collection takes as it stands is a repository it names no merge of.
It is held to that collection's own configuration, as a resume is, so give it the flags of that collection with the new clone added: a `--git-dir` the directory was collected with and this run is given none of refuses it, and so does a window of another span.
It may be run while that collection still runs: it reads that directory and leaves every file of it, the ones a collection is part way through writing included.

Of a clone made without file contents, fetch the commits it names first, with the loop above and the filter on that repository's fetch:

```sh
git -C "git/<owner>__<repo>.git" fetch --quiet --filter=blob:none origin $refspecs
```

It names the merges of such a clone only once the clone holds the commits they are made of, so run it again after that fetch.
Fetch the blobs of the merges it then names before a `--resume` of that collection reads them: run each merge in the clone with git's fetch on demand allowed, so that git fetches the blobs that merge reads and nothing else.
Each merge writes its own trees and blobs into an object directory of its own, whose packs — what the fetch brought in — go into the clone, and the rest is thrown away:

```sh
awk '$1 == "merge" { print $2, $3, $4 }' wants.txt | while read -r repo one two; do
  dir="git/$(printf '%s' "$repo" | sed 's|/|__|').git"
  objects=$(mktemp -d "$TMPDIR/sim-fetch.XXXXXX")
  GIT_OBJECT_DIRECTORY="$objects" GIT_ALTERNATE_OBJECT_DIRECTORIES="$PWD/$dir/objects" \
    git -C "$dir" merge-tree --write-tree --no-messages --name-only -z "$one" "$two" >/dev/null
  for pack in "$objects"/pack/*; do
    if [ -e "$pack" ]; then mv "$pack" "$dir/objects/pack/"; fi
  done
  rm -rf "$objects"
done
```

`git merge-tree` ends with status 1 for a merge that conflicts, which is a verdict and no failure of the fetch.
Every one of these steps only reads from GitHub: a clone, a fetch of refs, a fetch of the commits the tool names and a fetch of blobs, and no write of any kind.
The tool names the merges the collection will make, which the fetch does not change: it names the same merges after the fetch, and the loop run again over them reads the clone alone and brings nothing in.
So a repository cloned without file contents is collected in two passes: the first writes the raw directory and leaves each commit the clone lacks and each merge that reads a blob it lacks an input the window lacks, and a `--resume` after these fetches reads every one of them again.

The collections of several windows may read one clone at the same time, and a collection writes nothing of its own into it that outlasts it: each merge makes a directory of its own under `sim-merge-objects` in the clone's git directory, writes its merged trees and blobs there, and removes that directory as it ends, with `sim-merge-objects` itself when no merge beside it holds one.

### 4. Write the provider record

The deployment's record of the model provider is one JSON object a minute, with these members and no others:

```json
{"minute": "2026-11-21T19:26:00Z", "uncached": 2825036, "limit": 5500000, "limit_source": "deployment-log", "limit_scope": "a-model", "own": 23, "provider": 0}
```

`uncached` is the project's uncached input tokens in the minute that starts at `minute`, and it may be below zero where a counter was reset.
`limit` is the uncached input tokens a minute the limit in force allows, `limit_source` where that value was observed and `limit_scope` what it limits, each `null` before the first observation.
`own` is the refusals the project's own limit gave in the minute, and `provider` the refusals the provider gave.
Write the file from your deployment's own record of the provider, one line for each whole minute of the window's reach.
The collection reads it and checks it against a manifest where one names it.

### 5. Read each merge queue removal's own reason (optional)

GitHub serves the reason a pull request left a merge queue over GraphQL alone.
The collection cannot read it, so it classifies each removal from the pull request's timeline and the window's merge group runs (assumption 22).
To measure that classifier, read the reasons once, outside the collection, and give the file to `build`:

```sh
query='query($q:String!,$endCursor:String){search(query:$q,type:ISSUE,first:50,after:$endCursor){issueCount pageInfo{hasNextPage endCursor} nodes{... on PullRequest{number repository{nameWithOwner} timelineItems(itemTypes:[REMOVED_FROM_MERGE_QUEUE_EVENT],first:100){nodes{... on RemovedFromMergeQueueEvent{createdAt reason}}}}}}}'
day=2026-11-21
while :; do
  gh api graphql --paginate -f query="$query" -F q="repo:<owner>/<repo> is:pr updated:$day..$day" \
    | jq -c '.data.search.nodes[] | select(.number != null) | .number as $n | .repository.nameWithOwner as $r
        | .timelineItems.nodes[] | {repo: $r, pr: $n, at: .createdAt, reason: (.reason | ascii_downcase)}' \
    >> reasons.jsonl
  [ "$day" = "$(date -u +%F)" ] && break
  day=$(date -u -d "$day + 1 day" +%F)
done
jq -s '.' reasons.jsonl > reasons.json
```

GitHub's search answers at most 1,000 results for one query, so read one day at a time; `--paginate` follows `endCursor` through the pages of each day.
Read every day from the window's first day through the day of the read, by `updated:`: it matches a pull request on the day of its last update alone, which for one removed from a queue inside the window is the day of that removal or a later one, up to the read itself.
So each such pull request falls on one of the days read, and `created:` would leave out one opened before the window.
The days are read in order.
After each day, the loop reads the UTC date again, and it stops only when the day it read is that date.
So when midnight UTC passes during the read, the loop reads the new day too.
A pull request that an update moves while the loop runs is read on its earlier day, before that update, or on its new day, which comes later in the loop.
The reasons reach a run as each removal's cause.
`build` takes GitHub's reason wherever the file gives one and the reader's classifier everywhere else, and each removal of the window names which of the two it took.
It keeps the comparison of the two apart, as the window's validation, so that a reader can measure the classifier against GitHub's own reasons.

### 6. Run the collection

Run the collection through the scripts of step 2, so that it holds every owner's token at once:

```sh
sh scripts/tokens-outer.sh "$TMPDIR/legion-sim" 'collect a recorded window for the simulator' collect \
  --project '<PROJECT>' \
  --from 2026-11-21T19:26:24Z --to 2026-11-25T06:01:15Z --before 168h --after 5h \
  --part '2026-11-21T19:26:24Z,<release>,<the daemon commit>,<the rule that release ran>' \
  --tick-interval 1h --gate-step spec --default-assignee '<the project default assignee>' \
  --collector "$(git -C '<the legion checkout>' rev-parse HEAD)" \
  --github-rate 2 --census-repository '<owner>/<repo>' --skip-repository '<owner>/<a repository to read nothing of>' \
  --log logs --log-manifest logs/manifest-2026-11-21.sha256 --log-manifest logs/manifest-2026-11-22.sha256 \
  --launcher-log kills --log-manifest kills/manifest-2026-11-21.sha256 \
  --provider provider/minutes.jsonl \
  --git-dir '<owner>/<repo>=git/<owner>__<repo>.git' \
  --out raw/w1
```

What each flag of the window means:

- `--from` and `--to` bound the window the measures are read over.

- `--before` and `--after` are how far the inputs reach before it and past it: `--before` gives the state the window opens in, and `--after` the run-out in which its last work ends.

- `--part` names each stretch the window ran under one release of the daemon, as `<start>,<release>,<commit>,<rule>`: the rule is the admission rule that release ran, which a forecast of the window runs under.
  The reader matches the configured start to the first completed boot at or after it within the reach, but starts the part at that boot's process-start marker, before admission reconciliation.
  This is the trace's `Boot.At`: the first deployment leak-check, stale-plugin-install or store-opening line (`ProcessStart`), or the first `legion workflow boot stage` at `prompts` when those lines are absent.
  A boot with no process-start marker keeps its `legion daemon started` readiness boundary.
  That boundary ends the preceding part, so boot-time slot releases belong to the release that wrote them.

- `--tick-interval` is the deployment's controller wake interval, `--gate-step` a step of its design gate, and `--default-assignee` the project's default assignee where the record names none.

- `--collector` is the commit the collection runs from, which the window records.

- `--github-rate` paces the requests, and `--github-reserve` (3,000 by default) is the share of GitHub's quota the collection leaves the daemon and everything else.

- `--census-repository <owner>/<repo>` names the one repository whose every pull request the collection discovers, whether or not an issue of the window names it: a window of Legion's own work names `cybermonklabs/legion`.
  Any name GitHub answers for the repository will do: the collection resolves it as it resolves every repository name, before it writes anything, and `collect.json` and `raw.json` (as `census_repository`) record the canonical name GitHub gives it.
  Neither the name given nor its canonical name may be skipped or an occupancy repository.
  A resume that names the same repository by any of its names carries the collection on; one that adds a census repository to a collection that named none, drops it, or names a repository GitHub answers with another canonical name is refused and leaves the directory as it was.
  It also selects the capacity reads below: without it, the collection makes none of them and writes no file under `capacity/` but an occupancy repository's, reads no repository's whole list of pull requests, and the capacity input's `pull_request_discovery` is `not_collected` (step 8).

- `--skip-repository` reads nothing of a repository, which is how a window skips one whose history is huge and whose pull requests the project never queued.
  The window lists a skipped repository among the inputs it lacks; it is no gap in the census repository's pull requests.

- `--occupancy-repository <owner>/<repo>`, which may be given more than once, reads another repository for its Actions runs of every event in the reach and every attempt's jobs of each run, and for nothing else: no pull request, activity, check run, source file or git.
  It reads them with or without `--census-repository`, and it adds no capacity read of any other repository.
  `raw.json` names each such repository with the reach its reads covered, and the capacity input keeps its runs and jobs and never takes it as a source of pull requests.
  It may be neither a repository of the window nor one that `--skip-repository` names, and its owner needs a token, as step 2 gives each owner.

- `--trace-manifest <file>`, which may be given more than once, reads the source runs of a trace manifest (API-contract v18's derived jobs/requests shape, replay templates or recorded observations): each distinct run its traces name, once (`GET /repos/{owner}/{repo}/actions/runs/{run_id}`, which keeps its head and its attempt), and every page of its jobs of every attempt with their steps (`filter=all`), under `capacity/<owner>__<repo>/traced-runs/` and `traced-jobs/`, and nothing else of its repository.
  A run the collection's own capacity reads list already has its jobs read once, by that listing, and no `traced-jobs/` file of it is written.
  The manifest is read with the strict decoder `capacity run` reads it with before any request, so an unknown member or a `schema_version` other than 1 stops the collection there; a trace with no `selection_rule` is read like any other, and is unbounded.
  The capacity input keeps those runs and jobs apart from the window's own (`traced_runs`, `traced_jobs`), and a resume is held to each manifest's sha256.

- `--merges none` has the git phase make no merge at all, for a window wanted before the hours of its merges are; the default, `--merges all`, makes each of them.
  `--merges <N>`, a whole number of at least 1, makes at most N of each head's merges with the base commits of its chain, for a window whose merges would take longer than its readers can wait.
  What each of those collections writes, and the `--resume` that makes the merges it left, is below.

The collection prints what it read and wrote: the files, the lines, the issues, the repositories, the pull requests, the heads, the verdicts, the pairs it merged, every input the window lacks, and the reads it sent each system.
It also prints `collect: GET <path>: <N> requests` for each GitHub listing it reads, and the count of each repository's runs before it reads their jobs.
It takes hours on a window of several days, mostly waiting on GitHub's quota.

Each `collect` makes these GitHub reads of each repository of the window, whatever its other flags.
Each listing is read 100 items to a page wherever GitHub serves it whole at that size, one request a page, and every read is held to `--github-reserve` and `--github-rate`:

- The repository itself, whose canonical name the collection reads it under.

- The window's merge group runs and pull request runs, and each pull request that the window's issues, merge state reads and merge groups name, with its timeline.

- The walk of each base branch, below.

- The merge queue's settings of each base branch.

A collection given `--census-repository` makes these capacity reads of each repository of the window as well, and a collection given none makes none of them:

- Each pull request's commits.

- Every run of every event in the reach, and every attempt's jobs of each run: one request for each 100 jobs of a run, and more for a run whose jobs GitHub keeps refusing a page of at that size (below).

- The activity record of the default branch and of each pull request's base and head branch, every page of it from the branch's creation: on 2026-12-06 the record of the `main` branch of cybermonklabs/legion was 51 pages.

- The check runs of each head that a pull request, its timeline, a merge group run or a run's pull request names, read with `filter=all`, since GitHub's default lists only the newest check run of each name.

- The permission of each `User` who reviewed a pull request before the inputs' end, a review before the reach included: one request for each such user of the repository.
  It reads the permission the user holds on the day of the collection, not the one the user held at the review.
  A `Bot`'s review reads none.

- The repository's workflow list.

- For each `pull_request`, `pull_request_review` and `pull_request_target` run whose referenced workflows name no revision of its event's ref, the log of one job of the run that ran: the collection keeps only the log's checkout lines and its digest.

- The log of each job that ran of the acts that cancel merge group runs, each known by its run's workflow file and its own name: `ci.yaml`'s `cancel-started` job (`started_act`), `merge-group-removed.yaml`'s `cancel-removed-group` job (`removal_act`), and `dequeued.yaml`'s `cancel-dequeued` job (`dequeued_act`), which cancelled a removed group's run until #6266 deleted that workflow on 2026-11-29, in the runs of the revisions that held it.
  The collection keeps only the act's lines from its first decision to cancel a run on, each with its line number in the log and what it says — a decision naming the run, a call to cancel it, GitHub's acceptance of the call, or a refusal with the HTTP status the line names — beside the act and the log's digest.
  The started act and the dequeued act write no line for a call: each makes one call for each decision, the started act after all its decisions and the dequeued act right after each, and writes a warning only when the call fails, so the collection keeps after each of their decisions a call marked `inferred`, standing on the decision's line, which says the act made the call and nothing of when or of GitHub's answer.
  The removal act writes its own `cancel <id>` line before each call, which is kept as the call.
  A job whose log is read for its checkout lines as well is read once, and keeps both.

- For each run that concluded `cancelled`, the annotations of the check run of one of its jobs, the one with the lowest id of those that ran and were cancelled, every page at 100 a page: the collection keeps only an annotation naming the concurrency group a newer run of which cancelled the run, or the actor of a forced cancel, and the pages' digest.
  A run none of whose jobs ran and was cancelled has none read.
  Neither record decides anything: which act stopped which run is for the cancellation policy to judge from them, and a 409 is a call that did not stop the run.
  GitHub's 404 or 410 for a log or for annotations is kept as that input unavailable, with its reason; any other refusal stops the collection, as every other read's does.

- Each workflow file and `CODEOWNERS` file at each revision the runs and the base branch's activity name, and at the clone's `HEAD`, the candidate revision: git reads it from the clone, and one contents request reads it where the clone does not hold it.

GitHub can answer a page too large for it to serve with a 5xx, or with no whole answer, on every read, so where a page of a pull request's commits, a run's jobs, an activity record, a head's check runs or the workflow list still meets one after the collection's own retries, the collection reads that listing again from its first page at 50 items a page, then at 25, keeps the first that reads whole, and its `collect: GET <path>: <N> requests` line counts every request of each size and names each size refused and the one that read.
A 404, a rate limit and any other refusal try no other size, and where every size is refused, the collection stops with an error that names the path and each size, and writes no file of that listing, so `--resume` reads it again.

The census repository that `--census-repository` names gets two listings more, which no other repository gets:

- For each base branch, the pull requests into it, most recently updated first, up to the first page that holds one updated before the reach.

- The inventory: every pull request of the repository, oldest first, to its last page, with no filter of base or date.
  It finds the pull requests whose base changed after the window, and it grows with the repository: on 2026-12-06 the inventory of cybermonklabs/legion was 72 pages and 7,182 pull requests.

Each pull request those two listings find that was open at some moment of the reach is read as well, with its timeline and its commits, and the reads of runs, check runs, permissions, activity and files above cover it as they cover the others.

So a collection given `--census-repository` costs more as each repository's history grows and as the time between the window and its collection grows, not only as the window grows.

The walk reads each base branch the window's pull requests and merge groups stand on.
The collection lists the branch's commits from the tip it has now back to a day before the inputs' reach, walks that listing from first parent to first parent, and reads the pull request GitHub records the merge of each commit as: the pull request the commit's squash suffix names, else the pull requests GitHub lists of the commit.
The walk ends a day past the end of the window's inputs, `--to` plus `--after`: the collection reads the pull request of no commit the branch took after that, since GitHub cannot record its merge inside the window, and the merges the collection writes end at the inputs' end.
That bound limits the reads of each commit alone: the listing still runs to the branch's current tip, and the collection drops the commits past the bound only once it has read every page of it, so the listing grows with the time since the window, and a window collected a month after its end lists a month more of each branch than one collected the day after.

#### Resume a collection that stopped

A collection of several days takes hours, and a run that long meets things that end it: a read token whose grant ends, a pod that goes away, a machine that reboots.
Run the same command again with `--resume` added, and the same `--out`:

```sh
sh scripts/tokens-outer.sh "$TMPDIR/legion-sim" 'resume a recorded window for the simulator' collect \
  --resume --out raw/w1 \
  ... every other flag of the run that stopped, unchanged ...
```

The collection reuses every file the run before it left whole, and sends no request for what one of them holds: the pull requests, the timelines, the Actions runs, each issue's events, the gathered lines, each repository's git readings and pair verdicts, and each file under `capacity/`.
An earlier collector wrote each head's check runs as GitHub's default lists them, the newest of each name, to `capacity/<owner>__<repo>/checks/<head>.jsonl`; a resume keeps such a file as it is, reads the head again with `filter=all` into `checks-all/<head>.jsonl`, and the capacity input reads only the latter.
It takes the answers of its walk of the base branches from `collect-walk.jsonl`, which the run before it wrote each of them into as it read it, so a resumed walk sends no request for a commit that run had placed, and it walks no branch at all of a repository whose `merges/<owner>__<repo>.jsonl` it holds whole.
It takes the first issue listing and project-log discovery keys from `collect-issues.jsonl`, with each issue's first-read `parent` and `blocked_by` links, including links changed after the events' cutoff.
The collector writes that metadata before the dependent events file becomes reusable, and keeps it after the collection finishes; it is no input of the simulated window.
A resume sends neither a detail request nor an events request for an issue whose events file it reuses.
An issue with no reusable events file still gets a full detail and events read, and a 404 still records a missing issue.
The merge queue's settings are read again.
A resume that takes `log.jsonl` and finds either carried file missing, as a run that stopped before writing it leaves, reads the gathered lines again, held to their manifests, for the missing pre-reach carry alone.
Without `--resume` a collection refuses a directory that holds anything, because a collection that started again from nothing would send GitHub every request twice and spend the hours again.

Each file is written under a name of its own and renamed once it is whole, so a file under its own name is a whole file.
`collect.json` and `raw.json` are written the same way, and each rename replaces the record the directory held.
A run that fails as it writes one of them leaves the earlier record whole and tries to remove its part.
A run that is stopped there leaves the earlier record whole beside its part, and the next resume removes that part.
A part under `collect-git/`, of a cut git record, stays until the collection finishes and removes that directory.
The collection syncs no file to disk, so this holds when its process stops, not when the machine loses power.
A copy of the directory made while a collection still writes it is not a whole collection: stop the collection before you copy the directory.
A directory an older collector left has no `collect.json`, and a resume of it takes a file as whole when every line of it parses as the JSON its kind holds and it was written more than a minute before the directory's newest file; the files of that last minute are read again, since a stop can cut a file at a line boundary, where every line parses and the file is short all the same.
An unfinished older directory with reusable issue events but neither saved discovery metadata nor a valid completion manifest is refused before any Dispatch request or change to its existing files.
Its cutoff events cannot recover the first detail read's later parent and blocker links.
Keep the saved directory; a cold collection in a separate new directory can record that missing state without overwriting it.
This limit does not prevent reading issues whose events still need collecting, or restoring a finished older directory.

A repository's git phase is the longest stretch of a collection of a busy one: one `git merge-tree` for each head a run reads the merge state at against each base commit it meets, and one for each pair of pull requests whose stretches and paths meet, hours of them for a repository of a few hundred pull requests.
A head is one a run reads where a read of a merge state in the window's log names it, and, for a window whose log holds no such read at all, where the head stood at the end of a stretch of an issue's recorded work in which its pull request could conflict with its base, which the reader of the raw directory builds that window's reads at; those heads are merged with every base commit of their chains that touches them, up to the tip of the base branch.
The git phase reads the stretches of each issue's work, and the issue each pull request is of, from the directory the collection has written by then — the daemon's log, each issue's Dispatch events and each pull request — through the very trace and the very attribution the reader of a raw directory builds its window with, so that the heads this phase merges are the heads that window's runs read and no others.
A window whose parts stand at no `legion daemon started` line of its reach is one no reading can place, and the collection stops there with that error rather than merging for hours under a rule it read wrong.
A run decides each read of a merge state on the head of the read itself, so the verdicts of any other head are ones no run reads: such a head's reading in `git/<owner>__<repo>.jsonl` holds its tip, its merge base and the paths the pair verdicts are chosen by, with an empty list of verdicts, and no merge is made for it.
The collection writes each block of that work into a record of its own as it finishes it, and a resume writes those blocks into the files and carries on after them, so a stop costs at most the block it cut.
`collect-git/<owner>__<repo>.jsonl` holds the lines of each finished block of the repository's git file: the commits' block, which ends at its `done` line, and then each pull request's, which ends at the `done` line naming that pull request; each of those `done` lines names the rule the block was written under, `"rule":"read-heads"`, and whether the collection that wrote it was given a clone of the repository, `"clone":true`.
`collect-git-pairs/<owner>__<repo>.jsonl` holds the lines of each batch of pair verdicts already merged.
A resume writes the blocks each record holds into the git file and the pairs file first, with the paths, the counts and the verdicts they carry, and reads and merges only what follows them.
A block that names another rule, or none, was written by a collector of another rule — one that merged every head, whose verdicts stand where this collection's own would wherever every head of the block is a head a read names — so the record is left out whole and the repository is read again, which the collection says on its standard error, and git's verdict of each merge it records stands, so those merges are made no more.
A record written with no clone of the repository, whose every head and base commit is an input the window lacks, is left out the same way where the resume is given a clone: the repository is read again, and the clones are the one part of `collect.json` a resume may add to.
A whole `git/<owner>__<repo>.jsonl` of such a collector, or written with no clone, is read again the same way, and so are the pair verdicts that rest on it.

An input of the reason `git-error` is a failure of the collection that met it and no fact of the window: git's merge of two commits a clone holds answers the same way every time it is made, and a reading the window lacks is one a run's model decides where git could have answered it.
So a resume reads again every block of `collect-git/` that holds one, every pair of `collect-git-pairs/` from the first that holds one, and a whole `git/<owner>__<repo>.jsonl` or `git-pairs/<owner>__<repo>.jsonl` holding one, which it says on its standard error.
It keeps in its memo git's verdict of every merge those records and files hold, so only the merges git failed to give are made again, and writes the blocks it kept at their own place in the file.
A head or a base commit the clone did not hold is a fact of that clone, and the fix for it is the fetch of the git step above: an operator fetches those commits by their shas and resumes.
So a resume asks the clone of each repository, in one batch for the repository, which of the commits its blocks name as ones no clone held it holds now.
It reads again every block of `collect-git/` naming one of those, and reads a whole `git/<owner>__<repo>.jsonl` naming one again whole, with the pair verdicts that rest on it, saying on its standard error which repository and why; git's verdict of every merge those blocks hold stands in its memo, so the reading again makes none of them.
A commit the clone still lacks keeps its block as it stands, and so do the memory cap, the time limit and the bound of twenty thousand pairs, which are bounds the collection states.
A merge that fails for the same reason each time — a blobless clone that lacks a blob among them — is read again by each resume and recorded as `git-error` again.

A collection run with `--merges none` makes no merge of its git phase.
Each head a run reads the merge state at is read as it is under `--merges all` — the paths it changes, its merge base and the tip its verdicts run to, which the pair verdicts and the model's features are chosen by — and holds the verdicts the records it takes already hold and no others.
Every merge it leaves is an input the window lacks of the reason `merge-deferred`: one for each commit of a head's chain that touches it and whose verdict no record holds, and one for each pair of pull requests whose stretches and paths meet.
A head no run reads the merge state at is written as it is under `--merges all`, with its paths and no verdict, and every other phase of the collection is unchanged.
So the window is built and run while those merges are made beside it: a run decides each read that wants one of them by the model, counts it under `the-model` and names it among the reads git could not answer, with that reason.
A `--resume` without the flag reads again every block of `collect-git/` and every pair of `collect-git-pairs/` holding that reason, and a whole `git/<owner>__<repo>.jsonl` or `git-pairs/<owner>__<repo>.jsonl` holding one, as it does one of `git-error`.
It keeps in its memo the verdicts those records hold, so it makes the merges that collection left and no others, and the directory it leaves is the one an uninterrupted collection leaves.

A collection run with `--merges <N>` makes at most N merges of each head a run reads the merge state at, with the commits of its chain that touch it.
A run that moves no read asks git for one verdict of each read: the one at the last commit of the chain that touches the head at or before the commit the branch stood at when the read was made, which is git's merge of the head with the branch as it stood.
So the cap gives every read of a head that verdict first, the earliest read first, which is the read a cap of 1 keeps; then each read in turn, the earliest first, gets the nearest commit it has not got, until N merges are chosen.
A commit is nearer a read the fewer commits of the chain the read's branch must move for that commit's verdict to answer it, and on a tie the later commit comes first, since a rule that holds the read's work back reads it at a later commit.
The merges of a pair of pull requests take no cap: the bound of twenty thousand pairs alone bounds them.
Every merge past the cap is an input the window lacks of the reason `merge-capped`, whose detail names N; a verdict the records the collection takes already hold is no merge to make, and the head keeps it, past the cap or not.
A run decides a read whose verdict the cap left by the model, counts it under `the-model` and names it among the reads git could not answer, with that reason: git's verdict at an earlier commit is its merge with a branch the read does not stand at, and no answer to that read.
Count a cap before you choose it: `collect git-wants --merges-left --merges <N> --raw <the raw directory>` names the merges a collection of that directory under that cap makes, and counts them by repository on standard error, as step 3 has it.
A `--resume` under a larger N, or with `--merges all`, reads again every block of `collect-git/` holding a merge past a smaller cap, and a whole `git/<owner>__<repo>.jsonl` holding one, and makes the merges its own cap adds and no others; a resume under the same N or a smaller one makes none of them.
So a window is collected under a cap, built and run, and its cap raised by resumes while those runs go on, and the resume with every merge on leaves the directory an uncapped collection leaves.

A file of a repository that a collector before this one left under a part name is taken the same way, up to the last `done` line that ends, and then removed: such a file was written through a buffer of a megabyte, so the stop cut it wherever that buffer stood.
A resume takes `collect-verdicts/<owner>__<repo>.jsonl`, the record the section after this one describes, in the same way: git's verdict of every merge the run that stopped made stands, the batches it had made past the last block it finished among them, and none of those merges is made again.

`collect.json`, which a collection writes at its start, holds the configuration it reads the window under and no token: the span, the reach and the run-out, the parts, the project, the collector's commit, the repositories skipped, the repositories a clone was given for, and the paths of the gathered lines.
A resume whose own configuration differs is refused, naming each field that differs, so a window is never collected half under one configuration and half under another.
The collector's commit is the one field a resume may differ in: a collection of several days outlives the collector that started it, and the fix that lets it carry on is a commit of the collector's own repository.
Such a resume says on its standard error which commits wrote the directory, and `collect.json` and `raw.json` name them all, in order, in `collectors`, which `build` carries into the window beside `collector`.
A resume adds its commit to `collectors` only where another commit wrote the directory last, so a second resume by the same commit adds nothing.
The list names only the commits that ran a collection of the directory, not the commits between them in the collector's history.
A resume may be given a clone the run before it was not, since the clones are the operator's to give and what was read with none is read again; one given no clone of a repository the directory was collected with is refused, because the readings that clone gave are ones it cannot make again.
A resume with `--refresh-logs` may be given other files of the gathered lines and other manifests of them, as "Add the pod lines the gathered lines lacked" below says.
A directory whose collection finished, which holds `raw.json`, is carried on as well: every file of it is whole, so the resume sends neither GitHub nor Dispatch a request for one of them, and it reads again what git failed to give, each repository a clone is given for now and each repository whose git file names a commit the clone holds now, writing `raw.json` again as it ends.
For Dispatch, a finished directory's `raw.json.Files` inventory proves the completed events-file set, which the resume reuses and verifies against its recorded digests.
With first-read metadata, a plain resume retries missing issues and issues with zero kept events.
It follows one hop of related links from those reads and walks parent chains from the saved discovery seeds, within the same 32-level bound.
An ancestor that now answers successfully is no longer listed as missing.
A refresh, or a finished legacy directory without first-read metadata, restores the recorded Dispatch set offline and preserves `missingAncestors`.
Older collectors did not record other missing issues or successful issues with zero kept events.
For those directories, standard output reports both the issue total and the missing-issue total as unavailable, with known missing ancestors labelled separately.
The collector does not invent historical counts or lost edges.
Such a resume carries the inputs that collection could not read into the manifest it writes, since the answers of its walk, which name some of them, went with the collection as it finished.
An input it reads again, as it reads the merge queue's settings each time, is listed as that read leaves it: no more where the read is answered, and with this read's own reason where it fails again.

`collect-walk.jsonl` holds what the walk read, in the fields the collection places a commit by rather than GitHub's answers themselves: the commits of each branch listed, the pull requests listed of each commit, and each pull request read whole for a commit.
It, the git record, the pairs record and the verdict record of the section that follows are no inputs of the window — `raw.json` names them nowhere and `build` does not read them — and the collection removes all four as it finishes.

#### Take the verdicts another collection merged

Windows that overlap share pull requests, and git's verdict of a pair of commits rests on those two commits alone: the verdict one collection merged is the verdict another would merge.
`--verdicts-from` names the raw directory of another collection whose verdicts this one takes in place of merging them again, and may be given more than once:

```sh
... --out raw/w2 --verdicts-from raw/w1 --verdicts-from raw/w3
```

Before each repository's git phase, and again before each batch of merges, the collection reads what those directories have gained since it last read them: `git/<owner>__<repo>.jsonl` and `git-pairs/<owner>__<repo>.jsonl`, which a collection that finished leaves, and `collect-git/`, `collect-git-pairs/` and `collect-verdicts/<owner>__<repo>.jsonl`, the records a collection still running writes as it goes.
So the collections of windows that reach over one another run beside each other, each taking the merges the others have already made, which is most of the hours a busy repository costs.
A line the other collection has not finished writing is left for the next read, and only a verdict git gave is taken: a refusal, a kill and a pair past the bound a collection merges are merged here.
A file shorter than what was read of it, as a resume cuts a record back, or written anew under its own name, is read from its start again.

The directories named are read and never written: the collection writes its own `--out` alone, and the files it writes there, `raw.json` and its digests included, are the files it writes with no such directory given, byte for byte.
It prints the same heads, verdicts, conflicts and pairs as well: a verdict taken stands for the merge it leaves out.
`collect-verdicts/<owner>__<repo>.jsonl` is the collection's own record of every verdict it merged, appended one batch of merges at a time so that a collection beside it reads a batch whole while this one still runs.
`--verdicts-from` is no field of `collect.json`, so a resume may name directories the run that stopped did not: what it names changes no file the collection writes.

#### Add the pod lines the gathered lines lacked

A pod's lifetime ends at its teardown, at UID-specific proof that it is absent or replaced, or at the issue's leave.
A launch in another pod also ends the old lifetime.
Without those lines, the reader can charge a dead pod until a later launch or the window's end.
Gather the missing pod lines, earlier gate history and earlier slot grants and releases, then resume with `--refresh-logs` beside `--resume`:

```sh
sh scripts/tokens-outer.sh "$TMPDIR/legion-sim" 'add the pod lines of a recorded window' collect \
  --resume --refresh-logs --out raw/w1 \
  --log logs --log pods --log-manifest logs/manifest-2026-11-21.sha256 --log-manifest pods/manifest.sha256 \
  ... every other flag of the run, unchanged ...
```

It reads the gathered daemon and launcher files again and checks them against the manifests given now.
Within the reach, it adds and corrects pod starts, outbox teardowns, runtime replacements and UID-specific observations that a pod is gone.
A runtime replacement names its issue through its claim, or as `issue` where no claim recorded a process in the pod it replaced.
For a round-ending observation, the ended UID comes from `round: "pod:<UID>"`, not from a `pod` field that can name its replacement.
An observation about an older UID never closes a newer pod.
The pod lines `log.jsonl` lacks join it at their moments, after its lines of the same moment; those no file given holds leave it; and every other line of it stays where it stands, byte for byte.
A copy of a line, in another file or with its members in another order, is that one line.
Every other line of the files must be a line of `log.jsonl`, and every other line of `log.jsonl` that the reader reads must be a line of the files, `supervise: launched` among them: its incarnation places the pod, and the work with it.
The pod lines may name no issue that no other line names, and may leave unnamed no issue that `log.jsonl` names, since the collection read Dispatch for each issue its lines name and a refresh reads no issue again.
A refresh that breaks one of these rules is refused, naming the lines or the issues, and leaves `log.jsonl` and `collect.json` as they were: the window of those files is a new collection's, and `--verdicts-from` naming this directory spares that collection the merges this one made.
The refresh writes `carried/gates.jsonl` again from the gate facts it holds and those the files given hold, under the generation rule of step 1.
A line it holds that the rule keeps stays as its bytes stand, and a registration that the rule of an earlier collector left out comes back where a file given holds it.
It recomputes `carried/slots.jsonl` from the supplied gathered files under the slot rule of step 1; a later pre-reach release cancels an older grant even when its file is read first.
Each retained payload keeps its exact bytes and the digest of the complete source file.
An existing carried file remains owned and manifested even if recomputation leaves it empty.
Those facts change no git want, so cached git verdicts remain valid.
The reader uses them only to seed gates and slot holdings, without changing caps, parts, boots, down spans, last-line observations or kept-message types.


The launcher's lines are written again from the files given.
The provider's record, every answer of Dispatch and GitHub and every verdict of git stay as the directory holds them: the refresh sends no request for an answer the directory holds and makes no merge whose verdict it holds, and its `--provider`, its window and every other flag must be the run's own.
No pod line moves the end of a stretch of an issue's recorded work, so a window whose log holds no read of a merge state keeps the reads the reader builds at those ends, and the heads its git phase merged.
A refresh needs the directory's `collect.json`, a whole `log.jsonl`, and a completed Dispatch input set, recorded either in `raw.json` or in the completion record of `collect-issues.jsonl` if the collection stopped later in GitHub or git.
Every recorded Dispatch input must still be whole: a refresh sends no issue, listing or event request, even for an issue whose first read was missing or kept no events.
It writes `collect.json` with the paths given now only once the files given hold, so a resume after it names those paths.

### 7. Build the window file

```sh
"$TMPDIR/legion-sim" build --raw raw/w1 --out w1.json.gz --removal-reasons reasons.json
```

`build` checks every file of the raw directory against its manifest, rebuilds the recorded timeline, the resolved priorities, the merge queue stays and the git verdicts, and writes one gzip-compressed window file.
It prints that file's sha256 and its size.
The reader reconstructs admitted parents' children waits from their live tree, gate and open-child state.
A notice proves a wait but is not required to begin one, and a renewed notice is no phase move.
A notice proves the tree's gate open at its moment, and each later line that closes or opens that gate closes or opens it again.
The tree named by a children-wait or person-wait notice also moves the entry's ownership from that moment, without rewriting its earlier tree or letting an old-generation children notice rename a later generation.
An earlier daemon leave proves a child's record even where its admission entry is outside the reach: a parked backlog or triage child holds nothing, but a Dispatch-only child at those statuses still holds its parent.
An open visit alone does not keep a tree live after its root's authoritative exit.
Daemon leaves, moves to `done` and lingers supply that exit within each generation; only where none exists does an unreversed Dispatch out-of-workflow status supply it.
Returning to active work within the same generation cancels a Dispatch-only exit; returning to `todo` alone waits for readmission.
A root that enters the workflow again ends its tree's linger there, since the recorded releases clear a linger at such a readmission and write no line of it.
Link waits start with the issue's first work segment, including an architect at work without a slot.
Where a tree predates the reach and the supplied history holds no registration, the window lists its gate history as unread.
An approval alone never becomes a registration.
A built merge-state read describes the move that ends its stretch.
Some `checks_red` moves have the cause `red_checks_or_conflict`.
For such a move, runs and fits read git's verdict of the built read's original head against its recorded branch and base.
If that verdict is clean, the move keeps its ordinary rework and its reporting cause.
This also applies when a changed base merges clean.
The synthesized read is not an observed conflict.
If git cannot answer the original question, the move keeps the existing unresolved-conflict fallback.
That fallback is not a claim that git proved a conflict.
A merge-state read logged by the daemon keeps its observed answer at an unchanged base.
An earlier merge-forward conflict remains fitting evidence, but a successful merge endpoint is not a new conflict.

The file holds each repository file path of the window once and each set of those paths as differences between neighbouring paths of that list, which is what keeps the window of a long busy record inside the size a file store takes.
It names the format it was written in, and every command that reads a window refuses a file of an earlier format, naming it and saying to build the window again.
`run`, `score` and `forecast` take `--sha256`, which refuses a file that is not the one you mean.

### 8. Write the capacity input

`capacity inputs` writes the capacity facts of a raw directory into one strict, versioned gzip JSON file, bound to the window that step 7 built from that directory:

```sh
"$TMPDIR/legion-sim" capacity inputs --raw raw/w1 --window w1.json.gz \
  --git-dir '<owner>/<repo>=git/<owner>__<repo>.git' --out w1.capacity.json.gz
```

It sends no request, and it reads the clones with no transport, as the collection does.
It prints the file's sha256, its size and the count of the gaps it lists.

It refuses a window that was not built from that raw directory.
The window must name every file that `raw.json` names, each with the same digest, and no other file of a raw directory.
The one input the window may name beside them is the `--removal-reasons` file of step 5.

Give `--git-dir` for each repository the collection read for pull requests; a lone clone path with no `<owner>/<repo>=` is the clone of the one such repository.
The command reads from that clone each workflow and `CODEOWNERS` file that the raw directory lacks.
Where the collection recorded no candidate revision, the clone's `HEAD` is the candidate.
For each run a trace manifest named (`--trace-manifest`), it reads what each job of the run reads, at the run's head commit and at the candidate revision: the run's workflow and each local workflow a job calls, each file of each `./` local action a step uses (a composite action's own steps' scripts and local actions among them), and each repository script a `run:` step invokes.
What one of the two revisions names is read at both, and a file a revision does not hold is recorded as absent; a candidate trace's binding compares these blobs.

The file names each fact it lacks in `missing`, with its repository, subject and reason, and puts no empty value in its place:

- an input that `raw.json` lists as unread, such as a file of an owner the collection held no token of;

- a repository whose capacity reads did not finish, a run whose jobs were not read, and a pull request of the reach whose detail, timeline or commits were not read, or whose head's check runs were not read with `filter=all`; each repository of a window collected without `--census-repository` is one whose capacity reads did not finish, since that collection made none;

- a repository with no candidate revision;

- a workflow or `CODEOWNERS` file that neither git nor GitHub gave: `http-404` where GitHub answered that the path is absent at that revision, and the local git reason where no clone holds the file;

- the log of an actor job that ran, or the annotations of a cancelled run's job, that the collection did not read (`not collected`), that GitHub no longer has (`http-404`, `http-410`), or of a job that links no check run (`no-check-run-url`), and a cancelled run none of whose jobs ran and was cancelled, whose annotations were not read for that; none of these says the run was not cancelled, or by no act, and a raw directory collected before these reads names each such log and run so;

- an occupancy repository that the collection did not read.

A refusal for now, a spent rate limit and a refused credential are no answer about a file.
The collection stops with that error and writes no file of that read, so `--resume` reads it again.

The file copies `census_repository` from `raw.json`, and `pull_request_discovery` says whether the list of that one repository's pull requests is whole:

- `complete`: the census repository's inventory reached its last page, every page is held, and each page is the one that the Link of the page before it named.
  GitHub's Link can name a later page under `/repositories/<id>/pulls`, by the repository's numeric id.
  Such a page continues the chain when its query is the inventory's and every such page names the same id.

- `incomplete`: a reason names each gap, such as a missing inventory or page, a page out of the chain, a chain whose repository id changed (`inventory_repository_changed`), or a discovery record of another repository.
  Another repository is never a reason, whether the collection skipped it, could not read it, or read it.

- `not_collected`: `raw.json` names no census repository (`census_repository_not_collected`), as a collection run without `--census-repository` names none.
  A raw directory of that kind still builds its window, but it holds no population of pull requests, however many repositories it read.

Its `candidates` are every pull request of the census repository that the listings, the window's issues and its runs found open at some moment of the reach.
A pull request of another repository is never one, whatever its number and whatever Dispatch project its issue is in.
An `incomplete` discovery keeps every candidate it found, and its reasons say why the list can be short.

## Draw an arrival manifest

An arrival manifest says which copies of each pull request that was ready in a recorded cohort arrive, and at which second, so that the cohort carries the load its run's purpose expects: for a capacity run, 9,440 ready pull requests for a recorded week.
`capacity manifest` draws it from a census reading, a JSON file that says which pull requests of the census repository were ready in the cohort, and when:

```sh
"$TMPDIR/legion-sim" capacity manifest --census w1.census.json --seed 7 --target 9440 --out w1.manifest.json
```

It sends no request.
It prints the run purpose, the census reading's sha256, N, the copies each source has, how many sources the remainder drew and the copies in all, and the manifest's sha256 and size.
The same census reading, purpose, seed and target give the same file, byte for byte.
`--seed` is required: a seed is a decimal from 0 to 18446744073709551615, and 0 is a seed like any other.

`--purpose` names the run purpose the manifest is for, and is `capacity` where it is not given:

- `capacity`: `--target` is required, and must be 9440.

- `heldout_validation` and `settings_reading`, the performance purposes: each `ready` row of the census reading's own repository and cohort arrives once, at its ready second, N copies in all, and nothing is drawn, though the manifest names its seed.
  `--target` is refused.
  Such a manifest is a document of its own, uploaded under a name of its own, never as a version of the capacity manifest.

The manifest names no purpose, and its members are the same for each.
The run that reads it declares its purpose and its repository, and its cohort where it has one, and the simulator holds the manifest to that population (`capacity.Manifest.ValidatePopulation`): 9,440 copies for a capacity run and one copy of each source for a performance run, all of that repository and cohort.
So no manifest stands in for a run of another purpose, repository or cohort.

### The census reading

No command of this build writes a census reading from a window and its capacity input.
The readings under `packages/daemon/internal/sim/capacity/testdata/census` are written by hand.

A census reading is one JSON object in canonical key order, and its digest is the sha256 of its bytes:

- `schema_version`: 1.

- `window_digest` and `capacity_input_digest`: the sha256 of the window and of the capacity input it was read from.

- `census_repository`: the one repository whose pull requests it holds, as the capacity input names it.
  A reading with none is refused, and so is a row or a discovery reason of any other repository.

- `cohort_from` and `cohort_end`: the cohort, `[cohort_from, cohort_end)`, in UTC.

- `required_check_course`: the required-check course the gates read, with its `source` and `digest`, or `status` `not_collected` with both null, which is no known empty set.

- `discovery_status` and `discovery_reasons`: whether the census repository's inventory of pull requests is whole, each reason with its `code`, `repository` and `source`.
  `complete` has no reason, a complete empty inventory included.
  `not_collected` names `pull_request_discovery_not_collected`.
  `incomplete` names `pull_request_discovery_incomplete` beside the reason of each gap, such as the page an unfinished chain lacks.

- `producer_revision`: the commit of what wrote it.

- `rows`: one for each discovered candidate whose life meets the cohort, in pull request order, whether its membership is known or not.

A row has its `repository` and `number`, its final `head` (the last head pushed at or before `cohort_end`), its `base_at_readiness`, its `status`, its `ready_at`, its `reason`, and the `evidence` of each entry gate on its head.
A value no record holds is null, never a value made up for it.

- `ready`: the head met every gate at `ready_at`, a whole second of the cohort, and is an arrival.

- `carry_in`: the head was ready before `cohort_from`. It is initial state, not an arrival.

- `never_ready`: the head met no full set of gates in the cohort, or it is into another base (`not_target_base`, naming that base). It is no arrival.

- `incomplete`: evidence the decision needs is missing, such as the base at the ready second, which no record proves (`unknown_base_at_readiness`, with `base_at_readiness` null), or a merge queue entry before the gates held (`queue_entry_before_ready`).

The evidence holds each approval that counted with the rule that made it count, `required_approvals`, each code owner the head's paths required with the review that met it, each required check's `context` and App with its run, conclusion and completion, the `CodeQL` run of the code-scanning rule, and each merge queue entry of the head.
An approval counts by `write_permission`, a `User`'s admin, maintain or write permission as the collection read it in the present (`current_only`), or by `queue_admission`, a `Bot` approval that the merge queue entry it alone admitted proves.
A required check's `app_id` is null where no rule in force binds its context to an App and no run reported it.
Such a check has no run, conclusion or completion, because a run names its App.
No `ready` or `carry_in` row holds one.
The `CodeQL` run always names its App.
Every known id is a decimal string.
An unknown App is null, never `0`, an empty string or another App's id.
The `app_id` member is never left out.

`capacity manifest` refuses a reading with an unknown or a missing member, a null where a value is due, another `schema_version`, a `ready` row with no `ready_at`, a `ready` row with a merge queue entry before its `ready_at`, or a discovery header its reasons do not support.

### What it refuses

It counts N, the `ready` rows, only once the reading can decide it, and it writes no manifest where it refuses:

- discovery that is not `complete` is refused with its reasons, though the reading holds no row;

- a reading with an `incomplete` row is refused, naming each such row and its reason, since a manifest without it would understate N's arrivals;

- a reading with no `ready` row is refused: an empty cohort has no arrival to copy;

- a target below N is refused.

`carry_in` and `never_ready` rows count for nothing in N.

### The manifest

The manifest is one JSON object in canonical key order, and its digest is the sha256 of its bytes:

- `schema_version` 1, `producer_revision`, the commit of the build that wrote it, and `source_digest`, the census reading's own sha256;

- `window_digest`, `cohort_from` and `cohort_end`, as the census reading names them;

- `n`, `seed`, a decimal string, and `target`;

- `sources`: each `ready` row, in the order of its ready second, repository and number, with its `repository`, `number`, final `head`, `ready_at` and `copies`;

- `remainder`: the sources drawn for one more copy, each as `<repository>#<number>`, in the order drawn.

Each source has ⌊target/N⌋ copies, and each of the target − N·⌊target/N⌋ sources of the remainder has one more.
The remainder is drawn without replacement from the sources in their order, by a partial Fisher–Yates shuffle whose swap i exchanges index i with index i plus a draw below N − i from `math/rand/v2`'s PCG seeded `(seed, 0)`.
Each draw reduces the PCG's output as `Rand.IntN` does today, in code of the simulator's own, so a later Go release does not change the draw.
Copy k of a source, k from 1, is `<repository>#<number>/<k>`, and the copies of one second come in the order of repository, number and k.

The manifest names no census repository: the census reading it names by digest binds it, and every source is of the one repository that reading holds.
Its reader refuses an unknown or a missing member, sources of two repositories or out of their order, a copy count the target and N do not give, and a remainder that is not the seed's draw.

The tool reaches no network, so the person or role that runs it uploads the manifest as a Dispatch document: `dispatch artifact --issue <KEY> --name capacity-arrival-manifest.json --path w1.manifest.json`, and for a later version the same command with `--force --precondition-json '{"document":"<token>"}'`, the token of the version it replaces.

## Run a merge queue of arrival copies

A capacity run plays the merge queue again with the copies an arrival manifest draws, under GitHub's merge queue (`github-queue`).
`capacity run` runs one in memory for each seed and scenario ([Run the capacity replay](#run-the-capacity-replay)); the simulator's Go API takes it as the capacity field of a run's options, and refuses options that carry it beside a forecast's lengths.
A run given none runs no copy, and every other run keeps its behaviour.

The capacity input names a mode, the copies, the scenario of a conflict between two copies of one source, and the models the run draws from:

- `recorded_schedule` plays each copy's source's recorded stays and groups at the moments the record gives them, and reads jumps from the recorded exit order; its job model is the playback of the record's own runs and jobs ([Recorded-schedule mode](#recorded-schedule-mode));

- `simulated_historical` and `candidate` run the simulated queue, whose groups end only when the job model resolves them, and read no jump;

- the scenario is `fitted`, `all_conflict` or `no_conflict`;

- the models are each repository's original re-entry waits, the copy conflict model, and the job model; a simulated mode is refused without the last two.

### What a copy is

Each copy is a queue entry of its own, under a handle no pull request's number reaches, so two copies of one source at one second keep their own stays and groups.
A copy has no Dispatch issue: its entry and its removal touch no issue's queue count, flight or slot, and it takes no wait of the queue signal that admission reads.
It is never another project's entry, whatever its source; its source class, `this_project` or `rest`, comes from its source's `OtherProject` flag and keys its re-entry fit.
It drops its source issue's explicit merge order, and the run counts each link dropped.

The run reads no recorded stay of a pull request its copies are of, and plays every other recorded stay as the record shows it; the report lists each such stay it keeps.

### Conflicts

The rule asks whether a copy conflicts as it builds the copy's group: against the base in force at the copy's arrival, against each entry merged since that arrival, and against each entry ahead.
It asks again when the run's own merge moves the base under a group still building.
A conflict removes the copy whose group is being built or rechecked, with the cause `conflict`, and the groups behind it are built again; the entry ahead and the entry merged stay.

Git's verdicts answer first: the source head's verdict against the base at the copy's arrival, then the two source heads' verdict, where a pair whose paths git read and share none is clean.
Else the copy conflict model answers, under the reason `missing_base_verdict` or `missing_pair_verdict`.
Two copies of one source take `same_source_copy_model` under the scenario: a conflict every time, none, or the model's draw.
Each question is decided once a run, by the copies' own simulated heads, and later questions of it reuse the answer.

### Removals and re-entry

Each removal keeps the cause its transition gives: `failed-checks` from the jobs or the checks' deadline, `conflict` from a conflict, `head-pushed` from a push the record shows after the source's ready second, at the same offset from the copy's arrival, and `dequeued` only where the source's removal of the same ordinal was a dequeue, at the same offset into the stay.

A copy's n-th removal matches its source's n-th recorded removal only where both have one class, and `unknown` matches nothing.
A match comes back after the source's recorded gap to its next entry.
A match with no later entry abandons the copy for good where the source closed, or merged, before the window's end; where it stood open there, the copy draws a wait, counted as censored; where the record holds neither, the re-entry is incomplete and the report names it.
A removal that matches nothing draws a wait from its source class's waits of the run's removal class where they number 30 or more, else from its source class's pool of every class, counted as a fallback.
No wait is invented where neither holds one: the re-entry is incomplete.

A draw is keyed by what it decides, not by a shared sequence: a job outcome by its copy, group, workflow, job and attempt, a job's template by the same identity on a stream of its own, a re-entry wait by the copy and the removal's ordinal, and a conflict by the pair of heads.
So the three scenarios and the two loads of one seed draw the same value for every question they share.

### Jobs, runners and required checks

The job model of the simulated modes (`packages/daemon/internal/sim/capacity/jobs`) runs each group's jobs on the run's own clock.
A group's `merge_group` event starts the runs its selection gives, and a copy's own event can start runs of its own, apart from every group.
A job is ready when its run starts and every job it needs has ended; a job its selection skipped ends there, with no runner.

- A job runs only in the one declared pool that runs its repository's jobs of its runner label, never in a pool by its label alone.
  A pool's ready jobs take its free slots by the moment each became ready, then by identity, beside the competing repositories' recorded jobs, each of which asks for its slot at its recorded start and holds it to its recorded end.
  No pool runs more jobs than it has slots, and a job holds its slot to its effective end.

- A job takes its intrinsic duration from one recorded source job of its workflow, event, job, matrix leg and workload revision, of any attempt, that took a runner and concluded success or failure, drawn by the job's identity and never averaged: that job's recorded time less the recorded span of each wait step that ran.
  Its record names that source's run, attempt and job.
  Its own outcome is drawn at the rates the recorded merge-group jobs of its name give, a cancel the run makes again by its own transitions left out.
  A job with no template, no outcome fit or no pool has no attempt, the jobs that need it never start, and the run names it incomplete.

- A state-dependent wait is a run of events, not a duration: a job runs its intrinsic time plus the waits the simulated state gives it.
  ci.yaml's ci-ok concludes its needs' verdict, failing where a selected one failed or was cancelled, and on a merge group's first attempt a failing verdict holds until the group is the front of its queue, leaves it, or is 170 minutes old.
  The large pull request's hold reads the approval-time run's jobs every 60 s from its step's start and ends at the first read after `approval / ci-ok` completes, concluding as it did.
  Where that verdict never completes, the job's own `timeout-minutes` cuts it off 180 minutes after its start, and it concludes `cancelled`, the conclusion GitHub gives a job its own timeout cuts off, which fails a required check as a failure does.
  A job whose last step is the `ci-ok-report` action posts a failing ci-ok when its own result fails while its group is the front; the post is a check report of its own, before the job's end, and the job holds its slot to that end.

- A group maps the required-check course version in force at its creation to its jobs: each context to the one job whose rendered check name it is exactly, matrix values and reusable-workflow prefixes included, of the context's App.
  A context no job matches, or whose match has no attempt, is missing; one that two jobs match is ambiguous, chooses neither, and makes the run incomplete.
  The group fails at the first required check that concludes failed or cancelled, and passes once every one has concluded passing, a skipped one counting as a pass.
  It fails at its check deadline, its creation plus the check response timeout in force then, where a check has no conclusion, counted as a timeout; a conclusion at the deadline's instant is read first, and the deadline of a group the queue replaced or removed does nothing.
  A course that was not collected resolves no group and makes the run incomplete with `required_checks_not_collected`; a course read as an empty set completes each group's checks at its creation.

### Cancellation and concurrency

A group the queue replaces or removes has its unfinished runs cancelled by the cancellation policy of the workload revision each run stands at.
The model takes the acts in one order: Dispatch's webhook canceller where the revision holds it, then the started act of a replacement or the dequeued act of a removal, then the removal act on the deletion of the group's branch; the removal and dequeued acts cancel the group's `ci.yaml` run alone.
The first act the revision holds with `measured` timing stops the run: `run_cancel_requested` at the queue's change, with its reason (`group_replaced` or `group_removed`), the group and the act, and `job_cancel_requested` for each running job.
A running job ends cancelled at the request plus one of the act's measured request-to-stop delays, drawn by the job's identity on a stream of its own, where its own end does not come first, and it holds its slot until then.
An act the revision holds with `unknown` timing gives way to the next measured act, at that act's longest delay, the later stop; where none follows, the run runs on to its own end and the run names it incomplete, never stopping it at the request.
A job ready for a slot is cancelled while queued and takes none, and no job of a cancelled run becomes ready after the request.
`job_ended` names the class of each cancel: `independent`, `group_replacement`, `entry_removal` or `concurrency`.

GitHub's concurrency rule runs on each run's evaluated `concurrency:` group.
A new run in a group that holds a run in progress waits pending until that run ends, and starts its attempt then; it cancels a run pending in the group at its creation, which completes cancelled having started nothing, and, where its group cancels in progress, it cancels the run in progress too, by GitHub's concurrency act's measured delays.

### The event sources

The event-source manifest's sources play on the run's clock as their rules say:

- each pull-request event of a copy's source stands at its recorded offset from the copy's arrival, as a `pr_event` with the activity type the record gives it, and starts the event's runs;

- a schedule plays its recorded runs at their recorded moments in `simulated_historical` mode, and in `candidate` mode fires at each calendar moment in the span of the crons the final head holds for it, whatever the arrivals;

- an independent push plays its recorded runs at their recorded moments, and a class whose dependence on the arrivals is not known its recorded runs, or, at the manifest's multiplicity, as many times each as its explicit bound counts, each at its recorded moment;

- a run carried in from before the span holds its pool's slots as its jobs' recorded occupancy;

- a `workflow_run` chain starts once, at its parent run's replayed completion, and a merge's push to the base starts the runs of its push.

In `simulated_historical` mode each queue-made event takes the recorded runs of its source's counterpart: a copy's n-th group its source's n-th recorded group, a merge its source's merge commit's push runs, a run's completion the `workflow_run` runs the record shows its parent making, each checked against its own proven workflow revision; a group with no counterpart starts no run and is named.
In `candidate` mode each event takes the final head's selection of the same delivery.

### Settings changes

Each version of a queue's settings that the window's history brings into force inside the span is a wake of its own at that moment: `settings_changed` records the settings in force before it and after it, whole, the new ones null where the version clears them, with its timing quality and source, and the queue's next decision follows at once under the new settings.
A change at the instant of a queue step is recorded first, and the step reads the settings in force after it; a cleared version leaves the queue GitHub's defaults, as a forecast's run reads a version with no parameters.
A group keeps the settings version of its creation, its identity `<repository>:<branch>@<moment>`, and the check deadline that version gives.

### Boundaries and coverage

An arrival at the span's start enters there; one at its last nanosecond enters; one at its end is outside the span, has no record and no outcome, and the report names it.
At the end the run records a `boundary_snapshot`: each copy with no terminal outcome and the stay it stands in, each group still standing, each workflow attempt not completed and each job not ended, with its slot, the moment the run's clock has it end at and the bound of the runner time it still takes.
A job running there has no `job_ended`, and a re-entry that falls at the end leaves its copy `open_at_boundary`.
Each competitor whose record must cover the whole span, oh-my-pi's occupancy as the runner policy covers it, a schedule and a background caller among them, is held to it, its run-out included: an interval its record leaves uncovered is its contribution there, `bounded` where its source supplies an explicit conservative bound, and else `unknown`, which makes the result incomplete and names the interval, a complete cohort or not.

### Recorded-schedule mode

`recorded_schedule` is accounting reconstruction: it plays the observed runs, attempts and jobs of every repository of the capacity input, each at its recorded creation, start and end with its observed conclusion, with no queue decision, no slot wait and no draw.
Each run of a project repository is first checked against the workflow at its proven revision, as the historical selection document holds that check: a run that workflow would not start fails the mode, naming each such run, and a run whose revision is not proven is played and makes the mode incomplete.
A jump the rule reads from the record's exit order stands at its application time, after the recorded stay events of its instant, and changes nothing.

### What the run answers

The run keeps a record of each transition in memory, in the order it made them: each ready arrival, queue entry and stay's end with its causes and re-entry, each group created, replaced, removed, merged and resolved, each conflict question, each jump, each settings change, and each copy's one terminal outcome.
The job model's records join them: each pull-request event, each workflow run and attempt, each cancel request of a run and of a job, each job's readiness, start and end with its pool and slot, each change of a hold, and each check report, and the boundary snapshot closes them.
Its report also says whether it read jumps and why not, and counts the predecessor links dropped, the conflict questions by reason and source, the re-entries, the timeouts, the stale resolutions and the inputs it lacked, and names each copy outside the span.

## Select each event's runs and jobs

A capacity replay asks, for each event, which workflow runs, jobs, matrix legs and concurrency groups a workload starts.
The selection reads the workflows, each run's provenance and the generator's filters as data: it runs no workflow code, no filter generator and no program, and git's answers come from the collector over the clone, with no transport.

### Prove each run's workflow revision

`capacity inputs` proves each recorded run's revisions with the clone and writes them into the capacity input's `selection`, beside each run's changed paths, the simulated workloads, and the listing of `.github/workflows/` at each exact workflow revision and at the candidate (`workflow_listings`: each file's path and blob, as `git ls-tree` lists them, or why the clone could not), under `workflow_input_digest`.
An input written before the listings were read still reads, and has none.
A run has up to four revisions, kept apart: the workflow revision GitHub ran (the run context's `workflow_sha`), the execution tree its `github.sha` names, the pull request head (the REST run's `head_sha`) and the event base; each names the captured source it came from and its evidence:

- a `push`, `merge_group`, `workflow_dispatch`, `schedule`, `workflow_run` or `delete` run ran its `head_sha`, which the clone holds and which, for the last three, is on the default branch's first-parent history; a merge group's queue branch names its parent commit, which is no filter base;

- a `pull_request`, `pull_request_review` or `pull_request_target` run's revision comes, in order, from its referenced-workflows entry of the event's ref, from the checkout lines kept of one of its jobs, or from a sibling run of the same event (same name, head and second), and the merge commit's second parent must be the run's head (`second_parent_mismatch` otherwise);

- where none names a commit, the selection is proven instead across every base GitHub could have merged the head onto: the base tips from the one in force at the head push (or, for `pull_request_target`, at the event, on the default branch) through the run's creation second, each from an activity entry that moves the branch's tip, whatever its type.
  One input set across the bound is `content_proven`; two or more that all select the same jobs are `selection_determined`; different selections are `workflow_revision_ambiguous`.
  Neither proof names a commit.

A run no source proves is `incomplete` with its reason (`workflow_revision_unrecoverable`, `workflow_revision_ambiguous`, `base_branch_unknown`, `sources_disagree`, `workflow_file_unreadable`, `second_parent_mismatch`, `not_on_default_branch`, `target_event_time_unknown`), never a trigger fault, and no workflow of the head or of today is read for it.
`--selection-input <file>` gives the generator captures a source-(4) candidate whose workflow reads the generator needs; without it, such a candidate is incomplete.

### The selection input

`ci.yaml`'s `changes` job computes its filters when it runs, so the filters are an input.
`capacity selection-input` writes the generator runs under a directory, one directory with a `run.json` apiece, as one strict JSON file, each run kept whole and keyed by the need it answers:

```sh
"$TMPDIR/legion-sim" capacity selection-input --filters-dir filters --out w1.selection.json
```

It prints the file's sha256, the `selection_input_digest`.
It refuses a `self` run whose two commits differ, an `event` run whose base is its head, a run with no precision label or one its `<out>`'s first line does not state, and two runs of one need.
A `fail_open` run is kept but never replayed, and a `committed` file (a revision before the generator) answers its recorded run alone.

### Write each event's selection

```sh
"$TMPDIR/legion-sim" capacity select --capacity-input w1.capacity.json.gz --selection-input w1.selection.json \
  --workload historical --out w1.historical.json
"$TMPDIR/legion-sim" capacity select --capacity-input w1.capacity.json.gz --selection-input w1.selection.json \
  --workload <final head> --out w1.candidate.json
```

Each recorded event (the runs GitHub made of one delivery) is listed with its runs, their provenance and each incomplete selection with its reason; the command prints how many events run, are incomplete, or hold a fault.
With `historical`, each recorded run keeps the jobs GitHub recorded and is checked against the workflow at its proven revision: a run that file would not start is a `fault` that names it.
Each run also keeps three things apart: the jobs GitHub materialized (`recorded_jobs`), whether the run ended `cancelled`, and, for a run whose revision is exact, the jobs its workflow logic selects (`selection`) with its recorded jobs' conclusions as its needs' results.
Status functions retain established failure and cancellation ancestry through skipped jobs.
The direct `needs.<job>.result` remains `skipped`, so `success()` stays false for that need and `always()` stays true.
A run's final cancelled state does not establish when a job evaluated its condition.
A cancelled job conclusion alone is not evidence of workflow cancellation before a descendant's condition.
A condition that differs before and after cancellation stays `incomplete` with `cancelled_job_condition_unknown`, even when GitHub materialized the job.
Recorded outcomes still establish direct needs results, but never choose an ambiguous condition's answer.
`reproduced` is `exact` only where that selection is complete and selects exactly the materialized jobs, `differs` where it selects others, and `incomplete` otherwise.
In a run that ended cancelled, a selected job GitHub did not materialize had not started by the cancel, and the record holds neither the cancel's time against the job's needs nor its actor or API request, so that job is `incomplete` with `cancelled_job_materialization_unknown`: never counted as a match, and never read as a kind of cancel.
With a commit, each event is evaluated over that commit's own workflows: their triggers, activity types and `branches`, `paths`, `tags` and `workflows` filters, then each job's condition, name, matrix legs, reusable calls (`<caller> / <job>`) and concurrency group with its `cancel-in-progress`.
The `changes` job is modeled step by step: its scope rule, its generator step's base and run, and the paths filter over the event's changed paths; its label is named (`precise`, `forced`, `fail_open` or `committed`).
A value the record does not hold for an event, a path set git did not read, a dynamic matrix whose generating step no recorded run of that revision expanded, and a merge group built from several entries (`aggregate_group_capture_unresolved`) make that job's selection `incomplete`, named, and never true or false.

## Write the runner and cancellation policies

A capacity replay runs each job in a runner pool and stops each cancelled run as the act that cancels it did.
`capacity policies` writes both rules from a capacity input, for one workload, as two strict JSON files:

```sh
"$TMPDIR/legion-sim" capacity policies --capacity-input w1.capacity.json.gz --workload historical \
  --runner-out w1.runner-policy.json --cancellation-out w1.cancellation-policy.json
```

It sends no request.
`--workload` is `historical` or the candidate's final head commit; `--background <file>` names API-contract v18's background manifest, read strictly, whose digest each policy then names; `--canceller-caller <caller_id>` names the background manifest's caller whose per-call records give the webhook canceller's request times, and an id the manifest does not hold is refused; `--traces <file> --trace-bindings <file>` give the started act's request the force-cancel call's own time from the `cancel-started` job's trace (below); `--commit <sha>` names the build's commit where the build does not record it.
It prints each file's sha256, `runner_policy_digest` and `cancellation_policy_digest`, then each policy's status and gaps and the span of the record it read.
It writes neither file where either policy cannot be written.

Each file is one JSON object in canonical key order, with its own `schema_version` 1, the `workload` and the `workload_revisions` it covers, `capacity_input_digest`, `background_digest` (null where none was read), `producer_revision`, `record_from` and `record_end`, and `status`, `complete` or `incomplete`, with each gap in `incomplete` naming its repository, subject and reason.
A historical workload covers the workflow revision of each recorded run: the exact revision the capacity input's `selection` proves, else the head commit of a `delete`, `merge_group`, `push`, `schedule`, `workflow_dispatch` or `workflow_run` run, which GitHub runs from that commit.
A run of another event with no exact proof is named as a gap where it matters to a cancel.
Each reader refuses an unknown or a missing member, a null where a value is due, a file with no workload revision, and parts that disagree with each other.

### The runner policy

`pools` lists each pool: its `pool_id`, `capacity`, the `repositories` whose jobs it runs, the runner `labels` it takes, the `decisions` (each repository and label of the recorded jobs it takes), the `evidence` it is declared from, its `competing_occupancy` and its `status`.
`cybermonklabs/legion` and `cybermonklabs/oh-my-pi` share `cybermonklabs-standard-hosted`, the 360 slots of GitHub's standard hosted runners, which takes the standard labels GitHub's hosted-runner reference lists; oh-my-pi's recorded jobs are its competing occupancy, `covered` over the span the capacity input read them for.
Every other repository's pool is the capacity input's own declaration (`pools`, an optional member: `pool_id`, `capacity`, `repositories`, `labels` and `evidence`), from that repository's evidence; an input with none declares none.
A job's label places it only with its repository: the same label of a repository no pool declares is no decision, never cybermonklabs/legion's pool and never a pool with no limit.
A label no pool takes, a project repository no pool runs, and a competitor whose occupancy the input does not hold (`not_collected`) each make the policy `incomplete`.
A pool's ready jobs take free slots by `assignment_order`, ready time then job identity, and a job holds its slot until its effective end (`release`, `effective_end`), a cancelled job's stop included.

### The cancellation policy

`acts` lists each act a workload revision holds or the record shows acting: the started act (`ci.yaml`'s `cancel-started`), the removal act (`merge-group-removed.yaml`'s `cancel-removed-group`, from #6266 on 2026-11-29), the dequeued act (`dequeued.yaml`'s `cancel-dequeued`, the scored week's removal act until #6266 deleted it), GitHub's concurrency cancel (`github_concurrency`) and, for a candidate workload, Dispatch's merge-group webhook canceller (`dispatch_webhook_canceller`).
Each has its `trigger`, `actor`, `request_time_source`, `effective_stop_source`, `release`, `api_calls` and its `observations`, with `timing` `measured` where it has one and `unknown` where it has none.
An observation is one target job that ran (a runner named, steps listed) and concluded `cancelled`, of a run the record's direct evidence joins to exactly one act: the started or dequeued act's decision naming the run, with no line refusing its call, in a step that succeeded; the removal act's `cancelled <id>` line; or a concurrency diagnostic naming the run's group, with a newer run of that group created before the stop.
A run is in a group where its own workflow's `concurrency:` group, evaluated at its exact proven workflow revision from the capacity input's `selection`, is the group the diagnostic names.
Of the runs of the group created after the target and before its first stop, the earliest made the request, since a new run in a group cancels the run in progress at its creation; two created in the same second, a run created no later than it whose group the record cannot evaluate, or a group that does not cancel a run in progress whose jobs ran, leave the target unjoined and named.
Its delay is the job's `completed_at` less the request: the start of the actor job's step that wrote the act's first line about the run, the earlier end of that step and so an upper bound on the delay, or the newer run's `created_at` for a concurrency cancel.
For the started act, where `--traces` holds the `cancel-started` job's trace with `selection_rule` `source_job`, bound to the collected job its `inventory_job_id` names, the request is that job's collected `started_at` plus the `offset_ns` of its force-cancel call on the run; an `unbounded` trace, a binding that names no job, or no trace keeps the step's start, and the policy names the trace manifest's and bindings file's digests (`trace_manifest_digest`, `trace_bindings_digest`).
A job cancelled while queued gives none, though GitHub gives it a `started_at`.

`attempts` keeps what each actor job's log shows of its act on each run apart: its decision, its call (inferred from the decision for the started and dequeued acts, which write no line for it), GitHub's acceptance and each refusal, by line number, with the log's digest; `outcome` is `accepted`, `refused`, `unanswered`, `no_call` or `contradictory`.
A 409 is a call and no stop.
`targets` names each cancelled run with its `joins`: `joined` to one act, `ambiguous` where two acts' evidence names it, or `unjoined`, and each of the last two is a gap, never a delay.
`revisions` lists, for each workload revision, the acts it holds with the evidence, and each act whose presence the input cannot decide, with `listing_digest`, the sha256 of the revision's workflow listing it read (null where the input holds none).
An act is held where the input holds its workflow at that revision with the act's job (as a source file, or as the bytes of the blob the listing names), where the listing holds `dequeued.yaml` or `merge-group-removed.yaml`, the workflows of the dequeued and removal acts alone, or where a run there ran the act's job; a listing that lacks the file says the act is not held.
So a revision before #6266 holds the dequeued act, and one after it the removal act.
The webhook canceller's calls are `bounded` by cybermonklabs/legion#7310's per-event bound (16 calls of a `checks_requested` event, 12 of a `destroyed` one), whether or not a canceller caller of the background manifest is named, with the basis "v9 per-call records carry no per-cancel grouping": those records do not say which calls one cancel made, so they are no record of one cancel's calls, and the bound's content-creating count is unknown.
With a caller named (`canceller_caller`), its per-call records give the canceller's request times and stay that caller's recorded-load observations.

The fixtures under `packages/daemon/internal/sim/capacity/testdata/policies` are shape fixtures of 2026-12-06 and 2026-12-07, outside the scored week: their `CAPTURED.md` names each capture, and the policies written from them are no fit of that week's delays.

## Write the event-source manifest

A capacity replay plays every recorded event of its span from a source: a copy of a ready pull request, the simulated queue, the calendar, a parent run, or the record itself.
`capacity sources` writes where each event comes from, and how it scales when the arrival manifest's copies replace the recorded ready pull requests, as API-contract v18's event-source manifest:

```sh
"$TMPDIR/legion-sim" capacity sources --window w1.json.gz --capacity-input w1.capacity.json.gz \
  --manifest w1.manifest.json --out w1.event-sources.json
```

It sends no request.
It reads the window, the capacity input built from it and the arrival manifest drawn over it, the manifest as strictly as `capacity manifest` writes it, and refuses files that do not belong together: an input or a manifest of another window, an input whose reach is not the window's, a cohort outside the span, a manifest of a repository whose runs the input does not hold, and an input whose capacity reads of a repository did not finish.
`--commit <sha>` names the build's commit where the build does not record it.
It prints the file's sha256, the run header's `event_source_manifest_digest`, the count of sources, events and bounded sources, the span, the status, and each gap.

The file is v18's wire and nothing more: one JSON object in canonical key order with `schema_version` 1, `source_digest` (the sha256 of the capacity input the sources were classified from), `producer_revision` and `sources`.
Each source has `source_id`, `source_kind`, `event_name`, `workflow_paths`, `source_event_ids`, `scaling_rule`, `rule_parameters`, `evidence_ref`, `recorded_count` and `coverage_complete`, and its reader refuses any other member at any level.
v18 leaves the shape of `rule_parameters` open, so it carries the rest: the source's `repository`, `window_digest` and `arrival_manifest_digest`, the span `simulation_from` and `simulation_end` (the window's `from` and its `to` plus its run-out), the capacity `modes` it plays in, the rule's `basis`, an explicit `bound`, `copies`, `triggers`, `queue_events`, the `candidate`'s change of the class, and each fact the source lacks in `incomplete`.
A source is `coverage_complete` exactly where `incomplete` is empty.

Each `evidence_ref` is v18's: `files`, each an `artifact` at a fixed `version` with its `sha256:` `digest`, and `digest`, `sha256:` over the RFC 8785 canonical JSON of `files`.
None of the three inputs is a published artifact yet, so each is named by its kind (`capacity-input`, `arrival-manifest`, `window`), its own format version as a string, and its sha256: a workflow class's evidence is all three, and a queue source's the window.

### The sources

Each run of each project repository created in the input's reach, from the reach before the span to the run-out, is classified, once, as its first attempt; a class, one workflow path and one event, is one source for each rule its runs take, `source_id` `<repository>:<workflow path>#<event>:<kind>:<scaling rule>`:

- a run created before `simulation_from` is `carry_in`, `once_at_recorded_time`: the record's state at the start;

- a `pull_request`, `pull_request_review` or `pull_request_target` run of a manifest's pull request is `selected_pr`, `arrival_copy`: it follows each copy at its offset from the pull request's ready second, which `copies` keeps for each run with its `created_at` and `ready_at`, negative for a run before readiness;
  a run of any other pull request, or of none named, is `outside_pr`, `explicit_bound`;

- a `push` the merge queue made (to a `gh-readonly-queue/` branch, or to the default branch where its activity record names a `merge_queue_merge`) is `branch_push`, `simulated_queue`; a push to a selected pull request's head follows its copies (`arrival_copy`); a push to a branch no open pull request heads, no group's and not the default branch is `once_at_recorded_time`; any other push is bounded;

- a `schedule` run is `schedule`, `once_at_recorded_time`: GitHub starts it from its cron at calendar times, whatever the arrivals, and `triggers` keeps the workflow's cron strings at each revision its runs stood at and at the candidate's;

- a `workflow_dispatch` run is `manual`, `explicit_bound`: the record keeps no actor or cause of a dispatch;

- a `workflow_run` run is `workflow_chain`, `parent_completion`: it starts once, at its replayed parent's completion, and `triggers` keeps the parent workflows and activity types its trigger names at each revision;

- a `merge_group` run, and the deletion of a `gh-readonly-queue/` branch, are `queue`, `simulated_queue`; any other deletion is bounded.

The window gives two `queue` sources of each project repository, `once_at_recorded_time`, with each event's id and time in `queue_events`:

- `settings_changed`: each change of a queue's settings that the window's settings history records in the span, a person's act whatever the arrivals, `<repository>:<branch>@<time>`; the settings in force at the start are no change;

- `jump`: each jump the record's exit order shows, a stay of this project that entered in the span and left ahead of a stay of the same base that entered before it and left after it or never, `<repository>#<number>@<entry>`; it plays in `recorded_schedule` mode alone, since the simulated modes record jump inference as disabled.

A class whose dependence on the arrivals is not known takes `explicit_bound`, never zero: as many runs as if each scaled with the arrivals, its runs times ⌈target/N⌉, the most copies a source has, over the span, as `bound`'s `value`, `interval` and `justification`, which counts each cause.
A class of an event no rule knows stays a source with `source_kind` null, that bound, and `incomplete` naming why; `workflow_call` makes no run of its own and takes its caller's class.
A trigger the input cannot read at a revision is `unknown` and named in `incomplete`.

`candidate` says what the candidate head (the capacity input's candidate revision) makes of a workflow class: `kept`, `removed` (its workflow or trigger is gone; the source keeps its recorded runs), `added` (a trigger no recorded run is of, a source with `recorded_count` 0 and, for a schedule, its crons), or `unknown`, with the evidence; `unknown_additions` says why the classes it adds are not known, where the input does not hold its whole set of workflows.
It is null where the input names no candidate head, and the status is then incomplete.
An added class whose runs are the candidate's selection over the span's events, rather than the queue's, the calendar's or a parent's, is not counted by its own source and is incomplete; an added dispatch has no bound the record can give.
A manifest that leaves out a recorded run of its capacity input, a settings change or a jump of its window, a class or a source does not account for them.

The fixtures under `packages/daemon/internal/sim/capacity/testdata/sources` are the runs of every event of 2026-12-06 09:58 to 10:36, outside the scored week, with a controlled window, settings change, stays and arrival manifest; their `CAPTURED.md` names each file's source.

## Run the capacity replay

`capacity run` runs the capacity replay of a window, once for each seed and scenario, each run with a job model of its own:

```sh
"$TMPDIR/legion-sim" capacity run --window w1.json.gz --capacity-input w1.capacity.json.gz \
  --manifest w1.manifest.json --sources w1.event-sources.json --selection-input w1.selection.json \
  --runner-policy w1.runner-policy.json --cancellation-policy w1.cancellation-policy.json \
  --traces traces.json --trace-bindings trace-bindings.json --trace-reference trace-reference.jsonl \
  --background background.json --limits limits.json --request-input-out "$TMPDIR/request-input.json" \
  --manifest-ref <arrival-manifest-ref> --contract-ref <event-contract-ref> \
  --mode simulated_historical --multiplicity manifest --workload historical \
  --seeds 1-10 --scenarios fitted,all_conflict,no_conflict --events-dir w1.events
```

It sends no request.
Each flag above is required for a capacity run (with `--events-dir` optional when no stream or report is written):

- `--window`, `--capacity-input`, `--manifest`, `--sources`, `--selection-input`, `--runner-policy` and `--cancellation-policy` are the files the commands above write, each read as strictly as its own command writes it;

- `--mode` is `recorded_schedule`, `simulated_historical` or `candidate`, and `--workload` is `historical` for the first two and the candidate's final head commit for the third;

- `--multiplicity` is `one`, each source's first copy, the recorded load, or `manifest`, every copy the manifest holds;

- `--seeds` is a whole number, a range `<from>-<to>` or a list of either, and `--scenarios` a list of `fitted`, `all_conflict` and `no_conflict`;

- `--events-dir <dir>` streams one JSON Lines event file `<run_identity>.jsonl` per seed and scenario as the run emits records (never holding a whole stream in memory), with its own header and sequence starting at `1`; `--manifest-ref` and `--contract-ref` name the arrival manifest and event contract artifacts written into each stream header.

It refuses files that do not belong together: an input or a manifest of another window, sources of another input or window, and policies of another input or workload.
It refuses an unknown or dirty simulator commit before running, with no flag override.
It selects each recorded event's runs as `capacity select` does, and a repository whose prepared selection facts the input lacks has its runs' selection incomplete, named, never guessed.
A capacity run touches no issue of the window, so the window's own issues run under the simulator's defaults for such a run: the daemon's admission rule `main`, the priority rule `rank` and GitHub's merge queue; a combination the simulator refuses, such as a simulated mode over a window with no recorded stretch to fit the copy conflict model on, is refused with its reason.
For each run it prints its seed and scenario, the workflow runs created, the job instances started and the competing recorded jobs apart, the peak occupancy of each pool, and its verdict: `complete`, or `incomplete` with the count of its reasons and the first twenty of them, the inputs' own gaps first, and the count of the rest.
When a required input for writing streams is absent — no collected required-check course (`required_check_manifest`), no request inputs, missing `--manifest-ref` or `--contract-ref`, or missing `workflow_input_digest` or pools — `capacity run` writes no `.jsonl` stream, names each missing input with `result: incomplete`, and exits non-zero.
Recorded workflow events retain the input's proven revision: one commit for `exact`, or the complete existing proof object for `content_proven` and `selection_determined`, including its bound, candidates and input sets.
Non-exact recorded proofs name no run commit; a simulated workflow keeps its selected exact workload commit and records the source's proof separately in `source_run_template`.
Source run, attempt and job identities remain separate from simulated instance identities.

The request inputs are required for capacity runs and given together: `--traces`, `--trace-bindings` and `--trace-reference` (the replay templates, their bindings file and their raw reference file), `--background`, `--limits` and `--request-input-out`, with `--recorded-observations`, `--recorded-observation-bindings` and `--recorded-reference` as an independent comparison source, and `--reader-report <file>`, which is optional.
Each manifest is read strictly, and each trace is bound to the collected job its bindings file names by GitHub's numeric job id: a binding to another run, attempt or job, a start that is not the collected `started_at`, one recorder UUID on two jobs or one job under two traces is refused, and an ambiguous or missing join leaves that trace incomplete.
A binding's `request_steps` names the step each request was sent from, by its `step_key`, the sending step's `GITHUB_ACTION`, or `null`: an entry for each request of the trace, in `request_seq` order, and no other.
The background manifest's `arrival_mapping` is read by API-contract v18's type table: a mapping on a caller that is not `arrival_driven`, a caller of another relation with no `arrival_mapping` key, and a member of a mapping the table does not name are refused; an `arrival_driven` caller's missing mapping, or one that lacks a member or breaks a type or range rule, is read, and leaves its budget's target-load verdict incomplete, naming the caller.
In candidate mode the files each bound trace's job reads (step 8 of the collection reads them) must have the final workload's blobs at the trace's own head: a different blob refuses that trace, and an unknown one, or an invocation no literal path names, leaves it incomplete, named.
The run writes the request-input sidecar before its runs and prints its sha256 as `request_input_digest`, with `traces_workload_head` (null in the two historical modes, the final commit in candidate mode).
Traced requests and background API activity are placed on the run's own clock as the run plays (each `request_started`, `response_received` and `background_api_activity` event emitted through the same event sink and accounted from the same placed contributions).
Background events count requests separately from charge units: `charged_count` counts charged requests, `graphql_points` carries their observed GraphQL cost, and unknown-charge requests are neither free nor charged.
A known REST charge that differs from its request count makes the stream incomplete until the contract defines a separate field for those units; the internal event retains them.
During each run it places each project job instance's traced requests on the run's clock, and after the run prints how many were placed and each instance whose contribution is incomplete:

- in `recorded_schedule` mode each request starts at the collected start plus its offset;

- in a simulated mode each request takes the part of the step that sent it: a `step_key` is resolved against the job's steps at the trace's proven workflow revision and against the inner steps of each local composite action a job step uses (a step's `id`, or `__run`, `__run_2` and so on for `run:` steps with none, and `__<owner>_<repo>` for a `uses:` step with none), and an inner step takes the part of the job step that uses its action, state-driven for the `ci-ok-hold.sh` step, a `ci-ok-report` post or the `large-pr-lanes.sh hold` step, and intrinsic for any other; a key whose candidates all give one part takes it, and where they give different parts the request takes a candidate's part where it lies inside that candidate's recorded interval and outside every other's, by more than a second from each end; a `null` key takes the part its time gives, inside one state-driven step's recorded interval or outside every one by more than a second from each end; any other request is timing-incomplete, named, and leaves its job's contribution incomplete;

- an intrinsic request plays on the instance's own clock: its start plus the offset, less the recorded span of each wait step that ended before the request, plus the instance's modeled duration of that wait, and its response keeps its recorded gap; an instance that models a wait its source job skipped leaves the requests after it timing-incomplete;

- a state-driven request is generated by the modeled wait or post that makes it, never at its recorded offset: ci-ok's hold makes its REST read at the modeled hold's start, the large pull request's hold replays at each modeled read the request group one traced read made, in turn, with the pages a longer listing takes beyond the traced ones bounded, and a check post makes its requests at each modeled early post;

- no request plays after a cancelled instance's effective stop.

Then it prints each budget's API accounting, each budget being an owner and a rate resource: its raw and free requests, charged REST units, GraphQL points, unknown requests and bounded units; its busiest rolling hour and its reset windows (the busiest hour where no reset was observed) against its lowest primary hourly limit, and its content-creating requests' busiest minute and hour against their limits, each with its share; the callers whose target-load count rests on a model, with the busiest hour and reset windows again without them; an installation's cancellation calls in its busiest hour; each contribution it lacks; and its verdict, `pass`, `fail` or `incomplete`, with its primary and content comparisons' own, the modeled callers included.
A budget fails where its busiest hour or a reset window uses more than 80% of its primary limit, or a content peak passes its limit; a missing trace or contribution, an unknown charge or limit and an observation that is only a lower bound leave it incomplete, never a pass.
Each gap of the run's own play leaves every budget incomplete, since work the run did not play makes requests it does not know.
A background caller plays its observed events at recorded load, whatever its `load_relation`; one of unknown relation, and one whose observation coverage of the span is not complete, named with its gaps, leave its budget incomplete.
At target load (`candidate` under `--multiplicity manifest`) a `fixed` caller plays its observed events, a `bounded` caller's bound is placed whole where it raises each peak most, its `content_creating_units` apart (null leaves the content comparison incomplete), and an `unknown` caller leaves its budget incomplete.
An `arrival_driven` caller follows its `arrival_mapping` (API-contract v18): with `open_copy_per_hour`, each hour and each reset window takes `per_unit` × m × the sum, over the recorded sources, of the longest time in hours any one copy of the source is open within the hour widened by `window_seconds` on each side, m being the most copies the arrival manifest gives one source, and a copy open from its ready arrival (a carry-in copy from the span's start) to its terminal outcome or the span's end; the busiest hour is found exactly, over every breakpoint, and the count is kept as an exact fraction, never rounded down.
Such a caller is listed among the budget's modeled callers, and the run prints its line as a model, not a measured bound, with API-contract v18's envelope: "each open copy makes calls at no more than per_unit per hour of its open time at every moment it is open, whatever its age, identity or lifetime".
With `cancellation_policy` nothing is placed from the mapping, since the cancellation policy plays the caller; one the policy does not name, and an `arrival_driven` caller whose mapping is missing or malformed, leave its budget incomplete, named.
The caller the cancellation policy names as the webhook canceller's is not played as background in a simulated mode: each webhook cancel the run makes takes #7310's per-event bound, 16 calls of a replacement's `checks_requested` and 12 of a removal's `destroyed`, bounded with the basis "v9 per-call records carry no per-cancel grouping" and placed whole inside the cancel's own call interval, from its request to its effective stop, where it raises each peak most; in `recorded_schedule` mode the caller's recorded calls play at their recorded times and the cancels add none.

A target-load run reads the reader App's windows, the `reader-app/reading/` and `reader-app/results/` callers of the background manifest, before its runs, and refuses a run with none of either, a window under another installation than the others or than the bindings' reader identity, a caller id whose suffix is not its interval's start, and a window outside the cohort week.
A traced request charged to the reader installation then counts only through a result window that covers it.
`--reader-report` writes the windows' report: the placed reads of each prefix, the last completion, and each reader resource's busiest hour against its limit with its verdict.
A recorded-load run plays no reader window and writes no reader report.

`capacity run` is the capacity purpose's run, so its API evidence is never relabelled as not requested: without request inputs it writes no stream and no report, prints `result: incomplete` naming each missing request flag, and exits non-zero.
Only a performance purpose's run given none is `not_requested`, and its report holds no API group, budget or modeled caller.

### The comparison reports

`--report <file>` requires `--events-dir <dir>` (while `--events-dir` may also be given alone to write only event streams), and compares each run with the raw record (`internal/sim/capacity/compare`):
```sh
"$TMPDIR/legion-sim" capacity run ... --report w1.summary.json --events-dir w1.events
```

Each run's stream has its own `run_identity`: the SHA-256 of the canonical JSON of what changes the stream, each input file's SHA-256, the mode, the multiplicity, the workload, the seed, the scenario, the rules, the run purpose and the spans.
Identical inputs give one identity, and two streams of one identity are refused.
Each stream's report is `<run_identity>.report.json` in the events directory, one JSON object in canonical key order:

- its `run_identity`, `seed`, `scenario`, `mode` and `api_projection`;

- each group of rows with its verdict: `scheduling`, `intrinsic work` in the two simulated modes, and `api`;

- `revisions`, the recorded-run counts of the evidence its mode evaluated or used, and, in simulated historical mode, the `job_report` in seconds;

- each budget's peaks with and without its modeled callers, and `modeled_callers`: for each `arrival_driven` caller whose target-load count rests on API-contract v18's model, its id, budget, unit, that contract's envelope sentence word for word as `statement`, and `measured` false;

- in candidate mode, `baseline`: the mode, the workload and the SHA-256 of the runner and the cancellation policy the baseline played, the bytes `capacity policies --workload historical` of the same binary writes;

- its `verdict`.

A row compares one class: its recorded and replayed values, their difference with its sign and unit, and its verdict, `pass`, `fail`, `incomplete` or `reported`, a difference the mode's rule names without failing it, with the reason.
Recorded-schedule mode fails any difference from the raw runs, jobs and request instants.
Simulated historical mode holds a queue-independent class to its recorded count, fails the busiest hour of run starts or of a budget's use below the record, and reports a difference above it.

Candidate mode plays the historical baseline beside each stream: the simulated historical mode of the same window, inputs, seed and scenario at the recorded load, under the historical workload.
At target load it also plays the candidate's own stream at the recorded load.
Each difference of the candidate's recorded-load stream from the baseline, in the runs of a (workflow, event) class, the job instances of a name or the requests of a job, must be explained by one kind:

- (a) a change of the final implementation, shown by an independent comparison: for a selection difference, GitHub's recorded jobs of each recorded delivery against the head's selection of the same delivery (`capacity select` under the head), each delivery counted as often as the baseline played it; for an API difference, the head's trace of the job against the recorded observation of the same job, over the job instances both streams ran.
  The comparison must give exactly the streams' difference, and the row names each file whose blob differs between the recorded run's exact workflow revision and the head, as `git diff <recorded>..<head> -- <file>`: the workflow, the local actions its steps use, and the scripts a `run:` step invokes.
  A changed file with no difference in the comparison, a comparison that gives another size, and a difference with no changed file explain nothing;

- (b) the selected load: at target load, each count against the candidate's own stream at the recorded load, reported per class in rows of their own;

- (c) a discrepancy the baseline's own comparison already reported for the same class and sign.

A difference of no kind fails, and missing evidence for kind (a) leaves it `incomplete`, never explained.
A causal label alone explains nothing.
Whatever kind a difference is, three faults fail: a recorded run the evaluator, under its recorded revision, does not select GitHub's recorded jobs for (a faulty trigger evaluation); a start while all of its runner pool's slots are held (a scheduling fault); and a budget's busiest rolling hour that the stream's own requests and background events do not give (an accounting fault).

The summary at `--report` names each stream's report with its verdict and the counts and first of its failing and uncompared rows, copies the reader report (`--reader-report`) field for field, and carries `evidence`: `acceptance` where the run read a bindings file and every one names the dedicated shared reader App, one App and one installation, else `diagnostic`, with each bindings file's reader identity and reads.
Its verdict is `fail` where any stream fails or, at target load, the reader report fails; else `incomplete` where any stream is incomplete or has no report, a target-load run with reader windows wrote no reader report, a reader resource is incomplete, or the evidence is `diagnostic`; else `pass`, which needs every emitted stream to pass.
No stream's result is dropped or stands for another's, and no seed or scenario is chosen.

### Validate a stream independently

`legion-sim-events` is a separate program.
It imports no simulator, exporter, workflow-selection or product-accounting package.
Build it from `packages/daemon`:

```sh
GOMAXPROCS=2 go build -p=1 -o "$TMPDIR/legion-sim-events" ./cmd/legion-sim-events
```

Give it the original inputs, not files reconstructed from the event stream:

```sh
"$TMPDIR/legion-sim-events" validate \
  --manifest arrivals.json --raw-dir raw/w1 \
  --runner-policy runners.json --cancellation-policy cancellations.json \
  --request-input request-input.json \
  --traces traces.json --trace-bindings trace-bindings.json --trace-reference trace-reference.jsonl \
  --recorded-observations observations.json \
  --recorded-observation-bindings observation-bindings.json --recorded-reference recorded-reference.jsonl \
  --background background.json --limits limits.json \
  --report w1.events/<run_identity>.report.json \
  w1.events/<run_identity>.jsonl
```

The reader checks event-contract v19, including the canonical run identity, required and explicitly nullable members, emitted sequence, causal order, arrival identities, queue/group/check lifecycle, runner slots and effective job ends.
It reads `raw.json` and the original GitHub job pages itself, checks their file digests, and checks source jobs, intrinsic time and competing occupancy against those records.
It holds the cancellation policy to the retained actor logs, diagnostics and job pages in the raw directory: an attempt's outcome must be what its kept lines give, a refused call (a 409 among them) is never a stop, a run two acts' evidence names is joined to neither, and a stop or request time rests on a direct join and the actor step that wrote its line, never on step overlap alone.
It reads both trace roles, their bindings, their raw reference files and the canonical sidecar itself.
Raw API instants come from each reference's anchor and raw offset, or its genuinely null-offset timestamp, not from the exported replay offset.
Revision checks here are structural: an exact commit and a recorded selection proof remain different representations.
A proof's input-set digest must cover the workflow file and each reusable workflow it lists, and a group's required-check mapping never carries a non-exact revision.
This command does not reconstruct repository candidates and provides no `verify-revisions` subcommand.

Its JSON result reports independently recomputed request counts, exact rolling/reset peaks, bounded content peaks and modeled open-copy contributions.
Content is a subset of a primary bound, never an additional primary charge.
The stream-report comparison respects that report's upward whole-unit rounding; the independent result keeps exact fractional counts.
Each reported peak's interval must itself hold the independently computed peak.
Unknown content, uncovered observations and unnamed cancellation callers stay incomplete rather than becoming zero.
An explicitly performance-only `api_projection: not_requested` still checks non-API policies and events, and emits no API budget result.

Full product-accounting integration is not complete: `capacity run` does not yet write the approved `--accounting` output.
No multi-stream accounting-file format or fractional wire codec is substituted for that missing interface.
Full-projection validation therefore reports this missing comparison as incomplete, even when the independently computed budget passes and the available stream-report peaks agree.
The reader exits `1` on a refusal, `2` on a usage error, `3` on incomplete evidence, and `4` on a complete failing result.
Only a fully checked, complete passing result exits `0`.
The real required-check manifest, other repository pools, held-out fit inputs and flake inputs remain explicit producer gates.
Controlled fixtures prove the reader and writer behavior only; they are not a collected capacity result.

## Read a window's own measures

`score` reads each measure from the record alone.
It runs no simulation, takes no rule and no seed, and is the window's own scorecard:

```sh
"$TMPDIR/legion-sim" score --window w1.json.gz --sha256 '<the digest build printed>'
"$TMPDIR/legion-sim" score --window w1.json.gz --json
```

## Run a window under a rule

```sh
"$TMPDIR/legion-sim" rules
"$TMPDIR/legion-sim" run --window w1.json.gz --admission main --merge recorded --priority priority-first --seeds 1-100
```

`rules` lists every rule a run can pick, by kind, each with the parameters it takes.
A rule's name carries its parameters, as `main+cap=150+p0bound=20`.

### The admission rules

- `main` is the daemon's own rule, read from the value the daemon is built with.

- `legion-v19.57.3` is release 19.57.3: a slot kept in every phase until the merger's ready mark, no wait giving it back, red checks for a conflicting head.
  An unfinished `blocked_by` link holds an issue at `admitted`, including its first worker start after the architect's work.
  It holds no later phase start, including a send-back to implementing.
  A holder with no work under way still reads `issue`, not `idle`, while the link stands, unless a hold or person wait takes precedence.
  Measured link waits remain independent of this start eligibility.

- `legion-v20.42.5` is releases 20.25.1 and 20.42.5: no slot past the review, a link or children wait giving it back, a conflicting head moved back to implementing.

- `legion-v22.14.1` is release 22.14.1: those slot choices, and a conflicting head whose implementer merges the base forward at once in every phase.

Each takes the same parameters:

- `cap=<n>` is the most slots below P0 the rule gives at once, in place of the window's own cap.

- `p0bound=<n>` is the most P0 issues holding a slot outside the cap, in place of the window's own bound.

- `waits=<value>` is which waits on another issue give the slot back: `none`, `link`, `children` or `link,children`.

- `signals=<value>` is how a start below P0 is admitted by the signals: `off`, or `ceiling` for a rule that holds a start while a signal stands at or above its limit.

- `limit.idle`, `limit.queue`, `limit.provider`, `limit.kills` and `limit.approvals` are those limits, one for each signal.
  A limit with `signals=off` is refused, so a run that sets one says `signals=ceiling` too.

Under `main` a link wait gives the slot back and the work goes on, except in accepting, retro and merging, where no wait on another issue gives a slot back.
Only a wait on open children stops the phase, and what is left of that phase starts again where it stopped when the issue comes back.

Under `main` an issue keeps its slot in accepting, retro and merging only while the approving review of its head binds it.
The run writes that binding at the end of a review the record shows ending in the approval, and gives the issue a slot then, outside the cap, where it holds none.
The merge of the issue's pull request, a leave, a pull request of another number for the issue and a new generation end the binding; a push and a dismissed review end nothing.
A merging that ends while its pull request still waits in the queue, as one does where the retro runs beside the merge, keeps the binding until that pull request merges.
A pull request that merges before its issue reaches merging keeps the binding too, until the issue starts its merging, where the daemon takes that merge.
A window records no plan change and no stop of a task, so the run ends no binding for either (assumption 33).
Under `main` the pass of a task's last step starts the merge with the retro beside it, so the run moves a recorded retro off the path to the merge.
The two later recorded releases keep no slot past the review; `legion-v19.57.3` keeps slots through accepting and retro and releases in merging at the merger's ready mark.
Every recorded release runs its retro on the path to the merge.

Under every rule, an open child holds an admitted parent's first worker phase while its tree's design gate stands open.
The parent's tree is the tree named by its recorded entry.
This can differ from the root of its Dispatch parent chain.
Under each recorded release, an open child holds nothing of a parent whose phases have started.
The parent keeps the slot its phase keeps and starts later work when it is due.
Under `main`, an open child also stops a started parent in planning through accepting, whatever its tree's gate shows.
It stops no retro and no merging.
Under `main`, a child that stands open when a parent's last step passes holds the parent before its merge and its retro, with no slot, until the last such child closes; its release starts both and gives the slot of its approval back outside the cap.

Under built-in rules, an issue's own recorded hold still holds its starts.
An ancestor's own hold holds no descendant start, first or later.
A descendant still at `admitted`, including after its architect has run but before its first worker phase, waits for the nearest accepted ancestor inside its recorded tree.
That wait holds the start alone: a slot holder that waits on it reads `idle`, or `working` while a turn of it runs, as the daemon reads such a holder, and the idle signal counts it; only the issue's own hold reads `stopped`.
Accepted means standing in retro or merging, including a hold from either phase.
The reader folds the recorded `awaiting_merge` phase into merging.
Under `main`, a parent held before retro for its children is not accepted, so that hold cannot stop the children it waits for.
The walk stops at the recorded tree root and reads that root even where the parent chain has a gap or a cycle.
A root's external Dispatch parent holds nothing through this predicate.
The run uses simulated ancestor state where it runs that generation's work and recorded phase state otherwise.
The saved input has no `NextChange` identity, so the run cannot apply `main`'s `OnNextChange` exemption.
It may conservatively hold an admitted next change that native `main` would start (assumption 7).
Opaque caller rules keep their existing recorded ancestor-hold behavior.

A tree's architect must register a row for every step the deployment gates.
Where the deployment gates no step, the spec row is still required.
The gate opens only when every required row stands open.
Under `main`, a registered criteria row also joins a gate configured for spec alone.
That row holds the gate from its registration on.
No recorded release read a criteria row that way.
The gate holds only a start of a first worker phase.
It does not hold the root's own admitted or `awaiting_person` housekeeping, but still holds a member's first worker start.
An open, unanswered or closed-unanswered ask alone holds no worker phase, member or unslotted root.
The explicit `awaiting_person` piece is the genuine person wait.
An issue that gave its slot back for a wait while its work goes on takes a slot again when that wait ends, whatever its tree's gate shows; a hold, an unfinished link and an open child that holds it still keep it waiting.

Under every rule, an issue holds no slot and starts nothing while its tree's root is out of the workflow or lingers.
Its work that is under way stops there, as the daemon suspends every role of such a tree.
The tree comes back when its root enters the workflow again, and what is left of the work comes back through the line: a phase that keeps a slot takes one first, and a phase that keeps none starts without one.
Where the run runs no work of the root's generation, the record gives these moments.
The root leaves where a daemon line shows it leave, reach done or linger.
Only where no such line stands does a Dispatch status outside the workflow decide the exit, unless active work reverses it within the same generation.
It comes back at its next daemon entry.

No pass runs from a process start of the daemon to its first decision, which the boot's reconcile line marks, or failing it the readiness line (assumption 19).
Work already under way runs on through that span, and a fact that falls inside it waits for the first decision's pass.

A child created early by its parent's work has its creation-time facts until its recorded creation.
These facts include its status, priority, board rank, parent and `blocked_by` links.
An initial link holds applicable work from the child's simulated arrival until its blocker finishes or the recorded link ends.
Each rule keeps its link-wait policy, including main's past-review exemption.
Changes after recorded creation keep their own moments, including links added before recorded todo.
The child's earlier creation does not move a blocker's completion or a link's removal.

### The merge rules

- `recorded` leaves each entry of a queue at the moment the record shows it leaving.
  For the project's own pull requests, a moved entry keeps its recorded exit (assumption 36).
  If entry is later than that exit, it leaves at entry instead.
  For stays with recorded exits, earlier entry lengthens the wait.
  Later entry shortens it, to zero at or after the recorded exit.
  A stay the record never ends never leaves.
  A run that draws its outcomes from the models gives each stay a drawn length from its entry in the run instead.

- `github-queue` is GitHub's merge queue: entries in order, each group built on the entries ahead of it, merges in batches.

- `merge-window` is the merge window's order of entry in front of GitHub's queue: a conflict with ready work of higher rank, a conflict with an entry already in the queue at any rank, or an explicit predecessor, holds entry.
  It follows the merge window's spec as the window's code runs it: R1 to R4, R6 and R16 to R18 as version 25 states them, and R25, the hold behind an entry in the queue, as version 37 states it.
  Version 37's cap on the queue's entries (R26) and its one order of rank across projects (R1) are parts the window's code does not run yet, so the rule models neither.
  Work is ready while it stands in the queue, or while an approving review stands on its head with no check failed there; an approval stands from its submission until its dismissal, where the window records one.

`github-queue` and `merge-window` take `order=<fifo|arrival>`, `build=<n>` and `merge=<n>`: the order of the queue, how many group runs it builds at once and how many entries it merges at once, the last two over the window's own settings.
A repository's queue is the queue of its default branch, as the window's pull requests record it, and runs under that branch's settings.
Where no pull request records the default branch, the window lists the base branch among the inputs it lacks, and the queue runs under no branch's settings: `build=` and `merge=` where the rule's name gives them, and GitHub's defaults otherwise.
A read of a pull request's merge state stands on the base in force on the pull request's own base branch, and never on a commit of another branch.

### The priority rules

- `priority-first` is the daemon's line, banded by the priority admission reads, P0 first and the issues with no priority last.

- `rank` is the recorded releases' line: the work that came back oldest first, then new work by its tree root's board rank and its own.

- `delivery-rank` is the delivery rank decision: priority first, then each issue's own board place, with a prerequisite at the rank of the work it blocks.

- `board-rank-alone` is that decision with board rank alone: one band by each issue's own board place, apart from priority.
  Both it and `delivery-rank` follow the delivery rank setting's spec, version 8.

In every band the line offers the work that came back before new work.

### Seeds, scenarios and the slowdown factor

- `--seed <n>` runs one seed, and `--seeds 1-100`, `--seeds 7` or `--seeds 1,4,9` runs one run for each seed named.
  A run of one seed draws the same lengths every time, so two runs of one seed are one result.

- `--scenario` is the work a run gives an issue the record never started in the window: `none` keeps it out of the run, `drawn` gives it the work of a started issue of the window, drawn by the seed, and `drawn-done` the work of an issue of the window that finished.
  The output names the scenario, and calls none of them a bound (assumption 8).

- `--slowdown <f>` is the slowdown factor of the spec's R3.
  A segment that starts with `n` issues in flight in the run and `m` in the record takes its recorded time times `f` to the power `(n − m) / 42`, so `f` is the slowdown for 42 more issues in flight, and a segment at the recorded number keeps its time.
  It stands at 1, which charges every rule the record's own lengths (assumption 1).
  A value that is not a finite number above 0, such as `0`, `-1`, `NaN` or `+Inf`, is no factor, and `run` refuses it as a usage error that names it.
  A segment the factor stretches or shrinks keeps the turns of its workers and the facts of its work that the record shows inside it, such as a read of its pull request's merge state or the filing of a child, at their share of its length, so they stay inside it.

## Fit and forecast

Before any comparison of rules, the forecast shows how well the rule a window ran forecasts that window when the window is held out.
`fit` reads only the events inside each window's own span, and writes the models with a manifest naming every window it read:

```sh
"$TMPDIR/legion-sim" fit --window w2.json.gz --window w3.json.gz --out models-for-w1.json
"$TMPDIR/legion-sim" forecast --window w1.json.gz --models models-for-w1.json --seeds 1-100 --doc forecast-w1.md
```

`fit` fits the length of each work segment by phase and outcome with each turn of a worker inside it, the chance of each send-back with its cause and the phase it moves the work back to, each check's length and result, the conflicts, the merge queues' outcomes, the time a person takes to answer, and the load of the signals.
A proven-clean ambiguous endpoint is no conflict label or conflict-loop donor.
It adds one ordinary send-back outcome with its retained cause.
The segment denominator does not change.
A forecast that draws that cause keeps the drawn send-back as ordinary rework.
A forecast draws each worker segment whole, its length and its turns at their offsets in it, so the time its slots hold a worker in a turn is the fitted segments' and not the whole of each segment.
External `awaiting_person` pieces have no worker turns and take no in-flight slowdown.
`forecast` runs the held-out window under the rule its parts name and the queue settings in force in it, taking from the window only its arrivals with their priorities and ranks, its dependencies, its queues' entries of other projects and the forward phases of each issue's work.
It leaves out each send-back round the window's record shows: after each segment it draws whether the work is sent back, and a send-back adds a round of rework through the issue's own phases, up to 32 rounds a stretch of work (assumption 30).
A segment running at the window's start stays with what the record ran of it there, and the round it is sent back by after the start goes with the others.
Ask openings and recorded wait identities remain inputs, not the held-out asks' answers or states.
Before drawing lengths or building signals, a forecast samples one answer per ask, including an unanswered ask and one present only in the approvals series.
Its answer moment is absolute: the recorded opening plus the one sampled response duration.
An original forward `awaiting_person` piece binds by its recorded start and the wait's exact ask ID.
With no ask ID, it can bind to exactly one approval of the exact artifact opened by the wait start.
The ask record holds no version, so the run infers none.
Ambiguous or missing identity retains the existing Segment model, and generated rework never borrows an original wait's answer.
A bound piece ends at that answer moment, or immediately if it starts after the answer.
It draws no separate segment, turns, send-back or response duration.
Replay instead keeps the person's recorded piece length and offset when the work moves.
The approvals signal keeps recorded openings and assignee folding, but closes each modeled ask at that same sampled answer moment.
Each opening and close schedules its own wait-start or wait-end admission pass, even without periodic ticks.
Another project's entry in a queue holds a build slot for the run of one group the models give, and not for the groups the window's record shows (assumption 31).
`forecast` refuses models fitted on the held-out window itself, and runs that window once more with its recorded lengths and outcomes, so a reader sees which part of an error comes from the models and which from the rule.
The document it writes gives each measure with its recorded value, the forecast mean with its 95% interval and the error, and names the five measures with the largest errors, each with its cause or the words "no cause found" and the assumptions of R3 the miss puts in doubt.
A miss names only assumptions that the forecast's own run rests on.

Both `forecast` and `run --models` take provider tokens and memory-guard kills from the fitted load rates, including a model with zero rates.
A run without load models replays the recorded tokens and kills.
Only a run given modeled load names assumption 16.
Provider tokens equal the fitted rate times simulated issue-minutes in the previous complete minute.
The integer token count is rounded before the shared provider definition compares it with the project's limit.
Equality binds, and a missing minute, coverage span or project limit remains unrecorded rather than a fabricated zero.

Kills form a seeded Poisson process over simulated issue-hours.
Each next exposure threshold is a fresh exponential draw, and a change in flight preserves its remaining exposure.
The kill stream moves no existing random stream.
Generation uses all flight exposure, including uncovered spans, just as the fit's denominator does.
An issue remains in flight through a slot release or stopped work until its workflow exit.
A project pause or daemon down span holds admission, not this flight clock.

Only kills strictly before the window's start seed the initial rolling count.
A provider minute wholly before the start retains its recorded tokens.
The minute straddling the start uses fitted tokens on recorded prefix flight and simulated suffix flight, never prorated held-out tokens.
Outcomes at or after the start, including the reach after the window, come from the models.

The shared signal definitions read these generated tokens and discrete kills before each relevant pass.
Kills themselves schedule no extra pass, as in replay.
A later advance discovers intervening kills and can postpone a tentative release deadline.
Known kill expiries, coverage edges and projected provider crossings can wake admission without periodic ticks.
A provider projection assumes unchanged current flight, uses no future run outcome, and is discarded when flight changes.

`expect` is for the hand-written windows committed with the tool: it runs each under every rule and seed the file names and prints each value that differs from the one its author worked out by hand.

## What a run's output names

A run prints, before its measures:

- the rule of each kind it took, with every parameter the name carried.

- the seed or the seeds, the scenario and the slowdown factor.

- the assumptions its measures rest on, by number, which the list below gives.
  A run names assumption 35 only where its window holds a repository and its own rule keeps a conflicting head in its phase, or is a caller's own rule, whose conflict path is unknown.
  A run names assumption 36 only under the simulator's `recorded` merge rule, whatever name a caller's registry gives that rule.
  The run must also keep the record's own outcomes.
  Its window must also hold a stay of the project's own pull request whose recorded exit from a merge queue falls after the window's start, or that the record never ends.
  A stay that stood in the queue at the start is one: the run keeps its recorded entry, and it still leaves at its recorded exit.
  A stay that left the queue at or before the window's start is not.

- each distribution a length was drawn from, with where those lengths came from and how many draws it made.

- each repository's merge queue settings, with the moment they came into force and whether they are the ruleset's own history or settings read at the collection (assumption 23).

- each choice of the recorded rule that the loop does not act on, so that a reader knows which choice the window's own moves were recorded under.

- the count of each kind of conflict decision — kept as recorded, git with the base, git between two heads, no path in common, and the model — with the model those draws came from, the window's own or the one the caller gave, and how many of its decisions answered a read of a merge state the daemon's log holds and how many a read the window's reader built at the end of a stretch.

- how many removals the classifier named.

- each signal the window holds no reading of.

- one line for each issue: when it started, every slot it held with the moments it took and gave each back, and when it reached `done`.

Then it prints each measure, by the name this page gives it, with its mean over the seeds, its 95% interval — the 2.5th to the 97.5th percentile of the seeds' own values — and the standard error of that mean.
`--json` writes the same output as one JSON object, with the scorecard of each seed beside the summary.

### R3: conservative recorded slot demand

An issue without a worker in a turn is not necessarily waiting for admission.
A run excludes it from slot demand only when its exact rule, phase, simulated binding, ready state or stopped tree proves that no slot is required.
A link wait that released a slot still counts in priority-taken pairs and waiting-pod hours; only `waitOnlyForSlot` excludes blocked work.
A record applies only exemptions its rule and recorded facts prove.
Under a known rule, a recorded tree's authoritative stop exempts its slotless work until a real entry readmits the root.
Daemon leaves, lingers and moves to `done` take precedence over Dispatch-only status changes in that generation.
A Dispatch-only park reversed by active work in the same generation is not an exit, and linger expiry or closure alone does not readmit a tree.
Ownership follows the entry's recorded tree changes, with the recorded ancestor chain as fallback; a missing root or lifecycle fact proves no stop.
Under a binding rule it has no binding or owed-start state, so it conservatively counts slotless waiting work past review unless another recorded fact proves an exemption (assumption 33).
An opaque caller's rule or an unknown recorded rule stays conservative too (assumption 34).

`score` labels the affected issue-hours as R3 metadata, and `score --json` gives `r3.unknownBindingIssueHours` over the scorecard's span and `firstDay.r3.unknownBindingIssueHours` over its first day.
The hours come from the same clipped timeline stints as the measures.
`run` gives the record's exposure as `recordedR3`, with its first day under `recordedR3.firstDay`; `forecast` gives it in a separate R3 section.
Each command warns when the exposure is nonzero: slot demand, priority-taken pairs and waiting-pod hours can run high.
This diagnostic is not an R4 measurement and adds no measure name or forecast row.
It is zero for w1, w2 and w3 because none of their rules binds slots to an approval, not because they all release at review.

## What each measure means

These are the measures of the spec's R4, each over the window, in a run's output and in a window's own scorecard.

- **`done`**: the issues that reach `done` in the window.
  It counts only the issues of the window's project that stood in Legion's line at some moment of the window's reach, at `todo` with the `legion` label, entered with a tree in the workflow, or held by the daemon with no label of its own (a child that the daemon's lines show working or leaving the workflow), in a run and in a window's record alike.
  An issue that never reached the line is no work a rule could move, and another project's issue is in the window only as a blocker or a parent.
  An issue is done at the moment the daemon took it out of the workflow at `done` or moved it to `done`, and a later write of `done` in Dispatch is that same close.
  Where Dispatch shows the issue leaving `done` after that moment and reaching it again, the last close counts, and where the daemon shows no `done`, Dispatch's own moment does.
  A run with recorded lengths counts a successful close only when the simulated work and the queue stays of that stage end.
  The run then keeps the recorded time from the last obligation of the stage to its close.
  That obligation is the end of the last work segment or the exit of the last queue stay, whichever is later.
  A workflow leave is not always a successful close.
  A leave at `backlog`, `triage` or `icebox` is no `done`.
  It ends flight and releases the slot, which a down span of the daemon or a pause of the project holds until the first pass after it (assumptions 19 and 32), and a later reopen can start the next stage.
  Such a leave waits for no queue stay of its stage: the run keeps the recorded time from the end of the stage's last work segment to the leave, and a stay still in its queue then plays on apart from the issue.
  A later Dispatch-only close after parking keeps its recorded time when no simulated work moves it, and so does the last close where Dispatch shows the issue leaving `done` after the daemon's close of its work and reaching it again.
  Exhausting an unfinished segment does not make a close.
  This applies to a finite segment that ends with `implementation_ready`, and to an edge-cut segment that a rule moves earlier.
  Forecasts take their outcomes from the fitted models, not the held-out window's future done, parked or censored disposition.
  `doneWithoutWork` is how many of them stood in flight at no moment of the window: issues that did no work in it, which no rule moves, counted apart so that a reader sees their share.
  `workLeft` is the work still under way at its end, and `neverStarted` the issues the record never started in it, each counted apart (assumptions 8 and 12).

- **`waitOnlyForSlot`**: the started issues not past their review whose wait has ended and that wait only for a slot, as an average over time, a maximum and total hours.

- **`startedWithoutSlot`**: every started issue before its review that holds no slot, its waits on other issues included, in the same three numbers.
  The output gives it beside `waitOnlyForSlot`: the two are the two readings of started work that waits for a slot.

- **`pastReview`**: the issues past their review, counted apart: those that hold a slot (`pastReview.holding`) and those that hold none (`pastReview.notHolding`), each as an average, a maximum and total hours.
  The first work segment after a reopen resets the recorded phase, even when no new phase-change line was logged.

- **`lineWait`**: the time an issue waits in the admission line, before its first start (`lineWait.firstStart`) and before a return (`lineWait.return`), as a median and a 90th percentile in minutes.
  The `cut` beside each is how many of those waits the window's end cut short.

- **`priorityTaken`**: the share of pairs of a holder and an issue that waits for a slot in which the holder ranks below the waiting issue, as an average over time, in the line's own order under the run's priority rule.
  A window recorded before the line banded by priority is read in both orders, `priorityTaken.rank` beside `priorityTaken.priorityFirst`.
  Slotless waiting work enters the pairs unless its rule and known state prove that no slot is required.
  This includes genuine bound work past review and a link-blocked issue whose slot was released for its wait, but not proven slot-exempt work.
  Under a known recorded rule, work in a tree whose root has stopped is slot-exempt until a real entry readmits that root.
  Under `main`, a started parent stopped for its actual children wait is slot-exempt in `awaiting_children`.
  A parent still at `admitted` gets no exemption from its children wait alone.
  This changes neither flight nor `startedWithoutSlot` nor the past-review occupancy counts.
  Tree ownership and root rank follow their recorded changes, including changes in the fallback ancestor chain.
  An issue whose slot was released for a wait is returned work from that release.
  This applies while its first segment continues.
  A release for another reason sets no such return mark.

- **`loops`**: the rounds and the hours of each send-back loop, by its cause: `review_changes`, `send_back`, `conflict`, `test_failed`, `queue_drop`, `red_checks_or_conflict` for a release whose lines told red checks and a conflicting head no better apart, and `other_backward` for a backward move of another kind.
  A read at a conflict send-back decides that move even when the phase it leaves has no worker segment.
  The move and its read keep their recorded offset after the preceding work, rather than occurring at that work's earlier end.
  A later send-back keeps its own read when a clean answer removes an earlier loop, even if their offsets become equal.
  The read keeps its original recorded moment, head and base.
  A built ambiguous endpoint can have a clean original native git verdict.
  Such an endpoint keeps its ordinary rework and the cause `red_checks_or_conflict`, at unchanged and moved bases.
  Runtime, conflict fitting, donor selection and ordinary send-back fitting use that distinction.
  Ordinary draws keep it too.
  An earlier merge-forward conflict in the same stretch remains fitting evidence.

- **`waits`**: the count and the hours of each wait on another issue, by what ended it: `blocker_done`, `link_removed`, `children_closed`, `gate_closed`, `left_workflow`, `moved_on`, and `window_end` for a wait still standing at the window's end.
  Link waits and children waits count independently, even when they overlap.
  A design-gate wait, a hold and a wait on a person count in neither.
  A link wait opens only in flight before the end of reviewing or in `awaiting_children`; once open, it lasts until the last unfinished blocker completes, its link is removed or the issue leaves flight.
  A course already standing at the window's start continues there, including in accepting; this opens no new accepting-only wait.
  A children wait follows the chosen release's eligibility, including an admitted parent before its first worker starts or before any work is recorded.
  It ends when the last child closes or moves out, when the owner gate closes (except in `awaiting_children`), when the issue leaves the workflow or its tree stops (`left_workflow`) or when its phase visit advances (`moved_on`).
  A root's Dispatch-only exit stops the tree even when an earlier admitted visit remains open.
  An authoritative daemon exit in the same generation takes precedence over an earlier Dispatch status, and an earlier generation's exit stops no reopened tree.
  A Dispatch-only exit reversed by active work in the same generation stops neither the stage nor its tree.
  The gate closes as admission reads it, by a close of its row or by a registration of the row closed.
  A gate-ended wait can reopen when the gate opens again, and a wait its tree's stop ended when the tree comes back; each new course starts at that moment, never at an earlier link's start.
  At a tie, leaving flight ends a link wait before removal or completion, and removal wins over completion.
  For children, the last child's close or move wins over the visit's exit, which wins over a gate closure in the same visit, which wins over the tree's stop.

- **`slotHours`**: the slot-hours held while a worker of the holder is in a turn (`slotHours.inTurn`) and while none is (`slotHours.noTurn`), with the issues in flight (`inFlight`) as an average, a maximum and total hours.
  An issue is in flight from the start of its first phase until it is done or leaves the workflow, counted the same way in a run and in a window's record.
  A recorded slot counts from its take until its release.
  This includes any interval between a workflow leave and the later release.
  A run counts its own slots the same way, so a slot a down span, an initialization or a pause holds past the exit of its issue counts until the first pass after the boot's first decision or the resume (assumptions 19 and 32).
  A slot still counts when no work segment overlaps the window.

- **`urgent`**: the wait of urgent work, `P0` and `P1` apart: the number of issues, and the median and the 90th percentile of the time from the first `todo` to the first slot (`urgent.P0.firstSlot`) and to `done` (`urgent.P0.done`).
  Reparenting an issue that already reached the line does not change that first arrival or add it to a new urgent-arrival cohort.
  A child its parent's work files before the record created it reaches the line at the priority it was created with, and a later change of its priority keeps its own moment.

- **`queue`**: for each repository, the wait from a pull request's entry into its merge queue to its merge (`toMerge`) or to its removal (`toRemoval`), as a median and a 90th percentile in minutes, the groups the queue built again (`rebuiltGroups`), and the removals by cause: `failed-checks`, `conflict`, `head-pushed`, `dequeued` for a removal by a person or an App, and `unknown` for one the window's facts fit no class of.

- **`firstDay`**: each measure above over the window's first day, given apart, because the issues in flight at its start enter in their recorded state (assumption 6).

- **`waitingPods`**: the pod-hours of the issues that wait for a slot with a pod.
  A run gives an issue its pod while a worker of it is in a turn and for the ten minutes of the idle release after its last turn ends.
  A record gives no number for a span in which an issue waits for a slot and before whose end the record shows no pod: `score` prints no line of it, `score --json` writes it as null, and a forecast has no row of it, so the span never reads as a measured zero.
  It is given apart from the slots (assumption 11).

## What a run assumes

A run of a window under a rule other than the one that made it rests on the assumptions below, and its output names the ones it rests on by number.
Each gives the assumption, the evidence for it in a recorded window, the direction it moves each measure in if it is wrong, and the reading of a window that would test it.

- **1.** A work segment takes the length that the record or its model gives, at any number in flight, times the slowdown factor of R3.
  Evidence: In the recorded windows the cap moved too little to fit a slowdown on the window itself, so the factor comes from outside it and stands at 1 by default.
  The factor applies to worker pieces only; external `awaiting_person` waits keep their recorded or modeled response timing.
  If it is wrong, every measure: If load slows work, a rule with more issues in flight is favoured, because its work is charged no more than the record's.
  If it is wrong, `slotHours`: Slot-hours and the issues in flight are understated under a rule that starts more work at once.
  If it is wrong, `done`: The issues done are overstated under that rule.
  The reading that would test it: Read the length of the same phase's segments in each range of 20 issues in flight over a window whose cap moved, and fit the factor on it.

- **2.** A stretch past the review keeps its recorded or modelled length and outcome.
  Evidence: The record holds the length of each stretch in accepting, retro and merging as its own segments; no window shows an architect or a merger slowing as more work waits past the review.
  If it is wrong, every measure: If architects and mergers are slower with more issues past review, a rule that keeps slots past review is favoured.
  If it is wrong, `pastReview`: The issues past their review are understated under such a rule, holding a slot or not.
  The reading that would test it: Read the length of the stretches past the review against the number of issues standing past it, over a window whose work past the review piled up.

- **3.** Send-backs keep their recorded count and cause, or those of their model.
  Evidence: Each send-back of a recorded window is a backward phase move with its cause in the daemon's own log line, which the reader keeps.
  Only a conflict is decided again where a rule moves the wait of its head (R2).
  A `Built` read at a `checks_red` move with the cause `red_checks_or_conflict` is inferred, not observed.
  Git's verdict can prove the read's original head clean at its recorded branch and base.
  In that case, the move remains ordinary rework under that cause, in runtime and in fitting.
  Otherwise the existing conflict fallback remains.
  The fallback also applies when git cannot answer the original question.
  The fallback is not proof of a conflict.
  Logged mergeability remains authoritative at an unchanged base (R2).
  If it is wrong, every measure: A send-back a rule would have caused and the record does not hold favours that rule.
  If an unresolved ambiguous send-back was ordinary rework, the conflict fallback favours a rule whose clean answer at a moved base removes that rework.
  If it is wrong, `loops`: The rounds and hours of the loops are the record's under every rule but for the conflicts the run decides again.
  If an unresolved ambiguous send-back was ordinary rework, the run can remove that rework when the answer at a moved base is clean.
  The reading that would test it: Read the send-backs of two windows whose work in flight differs, by cause and by the phase they left.
  Compare git's evidence at the original base for their built ambiguous endpoints.
  Identify the original questions that git could not answer.

- **4.** A link removal, a child moved out, a gate closing and an outside blocker's close happen at their recorded time, or at their recorded offset from the wait's start.
  Evidence: Dispatch's events give each link, each child and each gate its own moments, which the reader keeps as the lifetime of the link (`window.BlockLink`, `window.GateEvent`).
  If it is wrong, every measure: Doubtful, and the direction is unknown: a person who takes a link off sooner under another rule would shorten every wait on it.
  If it is wrong, `waits`: The count and hours of the waits on another issue are the record's, whatever the rule does to the work they hold.
  The reading that would test it: Read the offset of each link removal from the start of the wait it ended, over two windows whose work ran at different speeds.

- **5.** A person answers at the recorded time, or at the recorded offset.
  Evidence: Replay keeps each explicit `awaiting_person` piece's recorded length and offset when its start moves.
  A modeled run samples one absolute answer per ask at its recorded opening plus the fitted response duration; a bound person piece and the approvals signal share that moment.
  Binding uses the recorded wait start and exact ask ID, or one eligible approval of the exact artifact opened by that start; ask records hold no version, and ambiguous or missing identity retains the Segment model.
  Standing asks alone hold no worker start.
  If it is wrong, every measure: Doubtful, and the direction is unknown: an answer that came sooner under another rule would start the work waiting on it sooner.
  If it is wrong, `waits`: Person waits are not waits on another issue; answer timing can instead move completions, line waits and slot-hours.
  The reading that would test it: Compare the recorded person waits and modeled answer moments with the hours of the day each answer came at and the number of asks open; check the waits whose identity is missing or ambiguous separately.

- **6.** The issues in flight at the window's start enter in their recorded state.
  Evidence: A window's first facts are the slots, phases and turns the record shows at its start, which the collection reads from before the window's own span (`window.Window.Before`).
  The run starts there and runs nothing before it: each issue in flight enters at the piece of its work the start falls in, with the part the record ran before the start and the slot the record shows it holding, and each issue in the line keeps its recorded arrival (`run.enter`).
  A piece whose length a model gives runs that length less the part the record ran.
  If it is wrong, every measure: Sound for one window and not for a steady state: the start state carries the recorded rule's choices into every rule's first day, which favours the recorded rule.
  If it is wrong, `firstDay`: The first day is read apart for this reason, so that a reader can weigh the rest of the window without it.
  The reading that would test it: Read the same measures over the window's first day and over the rest of it, under each rule, and compare the two.

- **7.** An issue may start once its `todo`, its links, its gate, its ancestors and its tree allow it, at the times recorded.
  Evidence: Built-in rules preserve an issue's own recorded holds but propagate no ancestor worker hold.
  Only an issue still at admitted, including after its architect has run, waits for an accepted ancestor inside its recorded tree (`run.waitingOn`).
  Later starts and a tree root's external Dispatch parent are exempt.
  Accepted phases are retro and merging, including a hold from either.
  The reader folds the recorded `awaiting_merge` phase into merging.
  Under `main` a parent held before retro for its children is not accepted.
  Simulated ancestors use the run's state, and unworked generations use `phaseCourse` and `HoldSpan.From`.
  Saved input has no `NextChange` identity, so the run cannot apply `main`'s `OnNextChange` exemption and may hold an admitted next change that native `main` would start.
  Opaque caller rules keep their recorded ancestor-hold behavior.
  If it is wrong, every measure: A hold the window misses starts an issue early, which favours a rule that starts more issues.
  Under `main`, the unavailable next-change exemption can lengthen first-start waits and understate completions.
  If it is wrong, `lineWait`: The waits in the admission line are shortened by each hold the window does not hold.
  Under `main`, the unavailable next-change exemption can lengthen first-start waits.
  The reading that would test it: Compare own holds, accepted-ancestor waits and recorded tree boundaries with the daemon's admission lines and later worker handoffs (R9).
  Check the modern next-change identity separately.
  The saved window cannot establish it.

- **8.** The work of an issue that never started in the window is unknown.
  Evidence: A window holds no work segment of an issue the daemon never started in it, and the run counts those issues apart (`Scorecard.NeverStarted`).
  If it is wrong, every measure: A scenario that gives such an issue work that finishes favours a rule that starts more issues, and the scenario that gives it none disfavours that rule.
  If it is wrong, `done`: The issues done move with the scenario, which the output names and never calls a bound.
  The reading that would test it: Run the window under each scenario and read how far the measures move between them.

- **9.** A link or a child has the lifetime that its events give it.
  Evidence: Dispatch's events give each `blocked_by` link and each parent link a start and an end, which the reader keeps as the link's own span.
  If it is wrong, every measure: A lifetime merged over the window lengthens each wait on it, which favours a rule under which a wait gives its slot back.
  If it is wrong, `waits`: The waits on another issue are as long as the links the window holds.
  The reading that would test it: Read each link's events against the daemon's own wait lines of the same span.

- **10.** A slot that comes free is given out in the same pass.
  Evidence: In the record the time from a slot coming free to the next start was a median of 18 microseconds and at most 88 seconds.
  If it is wrong, every measure: Sound: a slower hand-out would lengthen every rule's waits for a slot alike.
  If it is wrong, `lineWait`: The waits in the admission line are shorter by the time a hand-out takes, under every rule.
  The reading that would test it: Read the time from each slot release to the next start in the daemon's admission lines (R9).

- **11.** A waiting issue costs no pod after the idle release.
  Evidence: On one recorded day 43 of 110 waiting issues with a pod had had no role turn for more than 10 minutes.
  If it is wrong, every measure: Doubtful: a rule that leaves more work waiting costs more pods than the run charges it.
  If it is wrong, `waitingPods`: Understated: a run takes a waiting issue's pod away ten minutes after its last role turn, the idle period every recorded release sets by default, and models none of the daemon's other holds of an idle pod, a delivery waiting, a pause hold whether or not a role owned it, a bundle that failed to save or restore, a session's background work, the image, the plugin contract, an update round and a turn in progress among them, so it charges fewer pod-hours than the daemon spent where such a hold kept a pod; the pod-hours of waiting issues are given apart from the slots for this reason.
  The reading that would test it: Read the pod of each waiting issue against its last role turn, over a day of the record.

- **12.** An issue that stops working at the window's end would not have finished.
  Evidence: A window's last facts are its own; the record shows no outcome of the work still under way at its end.
  If it is wrong, every measure: Reading the end of the window as a stop disfavours a rule that leaves more work under way at the end.
  If it is wrong, `done`: The work left at the end is given apart from the issues done for this reason.
  The reading that would test it: Read the window against the one after it, and see which of the issues left in flight finished there.

- **13.** An issue that reopens keeps its later work.
  Evidence: The record shows each reopen as an entry of its own, and the work after it as that entry's segments, which the reader keeps as a stage of the issue's work (`stagesOf`).
  If it is wrong, every measure: Dropping the later work understates the issues finished and the slots held under every rule.
  If it is wrong, `slotHours`: The slot-hours of a reopened issue are the hours of both of its runs.
  The reading that would test it: Read the work of each reopened issue of a window before and after its reopen.

- **14.** A child's filing moves with its parent's start.
  Evidence: A planner files its children inside its own work segment, which the reader holds as a mark of that segment (`mark.child`), so a rule that moves the parent's start moves the filing.
  Moving an existing historical issue under a parent changes its parent link, not its first arrival or its generations.
  If it is wrong, every measure: Children filed at their recorded times instead would favour a rule that starts parents later.
  If it is wrong, `done`: The issues done move with each child's own arrival in the line.
  The reading that would test it: Read the offset of each child's filing from its parent's start, over a window with many trees.

- **15.** Arrivals, priorities and ranks are the same under every rule.
  Evidence: A window's arrivals, priorities and ranks are Dispatch's own events, which no rule of the daemon writes.
  If it is wrong, every measure: Doubtful: agents asked for more P0 once P0 skipped the cap, so a rule that changes what P0 does may change the arrivals.
  If it is wrong, `urgent`: The wait of urgent work is read over the issues the record made urgent, and over no other.
  The reading that would test it: Read how many issues were filed at each priority before and after the release that let P0 start outside the cap.

- **16.** The tokens and the kills move with the work in flight at the rates fitted on the other windows.
  Modelled tokens follow the fitted rate per issue-minute, and kills arrive as a seeded Poisson process at the fitted rate per issue-hour.
  Evidence: On two recorded windows no model that read only the work in flight met a daily test of the tokens and the kills.
  If it is wrong, every measure: A signal modelled too low lets a rule that admits by signals start work the deployment could not have run.
  If it is wrong, `done`: The issues done are overstated under a signal rule whose signal is modelled too low.
  The reading that would test it: Read each signal's rate in each range of 20 issues in flight, over two windows whose work in flight differs.

- **17.** The merge queue's entries of other projects arrive as recorded, and its settings are those in force in the window.
  Evidence: The window holds each stay of another project's pull request in the queue at its recorded moments, and the queue's settings with the moment each came into force.
  If it is wrong, every measure: Another project's entries holding their recorded places charges every rule the same queue, so a rule that brings more of its own work to the queue is charged too little.
  If it is wrong, `queue`: The queue's waits are as long as the entries of other projects make them in the record.
  The reading that would test it: Read the share of each queue's entries that belong to other projects, over the window's own span.

- **18.** The base takes its recorded merges at their recorded times under every rule, and a head holds what the record shows it held.
  Evidence: The window holds each first-parent commit of the base branch with the moment GitHub merged it and each head of a pull request with the moment it was pushed, and the run reads each at the moment the work it stands for has reached (`window.Repository.BaseAt`, `window.PullRequest.HeadAt`).
  If it is wrong, every measure: Doubtful, and the direction is unknown: a rule that moves many merges of the project's own pull requests changes what the base holds at each moment, and the run does not.
  If it is wrong, `loops`: The rounds of the conflict loops are the ones the recorded base and the recorded heads make: a read is decided on the head it names, and two pull requests a rule puts in one queue or one merge window on the heads their work has reached (R2).
  If it is wrong, `queue`: The queue's waits hold the base's merges at their recorded moments, whichever of its own pull requests a rule brings to the queue.
  The reading that would test it: Read the moment each of a window's own merges entered the base against the moment the run's rule brings that pull request to the queue, over a window whose rules move many merges.

- **19.** The daemon's down spans happen at their recorded times, and no pass runs inside one or while a process of the daemon initializes, from its start to its first decision.
  Evidence: The log of a recorded window gives each boot and each stop of the daemon, and the reader holds the span between two of them as a down span (`window.Window.DownSpans`).
  A process decides nothing before its boot's reconcile, whose line that it holds roots for the Dispatch consumer the reader keeps (`window.Boot.Holding`): on each of the 38 boots of w1 and w3 that line came 124 to 381 seconds after the process started, and the first slot moved after it.
  A boot that lacks the line holds to its readiness line (`window.Boot.Started`), which the daemon writes once its boot steps are done, and a boot that lacks both holds nothing.
  If it is wrong, every measure: Sound for the record: work that arrives while the daemon is down or initializes waits for its first decision under every rule, so a run that passed then would start issues earlier than any daemon could.
  If it is wrong, `lineWait`: The waits in the admission line hold the down spans and the initializations of the record under every rule; where a boot lacks its holding line, the readiness line bounds the decision only from above, so those waits can be overstated.
  If it is wrong, `slotHours`: The slot of an issue that is done or leaves the workflow inside a down span or an initialization counts until the first pass after it, as the daemon held it.
  The reading that would test it: Read the daemon's boots and stops, and the first decision of each boot, against the first start and the first slot moved after each of them.

- **20.** A phase a wait stopped starts again from where it stopped, with what is left of its work.
  Evidence: The daemon's own rule stops the phase of an issue that waits on its children and brings it back at the step its return takes; the record holds the work before and after the wait as one segment with the wait inside it.
  If it is wrong, every measure: If the work started again from the beginning, a rule that stops a phase for a wait would be charged the work twice, which disfavours it.
  If it is wrong, `loops`: A stopped phase counts no round of a send-back loop, since no move takes the work back.
  The reading that would test it: Read the work segments that hold a wait on children, before and after the wait, over a window recorded under a rule that stops the phase.

- **21.** An issue with no priority of its own takes the priority Dispatch resolves for it, rebuilt from its ancestors' recorded events where Dispatch recorded none.
  Evidence: Dispatch began to record a resolved priority part way through the recorded windows; before that the reader walks each issue's parent chain, as Dispatch's own rule does (`window.ResolvedAt.Recorded`).
  If it is wrong, every measure: An issue counted at a priority it did not have starts outside the cap under a rule with the new P0 start, which favours that rule.
  If it is wrong, `urgent`: The wait of urgent work counts each such issue at the priority the walk gave it.
  If it is wrong, `priorityTaken`: The banded order of the line reads each such issue at that priority too.
  The reading that would test it: Read the resolved priorities Dispatch recorded against the ones the walk rebuilds, over a window recorded after Dispatch served them.

- **22.** A queue removal's cause is the one the reader's classifier gives from GitHub's REST facts, where GitHub's own reason is not in the window.
  Evidence: GitHub serves a removal's reason only over GraphQL, which is a read sent as a POST; the reader classifies each removal from the pull request's timeline and the window's merge group runs (`raw.ClassifyRemoval`).
  If it is wrong, every measure: A removal classified wrongly moves the cost of the queue between the causes, and none of it to or from any other measure.
  If it is wrong, `queue`: The removals by cause are the classifier's, and the output counts how many of them it named.
  The reading that would test it: Read the classifier's cause for each removal against GitHub's own reason, read once outside the collection.

- **23.** A merge queue's settings are the ones its ruleset history gives, or those read at the collection where the history is refused.
  Evidence: GitHub refuses a ruleset's history to the review App's token, so a window whose history could not be read names its settings as taken, with the largest number of the queue's group runs in progress at once beside them.
  If it is wrong, every measure: Settings read later than the window move the queue's group size and build limit, which moves the queue's waits under every rule alike.
  If it is wrong, `queue`: The queue's waits and rebuilt groups rest on the settings the window names.
  The reading that would test it: Read the ruleset history of the window's span against the settings read at the collection.

- **24.** Two heads whose path sets share no path merge clean.
  Evidence: The collection reads the paths each head changes, and git's own merge of two heads that change no path in common has nothing to conflict over.
  If it is wrong, every measure: A conflict between two heads that share no path would be missed, which favours a rule that brings more heads to one queue at once.
  If it is wrong, `loops`: The rounds of the conflict loops are understated by each such conflict.
  The reading that would test it: Read git's merge of each pair of heads of one queue that share no path, over a window's own pairs.

- **25.** A pull request's checks are its Actions runs, and no check outside Actions holds its merge.
  Evidence: The collection reads each pull request's checks from the repository's Actions runs of its head, and the recorded windows' repositories run their required checks there.
  If it is wrong, every measure: A required check outside Actions would hold a merge that the run lets through, which favours every rule alike.
  If it is wrong, `queue`: The queue's waits hold only the Actions runs of each group.
  The reading that would test it: Read the required checks of the base branch's rules against the Actions runs the window holds.

- **26.** A base commit enters the base branch at GitHub's merge time, which is the moment a head read after it meets it.
  Evidence: The collection reads each first-parent commit of the base branch with the moment GitHub merged it, which is the only moment the record gives for a commit entering the base.
  If it is wrong, every measure: A commit read into the base late makes a conflict with it late, which moves the conflict loops of every rule alike.
  If it is wrong, `loops`: The rounds of the conflict loops move with the moment each base commit lands.
  The reading that would test it: Read each base commit's merge time against the first read of a head that meets it.

- **27.** A work segment the window's edge cuts is unfinished there, and its length is the part of it the window holds.
  Evidence: A window's collection ends at its own reach, so a segment that runs past the end has no end in the record (`window.WorkSegment.End`).
  If it is wrong, every measure: A cut segment is shorter than the work was, which understates the work of every rule alike at the window's edges.
  If it is wrong, `done`: An issue whose last segment the edge cuts is counted as work left and not as done.
  The reading that would test it: Read the length of the segments cut at a window's edge against the same work in the window beside it.

- **28.** A base commit whose paths share none of a head's merges clean with it.
  Evidence: The collection merges a head with each commit of its chain that changes a path the head changes and reads the paths of the rest, and git's own merge of two sides that change no path in common has nothing to conflict over; git conflicts all the same where the base commit adds `p/x` and the head adds the file `p`, which share no path.
  If it is wrong, every measure: A conflict of a path one side adds as a file and the other as a directory is one no run answers, so git's answers can only understate the conflicts, which favours a rule that lets a head wait longer for its base.
  If it is wrong, `loops`: The rounds of the conflict loops are understated by each such conflict.
  The reading that would test it: Read git's merge of each head with the commits of its chain that share none of its paths, over a window's own heads.

- **29.** A worker is in a turn of a work segment where the segment's own turns put it: the part of a turn outside every segment of its issue runs in none, a segment the slowdown factor stretches keeps each turn at the same share of its length, and a segment of a conflict loop a decision adds is in a turn from its start to its end.
  Evidence: Of the slot-hours a recorded window shows with a worker in a turn, 0.5 of 10,279 in w1, 34 of 7,348 in w2 and none in w3 fall outside every work segment of their issue, and 684 of the 98,080 turns of w1 cross a segment's edge; a conflict loop holds the lengths of its segments and not their turns (`ConflictLoop`).
  If it is wrong, every measure: A turn the run leaves out, or one it adds in a loop's segment, moves the time in a turn of every rule alike, and the time in flight of none.
  If it is wrong, `slotHours`: `slotHours.inTurn` is understated, and `slotHours.noTurn` overstated, by the slot-hours of the turns outside a segment, and overstated by the time no worker is in a turn of a conflict loop's segments.
  The reading that would test it: Read the slot-hours in a turn of each issue inside and outside its work segments, and the hours in a turn of the segments of the record's own conflict loops, over a window.

- **30.** A send-back a run draws from the models moves the work back to a phase the fitted moves of its cause give, and the issue then works each phase of its own forward work from there up to the phase it left, each segment drawing its own length, turns and send-back, for at most 32 rounds a stretch of work.
  Evidence: In w1, 751 of the 761 rounds of a failed test were one segment of implementing before testing again, and 587 of the 855 rounds of a review that asked for changes were implementing and testing before reviewing again; most of the rest walk the same phases with a further send-back inside them, and the most send-backs one issue took in one window's span, a conflict's left out, is 29, in w2.
  If it is wrong, every measure: A round of another shape moves the rework each send-back adds alike under every rule, which only a forecast's error shows.
  If it is wrong, `loops`: The rounds and hours of the send-back loops are the drawn rounds': a walk shorter than the record's understates their hours, and the bound understates the rounds of models whose chance of a send-back is near one.
  The reading that would test it: Read the phases each send-back round of a window walks, by its cause and the phase it left, against the issue's own forward work, and the most rounds one stretch of work took.

- **31.** Another project's entry in a merge queue holds one of the queue's build slots while a group of its pull request that the record shows runs, and for its whole stay where the record shows no group of it; in a forecast, it holds one from its entry for the run of one group the models give.
  Evidence: GitHub's queue holds a build slot for an entry while its group builds, not while it waits, and its build limit counts every group it builds, whatever project the entry is of.
  Of the 1,253 stays of other projects' pull requests that entered a merge queue in w1's span, 1,202 hold a group of their pull request that the record shows building in the stay, and the 51 that hold none stood 97 hours in their queues (`window.Repository.MergeGroups`).
  If it is wrong, every measure: Where the record holds no group, the slot is held longer than GitHub held it, which holds back this project's groups under every rule and disfavours most a rule that brings more of its own work to the queue at once.
  If it is wrong, `queue`: This project's queue waits run long, to its merges and to its removals, by the time such a stay holds a slot GitHub did not hold.
  If it is wrong, `done`: An issue whose merge waits on such a slot is done later, so the issues done are understated.
  The reading that would test it: Read GitHub's own group runs for each stay of another project's pull request that the window holds no group of, against the time that stay stood in the queue.

- **32.** A pause of the project holds every pass at its recorded time under every rule, with each start and each slot release the pass would make, the resume runs one pass of its own, and a piece of work under way keeps its recorded length through the pause.
  Evidence: The log of a recorded window gives each pause of the project and its resume (`window.Window.Pauses`); while one stands, the daemon's pass promotes nothing and gives back no slot, and each worker is stopped once its turn under way ends.
  A recorded work segment runs by the wall clock from one phase move to the next, so the part of a pause that falls inside it is already in its length.
  If it is wrong, every measure: The run models neither the stop of each worker at a pause nor the pacing of the launches at its resume, so work a rule moves into a pause is too short, by the part of the pause it would have waited, and work a rule moves out of one is too long, by the part of the pause its recorded length holds.
  If it is wrong, `lineWait`: The waits in the admission line hold the pauses of the record under every rule.
  If it is wrong, `slotHours`: The slot of an issue that is done or leaves the workflow inside a pause counts until the first pass after the resume, as the daemon held it.
  If it is wrong, `done`: An issue whose work a rule moves into a pause is done too early, and one whose work it moves out of a pause too late.
  The reading that would test it: Read the work segments that hold a pause against the same phase's segments that hold none, and the first start after each resume, over a window with pauses.

- **33.** Under a rule that binds a slot past the review, the binding of an issue's slot to the approval of its head ends only at a fact the window records: the merge, a leave, a pull request of another number and a new generation; and a parent is held before its merge and its retro only for a child of it that stood open when its last step passed.
  Evidence: The daemon also ends the binding at a plan version that changes or removes the bound task and at a stop of that task (workflow's plan_given.go and plan_stop.go), and holds a parent for a root of another tree resting on its approval (workflow's acceptanceHeld).
  A window records none of the three.
  A window recorded under a binding rule also holds no binding or owed-start state: its slotless waiting work past review is conservatively counted as waiting for a slot, not assumed unbound.
  This conservative binding reading applies only where no other recorded fact, such as a stopped tree, proves an exemption.
  If it is wrong, every measure: An issue whose binding the daemon would have ended, or whose hold the run does not see, keeps its slot past its review in the run, which holds back the work behind it and disfavours a rule that keeps a slot past the review.
  If it is wrong, `pastReview`: The issues past their review that hold a slot are overstated, and those that hold none understated, by each such issue.
  If it is wrong, `slotHours`: Slot-hours are overstated by the time each such issue keeps its slot past its review.
  If it is wrong, `priorityTaken`: Unknown recorded binding state can overstate slot demand and priority-taken pairs by counting work that needed no slot.
  If it is wrong, `waitingPods`: Unknown recorded binding state can overstate waiting-pod hours; `r3.unknownBindingIssueHours` gives the affected issue-hours over the scorecard's span, with its first day apart.
  This exposure is zero for w1, w2 and w3 because their rules bind no slot to an approval, not because they all release at review.
  The reading that would test it: Read the daemon's own lines of each binding it ended and each parent it held before its retro, over a window collected while the daemon binds a slot past the review, against the facts the window records at those moments.

- **34.** An opaque caller's admission rule, or an unknown recorded rule, leaves every slotless waiting issue conservatively counted as waiting for a slot.
  Evidence: A caller's `AdmissionRule` exposes its decisions but not the phase, binding and ready-mark conditions that prove a slot exemption; an unregistered recorded rule exposes none of them.
  If it is wrong, every measure: This changes no work or slot ownership; it changes only the reading of demand where the rule cannot prove an exemption.
  If it is wrong, `priorityTaken`: Slot demand and priority-taken pairs can run high by including work whose rule requires no slot.
  If it is wrong, `waitingPods`: Waiting-pod hours can run high by including the pods of such work.
  The reading that would test it: Compare each slotless waiting stint with the caller's own slot requirement, including its phase, binding and ready state.

- **35.** A merge-forward conflict adds rework in the same phase and opens no backward send-back round.
  Evidence: w3 records eight conflict returns, four on its first day.
  Each is an explicit backward move from merging to implementing, with trigger `backward` and cause `conflict`.
  These returns are not the forward-merge operation itself.
  If it is wrong, every measure: If a failed forward merge causes an explicit backward return, modeling only same-phase rework favours a merge-forward rule.
  If it is wrong, `loops`: Conflict rounds and loop-hours are understated by each explicit backward return the same-phase model omits, even when it charges rework.
  If it is wrong, `done`: Completions can be overstated if an omitted return adds work beyond the same-phase rework.
  The reading that would test it: Read every explicit backward conflict return separately from forward-merge attempts.
  Compare conflict rounds, loop-hours and completions under the recorded rule and held-out forecasts.

- **36.** Under the recorded merge rule, the project's own pull requests keep their recorded queue exits and outcomes.
  If an entry occurs after its recorded exit, it leaves at entry instead.
  A stay without a recorded exit never leaves.
  Evidence: For an ended recorded stay, `recordedMergeRule.Step` uses `max(RecordedExited, Entered)`.
  The entry keeps its recorded merge or removal outcome and cause.
  For the project's own stays, `run.readQueues` moves entries placed by issue work with that work.
  Entries already standing at the window's start keep their recorded entry times.
  Other projects' entries also keep their recorded times.
  With `Options.Lengths`, `run.drawStay` replaces the recorded exit with a sampled duration anchored to the run's entry.
  That route does not use fixed calendar exits.
  The record supplies entry and exit times and outcomes (`window.QueueStay`).
  It does not show what the exit would be after moving an entry.
  If it is wrong, every measure: For stays with recorded exits, compare fixed calendar exits with preserving each stay's recorded duration.
  Earlier entry lengthens the queue wait.
  Later entry shortens it, to zero when entry reaches or passes the recorded exit.
  Effects on other measures depend on which work and slot releases wait for the queue exit.
  If it is wrong, `queue`: Compare each stay with preserving its recorded duration.
  For stays with recorded exits, earlier entry overstates the wait by the entry's shift.
  Later entry understates it by that shift, capped at the recorded duration.
  If it is wrong, `pastReview`: If a queue exit holds work past review, earlier entry can extend that period relative to preserving the recorded duration.
  Later entry can shorten it.
  The affected issue can hold a slot or have none.
  Other work can outlast the queue stay, so aggregate counts need not move.
  If it is wrong, `slotHours`: If a queue exit holds completion, earlier entry can add in-flight hours relative to preserving the recorded duration.
  Later entry can remove them.
  Slot-hours change only where the issue holds a slot during the affected period.
  Other work can outlast the queue stay, so aggregate totals need not move.
  If it is wrong, `done`: If completion waits for a queue exit, fixed calendar exits can change which issues finish within the window.
  Later entry can count a completion whose recorded duration would have extended beyond the window.
  Earlier entry cannot finish that stay before its recorded exit.
  Other work can still prevent completion.
  The reading that would test it: For each moved own entry, compare the fixed calendar exit with entry plus the recorded duration.
  Read that pull request's merge-group and check timings.
  Check whether those events would move with entry or still wait on another entry.
  Separate queue-limited completions from issues held by later work.
  Compare their past-review, in-flight and queue hours under both exit conventions.
