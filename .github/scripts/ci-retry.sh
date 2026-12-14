#!/usr/bin/env bash
# The retry a download of this repository's CI goes through when it fetches with a command of its
# own: a workflow step, a composite action, or a script. No such site holds a copy of this loop:
# it sources this file and calls the function it defines.
# TWO OTHER MECHANISMS RETRY THE REST, so this file is not the tree's only retry:
# .github/scripts/ci-tools.sh's own `ci_tools_curl` family carries the ladder for every asset of
# .github/ci-tools.yaml, with the per-ladder arithmetic its own block on `--retry-max-time`
# derives; and a Dockerfile carries an inline copy, because it can add no new file above a layer
# whose order it sets on purpose, so each of its network RUN lines opens with one canonical
# inline definition of the same loop.
#
# This file is SOURCED, never run. It sources ci-log-guard.sh, the file beside it (below), and
# defines one function of its own, `retry_fetch`, and does nothing else: no option is set, no
# variable is left behind, nothing is printed but the one refusal below. From a workflow `run:`,
# whose working directory is the repository root:
#
#     . .github/scripts/ci-retry.sh
#     retry_fetch "the Bun toolchain" 180 -- bun install --frozen-lockfile >&2
#
# A CALLER WHOSE COMMAND CAN WRITE A CREDENTIAL TO STANDARD OUTPUT MUST NOT GO THROUGH THIS
# FUNCTION, because a failed last attempt's standard output reaches the step log, and so does a
# successful one's where the caller sends it to standard error. No caller does today: the `gh`
# ones pass their token in the environment, the leak engine and render-nats write with
# `--output` and `-o`, crane prints digests and configuration, and the registry pull token goes
# through `ci_tools_curl`. A fetch of a minted token is the shape to keep out: a body that times
# out part way is printed here, and no mask covers bytes the runner has never seen.
#
# From a composite action, whose `run:` also starts at the caller's workspace rather than at the
# action's own directory, so the path to this file goes through $GITHUB_ACTION_PATH:
#
#     . "$GITHUB_ACTION_PATH/../../scripts/ci-retry.sh"
#     retry_fetch "changie" 60 -- curl -fsSLo changie.tar.gz "$url"
#
# A sourced file that ran `set -euo pipefail` would set those options on the step that sourced it,
# and a step that never asked for them would then end at its first failing command. So this one
# sets nothing, and `retry_fetch` is written to be correct both under a caller that has errexit
# and pipefail on — a failing attempt must not kill that caller before the retry happens — and
# under one that has neither. The shebang is here for shellcheck and for the reader; nothing
# execs this file.

# The stop-commands block each attempt runs inside is ci-log-guard.sh's, which gh-read.sh sources
# too, so the tree holds one copy of that block. It is read from this file's own directory, which
# bash gives a sourced file in BASH_SOURCE whatever
# path the caller wrote. dash gives none: it sets no BASH_SOURCE, and a sourced file has no other
# way to find its own path. So a caller that runs under dash sources ci-log-guard.sh itself, just
# before this file, and this file then finds ci_log_block_open defined and reads nothing:
# scripts/go-third-party-notices.sh (a `#!/bin/sh` script) and dispatch-browser.yaml's shard
# and alone jobs (`sh -e {0}` in their container) do. A caller that does neither, or a copy of
# this file with no ci-log-guard.sh beside it, gets one `::error::` naming that rule, and the
# source returns 2, so a `sh -e` step stops at it rather than at dash's bare "can't open".
# BASH_SOURCE is written with no index: bash reads the bare name as element 0, this file, and
# dash reads `${BASH_SOURCE[0]}` as a bad substitution wherever it expands it.
if ! command -v ci_log_block_open > /dev/null 2>&1; then
  if [ -n "${BASH_SOURCE-}" ] && [ -r "$(cd "$(dirname "$BASH_SOURCE")" && pwd)/ci-log-guard.sh" ]; then
    # shellcheck source=.github/scripts/ci-log-guard.sh
    . "$(cd "$(dirname "$BASH_SOURCE")" && pwd)/ci-log-guard.sh"
  else
    echo "::error::ci-retry.sh: ci_log_block_open is not defined and no ci-log-guard.sh can be read beside this file; a caller whose shell has no BASH_SOURCE (dash, sh) must source .github/scripts/ci-log-guard.sh before ci-retry.sh" >&2
    return 2
  fi
fi

# retry_fetch <what> <per-attempt bound in seconds> -- <command...>
#
# Runs <command...> under `timeout -k 5 <bound>` until it succeeds, at most five times, sleeping
# 10, 20, 40 and 80 seconds between the attempts. The fifth attempt therefore starts 150 seconds after
# the first on the sleeps alone, which meets the floor every retry of this repository's CI keeps —
# at least five attempts, the last starting at least 120 seconds after the first — whatever each
# attempt itself costs. A transient fault is
# retried at that floor and a persistent one fails the call after the fifth attempt; an answer no
# retry changes, a 404 say, ends the call at the attempt that got it (the paragraph on it below).
# A successful attempt returns at once and sleeps nothing. The wrapper probes timeout's help once
# per call, and on GNU timeout reads the exported LC_ALL, SHELLOPTS and BASHOPTS with printenv
# once per call each (the paragraph on <command...> below). A healthy GNU attempt adds timeout
# and an exec-only Bash/env bridge,
# three mktemps, one read of 16 bytes of /dev/urandom for the attempt's block, the attempt's stdout
# and stderr written to their files and copied out with cat, and one rm. The third file holds
# only timeout's diagnostics, so a command cannot forge timer evidence with its stderr.
# BusyBox has no verbose timer channel: it runs the command directly, needs no third file, keeps
# its existing signal-derived statuses, and still enforces the same five-second kill grace.
#
# Each attempt is bounded because the fault this answers is not only a refusal: a host that accepts
# the connection and then sends nothing would hold one attempt for as long as the job's own budget,
# and the retries would never happen. The bound is per attempt, measured from that attempt's start:
# TERM at the bound, then KILL after a five-second grace if TERM did not end the command.
# The worst case for the ladder is therefore 5 x (<bound> + 5) + 150 s.
#
# <what> is a short phrase naming what is being downloaded ("the Bun toolchain", "changie"); it
# opens every line this function prints, so a log says which download is retrying. <command...> is
# a program with its arguments, never a shell function, pipeline or redirection. On GNU timeout,
# an exec-only Bash bridge restores the command's stderr and inherited LC_ALL, then env restores
# its exported SHELLOPTS and BASHOPTS before replacing itself with the command. Privileged Bash
# passes exported functions through without importing them and reads no BASH_ENV; only the target
# Bash reads that startup file. It ignores inherited shell options but rewrites their exported
# values, hence env's restoration. printenv reads only those three named variables as a child of
# the caller: an LC_ALL set but not exported stays out of the command's environment.
#
# Every line this function writes goes to standard error. The command's own standard output is
# buffered: each attempt writes into a temporary file of its own, and only a successful attempt's
# file is copied out, byte for byte: to standard output, as the caller's value, or inside the
# attempt's block where the caller sent standard output to standard error (the paragraph on the
# block below). A copy that cannot be written — no space on the device, an I/O error, a reader
# that closed the pipe — is this call's status, so a cut answer never reads as a success. A
# failed attempt's bytes reach neither stream, and one line on standard error says how many were
# withheld — EXCEPT THE LAST ATTEMPT'S, which nothing retries after and which is the diagnosis:
# its bytes are copied to STANDARD ERROR, cut at 4096 bytes, with one line naming the whole size
# and the part printed. Standard output still carries a successful attempt's bytes or nothing at
# all, so a caller may capture the value:
#
#     names=$(retry_fetch "the run's artifact list" 30 -- gh api "$route" --jq '.[].name')
#
# The buffer is what makes that capture safe, and gh is the measurement behind it: gh copies an
# error answer's body to standard output as it copies a good one's, `--jq` included. Measured
# with gh 2.98.0, a 422 prints {"message":"No commit found for SHA: …","status":"422"} there and
# exits 1, and a GraphQL error prints {"data":…,"errors":[…]} the same way. Without the buffer, a
# retry that recovered would hand its caller the refused attempt's bytes in front of the good
# answer, and a caller parsing that value would read two documents or the wrong one.
#
# A site that captures therefore needs no wrapper of its own: main-bypass-check.yaml's read of the
# head's ci-ok check runs, which `jq --argjson` then parses, is one.
# A caller that redirects the call into a file needs none either: the redirection is the caller's
# own, it is applied once, and nothing of a failed attempt reaches it.
#
# The command's own standard error is read for an answer no retry changes (the paragraph on that
# below), so each attempt's goes into a file of its own and is copied to the caller's standard
# error as soon as the command ends, failed attempt or not, because that is where a reader finds
# out what the host said; where CI_RETRY_PERMANENT_ERROR is set and empty it goes straight there,
# unbuffered. It is the host's
# text all the same, and the runner acts on a workflow command in it as in standard output: it
# ends a line at a lone carriage return as at a newline, reads as a command a line that starts
# with `::` once its leading spaces and tabs are gone, and reads `##[<command>]` anywhere in a line
# (ci-log-guard.sh's header cites the runner's code). go, npm, gh, git and crane write a server's
# error body there. SO EACH ATTEMPT RUNS
# INSIDE A STOP-COMMANDS BLOCK OF ITS OWN, ci-log-guard.sh's: `ci_log_block_open` writes
# `::stop-commands::<token>` on standard error before the command starts, with a token
# `ci_log_token` reads fresh for that attempt from /dev/urandom, which no host sees before the
# block opens, and `ci_log_block_close` writes a newline and `::<token>::` once the command has
# ended. Between the two the runner acts on no workflow command.
# Both markers go on standard error, the stream the command's text is on: the runner keeps one
# stop state for the whole step, reads the two streams on two threads and handles each batch's
# standard error lines first, so a block on standard output around text on standard error does
# not hold. The newline puts the close at the start of a line even where the command's last line
# had none; where it had one, the log shows an empty line.
#
# Inside the block, after the command, goes a failed last attempt's standard output (below), or a
# successful attempt's where the caller sent standard output to standard error,
# `retry_fetch … >&2`, which this function reads as `[ /dev/fd/1 -ef /dev/fd/2 ]`: both
# descriptors name one file. After the close go this function's own lines, each attempt's report
# and the `::error::` below, so the `::error::` still becomes the step's annotation; and a
# successful attempt's standard output where the caller's standard output is anything else — a
# capture, a file, a pipe — copied plain, since a marker there would be part of the caller's
# value.
#
# On exhaustion it prints one `::error::` line, which GitHub turns into the step's annotation, the
# last attempt's own standard output on standard error, inside that attempt's block, before its
# close, and returns that attempt's exit status.
#
# AN ATTEMPT LOG, FOR A RIG THAT COUNTS THE ATTEMPTS. Where CI_RETRY_ATTEMPT_LOG names a file,
# each attempt appends one line to it as it ends, `attempt <n> exit <status>`: its number and its
# command's exit status, 0 for the attempt that succeeded. Nothing else this function prints says
# which attempt succeeded, and the download-retry job's recover runs must know it: each sets the
# variable for its site (through `start --attempt-log`, a verb and option of
# .github/scripts/download-retry-proof.sh) and its report refuses a call that passed only on its
# last attempt. .github/scripts/ci-tools.sh's ci_tools_curl writes the same lines for the
# attempts curl makes itself. Unset or empty, nothing is written. A line that cannot be written
# leaves bash's own refusal on standard error and changes nothing else, so the call still
# returns the command's status.
#
# THE COMMAND'S ATTEMPT BOUND. CI_RETRY_ATTEMPT_BOUND and CI_RETRY_ATTEMPT_GRACE are set to the
# attempt's bound and five-second kill grace for each attempt's command. A command may use them
# to bound its own child, as gh-read.sh does for its traced gh child, so that the child keeps the
# same bound and grace if its wrapper dies.
#
# AN ANSWER NO RETRY CHANGES. A transient fault — a dropped connection, a timeout, a 5xx, a 408 or
# a 429 — is retried as above; a persistent one still fails
# the call after its fifth attempt. An answer no retry can change — a 404, a 401, a 403 that is no
# rate limit, a file of another sha256, a registry's manifest unknown — ends the ladder at the
# attempt that got it: no attempt follows, the attempt's standard output is printed as a last
# attempt's is, one `::error::` names the answer, and the call returns that attempt's status. A
# successful attempt is never read for one. Two things say an attempt got such an answer:
#
#   * A line of the attempt's standard error that CI_RETRY_PERMANENT_ERROR, an extended regular
#     expression, matches, case aside (`grep -Ei`). Unset, it is the default below; a caller may
#     set its own, and set it empty where it says why, which reads nothing and buffers nothing.
#     The `::error::` quotes the first such line, each control character a space.
#   * A file CI_RETRY_PERMANENT_ANSWER names that holds a line once the attempt has ended: the
#     command's own word, for an answer whose status no tool's standard error carries in a form
#     a server's body cannot write too. .github/scripts/gh-read.sh's gh writes it from the status
#     line of gh's request trace. This function empties the file before each attempt, and the
#     `::error::` quotes its first line.
#
# THE DEFAULT PATTERN matches only a tool's own line for such an answer, anchored on that tool's
# own prefix, so that no text a 5xx's body or a gateway's page carries by accident ends a ladder.
# Each alternative, and the stderr it rests on (captured on a Legion pod on 2026-12-05, or on
# 2026-12-06 or 2026-12-07 where its row says so, unless it names another source, each command in
# .github/scripts/testdata/permanent-answers/README.md; .github/scripts/ci-retry.test.sh drives
# every one):
#   curl -f        `curl: (22) The requested URL returned error: 404`, and 401, 403, 410 (curl
#                  8.14.1). curl writes no body under -f. 403 is in it: no caller here curls a
#                  GitHub API that answers a rate limit with a 403 but
#                  .github/scripts/dispatch-browser-fetch-artifact.sh, which sets its own.
#   go             under CI's GOPROXY, `https://proxy.golang.org|direct`, which every Go job and
#                  Dockerfile sets: after any error of the proxy go asks `direct`, the module's own
#                  source, and prints direct's error (go 1.27.3, 2026-12-06). For a version that
#                  does not exist, `go: <module>@<version>: reading <path>/go.mod at revision
#                  <version>: unknown revision <version>` (`go mod download` in a module),
#                  `go: <module>@<version>: invalid version: unknown revision <version>` (`go mod
#                  download <module>@<version>`, and packages/envoy/scripts/forced-order.sh
#                  -download, which copies go's JSON error to standard error in that form), and
#                  that line with `<module>@<version>: ` twice (`go install <package>@<version>`).
#                  Not `invalid version:` alone: git that cannot reach the host is
#                  `invalid version: git ls-remote … exit status 128:` too. For a path its host
#                  does not serve, direct's read of it, `go: <module>@<version>: unrecognized import
#                  path "<path>": reading <url>: 404 Not Found`, and `410 Gone`. And
#                  `verifying <module>@<version>/go.mod: checksum mismatch` and the `SECURITY
#                  ERROR` line after it (go 1.27.3, the same lines under CI's GOPROXY on
#                  2026-12-06). go indents a server's body and git's lines with a tab.
#   Bun            `error: GET <url> - 404`, and 401, 403, 410 (Bun 1.4.4, one request each;
#                  `bun-404.permanent.stderr` for the 404); `error: Integrity check failed for
#                  tarball: <name>`; and `error: lockfile had changes, but lockfile is frozen`.
#   npm            `npm error code E404` and `npm error code EINTEGRITY` (npm 11.19.1), with npm
#                  10's `npm ERR!` and E401, E403, E410.
#   apt            the line `-o Debug::pkgAcquire::Worker=1` prints on stderr for each URI that
#                  failed, ` <- http:400%20URI%20Failure%0a…`, holding the URI and its
#                  `FailReason: HttpError404` (or 401, 403, 410), in either order (apt 3.0.3 and
#                  2.8.3). An apt attempt is an answer no retry changes only when every such line
#                  holds one of the four, it holds at least one `E:` line and every `E:` line is
#                  one that a refused answer prints (`refused_errors` below), it holds no other
#                  mark of a transient fault (`transient` and `refused`), and it did not end at
#                  its bound. Each URI's line counts, also where apt then got the file from
#                  another URI: a 404 there is a refusal and a 503 a transient fault. apt falls
#                  back from an index's by-hash URL to its plain one, and from one mirror of a
#                  `mirror+file:` source to the next, as the Ubuntu sources of GitHub's runners
#                  are; apt 2.8.3 puts the 404 it fell back from on the `E:` line when the URI
#                  that ended the attempt answered 503, and a signed source whose InRelease and
#                  Release both answer 404 prints only `E: The repository '<url> <suite> Release'
#                  does not have a Release file.` (`no longer has a Release file` once the lists
#                  hold its InRelease, as a runner's do). apt's piece of the pattern matches only
#                  a per-URI line, so an attempt with none is never an answer no retry changes,
#                  and every retried `apt-get`, `update` and `install`, carries that option. A
#                  failure with no per-URI line of its own, such as `E: Method http has died
#                  unexpectedly!` or an InRelease that apt rejects as `Clearsigned file isn't
#                  valid, got 'NOSPLIT'`, can follow a 404 apt fell back from, and prints an `E:`
#                  line that no refusal prints: that is why every `E:` line must be one of
#                  `refused_errors`. `Hash Sum mismatch`, which apt prints with no per-URI
#                  failure, is a mirror caught mid-sync, which a later attempt reads whole.
#   git            `fatal: repository '<url>' not found` (a 404), `fatal: unable to access
#                  '<url>': The requested URL returned error: 403` (and 401, 404, 410), and the
#                  two lines of a 401 git can offer no credential for or a refused one. And
#                  GitHub's `fatal: remote error: upload-pack: not our ref <sha>` for a fetch of
#                  a commit it does not serve (git 2.47.3, 2026-12-07).
#   sha256sum      `sha256sum: WARNING: 1 computed checksum(s) did NOT match` (GNU) and `… 1 of 1
#                  computed checksums did NOT match` (BusyBox).
#   registries     crane's `Error: … MANIFEST_UNKNOWN: manifest unknown`, `DENIED: …`,
#                  `UNAUTHORIZED: …`, NAME_UNKNOWN and BLOB_UNKNOWN, and `… does not match
#                  requested digest`; docker's `Error response from daemon: manifest unknown`,
#                  `…: denied`, `…: unauthorized`, `pull access denied`, and `manifest
#                  verification failed for digest` and `filesystem layer verification failed for
#                  digest`; skopeo's `…: manifest unknown"` and `invalid status code from registry
#                  403 (Forbidden)`; buildx's `ERROR: <reference>: not found` and `ERROR: …
#                  unexpected status from GET request to <url>: 403 Forbidden` (the `crane-*`,
#                  `docker-pull-*`, `skopeo-*` and `buildx-*` files of
#                  .github/scripts/testdata/permanent-answers/, captured on a GitHub runner).
#   apk            `WARNING: fetching <url>: HTTP 404: Not Found` (the index) and
#                  `ERROR: <package>-<version>: HTTP 404: Not Found` (a package file), and 401
#                  and 403 (apk-tools 3.0.11, Alpine's apk-tools-static). 410 is not in it: apk
#                  has no name for that status and prints `HTTP: unrecognized server error`, as
#                  for any status it has no name for.
#   uv             `  cause: HTTP status client error (404 Not Found) for url (<url>)`, and 401,
#                  403, 410, for a CPython archive of `uv python install` and a wheel of
#                  `uv pip install`; and where the index answers a package's page 404, 401 or
#                  403, the line `uv pip install` writes instead (uv 0.13.5):
#                  `  cause: Because <package> was not found in the package registry …`.
#   corepack       `Error: Server answered with HTTP 404 when performing the request to <url>`,
#                  and 401, 403, 410 (corepack 0.36.0, Node 24.22.1).
#   Playwright     `Error: Download failed: server returned code 404 body '<body>`, and 401, 403,
#                  410 (Playwright 1.64.1; `bunx playwright install` runs the same installer).
#   elan           `error: no such release: '<version>'` (elan 4.2.4, 2026-12-06), for a Lean
#                  release that does not exist.
#   mise           `mise ERROR Failed to install <tool>@<version>: HTTP status client error (404 Not
#                  Found) for url (<url>)`, and 401 (mise 2026.8.12, 2026-12-06), an answer of the
#                  GitHub API its github backend reads. 403 is not in it: api.github.com answers a
#                  rate limit with a 403.
#   gcloud         the Google Cloud SDK's install.sh, run under CLOUDSDK_CORE_VERBOSITY=debug by the
#                  gcloud RUN of packages/daemon/docker/worker.Dockerfile. A checksum-verified fresh
#                  594.0.0 archive, with no installation properties or snapshot override, ran the
#                  CI flags on 2026-12-06 through a TLS stand-in for the production list. urllib3
#                  logged `DEBUG: https://dl.google.com:443 "GET /dl/cloudsdk/channels/rapid/
#                  components-2.json HTTP/1.1" 404 40` for four requests, exit 1; 504 made one,
#                  exit 1. The pattern also reads 401, 403 and 410 from that status field and a
#                  numeric size. Neither capture holds a header or the stand-in's body marker.
# gh is not in it: gh writes a server's message in front of its own `(HTTP 404)`, and a message
# holding a newline puts a whole `gh: Not Found (HTTP 404)` line in a 504's error, which
# .github/scripts/check-private-names-keys.test.sh drives and requires five reads of. gh's answer
# is read through CI_RETRY_PERMANENT_ANSWER instead, off the status line of its request trace.
# A STATED LIMIT: a step cut at its limit while an attempt runs shows none of that attempt's
# standard error, which is still in its file.
#
# THREE STATED LIMITS. First, a successful attempt's standard output that the caller neither
# captures nor sends to standard error reaches the log outside any block, as the command printed
# it, so a caller whose command prints on success sends it with `>&2`. No call of the tree is left
# so: each one captures its value, sends it to a file, /dev/null or a pipe, ends in `>&2`, or runs
# a command that prints nothing on standard output when it succeeds (`go mod download`, `go
# install`, `gh api --silent`,
# `gh cache delete`, `crane copy`, `curl --silent --output`). Second, a caller that captures an
# answer and prints a value out of it prints it outside any block: check-pr-text.sh's lines that
# print the base branch's name, `$base_ref` (GitHub's GraphQL baseRefName):
# the refusal `answered no page $broken of the commits from $base_ref`, the notice `GraphQL
# comparison of $base_ref with $head`, `whole history "commits on $base_ref …"` (in the two
# refusals of `whole`), the notice `no commit on $base_ref adds $cutoff_file` and the two
# `unknown`s on `$base_ref's history`; its `unknown` `no 200 status line` (the release read's
# status line); its `unknown` `$tag was published at $published` and its notice `active since
# $first_tag, published $first_published` (a release's published_at); and its notice `#$number
# was opened at $opened` (the pull request's createdAt); ci-ok-reconcile.sh's lines in its
# `while read -r id status was marker` loop that print `$status`, `$was` or `$marker` (a ci-ok
# check run's status, conclusion and external_id); ci-ok-report.sh's notice `its base $BASE_SHA
# is not $tip` (the tip of the queue's branch); ci-ok-hold.sh's notices `This run
# was created at $created` (this run's creation time), `$HEAD_REF is ${group:-gone}` (the group
# branch's commit) and `its base $BASE_SHA is not $tip` (the tip of the queue's branch);
# cancel-started-act.sh's removal act's refusals that name a run's head and the base's tip
# (`$head` and `$tip`, from the run list and the second ref read) and its `::error::` for a refused
# force-cancel, which quotes the first line gh wrote in the ladder's last attempt;
# mirror-ci-images.sh's check_go, in its refusal and its `go` notice (the GOLANG_VERSION an
# image's config holds), and its refusal `landed at $have` (the digest crane read);
# post-check-run.sh's notice `posted $CHECK_NAME …` (the check run's html_url);
# ci-image-build.yaml's line `publish=$publish: $why` in `Decide whether to publish` (the recipe
# label an image's config carries); dispatch-browser-fetch-artifact.sh's notice `artifact $name,
# id $id, … $size bytes, digest …`, its refusals that the artifact `id $id` has expired or
# carries no sha256 digest and its last refusal's `of $size bytes` (the run's artifact list); and
# main-bypass-check.yaml's command `cat "$RUNNER_TEMP/reasoning" >&2` (main-bypass-check.sh's
# lines, which name the conclusions of the runs and check runs it read, escaped by jq's @tsv).
# Those lines are the callers' own, outside this function, and no block of this function covers
# them. Third, the callers' rule: the runner keeps one stop state for the whole step and reads
# standard output and standard error on two threads, so a workflow command a caller writes on
# STANDARD OUTPUT beside a call of this function, just before it or just after it, can be read
# while one of the call's blocks is open, and dropped: 32 of 50 just after a call, measured with
# the runner's own ProcessInvoker and ActionCommandManager, and 15 of 30 just before one, on
# GitHub's own runner (run 45074154101). So every workflow command a caller prints in the same
# step as a call of this function, before it or after it, goes to standard error, where it stays
# in order with the blocks, as this function's own lines do.
#
retry_fetch() {
  local what bound attempts attempt status left noun refusal buffer withheld unit token errors permanent
  local pattern answer timer timeout_help verbose=false run exported_lc_all=
  local exported_shellopts= exported_bashopts=
  local kill_grace=5
  # How much of the last attempt's output is printed. A failed download writes a body of any size
  # — a proxy's HTML page, a registry's JSON, apt's whole progress stream — and this goes into a
  # log a person reads, so the report is cut and says that it cut it. The command's own standard
  # error is not cut: it is copied whole. A local, so that sourcing this file still leaves no
  # variable behind; the harness writes the same 4096 as a literal.
  local final_output_bytes=4096
  # The default pattern of answers no retry changes (the header's paragraph on it names each
  # tool's line and where it was captured). One piece a tool, each the text the Dockerfiles'
  # inline retry() writes for that tool in its RUN's `permanent=` (packages/daemon/docker/
  # worker.Dockerfile, above its first retry()), so .github/scripts/ci-retry.test.sh drives both
  # with the same lines.
  # .github/scripts/ci-retry.test.sh takes each piece's tool name from the first word of the
  # comment above its permanent_default= line, and .github/scripts/check-ci-images.sh extracts
  # the crane piece with a regex, so renaming a comment's first word drops its copy from the
  # equality check.
  local permanent_default
  # curl -f
  permanent_default='^curl: \(22\) The requested URL returned error: (401|403|404|410)([^0-9]|$)'
  # go
  permanent_default=$permanent_default'|^go: .*: (404 Not Found|410 Gone)$|^go: .*: (invalid version: |reading [^ ]+ at revision [^ ]+: )unknown revision [^ ]+$|^(go: )?([^ ]+: )?verifying [^ ]+: checksum mismatch$|^SECURITY ERROR$'
  # Bun
  permanent_default=$permanent_default'|^error: GET [^ ]+ - (401|403|404|410)$|^error: Integrity check failed for tarball: |^error: lockfile had changes, but lockfile is frozen$'
  # npm
  permanent_default=$permanent_default'|^npm (ERR!|error) code (E401|E403|E404|E410|EINTEGRITY)$'
  # apt
  permanent_default=$permanent_default'|URI%20Failure.*FailReason:%20HttpError(401|403|404|410)(%0a|$)'
  # git
  permanent_default=$permanent_default'|^fatal: repository [^ ]+ not found$|^fatal: unable to access [^ ]+: The requested URL returned error: (401|403|404|410)$|^fatal: (Authentication failed for|could not read (Username|Password) for) |^fatal: remote error: upload-pack: not our ref [0-9a-f]+$'
  # sha256sum
  permanent_default=$permanent_default'|^sha256sum: WARNING: .*computed checksum.* did NOT match$'
  # crane, docker, skopeo and buildx
  permanent_default=$permanent_default'|^Error: .*: (MANIFEST_UNKNOWN|NAME_UNKNOWN|BLOB_UNKNOWN|DENIED|UNAUTHORIZED): |^Error: .* does not match requested digest|^Error response from daemon: (manifest unknown|pull access denied|manifest for [^ ]+ not found|.*: (denied|unauthorized)(:|$))|^(manifest|filesystem layer) verification failed for digest |level=fatal msg=".*(: manifest unknown|: name unknown|invalid status code from registry 40[134] )|^ERROR: [^ ]+: not found$|^ERROR: .*unexpected status from [A-Z]+ request to [^ ]+: 40[134] '
  # apk
  permanent_default=$permanent_default'|^(WARNING: fetching [^ ]+|ERROR: [^ ]+): HTTP (401|403|404): '
  # uv
  permanent_default=$permanent_default'|^  cause: (HTTP status client error \((401|403|404|410) [^)]*\) for url \(|Because [^ ]+ was not found in the package registry)'
  # corepack
  permanent_default=$permanent_default'|^Error: Server answered with HTTP (401|403|404|410) when performing the request to '
  # Playwright
  permanent_default=$permanent_default'|^Error: Download failed: server returned code (401|403|404|410) body '
  # elan
  permanent_default=$permanent_default'|^error: no such release: '
  # mise
  permanent_default=$permanent_default'|^mise ERROR Failed to install [^ ]+: HTTP status client error \((401|404) [^)]*\) for url \('
  # gcloud install.sh, under CLOUDSDK_CORE_VERBOSITY=debug
  permanent_default=$permanent_default'|^DEBUG: https://dl\.google\.com:443 "GET /dl/cloudsdk/channels/rapid/components-2\.json HTTP/1\.1" (401|403|404|410) [0-9]+$'
  # The marks of a transient fault, any one of which keeps an attempt from being an answer no retry
  # changes, whatever else it printed (the header's paragraph on apt says why): apt's own
  # `Transient-Failure: true`, a mirror caught mid-sync, any per-URI failure line of
  # `-o Debug::pkgAcquire::Worker=1` whose FailReason is not `refused` (a 5xx, 408 or 429, a
  # connection or name failure, a timeout or a file of the wrong size), and any apt `E:` line that
  # is not one of `refused_errors`, the eight lines apt 2.8.3 and 3.0.3 print for a refused index
  # or archive, with empty lists or populated ones. An attempt with a per-URI failure line must
  # also hold one of them, so an apt that a signal ended before it printed any is retried. Each
  # inline retry() of the Dockerfiles greps with the same three texts, which
  # .github/scripts/ci-retry.test.sh compares with these.
  local transient='Transient-Failure:%20true|Hash Sum mismatch'
  local refused='FailReason:%20HttpError(401|403|404|410)(%0a|$)'
  local refused_errors='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'

  if [ "$#" -lt 3 ]; then
    echo "::error::retry_fetch takes <what> <per-attempt bound in seconds> -- <command...>, and got $# argument(s)" >&2
    return 2
  fi
  what=$1
  bound=$2
  shift 2
  if [ "$1" != "--" ]; then
    echo "::error::retry_fetch: no -- separator before the command; it takes <what> <per-attempt bound in seconds> -- <command...>" >&2
    return 2
  fi
  shift
  refusal="::error::retry_fetch: the per-attempt bound is a positive whole number of seconds, not '$bound'"
  case $bound in
    '' | *[!0-9]*)
      echo "$refusal" >&2
      return 2
      ;;
  esac
  if [ "$bound" -eq 0 ]; then
    echo "$refusal" >&2
    return 2
  fi
  if [ "$#" -eq 0 ]; then
    echo "::error::retry_fetch: nothing to run after --; it takes <what> <per-attempt bound in seconds> -- <command...>" >&2
    return 2
  fi

  # The caller's pattern where it set one, empty included, and the default where it set none.
  pattern=${CI_RETRY_PERMANENT_ERROR-$permanent_default}
  # GNU timeout can report its own KILL on a private stream. BusyBox has no --verbose; keep its
  # direct-command form and signal-derived statuses rather than inventing timer evidence.
  timeout_help=$(timeout --help 2>&1) || timeout_help=
  case $timeout_help in *--verbose*) verbose=true ;; esac
  # Pin only timeout's diagnostic locale. Privileged Bash preserves exported function entries
  # without reading BASH_ENV or enabling inherited shell options; env restores the option
  # variables it rewrites. Read their exported values, never the caller's whole environment.
  if [ "$verbose" = true ]; then
    if printenv LC_ALL > /dev/null 2>&1; then exported_lc_all=x; fi
    if exported_shellopts=$(printenv SHELLOPTS); then
      exported_shellopts="SHELLOPTS=$exported_shellopts"
    else
      exported_shellopts=
    fi
    if exported_bashopts=$(printenv BASHOPTS); then
      exported_bashopts="BASHOPTS=$exported_bashopts"
    else
      exported_bashopts=
    fi
  fi
  run='
    if [ "$1" = x ]; then LC_ALL=$2; export LC_ALL; else unset LC_ALL; fi
    exec env -- ${3:+"$3"} ${4:+"$4"} "${@:5}" 2>&3 3>&-
  '

  attempts=5
  attempt=1
  while :; do
    # Each attempt's standard output goes into a file of its own, and only a successful attempt's
    # file is copied out. The note above says why: an attempt that fails can still have written a
    # body, and a caller that captures this call would otherwise hold it in front of the answer
    # the retry fetched.
    #
    # No `trap … EXIT` removes these files. This function is sourced, so such a trap would be the
    # caller's own: it would fire at the end of the caller's shell and replace whatever trap the
    # caller had already set. Each file is removed by name instead, on every path out
    # of this loop. An interrupt between the `mktemp` and the `rm` leaves one buffer in
    # ${TMPDIR:-/tmp}, which on a hosted runner is /tmp: nothing there sets TMPDIR, and the job's
    # own temporary directory is $RUNNER_TEMP, which this does not use. The runner's machine is
    # discarded after the job, so the buffer goes with it either way.
    buffer=$(mktemp "${TMPDIR:-/tmp}/ci-retry.XXXXXX") || buffer=
    if [ -z "$buffer" ]; then
      echo "::error::retry_fetch: no temporary file for $what's output could be made in ${TMPDIR:-/tmp}" >&2
      return 2
    fi
    # The attempt's standard error, read for an answer no retry changes (the header's paragraph
    # on that), in a file of its own, made and removed as the buffer is; none where the caller
    # set an empty pattern.
    errors=
    if [ -n "$pattern" ]; then
      errors=$(mktemp "${TMPDIR:-/tmp}/ci-retry.XXXXXX") || errors=
      if [ -z "$errors" ]; then
        rm -f "$buffer"
        echo "::error::retry_fetch: no temporary file for $what's standard error could be made in ${TMPDIR:-/tmp}" >&2
        return 2
      fi
    fi
    timer=
    if [ "$verbose" = true ]; then
      timer=$(mktemp "${TMPDIR:-/tmp}/ci-retry.XXXXXX") || timer=
      if [ -z "$timer" ]; then
        rm -f "$buffer" ${errors:+"$errors"}
        echo "::error::retry_fetch: no temporary file for $what's timer evidence could be made in ${TMPDIR:-/tmp}" >&2
        return 2
      fi
    fi
    # The command's own word for an answer no retry changes, emptied so that an earlier
    # attempt's word is never read as this one's. `|| true`: a file that cannot be emptied is
    # read as it stands, and must not end a caller that has errexit on.
    if [ -n "${CI_RETRY_PERMANENT_ANSWER:-}" ]; then
      : > "$CI_RETRY_PERMANENT_ANSWER" 2> /dev/null || true
    fi
    # The attempt runs inside a stop-commands block of its own (the header's paragraph on the
    # command's standard error says why), with a token ci_log_token reads fresh for it. A token
    # that cannot be made is refused as a buffer that cannot be made is, before the command runs,
    # and ci_log_token's own line above the `::error::` says what failed. `|| token=` keeps that
    # failure from ending a caller that has errexit and pipefail on: under such a caller the
    # `/dev/urandom` read's pipeline status is the assignment's status, and a read that failed
    # would end the caller there, losing the `::error::` line and the command's own exit status.
    token=$(ci_log_token) || token=
    if [ -z "$token" ]; then
      rm -f "$buffer" ${errors:+"$errors"} ${timer:+"$timer"}
      echo "::error::retry_fetch: no stop-commands token for $what's attempt $attempt could be made, so the command did not run" >&2
      return 2
    fi
    ci_log_block_open "$token"
    # `|| status=$?` rather than `if ! timeout ...`: under a caller's errexit a bare failing
    # command would end the step here, before this function could retry anything or close the
    # block.
    # The validated bound and fixed grace belong to this invocation alone. A traced gh applies
    # them to its owned child, so a wrapper killed before timeout's alarm cannot orphan
    # that child and leave gh_wait_reset waiting for its completion.
    # Only timeout writes the timer file. The bridge restores the command's inherited locale
    # and shell-option variables, sends its stderr through fd 3 and closes that fd before exec.
    # Its stdin and argument boundaries are unchanged. LC_ALL=C pins timeout's own diagnostic,
    # not the command's. GNU CI hosts already require Bash; BusyBox stays on its direct path.
    status=0
    if [ "$verbose" = true ]; then
      if [ -n "$errors" ]; then
        CI_RETRY_ATTEMPT_BOUND=$bound CI_RETRY_ATTEMPT_GRACE=$kill_grace LC_ALL=C \
          timeout --verbose -k "$kill_grace" "$bound" bash -p -c "$run" retry-fetch \
          "$exported_lc_all" "${LC_ALL-}" "$exported_shellopts" "$exported_bashopts" "$@" \
          3> "$errors" 2> "$timer" > "$buffer" || status=$?
      else
        CI_RETRY_ATTEMPT_BOUND=$bound CI_RETRY_ATTEMPT_GRACE=$kill_grace LC_ALL=C \
          timeout --verbose -k "$kill_grace" "$bound" bash -p -c "$run" retry-fetch \
          "$exported_lc_all" "${LC_ALL-}" "$exported_shellopts" "$exported_bashopts" "$@" \
          3>&2 2> "$timer" > "$buffer" || status=$?
      fi
      # GNU timeout's group KILL kills timeout itself, giving 137. Its fixed diagnostic proves
      # it sent KILL, not what armed its timer: a forwarded TERM can also arm the kill grace.
      # A genuine command exit 137 or a direct external SIGKILL writes no such line.
      # The diagnostic names the literal bash bridge, never untrusted argv.
      if [ "$status" -eq 137 ] &&
        grep -Fxq "timeout: sending signal KILL to command 'bash'" "$timer"; then
        status=124
      fi
      if [ -s "$timer" ]; then cat "$timer" >&2 || true; fi
    elif [ -n "$errors" ]; then
      CI_RETRY_ATTEMPT_BOUND=$bound CI_RETRY_ATTEMPT_GRACE=$kill_grace \
        timeout -k "$kill_grace" "$bound" "$@" > "$buffer" 2> "$errors" || status=$?
    else
      CI_RETRY_ATTEMPT_BOUND=$bound CI_RETRY_ATTEMPT_GRACE=$kill_grace \
        timeout -k "$kill_grace" "$bound" "$@" > "$buffer" || status=$?
    fi
    if [ -n "$errors" ]; then
      cat "$errors" >&2 || true
    fi
    if [ -n "${CI_RETRY_ATTEMPT_LOG:-}" ]; then
      printf 'attempt %s exit %s\n' "$attempt" "$status" >> "$CI_RETRY_ATTEMPT_LOG" || true
    fi
    # A failed attempt whose standard error names an answer no retry changes is the last one,
    # unless it exited 124, 137 or 143 (timeout's status at the bound, and a command that KILL or
    # TERM ended, which can be the bound's own signals) or its standard error also holds a mark
    # of a transient fault. A word the command itself left in CI_RETRY_PERMANENT_ANSWER is taken
    # as it stands, with neither exception. The second grep of each pipeline reads its input
    # whole, with no -q, so the first never dies on a closed pipe, which a caller's pipefail
    # would read as no transient fault. The answer is quoted in the `::error::` below, outside
    # every block, so each control character of it becomes a space: a lone carriage return there
    # would start a line the runner reads as a command. `|| answer=` keeps a read that fails
    # from ending a caller that has errexit and pipefail on.
    permanent=false
    answer=
    if [ "$status" -ne 0 ]; then
      if [ -n "$errors" ] && [ "$status" -ne 124 ] && [ "$status" -ne 137 ] && [ "$status" -ne 143 ] &&
        grep -Eiq -e "$pattern" "$errors" && ! grep -Eiq -e "$transient" "$errors" &&
        ! grep -F 'URI%20Failure' "$errors" | grep -Eiv -e "$refused" > /dev/null &&
        ! grep -E '^E: ' "$errors" | grep -Ev -e "$refused_errors" > /dev/null &&
        { ! grep -qF 'URI%20Failure' "$errors" || grep -Eq -e "$refused_errors" "$errors"; }; then
        permanent=true
        answer=$(grep -Ei -m 1 -e "$pattern" "$errors" | tr -d '\n' | tr '[:cntrl:]' ' ' | cut -c 1-300) || answer=
      elif [ -n "${CI_RETRY_PERMANENT_ANSWER:-}" ] && [ -s "$CI_RETRY_PERMANENT_ANSWER" ]; then
        permanent=true
        answer=$(head -n 1 "$CI_RETRY_PERMANENT_ANSWER" | tr -d '\n' | tr '[:cntrl:]' ' ' | cut -c 1-300) || answer=
      fi
    fi
    if [ "$status" -eq 0 ]; then
      # The copy is the caller's answer, so its status is this call's: a full disk, an I/O error
      # or a reader that closed the pipe cuts the answer short, and `cat` says so. Without this
      # `retry_fetch … -- printf payload > /dev/full` printed `cat: write error` and returned 0.
      # `|| status=$?` rather than a bare `cat`, for the reason the line above gives. Where the
      # caller sent standard output to standard error, the copy is text for the log, the host's
      # as much as the command's standard error is, so it goes inside the block; anywhere else
      # it is the caller's value and goes after the close, with no marker in it.
      if [ /dev/fd/1 -ef /dev/fd/2 ]; then
        cat "$buffer" || status=$?
        ci_log_block_close "$token"
      else
        ci_log_block_close "$token"
        cat "$buffer" || status=$?
      fi
      rm -f "$buffer" ${errors:+"$errors"} ${timer:+"$timer"}
      return "$status"
    fi
    # Counted, never guessed, and counted before the file goes. BusyBox's `wc` pads the number
    # with spaces where GNU's does not, so the padding comes off; `|| withheld=0` keeps a `wc`
    # that somehow failed from ending a caller that has errexit on.
    withheld=$(wc -c < "$buffer" | tr -d ' ') || withheld=0
    # The last attempt's bytes are the diagnosis, and nothing retries after it, so they are
    # printed — on standard error, never on standard output, because a caller may be capturing
    # this call's value and a failed attempt's body must never reach it (the paragraph on the
    # buffer above). Without them a reader of a failed call sees a count of bytes and not which
    # host or which error the command named. At most `final_output_bytes` of them: a failed
    # download can write a body of any size, and a log is read by a person. They are bytes a host
    # chose, so they are printed before this attempt's block closes, where the runner treats every
    # line as text, a body's own `::add-mask::` or `::stop-commands::` included. The
    # line that introduces them opens with a newline, as the close does, so it starts a line of
    # its own after a command whose standard error ended without one.
    if { [ "$attempt" -ge "$attempts" ] || [ "$permanent" = true ]; } && [ "$withheld" -gt 0 ]; then
      if [ "$withheld" -gt "$final_output_bytes" ]; then
        printf '\n%s\n' "$what: the last attempt wrote $withheld bytes to standard output; the first $final_output_bytes of them follow on standard error" >&2
      else
        printf '\n%s\n' "$what: the last attempt wrote $withheld bytes to standard output; they follow on standard error" >&2
      fi
      # `|| true`: a read of this file that fails must not end a caller that has errexit on, and
      # the status this call returns is the command's own rather than this report's.
      head -c "$final_output_bytes" "$buffer" >&2 || true
    fi
    ci_log_block_close "$token"
    left=$((attempts - attempt))
    if [ "$left" -eq 1 ]; then noun=attempt; else noun=attempts; fi
    # 124 is GNU timeout's own status at the bound, including the group KILL above once its
    # five-second grace elapsed. BusyBox's TERM status is 143, which can also be an unrelated
    # SIGTERM, so it is not read as evidence that this attempt reached its bound.
    if [ "$permanent" = true ]; then
      echo "$what: attempt $attempt of $attempts failed (exit $status) with an answer no retry changes; no attempt follows" >&2
    elif [ "$status" -eq 124 ]; then
      echo "$what: attempt $attempt of $attempts reached its ${bound}s bound (exit 124); $left $noun left" >&2
    else
      echo "$what: attempt $attempt of $attempts failed (exit $status); $left $noun left" >&2
    fi
    # Only where the attempt wrote something. A host that refuses the connection sends no body,
    # which is most of what this helper meets, and a line of zeros beside each of five attempts
    # would say nothing.
    if [ "$withheld" -gt 0 ] && [ "$attempt" -lt "$attempts" ] && [ "$permanent" = false ]; then
      if [ "$withheld" -eq 1 ]; then unit=byte; else unit=bytes; fi
      echo "$what: attempt $attempt of $attempts wrote $withheld $unit to standard output; none of it is printed" >&2
    fi
    rm -f "$buffer" ${errors:+"$errors"} ${timer:+"$timer"}
    if [ "$permanent" = true ]; then
      echo "::error::$what failed on attempt $attempt of $attempts with an answer no retry changes (exit $status): $answer" >&2
      return "$status"
    fi
    if [ "$attempt" -ge "$attempts" ]; then
      echo "::error::$what failed to download after $attempts attempts (last exit $status)" >&2
      return "$status"
    fi
    sleep "$((10 << (attempt - 1)))"
    attempt=$((attempt + 1))
  done
}
