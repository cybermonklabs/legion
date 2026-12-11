---
title: Release engineering
parent: legion
paths: [.github/workflows, .github/scripts, .github/ci-images.yaml, .github/actions/install-crane, .github/actions/dispatch-browser-builds, .github/actions/dispatch-browser-report, bazel/ci_tools.bzl]
---

The browser suite's `binaries` and `dashboard` jobs build the head server and dashboard once.
Its six consumer jobs start independently, complete their own setup, then run `wait-in-place.sh` on their own runners.
The wait fails on producer failure, cancellation or a needed skipped output, and selects only unexpired artifacts created at or after that producer's start.
All downloads use the selected artifact id, including a successful build carried from an earlier attempt.
The shared placement action supplies `connections.txt` and prints and exports the prebuilt server path.
The full multiprocess lane alone prepares the previous release's build.
The PR caller can borrow the full caller's builds if both ever run together; report artifacts and test identities stay separate.

Shard and alone legs decide their own required result.
After their uploads, each checks this attempt's blob and count, and shards also check their row-list artifact.
Each available complete set of owed shard lists is compared for missing, repeated and unexpected row identities.
Every required subjob retains the caller's final ci-ok report step.
The three CI report jobs and the nightly report job merge and publish reports separately; CI's report jobs are exempt and outside `ci-ok.needs`.
Their shared action pre-reads `jobs.json`, which readings one and three share; readings two and four read the merged report.
Reference reports read the PR caller's jobs with a distinct artifact prefix.
