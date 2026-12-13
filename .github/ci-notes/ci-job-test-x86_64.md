# Notes for test-x86_64

The two legs run tests tagged `x86_64` without `browser`, using the [shared test-leg steps](ci-job-test-arm64.md).
The tag is for a machine requirement: a pinned tool or image with no arm64 build, the pinned linux-x64 Oh My Pi release, or Playwright using the runner's libraries.
A source language alone is no reason to choose x86_64.
Playwright preparation and the post-run shared-store check use .github/scripts/dispatch-e2e-prepare.sh.

## Earlier Dispatch builds

Each leg fetches main's history and release tags without their files, then resolves the previous, first-rollout and base builds with packages/envoy/scripts/dispatch-build-prepare.sh.
It restores each build by its commit and the hash of packages/envoy/scripts/build-dispatch-build.sh.
ci-caches.yaml's dispatch-builds job fills them on main, including after a release is tagged; test legs save none.
Wrappers copy verified cache entries into private test directories rather than writing the shared restored directories.
A leg restores the entries even if its part contains no two-build test.

A release dispatch names `two-builds-previous` and starts only `targets` and `test-x86_64`.
Only `release-comparison` targets run, with the input inherited as `TWO_BUILDS_PREVIOUS`.
The same-build scenario has no release-comparison tag and is not selected by this route.
The two-build work keeps `merge-group-placement`, so it runs on a reached group selection, schedule or applicable dispatch, not a pull request.
The [release workflow notes](release-envoy-listener.md#why-release_publish-dispatches-the-release-comparison-at-the-tag-it-pushed) explain why the explicit previous release is necessary.

## Ask-card placement

`//packages/dispatch:e2e_ask_card` is an x86_64 target with `merge-group-excluded`.
It runs when reached on a pull request, on scheduled full and on named `test-x86_64` dispatches.
It is excluded from merge groups and authorized trains, and from full runs started by a dispatch of main, including the bypass check's dispatch.
No new route or label override admits it there.

## Image builds

The worker image target keeps `merge-group-placement`; the real-cluster sandbox rigs that need a head-built image also retain their group and daily placement.
It is not a pull-request image build.
Other image targets use their graph inputs and any separately recorded slow hold rather than inheriting the worker image's placement.
CI builds and probes without publishing; the release workflows own publication and attestation.
