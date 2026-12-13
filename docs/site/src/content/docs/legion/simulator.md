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
Seven steps make one window.
Five gather what the tool reads and give each read its token, and the last two run the tool.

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
Include the earlier gate history, physical phase observations, lifecycle exits, and slot grants and releases of issues that already exist when the reach begins.
For each tree's current generation, the collection keeps the last registration of each design step and its later gate changes.
Collection fences older carry at a root's first `todo` and each `todo` after a Dispatch status outside the workflow (`triage`, `backlog`, `icebox` or `done`); `build` separately reconstructs native re-entry and refuses unproved generation counts as described in step 7.
It writes those original lines with their source digests in `carried/gates.jsonl`, apart from `log.jsonl`.
For each issue, it also keeps the latest pre-reach slot grant with no later pre-reach release, in recorded time order.
Canonical slot lines and the grants and releases of each admission pass count; candidates passed over do not.
It writes the selected issue keys with each original grant payload and its complete gathered-source digest in `carried/slots.jsonl`, storing a shared pass payload once.
For each issue, `carried/phases.jsonl` keeps the latest authoritative physical phase before the reach in the applicable generation.
A later leave, linger, readmission, hold release or generation boundary fences an older observation.
Equal-time observations keep their stable gathered order, and duplicate copies do not move the state again.
A later-written line of an observation, one with the `observation` id of an earlier-written line, reaches no carry and no `log.jsonl`, before the reach or after it and whatever the order of the gathered files, as step 7 says.
The carried records are JSONL objects with `sourceSha256` and `line`; a slot record also has an `issues` list selecting the surviving grants.
`line` is the original JSON object, or a JSON string of its exact bytes when a multiline payload needs quoting to keep the record on one line.
`collect.json` names each carried file when present, and `raw.json` checks its digest.
The reader seeds a carried slot at `From - Before`, with `Before=true`, after ordinary inputs have identified its issue.
A grant of an admission pass keeps the kind the pass gave it.
A canonical `slot taken` line carries no kind: its kind comes from an earlier line that the carry does not keep.
A grant whose issue is absent becomes an unreadable input with its identity, not an invented issue.
The reader seeds a physical phase once at `From - Before`, before ordinary log lines, without replaying its transition.
It retains that sourced phase observation in `Timeline.Moves` at its original time, with its recorded phases and trigger but no derived execution cause.
Its native tree membership applies from the observation's own time; earlier membership is not rewritten.
An own-tree physical phase proves promotion by that observation, not the time of the earlier handover or workflow start.
The initial work segment still begins at the reach.
A carried ready move, one whose recorded phases fold to the same phase as the merger's `merging` to `awaiting_merge` do, also seeds its ready mark at the reach, where the seeded visit starts, since the reader reads that move in the log as a ready mark and every reader of ready marks counts one from the start of the current visit.
Beyond a ready move's mark at the reach, the retained pre-reach observation creates no ready mark, turn, slot grant, send-back round or earlier work stretch, and cannot clear a later native handover.
`build` and the collector's work reader use the same phase state, and the work reader's stretch ends hold every one `build` reads, as the git phase below says.
The work reader still excludes slot carry.
No other work before the reach enters the window, and no carry changes caps, parts, boots, down spans or kept-message types.

An optional bounded history carry keeps earlier evidence without replaying it.
Give `collect` both `--history-scope <file>` and `--history-scope-sha256 <hex>`.
The scope is a JSON object with `retained_root` (an absolute directory path), `issues` (the issue keys) and `union.file_list` (paths relative to that root).
The digest must match the complete scope file; a mismatch or missing required field is refused before any write or request.
Only files already given with `--log` can contribute, and only if their relative paths are listed under the retained root.
A symlink out of the root contributes nothing.
From before `From - Before`, the carry keeps admission messages (a `msg` starting with `admission`), the adoption messages `workflow: a queued root joined a live tree` and `workflow: a closed tree's member joined a live tree`, `workflow: phase changed`, gate registrations, openings and closings, and `workflow: issue left the workflow`.
An accepted hand-over (`admission hand-over`) and an orphan (`admission orphan`) are admission messages.
An adoption observation proves a generation change only, not a first workflow-run start, and not continuity across missing history.
The subject must be one of the scope's issues, either in `issue` or among the `given`, `taken` or `passed` entries of `admission: a pass moved slots`.
A tree, an adoption's former tree (`from`), a blocker or a claim naming an issue does not make it the subject.
`carried/history.jsonl` holds each observation once, in time order, with its exact payload bytes and the digest of its complete gathered source file, using the same `sourceSha256` and `line` fields as the other carries.
`carried/history-scope.json` records the scope file's digest, its issues, the number of listed files read, and the listed paths not found among those read.
Its `coverage` maps each kind (`admission`, `adoption`, `phase`, `gate`, `leave`) and issue to `lines`, `first` and `last`; an empty pair has zero lines and zero instants.
A shared admission pass counts once for each scoped subject it names.
Each kind's coverage starts where the retained files start: a first kept line is not the first historical occurrence.
Both files belong to `collect.json` and `raw.json`; `build` refuses a history carry without its scope record or with a line that names no scoped issue, and reads it as native evidence before the reach for the scoped issues alone, as section 7 says.
The option sends no request, changes no window boundary, and leaves the other three carries' rules unchanged.
Without it, collection output is unchanged; a resume or refresh keeps an existing history carry and scope record byte for byte.
Keep original collections immutable and run collection on copies when adding this evidence.
To add the carry to a finished collection, copy its directory and run `collect --resume` on the copy, with `--refresh-logs` or without it, given the flags of that collection and the two options.
Such a resume keeps every answer of GitHub and Dispatch the directory holds and sends either no request.
It reads each repository under the name the collection resolved, as `raw.json`'s `renamed` records it, and keeps each `rulesets/<owner>__<repo>/<branch>.json` byte for byte.
It reads no repository the collection read nothing of, and no pull request, timeline, base-branch walk or queue setting of which the directory holds no file.
It does not retry the missing issues, the issues with zero kept events or the missing ancestors that `collect-issues.jsonl` and `raw.json` record.
So each input the collection could not read stays listed as `raw.json` lists it.
It writes the two history files, and writes `collect.json` and `raw.json` again with them named, and changes no answer of GitHub or Dispatch.
It keeps every git verdict as well: it takes each `git/<owner>__<repo>.jsonl`, `git-pairs/<owner>__<repo>.jsonl` and `merges/<owner>__<repo>.jsonl` as it stands, runs no git command and reads no clone.
It reads each of those files once, a line at a time, for its sha256 and the counts it prints, and holds none of its blocks, so its memory does not grow with a git file's size.
A `git-error`, a deferred or capped merge, and a commit no clone held stay as the git file records them, whatever clone the resume is given.
The git verdicts were read for the work ends that `log.jsonl` and `carried/phases.jsonl` give with the saved events and pull requests, so the resume holds both files to the ones the directory holds.
It recomputes the physical phase carry, and refuses a copy whose saved carry is not the one the gathered files give now, naming each issue whose carried phase differs.
A refresh is refused where it would take a pod line into `log.jsonl` or out of it, or restore a native line there.
Both refusals, and that of a copy that lacks a file its `raw.json` names, come before any write or request.
To pair the history carry with new work ends, first resume the collection without the two options, which reads its git wants again, and then add the carry to the directory that resume leaves.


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

- `--history-scope <file>` with `--history-scope-sha256 <hex>` retains only the listed files' pre-reach admission, adoption, phase, gate and leave observations of the listed issues, as step 1 describes.
  Neither flag may be given alone.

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

#### Resume a collection that stopped

A collection of several days takes hours, and a run that long meets things that end it: a read token whose grant ends, a pod that goes away, a machine that reboots.
Run the same command again with `--resume` added, and the same `--out`:

```sh
sh scripts/tokens-outer.sh "$TMPDIR/legion-sim" 'resume a recorded window for the simulator' collect \
  --resume --out raw/w1 \
  ... every other flag of the run that stopped, unchanged ...
```

The collection reuses every file the run before it left whole, and sends no request for what one of them holds: the pull requests, the timelines, the Actions runs, each issue's events, the gathered lines, and each repository's git readings and pair verdicts.
It takes the answers of its walk of the base branches from `collect-walk.jsonl`, which the run before it wrote each of them into as it read it, so a resumed walk sends no request for a commit that run had placed, and it walks no branch at all of a repository whose `merges/<owner>__<repo>.jsonl` it holds whole.
It takes the first issue listing and project-log discovery keys from `collect-issues.jsonl`, with each issue's first-read `parent` and `blocked_by` links, including links changed after the events' cutoff.
The collector writes that metadata before the dependent events file becomes reusable, and keeps it after the collection finishes; it is no input of the simulated window.
A resume sends neither a detail request nor an events request for an issue whose events file it reuses.
An issue with no reusable events file still gets a full detail and events read, and a 404 still records a missing issue.
The merge queue's settings are read again, except by a resume given the history scope of a finished collection, which keeps them, as step 1 says.
Every resume, including one of a finished collection, requires the gathered daemon source logs and their manifests at the configured paths.
It reads and digest-checks those files again to recompute physical phase carry and its lifecycle fences, even when `log.jsonl` and all carried files are whole.
It reuses gate and slot carry where present and recovers either missing file from those gathered sources.
Reused in-reach work lines stay unchanged; this scan does not replace them.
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
The git phase reads the stretches of each issue's work, and the issue each pull request is of, from the directory the collection has written by then — the daemon's log, each issue's Dispatch events and each pull request — through the very trace and the very attribution the reader of a raw directory builds its window with, so that every head that window's runs read is one this phase merges.
The collection reads no release record, so before the window's first part it reads no build: it keeps as work each start some build would read and each slot some rule would infer, and so it may merge a head where the record's build reads no work, but misses none a run reads.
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
A resume recomputes physical phase carry from the gathered files and the retained generation boundaries, even when an earlier phase carry exists.
A directory whose collection finished, which holds `raw.json`, is carried on as well: every file of it is whole, so the resume sends neither GitHub nor Dispatch a request for one of them, and it reads again what git failed to give, each repository a clone is given for now and each repository whose git file names a commit the clone holds now, writing `raw.json` again as it ends.
A resume given the history scope reads none of that again: it keeps every git file as it stands and runs no git command, as step 1 says.
For Dispatch, a finished directory's `raw.json.Files` inventory proves the completed events-file set, which the resume reuses and verifies against its recorded digests.
With first-read metadata, a plain resume retries missing issues and issues with zero kept events, unless it is given the history scope, as step 1 says.
It follows one hop of related links from those reads and walks parent chains from the saved discovery seeds, within the same 32-level bound.
An ancestor that now answers successfully is no longer listed as missing.
A refresh, or a finished legacy directory without first-read metadata, restores the recorded Dispatch set offline and preserves `missingAncestors`.
Older collectors did not record other missing issues or successful issues with zero kept events.
For those directories, standard output reports both the issue total and the missing-issue total as unavailable, with known missing ancestors labelled separately.
The collector does not invent historical counts or lost edges.
Such a resume carries the inputs that collection could not read into the manifest it writes, since the answers of its walk, which name some of them, went with the collection as it finished.
An input it reads again, as it reads the merge queue's settings each time, is listed as that read leaves it: no more where the read is answered, and with this read's own reason where it fails again.
A resume given the history scope reads none of them again and sends neither GitHub nor Dispatch any request, so each stays listed as `raw.json` listed it.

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
Gather the missing pod lines, earlier gate history, earlier slot grants and releases, physical phase changes and their lifecycle fences, then resume with `--refresh-logs` beside `--resume`.
Include the leaves, lingers, readmissions and hold releases that can invalidate an older phase, as well as the physical observations themselves.
Keep the original in-reach work lines: ordinary refresh corrects pod lines, not arbitrary work lines.
The lines of four native messages an earlier parser omitted are restored only under a manifest that binds them, as "Restore the native lines an earlier parser omitted" below says; a refresh without one refuses them as it refuses any other work line `log.jsonl` lacks.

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
It also recomputes `carried/phases.jsonl` from the supplied gathered files under the physical-phase and generation rules of step 1.
Each retained payload keeps its exact bytes and the digest of the complete source file.
An existing carried file remains owned and manifested even if recomputation leaves it empty.
Physical phase carry can change stretch ends and therefore git wants, which are collected again.
Run the resume or refresh before `collect git-wants --raw raw/w1`: that read uses the raw directory's saved phase carry and does not replace it.
Then follow step 3 for any new wants, fetch the missing commits or blobs, and resume again with the same gathered sources.
Cached git verdicts remain valid for their commit pairs, but new wants may require new reads or merges.
The reader seeds gates, slot holdings and physical phases without changing caps, parts, boots, down spans, last-line observations or kept-message types.


The launcher's lines are written again from the files given.
The provider's record and every answer of Dispatch and GitHub stay as the directory holds them: the refresh sends no request for an answer the directory holds, and its `--provider`, its window and every other flag must be the run's own.
Every git verdict remains valid for its commit pair and is reused.
Corrected stretch ends can require additional heads or merges.
Pod lines alone move no stretch end.
Changes to physical phase carry can change the reads built at those ends and the heads the git phase merges.
A refresh needs the directory's `collect.json`, a whole `log.jsonl`, and a completed Dispatch input set, recorded either in `raw.json` or in the completion record of `collect-issues.jsonl` if the collection stopped later in GitHub or git.
Every recorded Dispatch input must still be whole: a refresh sends no issue, listing or event request, even for an issue whose first read was missing or kept no events.
It writes `collect.json` with the paths given now only once the files given hold, so a resume after it names those paths.

#### Restore the native lines an earlier parser omitted

An earlier parser read nothing of four native messages, so a collection whose gathered lines it read lacks their lines:
`workflow: a person's decision on a tree waiting for its slot is kept for its architect's start`, `workflow: a session's decision on a tree waiting for its slot is not kept`, `admission hand-over` and `admission orphan`.
`--native-evidence-manifest <file>` beside `--resume --refresh-logs` restores them to a finished collection, and no other line:

```sh
sh scripts/tokens-outer.sh "$TMPDIR/legion-sim" 'restore the native lines of a recorded window' collect \
  --resume --refresh-logs --native-evidence-manifest native-manifest.json --out raw/w1 \
  ... every --log, --launcher-log and --log-manifest the manifest binds, and every other flag of the run, unchanged ...
```

Within the reach, each line of those four messages that the files give and `log.jsonl` lacks joins the log as a refresh's pod line does: as its first copy's bytes stand, at its moment, after the log's lines of that moment, and in the order the files give lines of one moment.
Every other line is held to the log as any refresh holds it, so a line of other work, or a line of the log the files lack or give otherwise, is refused.
The admissions before the reach stay out of the log: physical phase carry reads each as a tree exit, and `carried/phases.jsonl` is recomputed under the rules of step 1.
The migration tells on standard error, and `collect` prints on standard output, the lines it restored and the admissions before the reach by message, the newly named issues and their closure, and each change of `carried/phases.jsonl`.
It also names each phase candidate the carry rejects, whether or not `carried/phases.jsonl` held it before, with what fenced it: the exact line and the sha256 of its source, or the saved Dispatch event and the sha256 of its events file.

The manifest is a JSON object the operator writes from an audit of the window's files.
The collector checks it field by field and embeds none of its values:

```json
{
  "discoveryMode": "first_read_journal",
  "savedRawSHA256": "<sha256 of raw/w1/raw.json>",
  "project": "ACME",
  "from": "2001-03-05T10:00:00Z",
  "to": "2001-03-05T13:00:00Z",
  "before": "1h0m0s",
  "after": "30m0s",
  "sourceManifests": [{"path": "/gathered/logs/manifest.sha256", "sha256": "<sha256>"}],
  "daemonSources": [{"path": "/gathered/logs/daemon.jsonl", "sha256": "<sha256>"}],
  "launcherSources": [{"path": "/gathered/launcher/launcher.jsonl", "sha256": "<sha256>"}],
  "added": {
    "counts": {
      "workflow: a person's decision on a tree waiting for its slot is kept for its architect's start": 1,
      "workflow: a session's decision on a tree waiting for its slot is not kept": 0,
      "admission hand-over": 0,
      "admission orphan": 0,
      "total": 1
    },
    "lines": [{
      "class": "workflow: a person's decision on a tree waiting for its slot is kept for its architect's start",
      "identity": "<sha256>",
      "payloadSHA256": "<sha256>"
    }]
  },
  "preReachAdmissions": {
    "counts": {"admission hand-over": 0, "admission orphan": 1, "total": 1},
    "lines": [{"class": "admission orphan", "identity": "<sha256>", "payloadSHA256": "<sha256>", "sourceSHA256": "<sha256>"}]
  },
  "discoveryClosure": {
    "named": ["ACME-5"],
    "covered": [
      {"key": "ACME-5", "events": 0},
      {"key": "ACME-6", "events": 2, "eventsSHA256": "<sha256>"},
      {"key": "ACME-7", "missing": true, "events": 0}
    ]
  }
}
```

- `discoveryMode` is `first_read_journal` for a directory that holds `collect-issues.jsonl`, and `legacy_finished_event_closure` for a finished directory of an older collector that holds neither that file nor a part of it.
  A mode that is not the directory's is refused, either way.

- `savedRawSHA256` is the sha256 of the directory's `raw.json`, which must be there: the migration carries on a finished collection alone.
  A migration writes `raw.json` again, so a second one under the same manifest is refused before it writes or adds anything.
  The directory must also hold every file that `raw.json` names: the migration keeps each saved answer as it stands, so a finished directory that lacks one is refused.

- `project`, `from`, `to`, `before` and `after` are the window's.

- `sourceManifests`, `daemonSources` and `launcherSources` list every `--log-manifest` file, every file `--log` names and every file `--launcher-log` names, in the order the collection reads them, each by its cleaned absolute path with the sha256 of its whole bytes.
  A file missing, not given, not listed, in another place of the order or of other bytes is refused.

- `added` lists each line the migration restores within the reach, and `preReachAdmissions` each admission line before the reach, once by its identity, the sha256 of the line's members in one order, its first copy standing for the others.
  Each gives its message, the sha256 of its payload's bytes and, before the reach, the sha256 of the file its first copy came from.
  `counts` names every message, a zero included, and `total`.

- `discoveryClosure.named` lists each issue the restored lines name that the collection's first read did not, or in the legacy mode each issue they name, and `covered` each issue of their closure with its saved outcome: `missing`, no events, or its count of saved events with the sha256 of their file.

The closure is the walk a fresh collection makes of the named issues: each of them, its blockers and children one hop away, and the parent chain of each of those up to 32 levels.
The migration walks it in the saved directory alone and sends no request.
With `collect-issues.jsonl`, an issue's links come from its first-read record, its `parent` and `blocked_by`, and from its saved events, `payload.child_key` among them, as a resume derives them.
Each covered issue needs its first-read record: a recorded missing outcome stands as it was read, and so does a first read that kept no events, whose recorded links the walk follows.
An issue with events needs its `events/<KEY>.jsonl`, whose bytes match the sha256 in `raw.json` and end at a line's end, each line an event of the issue in rising seq before the inputs' end, as many as its record counts.
In the legacy mode the links come from the saved events alone: each covered issue needs such an events file, and an ancestor alone may instead stand in `raw.json`'s `missingAncestors`.
A legacy directory never recorded detail links newer than the events' cutoff, or the other issues Dispatch did not have or that kept no events: the migration invents none of them and claims no equality with a fresh collection.

Every check runs before the collection's first write and before any request.
A refusal names what differs and leaves `log.jsonl`, `collect.json`, `raw.json`, the carried files, each part file, `collect-issues.jsonl` and `collect-walk.jsonl` as they were.
The files given are read once, and the refresh writes what that read held.
Every answer of Dispatch and GitHub and every git verdict the directory holds stays as it was.
So do the merge queue's settings, which an ordinary resume or refresh reads again: the migration sends no settings request and keeps each `rulesets/<owner>__<repo>/<branch>.json` the directory holds byte for byte.
The restored lines and the recomputed carry can move stretch ends, so run `collect git-wants --raw raw/w1` after the migration and resume for any new wants, as after a refresh.
An ordinary `--resume`, given the files the migration was given, carries the migrated directory on.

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
Link waits start only in an evidenced workflow flight; an architect turn alone establishes no such flight.
Native kept-person and session-decision observations of a root waiting for its slot establish queued state, retaining the decision's issue and root separately.
Design activity before that root's first workflow start retains its turns, pods and gate registrations, but supplies no admitted segment, phase start, slot or flight.
An established earlier or carried start remains valid after its slot is released.
Unestablished start or lifecycle history is incomplete input, not a started or unstarted default.
Only dependent numeric readings are omitted and written as null; independently valid work can continue.
An admission judgement that needs the missing lifecycle state refuses the run with the field and interval.

Seven of the daemon's lines name the observation they record in `observation`: `workflow: GitHub's merge state of a pull request was read`, `admission: a pass moved slots`, `workflow: the conflict rule was evaluated`, `workflow: the conflict state at a phase entry`, `admission: a delivery rank decision was taken`, `admission: the delivery rank is unread` and `admission: the delivery rank state at the daemon's start`.
Another line's attribute of that name, such as the one `wake: could not stamp a resume` writes, is no id.
The daemon commits the id with the observation and writes the line after the commit, so a stop between the two writes the line again at the next start, under the same id, message and meaning, with only its own `time` later.
`collect` reads each line that names an observation once every gathered file is read: in the order the daemon wrote them, the gathered order breaking a tie, the earliest-written line of an id is the observation, and a later line of the same id, message and meaning, whatever its `time`, reaches no carry and no `log.jsonl`.
So the repeat after the reach of an observation that no carry holds, such as a merge-state read before the reach or a pass whose slot was released before it, is dropped too, and the order of the gathered files changes nothing.
Each observation's line keeps its gathered place among the lines of its moment: a grant and a release written at the same moment leave the slot carry, the history carry and `log.jsonl` in the gathered order.
`build` counts one observation per id in the same way, in the order it reads lines, the history carry, then the slot carry, then `log.jsonl`, which `collect` writes in that written order.
The one line both carries hold, at the same `time`, is one line.
An id on two messages, or on two lines that say two different things apart from their `time`, refuses the collection or the window, naming both lines; `build` also refuses a line written before a line of its id that it read first, which no collection writes.
A slot carry line that is a later line of an observation is refused too.
A line with no `observation` is one observation of its own, as before any release wrote the key, and a line with an id is never a later line of one without, nor one without of one with.

Before the log reach, `build` reads each saved Dispatch observation in sequence under the source build established by a separate release record.
A status move out of the workflow ends that run unless a later daemon write proves it was set back, or retained native activity contradicts the exit before the next status change.
The production check a merged root's `done` exit opens does not contradict that exit; its other activity still does.
A carried slot grant or physical phase stands at the reach, so it contradicts an exit that no later status change fences.
A child moved to `todo` under a live tree starts its next generation even without an earlier leave.
A lingering or done root re-enters when a newer observation shows `todo` and the `legion` label; adding that label can supply the observation.
The same status or label arrival makes a child whose tree is no longer live a root of its own.
A boot listing's snapshot of that arrival only records the child: no read build's boot listing makes an orphan.
Under a build whose readmit records no tree the issue left, as each of the six early builds' does, that orphan leaves no hand-over mark.
Candidate builds that differ there decide the orphan on the tree the release stored for the child and on the entry's tree: where those are the same tree, the run is read and only the mark is incomplete; where they differ or the stored tree is unproved, the re-entry is incomplete.
Those early builds still decide orphanhood on the stored tree below: a live stored tree keeps the child in that tree, and an unproved one leaves the transition incomplete.
Under any other read build, the mark before the reach takes the tree the release stored for the child, as below, and the orphan stays incomplete where that stored tree is unproved or differs from the tree whose liveness decided it.
Inside the reach, an orphan's former tree is the one the native leave of the run directly before it names at that leave's instant, where the observation that brought the issue back opened the orphan's run and handed it over and no membership move came after the leave; the earlier run keeps the tree its entry has.
A conflicting native tree that no entry or generation-fenced leave holds leaves the orphan incomplete.
With no native membership line, the fallback is the tree the release stored when it recorded the child: its parent's stored live tree at that instant, deriving the parent's tree by the same rule.
A later Dispatch reparent does not change that tree; only readmission, including hand-over or orphan carry, and adoption do.
The fallback needs complete saved observations with no intervening readmission or adoption candidate, or native membership that resolves the candidates before it; otherwise the input stays incomplete.
A reparent after the record is an adoption candidate only under a build whose readmit records the tree an issue left, since only those builds adopt; where candidate builds differ there, the stored tree is read only where the new parent's stored tree is the same tree, which every candidate then keeps.
A first observation is a fresh root only where no earlier todo, which the daemon may have recorded as a child, and no gap in the saved sequence comes before it.
The handover's `source` identifies `native-leave`, `native-line`, `stored-tree` or, for an explicit `admission hand-over` line, `native-handover`.
An unresolved orphan has an unreadable input whose reason starts with `orphan former tree incomplete`: an `unplaced-queued-root` inside the reach, a `reentry-history` before it.
A hand-over line with no generation entry of its issue starts its reason with `hand-over incomplete` instead.
These fields let the census count the outcomes without changing the earlier run's tree or inventing an admission.
Under a read build, a move to `in_progress` and a `todo` on a root that neither lingers nor stands done open no generation.
A daemon can start a root's linger without writing a Dispatch status, so after an active status only a carried physical phase of the root's run standing at the `todo` shows that; without one, the `todo` stays incomplete.
A `workflow: linger closed the tree` line whose `workflow: tree lingers` line falls before the reach still bounds the root's run that stands at the reach: the linger stands from that run's exit the record applied, else from the reach, and from the reach too where an undecided transition of the root follows that exit; only the unknown history after that ends.
Any native line of the root inside the reach before the close refutes that linger, apart from the slot releases, pod releases, gone pods, suspends and process ends its close-down writes and the production check a merged root's leave opens, which the close waits for: the check's own lines, other than one saying its issue runs again, and its role's launches, pod starts, turns and claim or start failures.
The build in force selects that check role: `tester` from v19.49.1 through v22.16.2 and for rule `main`, with or without parameters, at a commit the table does not read; `implementer` under the a4afc224 family and five early builds; e614c109 has no check.
At `0101acdf` (`legion-v26.39.2`), `9d1aabcf` (`legion-v26.108.2`), `4803fa09` (`legion-v26.112.0`) and `fca92741` (`legion-v26.134.1`), configuration permits `production_check=off` and an open check keeps its stored role, so retiring or excusing a claim line requires an observed check opening or look naming that role with no intervening check close, new run or differing generation.
All four commits also open a retro after close on a `done` exit, so an explicit `workflow: the retro after the close opened` line does not contradict a pre-reach `done` exit, while an unqualified worker turn remains unread.
Retained retro reports and bound endings name their own run and agent.
An end of another run or agent closes no current retro, and a terminal line without its identity leaves the corresponding check turn's retirement incomplete.
An unread build or candidate builds that disagree prove no check-role exception.
A carried physical phase of its run refutes the linger too; the close then stays unplaced.
A `workflow: production check closed` line retires the left issue's open turns in that role, asked of each open turn's own role; where the builds in force cannot be read, or disagree on whether the check runs as a turn's role, that turn is instead marked `endUnknown`, with a `turn-end` unreadable input naming it, and only the turn's own end line, `supervise: a turn ended`, clears that mark, since a suspend, a process end, a leave or a later turn on its claim shows only that it had ended by then; a turn every build reads as no check's stays open.
A run refuses, and a scorecard withholds, whatever reads such a turn's length or end, rather than running the turn to the window's end.
Native adoption records the member's new generation beside the tree move in `timeline.entries[].trees`, without adding a workflow entry or moving its work records.
A root's promotion re-enters each recorded `todo` member of its tree that stands done, with no Dispatch event of its own.
Inside the reach the root's `admission: slot taken` line shows that promotion when the root's run began after the reach opened, rather than standing at it, and the line is the run's first grant with no phase move of the root before it, since a promotion comes before every phase move of its run; the member re-enters there when its own history shows where it stood.
Otherwise the member's state is unknown from that line, or from the root's readmission or undecided `todo` when that falls before the reach.
With a history carry, `build` reads its lines among the saved Dispatch observations in time order, for the scoped issues that have saved Dispatch events; every other issue reads as without the carry.
A carried `workflow: issue left the workflow` line is the native leave of the run it ends: the run exits at its time, not at the Dispatch write of the same status, whatever the release, actor or claim that write alone would need, and the leave's `source` is `carried`.
The daemon writes a leave for every status out of the workflow that differs from the one it holds, so each carried leave is the leave of the Dispatch exit of its own status between the observation before that exit and the next status change: the first exit's leave ends the run, and a later exit's leave is a re-leave of an issue already out, which changes nothing.
In a run with a Dispatch exit before the reach, a leave of another status, a leave outside every exit's interval, or two leaves in one exit's interval leave the run's end incomplete, and neither its exits nor those leaves are applied.
A carried leave of a run no Dispatch exit before the reach ends, such as an operator's leave, which writes no status, is that run's native leave.
Its tree serves a later orphan's former tree under the fences above.
A carried line of the issue between a Dispatch exit and the next status change, with no carried leave, contradicts that exit as other retained activity does.
A carried gate line is a gate event, so a registration supplies `ran` and nothing of the lifecycle or of a first-run anchor.
A carried phase move that proves its run had started, or a pass's `first_phase` grant, shows physical work at its instant: the run's unknown start ends there, and a `first workflow-run start anchor` span begins there; no visit, segment or slot is replayed.
A move proves the start under the build in force at it where it leaves a phase that build's run stands in only after its start, or where it is that build's start, its move out of `admitted`: into `planning` under the v19..v22 and untagged builds, into any working phase under `0101acdf`, into any working phase or `step` under `9d1aabcf`, `4803fa09` and `fca92741`, and into any first step under `main`.
A move out of `held`, `awaiting_person` or `awaiting_children`, a move out of `admitted` into any other phase, and a move under no build the release record names and the reader reads prove nothing.
At `9d1aabcf`, `4803fa09`, `fca92741` and the reader's HEAD profile (rule `main`), a multi-task `workflow: phase changed` line carrying `task` and `issuePhase` retains the task transition in `timeline.taskMoves` and reads the physical standing from `issuePhase`, including in `carried/phases.jsonl`.
A task reaching `done` does not fence its root or members while that aggregate stays open.
The task's native admitted-to-working start proof survives an aggregate change or an unchanged aggregate; it starts no work before the retained observation.
Physical carry seeds initial state only, invents no earlier aggregate `from` and gives a task-only move no ready mark.
A missing `issuePhase`, an unsupported emitter, an unread build or missing standing phase leaves the relevant input incomplete.
The same rule decides whether a native move inside the reach, or a phase that a visit stands in from the reach on, is work at its instant: it is where that move or an earlier one of the same run proves the start, so a move into or back out of `awaiting_children` is work only once the run's start shows, and a start from an earlier generation of the entry, before a native adoption, proves nothing of the later one.
Where no build can be read there, the move keeps its work segment, and its start is a `workflow-start` unreadable input with reason `unread-build`, naming the instant and why: the run's start before it stays unknown, and a run refuses where it needs that start.
Another grant is no worker-start observation, and a phase move also records native membership and promotion proof.
A carried line numbers the issue's run only where its writer defines the field as that run: a `runGenerationAttrs` message, a children wait, or an adoption, which numbers the run from its move.
An accepted hand-over or an orphan line numbers nothing, since `linger` is the lingering tree's generation and the orphan line carries none; where the run open at it is not the one its handing-over observation opened, the readmission it shows stays undecided.
The scope's coverage counts retained lines and marks no boundary of complete coverage, so a line missing from the carry proves nothing.
A line the gate or phase carry also holds, with the same source digest and payload, is read once, through that carry.

Supply the independent release record with both flags:

```sh
"$TMPDIR/legion-sim" build --raw raw/w1 --out w1.json.gz \
  --release-record releases.json --release-record-sha256 <expected-sha256>
```

The file is a JSON object whose `spans` array has the following shape.
The reader also reads the optional top-level `boots` array; other top-level fields can hold the deployment audit and are not read.
Each `boots[].at` is the completed `legion daemon started` instant, not the process's first line or an apply start.
A boot entry creates a checkpoint only when its `at` exactly matches a running span's `from`, including nanoseconds.
`build` refuses a boot entry without its `at` timestamp.
Without `boots`, only started lines in the window's log supply boot evidence; a running span's start alone proves no completed boot.
Fields inside a span and its builds are checked strictly.

```json
{
  "boots": [{"at": "2001-03-05T06:00:00Z"}],
  "spans": [{
    "from": "2001-03-05T06:00:00Z",
    "to": "2001-03-05T09:00:00Z",
    "daemon": "running",
    "builds": [{
      "commit": "958173da0ea4cd03290a1964edf9eb92e6685200",
      "release": "legion-v20.42.5",
      "image": "example/daemon:build"
    }],
    "evidence": ["deployment record citation"]
  }]
}
```

Spans are half-open, ordered and non-overlapping.
Only a full source commit selects a read transition table; a tag or image is descriptive.
A running span with no builds, an uncovered instant or an unread build leaves the release unknown.
Where the record names more than one candidate build, a reading is read only where the reader holds each build's rule, each build's code has the phase the question asks about, and all give the same answer to that question; their whole rules need not match.
The window's `agreedReadings` counts the readings two or more candidate builds decided this way, once for each issue, instant and question: slot questions, the start of a run, whether a line, or a turn open at the check's close, is the production check's, whether a tree is live when a child is recorded under it or re-enters, and whether readmit records the tree an orphan left.
A stopped span instead sets `"daemon": "stopped"` and `"catchUp": "replay"`, `"snapshot"` or `"unknown"`.
Replay applies its events in order at the next running span's start, under that span's builds; a snapshot applies only the final issue observation there.
An unknown catch-up path remains incomplete, and so does a snapshot under a build whose boot-listing path was not read or is not modelled.
A span with `"daemon": "unknown"` is one no record bounds: every transition in it remains incomplete, whatever image candidates its `builds` list for its readers.
A native line of the window's log that falls inside a stopped span is read under the builds of every daemon process that may have written it, since a line names no process.
A process may have written it where its first line, by the boundary that finds the window's parts, is at or before the line, and its own `legion daemon stopped` line, if it has one, is not before it.
A `legion daemon stopping` or `stopped` line names no process either, so it is a process's own only where exactly one process can have written it: one whose first line is at or before it, that has not stopped before it, and that has no line of that kind yet; where two or more can, it is none of theirs, and each stays a possible writer.
A process with no `stopped` line may run on after its pod is gone, so it stays a possible writer of every later line in a stopped span, and a line inside a new process's startup interval is not that process's for that reason alone.
A process that never logged a stop line also leaves every later process's stop lines with two possible writers, so none of them is credited and every later line in a stopped span has both processes among its writers.
A process that has logged `legion daemon stopping` by then takes the builds of the running span it ran in, a process whose `legion daemon started` line comes after the line takes the builds of the running span that line opens, and any other takes the builds of the running span that holds its started line, or none, which leaves the line unread; a span's candidate builds are all its process's.
An old process whose started line is before the window's log takes the running span just before its `stopping` line, which can list more candidate builds than the process ran, so it can leave more lines unread but never reads one under a build no candidate ran.
The line is read only where the builds of all its possible writers give the same answer to the question asked; otherwise it stays unread, and its unreadable input names the instant, the processes and their builds.
Two processes that ran the same commit give one answer, so they decide no reading by agreement.
A Dispatch event inside a stopped span, and a carried line from before the reach, which the window's log gives no process boundaries for, stay unread, and reading these lines decides nothing of any stop's catch-up, which stays unknown.
The window's `stoppedSpanLines` counts each instant of such a line that a reading asked a rule at, once.
It is `unread` where the window keeps an unreadable input that rests on a reading left unread there: a slot rule's input carrying its reason; a run start's `workflow-start` input, for every unproved visit of the run that start rests on, though it names only the first; a turn's `turn-end` input carrying its reason; or the contrary-activity input of a root's `done` exit, the only exit a check's line can be excused from, whose detail names the line and why whether it is the check's cannot be read.
Otherwise it is in its writers' bucket where some reading answered its question there, even a reading the reader later discarded, since that answer was decided: `old`, `new` or `running` for one process that was shutting down, starting, or neither, and `several` for several possible writers whose builds agreed.
An instant that neither answered nor left a kept input, and a line that asks no rule, are counted nowhere.
The SHA-256 is checked before the file is decoded and retained as `rawFiles["release-record"]`.
The record changes no window part, manifest or saved event.
Without the record, historical releases remain unknown; the first window part is never extended backward to fill them.

Every instant before the window's first part, before the reach or inside it, reads its build from the record, and every instant from the first part on reads the part in force: its commit where the reader reads it, else its release's tag, else HEAD where its rule is `main`, with or without parameters.
Before the first part, each question the reader asks, whether a line, or a turn open at the check's close, is the production check's (asked of that line's or turn's own role, so builds that run the check as different roles still agree where none of them runs it as that role), whether a tree is live when a child is recorded under it, whether readmit records the tree an orphan left, whether a move shows that a run had started, and each slot question, goes to every build the record names in force there, with the same inputs.
From the first part on, the slot rule is the part's own rule; before it, each build's frozen rule reads its admission code: 9542c6fb and e9be5bb3 under `legion-v19.57.3`, 52b3cf5c and 958173da under `legion-v20.42.5`, bafd3618 and 2d3d7333 under `legion-v22.14.1`, `0101acdf` under `legion-v26.39.2`, `9d1aabcf` under `legion-v26.108.2`, and `4803fa09` and `fca92741` under their approval-bound slot rules (`legion-v26.112.0` and `legion-v26.134.1`).
For these four v26 profiles, only the full 40-hex commit selects the build; their release labels select no profile.
The older `releaseCommits` fallback for the six v19..v22 labels remains unchanged.
At `4803fa09` and `fca92741`, keeping a slot in `accepting`, `retro` or `merging` depends on a live persisted approval binding and held-before-retro state that raw logs do not carry, so slot inference there stays explicitly unread as a missing runtime fact.
At all four v26 commits, snapshot catch-up remains unread because `applySummary` can defer or reject stale listings.
At `9d1aabcf`, `4803fa09`, `fca92741` and the reader's HEAD profile (rule `main`), a committed `workflow: the next change of an issue starts` line opens the named issue generation at `admitted` in its tree, keeping the tree's design gate anchor.
At `fca92741`, a retained native matcher line can independently identify that write's Dispatch event by `write_id` and the matched write sequence.
Only that proved match is consumed without another status move, even after phase, leave or new-run progress.
An actor/status resemblance proves no match; absent identity follows the ordinary status path and its existing uncertainty fences.
The earlier two builds have no marked-write matcher.
The HEAD profile keeps `markedNextChange` off and refuses a marked write.
At `9d1aabcf`, `4803fa09` and `fca92741`, `outbox supervise row serves an earlier generation; finished without acting` computes `current` with `GenerationOf(op, role)` (tree run for a root architect start) and `admission: the controller was told a root's architect has stalled` logs `TreeRun()`, so those fields do not number the issue's own run where they name the tree run; `outbox issue branch serves an earlier generation; finished without acting` still names `issue.Generation`.
For all four v26 profiles, historical tree liveness distinguishes a lingering root, a native person wait, a positively observed queued root, and the lifecycle's workflow authority with no cleanup reservation.
An admitted or working visit, a slot row or a gate registration alone supplies no lifecycle state.
The reader can use a retained person-wait or still-applicable queued-root observation; otherwise missing lifecycle authority, cleanup, gate or hand-over facts leave the child-record/re-entry judgement incomplete.
This does not change legacy profiles or make a done leave prove that the lifecycle closed: an open retro can keep it alive.

The collector's ordinary `log.jsonl` filter does not keep `NativeRunObservation` messages such as next-change openings, retro openings/endings, check openings/looks or marked-write matcher lines.
The bounded history carry also selects no such workflow message; it selects admission, adoption, phase, gate and leave evidence only.
A supplied raw directory can contain those observations, and an admission-prefixed observation can survive an eligible pre-reach history source, but support for reading them does not establish that an ordinary collection retained them.
No source filter or collection route supplies the missing lifecycle, rank or per-read conflict facts.
Untagged 9689e2c5 keeps its own rule: the slot stays in every phase but `done`, the merger's ready mark and a link or children wait give nothing back, and a root gives its slot back while it waits on a person.
The untagged a4afc224, e54a89b1, 99675809, d44d3a69, d9aee5bf, 39b51494, b0cc910f, d86f8de8, 8109a38d, 571f729b and cc5dd886 have 9689e2c5's slot code, so they keep the same rule.
The untagged e614c109, 59214edf, 7d025708 and 3bab1a8a keep the slot in every phase they have but `done`, and give it back only at `done` or at a leave.
The untagged 356d642d and 8298fc71 have no frozen slot rule.
Every untagged build's waiting line holds only tree roots, so under one a member of another issue's tree holds no slot in any phase, and the reader infers none for it where it reads that build's rule (356d642d and 8298fc71 leave the slot unknown); every tagged release, and HEAD, holds a child in its line as a root does.
Whether the issue is a member at an instant is read from the tree its entry stands in then.
A build answers no question about a phase its code does not have.
The pre-v26 read builds have no `awaiting_children`, `step` or `verifying`; `0101acdf` has `awaiting_children` and no `step` or `verifying`; `9d1aabcf`, `4803fa09` and `fca92741` have `awaiting_children`, `step` and `verifying`; 52b3cf5c, 958173da, bafd3618, 2d3d7333 and the four v26 commits have no `awaiting_merge`; e614c109 has no `accepting`; and e614c109, 59214edf, 7d025708, 3bab1a8a, 356d642d and 8298fc71 have no `awaiting_person`.
So before the first part, a move into or out of such a phase under such a build leaves the slot reading or the start unread, naming the phase and the build: the record's build there is in doubt.
A slot the reader infers where no slot line names one ends where the rule in force first gives it back, read in time order, before the window's start as after it: at a move into a phase the rule keeps no slot in, at a merger's ready mark the rule gives it back at, or at a link, children or person wait the rule gives it back for.
Every frozen slot rule gives the slot back at a move into `done`, and from the first part on every rule also gives it back at a move into `awaiting_children`.
A reading whose input is a reading the reader could not read stays unread too: a link wait in a stretch of flight whose start the reader could not read gives no answer whether the slot goes back for it.
A slot inferred at the window's start that a ready mark or wait gave back before it stands again from the end of that visit to merging or that wait, where a worker's turn after it shows the slot taken again.
A slot read again from the end of an earlier one, the issue's own native release among them, meets a ready mark its visit to merging still holds there, and a wait that still stands there, at that end, asked of the builds in force there, so no slot is inferred from a release a build wrote at a mark it gives the slot back at.
Such a slot is a take at that end: whether it stays in the phase of the visit that end falls in is asked there too, of the builds in force there, and whether it stays in a phase is never asked at that visit's entry or an earlier visit's, so no slot is inferred from a release a later build wrote in a phase it keeps no slot in, though an earlier build kept one there.
A ready mark gives the slot back only under a build that reads marks, asked where the slot meets the mark, so a later build that keeps a slot in merging and reads no mark may take the slot again after a release, where a worker's turn shows it.
Every standing phase, standing merger ready mark and standing wait of an inferred slot, from the reach or from a later start, is rechecked while it continues (up to its exit or end, bounded by the window's horizon when open) at each completed-boot checkpoint after its own instant, because the new build's boot admission reconcile runs before `legion daemon started` and releases any standing slot it does not keep.
A checkpoint is a release-record running span's start that is a `legion daemon started` line (from the window's log or the release record's `boots`), or a window part's matched boot's `legion daemon started` instant (`boot.Started`, never its earlier first-line `part.From`), where the project is not paused there; an apply start with no started line and a paused boot prove no release.
The pause check uses only pauses observed from the log reach onward; the release record supplies no earlier pause history.
A build whose reconcile does not release that kind of standing slot (a roots-only build's reconcile does not release an already-held member slot), or whose candidate builds disagree on the question there, ends nothing there; disagreement leaves the slot unknown, and crossing an `unknown` daemon span or an uncovered gap before the first part still records its unread reason unless a later unambiguous give-back ends the slot before the window's start.
For a slot inferred at the window's start, the rule at that start is read only where a wait that some rule gives the slot back for stands there; a rule the reader cannot read in the checks of whether the slot stands at that start and where it starts makes the slot unknown where it stands, and is no unreadable input where no slot stands.
A slot inferred after a slot taken back for a wait was taken again at an instant the record does not show, before the worker's turn that shows it and so before the window's start: the return to the line it ended falls outside every measured span, so the line wait stays measured.
Where no build can be read, from a missing span, an unknown or stopped daemon, an unread build, a build no frozen slot rule reads, a build whose code has no phase the question asks about, or candidate builds that answer the question differently, each reading that needs it is an unreadable input naming the instant and why.
A slot the reader would infer there under some rule is kept as a slot span marked `unknown`, with that reason and an `unplaced-slot` input, from where the slot would start until a rule the reader reads, or every rule, gives it back, or the issue's next slot line, leave or move into `done`, whichever comes first; a rule the slot would need only after that give-back is not read, so it makes no slot unknown and is no unreadable input, nor is a rule read only before a give-back at the reach, or only before an earlier give-back for a slot inferred at the window's start.
A slot line that grants the issue a slot before that give-back shows it held none, so no slot is kept there, known or unknown.
It is no held slot and no missing one: the record's measures that read slot holdings, `waitOnlyForSlot`, `startedWithoutSlot`, `pastReview`, `priorityTaken`, `waitingPods` and `slotHours`, are withheld over its time, and `lineWait` too where it stands between a slot taken back for a wait and a slot line at or after the window's start that takes one again; a run that enters the issue with it standing at the window's start refuses, and work such a slot would start keeps its segment with its start unread.
An open turn whose retirement at a production check's close cannot be read is marked `endUnknown`, an orphan's former tree stays incomplete, and a work start keeps its segment with its start unread, as above.

Missing labels, tree liveness, actors, session claims, historical releases or catch-up paths remain unreadable inputs, as do candidate-build disagreements.
A native generation belongs only to the issue named by its `issue` field, apart from the tree's own linger lines, which number that root.
A member's `tree` field does not number the root, and a supervisor's generation counts launches rather than issue runs.
Counting between numbered runs requires complete status, observation, hand-over, orphan and adoption history.
Otherwise the generation is `0` with `generationState: "unanchored"`; conflicting native numbers or counts use `"error"` and choose no number.
A change of tree after a run's first native sighting of one breaks that counting, since an adoption whose line no collection keeps can raise the generation there; the first sighting only corrects the tree inferred from Dispatch.
A native leave that names another tree than its run stands in, after an earlier native sighting of that run, breaks it the same way, though the leave's tree changes none of the run's trees.
Reconstructed entries and leaves retain their source: `dispatch` with its event sequence, `promotion` for a member its root's promotion re-entered, or `carried` for a leave the history carry holds; entries also count the native generation lines that confirm them.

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

- `legion-v26.39.2` is commit `0101acdf`: priority-banded and P0-outside-cap admission, children-first phase stops, merge-forward conflicts with testing/reviewing continuing without a merge request, post-close retro, serial retro before merge, and slots through review without `step` or `verifying`.

- `legion-v26.108.2` is commit `9d1aabcf`: adds `step` slot retention and excludes `verifying` children from holding their parents, still without approval-bound past-review slots or parallel retro.

- `legion-v26.112.0` is commit `4803fa09`: adds approval-bound past-review slots (`accepting`, `retro`, `merging`) and per-run `retroBesideMerge` state (`timeline.retroLines`), refusing cross-rule retro reshaping where a run's persisted line is absent.

- `legion-v26.134.1` is commit `fca92741`: retains those rules, adds running-check conflict deferral, and orders the line from retained Dispatch delivery-rank state (`rankReads`), holding promotion on unread or expired decisions, falling back to the frozen pre-rank order only on the explicit no-route unread reason, and refusing when no rank state covers a non-empty line.

Each takes the same parameters:

- `cap=<n>` is the most slots below P0 the rule gives at once, in place of the window's own cap.

- `p0bound=<n>` is the most P0 issues holding a slot outside the cap, in place of the window's own bound.

- `waits=<value>` is which waits on another issue give the slot back: `none`, `link`, `children` or `link,children`.

- `signals=<value>` is how a start below P0 is admitted by the signals: `off`, or `ceiling` for a rule that holds a start while a signal stands at or above its limit.

- `limit.idle`, `limit.queue`, `limit.provider`, `limit.kills` and `limit.approvals` are those limits, one for each signal.
  A limit with `signals=off` is refused, so a run that sets one says `signals=ceiling` too.

The four v26 policies act on conflicts only at qualified merge-state reads and actual native phase entries, never by arming the legacy round-end rework loop.
A single `CONFLICTING` read records a first-read confirmation attempt; a second read on the same head and base branch name at least one minute later confirms it, and an already-confirmed head is decided again on later reads.
Stale-head reads and explicitly timed reads older than the qualified native `stateReadAt` change neither tracked PR state nor conflict work, including when the answer is `MERGEABLE`.
A qualified read or entry's own `stateReadAt` governs its read-state lifetime, including zero after a head move or reopen; an older cached snapshot cannot override it.
Cached freshness applies only to the same head with no intervening retained head move, including a move away and back.
The window retains head history but no pull-request reopen timeline, so an unqualified read that would be dropped only by a cached same-head stamp refuses with `missing-conflict-input`: a reopen at that head could have cleared the stamp.
A read with no native `readAt` bypasses the time guard, uses the engine clock for confirmation and leaves the current lifetime's read stamp unchanged.
When `ConflictNeedsMerge` returns no reason, task steps continue at that head with no scheduled round-end loop.
Merging requests a merge first; a completed technical review at the conflicting head has its own earlier branch; testing, an unfinished reviewing round and retro ask for nothing; and a task whose merge follows acceptance waits for merging.
Unread native base rules and a strict base request a merge before the required-check branch.
Only `legion-v26.134.1` defers that last branch while the head's rollup says `running`; an observed native unread rollup is not running.
Before asking, the four policies enforce the native `MergeForwardStands`, PR-open, open-ask and `TreeLingers` fences: `legion-v26.39.2` reads phase positions on the task line, while `legion-v26.108.2`, `legion-v26.112.0` and `legion-v26.134.1` read the task's actual placement rank.
Actual phase entries (`timeline.moves[].conflictEntry`) clear only their own task's PR ask in implementing.
Entries into testing and reviewing withdraw open implementer asks even if still owed, subject to `TreeLingers`; other phases withdraw only unowed implementer asks and keep owed asks without repeating them.
Merger asks are not withdrawn, and a confirmed conflict is reconsidered on an open ask or an entry into merging.
`timeline.mergeStateReads[].task` must exactly equal `conflict.state.task`, and `timeline.moves[].task` must exactly equal `conflictEntry.state.task`.
An empty or omitted task names the unnamed task, not a wildcard for all tasks.
A move with no `conflictEntry`, whose entry line is missing or pairs with nothing, acts only on tracked state of its own task, as the daemon reads only the entered task's pull request: a named task's state for a move that names that task, and the unnamed task's for a move that names none, as in a run with no plan rows.
Where exactly one of such a move and a tracked state names a task, their task is not established, since the daemon's phase line names a task only for a plan of several and a read no rule line names carries none.
Such a state is never selected or changed from the move: it refuses with `missing-conflict-input` where the entry could act on it, at an implementing entry where it is unknown or holds an ask, and in a phase that needs an entry where it would need one.
A `conflictEntry` with `noPullRequest` is an entry whose own task has no pull request while another task has one, which the daemon does nothing at: it acts on no tracked state and refuses for none, in implementing as in every other phase, once its `evidence`, `at` and `phase` identify the move.
Without retained PR identity, an implementing entry clears an ask only when its own task's tracked PR is unambiguous, and refuses otherwise.
In `legion-v26.39.2` and `legion-v26.108.2`, accepting waits for merging only when the first accepting phase on the retained task line is immediately followed by retro.
In `legion-v26.112.0` and `legion-v26.134.1`, accepting waits when it is the last step after removing at most one trailing merging phase and then one trailing retro phase.
Neither predicate removes retro or merging phases elsewhere on the line, and a missing task line remains incomplete.
For a parent held for its children, the conflict predicates read the hold's `from` phase in `legion-v26.39.2` and `legion-v26.108.2`, refusing when that phase is missing.
In `legion-v26.112.0` and `legion-v26.134.1`, they read `retro` instead.

Where a read or entry judgement needs historical facts, `timeline.mergeStateReads[].conflict` and `timeline.moves[].conflictEntry` supply independently retained native inputs, bound by `evidence`, time, head/base or move identity, and explicit `state` (`issue`, `generation`, `task`, `currentHead`, `base`, `pullState`, `conflictHead`, `first`, `ask`, `stateReadAt`, `taskLine`, `place`, `lingers`).
Within a matched read input, omitted `rules` means the native read had no readable rules; omitted `headChecks`, `green` or `results` means the corresponding fact was not retained; an explicit empty `headChecks` is the native unread summary.
Within a present `state`, omitted `first` or `ask` means proven native absence on the PR record, not silence from the log.
Conflict scope uses the entry's effective generation at the recorded read, native phase-entry or current work coordinate, including membership changes within one entry.
A known generation change expires earlier tracked conflict and ask state; an unknown or erroneous membership generation supplies no fallback to the entry's initial number.
Absent or mismatched read or entry inputs refuse with `missing-conflict-input` only where the branch needs them; Actions workflow history is not a complete status-check rollup, and an elapsed worker segment or `MergeForwardRound` does not prove a native ask or entry.

`build` fills both inputs from the daemon's two conflict lines, which no frozen build writes, and manufactures neither where no line names it.
A `workflow: the conflict rule was evaluated` line at the site `merge-state-read` fills the `conflict` of the one read of the same issue and pull request whose head, base commit and read time equal its answer's (`read`), at the generation the line names, and sets that read's `task` to the line's.
That `conflict` holds the answer's head, base commit and read time, the rules the evaluation was passed, the head's rollup, the green contexts, its `state`, the reviewer's row and the hold, and as `results` the names of the check runs at the pull request's head with the contexts of the commit statuses stamped with that head.
A `workflow: the conflict state at a phase entry` line fills the `conflictEntry` of the one move of the same issue at the same commit moment, into the phase it names as the reader folds phases, of the task the move's own line names where it names one, at the generation the line names, and sets that move's `task` to the line's.
Where the entered task has no pull request while another task has one, the line names none, and gives the move its `task` and a `conflictEntry` of `noPullRequest`, which names no pull request or `state`: the frozen builds' `mergeForwardOnEntry` reads nothing at such an entry.
A move that no entry line pairs with keeps the task its own `workflow: phase changed` line names, which a plan of several tasks writes and any other run leaves out.
A missing key is an absent value, filled from no default; outside reviewing, the absent `reviewer` is the empty row the daemon passed the rule, and a task that stands at no act has a `place` of no kind.
No line's `why` decides a run.
These inputs stay absent, and a run that needs one refuses with `missing-conflict-input`, at an instant before a build that writes the lines and at a line that names no read or move of the window, names more than one, names one another line names too, or names an answer with no head, base commit or read time.
The rule line at the site `phase-entry` fills nothing either: what that evaluation read is the conflict state the entry's own line names.

At `legion-v26.134.1`, rank coverage and ordering read the native post-release waiting line, not the list of due worker starts.
Continuing slot holders stay out, except for the three native kinds that carry `Holds`: an answered root, a queued root awaiting promotion and an admitted first phase.
A queued root joins only once its admission is due, unless its carried queued-root state already requires promotion.
An unfinished link leaves a due queued root in the starting part and started work released for that link in the returned part.
A started link waiter with no slot or wait-release mark also stays in the returned part while it owes a due start, at the owed-start time with a positive native ID.
A released admitted root waiting on open children also stays in the returned part on every later pass.
A started parent stopped for its children moves to `awaiting_children`, needs no slot and stays out of the line, including on the pass that releases it.
That stop creates no wait-release mark: when the started parent returns, it enters the returned part at the return instant with a positive owed-start ID, even if a link still holds it.
The return is recorded only once the tree runs; if its root was queued, this happens on the first admission pass after promotion, not in the promotion round.
An `awaiting_children` member stays out of both the rank line and independent starts until that return.
Stopped-parent provenance also expires at a native entry generation or tree-membership fence, even if the simulator's piece generation does not change.
An active D rank read can require current-generation admission/owed-start or children-return time and ID provenance.
If the saved inputs do not establish it, replay refuses with `missing-current-generation-return-provenance`.
Native line exclusions that read only facts standing after the fence apply before that refusal: a stopped or lingering new tree, a queued new tree, and open children of a member of another tree leave the fenced issue out of the line.
The fence also expires the simulated phase, so a phase that needed no slot before the fence excludes nothing.
Open children do not exclude a fenced own root either: native D can queue it as a root, which reads no child wait, and the saved inputs do not establish whether it does.
Shared wait-release fields cannot restore that expired provenance.
Unread or expired rank holds do not request it.
An admitted root released for its first-phase children wait instead keeps its release time and zero ID.
Blocked entries stay in their band's part, but not in `waiting` or the final promotion set.
Unread, expired, uncovered or misordered rank states hold promotion without holding releases, continuing holders' due starts or starts in phases that need no slot.
Continuing holders use their existing rows, while slotless phases need none; both bypass the promotion line.
Each promotion round starts this independent work, including members released when a carried root opens its tree in that same pass.
Unread and expired states do not read or refuse an irrelevant tie order; only the explicit no-route unread reason permits the frozen fallback.
The `rankReads` intervals are half-open; a zero or omitted `to` means open-ended, and overlapping states are refused.
Returned entries are ordered by return time, native entry ID, then key.
Wait-release entries, answered roots and an own root's first phase at its retained gate-opening instant have ID zero and precede equal-time positive-ID owed starts.
The simulator does not retain owed-start row IDs and does not assume zero when first-phase provenance is unestablished.
If two positive-ID returns share an instant, or an unestablished ID category ties with another return, reading their order refuses with `unknown-returned-tie-order`, naming the keys and instant.
The explicit no-route fallback uses this same returned order and refusal before ordering the starting part by board rank and stably grouping by priority.

`build` fills `rankReads` from the daemon's three delivery-rank lines of the window's project, which no frozen build writes.
Each line starts the state it names at the moment it names and ends the state standing there.
`admission: a delivery rank decision was taken` starts its `decision` at `takenAt`.
`admission: the delivery rank is unread` starts the unread state of its `reason` at `at`, and changes nothing where it wrote no state (`written: false`).
`admission: the delivery rank state at the daemon's start` starts the stored state at `at`: its `decision`, the `reason` of its `unread` state, or none for `none`.
The first line of the next daemon process ends the state standing too, since the process's own start line names the state anew and an older build writes none.
Each state's `evidence` names its line, and a line of another project changes nothing.
No state is read from a decision's `deadline`, which is its `requested_at` plus the frozen hidden-input lifetime under every build that writes it.
So an instant before the first process that writes the lines, and each instant of a process that writes no start line, stands in no state, and a run that needs one there refuses with `missing-rank-state`.

Under `main` a link wait gives the slot back and the work goes on, except in accepting, retro and merging, where no wait on another issue gives a slot back.
Only a wait on open children stops the phase, and what is left of that phase starts again where it stopped when the issue comes back.

Under `main`, `legion-v26.112.0` and `legion-v26.134.1`, an issue keeps its slot in accepting, retro and merging only while the approving review of its head binds it.
The run writes that binding at the end of a review the record shows ending in the approval, and gives the issue a slot then, outside the cap, where it holds none.
The merge of the issue's pull request, a leave, a pull request of another number for the issue and a new generation end the binding; a push and a dismissed review end nothing.
A merging that ends while its pull request still waits in the queue, as one does where the retro runs beside the merge, keeps the binding until that pull request merges.
A pull request that merges before its issue reaches merging keeps the binding too, until the issue starts its merging, where the daemon takes that merge.
A window records no plan change and no stop of a task, so the run ends no binding for either (assumption 33).
Under `main` the pass of a task's last step starts the merge with the retro beside it, so the run moves a recorded retro off the path to the merge.
Releases `legion-v20.42.5`, `legion-v22.14.1`, `legion-v26.39.2` and `legion-v26.108.2` keep no slot past the review; `legion-v19.57.3` keeps slots through accepting and retro and releases in merging at the merger's ready mark; `legion-v26.112.0` and `legion-v26.134.1` keep past-review slots only on a live approval binding.
Releases `legion-v19.57.3` through `legion-v26.108.2` run retro on the path to the merge, while `legion-v26.112.0` and `legion-v26.134.1` follow each run's persisted retro line rather than a release-wide constant.

Under every rule, an open child holds an admitted parent's first worker phase while its tree's design gate stands open.
The parent's tree is the tree named by its recorded entry.
This can differ from the root of its Dispatch parent chain.
Under `legion-v19.57.3`, `legion-v20.42.5` and `legion-v22.14.1`, an open child holds nothing of a parent whose phases have started.
The parent keeps the slot its phase keeps and starts later work when it is due.
Under `main` and all four v26 policies, an open child also stops a started parent in planning through accepting, whatever its tree's gate shows.
It stops no retro and no merging.
Under those policies, a child that stands open when a parent's last step passes holds the parent before its merge and its retro, with no slot, until the last such child closes; its release starts the held work and restores an approval-bound slot outside the cap where the policy binds it.

Under built-in rules, an issue's own recorded hold still holds its starts.
An ancestor's own hold holds no descendant start, first or later.
A descendant still at `admitted`, including after its architect has run but before its first worker phase, waits for the nearest accepted ancestor inside its recorded tree.
That wait holds the start alone: a slot holder that waits on it reads `idle`, or `working` while a turn of it runs, as the daemon reads such a holder, and the idle signal counts it; only the issue's own hold reads `stopped`.
Accepted means standing in retro or merging, including a hold from either phase.
The reader folds the recorded `awaiting_merge` phase into merging.
Under `main` and all four v26 policies, a parent held before retro for its children is not accepted, so that hold cannot stop the children it waits for.
The walk stops at the recorded tree root and reads that root even where the parent chain has a gap or a cycle.
A root's external Dispatch parent holds nothing through this predicate.
The run uses simulated ancestor state where it runs that generation's work and recorded phase state otherwise.
The saved input has no `NextChange` identity, so the run cannot apply `main`'s `OnNextChange` exemption.
It may conservatively hold an admitted next change that native `main` would start (assumption 7).
Opaque caller rules keep their existing recorded ancestor-hold behavior.

A tree's architect must register a row for every step the deployment gates.
Where the deployment gates no step, the spec row is still required.
The gate opens only when every required row stands open.
Under `main` and all four v26 policies, a registered criteria row also joins a gate configured for spec alone.
That row holds the gate from its registration on.
The v19..v22 policies use the configured steps alone.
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
`fit` leaves out every segment that a turn with no end the record shows may reach (`endUnknown`), since it has no turns to fit with its length, and still counts its send-back.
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
  A non-running piece is excluded until its actual due time, not until its eventual start.
  Already-running slotless work remains eligible between turns.
  Recorded eligibility comes from the current visit's native phase entry, carried physical state or work under way, not a future worker or slot start.
  An ended segment alone supplies no readiness for the next start.
  If readiness is unestablished, only overlapping capacity-only average, maximum and hours are unavailable: JSON writes `waitOnlyForSlot` as null and numeric output, summaries and forecast comparisons omit those values.
  The first day is clipped separately; flight, broader slotless residence, actual slots, priority pairs, waiting pods, binding diagnostics and line-wait samples keep their independent evidence.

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
  The collection carries the latest authoritative pre-reach physical phase within its generation, fenced by later lifecycle exits and readmission.
  Both readers seed this initial state at the reach without replaying historical work.
  A role turn alone supplies no workflow start.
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

- **37.** Observed pre-workflow design activity keeps its recorded times and source costs, without becoming executable work or a workflow start.
  A filing moves only with the first evidenced start of its own generation and lifecycle; otherwise it remains an independent recorded arrival where that projection is established.
  Recorded-length replay keeps each later piece's start offset from its stage's first work start.
  Evidence: Native queued-decision log lines establish queued state; admission, lifecycle, phase, slot and initial-state evidence determine whether a workflow run has started.
  A gate-opening event can change native ran without establishing a work stage or lifecycle.OpenUnderWorkflow.
  Filings in a generation with no work stage remain independent recorded arrivals and cannot borrow a closed generation's stage.
  A recorded closed gate or open children can independently exclude slot-only waiting at each instant.
  Per-window classifications and measured directions require a source audit and comparison runs; they are not inferred from an arbitrary turn.
  `stagesOf` derives each piece's due offset from `WorkSegment.Start`, and `nextPiece` retains it from the simulated stage start, no earlier than the preceding work's end.
  A recorded segment can start at a later slot acquisition within a phase visit, so that start is not independent recorded eligibility evidence.
  If it is wrong, every measure: This projection predicts no arbitrary future design response to another admission rule.
  Independent arrivals can favour a rule that starts parents later; retained run offsets can postpone a filing when that run moves later and advance it when the run moves earlier.
  Gates keep absolute times.
  Unknown history withholds only dependent numeric readings, and a run that actually needs missing lifecycle state is incomplete.
  If it is wrong, `waitOnlyForSlot`: Compared with starting following work as soon as preceding work and blockers allow, retained offsets can delay it even with free capacity.
  Shortening earlier work can leave in-flight gaps before the next due time.
  Those gaps are not capacity-only waiting.
  At due time, runnable work counts immediately while capacity is unavailable; running slotless continuations remain eligible between turns.
  Recorded eligibility uses the current visit's native phase entry, carried physical state or work under way, never a future worker or slot start.
  Missing readiness withholds only overlapping capacity-only average, maximum and hours, with the first day clipped separately.
  If it is wrong, `slotHours`: Removing an unsupported work stage removes its fabricated flight, not observed turn or pod costs.
  Off-slot design time contributes no held-slot hour.
  Reference and recorded-length output retain attributable source spans; forecasts copy no held-out observed length.
  The reading that would test it: For each window, publish the affected issue, generation, entry, exit, queued-state observations, first evidenced run start or missing field, and filing anchors.
  Publish each affected piece's retained due time, actual start and independent recorded readiness witness or missing interval.
  Compare counterfactual gaps and measured directions at the repaired head without changing R2 timing, R4 definitions or thresholds; incomplete readings close no row.
  The disclosure neither replaces the classifier repair nor fixes a failed comparison.
  No total-runtime KPI is added.

### Auditing the off-workflow projection

Classify each affected generation from retained source evidence before comparing rules.
Record the entry and exit boundaries, queued-decision identities, initial-state evidence and first evidenced workflow-run start, or the missing field and interval.
Keep concrete case classifications with their recorded-window evidence rather than as deployment-specific histories in this repository.
A filing in a generation with no work stage remains an independent recorded arrival and cannot borrow a stage from a closed generation.
Evaluate recorded gate changes and child statuses at their absolute instants.
A gate-opening `ran` transition does not establish `lifecycle.OpenUnderWorkflow` or a first-work anchor.

The reader emits generation-fenced `workflow` intervals, queued-decision identities and missing-field records for this audit.
Record and recorded-length scorecards retain attributable pre-workflow turn and pod spans under `observedActivity`, clipped to each scorecard's span.
Forecasts do not copy those held-out observed lengths.
Report measured directions only after the source audit and comparison runs; incomplete readings close no row.

