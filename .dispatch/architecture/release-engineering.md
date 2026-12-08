---
title: Release engineering
parent: legion
paths: [.github/workflows, .github/scripts, .github/ci-images.yaml, .github/actions/install-crane]
---

`ci.yaml` plans configured Bazel targets into shard, browser and lint jobs.
Every requested target uses Bazel's native input key and the shared remote cache; workflows do not reuse recorded verdicts.
Browser image candidates remain build-and-probe targets without publication permissions.
The browser and multi-platform Postgres images have separate main-only publishers and separate recipe-label rules in `.github/scripts/ci_images.py`.
