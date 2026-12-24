#!/usr/bin/env bash
# A GitHub-hosted runner shares one anonymous pull quota with every other runner on its address,
# so a CI job that fetches an image from a third-party registry fails for a reason the change
# under test did not cause. Every image a CI job of this repository fetches is therefore one
# image in one package this repository publishes, ghcr.io/cybermonklabs/legion/ci, and every
# reference names it by digest. .github/ci-images.yaml holds one row per image, and a row is
# one of two kinds. A row carrying `upstream:` is a copy of a third-party image:
# .github/scripts/mirror-ci-images.sh makes it with `crane copy`, which keeps the manifest
# digest. A row carrying `built:` is an image this repository builds itself, from the
# Dockerfile that key names, and .github/workflows/ci-image-build.yaml builds and pushes it. A
# row carries exactly one of the two keys, because each of them says where the row's bytes came
# from. The ci-images job of .github/workflows/image-publish.yaml runs the copy script on each push
# to main and on a dispatch of any branch: that job is the one copy path. The package mode of this
# check reads the package after it. This check holds the two sides to each other.
#
# THE TWO MODES. This check takes one mode argument, and runs that half alone. A call that names
# no mode, or that names more than one, fails naming both.
#
#   tree     every refusal that reads the files of this tree alone. It makes no network read, so
#            it is the Bazel test //.github/scripts:check_ci_images_tree, which a test leg of
#            ci.yaml runs on every change. A change that
#            names a third-party registry again can touch any file of the tree, and an image
#            job's targets hold few of those files, so this half must read every change.
#   package  the refusals that read the package, over the network: the Bazel test
#            //.github/scripts:check_ci_images_package, which a test leg of ci.yaml runs wherever a
#            change reaches its data, which hold every file that decides what these reads do:
#            .github/ci-images.yaml, this script,
#            .github/scripts/ci_images.py (the reference grammar both read a row with, and the
#            Dockerfiles it registers), .bun-version (which rule 3 reads), each registered build
#            context (rule 10
#            hashes it), .github/workflows/ci-image-build.yaml (rule 10 hashes it too),
#            .github/actions/install-crane, and every file of CI's reach, whose pins rule 9
#            reads, besides the rows .github/ci-images.yaml holds at the change base (rule 10's
#            admission), which @ci_images_base reads (MODULE.bazel). The package can also change
#            under a run that touches none of them, and a re-run reads it again.
#
# Both modes read .github/ci-images.yaml, because the package mode asks ghcr.io about each row's
# digest, and both read the Dockerfile a `built` row names: the tree mode to see that this tree
# holds it and that it is the file the build workflow builds, the package mode to hash it. Both
# read CI'S REACH too: the tree mode judges each reference in it, and the package mode asks
# ghcr.io about each digest of the package a reference names and no row holds. The package mode
# leaves the shape of a row and of a reference to the tree mode, which runs on every change, and
# refuses only a file of CI's reach it could not read, since it read no pin of that file.
#
# It fails, naming the file, the line and the remedy, on:
#
# IN TREE MODE:
#
#   1. a row this check cannot read: a row that is not a mapping, a row carrying both
#      `upstream` and `built` or neither of them, a missing or empty `upstream`, `built`, `tag`
#      or `digest`, a `built` naming a file this tree does not hold, or a digest that is not
#      `sha256:` and 64 hex characters. A tag is required because an untagged manifest is a
#      package version nothing names, and a retention policy may delete a digest a job pins.
#   2. two rows with the same digest, two rows with the same tag, or a tag that is not the one
#      its own row gives it. The row is what says which image a digest is — which upstream it
#      copies and which version that upstream carries, or which Dockerfile of this repository
#      builds it — so one digest names one row and one row names one tag. The digest in the tag
#      is what makes one tag name one digest: a row that moves to a new digest takes a new tag
#      with it, the digest it leaves keeps the tag it had, and no copy moves a tag off a digest
#      a consumer pins. The tag an `upstream` row must carry is the upstream repository's last
#      path element, then the upstream tag when the row names one, then the first eight hex
#      characters of the digest. The tag a `built` row must carry is its Dockerfile's name
#      without the `.Dockerfile` suffix, then those same eight characters, so
#      .github/docker/browser.Dockerfile at sha256:1a2b3c4d… is browser-1a2b3c4d. This check
#      reads the whole string, not the eight characters alone.
#   3. a version this repository pins elsewhere that no row carries: no `oven/bun` row at the
#      version `.bun-version` locks, with or without the `-slim` suffix, or no `library/golang`
#      row at `packages/daemon/docker/worker.Dockerfile#ARG GO_VERSION`. A row for another
#      version is admitted, so raising Bun or Go is two commits: the new version's row first,
#      which the ci-images job of image-publish.yaml copies, then the pin and every FROM. One commit holding
#      both would let a consumer job pull the new digest while that same run's copy is still
#      landing it. Rule 7 below is what keeps a Go FROM on the row the ARG names. This rule and
#      rule 7 read a row's repository with Docker Hub's implicit `library/` written out, so
#      `docker.io/golang:1.27.1-alpine` and `docker.io/library/golang:1.27.1-alpine` are one
#      repository to both of them.
#   4. a reference in CI's reach that names a registry other than ghcr.io/cybermonklabs/legion/ci,
#      and a job's `services:` or `container:` image that names the package other than as
#      ghcr.io:443/cybermonklabs/legion/ci: a GitHub-hosted runner runs `docker login` with the
#      job's token before it pulls a job's container or service image whose registry host is
#      exactly ghcr.io or containers.pkg.github.com, a login this public package does not need
#      and which fails the job before its first step (actions/runner's
#      ContainerOperationProvider.UpdateRegistryAuthForGitHubToken). test-x86_64 (2) of run
#      49666402693 logged in for its postgres service, then failed three logins for its nats
#      service within 80 s and ran no test; the runner shows only the login's exit code.
#      ghcr.io:443 is the same registry at its own port, which the runner logs in for no more
#      than for any other host, so Docker pulls the same bytes anonymously, and
#      tools/bazelci/runtimeinputs keys an image the same under either spelling. The runner pulls
#      a step's `docker://` image with no login, and a step's own command pulls every other
#      image, so every other reference may name the package either way,
#   5. a reference in CI's reach that is not pinned by digest (`@sha256:` and 64 hex characters):
#      a tag is a name the registry can move, so only a digest names the bytes a job ran. Outside
#   7. a FROM of a Dockerfile in CI's reach whose row copies library/golang at a version other
#      than ARG GO_VERSION of packages/daemon/docker/worker.Dockerfile. Rule 3 asks for one row at
#      that version and admits a row beside it, so without this rule a FROM could name the
#      other row: that stage would build with the other Go, and the worker's toolchain stage
#      downloads the ARG's. A bump's second commit moves the ARG and every FROM together, so it
#      passes, and it keeps the row the ARG left, so a FROM left behind on that row still fails
#      here. A reference outside a Dockerfile builds no stage, so this rule passes it on any
#      .github/scripts/check-bun-version.sh holds a Bun FROM to .bun-version this way.
#   8. a `built` row naming a Dockerfile that .github/scripts/ci_images.py's BUILT_IMAGES does
#      not register. .github/workflows/ci-image-build.yaml builds those files and no other, so
#      a row built from anything else is a row nothing builds and nothing pushes: no image of
#      the package was ever pushed from it, and rule 10 below would hold the row to the hash of
#      a build recipe no build ever ran. Rule 10 does refuse such a row, in the package mode and
#      over the network, including one naming another file of a registered context, because
#      the recipe hash folds in the Dockerfile's own path and not only the files of the
#      directory it sits in; the argument for that path is .github/scripts/ci_images.py's
#      recipe_sha256 docstring, which is where this repository makes it. This rule is that same
#      refusal made in the tree mode, which reads the files of this tree alone and runs on every
#      change, so a row nothing builds is refused where it is written rather than in the one job
#      that reads the package. Another image this repository builds is another BUILT_IMAGES entry
#      and another image-publish.yaml job that calls the shared workflow with its Dockerfile.
#  11. a loader of //bazel/images that does not load its own row's image under that row's tag.
#      MODULE.bazel's oci.pull calls are references in CI's reach, which rules 4 to 7 read as
#      they read a FROM. bazel/images/defs.bzl makes the oci_load of each IMAGE_TAGS entry of
#      bazel/images/tags.bzl from the oci.pull of the entry's name, under the entry's tag, and
#      fails where that package declares an oci_load of its own, so the loader has no image or
#      tag but these two; a requires-docker test starts the image by that tag. So each
#      IMAGE_TAGS entry `//bazel/images:<name>`: `ghcr.io/cybermonklabs/legion/ci:<tag>` must
#      have an oci.pull named `<name>`, its value must be a tag of ghcr.io/cybermonklabs/legion/ci, and `<tag>`
#      must be the `tag:` of the row whose digest that oci.pull names, so that the tag a test
#      starts names the bytes the loader loaded. An oci.pull no entry names is refused too: a
#      loader is added with the first test that starts its image, so such a pull is an image no
#      test can start. Without the oci.pull reading, a row could move to a new digest while
#      Bazel kept fetching the old one. This rule is numbered after the package mode's 9 and 10,
#      because other files cite those by number.
#  12. a constant a loader's test holds its loaded tag to, at a digest that tag does not carry.
#      Outside Bazel, testpg starts the image its constant Image names, the NATS helper of
#      packages/envoy-client the image NATS_IMAGE_DIGEST names, and pi-legion's rig.sh judges in
#      the image judge_image names. Under Bazel each starts its loader's tag instead, and refuses
#      a tag that does not end in the first eight hex of the constant's digest, so that a cached
#      pass of the target speaks for the image the helper's other callers start. Rule 9 lets such
#      a constant name any digest the package holds, so a loader that moved without it passed
#      this check and failed its test.
#      So each LOADED_CONSTANTS entry whose loader IMAGE_TAGS tags must be a string constant of
#      its file, `ghcr.io/cybermonklabs/legion/ci@<digest>`, whose digest starts with the last
#      `-`-separated part of that loader's tag: `const <name> = "<reference>"` in Go and
#      TypeScript, `<name>=<reference>` at the start of a line in a shell script.
#
# IN PACKAGE MODE:
#
#   9. a row whose digest the package does not hold, and a reference in CI's reach that names a
#      digest of the package no row holds and the package does not hold: each digest is read
#      once, with an anonymous manifest `HEAD` against ghcr.io. A `built` row is in the package
#      like any other, because the build pushes it there. The message of an `upstream` row names
#      .github/ci-images.yaml and says that MIRROR_JOB copies a row on a push to main or a
#      dispatch of its branch, so the usual remedy is to merge the row, or dispatch that workflow
#      on the branch, and let that job run. The message of a `built` row names its Dockerfile and
#      .github/workflows/ci-image-build.yaml instead: that build runs on a dispatch of
#      .github/workflows/image-publish.yaml on the branch that adds the Dockerfile, or in the
#      push to main that adds it, and the row carrying the digest it pushed lands in a later
#      push. The message of a pin names its file and line.
#      A row is "not in the package" when ghcr.io answers its manifest HEAD with anything but 200
#      (a 403 among them). A pin is "not held" only on a 404; any other answer, a 403 among them,
#      leaves it "could not be read". Either way the check fails. A row or a pin ghcr.io gave no
#      answer for is "could not be read", never one the package lacks: "CHECKS 9 AND 10 AND THE
#      NETWORK" below says which tries are made again, and for how long.
#  10. a `built` row whose published image was built from another build recipe than the one
#      this tree holds. THE RECIPE IS NOT THE DOCKERFILE ALONE: it is the row's own Dockerfile
#      path, every file of the build context directory that Dockerfile sits in,
#      .github/workflows/ci-image-build.yaml, and the registered platforms. One function hashes it,
#      .github/scripts/ci_images.py's recipe_sha256, whose docstring is where what the recipe
#      holds and why each part of it is in there are written; that workflow stamps the hash
#      into the image it pushes, under the label BUILT_IMAGES registers for that Dockerfile, and
#      this rule reads that label back out of every registered platform at the row's digest
#      and holds it equal to the hash of the recipe this tree holds.
#      Without it an edit to the recipe merges green while the row still names the image built
#      before the edit: the row's digest is in the package, so rule 9 passes, and the tag still
#      matches that digest, so rule 2 passes. What this rule holds is the row: it names an image
#      built from this recipe. Which jobs run that image is each pin's, and the push that moves
#      the row moves each pin that must run the new image (.github/ci-images.yaml's header).
#      The tree mode cannot make this comparison, because the label is on the published image
#      and only a read of the registry can see it.
#      The remedy is the build: dispatch .github/workflows/image-publish.yaml on the branch, so
#      .github/workflows/ci-image-build.yaml pushes the image this recipe makes, then run
#      `.github/scripts/mirror-ci-images.sh pin-built <dockerfile> <digest>` with the digest it
#      printed, which moves the row's digest and tag, and every tracked file that pins them.
#      What this rule does NOT prove is where the published bytes came from: it reads only the
#      image's label, which the run that published the image writes, so it passes any image at
#      the row's digest whose label carries this tree's recipe hash, whatever built its bytes.
#      pin-built proves that before it writes: it runs `gh attestation verify` with
#      ci_images.attestation_verify_args, which accepts only an attestation of the digest that
#      this repository's registered signer workflow made on a GitHub-hosted runner, at the
#      row's source ref when ci_images.BUILT_IMAGES names one (main, for the tar-build row),
#      and refuses another workflow, another repository, a self-hosted runner and a
#      digest with no attestation. A row moved by hand instead is held by this rule to its label
#      alone.
#      A row whose BuiltImage names a source ref (the tar-build row, main) is admitted at a
#      digest the row pins at the change base, whatever recipe its image's label carries:
#      ci_images.py refuses to build that row's image on any other ref, so a change that moves
#      its recipe cannot publish the image it makes, and the row keeps the base's digest until
#      the push to main has published the new recipe and a change of its own moves the row onto
#      that digest with pin-built. A digest of that row other than the base's is held to this
#      tree's recipe like any other. The base is the commit LEGION_BASE_SHA names, which
#      //.github/scripts:check_ci_images_package reads through @ci_images_base and names in
#      CI_IMAGES_BASE_STATE; a run with none admits no row at a base digest.
#  13. a `tar` stage of packages/daemon/docker/worker.Dockerfile whose FROM names any image but
#      the digest of the row built from .github/tar-build/tar-build.Dockerfile. Production's
#      worker image copies its /usr/bin/tar from that stage, and that row alone is built and
#      attested on main alone; rule 6 accepts a FROM on any row's digest, so without this rule a
#      change that added a row could point the stage at it. While that row exists, a worker
#      Dockerfile with no stage named `tar` is refused too, so renaming the stage does not take
#      the copy past this rule.
#
# A ROW OF AN IMAGE A BAZEL TARGET BUILDS names, in `built:`, a BUILD.bazel that
# .github/scripts/ci_images.py's BAZEL_IMAGES registers with the image index target, the
# platforms, the signer workflow, the source ref its attestation must name and the start of the
# tag that workflow pushes. Its image carries no recipe label, so the rules above read it so:
# rule 1 also refuses such a row without a `git_commit` (7 to 40 hex characters) and a
# `version` (as 2.15.4 is); rule 2 holds its tag to the registered start and a commit's 40 hex
# characters, the tag the signer pushed, in place of the Dockerfile's name and the digest; rule
# 8 admits a registered BUILD.bazel beside a registered Dockerfile; and in place of rule 10's
# recipe label, the package mode reads each registered platform's config and refuses the row
# unless its revision label starts with the row's `git_commit` and its version label is the
# row's `version`, and reads the row's tag and refuses it unless the package's tag names the
# row's digest. The signer's attestation is verified where the row moves:
# `mirror-ci-images.sh pin-built <BUILD.bazel> <digest>` runs `gh attestation verify` with
# ci_images.attestation_verify_args, which names the registered signer and source ref.
#
# CI'S REACH is every tracked .github/workflows/*.yaml, every tracked .github/actions/*/action.yml,
# and each other file a CI job runs that names an image. The first two kinds come from those two
# patterns over the files git tracks; REACH below is the explicit list of the other files, each
# entry a file and never a directory. A REACH entry that is gone, or that git does not track,
# fails this check rather than silently checking nothing. A
# .github/workflows/*.yml, or a .github/actions/*/action.yaml, fails too: this check reads the
# two spellings the repository uses, and a third would be in no list.
#
# A REFERENCE in those files is one of:
#   * a job's `services:` or `container:` image, read from the parsed YAML, never grepped.
#     Only a service may use the exact `${{ matrix.<name>.<flag> && '<image>' || '' }}` form:
#     the nonempty image is a literal, checked just like an unconditional image;
#   * a buildx `driver-opts` `image=` value;
#   * each line of `with.images` on a step that calls `./.github/actions/pull-test-images`,
#     unless the entire input is an expression whose source IMAGE_FROM records;
#   * a `FROM` argument, continuations joined, with each `ARG`'s default substituted into it.
#     Docker builds `FROM` the default when no `--build-arg` overrides it, so the default is the
#     image the build fetches. A `FROM` naming an earlier stage of the same Dockerfile is not a
#     reference, nor is `FROM scratch`, the empty base Docker reserves that name for, which pulls
#     nothing. A `FROM` on a variable the Dockerfile declares with no default anywhere is not
#     one either: whoever runs the build passes that value, so no image can be read here;
#   * the image a `docker pull`, `docker run` or `docker create` fetches, in a `run:` script or a
#     shell file. Every literal reference the command holds is read. A command holding none must
#     name a variable this check can follow: one the same file assigns a literal reference to, or
#     one IMAGE_FROM lists with where its value comes from and why that source is already checked.
#     A command naming neither is refused, because an image this check cannot read is an image no
#     rule holds to the package;
#   * an `oci.pull` of MODULE.bazel or of a file its include() calls name (each one in CI's reach,
#     and gone when it is not a file git tracks), read as `<image>@<digest>`, the reference
#     rules_oci fetches. Those files are Starlark, which Python's own parser reads, as
#     check-bun-version.sh reads them. An oci.pull is a `pull` call on a name the same file binds
#     to rules_oci's `oci` extension, and its `name`, `image` and `digest` (or `tag`, which rule 5
#     refuses) must be string literals. A problem names the file and the line the call starts on;
#   * a string of a Go or a TypeScript source, or a shell assignment, whose value reads as a
#     reference. Every string, not only a `const`: reads_as_reference says which values are read
#     as one and which written-alike things (a Go import path, a TypeScript module specifier, a
#     host and port) are not.
# A line this check cannot read is a refusal that names it, never a silent pass.
#
# THE EXCEPTION LIST. Besides the reach, this check sweeps every text file git tracks and fails
# on any file that names mirror.gcr.io, the registry CI used before, unless EXCEPTIONS names
# that file. Each entry carries exactly one ground: `no CI job runs it`, or `a CI job runs it,
# and it fetches nothing`. An entry on a file that no longer names mirror.gcr.io fails too: a
# ground that holds nothing any more is a ground nobody reads again. An entry naming a file the
# sweep does not read admits nothing, and is left alone. The sweep skips two things besides:
# .legion (Legion's per-issue run data and its role files) and this check's own two files,
# whose text names the registry to find it.
#
# THE TREE MODE READS THE FILES GIT TRACKS (`git ls-files -z`), never a walk of the live
# filesystem: the workflows and actions of CI's reach are the tracked files the two patterns
# match, and the sweep reads the tracked files. A test of the same CI leg can write and delete
# files in the checkout while this one runs: a walk listed a temporary file a Lean build was
# writing under .lake, and crashed reading it (merge group run 49790643865). So a file not yet
# added with `git add` is neither in CI's reach nor swept locally; CI's checkout holds every file
# committed. A listed path that is no readable regular file when it is read (a tracked file the
# checkout deleted, a gitlink, a link to a directory or to nothing) is skipped by the sweep, and
# is a file that is gone where CI's reach names it. A `git ls-files` that fails, or lists no
# file, is a refusal and never a clean pass.
#
# CHECKS 9 AND 10 AND THE NETWORK. The package mode's read of the package is one anonymous token
# request (`GET https://ghcr.io/token?scope=repository:cybermonklabs/legion/ci:pull&service=ghcr.io`)
# and one `HEAD https://ghcr.io/v2/cybermonklabs/legion/ci/manifests/<digest>` per row and per
# pinned digest no row holds, with an
# `Accept` naming the four index and manifest media types. Rule 10 adds, for each platform of
# each `built` row the package holds, `crane config --platform <platform>
# ghcr.io/cybermonklabs/legion/ci@<digest>`, which answers the image config a label is written
# in. That is the form of read .github/scripts/mirror-ci-images.sh makes for a row's Go
# version, with the crane .github/actions/install-crane puts on PATH in the ci-images job of
# image-publish.yaml and in the test leg that runs this mode; one reader of an image config, so the two cannot disagree
# about which bytes of an index they read. Rule 10 selects each registered platform rather than
# accepting whichever entry an index serves first. A read that fails for
# any reason — no crane on PATH, a refusal from the registry, an image carrying no label — is a
# refusal naming what failed, never a pass.
# A try of the token request or of a HEAD that ends in a transport error — a timeout, a refused
# or reset connection, a body cut off mid-answer, any other OSError that is not an HTTP answer,
# or an HTTP 429 or 5xx — is made again after a pause of half a second, and then of 1 second,
# three tries in all: such an error says ghcr.io did not answer that try, and nothing about what
# the package holds. The pauses are short because a try that timed out has already waited 30
# seconds; they only space out a 429 or a 5xx that came back at once. A row whose every try
# ended that way is refused as a row this mode could not read, naming the errors and the tries,
# never as a row the package lacks. Any other answer, a 404 among them, and a failure that is no
# transport error are taken at the try that got them, and rule 10's `crane config` is made once
# for each platform.
# A try ghcr.io stops answering ends at the 30-second socket timeout, so a read's three tries
# take about 91.5 seconds, and 17 rows of those would outlast a 25-minute
# timeout. So no try starts once 240 seconds have passed since this mode's first, and a row no
# try reached by then is refused for that reason: a retry storm against a registry that is down
# is worse than a clear refusal. The last try to start ends about 30 seconds later, and one
# `crane config` for each platform of a built row, which its own timeout ends at 120, can follow
# it, so where that row registers two platforms, as pgvector-textsearch's does, this mode ends
# within about 510 seconds wherever ghcr.io stops answering, about a third of the job's 25
# minutes. The
# figures are not hard limits, because urlopen's timeout bounds each socket operation rather
# than a whole try, and a name lookup has none. 240 seconds leave room for seven tries that time
# out before the deadline. A registry that answers nothing at all refuses the pull token after
# about 91.5 seconds, and no row is read.
# CI_IMAGES_MANIFEST_HEAD stands in for both reads. The check runs it with `<digest>` for a
# copied row or a pinned digest no row holds, or with `<digest> <label> <platform>` for each
# platform of a built row, once per
# try of that read, instead of reaching ghcr.io or running crane, and reads what it prints on
# stdout. Where its first word is an HTTP status code, that is the HEAD's status (200 = the
# package holds the digest, 404 = it does not, 429 or a 5xx = a transport error), and the word
# after it is the recipe label for the requested platform. Otherwise its first line names the
# transport error the try ended in, as `TimeoutError: The read operation timed out` does; a
# stand-in that prints nothing is refused at its first try. The seam's tries go through the
# network's own retry, with its three tries, its pauses of half a second and 1 second and its
# 240-second deadline, so a test counts the tries CI makes, and a row whose every try fails
# costs a test 1.5 seconds of pauses. The seam reads no pull token. A 200 for a built row must
# also give the recipe label for the requested platform: rule 10 refuses a status without a
# label rather than passing over that platform, because a seam that could turn a rule off is a
# seam that hides what the rule would have said. For a row of an image a Bazel target builds
# the check runs it with `<digest>`, then with `<digest> <label> <platform>` for each label
# BAZEL_ROW_FIELDS names on each registered platform, then with the row's tag alone, where the
# word after the 200 is the digest that tag names; a 200 without that word is refused too.
# check-ci-images.test.sh sets the seam to small scripts of its own, one printing the label its
# rule 10 cases drive the comparison with and one answering a row's tries from a list, in every
# case but its proxy case, which leaves the seam unset and reads through urllib behind a proxy
# on 127.0.0.1 that answers for ghcr.io itself and forwards nothing. No case reaches the network.
#
# Run from anywhere: .github/scripts/check-ci-images.sh tree
#                    .github/scripts/check-ci-images.sh package
# CI runs the tree mode as the Bazel test //.github/scripts:check_ci_images_tree and the package
# mode as //.github/scripts:check_ci_images_package. Its tests are //.github/scripts:check_ci_images_test.
set -euo pipefail

cd "$(dirname "$0")/../.."

# The mode is required, and names what it runs. A call with no mode, or with more than one word,
# fails here: a caller that says neither cannot be given one half of this check by default.
case "$#:${1:-}" in
  1:tree | 1:package) ;;
  *)
    echo "::error file=.github/scripts/check-ci-images.sh::this check takes one mode: \`tree\` reads the files of this tree and makes no network read, and \`package\` reads ghcr.io/cybermonklabs/legion/ci. Run \`.github/scripts/check-ci-images.sh tree\` or \`.github/scripts/check-ci-images.sh package\`." >&2
    exit 1
    ;;
esac
export CI_IMAGES_MODE="$1"

# The reference grammar is ci_images.py's, beside this script in the repository it checks,
# which PYTHONPATH names.
# PYTHONDONTWRITEBYTECODE keeps the imports from leaving a __pycache__ in the tree.
PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=.github/scripts${PYTHONPATH:+:$PYTHONPATH} python3 <<'PY'
import ast
import http.client
import json
import os
import re
import subprocess
import sys
import time
import urllib.error
import urllib.request
from collections.abc import Callable
from functools import partial
from pathlib import Path
from typing import NamedTuple

import yaml

from ci_images import (
    BAZEL_IMAGES,
    BAZEL_ROW_FIELDS,
    BazelImage,
    BUILT,
    BUILT_IMAGES,
    BUILT_WORKFLOW,
    DIGEST,
    UPSTREAM,
    bazel_image,
    bazel_label_matches,
    bazel_tag,
    built_image,
    canonical_host,
    recipe_sha256,
    row_kind,
    row_tag,
    split_reference,
    upstream_parts,
)


class LineLoader(yaml.SafeLoader):
    """SafeLoader that records each mapping's line, so a problem names where to edit."""


class Mapping(dict):
    """A YAML mapping that remembers where it was written. The lines are attributes, not keys: a
    document is never searched for a key the loader invented."""

    line: int
    lines: dict[str, int]


def _mapping_with_line(loader, node):
    mapping = Mapping(loader.construct_mapping(node, deep=False))
    mapping.line = node.start_mark.line + 1
    mapping.lines = {
        key.value: key.start_mark.line + 1 for key, _ in node.value if hasattr(key, "value")
    }
    return mapping


LineLoader.add_constructor(yaml.resolver.BaseResolver.DEFAULT_MAPPING_TAG, _mapping_with_line)


def line_of(value: object) -> int:
    return getattr(value, "line", 0)


def key_line(mapping: object, name: str) -> int:
    return getattr(mapping, "lines", {}).get(name, line_of(mapping))


# ---------------------------------------------------------------- data
# The half this run checks. The wrapper above admits `tree` and `package` alone, and the rules
# below ask for the package half by name.
PACKAGE = "package"
MODE = os.environ["CI_IMAGES_MODE"]

REGISTRY = "ghcr.io/cybermonklabs/legion/ci"
REPOSITORY = "cybermonklabs/legion/ci"
# The package as a job's `services:` and `container:` images name it: before it pulls such an
# image the runner logs in to a registry host of exactly ghcr.io or containers.pkg.github.com.
RUNNER_REGISTRY = "ghcr.io:443/cybermonklabs/legion/ci"
CI_IMAGES = Path(".github/ci-images.yaml")
MIRROR_SCRIPT = ".github/scripts/mirror-ci-images.sh"
MIRROR_JOB = "image-publish.yaml's ci-images job"
PUBLISH_DISPATCH = "gh workflow run image-publish.yaml --ref <branch>"
# The workflow that publishes a row of the second kind, and the Dockerfiles it builds with the
# label each build writes the hash of its whole build recipe into, are ci_images.py's
# BUILT_WORKFLOW and BUILT_IMAGES: the build reads the same table. Rule 8 holds every `built`
# row to a registered file, because a row naming another is a row no build pushes, which the
# hash says too: the path is in it, so a row naming another file of a context directory hashes
# to something other than the label the published image carries. Rule 10 reads the label back
# out of the image the row's digest names, and so is the only half of this check that can tell
# an edited recipe from the bytes the package serves.
# How rule 10 reads an image's label: `crane config` answers the config a label is written in,
# naming the platform selects the child config when the row names an index.
# MIRROR_SCRIPT reads a row's Go version with this same call, and CRANE_ACTION is the step that
# puts crane on PATH in MIRROR_JOB, which runs the copy, and in the test leg that runs this mode.
CRANE_ACTION = ".github/actions/install-crane"
BUN_PIN = Path(".bun-version")
WORKER_DOCKERFILE = Path("packages/daemon/docker/worker.Dockerfile")
# The compile stage that supplies the worker's tar binary through TAR_CHECKED_STAGE.
# Rule 6 accepts any registered image digest; package mode requires the main-only tar-build
# digest and holds both links from that stage to the installed binary.
TAR_STAGE = "tar"
TAR_CHECKED_STAGE = "tar-checked"
WORKER_TAR_PATH = "/usr/bin/tar"
TAR_BUILD = ".github/tar-build/tar-build.Dockerfile"
# The change base's state file of @ci_images_base (bazel/change_base.bzl), as a runfiles path
# below TEST_SRCDIR, which //.github/scripts:check_ci_images_package names: rule 10 reads the rows
# .github/ci-images.yaml holds at the base from beside it.
BASE_STATE = "CI_IMAGES_BASE_STATE"
# MODULE.bazel's oci.pull calls fetch the images requires-docker tests load, each for the
# oci_load of LOADERS that has the pull's name, and IMAGE_TAGS_FILE's IMAGE_TAGS gives each loader
# the tag it loads its image under. Rule 11 holds the two to each other and to the rows.
MODULE = Path("MODULE.bazel")
IMAGE_TAGS_FILE = Path("bazel/images/tags.bzl")
LOADERS = "//bazel/images"
DISPATCH_SCRIPT_TEST = Path("packages/envoy/infra/aws/dispatch_scripts_live_test.go")
# Rule 12: the loaders whose test holds the loaded tag to a string constant of its source, each
# with that file and constant. A loader IMAGE_TAGS does not tag holds nothing.
LOADED_CONSTANTS = {
    "ci_dispatch_aws_cli": (DISPATCH_SCRIPT_TEST, "AWSCLIImage"),
    "ci_dispatch_pgvector": (DISPATCH_SCRIPT_TEST, "PgvectorImage"),
    "ci_dispatch_postgres_client": (DISPATCH_SCRIPT_TEST, "PostgresClientImage"),
    "ci_pgvector_textsearch": (Path("packages/envoy/internal/testpg/testpg.go"), "Image"),
    "ci_nats_2_10": (Path("packages/envoy-client/test/nats-server.ts"), "NATS_IMAGE_DIGEST"),
    "ci_ubuntu_24_04": (Path("packages/pi-legion/scripts/skill-scenarios/rig.sh"), "judge_image"),
}
# The two upstream repositories a pin of this repository names: rule 3 asks for a row at each
# pin, and rule 7 holds a Dockerfile FROM on a GOLANG_REPOSITORY row to ARG GO_VERSION. Both are
# written as upstream_parts gives a repository, with Docker Hub's implicit `library/` spelled
# out.
BUN_REPOSITORY = "oven/bun"
GOLANG_REPOSITORY = "library/golang"
MIRROR = "mirror.gcr.io"
# `git ls-files` lists nothing of an untracked directory (.git, .jj, node_modules, .venv,
# .codegraph), so this set holds the one directory the sweep skips by name.
SWEEP_SKIP_DIRS = {".legion"}
SELF = {".github/scripts/check-ci-images.sh", ".github/scripts/check-ci-images.test.sh"}
ACCEPT = ",".join(
    (
        "application/vnd.oci.image.index.v1+json",
        "application/vnd.oci.image.manifest.v1+json",
        "application/vnd.docker.distribution.manifest.list.v2+json",
        "application/vnd.docker.distribution.manifest.v2+json",
    )
)

# How this mode reads ghcr.io. "CHECKS 9 AND 10 AND THE NETWORK" in the header says which tries
# are made again, and why these pauses, this deadline and these timeouts bound the whole run.
READ_TIMEOUT = 30
BACKOFF_SECONDS = (0.5, 1)
TRIES = len(BACKOFF_SECONDS) + 1
DEADLINE_SECONDS = 240
CRANE_TIMEOUT = 120

# Every file a CI job runs that names a container image. Each entry is a file: a directory would
# grow a file this check never read.
REACH = (
    *BUILT_IMAGES,
    # The CI tools image, which .github/workflows/ci-tools-image.yaml builds on main: no row names
    # it, but its FROM is held to a row like every other image a CI job fetches.
    ".github/ci-tools/ci-tools.Dockerfile",
    # The oci.pull calls, which fetch the images a requires-docker test loads.
    "MODULE.bazel",
    "packages/envoy/docker/Dockerfile",
    # The merge window worker's image, which //packages/envoy:merge_window_image builds in a
    # test-x86_64 leg of ci.yaml and release-envoy-listener.yaml releases.
    "packages/envoy/docker/merge-window.Dockerfile",
    str(DISPATCH_SCRIPT_TEST),
    "packages/envoy/infra/host/heldportwrapper/Dockerfile",
    # The front-door Tailscale image, which .github/workflows/frontdoor-tailscale-image.yaml builds.
    "packages/envoy/infra/frontdoor-tailscale/frontdoor-tailscale.Dockerfile",
    "packages/daemon/docker/worker.Dockerfile",
    "packages/envoy/internal/testnats/nats.go",
    "packages/envoy/internal/testpg/testpg.go",
    "packages/envoy/internal/tests3/seaweedfs.go",
    "packages/envoy/internal/eventstoreimage/main.go",
    "packages/envoy-client/test/nats-server.ts",
    ".github/scripts/dispatch-browser-visual-suite.sh",
    ".github/scripts/dispatch-e2e-prepare.sh",
    "packages/dispatch/e2e/visual-run.sh",
    "packages/pi-legion/scripts/skill-scenarios/rig.sh",
    "scripts/e2e/stage1-skeleton.sh",
    "packages/envoy/deploy/scripts/compose-2.12.2_test.sh",
    "scripts/e2e/issue-pod-start-kind.sh",
    "scripts/e2e/automatic-upgrade-kind.sh",
    "scripts/e2e/role-profile-kind.sh",
    "scripts/e2e/lib/kind-sandbox.sh",
    "scripts/e2e/tar-pin.sh",
    "scripts/e2e/broker-boot-recovery.sh",
    # The quality report's two image constants, ShellCheckImage and SqruffImage, which the report
    # runs with docker.
    "tools/quality/internal/tools/shellcheck.go",
    "tools/quality/internal/tools/sqruff.go",
)

# Each key is (file, variable name or expression). Its value gives the image's
# source and why this check does not need to read the image here.
IMAGE_FROM = {
    (".github/actions/pull-test-images/action.yml", "image"): (
        "each image is read from a Go string constant the caller's `consts:` input names "
        "(packages/envoy/internal/testnats/nats.go, packages/envoy/internal/testpg/testpg.go, "
        "packages/envoy/internal/tests3/seaweedfs.go), "
        "or comes from the `images:` input, which this check reads in the calling step."
    ),
    ("packages/pi-legion/scripts/skill-scenarios/rig.sh", "nats_image"): (
        "scripts/e2e/lib/nats-image.sh sets it to testnats.HubImage, the Go string constant "
        "packages/envoy/internal/testnats/nats.go declares, which is in the reach above and whose "
        "reference this check reads"
    ),
    ("scripts/e2e/issue-pod-start-kind.sh", "kind_busybox"): (
        "scripts/e2e/lib/kind-sandbox.sh, which the script sources, assigns it the busybox copy of "
        ".github/ci-images.yaml by digest; that file is in the reach above, and this check reads "
        "the reference in it"
    ),
    ("scripts/e2e/broker-boot-recovery.sh", "nginx_image"): (
        "the script sets it to its default_image, which it assigns the nginx copy of "
        ".github/ci-images.yaml by digest, and this check reads that assignment; only a run by "
        "hand passes --nginx-image, and the hosted e2e workflow runs the script with no argument"
    ),
    ("scripts/e2e/role-profile-kind.sh", "kind_busybox"): (
        "scripts/e2e/lib/kind-sandbox.sh, which the script sources, assigns it the busybox copy of "
        ".github/ci-images.yaml by digest; that file is in the reach above, and this check reads "
        "the reference in it"
    ),
    ("scripts/e2e/automatic-upgrade-kind.sh", "image"): (
        "the worker image of the checkout under test: LEGION_E2E_IMAGE, else "
        "kind_sandbox_worker_image of scripts/e2e/lib/kind-sandbox.sh, which resolves "
        "ghcr.io/cybermonklabs/legion-worker:sha-<head> to its digest; worker-image.yaml builds it "
        "from that commit, and .github/ci-images.yaml pins no copy of it to compare"
    ),
}

NO_CI_JOB = "no CI job runs it"
FETCHES_NOTHING = "a CI job runs it, and it fetches nothing"

# Every file outside the reach that may name mirror.gcr.io, and the one ground that admits it.
# `no CI job runs it`: the devbox live proofs and their libraries, single-node Compose,
# the walkthrough recorder, documentation, and the legacy-subjects gate
# (packages/envoy/scripts/legacy-subjects-gate.sh) and its purge driver (legacy-subjects-purge.sh),
# whose nats-box digest each writes into its Jobs (the deployment's own moveImage pin) is pulled
# only by the cluster an operator runs the gate against.
# `a CI job runs it, and it fetches nothing`: a script a CI job runs whose mirror.gcr.io text no
# job ever hands to a registry — the load test's cluster copy (packages/envoy/loadtest/cluster/),
# whose cluster.test.sh a test-x86_64 leg runs (//packages/envoy/loadtest:cluster_test) with a
# fake `kubectl` on PATH, sources cluster.sh, templates nats.yaml and runs render-nats.sh
# --pin-from, which takes each digest from the committed nats.yaml; the images are pulled only by
# a cluster an operator points cluster.sh at.
EXCEPTIONS = {
    "docs/kubernetes/running-a-workload-in-the-cluster-from-a-role.md": NO_CI_JOB,
    "docs/plans/2026-10-14-dispatch-gcp-plan.md": NO_CI_JOB,
    "docs/plans/2026-10-14-envoy-infra-plan.md": NO_CI_JOB,
    "docs/solutions/github/an-image-pull-that-fails-in-ci-is-this-repositorys-own-package-read-the-failure-do-not-re-run-pr2512.md": NO_CI_JOB,
    "docs/site/media/walkthroughs/legion-operator/record-casts.sh": NO_CI_JOB,
    "docs/solutions/testing/a-docker-run-line-is-proven-from-a-pod-with-no-container-runtime-as-a-two-container-job-whose-client-ships-in-the-image-pr2498.md": NO_CI_JOB,
    "packages/envoy/deploy/compose/single-node.compose.yml": NO_CI_JOB,
    "scripts/e2e/burstable-kind.sh": NO_CI_JOB,
    "scripts/e2e/controller-sweep-kind.sh": NO_CI_JOB,
    "scripts/e2e/share-volumes-kind.sh": NO_CI_JOB,
    "packages/envoy/loadtest/cluster/cluster.sh": FETCHES_NOTHING,
    "packages/envoy/loadtest/cluster/cluster.test.sh": FETCHES_NOTHING,
    "packages/envoy/loadtest/cluster/manifests/nats.yaml": FETCHES_NOTHING,
    "packages/envoy/loadtest/cluster/render-nats.sh": FETCHES_NOTHING,
    "packages/envoy/loadtest/vm/vm.test.sh": FETCHES_NOTHING,
    "packages/envoy/loadtest/vm/deployment.example.json": FETCHES_NOTHING,
    "packages/envoy/scripts/legacy-subjects-gate.sh": NO_CI_JOB,
    "packages/envoy/scripts/legacy-subjects-purge.sh": NO_CI_JOB,
}

# ---------------------------------------------------------------- reference grammar
# The grammar of a reference, and the two readers of one, are ci_images.py's, imported above:
# mirror-ci-images.sh reads a row's upstream with the same two.
VARIABLE = re.compile(r"\$\{?([A-Za-z_][A-Za-z0-9_]*)\}?")
STEP_EXPRESSION = re.compile(r"\s*\$\{\{\s*([^{}]+?)\s*\}\}\s*")
ASSIGNMENT = re.compile(r"^(?:export\s+)?([A-Za-z_][A-Za-z0-9_]*)=(\S*)")
STRING = re.compile(r"\"([^\"\n\\]*)\"|'([^'\n\\]*)'|`([^`\n\\]*)`")
GO_VERSION_ARG = re.compile(r"^ARG\s+GO_VERSION=(\S+)\s*$")
FETCH_VERBS = {"pull", "run", "create"}

problems: list[str] = []
used_image_from: set[tuple[str, str]] = set()


def one_line(value: object) -> str:
    """A value quoted into a message cannot carry newlines: a block scalar in a workflow would
    otherwise reach the Actions log as its own `::stop-commands::` line."""
    return " ".join(str(value).split())


def fatal(message: str) -> None:
    """Nothing downstream can be judged without the rows, so stop here."""
    print(f"::error file={CI_IMAGES}::{message}", file=sys.stderr)
    raise SystemExit(1)


def reads_as_reference(text: str) -> bool:
    """A value this check reads as an image reference where its position does not already say it
    is one: a Go or TypeScript string, a shell assignment, a word of a docker command. Three
    shapes are read as one, and the reason each needs a rule of its own is that other things are
    written the same way:
      * anything carrying a digest. Nothing else is;
      * a registry or a namespace and a tag (`mirror.gcr.io/library/nats:2.10`, `oven/bun:1.4.4`).
        A Go import path (`github.com/owner/module`) is shaped like the untagged form, so a tag
        or a digest is required here;
      * one name and a tag (`nats:2.10`), where the tag starts with a digit or is `latest` and
        the name is not an address. A TypeScript module specifier (`node:crypto`, `bun:test`)
        and a host and port (`127.0.0.1:4222`) are written the same way, and the tag, which
        names a release, is what tells them apart."""
    parts = split_reference(text)
    if not parts:
        return False
    host, path, tag, digest = parts
    if digest:
        return True
    if not tag:
        return False
    if host or "/" in path:
        return True
    return (tag[0].isdigit() or tag == "latest") and not re.fullmatch(r"[0-9.]+", path)


def unquote(word: str) -> str:
    for quote in ('"', "'"):
        if len(word) > 1 and word.startswith(quote) and word.endswith(quote):
            return word[1:-1]
    return word


def read_text(path: Path) -> str | None:
    """A file's text, or None where it is not decodable as UTF-8."""
    try:
        return path.read_bytes().decode("utf-8")
    except UnicodeDecodeError:
        return None


def locate(lines: list[str], start: int, needle: str) -> int:
    """The first line at or after `start` (1-based) holding `needle`, else `start`. A problem in
    a `run:` script is reported where the reader has to edit, not at the step's first line."""
    for number in range(max(start, 1), len(lines) + 1):
        if needle in lines[number - 1]:
            return number
    return start


# ---------------------------------------------------------------- the rows
if not CI_IMAGES.is_file():
    fatal(f"{CI_IMAGES} is missing: it is the one place that says which image a digest is")
try:
    document = yaml.load(CI_IMAGES.read_text(), Loader=LineLoader)
except yaml.YAMLError as error:
    fatal(f"{CI_IMAGES} is not valid YAML: {one_line(error)}")
if not isinstance(document, dict):
    fatal(f"{CI_IMAGES} is not a mapping of `registry:` and `images:`")
if document.get("registry") != REGISTRY:
    fatal(
        f"{CI_IMAGES}:{key_line(document, 'registry')}: registry is "
        f"{one_line(document.get('registry'))}, and every consumer names {REGISTRY}. Rewrite the "
        f"row, or change this check and every reference with it."
    )
rows = document.get("images")
if not isinstance(rows, list) or not rows:
    fatal(f"{CI_IMAGES}:{key_line(document, 'images')}: images is empty, so nothing is checked")


class Row(NamedTuple):
    """One row of .github/ci-images.yaml this check could read: the line it is written on, and
    the four things the rules below read it for. `kind` is UPSTREAM or BUILT, and `source` is
    what that kind says the row's bytes came from: the upstream reference for an UPSTREAM row,
    and the Dockerfile or BUILD.bazel this repository builds the image from for a BUILT one."""

    line: int
    kind: str
    source: str
    tag: str
    digest: str


readable: list[Row] = []
bazel_fields: dict[int, dict[str, str]] = {}
for row in rows:
    line = line_of(row) or key_line(document, "images")
    if not isinstance(row, dict):
        problems.append(
            f"{CI_IMAGES}:{line}: this row is not a mapping of upstream or built, tag, digest"
        )
        continue
    kind_and_source = row_kind(row)
    # Which kind a row is, is row_kind's; WHY a row is neither is this rule's, and the four
    # shapes it refuses are the four row_kind answers None for. The keys are read again here
    # for the message alone.
    if kind_and_source is None:
        upstream, built = row.get("upstream"), row.get("built")
        if upstream is not None and built is not None:
            problems.append(
                f"{CI_IMAGES}:{key_line(row, 'built')}: this row carries both `upstream:` and "
                f"`built:`, and a row is one or the other: a copy {MIRROR_SCRIPT} makes, or an "
                f"image this repository builds. A row with both says two different things about "
                f"where its bytes came from. Delete the key that is not this row's."
            )
        elif upstream is None and built is None:
            problems.append(
                f"{CI_IMAGES}:{line}: this row carries neither `upstream:` nor `built:`, and a "
                f"row is one or the other: `upstream:` is the image {MIRROR_SCRIPT} copies "
                f"from, and `built:` is the Dockerfile this repository builds the image from. "
                f"Give it one of the two."
            )
        elif built is not None:
            problems.append(
                f"{CI_IMAGES}:{key_line(row, 'built')}: this row's built is {one_line(built)}, "
                f"and it names the Dockerfile this repository builds the image from."
            )
        else:
            problems.append(
                f"{CI_IMAGES}:{key_line(row, 'upstream')}: this row has no upstream, and "
                f"{MIRROR_SCRIPT} copies from it"
            )
        continue
    kind, source = kind_and_source
    tag, digest = row.get("tag"), row.get("digest")
    if kind == BUILT and not Path(source).is_file():
        problems.append(
            f"{CI_IMAGES}:{key_line(row, 'built')}: this row is built from "
            f"{one_line(source)}, and this tree holds no such file, so nothing builds the "
            f"row. Name a Dockerfile in {', '.join(BUILT_IMAGES)}, or delete the row."
        )
        continue
    bazel = bazel_image(source) if kind == BUILT else None
    if not isinstance(tag, str) or not tag.strip():
        rule = (
            "the upstream repository's last path element, then the upstream tag when this row "
            "names one, then the first eight hex characters of the digest"
            if kind == UPSTREAM
            else f"the tag {bazel.signer} pushes, {bazel.tag_prefix} then the commit it built"
            if bazel
            else "the Dockerfile's name without the .Dockerfile suffix, then the first eight "
            "hex characters of the digest"
        )
        problems.append(
            f"{CI_IMAGES}:{key_line(row, 'tag')}: the row for {one_line(source)} has no tag. "
            f"An untagged manifest is a package version nothing names, and a retention policy "
            f"may delete a digest a job pins. Give it one: {rule}."
        )
        continue
    if not isinstance(digest, str) or not DIGEST.fullmatch(digest.strip()):
        read_it = (
            f"Read it with `crane digest {one_line(source)}`."
            if kind == UPSTREAM
            else f"Use the digest printed by the workflow that builds {one_line(source)}."
        )
        problems.append(
            f"{CI_IMAGES}:{key_line(row, 'digest')}: the row for {one_line(source)} has digest "
            f"{one_line(digest)}, which is not sha256: and 64 hex characters. {read_it}"
        )
        continue
    if bazel:
        fields = {name: row.get(name) for name in BAZEL_ROW_FIELDS}
        wrong = [
            name for name, value in fields.items()
            if not isinstance(value, str) or not BAZEL_ROW_FIELDS[name][1].fullmatch(value)
        ]
        if wrong:
            problems.append(
                f"{CI_IMAGES}:{line}: the row built from {one_line(source)} carries "
                + ", ".join(f"{name} {one_line(fields[name])}" for name in wrong)
                + f". A row of an image {bazel.signer} builds records the release its image's "
                f"server announces, as its config's labels name it: `git_commit`, 7 to 40 hex "
                f"characters that start the {BAZEL_ROW_FIELDS['git_commit'][0]} label, and "
                f"`version`, the {BAZEL_ROW_FIELDS['version'][0]} label, as 2.15.4 is."
            )
            continue
        bazel_fields[line] = fields
    readable.append(Row(line, kind, source, tag.strip(), digest.strip()))


def verdict(what: str, summary: str) -> None:
    """Prints the problems this mode found, and its own summary line. Each mode ends here."""
    for problem in problems:
        print(problem, file=sys.stderr)
    if problems:
        print(f"::error::{len(problems)} problem(s) {what}", file=sys.stderr)
        raise SystemExit(1)
    print(summary)
    raise SystemExit(0)


# ---------------------------------------------------------------- rules 9, 10: the package
class PackageRead(NamedTuple):
    """What this mode read about one row's digest. `status` is the HTTP status of the manifest
    HEAD rule 9 reads, and `unread`, where no try of that HEAD got an answer from ghcr.io, says
    why there is none. `labels` holds the recipe label of each registered platform of a built
    row, which rule 10 holds the row's build recipe to, and `trouble` says why a read that was
    made gave no label. For a `built` row the package holds, one of the two is always set: a
    read that gave no label is a read rule 10 refuses on, never one it passes over. For a row
    built from a BUILD.bazel BAZEL_IMAGES registers, `bazel_labels` holds the labels
    BAZEL_ROW_FIELDS names on each registered platform, and `tag_digest` the digest the row's
    tag names in the package, or `trouble` says why a read gave neither."""

    status: str
    labels: dict[str, str]
    trouble: str
    unread: str = ""
    bazel_labels: dict[str, dict[str, str]] | None = None
    tag_digest: str = ""


def platform_labels(digest: str, platform: str) -> tuple[dict[str, str], str]:
    """The labels of the requested platform's config, or why there are none."""
    reference = f"{REGISTRY}@{digest}"
    args = ["crane", "config", "--platform", platform, reference]
    call = " ".join(args)
    try:
        done = subprocess.run(
            args, capture_output=True, text=True, check=False, timeout=CRANE_TIMEOUT
        )
    except Exception as error:  # noqa: BLE001 - every failure to read the package is a refusal
        return {}, (
            f"`{call}` would not run ({type(error).__name__}: {one_line(error)}), and "
            f"{CRANE_ACTION} is what puts crane on PATH before this mode runs"
        )
    if done.returncode != 0:
        return {}, (
            f"`{call}` exited {done.returncode} "
            f"({one_line(done.stderr) or 'saying nothing on stderr'})"
        )
    try:
        config = json.loads(done.stdout)
    except ValueError as error:
        return {}, f"`{call}` answered what is not an image config ({one_line(error)})"
    actual = f"{config.get('os')}/{config.get('architecture')}" if isinstance(config, dict) else ""
    # The --platform flag selects a child from an index. Check the config too: a direct
    # manifest has no children to select and cannot stand in for both platforms.
    if actual != platform:
        return {}, f"`{call}` returned platform {actual or 'unknown'}, not {platform}"
    labels = (config.get("config") or {}).get("Labels") or {}
    return {name: one_line(value) for name, value in labels.items() if value}, ""


def source_label(digest: str, name: str, platform: str) -> tuple[str, str]:
    """Read a recipe label from the requested platform's config."""
    labels, trouble = platform_labels(digest, platform)
    if trouble:
        return "", trouble
    carried = labels.get(name, "")
    if not carried:
        return "", f"the image at that digest on {platform} carries no {name} label"
    return carried, ""


class Reply(NamedTuple):
    """One try of a read of ghcr.io. `status` is the HTTP status it answered and `value` what
    came with it; where the try got no HTTP answer, `error` names the transport error it ended
    in."""

    status: str
    value: str
    error: str


def ghcr_once(
    url: str, headers: dict[str, str], method: str, take: Callable[..., str] | None = None
) -> Reply:
    """One try of a read of ghcr.io, `take` reading the answer's body. The request is built
    here, once per try, because urllib's proxy handler rewrites the request it is handed, and a
    retry must not inherit that rewrite of an earlier try. An OSError that is not an HTTP
    answer, and a body cut off mid-answer, which http.client raises as IncompleteRead and not as
    an OSError, are transport errors wherever they are raised, in the read of the body as in
    urlopen: a registry that stops answering mid-body has answered no more than one that never
    accepted the connection."""
    request = urllib.request.Request(url, headers=headers, method=method)
    try:
        with urllib.request.urlopen(request, timeout=READ_TIMEOUT) as answer:
            return Reply(str(answer.status), take(answer) if take else "", "")
    except urllib.error.HTTPError as error:
        return Reply(str(error.code), "", "")
    except (OSError, http.client.IncompleteRead) as error:
        return Reply("", "", f"{type(error).__name__}: {one_line(error)}")


HTTP_STATUS = re.compile(r"[0-9]{3}")


def seam_once(command: str, *args: str) -> Reply:
    """One try of the read CI_IMAGES_MANIFEST_HEAD stands in for, run with `args` (a row's
    digest, and for a platform of a built row its label and that platform) and read as the
    header's seam paragraph says: a status and the label after it, or else a line naming a
    transport error."""
    done = subprocess.run([command, *args], capture_output=True, text=True, check=False)
    words = done.stdout.split()
    if not words:
        raise ValueError(
            f"the CI_IMAGES_MANIFEST_HEAD stand-in {one_line(command)} printed nothing"
        )
    if HTTP_STATUS.fullmatch(words[0]):
        return Reply(words[0], words[1] if len(words) > 1 else "", "")
    return Reply("", "", one_line(done.stdout.strip().splitlines()[0]))


def read_ghcr(what: str, once: Callable[[], Reply], deadline: float) -> tuple[Reply | None, str]:
    """The reply of the first of `once`'s tries that ghcr.io answered, else None and the clause
    that says why there is none. A try that ends in a transport error, or in an HTTP 429 or 5xx,
    is made again after the next of BACKOFF_SECONDS; any other reply, a 404 among them, is
    returned at the try that got it, and a failure that is no transport error ends the read
    there. No try starts at or after `deadline`, which is the whole run's and not this read's."""
    errors: list[str] = []
    for pause in (0, *BACKOFF_SECONDS):
        if time.monotonic() + pause >= deadline:
            break
        time.sleep(pause)
        try:
            reply = once()
        except Exception as error:  # noqa: BLE001 - every failure to read the package is a refusal
            return None, (
                f"{what} ended in {type(error).__name__}: {one_line(error)}, which is not a "
                f"transport error, so it was not tried again"
            )
        if reply.error:
            errors.append(reply.error)
        elif reply.status == "429" or reply.status.startswith("5"):
            errors.append(f"HTTP {reply.status}")
        else:
            return reply, ""
    deadline_passed = (
        f"this mode starts no read of ghcr.io once {DEADLINE_SECONDS} seconds have passed "
        "since its first"
    )
    if not errors:
        return None, f"{what} was never tried, because {deadline_passed}"
    tries = "its one try" if len(errors) == 1 else f"each of its {len(errors)} tries"
    cut = "" if len(errors) == TRIES else f", and no other try started, because {deadline_passed}"
    return None, (
        f"{what} ended in a transport error at {tries} ({'; '.join(dict.fromkeys(errors))}){cut}"
    )


def bazel_read(
    image: BazelImage,
    labels_of: Callable[[str], tuple[dict[str, str], str]],
    tag_once: Callable[[], Reply],
    tag: str,
    deadline: float,
) -> tuple[dict[str, dict[str, str]], str, str]:
    """The labels BAZEL_ROW_FIELDS names on each platform `image` registers, read with
    `labels_of`, the digest the row's `tag` names in the package, read with `tag_once`, and why
    a read gave neither."""
    found: dict[str, dict[str, str]] = {}
    for platform in image.platforms:
        labels, trouble = labels_of(platform)
        if trouble:
            return found, "", trouble
        found[platform] = {label: labels.get(label, "") for label, _ in BAZEL_ROW_FIELDS.values()}
    what = f"a manifest HEAD of the tag {tag}"
    reply, unread = read_ghcr(what, tag_once, deadline)
    if reply is None:
        return found, "", unread
    if reply.status != "200" or not DIGEST.fullmatch(reply.value):
        return found, "", f"{what} answered {reply.status or 'nothing'} and no digest"
    return found, reply.value, ""


def seam_labels(
    command: str, digest: str, deadline: float, platform: str
) -> tuple[dict[str, str], str]:
    """The labels BAZEL_ROW_FIELDS names, as CI_IMAGES_MANIFEST_HEAD answers for `platform`."""
    labels = {}
    for label, _ in BAZEL_ROW_FIELDS.values():
        reply, unread = read_ghcr(
            "a manifest HEAD", partial(seam_once, command, digest, label, platform), deadline
        )
        if reply is None:
            return labels, unread
        if reply.status != "200" or not reply.value:
            return labels, (
                f"the CI_IMAGES_MANIFEST_HEAD stand-in {one_line(command)} printed "
                f"{reply.status or 'nothing'} and no {label} label after it for {platform}"
            )
        labels[label] = reply.value
    return labels, ""


def package_reads(rows: list[Row], pins: list[str]) -> dict[str, PackageRead]:
    """What the package says about each row, and about each pinned digest no row holds, by
    digest. A pin gets the manifest HEAD alone: no recipe is held to it. CI_IMAGES_MANIFEST_HEAD
    stands in for both reads, so a test drives this mode without the network, and its tries go
    through read_ghcr as the network's do."""
    deadline = time.monotonic() + DEADLINE_SECONDS
    command = os.environ.get("CI_IMAGES_MANIFEST_HEAD", "")
    if command:
        out = {}
        for row in rows:
            image = built_image(row.source) if row.kind == BUILT else None
            reads = {}
            trouble = ""
            unread = ""
            status = ""
            for platform in image.platforms if image else ("",):
                args = (row.digest, image.label, platform) if image else (row.digest,)
                reply, unread = read_ghcr(
                    "a manifest HEAD", partial(seam_once, command, *args), deadline
                )
                if reply is None:
                    status = ""
                    break
                # The stand-in covers both reads. A status alone cannot pass rule 10: this seam
                # stands in for the whole of the package read, so a half-answer it passed over
                # would turn rule 10 off and no run would say so.
                status = reply.status
                if status != "200" or image is None:
                    break
                if not reply.value:
                    trouble = (
                        f"the CI_IMAGES_MANIFEST_HEAD stand-in {one_line(command)} printed a "
                        f"status and no {image.label} label after it for {platform}, so it "
                        f"answered for the manifest and not for the image's label. Have it print "
                        f"that label after the status, or unset CI_IMAGES_MANIFEST_HEAD and let "
                        f"this check read the package itself"
                    )
                    break
                reads[platform] = reply.value
            bazel = bazel_image(row.source) if row.kind == BUILT else None
            if bazel and status == "200":
                found, tagged, trouble = bazel_read(
                    bazel,
                    partial(seam_labels, command, row.digest, deadline),
                    partial(seam_once, command, row.tag),
                    row.tag,
                    deadline,
                )
                out[row.digest] = PackageRead(
                    status, reads, trouble, unread=unread, bazel_labels=found, tag_digest=tagged
                )
                continue
            out[row.digest] = PackageRead(status, reads, trouble, unread=unread)
        for digest in pins:
            reply, unread = read_ghcr(
                "a manifest HEAD", partial(seam_once, command, digest), deadline
            )
            out[digest] = PackageRead(reply.status if reply else "", {}, "", unread=unread)
        return out
    reply, unread = read_ghcr(
        "the pull token request",
        partial(
            ghcr_once,
            f"https://ghcr.io/token?scope=repository:{REPOSITORY}:pull&service=ghcr.io",
            {},
            "GET",
            lambda answer: json.load(answer)["token"],
        ),
        deadline,
    )
    if reply is not None and reply.status != "200":
        unread = f"the pull token request answered HTTP {reply.status}"
    if reply is None or unread:
        problems.append(
            f"{CI_IMAGES}:1: ghcr.io would not issue a pull token for {REPOSITORY}: {unread}, "
            f"so this check cannot tell which rows and pins the package holds."
        )
        return {}
    token = reply.value
    out = {}
    for row in rows:
        head_once = partial(
            ghcr_once,
            f"https://ghcr.io/v2/{REPOSITORY}/manifests/{row.digest}",
            {"Authorization": f"Bearer {token}", "Accept": ACCEPT},
            "HEAD",
        )
        head, unread = read_ghcr("a manifest HEAD", head_once, deadline)
        status = head.status if head else ""
        # The label is read for a `built` row alone, and only where the package holds the
        # digest: rule 9 already refuses a digest the package lacks or ghcr.io did not answer
        # for, and an image that is not there has no config to read.
        labels = {}
        trouble = ""
        image = built_image(row.source) if row.kind == BUILT else None
        if image and status == "200":
            for platform in image.platforms:
                label, trouble = source_label(row.digest, image.label, platform)
                if trouble:
                    break
                labels[platform] = label
        bazel = bazel_image(row.source) if row.kind == BUILT else None
        if bazel and status == "200":
            tag_once = partial(
                ghcr_once,
                f"https://ghcr.io/v2/{REPOSITORY}/manifests/{row.tag}",
                {"Authorization": f"Bearer {token}", "Accept": ACCEPT},
                "HEAD",
                lambda answer: answer.headers.get("Docker-Content-Digest", ""),
            )
            found, tagged, trouble = bazel_read(
                bazel, partial(platform_labels, row.digest), tag_once, row.tag, deadline
            )
            out[row.digest] = PackageRead(
                status, labels, trouble, unread=unread, bazel_labels=found, tag_digest=tagged
            )
            continue
        out[row.digest] = PackageRead(status, labels, trouble, unread=unread)
    for digest in pins:
        head_once = partial(
            ghcr_once,
            f"https://ghcr.io/v2/{REPOSITORY}/manifests/{digest}",
            {"Authorization": f"Bearer {token}", "Accept": ACCEPT},
            "HEAD",
        )
        head, unread = read_ghcr("a manifest HEAD", head_once, deadline)
        out[digest] = PackageRead(head.status if head else "", {}, "", unread=unread)
    return out


# Rule 2's tag is .github/scripts/ci_images.py's row_tag, the rule the build writes a tag with
# and this check holds a row to: one function, so no row can carry a tag the build gives it and
# this check refuses.


by_digest: dict[str, Row] = {}
by_tag: dict[str, Row] = {}
for row in readable:
    line, kind, source, tag, digest = row
    earlier = by_digest.get(digest)
    if earlier is not None:
        problems.append(
            f"{CI_IMAGES}:{line}: {digest} is also the digest of the row for "
            f"{one_line(earlier.source)} on line {earlier.line}. The row is what says which "
            f"image a digest is, so one digest names one row: delete one of them."
        )
    else:
        by_digest[digest] = row
    earlier = by_tag.get(tag)
    if earlier is not None:
        problems.append(
            f"{CI_IMAGES}:{line}: tag {tag} is also the tag of the row for "
            f"{one_line(earlier.source)} on line {earlier.line}, and the second copy would move "
            f"the tag off the first row's digest. Give one of them another tag."
        )
    else:
        by_tag[tag] = row
    bazel = bazel_image(source) if kind == BUILT else None
    if bazel:
        if not bazel_tag(source, tag):
            problems.append(
                f"{CI_IMAGES}:{line}: tag {tag} is not {bazel.tag_prefix} and 40 hex characters, "
                f"the tag {bazel.signer} pushes when it publishes {bazel.target} at the commit it "
                f"built on {bazel.source_ref}. A row of that image names the tag its publish "
                f"pushed, which keeps the manifest named in the package. Name this row the tag "
                f"that run pushed."
            )
        continue
    wanted = row_tag(kind, source, digest)
    if tag != wanted:
        gives = "upstream" if kind == UPSTREAM else "Dockerfile"
        problems.append(
            f"{CI_IMAGES}:{line}: tag {tag} is not {wanted}, the tag this row's {gives} and "
            f"digest give it. The last eight characters are what keeps one tag on one digest. A "
            f"tag without them is a tag another digest of the same image can take, and the copy "
            f"that takes it moves the tag off the digest consumers pin. The rest names the image "
            f"a reader of the package sees. Name this row {wanted}."
        )


# Rule 8: a `built` row names a Dockerfile BUILT_IMAGES registers. Rule 1 has already held
# `built` to a file this tree holds; this rule holds it to a file the shared workflow builds,
# because a row built from any other file is a row no build pushes — so rule 10, which reads
# the published image's recipe hash back out of the registry, would hold the row to a recipe
# no build ever ran, and refuse it there. That holds for a file of a registered Dockerfile's
# own directory as much as for one anywhere else, because recipe_sha256 folds the Dockerfile's
# path in beside the files of the context; the argument for that path is written in
# recipe_sha256's own docstring, beside the fold. This rule is that refusal made in the tree mode:
# the tree alone says which files the workflow builds, so the row is refused on every change
# rather than in the one job that reads the package. The path is compared as a path, which is
# how the build reads the same key when it looks its own row up.
for row in readable:
    if row.kind == BUILT and built_image(row.source) is None and bazel_image(row.source) is None:
        problems.append(
            f"{CI_IMAGES}:{row.line}: this row is built from {one_line(row.source)}, and "
            f"{BUILT_WORKFLOW} builds only the Dockerfiles .github/scripts/ci_images.py's "
            f"BUILT_IMAGES registers ({', '.join(BUILT_IMAGES)}), so nothing builds "
            f"this row: no build ever pushed an image from {one_line(row.source)}, and rule 10 "
            f"refuses this row in the package mode, where it holds the published image to the "
            f"hash of a recipe no build ever ran — that hash covers the Dockerfile's own "
            f"path, so a row naming another file of a registered Dockerfile's directory is "
            f"refused there too (.github/scripts/ci_images.py's recipe_sha256 says why the "
            f"path is in it). This is that refusal in the tree mode, which reads "
            f"this tree alone. Name a registered Dockerfile, or register {one_line(row.source)} "
            f"in BUILT_IMAGES and give it an image-publish.yaml job that calls {BUILT_WORKFLOW}. "
            f"A row of an image a Bazel target builds names a BUILD.bazel BAZEL_IMAGES registers "
            f"({', '.join(BAZEL_IMAGES)})."
        )


# Rule 3: a version this repository pins elsewhere that no row carries. One row carrying the pin
# is enough, and a row for another version is admitted, because a bump lands its row in the
# commit before the pin: image-publish.yaml's ci-images job copies the row, and the commit that moves the
# pin and the FROMs then pulls a digest the package already holds. Nothing loosens by admitting
# the extra row: rule 6 refuses a FROM whose digest no row holds, rule 7 refuses a FROM on a
# library/golang row of any Go but the pinned one, and .github/scripts/check-bun-version.sh
# refuses a FROM on a row of any Bun but the pinned one.
if not BUN_PIN.is_file():
    fatal(f"{BUN_PIN} is missing: the oven/bun rows of {CI_IMAGES} carry the version it pins")
bun_pin = BUN_PIN.read_text().strip()
worker_text = read_text(WORKER_DOCKERFILE)
if worker_text is None:
    fatal(
        f"{WORKER_DOCKERFILE} is missing or is not readable as text: the library/golang row of "
        f"{CI_IMAGES} carries the version its ARG GO_VERSION pins"
    )
go_pin = ""
for text in worker_text.splitlines():
    found = GO_VERSION_ARG.match(text)
    if found:
        go_pin = found.group(1)
if not go_pin:
    fatal(f"{WORKER_DOCKERFILE} declares no ARG GO_VERSION=<version>, which a golang row copies")

carried_by: dict[str, list[str]] = {BUN_REPOSITORY: [], GOLANG_REPOSITORY: []}
for _, kind, source, _, _ in readable:
    # A built row's source is a Dockerfile of this repository and no upstream repository at
    # all, so it is neither the oven/bun row nor the library/golang row this rule asks for.
    if kind != UPSTREAM:
        continue
    _, repository, carried, _ = upstream_parts(source)
    if repository in carried_by:
        carried_by[repository].append(carried)
if not any(carried in {bun_pin, f"{bun_pin}-slim"} for carried in carried_by[BUN_REPOSITORY]):
    problems.append(
        f"{CI_IMAGES}:{key_line(document, 'images')}: no row copies oven/bun:{bun_pin}, and "
        f"{BUN_PIN} locks {bun_pin}. Add that row (the `-slim` suffix is a row of its own) and "
        f"name its digest, and {MIRROR_JOB} publishes it. Raising Bun is two commits: this row "
        f"first, then {BUN_PIN}, the ARG and every FROM."
    )
if not any(carried.partition("-")[0] == go_pin for carried in carried_by[GOLANG_REPOSITORY]):
    problems.append(
        f"{CI_IMAGES}:{key_line(document, 'images')}: no row copies library/golang at the "
        f"version {WORKER_DOCKERFILE} pins ARG GO_VERSION={go_pin}. Add the row "
        f"golang:{go_pin}-alpine and name its digest, and {MIRROR_JOB} publishes it. Raising Go "
        f"is two commits: this row first, then the ARG and every FROM."
    )

# ---------------------------------------------------------------- the files git tracks
# Every file the tree mode finds rather than names it finds here: the workflows and actions of
# CI's reach and the files of the mirror.gcr.io sweep, as "THE TREE MODE READS THE FILES GIT
# TRACKS" in the header says, and why.
tracked: list[str] = []
unlisted = ""
# The package mode runs in Bazel's runfiles copy, which is no git checkout (bazel/sh/harness.sh),
# so it lists nothing from git: it finds the workflows and actions by glob and reads each file of
# REACH where it is, below.
if MODE != PACKAGE:
    try:
        listing = subprocess.run(["git", "ls-files", "-z"], capture_output=True, check=False)
    except OSError as error:
        unlisted = f"`git ls-files -z` would not run ({type(error).__name__}: {one_line(error)})"
    else:
        tracked = list(
            dict.fromkeys(os.fsdecode(name) for name in listing.stdout.split(b"\0") if name)
        )
        if listing.returncode:
            unlisted = (
                f"`git ls-files -z` exited {listing.returncode} "
                f"({one_line(listing.stderr.decode(errors='replace')) or 'saying nothing on stderr'})"
            )
        elif not tracked:
            unlisted = "`git ls-files -z` listed no file"
if unlisted:
    problems.append(
        f".github/scripts/check-ci-images.sh:1: {unlisted}, so this check cannot tell which "
        f"workflows, actions and files git tracks. Run it from a git checkout of this repository."
    )
tracked_set = set(tracked)


def tracked_matching(pattern: str) -> list[Path]:
    """The tracked files whose whole path matches pattern, sorted, as Paths."""
    return sorted(Path(name) for name in tracked if re.fullmatch(pattern, name))


# ---------------------------------------------------------------- CI's reach
# Both modes read it: the tree mode judges each reference (rules 4 to 7), and the package mode
# reads whether the package holds each digest a reference names (rule 9).
if MODE == PACKAGE:
    workflows = sorted(Path(".github/workflows").glob("*.yaml"))
    actions = sorted(Path(".github/actions").glob("*/action.yml"))
    strays = sorted(Path(".github/workflows").glob("*.yml")) + sorted(
        Path(".github/actions").glob("*/action.yaml")
    )
else:
    workflows = tracked_matching(r"\.github/workflows/[^/]+\.yaml")
    actions = tracked_matching(r"\.github/actions/[^/]+/action\.yml")
    strays = tracked_matching(r"\.github/workflows/[^/]+\.yml") + tracked_matching(
        r"\.github/actions/[^/]+/action\.yaml"
    )
for stray in strays:
    problems.append(
        f"{stray}:1: CI's reach is .github/workflows/*.yaml and .github/actions/*/action.yml, so "
        f"this file is in no list and its images are checked by nothing. Rename it, or widen the "
        f"two patterns in this check."
    )
reach: list[Path] = []
# The reach a mode could not read. Each line is a refusal in both modes: a file either mode skips
# is a file whose images neither checked.
unread_reach: list[str] = []
# A workflow or action the checkout no longer holds is gone, as a file of REACH is; the tree mode
# also holds each file of REACH to the files git tracks.
for path in workflows + actions:
    if path.is_file():
        reach.append(path)
for name in REACH:
    path = Path(name)
    if (MODE != PACKAGE and name not in tracked_set) or not path.is_file():
        unread_reach.append(
            f"{name}:1: CI's reach names this file, and it is gone. Delete its line from REACH in "
            f"this check, or restore the file."
        )
        continue
    reach.append(path)


def module_includes(text: str) -> list[str]:
    """The files MODULE.bazel's include() calls name, each `//<package>:<file>` label as the path
    `<package>/<file>`."""
    try:
        module = ast.parse(text)
    except SyntaxError:
        return []
    names = []
    for node in ast.walk(module):
        if (
            isinstance(node, ast.Call)
            and getattr(node.func, "id", None) == "include"
            and len(node.args) == 1
            and isinstance(node.args[0], ast.Constant)
            and isinstance(node.args[0].value, str)
        ):
            package, _, file = node.args[0].value.lstrip("@").removeprefix("//").partition(":")
            names.append(f"{package}/{file}" if package else file)
    return names


if MODULE in reach:
    for name in module_includes(read_text(MODULE) or ""):
        if (MODE != PACKAGE and name not in tracked_set) or not Path(name).is_file():
            unread_reach.append(
                f"{name}:1: {MODULE} includes this file, and it is gone. Delete its include() "
                f"line, or restore the file."
            )
            continue
        reach.append(Path(name))
if not workflows:
    unread_reach.append(
        ".github/workflows:1: this tree holds no .github/workflows/*.yaml, so no workflow's "
        "image was read. Run this check from the root of a checkout that holds them."
    )
problems.extend(unread_reach)
reach_names = {str(path) for path in reach}

# file, line, text, how, the runner pulls it, it is a job's service
references: list[tuple[str, int, str, str, bool, bool]] = []


def note(
    path: Path, line: int, text: str, how: str, runner: bool = False, service: bool = False
) -> None:
    references.append((str(path), line, text, how, runner, service))


def package_of(host: str, repository: str) -> str:
    """The repository a reference names, its host read under either spelling, as every other
    reader of a reference and tools/bazelci/runtimeinputs read it; another port is another
    registry."""
    return f"{canonical_host(host)}/{repository}" if host else repository


def is_dockerfile(path: Path) -> bool:
    return path.name == "Dockerfile" or path.name.endswith(".Dockerfile")


def judge(path: str, line: int, text: str, how: str, runner: bool, service: bool) -> None:
    """Rules 4, 5, 6 and 7: one reference, read against the package and the rows. A reference the
    runner pulls, a job's `services:` or `container:` image, names the package as
    RUNNER_REGISTRY; any other reference names the one package under either spelling, which
    ci_images.canonical_host reads, and no other registry. A FROM and a service name a row's
    digest."""
    registry = RUNNER_REGISTRY if runner else REGISTRY
    parts = split_reference(text)
    if parts is None:
        problems.append(
            f"{path}:{line}: {how} is {one_line(text)}, which this check cannot read as an image "
            f"reference. Write {registry}@<digest>."
        )
        return
    host, repository, tag, digest = parts
    named = f"{host}/{repository}" if host else repository
    package = package_of(host, repository)
    if runner and package == REGISTRY and named != RUNNER_REGISTRY:
        problems.append(
            f"{path}:{line}: {how} names {one_line(named)}, and before the runner pulls an image "
            f"of the registry host ghcr.io it logs in there with the job's token: a login this "
            f"public package does not need, which fails the job before its first step when it "
            f"fails. Write {RUNNER_REGISTRY}@<digest>, the same package, which the runner pulls "
            f"with no login (rule 4 of this check's header says why)."
        )
        return
    if package != REGISTRY:
        problems.append(
            f"{path}:{line}: {how} names {one_line(named)}, and every image a CI job fetches is "
            f"a copy in {REGISTRY}. Add a row for it to {CI_IMAGES}, which {MIRROR_JOB} "
            f"copies, and name that row's digest here as {registry}@<digest>."
        )
        return
    if not digest:
        problems.append(
            f"{path}:{line}: {how} is {one_line(text)}, which names "
            f"{'tag ' + tag if tag else 'no digest'}. A tag is a name the registry can move, so "
            f"name the digest instead: {REGISTRY}@<digest> from {CI_IMAGES}."
        )
        return
    row = by_digest.get(digest)
    # Rule 6. Rule 7 below and .github/scripts/check-bun-version.sh read a base image's Go or Bun
    # release from its row, so a FROM on a digest no row holds builds with a release no check
    # read. Every reference of a Dockerfile is a FROM.
    if row is None and is_dockerfile(Path(path)):
        problems.append(
            f"{path}:{line}: {how} names a digest no row of {CI_IMAGES} holds. Rule 7 of this "
            f"check and the Bun version check read a base image's Go or Bun "
            f"release from its row, so a FROM names a row's digest. Name one, or add the row; "
            f"a bump keeps the row it leaves for this reason."
        )
        return
    # Rule 6, for a service: `pin-built` moves each tracked pin of a built row's digest with the
    # row, so a service on a digest no row holds stays behind when its row moves, and the job
    # tests against a server no row names.
    if row is None and service:
        problems.append(
            f"{path}:{line}: {how} names {digest}, which no row of {CI_IMAGES} holds. A service "
            f"must name a row's digest, so that `{MIRROR_SCRIPT} pin-built` moves it with its "
            f"row. Name its row's digest, or add a row for the image."
        )
        return
    # Rule 7. Rule 3 admits a library/golang row beside the one the ARG names, which is what a
    # bump's first commit lands, so the row a Go FROM names is read here against that ARG. Only a
    # FROM builds a stage with the row's Go: a job that runs a golang copy outside a Dockerfile
    # pins a digest rules 5 and 6 admit, a kept golang row's among them. A built row is an image
    # this repository builds and never a copy of library/golang.
    if row is None or row.kind != UPSTREAM or not is_dockerfile(Path(path)):
        return
    _, row_repository, carried, _ = upstream_parts(row.source)
    if row_repository == GOLANG_REPOSITORY and carried.partition("-")[0] != go_pin:
        version = one_line(carried) if carried else "no version this check can read"
        problems.append(
            f"{path}:{line}: {how} names the row for {one_line(row.source)} on line {row.line} of "
            f"{CI_IMAGES}, which copies Go {version}, and {WORKER_DOCKERFILE} pins "
            f"ARG GO_VERSION={go_pin}. A stage that builds with another Go is not the Go the "
            f"worker's toolchain stage downloads, so name the row at {go_pin} here. Raising Go "
            f"is two commits: that row first, then the ARG and every FROM together."
        )


def shell_lines(text: str, first: int) -> list[tuple[int, str]]:
    """(line, command) for each logical line of a shell script: backslash continuations joined,
    a comment that starts a word dropped. `first` is the file line the text starts on."""
    out: list[tuple[int, str]] = []
    number = first
    pending = ""
    start = first
    for raw in text.splitlines():
        if not pending:
            start = number
        body = raw
        continued = False
        if body.endswith("\\") and not body.endswith("\\\\"):
            body, continued = body[:-1], True
        pending = f"{pending} {body}" if pending else body
        if not continued:
            out.append((start, pending))
            pending = ""
        number += 1
    if pending:
        out.append((start, pending))
    return [(line, strip_comment(command)) for line, command in out]


def strip_comment(command: str) -> str:
    quote = ""
    for index, character in enumerate(command):
        if quote:
            if character == quote:
                quote = ""
        elif character in "\"'":
            quote = character
        elif character == "#" and (index == 0 or command[index - 1].isspace()):
            return command[:index]
    return command


def fetches(words: list[str]) -> bool:
    """A command that fetches an image from a registry: a `docker` whose subcommand, the first
    word after it that is not an option, is `pull`, `run` or `create`. `docker buildx
    imagetools create` writes an index and `docker image inspect` reads the local daemon, so
    neither is one; what `docker buildx build` pulls is the FROM of its Dockerfile, which this
    check reads where that Dockerfile is in the reach. A global option that takes a separate
    value (`docker --context two run …`) would shift the subcommand, and no command in the reach
    has one."""
    for index, word in enumerate(words):
        if word != "docker" and not word.endswith("/docker"):
            continue
        for following in words[index + 1 :]:
            if following.startswith("-"):
                continue
            if following in FETCH_VERBS:
                return True
            break
    return False


def scan_shell(path: Path, text: str, first: int, lines: list[str]) -> None:
    """Rules 4 and 5 over shell text: every assignment that reads as a reference, and the image of
    every docker fetch. Rule 7 holds a Dockerfile FROM alone."""
    commands = shell_lines(text, first)
    assigned: dict[str, str] = {}
    for _, command in commands:
        found = ASSIGNMENT.match(command.strip())
        if found:
            assigned[found.group(1)] = unquote(found.group(2))
    for line, command in commands:
        words = command.split()
        found = ASSIGNMENT.match(command.strip())
        if found and reads_as_reference(unquote(found.group(2))):
            value = unquote(found.group(2))
            note(path, locate(lines, line, value), value, f"{found.group(1)}=")
        if not fetches(words):
            continue
        literals = [
            unquote(word) for word in words if reads_as_reference(unquote(word))
        ]
        for value in literals:
            note(path, locate(lines, line, value), value, "the image this docker command fetches")
        if literals:
            continue
        names = set(VARIABLE.findall(command))
        followed = any(reads_as_reference(assigned.get(name, "")) for name in names)
        for name in sorted(names):
            if (str(path), name) in IMAGE_FROM:
                used_image_from.add((str(path), name))
                followed = True
        if not followed:
            problems.append(
                f"{path}:{line}: this docker command fetches an image this check cannot read "
                f"({one_line(command)}). Name the image, or add the variable that holds it to "
                f"IMAGE_FROM in this check, saying where its value comes from."
            )


def expand(text: str, defaults: dict[str, str]) -> str:
    """`text` with each ARG default substituted for its variable. The substitution repeats,
    because a default can name another ARG. The bound stops a default that names itself."""
    for _ in range(10):
        grown = VARIABLE.sub(lambda found: defaults.get(found.group(1), found.group(0)), text)
        if grown == text:
            break
        text = grown
    return text


# The worker's named stages and the bases they use, with ARG defaults substituted.
worker_stages: dict[str, list[tuple[int, str]]] = {}
# Each runtime copy to the installed tar path, with its --from value or no stage.
worker_tar_copies: list[tuple[int, str]] = []


def scan_dockerfile(path: Path, lines: list[str]) -> None:
    """Rules 4 to 7 over a Dockerfile: every FROM, read with the ARG defaults substituted
    into it. A FROM naming an earlier stage of the same Dockerfile is not a reference, nor is
    FROM scratch, the empty base Docker reserves that name for and pulls nothing of, and neither
    is a FROM on a variable the Dockerfile declares with no default anywhere."""
    defaults: dict[str, str] = {}
    declared: set[str] = set()
    stages: set[str] = set()
    stage = ""
    for line, command in shell_lines("\n".join(lines), 1):
        words = command.split()
        if not words:
            continue
        verb = words[0].upper()
        if verb == "ARG" and len(words) > 1:
            name, equals, value = words[1].partition("=")
            declared.add(name)
            # A stage re-declares an ARG by name to carry the global default into that stage, so
            # a re-declaration with no `=` keeps the default the first declaration gave.
            if equals:
                defaults[name] = unquote(value)
            continue
        if (path == WORKER_DOCKERFILE and stage == "runtime" and verb == "COPY"
                and unquote(words[-1]) == WORKER_TAR_PATH):
            sources = [unquote(word.split("=", 1)[1]).lower() for word in words[1:-1] if word.startswith("--from=")]
            worker_tar_copies.append((line, sources[0] if len(sources) == 1 else ""))
        if verb != "FROM":
            continue
        rest = [word for word in words[1:] if not word.startswith("--")]
        if not rest:
            problems.append(
                f"{path}:{line}: this FROM names no image. Write {REGISTRY}@<digest>, naming a "
                f"digest {CI_IMAGES} holds."
            )
            continue
        image = rest[0]
        stage = rest[2].lower() if len(rest) > 2 and rest[1].upper() == "AS" else ""
        if stage:
            stages.add(stage)
            if path == WORKER_DOCKERFILE:
                worker_stages.setdefault(stage, []).append((line, expand(image, defaults)))
        if image.lower() in stages or image.lower() == "scratch":
            continue
        if VARIABLE.search(image):
            resolved = expand(image, defaults)
            left = sorted(set(VARIABLE.findall(resolved)))
            unknown = [name for name in left if name not in declared]
            if unknown:
                problems.append(
                    f"{path}:{line}: this FROM reads {one_line(image)}, whose "
                    f"{', '.join(unknown)} this Dockerfile does not declare as an ARG, "
                    f"so the image it builds on cannot be read here."
                )
                continue
            if left:
                # Each variable left is one the Dockerfile declares with no default anywhere.
                # Whoever runs the build passes it with --build-arg, so this FROM names no image
                # to read (packages/envoy/infra/host/heldportwrapper/Dockerfile is that case).
                continue
            if resolved.lower() in stages:
                continue
            note(path, line, resolved, f"this FROM, which the ARG defaults make {resolved},")
            continue
        note(path, line, image, "this FROM")


def scan_source(path: Path, lines: list[str]) -> None:
    """Rules 4 and 5 over a Go or TypeScript source: every string literal whose value reads as a
    reference. Every spelling, not only a `const`. Rule 7 holds a Dockerfile FROM alone."""
    for number, text in enumerate(lines, start=1):
        for found in STRING.finditer(text):
            value = next(group for group in found.groups() if group is not None)
            if reads_as_reference(value):
                note(path, number, value, "this string")


SERVICE_IMAGE_IF = re.compile(
    r"\$\{\{ matrix\.[A-Za-z_][A-Za-z0-9_-]*\.[A-Za-z_][A-Za-z0-9_-]* && '([^'{}\s]+)' \|\| '' \}\}"
)


def scan_workflow(path: Path, lines: list[str]) -> None:
    """Rules 4 to 6 over a workflow or a composite action (rule 7 holds a Dockerfile FROM alone):
    container and service images, buildx driver-opts image=, pull-test-images inputs, and run:
    scripts. A service is noted as one, since rule 6 holds a service to a row and a container to
    no row."""
    try:
        parsed = yaml.load("\n".join(lines), Loader=LineLoader)
    except yaml.YAMLError as error:
        # A file of CI's reach this check could not read: the package mode refuses it too, since
        # it read none of the file's pins.
        unread_reach.append(f"{path}:1: this file is not valid YAML: {one_line(error)}")
        problems.append(unread_reach[-1])
        return
    if not isinstance(parsed, dict):
        return
    holders = []
    jobs = parsed.get("jobs")
    if isinstance(jobs, dict):
        holders.extend(job for job in jobs.values() if isinstance(job, dict))
    runs = parsed.get("runs")
    if isinstance(runs, dict):
        holders.append(runs)
    for holder in holders:
        # (line, image, how, whether it is a service's)
        images: list[tuple[int, object, str, bool]] = []
        container = holder.get("container")
        how = "this job's container image"
        if isinstance(container, dict):
            images.append((key_line(container, "image"), container.get("image"), how, False))
        elif container is not None:
            images.append((key_line(holder, "container"), container, how, False))
        services = holder.get("services")
        if isinstance(services, dict):
            for name, service in services.items():
                how = f"the {name} service's image"
                if isinstance(service, dict):
                    image = service.get("image")
                    conditional = SERVICE_IMAGE_IF.fullmatch(image) if isinstance(image, str) else None
                    images.append(
                        (key_line(service, "image"), conditional[1] if conditional else image, how, True)
                    )
                else:
                    images.append((key_line(services, name), service, how, True))
        elif services is not None:
            # GitHub takes an expression as the whole of `services:`, and an unread block would
            # pass rules 4 to 6 with any image it starts.
            problems.append(
                f"{path}:{key_line(holder, 'services')}: this job's services are {one_line(services)}, "
                f"which this check cannot read. Write each service as a mapping whose image is "
                f"{RUNNER_REGISTRY}@<digest>."
            )
        for line, image, how, is_service in images:
            if not isinstance(image, str) or "${{" in image:
                problems.append(
                    f"{path}:{line}: {how} is {one_line(image)}, which this check cannot read. "
                    f"Write {RUNNER_REGISTRY}@<digest>."
                )
                continue
            note(path, line, image, how, runner=True, service=is_service)
        for step in holder.get("steps", []) or []:
            if not isinstance(step, dict):
                continue
            with_ = step.get("with")
            if isinstance(with_, dict):
                options = with_.get("driver-opts")
                values = options if isinstance(options, list) else str(options or "").splitlines()
                for option in values:
                    option = str(option).strip()
                    if option.startswith("image="):
                        value = option[len("image=") :]
                        note(
                            path,
                            locate(lines, key_line(with_, "driver-opts"), value),
                            value,
                            "this buildx driver's image",
                        )
                if step.get("uses") == "./.github/actions/pull-test-images" and "images" in with_:
                    image_input = str(with_["images"])
                    expression = STEP_EXPRESSION.fullmatch(image_input)
                    if expression and (key := (str(path), expression[1])) in IMAGE_FROM:
                        used_image_from.add(key)
                    else:
                        for image in image_input.splitlines():
                            if image := image.strip():
                                note(
                                    path,
                                    locate(lines, key_line(with_, "images"), image),
                                    image,
                                    "this pull-test-images action's images input",
                                )
            script = step.get("run")
            if isinstance(script, str):
                scan_shell(path, script, key_line(step, "run"), lines)


class Pull(NamedTuple):
    """One oci.pull of MODULE.bazel or a file it includes: the name its repositories and its
    loader of LOADERS share, the line the call starts on, the digest it fetches ("" where it names
    none), and the file the call is in."""

    name: str
    line: int
    digest: str
    path: Path


def scan_module(path: Path, text: str) -> list[Pull] | None:
    """Rules 4 to 7 over MODULE.bazel: every oci.pull, read as the reference rules_oci fetches,
    `<image>@<digest>`. Returns the pulls it read, for rule 11, or None where the file is not
    Starlark this check can parse, so that rule 11 does not report a loader's pull missing from
    a file nobody could read."""
    try:
        module = ast.parse(text)
    except SyntaxError as error:
        refusal = (
            f"{path}:{error.lineno or 1}: this file is not Starlark this check can read "
            f"({one_line(error.msg)}), so no oci.pull of it is held to a row of {CI_IMAGES}."
        )
        problems.append(refusal)
        # The package mode refuses only the reach it could not read: this file's pins are unread.
        unread_reach.append(refusal)
        return None
    # The names `use_extension("@rules_oci//…", "oci")` is bound to: an oci.pull is a `pull`
    # call on one of them.
    extensions = {
        target.id
        for node in ast.walk(module)
        if isinstance(node, ast.Assign)
        and isinstance(node.value, ast.Call)
        and getattr(node.value.func, "id", None) == "use_extension"
        and [getattr(argument, "value", None) for argument in node.value.args][1:] == ["oci"]
        and str(getattr(node.value.args[0], "value", "")).startswith("@rules_oci//")
        for target in node.targets
        if isinstance(target, ast.Name)
    }
    calls = sorted(
        (
            node
            for node in ast.walk(module)
            if isinstance(node, ast.Call)
            and isinstance(node.func, ast.Attribute)
            and node.func.attr == "pull"
            and getattr(node.func.value, "id", None) in extensions
        ),
        key=lambda node: node.lineno,
    )
    pulls = []
    for call in calls:
        given = {keyword.arg: keyword.value for keyword in call.keywords}
        strings = {
            key: value.value
            for key, value in given.items()
            if isinstance(value, ast.Constant) and isinstance(value.value, str)
        }
        unread = [key for key in ("name", "image") if not strings.get(key)] + [
            key for key in ("digest", "tag") if key in given and key not in strings
        ]
        if unread:
            problems.append(
                f"{path}:{call.lineno}: this oci.pull gives no {' or '.join(unread)} as a string "
                f"literal, so this check cannot read the image it fetches. Write its name, "
                f'image = "{REGISTRY}" and the digest of a row of {CI_IMAGES}, each as a string.'
            )
            continue
        name, image, digest, tag = (strings.get(key, "") for key in ("name", "image", "digest", "tag"))
        reference = f"{image}@{digest}" if digest else f"{image}:{tag}" if tag else image
        note(path, call.lineno, reference, f"the oci.pull {name}")
        pulls.append(Pull(name, call.lineno, digest, path))
    return pulls


module_pulls: dict[Path, list[Pull] | None] = {}
for path in reach:
    text = read_text(path)
    if text is None:
        unread_reach.append(f"{path}:1: this file is in CI's reach and is not readable as text")
        problems.append(unread_reach[-1])
        continue
    lines = text.splitlines()
    if path.suffix in {".yaml", ".yml"}:
        scan_workflow(path, lines)
    elif is_dockerfile(path):
        scan_dockerfile(path, lines)
    elif path.suffix in {".go", ".ts"}:
        scan_source(path, lines)
    elif path.suffix == ".sh":
        scan_shell(path, text, 1, lines)
    elif path == MODULE or path.name.endswith(".MODULE.bazel"):
        module_pulls[path] = scan_module(path, text)
    else:
        problems.append(
            f"{path}:1: CI's reach names this file, and this check reads no references out of a "
            f"{path.suffix or 'suffixless'} file. Teach it how, or drop the file from REACH."
        )
pulls = (
    None
    if not module_pulls or None in module_pulls.values()
    else [pull for found in module_pulls.values() for pull in found or []]
)


def base_digests() -> tuple[dict[str, set[str]], str]:
    """The digests each `built` row of CI_IMAGES holds at the change base, by its Dockerfile, and
    what was read. Empty with no base: a run outside Bazel names none, and a run of Bazel with no
    LEGION_BASE_SHA reads `none` or `unset`, so rule 10 then admits no row at its base digest."""
    name = os.environ.get(BASE_STATE, "")
    if not name:
        return {}, f"no change base, since {BASE_STATE} is unset"
    state_file = Path(os.environ.get("TEST_SRCDIR", "")) / name
    try:
        state = state_file.read_text().strip()
    except OSError as error:
        fatal(f"{BASE_STATE} names {state_file}, which could not be read: {error}")
    if state in {"none", "unset"}:
        return {}, f"no change base, since @ci_images_base reads {state}"
    if state != "base":
        fatal(f"{state_file} holds {state!r}, not base, none or unset")
    base_file = state_file.parent / "files" / CI_IMAGES
    if not base_file.is_file():
        return {}, f"the change base holds no {CI_IMAGES}"
    try:
        document = yaml.safe_load(base_file.read_text())
    except (OSError, UnicodeDecodeError, yaml.YAMLError) as error:
        fatal(f"the change base's {CI_IMAGES} could not be read: {one_line(error)}")
    digests: dict[str, set[str]] = {}
    rows = document.get("images") if isinstance(document, dict) else None
    for row in rows if isinstance(rows, list) else []:
        kind = row_kind(row)
        if kind and kind[0] == BUILT and isinstance(row.get("digest"), str):
            digests.setdefault(Path(kind[1]).as_posix(), set()).add(row["digest"].strip())
    return digests, f"the change base's {CI_IMAGES}"


if MODE == PACKAGE:
    # Rule 1, a row's own shape, is the tree mode's, and that mode reads every change. A row
    # this mode cannot read is one it asks ghcr.io nothing about, so this mode names the rows and
    # the pins the package lacks, the rows and pins ghcr.io gave no answer for, and the built rows
    # the package holds at other bytes than this tree's, and nothing else of the tree mode's but a
    # file of CI's reach it could not read, whose pins it therefore did not check.
    problems = list(unread_reach)
    held = 0
    compared = 0
    admitted = 0
    bazel_compared = 0
    bound = 0
    pinned = 0
    base, base_read = base_digests()
    row_digests = {row.digest for row in readable}
    # Rule 9's second half: each digest of the package that a reference of CI's reach names and
    # no row holds, read once, and named at the first reference that names it. A row's digest is
    # read with its row.
    pins: dict[str, tuple[str, int, str]] = {}
    for path, line, text, how, _, _ in references:
        parts = split_reference(text)
        if parts is None:
            continue
        host, repository, _, digest = parts
        if package_of(host, repository) == REGISTRY and digest and digest not in row_digests:
            pins.setdefault(digest, (path, line, how))
    if readable or pins:
        reads = package_reads(readable, list(pins))
        for line, kind, source, tag, digest in readable:
            # The label the build writes for this row's Dockerfile; rule 8 refuses a `built`
            # row BUILT_IMAGES does not register, and rule 10 below refuses it here too.
            image = built_image(source) if kind == BUILT else None
            read = reads.get(digest)
            if read is None:
                continue
            if read.status == "200":
                held += 1
            elif read.unread:
                # Every try ended in a transport error, a try failed in another way, or the run's
                # deadline left the row untried: none of these says what the package holds, so
                # the row is unverified rather than missing, and a re-run is what reads it.
                problems.append(
                    f"{CI_IMAGES}:{line}: {REGISTRY}@{digest} ({tag}) could not be read: "
                    f"{read.unread}, so this check cannot tell whether the package holds it. "
                    f"Re-run {MIRROR_JOB} once ghcr.io answers."
                )
            elif kind == UPSTREAM:
                problems.append(
                    f"{CI_IMAGES}:{line}: {REGISTRY}@{digest} ({tag}, the copy of "
                    f"{one_line(source)}) is not in the package: a manifest HEAD answered "
                    f"{read.status}. {MIRROR_JOB} copies a row of {CI_IMAGES} before this mode "
                    f"reads the package, so merge this row, or re-run that job, before a job "
                    f"pins the digest."
                )
            elif kind == BUILT and (bazel := bazel_image(source)) is not None:
                problems.append(
                    f"{CI_IMAGES}:{line}: {REGISTRY}@{digest} ({tag}, the image {bazel.signer} "
                    f"publishes from {bazel.target}) is not in the package: a manifest HEAD "
                    f"answered {read.status}. Only a run of {bazel.signer} on {bazel.source_ref} "
                    f"publishes it, and it prints the digest and the tag it pushed: name those "
                    f"once that run has pushed them, before a job pins the digest."
                )
            else:
                # A built row is in the package like any other, because the build pushes it
                # there; nothing copies it, so the remedy names the build and not the mirror.
                problems.append(
                    f"{CI_IMAGES}:{line}: {REGISTRY}@{digest} ({tag}, the image "
                    f"{BUILT_WORKFLOW} builds from {one_line(source)}) is not in the package: a "
                    f"manifest HEAD answered {read.status}. That build runs on a dispatch of "
                    f".github/workflows/image-publish.yaml on the branch that adds "
                    f"{one_line(source)} (`{PUBLISH_DISPATCH}`), and the row carrying the digest "
                    f"it pushed lands in a later push, so let that build run, or re-run it, "
                    f"before a job pins the digest."
                )
            # Rule 10: the published image carries the hash of the build recipe the row's
            # Dockerfile belongs to, because the build writes it there. Every `built` row the
            # package holds is compared, and a read that gave no label is refused below on its
            # `trouble`: a row this rule read nothing for is a row nothing held to a recipe.
            if kind != BUILT or read.status != "200":
                continue
            bazel = bazel_image(source)
            if bazel is not None:
                fields = bazel_fields[line]
                carried = read.trouble
                for platform in bazel.platforms if not carried else ():
                    for field, (label, _) in BAZEL_ROW_FIELDS.items():
                        value = (read.bazel_labels or {}).get(platform, {}).get(label, "")
                        if not bazel_label_matches(field, fields[field], value):
                            carried = (
                                f"its {label} label for {platform} is {value or 'missing'}, and "
                                f"the row's {field} is {fields[field]}"
                            )
                            break
                    if carried:
                        break
                if not carried and read.tag_digest != digest:
                    carried = f"the package's tag {tag} names {read.tag_digest}, another image"
                if not carried:
                    bazel_compared += 1
                    continue
                problems.append(
                    f"{CI_IMAGES}:{line}: {REGISTRY}@{digest} ({tag}) is not the image this row "
                    f"records: {carried}. A row built from {one_line(source)} names the digest "
                    f"and the tag a run of {bazel.signer} on {bazel.source_ref} pushed, and the "
                    f"git_commit and version its image's labels carry. Run "
                    f"`{MIRROR_SCRIPT} pin-built {one_line(source)} <the digest that run "
                    f"printed>`: it moves the row once `gh attestation verify` accepts the "
                    f"digest as signed by {bazel.signer} of this repository at "
                    f"{bazel.source_ref} on a GitHub-hosted runner."
                )
                continue
            if image is None:
                problems.append(
                    f"{CI_IMAGES}:{line}: {REGISTRY}@{digest} ({tag}) is built from "
                    f"{one_line(source)}, for which .github/scripts/ci_images.py's BUILT_IMAGES "
                    f"registers no label, so no build of {BUILT_WORKFLOW} stamped this recipe's "
                    f"hash into an image and there is nothing to compare. Name a registered "
                    f"Dockerfile, or register this one."
                )
                continue
            base_pins = base.get(Path(source).as_posix(), set())
            if image.source_ref is not None and digest in base_pins:
                # No branch can publish this row's image, so a change that moves its recipe
                # keeps the digest the change base pins, whatever recipe its label carries, until
                # the push to image.source_ref publishes the new recipe and a later change moves
                # the row onto that digest with pin-built.
                admitted += 1
                continue
            label_name = image.label
            # A tree without the workflow cannot hash a row against it.
            if not Path(BUILT_WORKFLOW).is_file():
                problems.append(
                    f"{CI_IMAGES}:{line}: this tree holds no {BUILT_WORKFLOW}, and that "
                    f"workflow's own text is part of the build recipe this row's published "
                    f"image is held to, so there is nothing to compare its {label_name} "
                    f"label with. Restore that workflow, or delete the row nothing builds."
                )
                continue
            recipe = Path(source).parent.as_posix()
            tree_sha256 = recipe_sha256(source, BUILT_WORKFLOW)
            carried = read.trouble
            if not carried:
                for platform in image.platforms:
                    label = read.labels[platform]
                    if label != tree_sha256:
                        carried = (
                            f"the image at that digest carries sha256 {label} in its {label_name} "
                            f"label for {platform}"
                        )
                        break
            if not carried:
                compared += 1
                continue
            if image.source_ref is None:
                remedy = (
                    f"Dispatch .github/workflows/image-publish.yaml on this branch "
                    f"(`{PUBLISH_DISPATCH}`), whose build pushes the image this recipe makes, "
                    f"then run `{MIRROR_SCRIPT} pin-built {one_line(source)} <the digest it "
                    f"printed>`"
                )
            else:
                pinned_at_base = (
                    f"it pins {', '.join(sorted(base_pins))}" if base_pins else base_read
                )
                remedy = (
                    f"Only a run on {image.source_ref} builds this image, so keep the digest the "
                    f"change base pins, which this rule admits whatever its label ({pinned_at_base}), "
                    f"and once this change has merged and the push to {image.source_ref} has "
                    f"printed the digest of this recipe's image, run `{MIRROR_SCRIPT} pin-built "
                    f"{one_line(source)} <that digest>` in a change of its own"
                )
            provenance = (
                " at any ref of this repository, so the pin's provenance names the ref and "
                "commit that built it, which need not be on main"
                if image.source_ref is None else f" at {image.source_ref}"
            )
            problems.append(
                f"{CI_IMAGES}:{line}: {REGISTRY}@{digest} ({tag}) is not the image this tree's "
                f"build recipe makes: the name {one_line(source)}, every file of {recipe} and "
                f"{BUILT_WORKFLOW} hash to sha256 {tree_sha256} as this tree holds them "
                f"with platforms {', '.join(image.platforms)}, and "
                f"{carried}. "
                f"{BUILT_WORKFLOW} writes that recipe's own sha256 into the image it pushes, "
                f"as that label, so the two differ when a file of the recipe changed and no "
                f"build pushed the change: every job pinning this row would keep running the "
                f"image built before it. {remedy}: it moves this row and every tracked file "
                f"pinning its digest or tag only once each registered platform carries this "
                f"recipe and `gh attestation verify` accepts the digest as signed by "
                f"{image.signer} of this repository on a GitHub-hosted runner{provenance}."
            )
        for digest, (path, line, how) in pins.items():
            read = reads.get(digest)
            if read is None:
                continue
            if read.status == "200":
                pinned += 1
            elif read.unread or read.status != "404":
                # Only a 404 says the package lacks the manifest; another answer, a refusal among
                # them, says nothing about it.
                why = read.unread or f"a manifest HEAD answered {read.status}"
                problems.append(
                    f"{path}:{line}: {how} names {REGISTRY}@{digest}, which could not be read: "
                    f"{why}, so this check cannot tell whether the package holds it. Run "
                    f"//.github/scripts:check_ci_images_package again once ghcr.io answers."
                )
            else:
                problems.append(
                    f"{path}:{line}: {how} names {REGISTRY}@{digest}, which the package does not "
                    f"hold: a manifest HEAD answered 404. A job that pulls it fails whenever it "
                    f"runs, in this change's run, after the merge, on a schedule or by hand. Name a "
                    f"digest the package holds, such as a row's of {CI_IMAGES}."
                )
    # Rule 13: hold the entire path from the main-only tar builder to the installed binary,
    # including the intermediate stage that checks it on this runner's kernel.
    tar_digests = {
        row.digest for row in readable
        if row.kind == BUILT and Path(row.source).as_posix() == TAR_BUILD
    }
    tar_stages = worker_stages.get(TAR_STAGE, [])
    for line, text in tar_stages:
        parts = split_reference(text)
        if parts and package_of(parts[0], parts[1]) == REGISTRY and parts[3] in tar_digests:
            bound += 1
            continue
        tar_row = (
            f"which pins {', '.join(sorted(tar_digests))}" if tar_digests
            else f"and {CI_IMAGES} holds no such row"
        )
        problems.append(
            f"{WORKER_DOCKERFILE}:{line}: the {TAR_STAGE} compile stage builds FROM "
            f"{one_line(text)}, and only the digest of the row "
            f"built from {TAR_BUILD} may feed it ({tar_row}), because only that row's image is "
            f"built and attested on main alone. Name {REGISTRY}@<that row's digest>."
        )
    if tar_digests and not tar_stages:
        problems.append(
            f"{WORKER_DOCKERFILE}:1: this Dockerfile names no stage {TAR_STAGE}, and {CI_IMAGES} "
            f"holds the row built from {TAR_BUILD} ({', '.join(sorted(tar_digests))}), whose image "
            f"alone may feed the /usr/bin/tar production's worker image copies, because only that "
            f"row's image is built and attested on main alone. Build that copy in a stage named "
            f"{TAR_STAGE}, FROM {REGISTRY}@<that row's digest>, so this rule holds the stage to the "
            f"row."
        )
    if tar_digests:
        checked_stages = worker_stages.get(TAR_CHECKED_STAGE, [])
        if not checked_stages:
            problems.append(
                f"{WORKER_DOCKERFILE}:1: this Dockerfile names no stage {TAR_CHECKED_STAGE}; "
                f"add FROM {TAR_STAGE} AS {TAR_CHECKED_STAGE} before installing the worker's tar."
            )
        for line, text in checked_stages:
            if text.lower() != TAR_STAGE:
                problems.append(
                    f"{WORKER_DOCKERFILE}:{line}: the {TAR_CHECKED_STAGE} stage builds FROM "
                    f"{one_line(text)}; it must build FROM {TAR_STAGE}, the pinned compile stage."
                )
        if not worker_tar_copies:
            problems.append(
                f"{WORKER_DOCKERFILE}:1: runtime must COPY {WORKER_TAR_PATH} from {TAR_CHECKED_STAGE}; "
                "no such destination was found."
            )
        for line, stage in worker_tar_copies:
            if stage != TAR_CHECKED_STAGE:
                problems.append(
                    f"{WORKER_DOCKERFILE}:{line}: runtime must COPY {WORKER_TAR_PATH} from "
                    f"{TAR_CHECKED_STAGE}, not {one_line(stage) or 'the build context'}."
                )
    verdict(
        f"between {CI_IMAGES}, CI's reach and the package",
        f"{CI_IMAGES} holds {len(readable)} row(s), {held} of them in the package, "
        f"{compared} built row(s) at the build recipe this tree holds and {admitted} at the "
        f"digest the change base pins ({base_read}), {bound} {TAR_STAGE} stage(s) of "
        f"{WORKER_DOCKERFILE} on the tar-build row; {pinned} pinned digest(s) no row holds, "
        f"each of them in the package; {bazel_compared} row(s) of an image a Bazel target "
        f"builds whose labels and tag the package holds as the row records them",
    )


for path, line, text, how, runner, service in references:
    judge(path, line, text, how, runner, service)

for key, why in sorted(IMAGE_FROM.items()):
    if key not in used_image_from:
        problems.append(
            f"{key[0]}:1: IMAGE_FROM names {key[1]} here, but no docker command or pull-test-images "
            f"step input uses it ({one_line(why)}). Delete the entry."
        )

# ---------------------------------------------------------------- rule 11: the loaders
# Each loader of LOADERS loads the image the oci.pull of its name fetches, under the tag
# IMAGE_TAGS gives it, and a requires-docker test starts the image by that tag, so the tag is
# held to the row of the pull's digest. IMAGE_TAGS_FILE is Starlark, read as MODULE.bazel is.
loaders: dict[str, tuple[int, str]] = {}  # name: (line, tag)
table = None
tags_text = read_text(IMAGE_TAGS_FILE) if IMAGE_TAGS_FILE.is_file() else None
if tags_text is None:
    problems.append(
        f"{IMAGE_TAGS_FILE}:1: this file is gone or is not readable as text, and its IMAGE_TAGS "
        f"is the tag each loader of {LOADERS} loads the image of an oci.pull of {MODULE} under. "
        f"Restore it."
    )
else:
    try:
        tags_module = ast.parse(tags_text)
    except SyntaxError as error:
        problems.append(
            f"{IMAGE_TAGS_FILE}:{error.lineno or 1}: this file is not Starlark this check can "
            f"read ({one_line(error.msg)}), so no loader of {LOADERS} is held to its oci.pull."
        )
    else:
        for node in tags_module.body:
            if (
                isinstance(node, ast.Assign)
                and isinstance(node.value, ast.Dict)
                and any(getattr(target, "id", None) == "IMAGE_TAGS" for target in node.targets)
            ):
                table = node.value
        if table is None:
            problems.append(
                f"{IMAGE_TAGS_FILE}:1: this file assigns IMAGE_TAGS no dictionary literal, so "
                f"this check cannot read the tag of any loader of {LOADERS}. Write "
                f'IMAGE_TAGS = {{"{LOADERS}:<name>": "{REGISTRY}:<tag>"}}, one entry a loader.'
            )
for key, value in zip(table.keys, table.values) if table else ():
    label = key.value if isinstance(key, ast.Constant) and isinstance(key.value, str) else ""
    package, _, name = label.partition(":")
    if package != LOADERS or not name or not (
        isinstance(value, ast.Constant) and isinstance(value.value, str)
    ):
        problems.append(
            f"{IMAGE_TAGS_FILE}:{(key or value).lineno}: this entry is not "
            f'"{LOADERS}:<name>": "{REGISTRY}:<tag>" written as two strings, so this check '
            f"cannot read which loader it tags. Write it so."
        )
        continue
    loaders[name] = (key.lineno, value.value)

if pulls is not None:
    pulled = {pull.name: pull for pull in pulls}
    for name, (line, value) in loaders.items():
        label = f"{LOADERS}:{name}"
        pull = pulled.get(name)
        if pull is None:
            problems.append(
                f"{IMAGE_TAGS_FILE}:{line}: {label} is tagged here, and {MODULE} has no oci.pull "
                f"named {name}, so nothing says which image this loader loads. Add that oci.pull "
                f"at the digest of the row it loads, or delete this entry with its loader."
            )
            continue
        # A pull whose digest no row holds is refused below, on its own line of MODULE.bazel,
        # and has no row tag to hold this entry to.
        row = by_digest.get(pull.digest)
        wanted = f"{REGISTRY}:{row.tag}" if row else f"{REGISTRY}:<the tag of its row>"
        host, repository, tag, digest = split_reference(value) or ("", "", "", "")
        named = f"{host}/{repository}" if host else repository
        if named != REGISTRY or not tag or digest:
            problems.append(
                f"{IMAGE_TAGS_FILE}:{line}: {label} is tagged {one_line(value)}, and a loader's "
                f"tag is {REGISTRY}:<tag>, with the tag of the row whose digest the oci.pull "
                f"{name} names. Write {wanted}."
            )
            continue
        if row is not None and tag != row.tag:
            problems.append(
                f"{IMAGE_TAGS_FILE}:{line}: {label} is tagged {tag}, and the oci.pull {name} on "
                f"line {pull.line} of {pull.path} fetches {pull.digest}, whose row on line "
                f"{row.line} of {CI_IMAGES} is tagged {row.tag}. A requires-docker test starts "
                f"the image by this tag, so a tag that is not its row's names other bytes than "
                f"the ones the loader loads. Write {wanted}."
            )
    for pull in pulls:
        # Rule 11 holds a loader's tag to the row of its pull's digest, so a pull names a row's
        # digest. A pin elsewhere in CI's reach may keep an older digest (rule 9), and that is no
        # row to hold a loader's tag to.
        if pull.digest and pull.digest not in by_digest:
            problems.append(
                f"{pull.path}:{pull.line}: the oci.pull {pull.name} names a digest no row of "
                f"{CI_IMAGES} holds, so nothing copies it into the package and no row tag holds "
                f"its loader's tag. Add its row to that file, and {MIRROR_JOB} publishes it."
            )
        if pull.name not in loaders:
            problems.append(
                f"{pull.path}:{pull.line}: the oci.pull {pull.name} has no entry in "
                f"{IMAGE_TAGS_FILE}'s IMAGE_TAGS, so no loader of {LOADERS} loads it and no test "
                f"can start the image it fetches. A loader is added with the first test that "
                f"starts its image: add the loader and its entry with that test, or delete this "
                f"oci.pull."
            )

# ---------------------------------------------------------------- rule 12: the loaded constants
# A loader's test refuses a loaded tag that does not end in the start of its constant's digest,
# and rule 9 lets the constant name any digest the package holds, so the two are held here.
constants_held = 0
for name, (path, constant) in LOADED_CONSTANTS.items():
    if name not in loaders:
        continue
    tag = (split_reference(loaders[name][1]) or ("", "", "", ""))[2]
    suffix = tag.rpartition("-")[2]
    text = read_text(path) if path.is_file() else None
    found = re.search(
        rf'^(?:(?:export\s+)?const\s+{constant}\s*=\s*"([^"\n]*)"|{constant}=([^\s"\'#;]+)$)',
        text or "",
        re.M,
    )
    if found is None:
        problems.append(
            f"{path}:1: the test of {LOADERS}:{name} holds its loaded tag to this file's constant "
            f"{constant}, and the file assigns {constant} no string literal. Write "
            f'const {constant} = "{REGISTRY}@<the digest of the oci.pull {name}>" (in a shell '
            f"script, {constant}={REGISTRY}@<that digest>)."
        )
        continue
    constants_held += 1
    group = 1 if found.group(1) is not None else 2
    line = text.count("\n", 0, found.start(group)) + 1
    host, repository, _, digest = split_reference(found.group(group)) or ("", "", "", "")
    named = f"{host}/{repository}" if host else repository
    if named != REGISTRY or not suffix or not digest.startswith(f"sha256:{suffix}"):
        pull = pulled.get(name) if pulls is not None else None
        wanted = f"{REGISTRY}@{pull.digest}" if pull and pull.digest else f"{REGISTRY}@<digest>"
        problems.append(
            f"{path}:{line}: {constant} is {one_line(found.group(group))}, and {LOADERS}:{name} "
            f"loads its image under {one_line(loaders[name][1])}, whose digest starts with "
            f"{suffix}. The test refuses that tag at run time, because it does not end in the "
            f"start of {constant}'s digest. Write {wanted}, the digest of the oci.pull {name}."
        )

# ---------------------------------------------------------------- the mirror.gcr.io sweep
# The files git tracks (the tracked list above).

swept: set[str] = set()
naming_mirror: set[str] = set()
for name in tracked:
    path = Path(name)
    if SWEEP_SKIP_DIRS.intersection(path.parts[:-1]) or name in SELF:
        continue
    # A listed path that is no readable regular file now is skipped: a tracked file the
    # checkout deleted, a gitlink, a link to a directory or to nothing, or a file another test
    # deleted between this test and the read.
    try:
        text = read_text(path) if path.is_file() else None
    except OSError:
        text = None
    if text is None:
        continue
    swept.add(name)
    if MIRROR not in text:
        continue
    naming_mirror.add(name)
    line = locate(text.splitlines(), 1, MIRROR)
    if name in reach_names:
        problems.append(
            f"{name}:{line}: a CI job runs this file and it names {MIRROR}, the registry CI "
            f"fetched from before. Name {REGISTRY}@<digest> instead, from a row of {CI_IMAGES}."
        )
    elif name not in EXCEPTIONS:
        problems.append(
            f"{name}:{line}: this file names {MIRROR} and is in neither CI's reach nor the "
            f"exception list. Repoint it at a row of {CI_IMAGES}, or add it to EXCEPTIONS in "
            f"this check under `{NO_CI_JOB}` or `{FETCHES_NOTHING}`."
        )

# An entry admits mirror.gcr.io in one file. An entry naming a file the sweep did not read (one
# git does not track, or one the checkout holds no readable text file at) admits nothing, so it
# is left alone; an entry on a file that no longer names mirror.gcr.io is a ground nothing holds
# any more, and fails here.
for name, ground in sorted(EXCEPTIONS.items()):
    if name in reach_names:
        problems.append(
            f"{name}:1: this file is in CI's reach and in the exception list, which admits "
            f"{MIRROR} in it. Delete one of the two entries."
        )
    elif name in swept and name not in naming_mirror:
        problems.append(
            f"{name}:1: the exception list admits {MIRROR} here on the ground that {ground}, and "
            f"the file does not name {MIRROR} any more. Delete its line from EXCEPTIONS."
        )

verdict(
    f"between {CI_IMAGES} and the images CI fetches",
    f"{CI_IMAGES} holds {len(readable)} row(s); {len(references)} reference(s) in {len(reach)} "
    f"file(s) of CI's reach name {REGISTRY} by digest; {len(loaders)} loader(s) of {LOADERS} load "
    f"the oci.pull of their name under its row's tag; {constants_held} constant(s) a loader's "
    f"test holds its tag to name that tag's digest; of {len(swept)} tracked text file(s) "
    f"swept, the {len(naming_mirror)} that name {MIRROR} are all in the exception list",
)
PY
