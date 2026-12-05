# Notes for the CodeQL workflow

The derivations behind `.github/workflows/codeql.yaml`. A `# why:` line of that workflow that names
this file names the section here that its job or its step rests on.

## What gomod-superseded deletes

The analyze job saves the Go module cache, `~/go/pkg/mod`, only on a push to main and only when its
restore missed its exact key, under a key that holds the runner, the Go version and a 64-hex hash of
every go.work, go.mod and go.sum. A change to one of those files on main gives the next save a new
key. A pull request's CodeQL run checks out a merge ref, which holds main's module files, so it
restores the newest entry by its exact key, or by prefix where the pull request changes them; the
entry under the old key is then read by no run.

The gomod-superseded job keeps the key the save used and deletes this ref's other codeql-gomod
entries of the same runner and Go, with `.github/scripts/cache-superseded.sh hash codeql-gomod`. It
is go-envoy-infra's case, a key that carries a module-file hash, and the job handles it as
envoy-infra-superseded does, for the reasons
.github/ci-notes/ci-caches.md#what-envoy-infra-superseded-deletes gives. Left alone, the old entry
holds its space until GitHub drops it after seven days unread, and over the repository's cache limit
GitHub can evict another family's live entry. An entry of another runner, Go or family is never
deleted. A job of its own keeps the token that may delete caches out of the job that analyses code.

The job reads the save step's outcome, through analyze's gomod-saved output, which is `success`
whenever that step ran: actions/cache/save v6.1.0 catches a failed save, warns and exits 0
(src/saveImpl.ts). So the job also runs after a save that did not land, and cache-superseded.sh then
deletes nothing, since the new key is not among this ref's entries. The job runs under
`!cancelled()`, so it follows a save also when the analysis after the save fails: the save comes
before the analysis. A pull request, a draft, the schedule and a push run that hit its exact key run
no save step, and so delete nothing.
