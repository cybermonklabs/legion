# Notes for the typecheck job's steps

[Source context for “What the go-daemon fill builds on each leg” copied from ci-caches.md](ci-caches.md#what-the-go-daemon-fill-builds-on-each-leg)

The derivations and the history of the `typecheck` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## What the go-daemon fill builds on each leg
What typecheck builds is the vet behind the e2e tag. It is the one build of this family an arm64 job
makes (.github/workflows/ci-job-typecheck.yaml), so both legs run it. typecheck's darwin vet is the
one build left out: its darwin objects, about 1.65 GB of build cache on a devbox, would ride in an
entry every job that restores go-daemon downloads, and the step builds them in about two minutes
(run 43990864191).
