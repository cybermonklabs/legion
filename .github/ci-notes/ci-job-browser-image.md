# Notes for the browser-image targets

Derivations of the targets of the pattern sets of `.github/ci/configurations.json` from browser-image.
A value's own arithmetic stays beside the value.

[Source context for “Why only main publishes the browser image” copied from browser-image-publish.md](browser-image-publish.md#why-only-main-publishes-the-browser-image)

## Why the browser image's build runs on a merge group too

The existing `//:browser_image` target runs in `x86-64-home`, in the shard job.
Pull requests request it without a lane label, and merge groups request it with every required target.
Native input-keyed reuse decides whether it executes.
The [browser build and probe procedure](ci-job-browser-image.md#why-only-main-publishes-the-browser-image) defines its probe, and the [publication procedure](browser-image-publish.md#why-only-main-publishes-the-browser-image) its recipe and main-only publication.

## Why only main publishes the browser image

Pull requests and merge groups request the existing `//:browser_image` Bazel target.
It builds, labels and loads a local candidate, then runs `.github/scripts/browser-image.sh`'s shared probe.
The probe starts PostgreSQL as UID 1001, loads vector, stops PostgreSQL, runs `weed version` and checks browser directories.
It uses `--ipc=host --init` and does not launch Chromium, Firefox or WebKit.
Native input-keyed reuse decides whether the target executes. No registry label skips a build.
Its data include the Docker context, build workflow, hash module and helper.
The helper is outside the Docker context and participates in `recipe_sha256`.
