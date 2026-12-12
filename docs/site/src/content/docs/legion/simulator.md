---
title: The simulator
description: legion-sim, the dev tool that runs a recorded window of a project's work again under admission, merge and priority rules picked by name, with how to collect a window, how to build it, export its recorded facts, and score, run, fit and forecast it, what each measure means, and what each run assumes.
sidebar:
  order: 7
---

`legion-sim` runs a recorded window of a Legion project's work again on a simulated clock, under one admission rule, one merge rule and one priority rule that you pick by name.
It is how a rule change is measured on the record before it runs live.

This page is for the person who collects a window and runs it: it gives every step as a command, says what each measure of a run means, and lists what each run assumes.

## What it is, and what it is not

`legion-sim` is a development tool of its own.
It is not a command of the `legion` CLI, and the CLI neither holds it nor imports it.

A run changes no recorded input.
It starts no agent, runs no daemon, opens no database and reaches no network.
It reads one window file and keeps simulated state in memory.
The optional `recorded-window` observer with `--git` also reads captured local clones through Git and removes its own scratch when the run ends.
The one part that reads a network is the collection: it sends GET, plus POST of a query to GitHub's `/graphql`.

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
Seven steps make one window.
Five gather what the tool reads and give each read its token, and the last two run the tool.

The export and fetch stand outside the tool: reading Cloud Logging sends a POST, and a git fetch sends `POST …/git-upload-pack`.
`legion-sim collect` sends GET, plus POST of a query to GitHub's `/graphql`.
It refuses a GraphQL document containing a mutation or subscription before sending any request.
Every git command it runs reads a local clone with no transport at all (`protocol.allow=never`, `GIT_NO_LAZY_FETCH=1`).
Collect private repositories in the pod, never in a shared build Job.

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

Rules, reviewer grants and the owner audit log need a separate admin read token for each owner.
The pod's `agent-secrets GITHUB_ADMIN_READ --target '<owner>'` supplies it in `GITHUB_ADMIN_READ`, just as `GITHUB_READ` supplies the ordinary read token above.
Add a nested script level for each admin token and pass its environment variable with repeatable `--github-admin-token-env '<owner>=<VARIABLE>'` flags.
For one owner, the innermost levels can be the two scripts below.
The first replaces `scripts/tokens-inner.sh`: it runs inside the last `agent-secrets GITHUB_READ` run, keeps that read token under its own variable, and runs the command inside the admin token's run:

```sh
#!/bin/sh
# This level replaces tokens-inner.sh and runs inside agent-secrets GITHUB_READ --target '<owner>'.
bin=$1; shift
GH_READ=$GITHUB_READ; export GH_READ; unset GITHUB_READ
exec agent-secrets GITHUB_ADMIN_READ --target '<owner>' --wait 120s \
  --reason 'read grants, rules and audit history for the recorded window' -- \
  sh "$(dirname "$0")/admin-inner.sh" "$bin" "$@"
```

`scripts/admin-inner.sh` preserves the admin token under its own variable and invokes the command.
It invokes the command in place of `tokens-inner.sh`, so it carries every owner's `--github-token-env` flag that `tokens-inner.sh` carried, not only this owner's:

```sh
#!/bin/sh
bin=$1; shift
GH_ADMIN=$GITHUB_ADMIN_READ; export GH_ADMIN; unset GITHUB_ADMIN_READ
exec "$bin" "$@" --github-token-env '<owner>=GH_READ' \
  --github-admin-token-env '<owner>=GH_ADMIN'
```

No token is an argument or printed.
An owner without an admin flag gets no admin request.
The manifest names `required-checks`, `reviewer-permission` and `audit` unread with the reason `no admin grant`.
An admin grant may be added on resume.
A resume cannot remove an owner whose admin grant the directory already used.

### 3. Clone each repository the window's pull requests live in

The collection reads git from local bare clones, one for each repository, and fetches nothing itself.
Which repositories those are comes from the window, not from a list made by hand: ask the tool first.
It takes the window's own flags, reads Dispatch and GitHub, and writes nothing:

```sh
sh scripts/tokens-outer.sh "$TMPDIR/legion-sim" 'read what a recorded window needs of git' collect git-wants \
  --project '<PROJECT>' --from 2026-11-21T19:26:24Z --to 2026-11-25T06:01:15Z --before 168h --after 5h \
  --tick-interval 1h --collector "$(git -C '<the legion checkout>' rev-parse HEAD)" \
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
The collection does not read removal reasons; it classifies each removal from the pull request's timeline and the window's merge group runs (assumption 22).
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
  --github-rate 2 --skip-repository '<owner>/<a repository to read nothing of>' \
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

- `--skip-repository` reads nothing of a repository, which is how a window skips one whose history is huge and whose pull requests the project never queued.

- `--merges none` has the git phase make no merge at all, for a window wanted before the hours of its merges are; the default, `--merges all`, makes each of them.
  `--merges <N>`, a whole number of at least 1, makes at most N of each head's merges with the base commits of its chain, for a window whose merges would take longer than its readers can wait.
  What each of those collections writes, and the `--resume` that makes the merges it left, is below.

The collection prints what it read and wrote: the files, the lines, the issues, the repositories, the pull requests, the heads, the verdicts, the pairs it merged, every input the window lacks, and the reads it sent each system.
It takes hours on a window of several days, mostly waiting on GitHub's quota.

Most of those reads are the walk of each base branch the window's pull requests and merge groups stand on.
The collection lists the branch's commits from the tip it has now back to a day before the inputs' reach, walks that listing from first parent to first parent, and reads the pull request GitHub records the merge of each commit as: the pull request the commit's squash suffix names, else the pull requests GitHub lists of the commit.
The walk ends a day past the end of the window's inputs, `--to` plus `--after`: the collection reads the pull request of no commit the branch took after that, since GitHub cannot record its merge inside the window, and the merges the collection writes end at the inputs' end.
That bound limits the reads of each commit alone: the listing still runs to the branch's current tip, and the collection drops the commits past the bound only once it has read every page of it, so the listing grows with the time since the window, and a window collected a month after its end lists a month more of each branch than one collected the day after.

#### GitHub budget

The collection counts its own REST core requests, REST audit-log requests and GraphQL points separately for each token.
REST answers supply `X-RateLimit-Resource`, `X-RateLimit-Limit` and `X-RateLimit-Reset`; GraphQL answers supply `rateLimit { cost remaining resetAt limit }`.
The summary prints each kind, resource, grant, request count and reset-window spending.
The half-budget is fixed: there is no flag to raise it.
With a limit of 100, the collection stops before its 51st unit in that reset window.
Before the first GraphQL batch, a counted `query { rateLimit { limit cost remaining resetAt } }` probe learns the limit and reset.
REST learns them from the first answer's headers; that first request is allowed when no limit is known.
The GraphQL preflight bound is GitHub's connection formula, `ceil(requests / 100)`, at least 1 and never less than the largest cost already reported for that token.
A pull-request facts query counts `1 + aliases + extra connections` requests: it has at most 20 aliases with one `first:100` connection each, so its formula bound is 1 point.
A head-results query counts `1 + 21 × aliases` requests: each alias has one `checkSuites(first:20)` connection and a `checkRuns(first:100)` connection in each of its 20 suites.
So its bound is 1 point for 1 alias, 3 for 10 and 4 for the 15 of a full batch, where GitHub charged 1, 2 and 3.
After every answer the collector charges the reported cost in full.
A cost above the preflight bound stops with `BudgetStop`, naming the bound, reported cost and query, even if the half-limit has not been reached.
The operator must review that surprise before continuing.
Once a limit is known, even a first request is refused if one unit would exceed its half, including tiny test limits.

A budget stop reports the kind, spending so far, next request's units, hourly limit and reset time, and exits with status 3.
It writes no completion manifest and preserves every finished raw file.
`collect-budget.json` keeps the counts of an interrupted collection without any token.
Resuming in the same reset window cannot bypass the stop.
Resume after the reported reset with the same output directory; the new reset window starts a new count.
A resume keeps every finished file with the moment it was read: a rules or grants snapshot keeps its `readAt`, and the audit log is read up to the latest snapshot's read time.
Every other recorded file holds GitHub's answers alone, so a resume given the answers an uninterrupted collection was given writes its bytes.
The queue settings are read again on every resume, and their file keeps the ruleset history's refusal whole, rate-limit headers among them.
The ordinary server-limit waits, pacing and reserve still apply, but the half-budget stop comes first.
The collector removes its budget record when collection finishes.

#### Recorded-fact reads

For each repository, after the walks of its base branches and its queue settings, the collector also lists all pull requests in descending `updated_at` order, 100 a page.
It stops paging when an update predates `--from`, and keeps pull requests created no later than `--to`.
It preserves any pull request file already read, then reads the timelines of additional pull requests.
Only recorded facts are read of these additional pull requests: the branches walked, the merges of the git phase and `git-wants` rest on the window's own pull requests alone.
A resume reads the listing again at the same place, so the reads before it stay in the order an uninterrupted collection sent them.
Pull-request facts use aliased GraphQL batches of at most 20.
Each selected timeline is paged on `hasNextPage` alone: `totalCount` counts unselected events too, and a final cursor can be non-null.
An `errors` member or absent `data` is a named failure, not a partial success.
Only an error naming a null pull-request alias can leave other aliases readable.
A GraphQL answer whose errors name GitHub's rate limit is waited out and sent again, as a refused REST read is: to the reset its `rateLimit` names where its points are spent, else by `Retry-After` or the growing wait.

The collector reads the check runs and commit statuses of each head the window's inputs reach: each commit and force push of a pull request's timeline or GraphQL facts placed before `--to` plus `--after`, the head the pull request stands on now unless they place it only at or after that end, and each head a read of a merge state names.
The window places each head where the timeline and the facts place it, so it holds no moment before the end on a head they place only at or after the end; a commit they place with no time counts as one before the end.
It asks GraphQL for 15 heads a query, each under an alias of its own: the commit's `status`, which is null where the commit has no status at all, and its `checkSuites(first:20)`, each with its App and its `checkRuns(first:100, filterBy:{checkType:ALL})`.
`checkType:ALL`, like REST's `filter=all`, keeps every attempt of each name, where the default keeps only the latest and drops earlier attempts.
A head whose answer holds every check run, with no next page of its suites or of any suite's runs and an App named for each suite that has runs, gets one REST-shaped page of them, ordered by id.
A head whose `status` is null gets `[]`, an empty read of its statuses.
Each other result is read over REST, every page: the check runs of a head whose suites or runs go on past their page or whose suite of runs names no App, the statuses of a head that has a status, so that each status keeps its creation time, and both of a head the answer gives no commit of or names an error of.
A query GitHub refuses, or answers with no data or with an error that names no alias of it, has every result of its heads read over REST.
A budget stop, a refused grant and every other error that ends the collection end it there too.
Check runs read over REST use `filter=all`.
An empty list is a completed read.
A failed head names the repository, pull requests and SHA; collection continues with other heads.
The manifest records completed kinds and each unread subject, so a missing file cannot become a clean head.

With the admin grant, the collector reads applicable repository and organization rulesets, classic protection for every known base, direct collaborators, teams and their parent chains and members, organization base permission and role-filtered members, and App installations.
It reads every ruleset of the listing by its id, a tag ruleset too.
A ruleset GitHub answers with a 200 that is no JSON object is a refusal of the snapshot, as one GitHub refuses is.
Every failed component keeps its refusal in its snapshot, and `raw.json.unread` names it as well: a ruleset or the listing as `required-checks` of the repository, a branch's protection as `required-checks` of that branch, and a grant piece as `reviewer-permission` of the repository, each with the reason `refused`.
A classic-protection 404 whose body states `Branch not protected` writes `none:true`, known absence.
Any other 404 or non-2xx refusal, and a 200 answer that names no `required_status_checks`, writes `refusal` and remains unread: that 404 is the one answer observed to say a branch requires no context.
After the snapshots, the collector reads all six owner audit families, oldest first, following every `Link` page to the last and excluding the documented noise actions with negated qualifiers.
It keeps the entries from the window's start through the latest snapshot's read time; an entry after it is left out, and the pages after it are read all the same.
It retains only reconstruction fields, not actor, request or token metadata.
A family GitHub refuses is named as an `audit` unread of the owner, no audit file is written, and every repository of the owner names `required-checks` and `reviewer-permission` unread for it, so a resume reads the log again.
A resume given an owner's admin grant that the earlier collection lacked reads these inputs and no longer names them unread for want of the grant.
The global Dispatch event log also discovers issues in other projects whose external links name pull requests of the run's repositories.
Those issues use the existing events reader and ancestor walk.


#### Resume a collection that stopped

A collection of several days takes hours, and a run that long meets things that end it: a read token whose grant ends, a pod that goes away, a machine that reboots.
Run the same command again with `--resume` added, and the same `--out`:

```sh
sh scripts/tokens-outer.sh "$TMPDIR/legion-sim" 'resume a recorded window for the simulator' collect \
  --resume --out raw/w1 \
  ... every other flag of the run that stopped, unchanged ...
```

The collection reuses every file the run before it left whole, and sends no request for what one of them holds: pull requests, timelines, GraphQL facts, check runs, statuses, rules, grants, audit logs, Actions runs, issue details and events, gathered lines, and each repository's git readings and pair verdicts.
It repeats the pull-request discovery listing, but does not fetch already-written pull requests again.
It takes the answers of its walk of the base branches from `collect-walk.jsonl`, which the run before it wrote each of them into as it read it, so a resumed walk sends no request for a commit that run had placed, and it walks no branch at all of a repository whose `merges/<owner>__<repo>.jsonl` it holds whole.
It takes the first issue listing and project-log discovery keys from `collect-issues.jsonl`, with each issue's first-read `parent` and `blocked_by` links, including links changed after the events' cutoff.
The collector writes that metadata before the dependent events file becomes reusable, and keeps it after the collection finishes; it is no input of the simulated window.
Each first whole issue-detail response is also a manifest-checked input at `issues/<KEY>.json`.
Only its immutable `created_at` enters the window, as optional `Issue.Created`.
Current detail status, rank and links do not replace historical event courses.
A resume sends neither a detail request nor an events request for an issue whose events file it reuses.
If the event read or its file publication was interrupted, the resume uses the retained first detail and its original discovery links without another detail request.
Completed missing and zero-event outcomes may be read again for discovery, but a later response never replaces retained creation metadata.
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
An unfinished older directory is refused before remote requests or file changes when retained events lack their saved discovery links or a retained successful outcome or event input lacks its first whole issue detail.
Cutoff events and later detail reads cannot reconstruct those first-read facts.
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
For Dispatch, a finished directory's `raw.json.Files` inventory proves the completed events and issue-detail inputs, which the resume reuses and verifies against their recorded digests.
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
Optional recorded-fact inputs also supply draft, named-base and native-stack courses, exact force-push before and after commits, per-head check runs and commit statuses.
`build` reconstructs reviewer permission and required contexts from collection-time snapshots by undoing later audit events with `internal/sim/recon`.
A pull request's linked Dispatch issue can be in any project whose `events/<KEY>.jsonl` is present.
Its `linkedIssue` names that issue, and the window retains its priority, resolved-priority and rank courses.
The existing `issue` member continues to identify work of the window's own project.
An unlinked pull request keeps `otherProject`; a read link to another project no longer means its issue and rank are unknown.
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
A repository may hold `completeReads`: each moment at which a read of its merge queue and approvals began that completed in full, in time order, the read clock of the merge window's R8.
The field is optional, and no collection writes it yet, so a collected window holds none and every reader names that clock unknown.
Every command that reads a window refuses complete reads out of time order or holding the zero time, naming the repository and the place.
The same reader refuses new courses with zero event times or steps out of time order, invalid recorded intervals, overlapping permission spans of one login, and unread spans with no reason.
It does not order a check run's start before its completion: GitHub can return the reverse for a skipped run.
`feed`, `run`, `score` and `forecast` take `--sha256`, which refuses a file that is not the one you mean.

## Recorded facts and their limits

The raw layout remains format 1, and the built window remains format 3.
All new window members are optional.
Old raw directories build without the new facts, and old committed windows read without regeneration.
The presence of a `RecordedFacts` entry distinguishes “collected, nothing happened” from “not collected”.
The collector must name both the completed interval and each failed subject; a coverage claim never substitutes for a missing file.
These are raw-reader contracts, not a claim that every collector or consumer already supplies or uses every kind.

An issue's optional `blockedByReads` course records `{from,read}` steps for knowledge of its complete dependency set; `blockedBy` still holds the half-open link lifetimes.
An explicit `blocked_by` array in an issue event, including `[]`, establishes a complete set from that event's recorded moment; omitted or `null` makes it unread until another explicit array.
The event's `changed` list is not a presence list, and current issue details supply no historical links.
Before the course begins, the set is unknown; without a course, legacy windows keep a missing or `null` `blockedBy` unknown and an explicit array known.

### Optional raw inputs

Every input below is listed by its relative path and SHA-256 in `raw.json.files`, like the older inputs.
`packages/daemon/internal/sim/raw/recorded.go` documents the exact JSON wrappers, including the complete GraphQL node selections, so a collector need not infer a shape from a window file.

| Raw path | Contents and window destination |
|---|---|
| `prfacts/<owner>__<repo>/<number>.json` | One extracted GraphQL `pullRequest` selection, selected timeline nodes oldest first, final `pageInfo`, `complete`, and current reads of historical stack numbers; becomes `headRef`, `drafts`, `bases`, `stacks`, and force-push `heads[].before` |
| `checks/<owner>__<repo>/<sha>.jsonl` | One REST-shaped `{total_count,check_runs:[...]}` page per line, either each page REST gave or one page of every run GraphQL gave whole; becomes that head's `checkRuns`, with name, id, App id and slug, status, conclusion, start and completion |
| `statuses/<owner>__<repo>/<sha>.jsonl` | One REST status-array page per line; becomes that head's `statuses`, dated by `created_at`; `[]` is a successful empty read |
| `rules/<owner>__<repo>.json` | `readAt`, repository id, default branch, full applicable repository and organization rulesets, and classic protection or its absence or refusal for each branch; supplies `requiredChecks` through reconstruction |
| `grants/<owner>__<repo>.json` | `readAt`, direct collaborators, repository teams and parent chains with members, organization base permission and role-filtered members, and App installations with permissions and selection; supplies reviewer `permissions` through reconstruction |
| `audit/<owner>.jsonl` | Retained audit objects oldest first, one per line, with millisecond `@timestamp`, action and reconstruction fields; JSON-valued fields can be JSON text inside strings |

`raw.json.recorded` is a list of `{repo,kind,from,to}` or `{owner,kind,from,to}` intervals.
The eight fact kinds are `draft`, `head`, `base`, `stack`, `checks`, `statuses`, `required-checks` and `reviewer-permission`.
An owner's audit coverage uses `{owner,kind:"audit",from,to,families:[...]}`.
Permission reconstruction needs the `repo`, `team`, `org` and `integration_installation` families through the grants' `readAt`.
Required-context reconstruction needs `repository_ruleset` and `protected_branch` through the rules' `readAt`.
An empty audit file with every needed family covered is different from an absent audit file.
A missing family or an interval ending before the snapshot leaves the reconstruction unread.

`raw.json.unread` can scope a failed read with `repo` or `owner`, `kind`, `subject`, `from`, `to` and `reason`, with optional `detail`.
Subjects are `#<number>`, a head SHA, a branch or a reviewer login.
The builder maps head failures onto the intervals in which each pull request stood on that head.
An unplaced failed head remains a repository-scoped unread fact whose reason names its SHA.
It stores scoped failures as repository `unreadSpans`, with their reasons, rather than treating an empty response as success.
Zero unread endpoints extend to the corresponding end of the window; explicit unread and permission intervals are half-open.
Recorded coverage includes its end moment.
Every page retains the raw reader's 32 MiB line bound, and malformed files name their path and line.

### Reconstruction inferences

- **Drafts.**
  The initial state at creation is the inverse of the first draft event: ready before `ConvertToDraftEvent`, draft before `ReadyForReviewEvent`.
  With no event, the builder uses the collected `isDraft`.
  This requires a complete selected timeline; partial paging supplies no clean initial course.

- **Bases.**
  The initial base is the first `BaseRefChangedEvent.previousRefName`, or the collected base when there is no change.
  Each event supplies its `currentRefName` from that moment.
  The old `baseChanges` times remain available.

- **Native stacks.**
  A first addition implies prior nonmembership; a first removal implies prior membership of the stack it names.
  With no membership event, the current stack selection supplies the state.
  The collector reads `stack { number baseRefName }` on every pull request and reuses a trunk observed for the same stack number elsewhere in that repository's reads.
  There is no observed lookup by historical stack number.
  A stack number with no observed trunk is recorded with its refusal and remains unread, not placed on a guessed trunk.
  Applying that trunk to past membership assumes that the stack's trunk did not change.
  A missing or refused trunk remains `""`, meaning “not placed”, and its membership interval is named unread.
  Number zero means the pull request was not in a native stack.

- **Heads and branch names.**
  GraphQL force-push events supply exact event times and before and after commits, including a later return to an earlier commit.
  An ordinary REST commit's committer time still only estimates when it was pushed.
  `headRef` is the branch name read at collection, not a reconstructed rename history.
  Using it at earlier moments assumes the head branch name did not change.

- **Checks and statuses.**
  A collected check run supplies its conclusion only from `completed_at`, even when a skipped run's `started_at` is later.
  Between a known start and completion, the lookup infers that the run was in progress and withholds its future conclusion.
  A queued run with no start has no known historical queue-entry time and is not backdated.
  A commit status becomes available at its `created_at`, never at an unrelated later update.
  The files are keyed by head, so a successful read of one head supplies no result for another.

- **Required contexts.**
  The reconstruction starts with every read ruleset and the branch's classic protection, then undoes later audit changes.
  It uses the default branch and repository id read at collection when evaluating historical conditions.
  Applying `~DEFAULT_BRANCH` through the week therefore assumes that default branch name did not change.
  Only branch-target rulesets with enforcement `active` or `enabled` require contexts; `evaluate`, `disabled` and tag-target rulesets do not.
  A classic-protection 404 whose body states `Branch not protected` writes `none:true`, known absence, while any other 404 or non-2xx refusal writes `refusal`, unread.
  A refused organization ruleset read is unread applicability, not proof of no organization rules.
  Ref matching supports literal full refs, `~ALL`, `~DEFAULT_BRANCH`, `*` within one path component and `**` across slashes, including zero directories for a whole `**/` component.
  Character classes, `?`, braces, escapes and unknown `~` tokens are unsupported and make applicability unread rather than a guessed mismatch.
  A change with no reversible old value leaves the branch unread from that event back to the week start.

- **Reviewer permission.**
  The reconstruction considers every reviewer named by the repository's recorded reviews, from the manifest's week start through the grants' `readAt`.
  Effective permission is the maximum direct, organization and inherited-team grant; an organization owner has admin.
  An App bot needs a readable installation that reaches the repository with `contents:write`.
  A selected installation's repository reach is not inferred from its listing; a matching audit entry must establish it.
  Applying the current grants to earlier moments assumes that every later relevant grant change is covered by the completed audit families and can be undone.
  A missing old value, an unknown relevant action or an unplaceable grant leaves the affected reviewer unread, never “none”.
  That failure names the reviewer and interval independently of other reviewers' readable permissions.

- **Issue links.**
  External links and `legion/<KEY>` head refs bind only issues the raw directory actually read, in any project.
  When several read issues claim a pull request, the existing window-project claim takes precedence.
  The binding is not a new historical issue-link course; the linked issue's priority and rank retain their own event times.
  A missing priority ancestor of a linked issue in another project is named just as one of the window project's issues is.

## Export chronological recorded facts

`legion-sim feed` reads a format-3 window without a store, network request, git command or simulation.
It makes no readiness, ranking, conflict, queue-order or capacity decision.
A successful export is not a replay, proof, completeness check or evaluator-parity claim.

Choose exactly one mode and give a new output path:

```sh
"$TMPDIR/legion-sim" feed --window w1.json.gz --sha256 '<the digest build printed>' \
  --repository '<owner>/<repo>' --moments --out "$TMPDIR/moments.json"
"$TMPDIR/legion-sim" feed --window w1.json.gz --sha256 '<the digest build printed>' \
  --repository '<owner>/<repo>' --at 2026-11-21T20:00:00Z --out "$TMPDIR/facts-at.json"
```

Repeat `--repository` to select more repositories; omit it to select all recorded repositories.
Names are deduplicated and sorted, and an unknown or unread repository is refused.
`--moments` writes the sorted, deduplicated moment index from the window's start through its input end (`To + After`), including the start boundary.
It adds no cadence, no unobserved end boundary and no repeated full snapshots.
`--at` writes typed repository views at that RFC3339 moment, within the input reach (`From - Before` through `To + After`).
The JSON identifies the input format, input digest, selected repositories and mode.
The output file is private (mode `0600`); an existing file, directory or symlink is refused.
Standard output contains only a short mode/count/path/output-digest receipt, not the recorded facts.

The store-free API is `internal/sim/windowfeed.New`, followed by `Moments(start, end)`, `At(moment)`, `Select(repo, moment, pulls, groups)`, `CompleteRead(repo, moment)` or `Transitions(repo, start, end)`.
It selects repositories in `New`, builds its moment index, its view index and its index of each repository's transitions once each, on first use, and leaves the input window unchanged.
`New` refuses invalid recorded courses and complete reads out of time order or holding the zero time.
`Select` projects one selected repository at that moment as `At` does, keeping only the named pull requests and merge groups.
`CompleteRead` answers the newest complete read of a repository at or before the moment, none before the first, and whether the record holds any complete read of it at all.
`Transitions` answers a repository's recorded merge boundaries and complete reads in `(start, end]`: each base commit the reader can select on the default branch, each pull request's merge and close, and each complete read.
Concurrent `Moments`, `At`, `Select`, `CompleteRead` and `Transitions` calls on one feed are safe, and the pull requests that link one issue share that issue's projection within one `At` or `Select` call.
Repository and pull-number order are presentation order, not merge-window rank.
Each view includes the recorded default branch, its observed base SHA where branch attribution is explicit, observed pull requests and merge groups, queue stays, reviews, workflows and linked issue priority/rank courses.
Where the repository's record holds complete reads, a view also holds the newest of them by its moment as `completeRead`, and names `complete_read` missing before the first.
Each complete read is a moment of the index.
Pull requests and groups remain in the view after a recorded close, merge or group end, so those boundary observations and workflow results remain readable.
`open` and queue `member` are nullable; an unobserved value is not `false`.
A pull with no recorded creation time names `created` missing.
It names `open` missing only while its open state is unknown.
Future heads and priority/rank changes stay hidden until their recorded times.
A workflow run's start time and attempt number appear only from its recorded latest start.
Final workflow results appear only from the recorded end.
Queue exit details, including the removal `eventId`, appear only from the recorded exit.
Queue membership is unknown before the first observed entry or exit, true during a recorded stay and false at its exit unless another observed stay is active.
A recorded exit with no recorded entry appears from that exit with no `entered` field and a named `queue_entry` missing declaration; before that exit the feed shows nothing of the stay.
Every other queue-stay field keeps the window's JSON name, and its recorded value once reached.
Queue stays do not record a queue head SHA; workflow head SHAs of merge groups are separate observations.

Each omitted unknown fact has a named `missing` declaration, either on the fact or among the view's unsupported inputs.
An empty priority/rank course means no observation has been reached, not a known no-priority or lowest-rank value.
A recorded empty priority value remains in the course.
Another project's marker or an unknown issue attribution never becomes a known lowest rank.
Reviews remain raw observations: a review's recorded dismissal time appears only from that time, and a review recorded as dismissed with no prior state stays dismissed.
`reviewerPermissions` supplies each reached review's level at submission where that historical level is recorded and readable.
`reviewsRead` distinguishes a complete, possibly empty review read from an absent read; an unread timeline still prevents the judge from treating it as complete.
The Actions `runs` list retains its old timing rules and does not supply check-context results.
A reached merge with no recorded merge commit names `merge_commit` missing, and a reached queue exit with no recorded cause names `queue_exit_cause` missing; the source of an exit cause stays optional.
A reached queue exit marked merged with no recorded merge commit names `queue_merge_commit` missing, whether or not the pull's own merge time has been reached or recorded.
`baseBranch` and a pull request's `recordedBase` are recorded metadata, not a historical ref-name course.
`recordedBase` is the pull request's base at collection.
Without a readable base course, a future base-change time still names `base_branch` missing.
With one, `baseRef` supplies the base name at the moment, including a base other than the default branch.
The base SHA is the commit the window's reader `Repository.BaseAt` selects on the recorded default branch at that moment, and the current pull head uses `PullRequest.HeadAt`.
That reader skips a commit recorded on another branch, so a real earlier commit labeled with the default branch is exported when a later commit belongs to another branch.
A selected commit that names no branch, which the reader accepts from windows written by hand, stays unknown: the view omits `baseSha` and names `base_sha` missing, and the feed infers no branch and searches for no replacement commit.
With no default branch recorded, or no selectable commit by that moment, `base_sha` is named missing too.
Each time the reader can select a new commit is a moment of the index.

The eight `recordedFacts` kinds are projected independently over their recorded intervals.
An overlapping `unreadSpans` entry prevents only its named pull request, branch or reviewer's fact from being supplied.
Each reached unread span has a `missing` entry named `unread:<kind>:<subject>`, with its source reason.
A permission span is checked at the review's submission time, so an unread approval remains named even after that span has ended.
No recorded coverage means no new value, even if an optional member happens to be present.

| Recorded kind | Feed value | Missing entry it can remove |
| --- | --- | --- |
| `draft` | Nullable `draft` at the moment | `draft_course` |
| `head` | `headRef`, with unread head intervals also withholding `headSha` | `head_ref` |
| `base` | `baseRef` from the named-base course | `base_ref_course`, and the collection-time `base_branch` warning where a course supplies the base |
| `stack` | `stack` number and trunk, and `stackKnown` only with membership and placement read | `stack_course` |
| `checks` | Reached `checkRuns` of the head, with conclusions only from completion | `required_check_context_results` |
| `statuses` | `statuses` of that head from each status's creation time | `workflow_status_course` |
| `required-checks` | `requiredChecks`, keyed by branch; a present empty value is a known empty requirement set | `required_check_contexts_course` for the default branch |
| `reviewer-permission` | `reviewerPermissions` at each reached review's submission | `reviewer_permission` |

Both check runs and statuses must be read before `checksHead` is supplied.
A complete empty read removes `workflow_observations`; it does not make an absent required context pass.
A `linkedIssue` in any read project uses the same issue projection, including priority and board rank, and removes `other_project_attribution_rank` where supplied.
An unlinked pull request still names its unknown attribution; it does not rank lowest by default.
The feed-wide `missing` list describes unsupported capabilities across the selected repositories; per-moment views name incomplete intervals and individual failures.
Older windows retain their observations and unknowns, with the former combined draft/ref/stack entry split into `draft_course`, `head_ref`, `base_ref_course` and `stack_course`.
The moment index includes recorded course steps, check starts and completions, statuses, coverage endpoints and unread-span endpoints.
These do not add replay judgements between queue steps: `Transitions` keeps its merge/read-clock contract.

Evaluator-side consumers must keep these unsupported inputs unknown:

- Any required-check, reviewer-permission or draft/ref/stack fact without readable recorded coverage.

- Merger write permission, which no recorded kind supplies.

- Forward-merge carry and directional Base/Below conflict answers; recorded git verdicts are not those evaluator answers.

- Other-project attribution and rank where no recorded issue supplies them.

- `merge_after` completion, coverage and peers; recorded predecessor links alone do not supply them.

- Queue settings history and capacity limits; taken settings are snapshots and observed group overlap is not a capacity limit.
  A repository whose record holds no complete reads also lacks complete queue-read coverage (`queue_cap_read_gaps`); one that holds them lacks the capacity alone (`queue_capacity`).

`unreadable` and `missingAncestors` preserve the window's read gaps, with no invented repository read-clock or precise gap duration: a repository's read clock is its recorded complete reads alone.
Per-repository views retain unqualified unreadable subjects conservatively because the format does not type their ownership or observation time; the export also retains the window-wide lists.
The feed adds no queue model or missing-data fallback.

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
"$TMPDIR/legion-sim" run --window w1.json.gz --admission main --merge recorded --priority shared-rank --seeds 1-100
```

`rules` lists every rule a run can pick, by kind, each with the parameters it takes.
A rule's name carries its parameters, as `main+cap=150`.

### The admission rules

- `main` is the live runnable-run reference.
  It reads the daemon's configurable phase list, link-wait choice and signal mode, but decides admission independently of production admission and order helpers.
  Every ordinary new run uses one ceiling and the same signals.
  Numeric priority changes neither its order nor its capacity.

- `legion-v19.57.3` is release 19.57.3: a slot kept in every phase until the merger's ready mark, no wait giving it back, red checks for a conflicting head.
  An unfinished `blocked_by` link holds an issue at `admitted`, including its first worker start after the architect's work.
  It holds no later phase start, including a send-back to implementing.
  A holder with no work under way still reads `issue`, not `idle`, while the link stands, unless a hold or person wait takes precedence.
  Measured link waits remain independent of this start eligibility.

- `legion-v20.42.5` is releases 20.25.1 and 20.42.5: no slot past the review, a link or children wait giving it back, a conflicting head moved back to implementing.

- `legion-v22.14.1` is release 22.14.1: those slot choices, and a conflicting head whose implementer merges the base forward at once in every phase.

Each takes the same parameters:

- `cap=<n>` replaces the window's ceiling.
  Under `main` it limits new ordinary admissions, not permitted continuations.

- `p0bound=<n>` remains accepted for older experiments and must be a whole number of at least 1.
  It changes no rule and gives no run a bypass or separate capacity.

- `waits=<value>` changes which waits on other issues give rows back: `none`, `link`, `children` or `link,children`.
  Values other than the live defaults are explicit what-if rules, not live-policy claims.

- `signals=<value>` controls ordinary new admissions: `off`, or `ceiling` to hold a new run while a signal stands at or above its limit.

- `limit.idle`, `limit.queue`, `limit.provider`, `limit.kills` and `limit.approvals` are those limits, one for each signal.
  A limit with `signals=off` is refused, so a run that sets one says `signals=ceiling` too.

Under `main` a link wait gives the slot back and the work goes on, except in accepting, retro and merging, where no wait on another issue gives a slot back.
Only a wait on open children stops the phase, and what is left of that phase starts again where it stopped when the issue comes back.

Under `main`, runnable accepting, retro and merging count without an approval binding.
A parent held before retro counts zero.
A person wait and an actual children or prerequisite wait release the counted row, not the run's permission.
Idle pod release alone is not a zero-count wait.

The run grants permission at the actual first capacity admission and keeps it separately from slot ownership.
The permission belongs to that run and generation.
Waits, send-backs, next phases, process restart and idle pod release do not end it.
A generation change or whole-tree readmission ends the old permission, including a member's permission when only its root is readmitted.
Every runnable permitted continuation gets its row back before any new ordinary admission, without a new rank answer.
It returns even at a zero, full or overfull ceiling or while signals hold.
Rows above the ceiling prevent new ordinary starts.

At the window boundary, a nil `Options.InitialPermits` models the one-time legacy cutover.
Only current-generation recorded evidence can establish a grant: a held row, an explicit wait release, or a standing started phase with the cutover's hand-over and tree-promotion exclusions resolved.
An earlier generation's start proves no current permission.
Where those exclusion facts are missing, the live run refuses with a named missing-input error.
For a known post-cutover state, callers supply `Options.InitialPermits` by issue and generation; a non-nil map never manufactures permission from phase history.
Historical release modes do not use this cutover.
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
Under `main`, a child that stands open when a parent's last step passes holds the parent before its merge and retro, with no row, until the last such child closes.
The retained run permission restores the row when the parent becomes runnable, before new admissions.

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

- `recorded-window` observes the canonical merge-window evaluator at every moment of the replay and judges its verdicts against the merge window's rules, but leaves every queue mutation to `github-queue`.
  It prepares each snapshot under its repository's configured queue cap, a setting of the replay, and in review mode, not approval-check mode.
  It accepts the same queue parameters as `github-queue`, plus `repos=<owner/name,...>` to select which repositories it observes and `caps=<owner/name:n,...>` or `caps=none` to set the caps.

`github-queue` and `merge-window` take `order=<fifo|arrival>`, `build=<n>` and `merge=<n>`: the order of the queue, how many group runs it builds at once and how many entries it merges at once, the last two over the window's own settings.
A repository's queue is the queue of its default branch, as the window's pull requests record it, and runs under that branch's settings.
Where no pull request records the default branch, the window lists the base branch among the inputs it lacks, and the queue runs under no branch's settings: `build=` and `merge=` where the rule's name gives them, and GitHub's defaults otherwise.
A read of a pull request's merge state stands on the base in force on the pull request's own base branch, and never on a commit of another branch.

### Judge canonical verdicts over recorded history

```sh
"$TMPDIR/legion-sim" run --window w1.json.gz \
  --merge 'recorded-window+repos=cybermonklabs/legion,theorem-labs/agent-infra' --seed 1 \
  --git '<owner>/<repo>=git/<owner>__<repo>.git' --json
```

The optional `repos` parameter is a comma-separated list of recorded `owner/name` repositories.
With it, the observer takes no snapshot, judges no moment, retains no row and counts no verdict for any other repository.
Every repository's queue simulation still runs unchanged.
A duplicate name or a name that is no recorded repository is refused with the reason.
Without `repos`, the observer reads every recorded repository.
The run exits 0 only where the rule judge finds no rule break (The rule judge, below).

Repeat `--git <owner>/<repo>=<path>` for each captured clone.
Bare clones, regular clones and linked worktrees are accepted.
Omit the flag to observe without Git answers.
The clone paths are local inputs, not remote URLs.

Repeat `--answers <owner>/<repo>=<path>` to read a Git answers file for a repository in place of its clone.
A repository takes one captured clone or one answers file: a run given both for one repository is refused with the reason.
A captured clone or an answers file is the only source of Git answers.
With neither, every conflict and carry question of that repository stays unanswered.

`internal/windowjudge` connects `windowfeed` to `github.com/sjawhar/envoy/mergewindowreplay`, outside the simulator's network- and store-free packages.
It calls `Prepare` once per judged snapshot with the repository's queue cap, asks `CarryQuestions`, derives approval proofs with `ProveCarry`, asks `Window.MovableQuestions`, then evaluates those answers with `Window.Judge`.
Snapshot building derives rank from recorded issue facts, never from the simulated queue's numeric rank.
Repository facts use the judged moment; each pull request's facts use the recorded moment its own simulated work has reached.

A gap in the record is not the merge window's unread repository state.
The observer classifies each repository view's `unreadable` entries once and keeps their effects for that repository.
The feed's blanket `unreadable_inputs` missing field names those entries but does not itself clear the repository's read moment.
Only the facts named by a gap kind become unknown:

| Unreadable kind and subject | Effect on the observer |
| --- | --- |
| `pull-request`, `owner/repo#N` | N gets `head_sha`, `base_branch`, `open`, `issue_attribution_and_rank` and `queue_head_sha`; a previously read review history is withheld too; other pulls retain their facts |
| `timeline`, `owner/repo#N` | N gets `head_sha`, `open` and `queue_head_sha`; its review history is unread where previously supplied; other pulls retain their facts |
| `git`, `owner/repo#N@HEAD` | Conflict questions naming commit HEAD as `Head`, `Below` or `Protected`, and carry questions naming it, are not sent to Git and remain unanswered |
| `git`, bare `owner/repo` | No effect: this is a recorded base-commit path reading, and the observer reads no recorded path set |
| `git-pair`, `owner/repo#N+#M` | Conflict questions with N's and M's current heads as `Below` and `Head`, in either order, are not sent to Git and remain unanswered |
| `commits`, `commit-pulls` | No extra effect: the feed's own `base_sha` missing field describes what is unknown of the base course |
| `branch-rules`, `ruleset`, `ruleset-history` | These legacy gaps concern queue settings, not the separately reconstructed required-context course; a refused history route does not override a readable reconstruction, and replay queue caps remain settings of the run |
| `draft`, `head`, `base`, `stack`, `checks`, `statuses`, `required-checks`, `reviewer-permission` | The builder stores these failures as timed `unreadSpans`; the feed withholds the affected fact and names its subject and source reason, without failing the repository closed |
| `audit`, owner | The builder stores an owner's audit log unread in full, or for want of the admin grant, as timed `required-checks` and `reviewer-permission` `unreadSpans` of that owner's repositories, or records no such fact course and the feed names it missing; no repository becomes unread |
| `base-branch` | No extra effect: the feed's `base_branch` missing field already makes each pull's base unknown |
| `repository`, reason `renamed` | No effect: this is the old name, and facts remain under the canonical name |
| `repository`, any other reason, subject exactly a recorded repository | That repository is unread (`ReadAt = nil`); the feed already drops a repository gap naming an unrecorded repository |
| `ancestor` | No extra effect: inherited-priority provenance is already carried by issue missing fields and `missingAncestors` |
| `gate-history`, every `unplaced-*` kind | No effect: these name no merge-window input |
| Any other kind | Fail closed: the repository is unread and every row names `unreadable_kind:<kind>` among its missing fields |

The live repository read clock requires a completed read of the repository's queue and approvals, at the time that read was made.
A moment with no such complete read in the preceding 15 minutes must give way under R8.
Where a repository's record holds `completeReads`, the observer reads the repository and its merge queue at the newest complete read at or before the moment, and as not read yet before the first.
A collected window holds no complete-read times: event times, individual merge-state reads and settings reads cannot supply them.
For a repository without them every snapshot names `repository_read_times` missing: the record holds no complete-read times of the repository's queue and approvals, so R8's give-way and its 15-minute bound are unknown here.
This named unknown has no evaluator effect; the observer keeps the snapshot's `ReadAt` and `QueueReadAt` at the moment itself unless another missing fact or a gap above clears `ReadAt`.
Those projection clocks are not evidence of a recorded complete read, and the run does not invent a repository read-clock or a give-way history.

Where a clone is given, `NewLocalExecutor` runs the canonical Git worker in private scratch against a temporary `file://` origin.
It changes no source clone, imports none of its remotes or credentials, and falls back to no network request.
Carry questions are grouped by their own base and conflict questions use the snapshot's observed base SHA, preserving Below/Head/Protected direction.
Both kinds use the canonical batch bound and memoise answers by their full question, including the base.
A Git gap also withholds covered memoised answers, so a previous snapshot cannot fill a named unknown.
The run closes every executor and removes its scratch on success or error.
Invalid preparation or executor requests fail the run; per-answer Git failures remain unread answers.

A clone answers only the questions Git can establish.
No clone, an unknown base SHA or missing Git objects never becomes a clean answer.
Git author and committer emails never become guessed GitHub accounts for approval carry.
Recorded pair verdicts are not directional evaluator answers, and Actions workflow names are not required-check contexts.
The judge supplies draft, head branch, base branch, stack, checks and historical reviewer authority only where the feed supplies those facts.
It sets the repository's required contexts from the default branch at the judged moment, as the live loader does.
Each pull request's observations and permission checks follow its own reached work moment instead.

A standing approval is an undismissed APPROVED review that is its reviewer's latest opinionated review at that moment, with write, maintain or admin permission at submission.
A later request for changes or a dismissal removes that standing approval; a comment does not.
Review submission time, then review id, orders a reviewer's opinions.
`ApprovalReads` contains the undismissed historical writer approvals, including approvals superseded by a later opinion.
`FirstApproved` remains the earliest approved commit of any reviewer, including an approval dismissed later.
An old dismissed review whose original state is unknown cannot establish that boundary.
Unread approving-review authority leaves the approval unread and named, never counted or silently absent.
There is no fixed unread-reviews mark on every pull request.
The bridge proves carry from the supplied standing approvals, history and boundary; `forward_merge_carry` no longer marks opinions unread.
An unproved carry remains named, while a settled verdict with read reviews removes that missing entry.

The check reduction follows the live loader's `windowCheckResults` and its reduced CI view.
For each name, the highest reached check-run id wins over older attempts; each status context keeps its newest reached creation time.
A run passes on success, neutral or skipped; a status passes on success.
Failed or cancelled runs and failure or error statuses take precedence over running and passing results.
An unknown completed run conclusion fails as the listener's classifier does.
A started run with no reached completion, or a pending status, is running unless another source of that name failed.
Otherwise a name passes only when every source of it passed; the failed, running and passed lists are disjoint.
A required context with no run or status at the head has no passing run, not an unread check and not a pass.
The replay differs from the live source only in obtaining attempts directly from recorded REST results, selecting observations by their historical times, and using reconstructed permission at submission rather than current writers-only and push-authority reads.
It has no delivery-generation ordering to replay; complete per-head reads, attempt ids and status creation times supply the reduced view.
Standing opinions and approval history come from one immutable recorded review slice, so the replay cannot encounter the live loader's race between history pages and a newer standing approval.

A draft or a pull request with no standing writer approval is not an evaluator subject and has no verdict.
A waiting entry of that pull request therefore has a `no-verdict` row.
An unread head branch name or stack need not prevent a standalone pull request with a known default-branch base from being judged: the evaluator can establish that trunk from its base.
The same missing facts can leave a stacked chain Not judged, and remain named either way.
A recorded stack read counts only at the pull request's read head and base, as the live loader's stack is known only at its head and base.
A pull request whose recorded head or base is unread at the moment therefore stays in the snapshot with its state unread and its trunk not established, and is Not judged on its stack, as an old window's unread head is; it never becomes a `no-verdict` row.
A queued pull request keeps the queue place the run read at its entry, so its verdict stays queued while its head is unread, as with an old window's timeline gap.
Merger write permission stays listed as a missing feed observation but is not an evaluator input.
Unknown missing-field names make the repository unread instead of silently asserting a fact.

JSON output adds `entryVerdicts`, `entryVerdictCounts`, `otherVerdictCounts` and `entryVerdictBound`.
`entryVerdicts` retains exactly one own row per waiting entry of each observed entry step: the verdict whose pull request number equals that entry's number.
If the entering pull request is in no snapshot head, its row has kind `no-verdict` and line `the entering pull request is in no verdict of the snapshot`.
Each row names the repository, entry moment and entering pull request, its head, the kind and line, unread facts, missing fields, the queue cap the snapshot was prepared with and the approval mode.
`entryVerdictCounts` counts these own rows by kind.
`otherVerdictCounts` counts every other verdict by kind for each waiting entry; the observer retains none of those other rows or their missing and unread lists.
The text report prints the own counts, then `other rows (not printed):` with its counts, then each repository's questions line, then each own row under `merge window verdicts (first seed)`.
The retained-row bound is 50,000, stated as `entryVerdictBound: 50000`.
A run that would retain more is refused: it fails with exit status 1 and, on standard error, the bound and the repository and moment where it was reached, and prints no report.
No row is dropped silently or truncated: the run gives no result at all.
For several seeds, these observations, counts and the bound belong to the first seed, not a sum over seeds.

#### The rule judge

The observer judges every verdict the canonical evaluator returns against assertions of the merge window's rules, written again from the spec over the recorded facts (`internal/windowjudge`'s `CheckRules`).
The judge never asks the evaluator again for an expected answer.
It judges these rules:

- R1, R2 and R19: the effective delivery rank and the readiness that a hold or the cap's order reads, from the recorded issue binding, board rank, blocked_by links and the facts of each pull request at its head.

- R3, R6 and R7: a conflict holder is ready, ranks above the pull request it holds, receives a conflict from it and is no layer of its stack; the top ready pull request is held by no one but a queue entry; and a shared head is judged once.
  A head that one pull request alone holds is judged at that pull request's own rank, whether or not its readiness was read.

- R4 and R25: a queued entry keeps its stay, and a pull request whose change conflicts with a queued entry is not freed past it.

- R8: no new success where a pull request's issue link, issue or state was not read, and a status that names each of them, or the pull request's stack where the window has not established its trunk (its base branch not read, or not the default branch, and no stack read); a give-way exactly past 15 minutes with no complete read; and, reading two moments, each head that gave way judged again once the reads come back (`judgedAgainOnRecovery`).

- R26: no entry freed into a full queue, the cap's places taken by readiness and effective rank, and the cap's one removal of the queue's tail at a repository's first known enforcement (`initialTailTrim`).

- R5 and R9 remain unjudged: the record does not show event deliveries and reconcile passes, or establish what role labels, titles and branch names played in a pass.

It judges every moment of each observed repository, not only its entries.
Each step of the queue is judged once for each instant, and again for each further step at that instant that asks to enter the queue; rows stay one for each entering pull request.
Before a step the observer also judges the recorded moments that fell since the repository's last judged moment: the replay's first moment, each base commit the reader can select on the default branch, each pull request's recorded merge and close, each complete read, and each moment R8's give-way begins after a complete read that no later read follows within 15 minutes.
Once the run has ended, the observer judges the same recorded moments after each repository's last judged moment up to the end of the window's reach (its `to` plus `after`), and that end itself; a repository whose queue never steps is judged then at every such moment from the replay's first, its queue empty.
At those moments the queue is the run's queue as the last step left it, and no pull request waits to enter.
Each pull request is read at the head the record shows at the recorded moment its own work had reached, by the work clock in force then: the clock it has at the later step or at the run's end, where that clock did not change since the step before or took effect by that moment, and before that the clock the step before left it, where that clock runs on into the new one.
Where neither places the pull request, as for a clock that stands still since a moment not known or one read with no step before, its head, whether it is open and its queue head are not read at that moment; the pull request stays in the snapshot.
Its base branch is then not read either, so the window has not established its trunk, and the evaluator names its stack as what it could not read.
Each such moment is judged once, so for each repository their number is bounded by the record's base commits, merges and closes, twice its complete reads (each read and the give-way start after it), the replay's first moment and the end of the window's reach.

The facts only the record holds come from the judged moment too.
An issue's unfinished start prerequisites are the blocked_by links standing then whose blocker's latest Dispatch status is not `done`, followed from the snapshot's issues to each issue they block and on.
An issue a prerequisite blocks that the snapshot does not hold takes its raw issue facts from the record at that moment.
Missing fields of a recorded issue remain unknown in its snapshot record rather than removing the issue.
A blocker with a standing link and no status recorded by then, or one that is no issue of the window, leaves unread whether it is unfinished: a blocked_by raise whose walk reaches it is unjudged, and every other raise stays judged.
A tie of two issues at one board place is unjudged where the record lacks either issue's creation time.
Where a draft, base or stack course is unread, whether a pull request is a layer remains unknown; where those facts are read, a standalone pull request can be identified.
The rule judge still bounds a layer's inherited rank instead of deriving the full stack inheritance (R7).
Every upper layer is an open pull request, so where no open pull request's rank, its issue's own or one a blocked_by link raises it to, is above a pull request's own rank under the rank being judged, no pull request ranks above it; where one is or may be above, or where an open pull request's rank is not read, the comparison is unjudged, and it is never taken as above.
A hold by a pull request whose queue place was not read at its head, which may be a queue entry, is unjudged where its rank does not justify it.

The judgement keeps four accounts apart:

- `checked` counts each predicate the facts settled, whatever its answer.

- `unjudged` counts each predicate a kind of missing fact left open, under its reason, and never as a pass.
  On a record without complete reads, R8's give-way and its recovery are unjudged for that reason.

- `known` counts each violation that one of the four known causes of the evaluator's old rank explains, under its cause: two projects' issues of one priority ranked equal (`cross-project-tie`), priority before board rank (`priority-first`), two issues at one board place ranked equal (`board-place-tie`), and no blocked_by raise (`no-blocked-by-raise`).
  A known failure is never an agreement and never a pass.

- `breaks` lists every other violation whole: its rule, predicate, repository, moment, head, pull request, the other pull request it read and what is wrong in plain words.
  A rule break fails the run, also at a moment that holds a known failure.

Before the first moment the observer runs the run-time rank probe once on the bridge's evaluator.
Its synthetic snapshots test cross-project board order, board rank before priority, creation time before key with key fallback, and the blocked_by raise from a raw dependent with no open pull request.
Each feature is tested in both directions.
A probe that finds no rank fails the run with its reason.
While the evaluator lacks a feature, a violation its old rank explains is a known failure, and `oneRank` and `fullConformance` are false.
With every feature, both fields are true and every rank difference is a rule break: `RuleJudgement.FullConformance` equals `base.OneRank()`.
This rank-probe result does not establish full recorded-history parity or settle unjudged predicates.

The replay has no default queue caps (R26).
`caps=<owner/name:n,...>` sets the caps of the repositories it names and leaves every other repository with no cap.
`caps=none` sets none; an entry that is no `owner/name:n` with a whole number of at least 1, a repository named twice and a repository the window does not record are refused.
These caps are settings of the replay, never recorded history.
A configured cap is enforced only while the recorded base requires `merge-window`.
Unknown required-check facts stay unread and leave enforcement unjudged.
At each repository's first known enforcement, the judge judges the cap's one removal of the queue's tail (`R26 initialTailTrim`).
Unknown requirements do not start that one trim.
The observer changes no entry of the run's queue, which may already hold entries at first enforcement.
An empty queue counts the trim checked because nothing needed removal.
A nonempty queue counts it unjudged, `the run's queue already holds entries at first enforcement and an observer applies no tail trim`.

JSON output adds `ruleJudgement` for the first seed: `base`, the probe's `crossProject`, `boardFirst`, `tieBreak` and `blockedBy`; `oneRank` and `fullConformance`; `caps`, each observed repository's `repo` and `cap`, 0 for none; `moments`, `between`, `afterSteps` and `judgements`; `checked`, each `rule`, `predicate` and `count`; `unjudged`, each `rule`, `predicate`, `reason` and `count`; `known`, each `cause` the evaluator lacks with its `count`; `breaks`, each `rule`, `predicate`, `repo`, `at`, `head`, `pullRequest`, `holder` and `line`; and `breakBound`.
`between` counts the moments judged before a step, the replay's first moment and the give-way starts among them, and `afterSteps` those judged once the run had ended.
The text report prints, before the measures, `rule judge (first seed): <moments> moments judged, <between> of them before a step of the queue, <afterSteps> after its last step, <judgements> judgements`, the probe's answer, whether the run proves full conformance, `queue caps, settings of this run and not recorded history:` with each repository's cap, one `checked`, `unjudged` or `known failures` line for each count, `rule breaks: <n>, bound 10000`, and each rule break whole.
A run keeps at most 10,000 rule breaks; one more refuses the run: it fails with exit status 1 and, on standard error, the bound and the repository and moment where it was reached, with no usage hint, and prints no report.
No break is dropped silently: the run gives no result at all.
A run whose judge found a rule break within the bound prints its whole report, as text or JSON, and then exits 1 with `the rule judge found <n> rule breaks` on standard error.
Unjudged coverage and known failures alone do not fail it.

These observations do not gate entry, replace the simulator's conflict model or establish full recorded-history parity.
A run that finds no rule break proves nothing of the predicates its moments leave unjudged.
Windows without the recorded courses and permissions retain their unread readiness verdicts.
Recorded facts can settle readiness, but missing Git answers, issue facts or complete-read times still leave their own predicates open.

#### The merge list

The observer lists, for each observed repository, the merges after which a pull request ready before the merge entered the queue, and above it by delivery rank, could no longer land on the base (`internal/windowjudge`'s `list`).
It runs in the same replay, at each step where a pull request asks to enter the queue.
For each pull request M asking there whose recorded stay ended in a merge, each other pull request H of that moment's snapshot makes a pair.
The pair is excluded where the record shows H merged at or before M's merge, `the head had merged at or before the merge`: H had landed already, so no later merge kept it from landing.
This clause is the lister's own, beside the decision's filter: without it a head that merged just before M, whose merge commit is then M's parent, would be listed.
It is unjudged where H merged and M's merge time is not recorded.
Every other pair of M is unjudged where the step is not M's recorded entry: `the merge entered the queue before the replay's first moment`, for a stay the run reads as standing in the queue from its first moment, and `the run read the merge's queue entry at a moment other than its recorded entry`, where the run moved M's work.
The pair is excluded where the rule judge reads H not ready, `the rule judge reads the head not ready`, or M not strictly below H by the spec's effective delivery rank (R1 and R19), `the rule judge reads the merge not below the head by the spec's rank`; an excluded pair asks Git nothing.
It is unjudged, with the rule judge's own reason, where the facts leave H's readiness or the rank open, a tie that only a creation time would order among them.
Otherwise it qualifies and asks Git two directional questions: whether H's head lands on P, the commit before M's squash commit S among the record's base commits of M's base branch, and whether it lands on S itself.
S is M's recorded merge commit, or that of its last stay that ended in a merge.
P is unread where those commits hold no commit before S, where S or the commit before it has no merge time (the commits git read that GitHub did not, whose order is not the order of the merges), and where the record names S as the merge of another pull request (a queue that rebases rather than squashes).
Each question asks the worker to land H's head on the base with nothing below and to protect H's head itself; the worker answers `change_conflicts_base` exactly where the head cannot land on that base, and a clean or conflict answer is a head that lands.
A step's questions are asked only once every pair of it is read, once for each base.
A qualified pair whose S, P or head is not recorded, or whose answer is missing, an error or covered by a recorded Git gap, stays unjudged: `the squash commit of the merge is not recorded`, `the parent of the squash commit is not recorded`, `the pull request's head is not read`, `no Git answer`, `the Git answer is an error` or `a recorded Git gap covers the question`.
A pair that lands on P and not on S is listed whole, with the window's verdict of M at its queue entry.
A listed merge is a finding, not a rule break: it does not fail the run.

The list is complete only where no pair is unjudged, and a run without Git answers reports its qualified pairs unjudged, `no Git answer`, never as an empty list.
On an older collected window with no recorded state and stack courses, no pair qualifies: every pair is excluded or unjudged, and the list is incomplete while any pair is unjudged.
Readable recorded courses, qualified approvals and required-check results can instead settle readiness and identify a standalone head.
Qualification still requires the rule judge to settle its rank, and listing still requires both Git answers.
The tests exercise both recorded-window projections and explicit snapshots with read readiness and rank.

The merge list's questions are a second family of Git questions, counted apart from the entry-base questions the snapshots plan, and looked up in the same answers: a question both families ask reads one answer and counts in each family.
JSON output adds `listing` to each repository's entry of `questions`: `considered`, `excluded` and `excludedBy` (each `reason` with its `count`), `qualified`, `unjudged` (each `reason` with its `count`), `answered` (the qualified pairs whose two answers were read), `clean` (those of them whose head landed on P), `listed`, `complete`, `asked`, `distinct`, `distinctCapped`, `overlap` (the distinct listing questions the entry-base family asks too) and `overlapCapped`, `merges` and `bound`.
Once either family's distinct count stops at its bound, a question both ask may go uncounted in `overlap`, and `overlapCapped` says the overlap is then a lower bound.
Each listed merge names `repo`, `merge`, `mergeIssue`, `entered` (the run's moment of its queue entry), `recordedEntered`, `merged`, `squash`, `parent`, `head`, `headSha`, `mergeRanks` and `headRanks` (each rank's `issue`, `project`, `priority` and `board`), and the window's `verdict`, `line` and `holders` of M at its entry, with `namesHead`, whether that verdict names H as a holder.
The text report prints, after each repository's `questions` line, `listing <repo>: <considered> pairs considered, <excluded> excluded, <qualified> qualified, <unjudged> unjudged, <answered> answered, <clean> clean before the merge, <listed> listed (bound 10000), complete: <yes or no>`, its questions as `listing questions <repo>: <asked> listed (<distinct> distinct), <overlap> of them also entry-base questions`, a capped overlap reading `<overlap>, at least: counting stopped at the bound,`, one `listing excluded: <count>, <reason>` line and one `listing unjudged: <count>, <reason>` line for each reason, and each listed merge whole on three lines.
A run lists at most 10,000 merges; one more refuses the run: it fails with exit status 1 and, on standard error, the bound and the repository and moment where it was reached, and prints no report.

#### Git questions and their files

The observer lists each snapshot's carry questions, and its movable directional conflict questions where the snapshot has a read moment and a base commit, whatever source of Git answers the repository has.
The strict movable-question filter asks nothing for a repository that is unread as a whole or giving way.
For a subject whose own rank and readiness are read and whose questions include no peer without a head, it keeps every question.
Otherwise it keeps only actual questions that can confirm a holder: a confirmed queue entry at any rank, or a ready holder strictly above every rank of the subject's landing run.
An older, unread queue head cannot confirm a holder, and a peer without a head is an unread fact, not an executable Git question.
An unread subject still asks about confirmed holders because a conflict can make it Held rather than Not judged.
The filter keeps selected order, deduplication and the directional Base/Below inputs.
Omitted questions get no inferred clean answer; their absence can change secondary unread wording on an already Not judged subject, but not verdict kinds.
`Window.Questions` remains the complete planner, and the live evaluator, carry selection and historical merge list's question family are unchanged.
The observer counts the selected questions for each observed repository; listing and counting them changes no verdict.
JSON output adds `questions`, one entry for each observed repository in the order of their names, for the first seed only.
Its counts are of the entry-base family, the questions the snapshots plan; its `listing` is the merge list's, counted apart (above).
`steps` is the judgements, and `unplanned` those with no read moment or no base commit, at which no conflict question is listed.
`between` is the judgements at a recorded moment rather than at a step of the queue, before a step or after the last, and `betweenAsked` the conflict questions listed at those, so the steps' own judgements and questions are `steps` less `between` and `asked` less `betweenAsked`; one set of distinct questions covers both.
`asked` is the conflict questions listed over the judgements, a question listed at several counted at each, and `maxPerStep` the most listed at one.
`distinct` is the different questions among them.
`covered` is the listed questions a recorded Git gap makes unknown.
`unanswered` is the other listed questions that had no answer, or only an error answer, once the run had asked its source of Git answers.
`carryAsked` and `carryDistinct` count the forward-merge carry questions likewise.
A distinct count holds at most 4,000,000 keys: the first 16 bytes of the SHA-256 of a question's base, below, head and protected commits, or of a carry's base, from and to commits.
Past that bound the count stops growing, and `distinctCapped` or `carryDistinctCapped` says the number is a lower bound.
The text report prints one line for each repository: `questions <repo>: <steps> judgements, <between> of them at recorded moments between or after the queue's steps, <unplanned> with no read moment or base, <asked> listed (<distinct> distinct), <betweenAsked> of them at those moments, <covered> covered by a recorded Git gap, <unanswered> unanswered, carry <carryAsked> listed (<carryDistinct> distinct), most in one judgement <maxPerStep>`.
A capped count reads `distinct, at least: counting stopped at the bound` there.

Repeat `--questions-out <owner>/<repo>=<path>` to write a repository's distinct questions to a new file after the first seed's run.
Only a `recorded-window` rule takes the flag, and the repository must be one the rule observes.
A path that exists, whether it names a file, a directory or a link, is refused before the run starts.
So is a path whose directory is missing or is no directory, rather than once the whole run has ended.
The file is written beside its path with mode 0600 and linked into place, so it appears whole or not at all, and a path ending in `.gz` is gzipped.
The rule keeps the questions of the named repositories alone, at most 3,000,000 distinct questions of each kind (conflict, carry and listing) and at most 5,000,000 of every kind together, the most one file holds.
A run that plans more, or whose distinct count reaches its bound, fails at once with the bound and the repository, rather than once the run has ended, since a file that lost questions would leave them unanswered unseen.

A questions file holds the repository's name and commit SHAs only: no pull request number, issue key, title, branch, time or path.
Its JSON is `{"Repo": "<owner>/<name>", "Bases": [{"Base": <sha>, "Questions": [{"below": <sha or "">, "head": <sha>, "protected": <sha>}]}], "Carries": [{"Base": <sha>, "From": <sha>, "To": <sha>}], "Listing": [<as Bases>]}`.
`Listing` holds the merge list's questions in the shape of `Bases`, and a file with none omits the key, so a file written before it existed reads as one with none.
Bases, listing bases and questions stand in the order the run first listed them.
`Repo` and `Bases` have the shape the questions reader of `merge-window-replay` reads, and that reader ignores `Carries`.
`merge-window-replay commits` names the commits of `Bases` and `Listing` alike and `answer` answers both, each taking a file that holds only `Listing`; `sample` and `bound` read `Bases` alone, ignore `Listing` and refuse a file that holds no `Bases`.

An answers file holds the canonical worker's answers to a questions file's questions: `{"Repo": "<owner>/<name>", "Method": <method>, "Conflicts": [{"Base": <sha>, "Answer": <answer>}], "Carries": [{"Base": <sha>, "Answer": <answer>}], "Listing": [<as Conflicts>]}`, `Listing` answering the questions file's `Listing` and omitted where it holds none.
A conflict answer is the worker's `question`, `verdict`, `files`, `file_count`, `error` and `method`, and a carry answer its `pair`, `forward_merge_only`, `conflict_merges` and `error`.
A build Job makes the file by asking the canonical local executor each question of a questions file; the run only reads it.
The observer loads its answers into the memos of a reader with no executor.
A question the file lacks stays unanswered and counts in `unanswered`, and a recorded Git gap withholds a covered answer from the file as it does a memoised one.

`mergewindowreplay.ReadQuestionFile` and `ReadAnswerFile` read plain or gzipped files.
They refuse, with the reason and without naming any commit, a `Repo` that is no `owner/name` and an answers file of another repository.
They refuse a commit that is not 40 lowercase hex digits, an empty `below` excepted.
`ReadAnswerFile` refuses a `Method`, or a conflict or listing answer's `method`, other than the worker's `MethodVersion`.
Both refuse a question repeated at its base within one family, a carry repeated at its base, more than 5,000,000 entries of every family together, and data after the file's JSON value.
`WriteQuestionFile` and `WriteAnswerFile` refuse a file their readers refuse.

### The priority rules

- `shared-rank` is the current-main and `legion-sim run` default: one board order across projects by board-rank bytes, recorded creation time, then issue key.
  An unfinished prerequisite inherits the highest effective rank of the work it blocks through transitive `blocked_by` edges.
  Removing or satisfying the relation removes that inheritance.
  New starts use their own effective rank, never their tree root's place.
  Returned entries keep the integrated admission line's oldest-first boundary; permitted continuations never compete for new capacity.
  An absent creation fact remains absent.
  A comparison that needs it to break a board-place tie refuses the run rather than substituting admission arrival or key order.
  The raw builder takes creation only from the first issue detail's authoritative `created_at`, retained in manifest-checked `issues/<KEY>.json`; event timestamps, the first retained update and a reopen establish no creation time.

- `priority-first` preserves the old priority-banded tree order as an explicitly selected historical or what-if mode.

- `rank` is the recorded releases' line: the work that came back oldest first, then new work by its tree root's board rank and its own.

- `delivery-rank` preserves the earlier project-specific delivery-rank experiment: priority first, own board place and prerequisite inheritance under that partial order.

- `board-rank-alone` preserves that experiment's board-only setting.
  It and `delivery-rank` retain the delivery-rank setting's version-8 semantics, including its cross-project incomparability.
  Neither is the new shared order.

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
