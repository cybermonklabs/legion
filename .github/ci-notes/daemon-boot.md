# Notes for the daemon boot workflow

The derivations of `.github/workflows/daemon-boot.yaml`, which points into this file, and of the
rules of .github/scripts/daemon-boot.sh, whose header says what each of its commands does.
release.yaml's daemon_boot job calls the workflow (.github/ci-notes/release.md, "What daemon_boot
qualifies and when it runs"). Here "the pin mover" is the program in another repository that moves
a production daemon pin to a Legion release's worker image: this repository publishes what it
reads, and runs none of it.

## Why each job holds contents: read alone

select reads the checkout's tags and history and GitHub's answers about this repository's
releases, artifacts, runs and jobs; boot reads the checkout, pulls public images and uploads one
artifact, which needs no scope. Neither writes to the repository, a registry, a release or another
run, so neither holds a write scope or a secret. The repository is public, and GitHub answers the
artifact, run and job routes of a public repository without actions: read; that was not measured
with a job's own token, and where one of those reads is refused, select reads it as UNKNOWN and
boots (below), so a refusal costs a boot and never writes a result.

Each job ends with the release workflows' tripwire, `release-push.sh no-credential`, as each of
release.yaml's build jobs does: boot runs the candidate image and a driver built from its source,
and the tripwire fails the job before the upload when a credential reached it.

## What select chooses

The newest release, read as the pin mover reads it: the newest legion-v<X.Y.Z> tag of the newest
30 whose GitHub release is published, neither a draft nor a prerelease, with its commit in the run's
history, and the one image of this repository's worker image its "## Worker image" section names.
No other image qualifies: a pin moves to that image alone, so a result for another would decide
nothing.

That image qualifies at the release's commit, under the recipe of the run's commit, unless a result
of that binding is in place. The rule reads what is published, not what one push changed, so it
holds for every run that starts it:

- A run that released legion: the newest release is the run's own, its image is the one
  worker_image built, and it has no result yet, so it boots.
- A run for a change to the recipe alone: the newest release is an earlier run's, and its image
  holds a result under the old recipe alone, so it boots, bound to that release's commit and not to
  the run's own; the run's commit is where the recipe was read, which the result records apart.
- A run for any other change, such as a plugin's release: the image holds a result under the
  recipe in force, so nothing boots.
- A run after one GitHub replaced while it waited (run 46411453508 was cancelled so, with no job),
  or after a boot that failed: no result is in place under the recipe in force, so it boots. A
  diff of the run's own push would miss a recipe change the replaced push carried.
- A re-run of a run whose boot succeeded: that result is in place, so the re-run boots nothing,
  and its upload never meets a name the run holds already.

A result is in place when an unexpired artifact of its name belongs to a run of release.yaml on
main whose "daemon_boot / boot" job succeeded and was running when the artifact was made, which is
the test a reader makes too (below). A release read that fails is UNKNOWN and fails select, since
no image can then be named. A result read that fails is UNKNOWN as well, and the image boots: a
second result costs one runner, and a missing one holds every pin back.

A newest release whose body names no worker image yet, because worker_image_release failed,
qualifies nothing, as the pin mover waits for it; a re-run of the failed jobs re-runs daemon_boot
after worker_image_release. A body naming two images, and a newest release whose commit is not in
the run's history, fail select, as each fails the pin mover.

## What boot runs, and when it writes a result

boot runs scripts/e2e/test-daemon-image-boot.sh once for each case the recipe names, today one,
released-image-serves-and-retires-task, on the selected image by digest, with the script's driver
built from the release's commit; the script's header says what it seeds, what it starts and how its
network is closed. The modules step fills the Go module cache before it, from the go-daemon cache
family and then the network, since the script builds its driver offline. The result step writes a
result only when every one of these holds, and writes nothing otherwise:

- the run is a run of release.yaml on main: its workflow ref, ref, event and job;
- the checkout's recipe digest is the one select chose under, and the name is the key of the
  selected image, the release's commit and that recipe;
- each case's verdict, computed again here from its observations with the recipe's verdict
  program, is a pass that held, and the case's verdict.json is that verdict;
- its observations name the selected image by its digest and by a repository digest, the container
  ran that image, the image's revision label and the driver's seed are the release's commit, the
  process started once and never restarted, it answered /readyz 200, it restored held catch-ups,
  and its one task was confirmed and retired;
- the boot hashed each of the four files it hashes as part of itself to the bytes this checkout
  holds, each a file of the recipe.

The upload is the job's last step and runs only when every step before it passed, the tripwire
included. So a rejected boot, a refused check or a cancelled job leaves no artifact of the result's
name, and a failed job names the image and each case's failed stage in its summary and its
annotations.

## Where the result is, and how a reader checks it

The result is an artifact of the run that made it, named legion-daemon-boot-v1-<key>, the key being
the SHA-256 of these four lines, each ended by a line feed:

```text
legion-daemon-boot/v1
image <repository>@sha256:<digest>
source <the release's commit>
recipe <the recipe digest>
```

A reader computes the key from the image it is about to pin, the commit that image's revision label
names, and the recipe digest it expects, and looks the result up by that name alone:
GET /repos/<this repository>/actions/artifacts?name=legion-daemon-boot-v1-<key>. The recipe digest
is the SHA-256 of the lines sha256sum prints for the files .github/daemon-boot-recipe.json lists,
in its order: the file's SHA-256, two spaces and the path, each line ended by a line feed. The list
names itself first. A reader computes it from the files at the commit it holds the recipe to,
main's for instance, and from no part of the result.

The artifact holds result.json and, for each case, the observations.json and verdict.json its boot
wrote. result.json, of schema legion-daemon-boot-result/v1:

| Field | What it holds |
| --- | --- |
| schema, name, key, verdict | the schema, the artifact's name and its key, and pass, the one verdict a result carries |
| subject | image, digest, ref, and the platform linux/amd64 |
| source | the repository, the release's commit (the image's revision label) and the release's tag |
| recipe | sha256, the list's path, the commit the recipe was read at (the run's), and each file's path and sha256 |
| producer | repository, workflow, workflow_ref, workflow_sha, ref, event, sha, run_id, run_attempt, and the job, daemon_boot / boot |
| cases | for each case: its name, its verdict, the SHA-256 of its observations.json and verdict.json, its delivery, held rows, places, releases, starts and restarts |
| environment | the runner image, and the versions of go and of the docker server |
| limits | what the boot does not prove |

GitHub's answers about the run bind a result without its zip, as measured on 2026-11-30 against
this repository's release run 46403222574, which succeeded, and 46411453508, which GitHub
replaced:

- The metadata needs no credential. A request with no token got 200 from the run, its attempt's
  jobs, its artifacts, and the artifacts of one name: the run's path, head_branch, head_sha, event,
  run_attempt and conclusion; each job's name, conclusion, started_at and completed_at; and each
  artifact's id, name, digest (the SHA-256 of its zip), expired, created_at, expires_at (90 days
  after the run started) and its run's id, head_branch and head_sha. An artifact's metadata names no
  attempt, so a reader binds the attempt by time: the artifact was made while a daemon_boot / boot
  job of its run that succeeded was running. With no token GitHub allows 60 requests an hour from
  one address, so a reader on a shared runner sends its token all the same.
- The zip needs a credential. Its route answered 401 to a request with no token. An installation
  token of a GitHub App installed on another organization, not on this repository, was redirected
  and downloaded artifact 15370434099 (pi-legion-tarball). A pin mover's own job token was not
  measured. Until it is, a reader binds a result by the metadata, which names the image, the source,
  the recipe and the attempt, and reads result.json where its token can.

## What the boot does not prove

One start of the image by digest in an internal Docker network of a GitHub-hosted runner, on
synthetic durable state (six held catch-ups by default), with a scripted agent and local stand-ins
for Dispatch, Envoy and the GitHub API. Its task is the controller's start message, not a task a
phase's intake delivers, and the scripted agent answers the plugin gate in place of the image's Oh
My Pi. It proves nothing of Kubernetes, production credentials, production configuration,
production state or production load; result.json says so in its limits. The boot script's other
cases, its controls for an empty store, a withheld confirmation and the held-read and admission
obstructions, are not run here: daemon_boot runs the cases the recipe names.
