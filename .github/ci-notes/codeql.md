# Notes for the CodeQL workflow

The derivations behind `.github/workflows/codeql.yaml`.
A `# why:` line of that workflow names the section its job or step rests on.

## Why only main is scanned

Pushes to main and the weekly schedule start CodeQL runs.
Pull requests and merge groups start none, so findings arrive after merge rather than before it.
This removes pull-request analyses from the GitHub-hosted runner demand while keeping main's alerts current.
The owner decision and ruleset change are recorded in `.github/ci-notes/ci.md#codeql-runs-only-on-main`.

Both events share main's concurrency group, with no cancellation of the running analysis.
At most one run waits, and a newer run replaces that waiting run.
The workflow keeps all four languages and their upload categories.

## What gomod-superseded deletes

The analyze job restores the Go module cache, `~/go/pkg/mod`, before extraction.
It saves that cache only on a push to main and only when its restore missed the exact key.
The key holds the runner, the Go version and a 64-hex hash of every go.work, go.mod and go.sum.
A change to those files on main gives the next save a new key.
Scheduled scans restore an exact match or the newest entry of the same runner and Go version by prefix.
Extraction fetches any missing modules.

The gomod-superseded job keeps the key the save used and deletes this ref's other codeql-gomod entries of the same runner and Go.
It runs `.github/scripts/cache-superseded.sh hash codeql-gomod`, the same hash-key case as envoy-infra-superseded.
`.github/ci-notes/ci-caches.md#what-envoy-infra-superseded-deletes` explains that case.
Old unread entries otherwise hold cache space until GitHub removes them and can cause eviction of another family's live entry.
Entries of another runner, Go version or family stay unchanged.
A separate job keeps the token that may delete caches out of the analysis job.

The job reads the save step's outcome through analyze's gomod-saved output.
That outcome is `success` whenever the step ran, because actions/cache/save v6.1.0 warns and exits 0 after a failed save (src/saveImpl.ts).
The cleanup therefore also runs after a save that did not complete, but deletes nothing when the new key is absent.
The job uses `!cancelled()`, so it follows a save even when the later analysis fails.
The schedule and a push that hit the exact key run no save step and delete nothing.
