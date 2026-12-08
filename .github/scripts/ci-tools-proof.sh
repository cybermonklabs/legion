#!/usr/bin/env bash
# The rig of `.github/workflows/ci.yaml#tool-fallback` and `.github/workflows/ci.yaml#tool-fallback-arm` jobs, the live
# proof that every tool install of this repository reads the second source .github/ci-tools.yaml
# names when the first source does not serve the bytes, and that no unverified byte is installed.
# The tool-fallback jobs drive installations; ci-images also runs `registry-roundtrip` after
# the tool copier. The standalone `registry` proof is a named before-merge check, not a CI
# test-job pass. Its harness skips that case alone unless CI_TOOLS_PROOF_REGISTRY_BINARY is set.
# A second source nothing exercises rots, and this repository's own principle is that testing
# means booting and running it, so the rig is part of the proof rather than a test beside it.
#
# THE VERBS, in the order the `tool-fallback` job runs them; `tool-fallback-arm` runs `stage`
# and `origin-start` for its model tools, `installed-bun`, `installed-zsh`, `version-answers`,
# `mise-spec`, `model-tools` and `record` before the fault, then `start-fault`, `probe`,
# `installed-bun`, `shorten-ladder`, and one `probe`, `version-answers`, `refusals` and
# `record` per faulted install, with `mise-spec` for the tools mise installs, and
# `take-mise-install`, `hide-oci-clients`, `restore-oci-clients`, `payload-path` and `record`
# around its cold bootstrap of ORAS, `model-tools` and `record` over its model tools under the
# fault, then `matrix-report` and `stop-fault`. Both jobs record source-observed installs and
# compare the records with every required tuple. Healthy Bun, mise and jj installs without
# source observations receive byte/version checks, with their tuples proved under the fault.
#
#   origin-start
#       Writes a small python3 HTTP origin to $RUNNER_TEMP/ci-tools-proof/origin.py, starts it on
#       127.0.0.1 at a port the kernel picks, and writes `github=`, `ghcr=`, `npm=` and `url=` to
#       $GITHUB_OUTPUT, the four base URLs a case hands .github/scripts/ci-tools.sh through its
#       CI_TOOLS_GITHUB_BASE, CI_TOOLS_GHCR_BASE, CI_TOOLS_NPM_BASE and CI_TOOLS_URL_BASE seams.
#       The origin serves the four routes those seams reach — a release asset, a ghcr blob with
#       the pull token before it, an npm tarball, and the address a `pypi`, `pulumi-releases` or
#       `helm-releases` side of a row writes, whose scheme and host that last seam replaces —
#       from the payload `stage` wrote, and it decides for every request, from the control file
#       `corrupt` writes, whether to serve the row whole or with one byte changed.
#       It logs every path it serves, the row it belongs to and whether it corrupted it.
#
#   stage
#       Fetches the correct bytes of every row a case of this machine serves (STAGED_ROWS below
#       on an x86_64 runner, STAGED_ROWS_AARCH64 on an aarch64 one), through
#       .github/scripts/ci-tools.sh itself, into $RUNNER_TEMP/ci-tools-proof/payload/, under
#       every name the origin serves that row under: a row's own bytes reach one name as they
#       are, an npm tarball and a PyPI wheel are packed around them, and for a row whose own
#       `digest` is of a member — uv's is — the name the row's primary URL serves is staged
#       with ci_tools_fetch_primary and the member is taken out of that one staged archive,
#       because the primary serves the archive and not that member.
#       It runs before the fault starts, while the network is whole, because these are the bytes
#       the origin stands in with once no real source answers.
#       It prints each file with its size and its sha256, and refuses the job naming the row
#       when a fetch, a digest or a repack does not come out right.
#
#   shorten-ladder
#       Writes a stand-in curl to $RUNNER_TEMP/ci-tools-proof/bin/curl and puts that directory
#       on this job's PATH through $GITHUB_PATH, so every step after it runs that one rather
#       than the runner's.
#       The `tool-fallback` job calls it with the fault about to come up, and not before its
#       own honest fetches: `stage` and that job's jj-primary case each fetch a host the job
#       faults, and each must succeed on the pinned ladder, so the stand-in goes on PATH
#       after them and in front of the fault.
#       The stand-in runs the real curl with the arguments it was handed, and appends
#       `--retry-max-time 1` to them where the request is one this job arranged to fail: a host
#       FAULT_HOSTS holds, the dead address DEAD_ADDRESS below, or a dead proxy. curl reads the
#       last word on that option, so the appended bound wins over the helper's own
#       `--retry-max-time 60`, and nothing else of the request changes.
#       Every other fetch keeps the pinned ladder, which is what rides out a flap of npm, PyPI,
#       get.pulumi.com or the local origin, each of which this job reaches through the fault
#       proxy and none of which it faults.
#       It takes no argument, as `stage` does, and it refuses the job where no curl is on PATH
#       for the stand-in to run.
#       It logs one line per fetch to $RUNNER_TEMP/ci-tools-proof/curl.log — the seconds it
#       took, the decision, the host, curl's exit and the name CI_TOOLS_PROOF_FULL_LADDER
#       carries — and of the arguments only the host of the request, never the rest of its URL
#       and never another argument. Registry reads carry anonymous pull bearers on stdin.
#       One case keeps the pinned ladder, and `ladder-report` reads its timing.
#
#   start-fault
#       Starts .github/scripts/ci-fault-proxy.py --mode fail over FAULT_HOSTS below, the release
#       hosts both jobs fault, which is written there and in no step of either job, waits for its
#       port, and writes the four spellings of the two proxy variables and the two emptied bypass
#       lists to $GITHUB_ENV, printing each line as it wrote it, so a job routes its later steps
#       through the fault by running this verb and nothing else.
#       It takes no argument, as `stop-fault` does.
#       The proxy's own address goes to $RUNNER_TEMP/ci-tools-proof/fault.state, which is where
#       `probe` and `installed-bun --expect-refused` read it from; neither job gives this step an
#       id, so a step output would have no reader.
#       Its log is $RUNNER_TEMP/ci-tools-proof/fault.log.
#
#   stop-fault
#       The same four proxy variables, emptied in $GITHUB_ENV and printed. The steps after it
#       must not go through a proxy that stops with the job: the ci-ok-report step every job
#       ends with can call GitHub's API with gh.
#       The two bypass lists stay as `start-fault` wrote them, because with no proxy set
#       nothing reads them.
#
#   probe <faulted host>
#       The pair that reads the fault before any install meets it: one request through the proxy
#       to that host, which the proxy must refuse with HTTP 504, and one to that same name under
#       the reserved `.invalid` suffix (RFC 2606), which the proxy must answer itself with HTTP
#       502, having failed to resolve a name nobody owns and no resolver answers for.
#       Both are printed as they were read, each with the proxy's own log line for it, and the
#       verb fails naming which of the two was wrong.
#       The second reading is what catches a bypass: a request that never reached the proxy
#       leaves no line in its log, whatever carried it past.
#       It also marks where the proxy's log stands when it ends, which is where this job's own
#       installs begin: `installed-bun --expect-refused` reads the refusals after that mark, so
#       it reads an install's 504 and never this probe's.
#
#   version-answers <row> <printed>
#       Reads what one installed tool printed as its version against the row that pins it.
#       Prints the reading and returns non-zero where the two do not agree, so the step that
#       runs it keeps its own list of the tools that answered wrongly.
#
#   refusals <host>
#       How many requests to that host the fault proxy refused since the probe marked its log,
#       and the lines themselves, printed beside the readings of the installs that succeeded:
#       the 504s that sent each of those installs to its second source.
#       It refuses the job where there were none, because a job whose installs all passed with
#       the fault refusing nothing is a job that reached its primaries after all.
#       `installed-bun --expect-refused` takes that same reading of that same log, and both go
#       through the one function that makes it, so neither can count a refusal the other does
#       not.
#
#   installed-bun <row> [--expect-refused <host>]
#       The bun on this job's PATH, read against that row: the machine, what `bun --version`
#       answers, the path `command -v bun` gives, the row's own version, and the digest check
#       ci_tools_verify makes of that file against that row, the row-digest check every install
#       of a fetched source makes, so the rig holds a binary to a row the way every action does.
#       It refuses the job where the version is not the one .bun-version pins or the binary is
#       not that row's bytes, and it is what the arm64 job's two halves are read by.
#       It takes the bunx reading `installed-bunx` makes after the digest and before
#       `--expect-refused`, since every call of it is taken after an install.
#       `--expect-refused <host>` adds the reading that says which source served those bytes:
#       the fault proxy must have refused a request to that host, after the probe marked its
#       log, with the 504 that sent the install to its second source. Neither the version nor
#       the digest can say it, since a row's two sources serve one binary by design and read
#       the same whichever answered, and no later step can read the `ci-tools:` line the
#       install wrote, since a composite action writes it to the job's log.
#
#   installed-bunx
#       The bunx on this job's PATH, read beside the bun on it: that a bunx is there at all,
#       that `bunx --version` answers the version .bun-version pins, and that it runs the same
#       bytes as that bun, which an install already held to its row's digest.
#       Bun's npm package holds the binary alone, so a Bun that second source served leaves no
#       bunx behind and .github/actions/setup-bun links one again; an install that left none
#       answers every version reading of `bun` and fails at the first `bunx` of a later job,
#       which is ci.yaml's lint, test, ci-caches and docs-site jobs and
#       .github/workflows/dispatch-browser.yaml.
#       `installed-bun` takes the same reading, so the arm64 job takes it from there; the x64
#       job, which reads its faulted head installs tool by tool with `version-answers`,
#       runs this verb.
#
#   corrupt [row…]
#       Writes the control file the origin reads, with those rows or with none, and prints what
#       it wrote.
#       It also marks where both logs stand, so the `report` after it prints the lines of its own
#       case and of no other, and the second it ran in, so that `report` reads how long the
#       install between the two took.
#       Every case calls it, the cases that corrupt nothing included: the control file is one
#       file for the whole job, and a case that did not empty it would read the case before it.
#
#   flip-last-byte <file>
#       Changes the last byte of that file and prints its sha256 afterwards, for the cases whose
#       corrupted payload is a binary on the runner rather than something the origin serves.
#
#   payload-path <row>
#       The file `stage` wrote this row's own pinned bytes to, which is the name the origin
#       serves them under on its ghcr route.
#       A case that must put those bytes on the runner copies them from there, so this rig's own
#       directory layout is named here and in no step of the job.
#       Only a row whose second source is the ghcr copy has such a file: an npm row's payload is
#       the tarball that registry serves and a pypi row's is the wheel it serves, and the pinned
#       bytes are a member inside it.
#
#   seed-mise-jj <file>
#       Writes that file as the jj binary inside mise's own install directory for the tool
#       packages/daemon/docker/worker.Dockerfile pins, which is where
#       .github/actions/install-jj reads an installed jj from, and prints the path and the
#       file's sha256. That directory is derived from the `ARG JJ_TOOL` spec rather than
#       written here, so an ARG that moves to another fork moves the seed with it, and it is
#       under the data directory mise reads: MISE_DATA_DIR, then $XDG_DATA_HOME/mise, then
#       ~/.local/share/mise.
#       Measured at mise 2026.12.4 on 2026-12-07, with empty mise directories and HOME: with
#       `$MISE_DATA_DIR/installs/<the spec's own directory>/<version>/jj` in place as a file of
#       mode 0755 and nothing else there, `mise install github:sjawhar/jj@<version>` exits 0
#       having downloaded nothing — "already installed", and "installed but not activated" — and
#       `mise x github:sjawhar/jj@<version> -- sh -c 'command -v jj'` prints that path.
#       It is no offline install: that `mise install` still resolves the tool's release, with
#       two GETs of mise-versions.jdx.dev (`/api/github/repos/sjawhar/jj/releases/<tag>` and
#       `/data/github/sjawhar/jj/releases.json`) and no request to api.github.com, with a token
#       set or none. That host is not one the fault holds; mise 2026.8.12 resolved the same list
#       over api.github.com, which the fault does hold (CI run 42507815176), and that is why the
#       case that seeds it was put before the fault. It stays there because install-jj installs
#       mise first, through .github/actions/install-mise, and before the fault that download is
#       jdx/mise-action's from the release itself, so the case reads no copy of either tool.
#       The jj-primary case uses it because a live `mise install` inside the fault is the thing
#       that made this job red during an outage: jj's release asset is on the host the fault
#       holds, so a case about the bytes mise installed would spend the outage downloading
#       through a 504, and the job that proves the outage survivable would fail in it.
#
#   mise-spec <row>
#       The spec .github/actions/install-mise installs that row's tool under, printed: mise's
#       aqua name, the release repository the row's `primary` names, at the row's version,
#       built as that action builds it. The steps that read a tool mise installed run it as
#       `mise x "$spec" -- <tool>` with this spec, and never as a bare `mise x -- <tool>`, which
#       inside this checkout would first install every missing tool of the root mise.toml, from
#       its release asset and outside the row's fallback this job is reading.
#
#   take-mise-install <row>
#       Moves mise's install of that row's tool, every version of it, out of mise's data
#       directory and keeps it under this rig's own, so the install-mise after it must fetch
#       the tool rather than find it, and prints where it went. Where mise holds no install of
#       the row's spec it says so and moves nothing; where it holds one and an earlier call
#       already kept one, it refuses, since a case between the two installed the tool.
#
#   return-mise-install <row>
#       Puts back what `take-mise-install` kept for that row, which is the install the head's own
#       install-mise under the fault left, so the steps after the cases read that install. It
#       refuses where it kept nothing, and where mise holds an install of the row's spec again:
#       every install between the two calls refused, so one that left the tool installed
#       installed bytes it refused.
#
#   hide-oci-clients
#       Moves every OCI client that resolves on this job's PATH, each name OCI_CLIENTS below
#       holds and every copy of it PATH finds, into $RUNNER_TEMP/ci-tools-proof/hidden-oci-clients/,
#       records where each one was, and prints that none of those names resolves any more. Both
#       jobs run it before their cold bootstrap of ORAS and `restore-oci-clients` after it, so
#       that install finds no client of a registry to reach for. A client in a directory this
#       job cannot write, as a runner image's are, is moved with sudo.
#       It takes no argument. It refuses the job where the record of an earlier call is still
#       there, since `restore-oci-clients` has not put those clients back and a second record
#       would lose where they were, and where a client still resolves after it was moved.
#
#   restore-oci-clients
#       Puts every client `hide-oci-clients` moved back where it was. Where that verb moved none,
#       it says so and does nothing, since both jobs run it whether or not the steps before it
#       passed. It takes no argument, and it refuses the job where something is at a path a
#       client was taken from: that client stays hidden and recorded, and every other one is
#       put back first.
#
#   held-member <row> <archive> <member> <file>
#       Holds an installed file to the row it came from where the row's `digest` is of an archive
#       and the file is one member of it, as the ORAS and jv rows' are: the archive is held to the
#       row's digest with ci_tools_verify, the member is taken out with the helper's own
#       ci_tools_extract, and the two are compared byte for byte. It refuses the job where the
#       file is not there, where the archive is not the row's, where the member does not come
#       out of it, and where the file is not that member.
#
#   record --outcome <the step's outcome> --row <row> --caller <caller> --installed <path>
#          [--answers <printed> [--pinned <version>] | --member <archive> <member>]
#          [--mode <octal>] [--executable] [--expect-source <word>] [--row …]…
#       The reading of one install step, written as the install record "THE INVENTORY AND THE
#       INSTALL RECORD" below defines, one line for each `--row` it names, to
#       $RUNNER_TEMP/ci-tools-proof/installs.log, which `matrix-report` reads.
#       The step's own outcome is read first. Any outcome but `success` is an install that
#       refused or never ran, which proves nothing: the verb says so and writes no record, and
#       the tuple waits for an install that succeeded. A case that refuses on purpose is read by
#       `report`.
#       Each `--row` group names the caller that installed the row and the object it left at the
#       path that caller documents, and how that object is held to the row:
#         - by default the object is the row's own bytes, held to its `digest` with
#           ci_tools_verify, or for a `no_second_source:<name>` entry to that entry's `digest`
#           through the comparison behind ci_tools_verify;
#         - `--answers <printed>` is what the object printed when asked for its version, held
#           to the row's version as `version-answers` holds it, or to `--pinned <version>` for
#           an entry the manifest gives no version, which a declined entry is;
#         - `--member <archive> <member>` holds the object to that member of an archive held to
#           the row's digest, as `held-member` does, for a row whose digest is of an archive.
#       It prints the object's mode and whether it can be run, and refuses an object that is not
#       a file, one of another mode than `--mode` names, and one that cannot be run where
#       `--executable` or `--answers` says it must.
#       A file whose change time predates the preceding record window is an existing object,
#       not evidence of a fresh install, and is refused.
#       The source is read and not given: the route the origin served this row on during this
#       install, as `report` reads a route; else, where the fault proxy refused a request of this
#       install to the host of the row's primary, or any request for a row whose primary a third
#       party's installer fetches, the row's second source. An install that shows neither is
#       refused: a primary outage met outside the fault proxy and served by the real alternate
#       leaves no local trace, so no source word is assumed. A declined entry has the one source
#       its `url` names, a GitHub release asset, which is `github-release`.
#       "During this install" is the lines both logs gained after the latest of three marks: the
#       last `record`, the last `corrupt` and, for the fault proxy's log, the last `probe`. So one
#       call reads every row of one install step, and every install that succeeds is read before
#       the next install starts.
#       It refuses the job, writing no line, where the reading of any group is wrong.
#
#   model-tools <tools dir> [--java] [--run | --through <models command>]
#               [--outcome <the action step's outcome> --expect-source <word>]
#       The model tools in that directory, read against the footprint, the markers and the
#       standard output .github/actions/install-model-tools/install.sh documents.
#       With neither option it reads what the action beside that script wrote to $GITHUB_ENV,
#       from this step's environment, and that the Quint the action put on $GITHUB_PATH is the
#       one `command -v quint` finds. `--run` prepares verified Conftest before running
#       install.sh; `--through` runs the self-contained models command's `tools` subcommand
#       with MODELS_TOOLS_DIR set to it. Each keeps standard output
#       and standard error apart: standard output must be exactly the assignments of that
#       directory, in their documented order, and standard error must say for each row either
#       that a source served it (the helper's `ci-tools:` line) or, where the row's marker was
#       in place before the run, that the install was already there, with the origin serving
#       that row nothing during the run.
#       Every form reads the footprint: quint-<version>/quint,
#       quint-home/rust-evaluator-v<version>/quint_evaluator, and with --java jre-<version>/bin/java
#       and quint-home/apalache-dist-<version>/apalache/{bin/apalache-mc,lib/apalache.jar}; each
#       executable of it at mode 755, each `.ci-tools-<row>` marker holding its row's digest, the
#       versions quint, java and apalache-mc answer, and with --java the child shell that
#       tools/models' Apalache reader runs, which must print the version and nothing else.
#       The installer never runs Java; this verb runs the installed tools to show they work.
#       It refuses the job naming every reading that was wrong.
#
#   mask-avx2
#       .github/actions/setup-bun and the oven-sh/setup-bun it calls each pick an x86_64 Bun
#       build by one read of /proc/cpuinfo for `avx2`, and a runner without it gets the baseline
#       build. This verb binds a copy of /proc/cpuinfo with that word taken out over the file,
#       with sudo, so the setup-bun after it installs bun-linux-x64-baseline on a runner that has
#       AVX2. It takes no argument, and it refuses where the runner is no x86_64 one and where
#       /proc/cpuinfo still names avx2 afterwards.
#
#   unmask-avx2
#       Takes that copy off /proc/cpuinfo again, and does nothing where `mask-avx2` bound none.
#       It takes no argument, and refuses where /proc/cpuinfo is still the copy afterwards.
#
#   installed-zsh --absent | --installed | --existing
#       The zsh .github/actions/install-zsh leaves on an arm64 runner. `--absent` moves every
#       runner zsh off PATH before the first install, so it takes its package path, the one that
#       runs ci_tools_curl in its timeout child. `--installed` is read after it:
#       `zsh --version` answers, dpkg holds both of the action's packages installed, and the
#       zsh found and dpkg's count of package installs are kept. `--existing` is read after a
#       second install: the same zsh, the same bytes and no package installed since, which is
#       the action's existing-install path.
#
#   source-fault-start <omp|gitleaks> [--observe]
#   source-fault-stop <omp|gitleaks> <the step's outcome>
#       The curl stand-in delegates the exact single-source download and records its success.
#       --observe leaves bytes unchanged for the successful-install record.
#       Otherwise it changes one received byte and moves the gitleaks cache aside first.
#       Stop requires the matching success or checksum refusal under INSTALL_BOUND.
#       Refused installs leave no accepted object; the saved gitleaks cache is restored.
#       No alternate or downloader is added, and cached objects alone prove no transfer.
#
#   model-consumer-control <models command> <warm Java tools directory>
#       Run the real models CLI against a disposable checkout whose real installer appends one
#       diagnostic to stdout after a warm install. The consumer must refuse that extra line,
#       print no assignments, and name its unexpected-output error. The real checkout is not
#       edited, and marker reuse avoids preparing the tools again for this negative control.
#
#   install-bound
#       The seconds no timed install may reach, printed and nothing else.
#       INSTALL_BOUND below is the one place that number is written, and the `tool-fallback`
#       job's two nowhere-control steps read it through this verb.
#       The thirty-two corrupted cases and fifteen nowhere installs use the same bound.
#
#   report <case> --outcome <the step's outcome> --row <row>
#          [--expect-source <name>] [--expect-once <name>] [--expect-untried <name>]
#       Prints the case, the outcome the install step reached, the lines the origin logged for
#       this case and the lines the fault proxy logged for it, and then decides the case.
#       It is this verb, and not the install step, that passes or fails the job: every install
#       step of a case carries `continue-on-error: true`, so the job reads each case rather than
#       stopping at the first install that refuses.
#       Every case of this job is a refusal, so the outcome it holds the step to is `failure`;
#       the row the case is about is given rather than worked out of the case's name.
#       It fails when the step did not fail, when the install took INSTALL_BOUND seconds or more
#       — the reading that tells a step the runner ended at its `timeout-minutes` from a step
#       that refused the payload, since both leave `outcome=failure` behind them — when
#       `--expect-source` names a source this case's reading does not, when `--expect-once`
#       names a source the origin served this case's row on other than once, and when
#       `--expect-untried` names a source the origin served for this case's row after all.
#       `--expect-once` also distinguishes a native refusal from a repeated primary fetch:
#       .github/actions/install-mise stops on mise's checksum, extraction and recognised
#       local-write failures after the native attempt. Only other failures reach ci_tools_fetch,
#       which tries the primary again before the declared copy.
#
#   ladder-report
#       Every fetch the stand-in above measured, printed as the host, the decision, curl's
#       exit, the seconds it took and the name that fetch carried, and then the reading that
#       holds the one measurement this job keeps.
#       Every run that reads the log through, whether that reading passes or refuses, also
#       prints the count of the fetches that carried CI_TOOLS_PROOF_FULL_LADDER, beside the
#       LADDER_RECORDS below that bounds it. Three refusals stop before the count is taken:
#       an argument handed to the verb, an absent or empty log, and a line of another shape,
#       each of which ends the verb where it stands.
#       It takes no argument, as `shorten-ladder` does.
#       It refuses the job where the log is absent or empty, which is what a stand-in that
#       never reached PATH leaves behind, so that refusal is also the reading that says the
#       appended bound applied on the runner at all; where no fetch carried
#       CI_TOOLS_PROOF_FULL_LADDER, since one case must keep the pinned ladder; where more than
#       one name did, since the rig keeps one measurement and not several; where the longest
#       fetch carrying that name is outside LADDER_FLOOR..LADDER_CEILING below, the floor being
#       the reading that catches a kept case which stopped driving the real ladder; where more
#       fetches carried that variable, whatever name they carried it under, than the
#       LADDER_RECORDS below, which is a second step's `env:` carrying that variable, or a
#       kept case that makes more requests than it did; where a fetch the stand-in left on the
#       pinned ladder spent one and then failed, which is a fault shape its rule did not
#       recognise; where a fetch the stand-in shortened exited 0, which is a fetch this job
#       means to succeed and not one it arranged to fail; and where a line of the log is not
#       the five-field line the stand-in writes.
#       A fetch that spent a ladder and served the bytes is the ladder doing the work it is
#       kept for, and it is printed as a warning that refuses nothing.
#
#   inventory
#       Every install the two jobs must prove, derived from the actual manifest, printed one per
#       line as `row=<row> arch=<machine> caller=<caller>`, the tuple "THE INVENTORY AND THE
#       INSTALL RECORD" below defines.
#       It takes no argument, and it refuses the job where an entry of the manifest is one no
#       caller of this tree installs: that entry is printed as the tuple
#       `row=<name> arch=unknown caller=unknown`, which no install record can prove.
#
#   matrix-report [--machine <x86_64|aarch64|all>] [<record file>…]
#       Every install record in those files, or in $RUNNER_TEMP/ci-tools-proof/installs.log where
#       no file is named, read against the inventory's tuples of one machine: the one
#       `--machine` names, or the word `uname -m` prints where it names none, so each job reads
#       the tuples of its own runner over the records its own installs wrote, and `all` reads
#       every tuple of both. It prints `proved <tuple>` or `unproved <tuple>` for each tuple it
#       reads, and `rejected <reason> <record>` for each record that proves nothing, a record
#       of the other machine's tuple among them, and it refuses the job where any tuple is
#       unproved or any record is rejected.
#       An absent installs.log is a run that recorded no install, so every tuple reads unproved;
#       an absent file named as an argument is refused.
#       The last step of each job's proof runs it over that job's records.
#       .github/scripts/ci-tools-proof.test.sh runs it with `all` and with each machine, over
#       records it writes itself and records `record` wrote: those prove the comparison, and no
#       install.
#
#   registry --registry-binary <path> [--base-helper <path> | --base-ref <commit>]
#       Runs the complete copier state matrix against CNCF Distribution v3.0.0 on loopback.
#       The supplied Linux executable is checked before execution. Nothing is downloaded:
#       ORAS 1.4.0 must already be on PATH. The copier still prepares its own verified ORAS
#       from a fixture archive containing that executable; a PATH sentinel refuses a bypass.
#       Distribution owns uploads, blobs, manifests, tags, storage and reads. A thin front
#       supplies a dummy token and explicit transport faults only. Missing-state faults use
#       DELETE on owned fixtures. Bad-byte faults change only an owned blob's actual data
#       file in the disposable store, under its original digest. No production address is used.
#       Each run keeps its evidence in a unique directory under RUNNER_TEMP (else TMPDIR).
#       Request records omit query strings, authorization values and upload-state grants.
#       The front and the owned-data-file fault are residual test orchestration, not a registry
#       implementation or evidence of production authentication behavior.
#       Executable SHA-256: linux/amd64
#       7e293ee23c59f5f0e5ba162e483af1ce1bca074891d769302bd2cffefbe4363b;
#       linux/arm64 8d39d27666a181c4bd6078e0c2eb0d496af54186e72719dd10b622710f6c09ef.
#       Provenance only: distribution/distribution v3.0.0 release archives
#       registry_3.0.0_linux_amd64.tar.gz:
#       61c9a2c0d5981a78482025b6b69728521fbc78506d68b223d4a2eb825de5ca3d;
#       registry_3.0.0_linux_arm64.tar.gz:
#       6c2ee1d135626fa42e0d6fb66a0e0f42e22439e5050087d04f4c5ff53655892e.
#
#   registry-roundtrip [--base-helper <path> | --base-ref <commit>]
#       Runs the delivered copier through ci-images' existing packages-write credential route,
#       then compares the owned probe's exact bytes, digest and layer descriptor through the
#       delivered and base consumers and HEADs its tag. It leaves one unique probe version per
#       run; it requests no deletion grant and never overwrites a production tool tag.
#       The temporary manifest has only the unique probe and the real pinned bootstrap row.
#       Only that temporary bootstrap row uses a coherent non-OCI second source, so the copier
#       prepares ORAS normally but reports that row as needing no copy.
#       The verb never reads or records the push credential; only the copier consumes it.
#       A base helper may be supplied explicitly. Otherwise git show reads the merge base;
#       in CI the existing edited-migrations-base.sh fetches only the history the comparison
#       needs. A missing base or unsupported base consumer is a refusal, not a claimed pass.
#
# HOW `--expect-source` IS READ.
# A composite action writes its refusal to the job's log, and no later step can read that log, so
# the source a refusal named is read from what the origin served instead.
# Each route is one source: /github/ is `github-release`, /ghcr/ is `ghcr-mirror`, /npm/ is
# `npm`, and /url/ is `pypi`, `pulumi-releases` and `helm-releases` alike — one seam for all
# three, and the row says which of the three words its own address is written in — and the
# origin's log says which route served this case's row.
# A case whose primary is the faulted real host asks the origin's github route for nothing, so
# `--expect-source github-release` is read as the same statement the other way round: the origin
# served this row on none of its other three routes, so the bytes the step refused came from the
# primary path and from nowhere else.
# The pulumi-cli row is the one row whose second source is a release asset, and a case of it the
# origin did serve on /github/ is read as that route having served, which is the reading the
# same branch makes.
# A Bun already installed on the runner reads the same way, though setup-bun names it
# `existing-install` rather than `github-release`: this rig reads the route and not the word,
# so the word a refusal printed is read in the job's own log and not by this script.
#
# THE INVENTORY AND THE INSTALL RECORD.
# The inventory is read from the manifest .github/scripts/ci-tools.sh reads (CI_TOOLS_MANIFEST,
# else .github/ci-tools.yaml) and from the mise.lock at the root of that manifest's tree,
# `<the manifest's directory>/../mise.lock`, which check:tool-pins holds the mise-backed rows to.
# Each entry gives one tuple per caller and machine:
#   - each named row of `tools:`, and each entry of `no_second_source:`, whose name is
#     `no_second_source:` and the file name its `url` ends in, up to the first `-` or `_`;
#   - the machine is the word `uname -m` prints, which every install action picks its row by: a
#     row named `<tool>-aarch64` is installed on `aarch64` and any other row on `x86_64`, as the
#     manifest's header says of its row names;
#   - a row whose `primary` is a linux-x64 or linux-arm64 `mise.lock#url` is installed by
#     .github/actions/install-mise with `tools: rows`, so a tool pinned in mise.toml and locked in
#     mise.lock joins the inventory with its rows, and with no line of this script;
#   - every other entry takes its callers and machines from CONSUMERS below, the one mapping of
#     this rig from an entry to the callers that install it, since neither file names them.
# A caller is the path of the action or script, with `:<form>` where one input changes which rows
# it installs: `:java` is .github/actions/install-model-tools with `java: true`, which is its
# install.sh with --java, and `:rows` is .github/actions/install-mise with `tools: rows`.
#
# An install record is the line an install writes once it has run: six fields in this order, one
# space between them, and no space in a value.
#   row=<row> arch=<uname -m> caller=<caller> source=<word> exit=<status> installed=<path>
# `source` is the word of the source that served the bytes it installed, one of the six words
# .github/scripts/ci-tools.sh reads a source with; `exit` is the caller's own exit status; and
# `installed` is the absolute path of what it left on the runner.
# `record` writes these lines. A composite action's step exposes its outcome and not its exit
# status, so `record` writes `exit=0` for the outcome `success` and writes no line for any other
# outcome; a line with another status is one a hand or a defect wrote.
# A record proves its tuple where the tuple is one of the inventory's, the source is one of those
# six words, and the exit is 0. matrix-report rejects every other record for one reason:
# `malformed`, a line of another shape; `unknown-row`, a row the inventory does not hold;
# `wrong-tuple`, a row it holds, on a machine or by a caller that is not one of that row's tuples;
# `no-source`, a source that is not a source word, which `existing-install` and `cache` are,
# since an install that found its tool in place fetched nothing; and `failed`, a nonzero exit.
# A package HEAD or a digest read out of the manifest installs nothing and writes no record, and
# a record written of one names a caller no tuple names, such as
# .github/scripts/tool-fallback-package-blobs.sh, so it is rejected as `wrong-tuple`.
#
# Installation verbs write under $RUNNER_TEMP/ci-tools-proof/ (under $TMPDIR off a runner).
# Registry proofs keep a unique evidence directory beside it, printed at the start of each run.
#
# Run from anywhere; the repository root is derived from this script's own path.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$script_dir/../.." && pwd)
work="${RUNNER_TEMP:-${TMPDIR:-/tmp}}/ci-tools-proof"
payload="$work/payload"
control="$work/corrupt"
origin_log="$work/origin.log"
fault_log="$work/fault.log"
fault_state="$work/fault.state"
mark="$work/mark"
curl_log="$work/curl.log"
stand_in_bin="$work/bin"
stand_in="$stand_in_bin/curl"
installs_log="$work/installs.log"
record_mark="$work/record.mark"
masked_cpuinfo="$work/cpuinfo"
zsh_state="$work/zsh.state"
hidden="$work/hidden-oci-clients"
hidden_record="$hidden/moved"

# The rows whose payloads the cases of each machine serve. The origin serves these verified
# objects to the healthy installs whose callers take its seams, so its log says which source
# served each, and to the model installs, which then prepare no archive twice.
STAGED_ROWS="crane changie gotestsum mise jj bun-linux-x64 bun-linux-x64-baseline elan uv pulumi-docker pulumi-cli helm golangci-lint shellcheck actionlint conftest oras jv quint quint-evaluator temurin-jre apalache"
STAGED_ROWS_AARCH64="crane-aarch64 changie-aarch64 gotestsum-aarch64 elan-aarch64 golangci-lint-aarch64 shellcheck-aarch64 actionlint-aarch64 conftest-aarch64 oras-aarch64 jv-aarch64 quint-aarch64 quint-evaluator-aarch64 temurin-jre-aarch64 apalache"

# The OCI clients `hide-oci-clients` takes off PATH before the cold bootstrap of ORAS: ORAS
# itself, crane, which .github/actions/install-crane puts on both jobs' PATH, and regctl and
# skopeo, which a runner image may carry. That bootstrap must install ORAS through
# .github/scripts/ci-tools.sh's own curl read of the copy, so an install that reached for any
# client of a registry would find none there.
OCI_CLIENTS="oras crane regctl skopeo"

# The hosts both jobs fault, written here and in no step of .github/workflows/ci.yaml:
# github.com, where a release download starts, the two githubusercontent.com hosts it ends at,
# rather than the whole githubusercontent.com domain, and get.helm.sh, the one host that
# publishes helm's release tarball and the helm row's primary.
# Measured on 2026-11-08: a release asset redirects to release-assets.githubusercontent.com and
# a ghcr.io blob redirects to pkg-containers.githubusercontent.com, so faulting the domain takes
# the second source down with the first and the proof reads nothing (run 42484733737, where
# crane's copy answered curl exit 22 behind that fault). objects.githubusercontent.com is the
# host release downloads ended at before, and the issue's own check names it.
# get.helm.sh is faulted where get.pulumi.com is not: get.pulumi.com is the second source of the
# docker provider plugin row, and get.helm.sh is no row's second source. The ci-images job fills
# the helm copy from get.helm.sh, and that job runs no step of this rig.
# A release host that moves again is one edit here. What catches the move is the second-source
# cases of the `tool-fallback` job: each of them fails when the origin served nothing for its
# row, which is what a primary that answered after all leaves behind.
FAULT_HOSTS="github.com,release-assets.githubusercontent.com,objects.githubusercontent.com,get.helm.sh"

# The address `.github/workflows/ci.yaml#tool-fallback` job writes at every seam and every
# dead proxy that stands for a second source that cannot be reached: the CI_TOOLS_GHCR_BASE,
# CI_TOOLS_NPM_BASE and CI_TOOLS_URL_BASE of its controls, and the http_proxy and https_proxy
# of its base-pulumi control, each of them `http://127.0.0.1:1`.
# The rig holds a copy of the address the job writes, so a fetch the job meant to fail is
# recognised here whichever of those seams carried it. Where the two copies drift apart, the
# fetch keeps the pinned ladder and fails, and `ladder-report` refuses the job for it.
DEAD_ADDRESS="127.0.0.1:1"

# The window in seconds the one case that keeps the pinned ladder must measure inside.
# The pinned flags are `--retry 7 --retry-all-errors --retry-max-time 60` against a source that
# refuses at once, whose back-off is 1+2+4+8+16+32 = 63 s; job 129874475871, whose stand-in
# measured every fetch of the job, read that case at 63 s. The floor is those 63 s less the
# headroom a slow runner needs, and the ceiling is the worst the bound allows: a minute in
# which a new attempt may still start, and one last attempt of the row's own `max_time` of
# 60 s, with headroom on top.
# Job 129743677408 ran without the stand-in, so it measured no fetch at all and can say
# nothing about how long a fetch takes. Job 129874475871 did measure them: of its 36 fetches
# that kept the pinned ladder, the npm fetch of the 107 MB Bun tarball reads 0 s, the PyPI
# wheel 0 s and the package blobs 0 s or 1 s, and the only one above 1 s is the kept case at
# 63 s. A reading of about 30 s for that tarball is a step duration and no fetch: setup-bun
# measured 38 s, 40 s and 34 s in that job, and that step is the Node action and the unpack
# around the fetch.
# So the floor stands about 44 s above the largest honest fetch measured, and not about 15 s.
# A fetch that merely rode out a flap of its source reads as the warning `ladder-report` prints
# below and not as a refusal.
LADDER_FLOOR=45
LADDER_CEILING=150

# How many fetches of one run may carry CI_TOOLS_PROOF_FULL_LADDER, read by `ladder-report`
# over the log the stand-in wrote.
# That variable is set at exactly one step, `.github/workflows/ci-job-tool-fallback.yaml#CI_TOOLS_PROOF_FULL_LADDER: crane-head`, the head's install-crane step, so one install
# keeps the pinned ladder. That one install makes four fetches through the stand-in: the
# release asset behind the fault, which ci_tools__fetch_release reads
# (`.github/scripts/ci-tools.sh#ci_tools__fetch_release`), and then the pull token, the blob request to the package
# and the read of the store that request's redirect points at, which ci_tools__fetch_ghcr makes
# one after the other (`.github/scripts/ci-tools.sh#ci_tools__fetch_ghcr`). ghcr.io answers a blob's GET
# with a 307 to pkg-containers.githubusercontent.com (measured 2026-11-17), and a request that
# carries the bearer follows no redirect, so that store is read in a curl call of its own.
# Merge_group run 42975857631, job 130374882879 (`tool-fallback`, success, head 9300f28b1c), read
# three, as records 18 to 20 of its listing at 63 s, 0 s and 1 s, when the blob request still
# followed that redirect inside its own call.
# A retry adds no record, because ci_tools_curl is one curl process with `--retry 7` and the
# stand-in writes one line for each time it is called; a redirect ci_tools_curl follows is
# followed inside that same process, so it adds none either. Of the six second-source words only
# `ghcr-mirror` costs more than one request, so another second source for that row can only
# lower this count, and a primary that answers after all lowers it to one.
# What moves this number is a change in this tree: a ghcr path that reads a manifest before it
# asks for the blob, or a second attempt inside ci_tools_fetch. The ladder-report step prints
# the count it read beside this bound, so the reading that moves it is in the log of the job
# that holds it.
# This line is not the only place the number stands: .github/scripts/ci-tools-proof.test.sh
# writes it in the text of every case that reads the count and builds its fixture on a kept
# case of four records, so a bound moved here alone reddens that file, which is the reading
# that asks for the measurement.
LADDER_RECORDS=4

# RFC 2606's reserved suffix, which `probe` hangs on the faulted host to make its control.
# Nobody owns a name under it and no resolver answers for one, so only the proxy can answer a
# request for it, and a request made around the proxy reads as nothing at all.
RESERVED_SUFFIX=".invalid"

# The bound in seconds each of the probe's two requests gets.
# Both answers are the proxy's own and immediate, so this is spent only where nothing answers at
# all, which is the reading the probe refuses the job for.
PROBE_BOUND=15

# The seconds no timed install may reach, read by `report` over the mark `corrupt` wrote. The
# installs whose controls accept a failure are timed; required-success installs are not.
# The two single-source checksum controls use the same bound in source-fault-stop.
# Every install of a case carries `continue-on-error: true` and `timeout-minutes: 11`, and a
# step the runner ends at that bound leaves `outcome=failure` behind it, which is the outcome
# `report` holds a case to, so a hung install would otherwise pass as a refusal.
# A step held to its bound takes about 660 to 672 s. The longest single install measured over
# 2422 executions between 2026-11-09T19:38Z and 2026-11-10T10:51Z, before the ladders stopped
# sleeping (dispatch://INFRA-2621), is 326 s (`install-jj` on slow runs), so this leaves 274 s
# over the slowest healthy install there has been and at least 60 s under the fastest a held
# step can be, and it reads no ladder's length. Since the ladders stopped sleeping, the slowest
# timed install is far shorter: 42 s, the Bun second-source case, in job 130289341628. The timed
# installs of install-jj that meet the fault with no mise in place (base-jj and jj-second-source)
# carry more since mise comes through .github/actions/install-mise: jdx/mise-action's own six
# attempts at github.com, whose back-off between them is at most 2 + 4 + 8 + 16 + 30 = 60 s
# (`download-retry.ts` at the action's pin) and which no stand-in shortens, since the action's
# curl carries no `--retry` for the stand-in's bound to cut, so each is about a minute and a half
# at most, well under this bound. The installs of install-mise's tools find mise in place and
# meet only mise's own attempts at a release asset, about 8 s a tool behind a refused connection
# (measured at mise 2026.12.4 in a gVisor issue pod: three attempts at the asset and three at the
# lock's `url_api`, which install-mise sends to a closed port).
# It is the one wall-clock bound `report` and the control steps judge an install by, and this
# line is the one place it is written. Two other bounds are not it: `timeout-minutes: 11`, which
# the runner enforces on the step rather than reading after it, and `PROBE_BOUND` above, which
# bounds the probe's two requests. The fifteen nowhere installs use the same seconds.
# Their two control steps read the bound through the
# `install-bound` verb rather than writing a second number that nothing keeps equal to this one.
INSTALL_BOUND=600

# The one mapping of this rig from an entry of the manifest to the callers that install it, for
# every entry whose callers neither the manifest nor mise.lock names ("THE INVENTORY AND THE
# INSTALL RECORD" above). One line per entry: the entry, its machines and its callers.
# A row's entry is its name less an `-aarch64` suffix, so `bun-linux` is the bun-linux-aarch64
# row's. `named` machines are each row's own, read off that suffix; a list is every machine the
# callers install the one row on, which is Apalache's: the one archive of a Java program, which
# install-model-tools installs with Java on both machines. A declined entry is
# `no_second_source:<name>`, and the machine of its asset is written here.
# It holds no version and no digest, which the manifest alone writes, and a caller it names must
# be a path of this tree, which `inventory` refuses otherwise.
CONSUMERS="
crane                      named          .github/actions/install-crane
changie                    named          .github/actions/install-changie
gotestsum                  named          .github/actions/install-gotestsum
mise                       named          .github/actions/install-mise
jj                         named          .github/actions/install-jj
bun-linux-x64              named          .github/actions/setup-bun
bun-linux-x64-baseline     named          .github/actions/setup-bun
bun-linux                  named          .github/actions/setup-bun
elan                       named          .github/actions/install-elan
conftest                   named          .github/actions/install-model-tools .github/actions/install-model-tools:java
quint                      named          .github/actions/install-model-tools .github/actions/install-model-tools:java
quint-evaluator            named          .github/actions/install-model-tools .github/actions/install-model-tools:java
temurin-jre                named          .github/actions/install-model-tools:java
apalache                   x86_64,aarch64 .github/actions/install-model-tools:java
uv                         named          .github/actions/install-uv
pulumi-docker              named          .github/actions/install-docker-plugin
pulumi-cli                 named          .github/actions/install-pulumi
helm                       named          .github/actions/install-helm
no_second_source:gitleaks  x86_64         .github/scripts/release-push.sh
no_second_source:omp       x86_64         .github/actions/install-omp
"

# shellcheck source=.github/scripts/ci-tools.sh
. "$root/.github/scripts/ci-tools.sh"

die() {
  echo "::error::ci-tools-proof: $*" >&2
  exit 1
}

note() {
  printf 'ci-tools-proof: %s\n' "$*"
}

# wait_for_file <file> <what it is>: the port file a server writes by rename, waited for rather
# than raced. Thirty seconds, in tenths, which is longer than either server takes to bind.
wait_for_file() {
  local file=$1 what=$2 waited=0
  while [ ! -s "$file" ]; do
    sleep 0.1
    waited=$((waited + 1))
    [ "$waited" -lt 300 ] || die "$what reported no port in 30 s"
  done
}

# ---------------------------------------------------------------- origin-start

# write_origin: the origin program, in the directory the whole rig writes to.
# It reads .github/ci-tools.yaml once, at startup, to learn which row each route is about: the
# manifest cannot change while the job runs, and the one thing that does change between cases —
# which rows are served corrupted — is the control file, read on every request.
write_origin() {
  cat > "$work/origin.py" <<'PY'
"""The four sources .github/scripts/ci-tools.sh reads, served from one local origin.

Routes, each the one a seam of that helper reaches:

  GET /github/<any path>/<file>                  the payload of that file name
  GET /ghcr/token?service=...&scope=...          {"token":"proof"}
  GET /ghcr/v2/<path>/blobs/sha256:<digest>      the payload of the row that digest pins
  GET /npm/<package>/-/<file>.tgz                the payload of that file name
  GET /url/<the path of the row's own address>   the payload of that file name
  HEAD of any of those paths                     the headers of that answer, and no body

Every request is decided by the control file, read again each time: a row named in it is served
with one byte changed, and a row not named in it is served whole. Each request is logged
with the row it belongs to and whether it was corrupted.
"""

import http.server
import json
import os
import re
import socketserver
import struct
import sys
import zipfile
from pathlib import Path

import yaml

manifest, payload, control, logfile, portfile = (Path(argument) for argument in sys.argv[1:6])

document = yaml.safe_load(manifest.read_text()) or {}
ROWS = document.get("tools") or []
GHCR_BLOB = re.compile(r"^/ghcr/v2/(?P<path>.+)/blobs/sha256:(?P<digest>[0-9a-f]{64})$")
NPM_TARBALL = re.compile(r"^/npm/(?P<package>.+)/-/(?P<file>[^/]+\.tgz)$")
# The size of one read of a payload, which is the size of one write to the socket.
CHUNK = 64 * 1024


# The source words each route is reached by, which is what decides the row a request is about:
# the seam a case sets points the helper here, and the word the row writes on that side says
# which of its two addresses it then asks for.
# This program is started with the manifest and nothing else, so these two sets are its own
# and not the shell's `route_of`. The places of this tree that decide a source word are listed
# at ci_tools__source_fetch in .github/scripts/ci-tools.sh, these two sets among them, and a
# new word moves all of them together.
GITHUB_WORDS = {"github-release"}
URL_WORDS = {"pypi", "pulumi-releases", "helm-releases"}


def base_name(url):
    """The file name at the end of that address, and "" where the row wrote no address."""
    return str(url or "").rsplit("/", 1)[-1]


def served_names(row, words):
    """The names this row's bytes are served under at the addresses written in one of those
    words: its `primary` where `primary_source` is one of them, and its `second_url` where
    `second_source` is.
    Both sides are read, because a word is no longer a side: `github-release` is the pulumi-cli
    row's second source, and the two pulumi rows write one file name at both of their
    addresses, which is one name on two routes."""
    names = set()
    if row.get("primary_source") in words:
        names.add(base_name(row.get("primary")))
    if row.get("second_source") in words:
        names.add(base_name(row.get("second_url")))
    return names - {""}


def github_names(row):
    """The names the /github/ route serves this row under, which is the CI_TOOLS_GITHUB_BASE
    seam's: whichever of its two addresses is written `github-release`, and its `mirror_from`,
    the address .github/scripts/mirror-ci-tools.sh fills a ghcr-mirror row's copy from. That is
    a release asset for every row but helm, whose `mirror_from` is its primary at get.helm.sh:
    the helper reads that address as written and not through this seam, so no helm case asks
    this route for it."""
    return served_names(row, GITHUB_WORDS) | ({base_name(row.get("mirror_from"))} - {""})


def url_names(row):
    """The names the /url/ route serves this row under, which is the CI_TOOLS_URL_BASE seam's:
    whichever of its two addresses is written `pypi`, `pulumi-releases` or `helm-releases`. That
    seam keeps a URL's path and replaces its scheme and host, so what arrives here is the file
    name at the end of that path."""
    return served_names(row, URL_WORDS)


def resolve(path):
    """The row this request is about and the payload file it is served from, or (None, None)."""
    for prefix, names_of in (("/github/", github_names), ("/url/", url_names)):
        if path.startswith(prefix):
            name = path.split("?", 1)[0].rsplit("/", 1)[-1]
            for row in ROWS:
                if name in names_of(row):
                    return row, name
            return None, None
    blob = GHCR_BLOB.match(path.split("?", 1)[0])
    if blob:
        for row in ROWS:
            if row.get("digest") == blob.group("digest"):
                return row, "sha256:" + blob.group("digest")
        return None, None
    tarball = NPM_TARBALL.match(path.split("?", 1)[0])
    if tarball:
        for row in ROWS:
            if row.get("npm_package") == tarball.group("package"):
                return row, tarball.group("file")
    return None, None


def corrupted_rows():
    """The rows this request must serve with one byte changed, read again for every
    request: one origin serves every case of the job, and a case says what it wants here."""
    if not control.exists():
        return set()
    return set(control.read_text().split())


def member_data_end(file, member):
    """Where that member's own stored bytes end inside that zip, or None where the archive
    holds no such member. The local header is read for its two length fields, because the extra
    field a writer puts there is not the one the central directory carries.
    The archive is read from the open file rather than from a body in memory, because a payload
    is never held whole here."""
    try:
        with zipfile.ZipFile(file) as held:
            info = held.getinfo(member)
        file.seek(info.header_offset)
        head = file.read(30)
        name_length, extra_length = struct.unpack("<HH", head[26:30])
        return info.header_offset + 30 + name_length + extra_length + info.compress_size
    except (KeyError, OSError, struct.error, zipfile.BadZipFile):
        return None


def corrupted_offset(row, name, file, size):
    """The one byte a corrupted case changes, as an offset into the payload file: the smallest
    edit that moves the sha256 of what the reader of these bytes is held to, and None for a file
    of no bytes, which has no byte to change.
    For most names it is the last byte of the file, which is what the row's digest is of, and
    for a gzipped tarball it is part of the framing `tar -xO` reads, so the member read refuses
    it before any digest does.
    A zip is the exception, measured on 2026-11-09 against this rig's own wheel: its last byte
    is inside the end-of-directory record, which a reader taking a member out never looks at,
    so a wheel changed there hands the pinned binary back whole and the case installs it. The
    byte changed is the last one of the member's own stored data instead, which is what the
    row's `digest` answers for, and the helper's `unzip -p` then refuses the member, because the
    CRC the archive carries for it no longer matches what it holds, and the helper removes the
    bytes unzip wrote before it refused.
    """
    if size == 0:
        return None
    if name.endswith((".whl", ".zip")):
        end = member_data_end(file, str(row.get("second_member") or ""))
        if end is not None:
            return end - 1
    return size - 1


class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path.startswith("/ghcr/token"):
            self.answer(200, json.dumps({"token": "proof"}).encode() + b"\n", "-", "no")
            return
        row, name = resolve(self.path)
        if row is None:
            self.answer(404, b"ci-tools-proof: no row of the manifest is served at this path\n", "-", "no")
            return
        file = payload / name
        if not file.is_file():
            self.answer(404, b"ci-tools-proof: the rig staged no payload for this row\n", row["name"], "no")
            return
        corrupt = row["name"] in corrupted_rows()
        with open(file, "rb") as handle:
            size = os.fstat(handle.fileno()).st_size
            flip = corrupted_offset(row, name, handle, size) if corrupt else None
            handle.seek(0)
            self.serve(handle, size, flip, row["name"], "yes" if corrupt else "no")

    def do_HEAD(self):
        """The headers a GET of this path answers with, and no body. mise asks a release asset
        with a HEAD before its GET, as it asks github.com, and a HEAD it gets no 200 for sends
        it to the lock's `url_api` on api.github.com first (measured at mise 2026.12.4), so an
        origin that refused it would put the mise-installed rows' cases on a path the real host
        never sends them down. No byte is served, so the line says so, and `report` reads a
        source as having served only from a GET."""
        row, name = resolve(self.path)
        file = payload / name if row is not None else None
        if file is None or not file.is_file():
            self.log_served(404, 0, row["name"] if row is not None else "-", "no")
            self.send_headers(404, 0)
            return
        self.log_served(200, 0, row["name"], "no")
        self.send_headers(200, file.stat().st_size)

    def answer(self, status, body, row, corrupt):
        """One of the small answers this program holds in memory: the ghcr token and the two
        refusals."""
        self.log_served(status, len(body), row, corrupt)
        self.send_headers(status, len(body))
        self.wfile.write(body)

    def serve(self, file, size, flip, row, corrupt):
        """That payload, copied from the file to the socket a chunk at a time and never held
        whole, with the one byte a corrupted case changes flipped in the chunk that carries it.
        It is read this way because the largest payload this manifest pins is 119816773 bytes:
        one request for it held those bytes twice, the body read whole and the corrupting
        path's copy of it, while the fault proxy in front of this origin relays 64 KiB at a
        time."""
        self.log_served(200, size, row, corrupt)
        self.send_headers(200, size)
        sent = 0
        while sent < size:
            chunk = file.read(min(CHUNK, size - sent))
            if not chunk:
                break
            if flip is not None and sent <= flip < sent + len(chunk):
                chunk = bytearray(chunk)
                chunk[flip - sent] ^= 0x01
            self.wfile.write(chunk)
            sent += len(chunk)

    def log_served(self, status, count, row, corrupt):
        with open(logfile, "a") as log:
            log.write(f"{self.command} {self.path} row={row} corrupt={corrupt} status={status} bytes={count}\n")

    def send_headers(self, status, count):
        self.send_response(status)
        self.send_header("Content-Length", str(count))
        self.send_header("Content-Type", "application/octet-stream")
        self.end_headers()

    def log_message(self, *args):
        """The log above is the one this rig reads, one line per request and in its own words."""


class Origin(socketserver.ThreadingTCPServer):
    allow_reuse_address = True
    daemon_threads = True


with Origin(("127.0.0.1", 0), Handler) as server:
    port = server.server_address[1]
    temporary = f"{portfile}.{os.getpid()}.tmp"
    with open(temporary, "w") as handle:
        handle.write(f"{port}\n")
    os.replace(temporary, portfile)
    server.serve_forever()
PY
}

origin_start() {
  [ "$#" -eq 0 ] || die "origin-start takes no argument, and this call gave $#"
  mkdir -p "$payload"
  : > "$control"
  printf 'origin=0\nfault=0\n' > "$record_mark"
  write_origin
  local port_file="$work/origin.port"
  rm -f "$port_file"
  python3 "$work/origin.py" "$root/.github/ci-tools.yaml" "$payload" "$control" "$origin_log" "$port_file" \
    > "$work/origin.stderr" 2>&1 &
  wait_for_file "$port_file" "the origin"
  local base
  base="http://127.0.0.1:$(cat "$port_file")"
  if [ -n "${GITHUB_OUTPUT:-}" ]; then
    {
      echo "github=$base/github"
      echo "ghcr=$base/ghcr"
      echo "npm=$base/npm"
      echo "url=$base/url"
    } >> "$GITHUB_OUTPUT"
  fi
  note "the origin serves $base/github, $base/ghcr, $base/npm and $base/url, and logs to $origin_log"
}

# payload_names <row>: every file name the origin serves this row's bytes under, one per line.
# A row writes a source word on each of its two sides, and the word says where those bytes are
# served and so under what name: a release asset and a service's own address under the file name
# at the end of that address, a ghcr blob under the digest its URL names, and an npm package
# under the tarball name the registry serves it as.
# The second source's word is read here and the primary's is not, because a row's `primary` is
# one URL whichever of the words it is written in, and the name is the end of it either way.
payload_names() {
  local row=$1 primary second route mirror_from package version second_url
  primary=$(ci_tools_field "$row" primary)
  # The word and the refusal of one no fetch of that side answers to are both the helper's:
  # ci_tools_source_name reads the row's `second_source` through the same list the fetch reads
  # it through and refuses it in its own `::error::ci-tools:` line, which names the six. The
  # refusal is made here rather than inside the pipeline below, where an exit would end a
  # subshell alone, and `stage` reads these names into a variable for the same reason.
  second=$(ci_tools_source_name "$row" second) ||
    die "$row: the helper reads no second source for this row, so the origin cannot serve one"
  # Which fields the names come from is a property of the route and not of the word, and
  # route_of below answers that for this shell: /github/ and /url/ alike mean the address the
  # row writes out in `second_url`.
  route=$(route_of "$second" "payload_names")
  {
    [ -z "$primary" ] || printf '%s\n' "${primary##*/}"
    case $route in
      /ghcr/)
        mirror_from=$(ci_tools_field "$row" mirror_from)
        [ -z "$mirror_from" ] || printf '%s\n' "${mirror_from##*/}"
        printf 'sha256:%s\n' "$(ci_tools_digest "$row")"
        ;;
      /npm/)
        package=$(ci_tools_field "$row" npm_package)
        version=$(ci_tools_field "$row" version)
        printf '%s-%s.tgz\n' "${package##*/}" "$version"
        ;;
      *)
        second_url=$(ci_tools_field "$row" second_url)
        [ -z "$second_url" ] || printf '%s\n' "${second_url##*/}"
        ;;
    esac
    # A row whose `primary` is its `mirror_from`, and a row whose two addresses end in one file
    # name — the two pulumi rows, which Pulumi serves byte for byte at both — names one file
    # twice, and the origin serves one file: the name is printed once, in the order the names
    # were written.
  } | awk '!seen[$0]++'
}

describe() {
  local file=$1 size read_back
  size=$(wc -c < "$file")
  read_back=$(sha256sum -- "$file")
  printf '  %s: %s bytes, sha256 %s\n' "${file##*/}" "$size" "${read_back%% *}"
}

# pack_npm <row> <binary> <tarball>: the binary as the npm registry serves it, a gzipped tar whose
# one member is the row's `npm_member`, so the helper's own `tar -xO` of it reads the same bytes
# it reads from the registry.
# The member is a hard link and the compression is gzip's fastest level: both files are under
# this rig's own directory, and the tarball is served over 127.0.0.1 to a reader that takes any
# level. Measured here on the 107 MB Bun binary: 0.3 s to copy it and 9.6 s to compress it at
# the default level, against 4.4 s at -1, all of it on the proof job's critical path.
pack_npm() {
  local row=$1 binary=$2 tarball=$3 member staging
  member=$(ci_tools_field "$row" npm_member)
  staging="$work/pack-$row"
  rm -rf "$staging"
  mkdir -p "$staging/$(dirname "$member")"
  ln -- "$binary" "$staging/$member"
  tar --use-compress-program='gzip -1' -cf "$tarball" -C "$staging" "$member"
  rm -rf "$staging"
}

# pack_zip <row> <binary> <archive>: the binary as PyPI serves it, a zip whose one member is the
# row's `second_member`, so the helper's own `unzip -p` of it takes out the same bytes it takes
# out of the wheel. python3's zipfile writes it, since a runner need have no zip command.
# The member is stored rather than deflated, for the reason pack_npm compresses at gzip's
# fastest level: the archive is served over 127.0.0.1 to a reader that takes either, and the
# seconds are on the proof job's critical path.
pack_zip() {
  local row=$1 binary=$2 archive=$3 member
  member=$(ci_tools_field "$row" second_member)
  rm -f -- "$archive"
  PYTHONDONTWRITEBYTECODE=1 python3 -c '
import sys
import zipfile

archive, member, binary = sys.argv[1:4]
with zipfile.ZipFile(archive, "w", zipfile.ZIP_STORED) as held:
    held.write(binary, member)
' "$archive" "$member" "$binary"
}

# packed_back <row> <archive> <member> <what that archive is called>: the round trip of what
# this rig packed — that member taken back out and held to the row's own pinned digest. The
# origin serves this archive and an install reads the member out of it, so a pack that does
# not give the pinned bytes back is this rig's own defect and must not read as the install's,
# which is why it dies rather than returning.
# The member comes out with the helper's own ci_tools_extract, the one place this repository
# takes a member out of an archive, and the archive's own path stands in for the address it
# would have come from: ci_tools_extract reads the shape off that name, and the names this rig
# packs under are the names the origin serves, so a `.tgz` goes to `tar -xO` and a `.whl` to
# `unzip -p` exactly as an install's would.
# What comes out is held to the row's digest with ci_tools_verify, as stage_member below holds
# the member it takes out: that is the row-digest check every install of a fetched source makes,
# so this rig writes no second reading of what a match is.
packed_back() {
  local row=$1 archive=$2 member=$3 what=$4 back report status=0
  back="$work/round-trip-$row"
  rm -f -- "$back"
  report=$(ci_tools_extract "$archive" "$member" "$back" "$archive") || status=$?
  [ "$status" -eq 0 ] || die "$row: the $what this rig packed did not give $member back: $report"
  # The label is this rig, because this rig packed the archive the member came out of. No
  # service served these bytes, so naming one — the row's own second source, say — would put
  # a service that served nothing into the line, and a mismatch would read as that service
  # serving bytes this row does not pin.
  ci_tools_verify "$row" "$back" "the $what this rig packed" || status=$?
  rm -f -- "$back"
  [ "$status" -eq 0 ] ||
    die "$row: the $what this rig packed does not give the bytes this row pins back"
}

# stage_member <row> <archive> <member> <file>: the row's own pinned bytes out of the archive
# its primary served, which ci_tools_fetch_primary has already staged and held to the row's
# `primary_digest`.
# The member is taken out with the helper's own ci_tools_extract, so this rig reads an archive
# the one way an install does, and it is held to the row's `digest` with ci_tools_verify, which
# is the check ci_tools_fetch makes of the member it fetches.
# Prints what happened and returns non-zero where either refuses, so `stage` appends the row to
# its failures and goes on.
stage_member() {
  local row=$1 archive=$2 member=$3 file=$4 report status=0
  report=$(ci_tools_extract "$archive" "$member" "$file" "$(ci_tools_field "$row" primary)") || status=$?
  if [ "$status" -ne 0 ]; then
    echo "::error::ci-tools-proof: $row: $report" >&2
    return 1
  fi
  ci_tools_verify "$row" "$file" "$(ci_tools_source_name "$row" primary)"
}

stage() {
  [ "$#" -eq 0 ] || die "stage takes no argument, and this call gave $#"
  mkdir -p "$payload"
  local row file name names member primary_name failures="" rows
  case $(uname -m) in
    x86_64) rows=$STAGED_ROWS ;;
    aarch64) rows=$STAGED_ROWS_AARCH64 ;;
    *) die "stage: no payload inventory for $(uname -m)" ;;
  esac
  for row in $rows; do
    note "staging $row"
    primary_name=$(ci_tools_field "$row" primary)
    primary_name=${primary_name##*/}
    member=$(ci_tools_field "$row" primary_member)
    # Every name the origin serves this row under, read before the loop below rather than from
    # a process substitution feeding it: a `die` inside that subshell ends the subshell alone,
    # and this script would stage nothing for the row and walk on. Read into a variable, the
    # refusal is this script's own exit under its `set -euo pipefail`.
    names=$(payload_names "$row")
    file="$work/staged-$row"
    rm -f "$file"
    if [ -n "$member" ]; then
      # The bytes the PRIMARY URL serves, staged under the name that URL ends in and held to
      # the row's `primary_digest`, and the row's own pinned bytes taken out of that staged
      # archive: one download for the two files, and a case whose primary meets the origin
      # reads exactly these bytes. Fetching the row's bytes with ci_tools_fetch and then the
      # archive with ci_tools_fetch_primary downloaded uv's 16682639-byte archive twice, and
      # uv is the one row that names a `primary_member`.
      # Both digests are still read: ci_tools_fetch_primary holds the archive to
      # `primary_digest` before it places it, and stage_member holds the member to the row's
      # own `digest`.
      ci_tools_fetch_primary "$row" "$payload/$primary_name" &&
        stage_member "$row" "$payload/$primary_name" "$member" "$file" ||
        {
          failures="$failures $row"
          continue
        }
    else
      ci_tools_fetch "$row" "$file" || {
        failures="$failures $row"
        continue
      }
    fi
    while read -r name; do
      # The primary's own name is the archive staged above, which no destination of
      # ci_tools_fetch ever holds and which this loop therefore neither fetches nor packs.
      if [ -z "$member" ] || [ "$name" != "$primary_name" ]; then
        case $name in
          *.tgz)
            if [ "$(ci_tools_field "$row" second_source)" = npm ]; then
              pack_npm "$row" "$file" "$payload/$name"
              packed_back "$row" "$payload/$name" "$(ci_tools_field "$row" npm_member)" tarball
            else
              cp -fl -- "$file" "$payload/$name"
            fi
            ;;
          *.whl | *.zip)
            pack_zip "$row" "$file" "$payload/$name"
            packed_back "$row" "$payload/$name" "$(ci_tools_field "$row" second_member)" wheel
            ;;
          # A hard link and not a copy, for pack_npm's reason: both files are under this rig's
          # own directory and no payload file is ever written to, so the staged file and every
          # name the origin serves it under are one set of bytes — the CLI's 119816773 and the
          # plugin's 24184600 among them — rather than a copy each.
          *) cp -fl -- "$file" "$payload/$name" ;;
        esac
      fi
      describe "$payload/$name"
    done <<<"$names"
    rm -f "$file"
  done
  [ -z "$failures" ] ||
    die "no correct bytes for$failures, so the origin cannot stand in for their source; the copy of every ghcr-mirror row is filled by .github/scripts/mirror-ci-tools.sh in the ci-images job this job needs"
  note "the payload the origin serves is $payload"
}

# ---------------------------------------------------------------- shorten-ladder

# write_stand_in <the real curl>: the stand-in curl, in the directory the whole rig writes to.
# The real curl is resolved by the caller and written in here as an absolute path, because the
# stand-in is first on PATH and a `command -v curl` of its own would find itself.
# The four values this rig decides are written in at the top of it for the same reason: the
# stand-in takes the hosts and the address from this one file, and nobody writes a second copy
# of them by hand.
# The four values go through `%q`, so each reads back as the one word it is, whatever it holds;
# written between double quotes instead, a value carrying a dollar or a backtick would be
# expanded each time the stand-in runs. Both heredocs are quoted, so the body is plain shell
# with no escape in it.
write_stand_in() {
  local real_curl=$1
  {
    cat <<'SH'
#!/usr/bin/env bash
# Written by the shorten-ladder verb of .github/scripts/ci-tools-proof.sh, which states what
# this claims and what it leaves untouched.
# It is deliberately not the two-line stand-in .github/scripts/ci-tools.test.sh and
# .github/scripts/mirror-ci-tools.test.sh each write. Those two shorten every fetch, because no
# case of theirs needs a real ladder. This one shortens only a fetch the job arranged to fail,
# so that the pinned ladder still rides out a flap of npm, PyPI, get.pulumi.com or the local
# origin, each of which this job reaches through the fault proxy and none of which it faults.
#
# errexit is left off on purpose: this script must write its line and then exit with the status
# the real curl exited with, whatever that status is.
set -uo pipefail

SH
    printf '%s=%q\n' \
      real_curl "$real_curl" \
      curl_log "$curl_log" \
      fault_hosts "$FAULT_HOSTS" \
      dead_address "$DEAD_ADDRESS"
    cat <<'SH'

# The request is the first argument that starts with http:// or https://, and its authority is
# the text up to the first /, ? or #, with any user@ before that removed.
# Of the arguments, only the host of that URL reaches the log: never its path, query, fragment
# or user, and no other argument. Anonymous ghcr token requests carry no credential.
# .github/scripts/ci-tools.sh hands curl a blob's Authorization header on standard input
# (`-H @-`), which this helper leaves to the real curl.
url=""
for argument in "$@"; do
  case $argument in
    http://* | https://*)
      url=$argument
      break
      ;;
  esac
done
authority=${url#*://}
authority=${authority%%[/?#]*}
authority=${authority##*@}
# A bracketed IPv6 literal carries colons inside its brackets, so a cut at the first colon
# would leave `[` alone in the host field. The first arm keeps such a literal whole, with its
# brackets, and drops the port after it.
case $authority in
  "["*"]"*) host=${authority%%]*}] ;;
  *) host=${authority%%:*} ;;
esac
# An authority that is only a port, as in http://:443/ or http://u@:80/, leaves the host
# empty, and the ladder-report verb refuses a line that holds an empty host=, so an empty host
# is written as none.
[ -n "$host" ] || host=none

# faulted <host>: the fault proxy's own rule for a host it holds, which is exact or dot-suffix
# (`.github/scripts/ci-fault-proxy.py#faults` holds that same rule): github.com holds
# github.com and x.github.com, and it does not hold github.com.invalid, the reserved control
# name the probe verb asks for.
faulted() {
  local host=${1,,} held
  local IFS=,
  for held in $fault_hosts; do
    case $host in
      "$held" | *".$held") return 0 ;;
    esac
  done
  return 1
}

# dead_proxy: whether a proxy variable carries this request to the dead address, which is the
# shape the base-pulumi control of the job writes where the others write a seam.
dead_proxy() {
  local value
  for value in "${http_proxy:-}" "${https_proxy:-}" "${HTTP_PROXY:-}" "${HTTPS_PROXY:-}"; do
    value=${value%/}
    [ "${value#*://}" != "$dead_address" ] || return 0
  done
  return 1
}

# CI_TOOLS_PROOF_FULL_LADDER is the way back to the pinned ladder, and the one case that
# measures that ladder is the case that sets it.
decision=full
if [ -z "${CI_TOOLS_PROOF_FULL_LADDER:-}" ] &&
  { faulted "$host" || [ "$authority" = "$dead_address" ] || dead_proxy; }; then
  decision=shortened
fi

started=$(printf '%(%s)T' -1)
status=0
if [ "$decision" = shortened ]; then
  # curl reads the last word on --retry-max-time, so this bound wins over the helper's own
  # --retry-max-time 60. It is appended after the arguments and changes nothing else of them.
  "$real_curl" "$@" --retry-max-time 1 || status=$?
else
  "$real_curl" "$@" || status=$?
fi
ended=$(printf '%(%s)T' -1)
# Both of those times are readings of the wall clock. A clock stepped back during the fetch
# would make this difference negative, and the ladder-report verb refuses a line that holds a
# negative seconds=, so the difference is held at zero or above here.
elapsed=$((ended - started))
[ "$elapsed" -ge 0 ] || elapsed=0

# The one line per fetch the ladder-report verb reads, and the whole of what this script writes
# of its own: curl's stdout and stderr pass through untouched, because the probe verb parses
# what curl printed.
printf 'seconds=%s decision=%s host=%s exit=%s full-ladder=%s\n' \
  "$elapsed" "$decision" "$host" "$status" \
  "${CI_TOOLS_PROOF_FULL_LADDER:-none}" >> "$curl_log"
exit "$status"
SH
  } > "$stand_in"
  chmod 0755 "$stand_in"
}

shorten_ladder() {
  [ "$#" -eq 0 ] || die "shorten-ladder takes no argument, and this call gave $#"
  local real_curl version search
  # The real curl is resolved with this rig's own directory taken off PATH, and written into
  # the stand-in as an absolute path. A second run of this verb — a job that runs it again, or
  # a shell that already has that directory on PATH — would otherwise find the stand-in the
  # first run left there and write a script that runs itself until the shell gives up.
  search=":$PATH:"
  search=${search//":$stand_in_bin:"/:}
  search=${search#:}
  search=${search%:}
  real_curl=$(PATH="$search" command -v curl) ||
    die "shorten-ladder: no curl is on this job's PATH, so there is none for the stand-in to run"
  mkdir -p "$stand_in_bin"
  : > "$curl_log"
  write_stand_in "$real_curl"
  # Off a runner there is no $GITHUB_PATH, and the line is printed and written nowhere, which
  # is what fault_env does with the proxy variables.
  [ -z "${GITHUB_PATH:-}" ] || printf '%s\n' "$stand_in_bin" >> "$GITHUB_PATH"
  version=$("$real_curl" --version)
  note "the stand-in curl every step after this one runs, which shortens only a fetch this job arranged to fail"
  printf '  %s\n' "$stand_in"
  note "the line it adds to this job's PATH:"
  printf '  %s\n' "$stand_in_bin"
  echo "  the curl it runs is $real_curl: ${version%%$'\n'*}"
  echo "  what it measures goes to $curl_log, which the ladder-report verb reads"
}

# fault_env <proxy>: every variable a client reads before it decides where to send a request,
# written to $GITHUB_ENV and printed as it was written.
# The four spellings are the whole of what a client reads, and the two bypass lists are emptied
# with a proxy set because either one holding a star sends every host past it. A cleared proxy
# leaves those two alone: with nothing to go around, nothing reads them.
# It goes through $GITHUB_ENV rather than a step `env:` map because GitHub refuses a map that
# holds two spellings of one name, and the workflow would then not start at all.
# Off a runner there is no $GITHUB_ENV, and the lines are printed and written nowhere.
fault_env() {
  local proxy=$1 line
  local -a lines=(
    "http_proxy=$proxy" "https_proxy=$proxy" "HTTP_PROXY=$proxy" "HTTPS_PROXY=$proxy"
  )
  [ -z "$proxy" ] || lines+=("no_proxy=" "NO_PROXY=")
  for line in "${lines[@]}"; do
    [ -z "${GITHUB_ENV:-}" ] || printf '%s\n' "$line" >> "$GITHUB_ENV"
    printf '  %s\n' "$line"
  done
}

# start_fault: the proxy over FAULT_HOSTS, and every variable that routes this job's later steps
# through it. The address it bound goes to the fault state file, the one thing the verbs after it
# need of it: `probe` makes its two requests through that proxy and `installed-bun
# --expect-refused` reads the log of the same one.
start_fault() {
  [ "$#" -eq 0 ] || die "start-fault takes no argument, and this call gave $#"
  mkdir -p "$work"
  local port_file="$work/fault.port"
  rm -f "$port_file" "$fault_log"
  : > "$fault_log"
  python3 "$root/.github/scripts/ci-fault-proxy.py" --mode fail --hosts "$FAULT_HOSTS" \
    --port 0 --port-file "$port_file" > "$fault_log" 2>&1 &
  wait_for_file "$port_file" "the fault proxy"
  local proxy
  proxy="http://127.0.0.1:$(cat "$port_file")"
  echo "proxy=$proxy" > "$fault_state"
  note "the fault proxy is $proxy, answering HTTP 504 for $FAULT_HOSTS and passing every other host on"
  note "every later step of this job goes through it:"
  fault_env "$proxy"
}

# stop_fault: the four proxy variables emptied, which is where a job stops going through the
# fault. The proxy process itself ends with the job; what must end before that is every later
# step reading it, since the ci-ok-report step each job ends with can call GitHub's API with gh and a
# proxy about to go would carry those calls.
stop_fault() {
  [ "$#" -eq 0 ] || die "stop-fault takes no argument, and this call gave $#"
  note "no later step of this job goes through the fault proxy:"
  fault_env ""
}

# through_proxy <url>: one request made the way an install makes its own, over https and with
# the proxy variables and nothing else, printed as `<status> <seconds>`.
# The status is the proxy's own answer, read from whichever field of curl carries it: a refused
# CONNECT leaves `%{http_code}` at 000 and puts the proxy's status in `%{http_connect}`
# (measured with curl 8.14.1: `--proxy <this proxy> https://github.com/` reads http_code 000 and
# http_connect 504), while a plain request carries it in `%{http_code}`.
# A request nothing answered at all reads 000 in both, which is the reading that says it never
# reached the proxy.
# Its failure is the reading rather than a fault of this script, so curl's own exit status is
# consumed here.
through_proxy() {
  local url=$1 proxy reading code connect seconds
  proxy=$(sed -n 's/^proxy=//p' "$fault_state")
  reading=$(http_proxy="$proxy" https_proxy="$proxy" HTTP_PROXY="$proxy" HTTPS_PROXY="$proxy" \
    no_proxy="" NO_PROXY="" curl -sS --max-time "$PROBE_BOUND" \
    -o /dev/null -w '%{http_code} %{http_connect} %{time_total}' "$url" 2>/dev/null || true)
  reading=${reading:-000 000 0}
  read -r code connect seconds <<<"$reading"
  [ "$code" != 000 ] || code=$connect
  printf '%s %s\n' "${code:-000}" "${seconds:-0}"
}

# proxy_line_after <line count>: the line the proxy wrote for the request just made, or nothing
# where it wrote none.
# The line lands a moment after the answer it belongs to, so it is waited for rather than missed;
# a request that never reached the proxy leaves none however long this waits.
proxy_line_after() {
  local skip=$1 waited=0 line=""
  while [ -z "$line" ] && [ "$waited" -lt 50 ]; do
    line=$(awk -v skip="$skip" 'NR > skip { print; exit }' "$fault_log")
    [ -n "$line" ] || sleep 0.1
    waited=$((waited + 1))
  done
  printf '%s\n' "$line"
}

# what_it_read <status> <seconds>: one reading, in the words a person reading the run counts it in.
what_it_read() {
  if [ "$1" = 000 ]; then
    printf 'no answer at all, after %ss' "$2"
  else
    printf 'HTTP %s, after %ss' "$1" "$2"
  fi
}

probe() {
  [ "$#" -eq 1 ] || die "probe takes the faulted host and nothing else, and this call gave $#"
  [ -f "$fault_state" ] || die "probe: no fault proxy was started"
  local faulted=$1 control_host="$1$RESERVED_SUFFIX" problems=0
  local before reading code seconds line

  note "the probe through the fault proxy, before any install meets it"

  before=$(wc -l < "$fault_log")
  reading=$(through_proxy "https://$faulted/")
  code=${reading%% *}
  seconds=${reading##* }
  line=$(proxy_line_after "$before")
  echo "  the faulted host $faulted read $(what_it_read "$code" "$seconds")"
  echo "  the proxy's own line for it: ${line:-none at all}"
  if [ "$code" != 504 ]; then
    echo "::error::ci-tools-proof: the faulted reading was wrong. This proxy answers HTTP 504 for $faulted, so the request must be refused with one; it read $(what_it_read "$code" "$seconds"). A faulted host that answers is the proxy bypassed: read no_proxy and NO_PROXY in this job's environment, since either one set to a star sends every host past the proxy." >&2
    problems=$((problems + 1))
  fi
  if [ -z "$line" ]; then
    echo "::error::ci-tools-proof: the faulted reading was wrong: the proxy logged no line for the request to $faulted, so that request was never made through it at all." >&2
    problems=$((problems + 1))
  fi

  before=$(wc -l < "$fault_log")
  reading=$(through_proxy "https://$control_host/")
  code=${reading%% *}
  seconds=${reading##* }
  line=$(proxy_line_after "$before")
  echo "  the unfaulted host $control_host read $(what_it_read "$code" "$seconds")"
  echo "  the proxy's own line for it: ${line:-none at all}"
  if [ "$code" != 502 ]; then
    echo "::error::ci-tools-proof: the unfaulted reading was wrong. $control_host is off this proxy's --hosts, so the proxy must answer it itself — HTTP 502, the answer it gives for a name nothing resolves — rather than fault it; it read $(what_it_read "$code" "$seconds"). Nothing answering at all is the request going nowhere near the proxy, and a 504 is the fault reaching a host it was never given." >&2
    problems=$((problems + 1))
  fi
  if [ -z "$line" ]; then
    echo "::error::ci-tools-proof: the unfaulted reading was wrong: the proxy logged no line for the request to $control_host, so that request was never made through it at all." >&2
    problems=$((problems + 1))
  fi

  [ "$problems" -eq 0 ] || exit 1
  # Where the proxy's log stands now, which is where this job's own installs begin: a later
  # `installed-bun --expect-refused` reads the refusals after this mark, so it reads an
  # install's 504 and never this probe's, whose request names the same host.
  printf 'probed=%s\n' "$(wc -l < "$fault_log")" >> "$fault_state"
  echo "  the pair reads as it must, so every install below meets the fault rather than the host"
}

# version_matches <printed> <pinned>: the version token, including an upstream fork version.
version_matches() {
  case $1 in *"$2"* | *"${2%%-*}"*) return 0 ;; esac
  return 1
}

# version_answers <row> <printed>: what one tool printed as its version, read against the row
# that pins it. The job runs it once per installed tool, before the corrupted cases and again
# after them.
# A fork's binary prints the version upstream released, where the row's version is the fork's
# own tag with a suffix on it (`docs/solutions/daemon/omp-pin-bump-behavioral-proof.md#the -sami suffix is the tag` measures that for the Oh My Pi fork this repository pins the same way), so a reading is held
# to the row's version or to the part of it before that suffix.
version_answers() {
  [ "$#" -eq 2 ] ||
    die "version-answers takes a row and what the tool printed, and this call gave $#"
  local row=$1 printed=$2 version
  version=$(ci_tools_field "$row" version)
  echo "$row answers '$printed', and its row pins $version"
  version_matches "$printed" "$version"
}

# proxy_refusals <host>: the fault proxy's own lines refusing a request to that host since the
# probe marked its log, one per line and none at all where it refused nothing.
# The proxy writes `ci-fault-proxy: 504 <verb> <target>`, where the target is `<host>:<port>`
# for the CONNECT an https request makes and the whole URL for a plain one, so the host is read
# off the target and compared rather than searched for in the line.
# The probe's mark is where the reading starts, because the probe's own request names the same
# host: a count from the top of the log would read that one request as an install's refusal.
proxy_refusals() {
  local host=$1 probed
  [ -f "$fault_state" ] ||
    die "a refusal is a line of the fault proxy's own log, and this job started no fault proxy"
  probed=$(sed -n 's/^probed=//p' "$fault_state" | tail -n 1)
  [ -n "$probed" ] ||
    die "the refusals are read after the probe marked the proxy's log, and this job ran no probe under this fault"
  awk -v skip="$probed" -v host="$host" '
    NR > skip && $2 == "504" {
      target = $4
      sub(/^https?:\/\//, "", target)
      sub(/[:\/].*$/, "", target)
      if (target == host) print
    }' "$fault_log"
}

# refusals_read <host>: that reading printed — how many there were and which lines they are —
# and non-zero where there were none.
# It is the one implementation of the reading: the `refusals` verb is this and nothing else, and
# `installed-bun --expect-refused` takes the same reading of the same log, so the two cannot
# count a refusal differently or print it in two shapes.
# What an empty reading means is left to the caller, which is the one thing the two do not
# share: for a bun it says nothing proves the second source served it, and for the verb it says
# no install of the job met the fault at all.
refusals_read() {
  local host=$1 lines count=0
  lines=$(proxy_refusals "$host")
  [ -z "$lines" ] || count=$(wc -l <<<"$lines")
  echo "  what the fault proxy refused for $host since the probe: $count"
  if [ -z "$lines" ]; then
    echo "    nothing at all"
    return 1
  fi
  sed 's/^/    /' <<<"$lines"
}

refusals() {
  [ "$#" -eq 1 ] || die "refusals takes the faulted host and nothing else, and this call gave $#"
  note "what the fault proxy refused for $1 since the probe, beside what this job installed"
  refusals_read "$1" ||
    die "the fault proxy refused no request to $1 after the probe, so no install read above met the fault at all: each of them would read exactly as it does on a runner where $1 answered, and that it did not is the whole statement of this job"
}

# installed_bun <row> [--expect-refused <host>]: the bun on this job's PATH read against that
# row, which is how a job on a runner architecture this repository proves nothing else on says
# which Bun it got.
# It prints the machine, what `bun --version` answers, the path `command -v bun` gives, the
# row's own version and digest, and what ci_tools_verify reads that file as, and it refuses the
# job where the version is not the one .bun-version pins or the binary is not that row's bytes.
# The digest reading is ci_tools_verify's and not one of this rig's own: that function is the
# row-digest check every install of a fetched source makes, it writes the `ci-tools:` line that
# names what was held to the row, and a second comparison here is a second rule that can
# disagree with it.
#
# The row a reader wants is the one .github/actions/setup-bun chose from `uname -m`, and no step
# can read that out of the action: a composite action's step outputs are its own. It is read
# from the binary instead. That action held what it installed to the row it chose, this verb
# holds the same file to the row named here, and one file has one sha256, so two passing
# readings name one row — the three bun rows of .github/ci-tools.yaml do not share the aarch64
# row's digest.
#
# `--expect-refused <host>` is the other half of a reading taken under the fault: which source
# served those bytes. The version and the digest cannot say it, because a row's release asset
# and its npm package are one binary by design and read the same whichever answered. The fault
# proxy's own log can: a 504 for that host, logged after the probe marked the log, is the
# refusal that sent this install to its second source. It is the reading the `refusals` verb
# prints, taken through the one function the two go through.
#
# The bunx beside that bun is read as well, by the function the `installed-bunx` verb is made
# of: the digest above holds the bun alone, and the pair is what a later step runs.
installed_bun() {
  [ "$#" -ge 1 ] ||
    die "installed-bun takes the row this runner's bun must be, and this call gave none"
  local row=$1 refused=""
  shift
  while [ "$#" -gt 0 ]; do
    case $1 in
      --expect-refused)
        refused=$2
        shift 2
        ;;
      *) die "installed-bun: unknown argument '$1'" ;;
    esac
  done
  local bun digest version pinned printed problems=0
  digest=$(ci_tools_digest "$row")
  version=$(ci_tools_field "$row" version)
  pinned=$(tr -d '[:space:]' < "$root/.bun-version")
  bun=$(command -v bun) || bun=""
  [ -n "$bun" ] ||
    die "installed-bun: no bun is on this job's PATH, so neither source of the $row row installed one"
  printed=$("$bun" --version)

  note "the bun this $(uname -m) runner holds, read against the $row row"
  echo "  bun --version answers $printed, and .bun-version pins $pinned"
  echo "  command -v bun gives $bun"
  echo "  the $row row pins version $version and sha256 $digest"
  if [ "$printed" != "$pinned" ]; then
    echo "::error::ci-tools-proof: the bun at $bun answers $printed, and .bun-version pins $pinned, so this runner installed another Bun than the one this repository locks." >&2
    problems=$((problems + 1))
  fi
  ci_tools_verify "$row" "$bun" "the bun on this $(uname -m) runner's PATH" ||
    problems=$((problems + 1))
  # The name the install must have left beside that bun, read by `bunx_reading` below, which is
  # also the whole of the `installed-bunx` verb: every call of this verb is taken after an
  # install, and an install that left no runnable bunx is what that reading exists to catch.
  bunx_reading "$bun" "$pinned" ||
    problems=$((problems + 1))
  if [ -n "$refused" ]; then
    # The reading the `refusals` verb is made of, taken here through the same function: which
    # requests to that host the fault proxy refused since the probe. What an empty one means is
    # this verb's own sentence, because it is about this row's two sources.
    refusals_read "$refused" || {
      echo "::error::ci-tools-proof: the fault proxy refused no request to $refused after the probe, so nothing here says the second source served this bun: the two sources of the $row row are one binary with one digest by design, and a run where $refused answered after all reads exactly as this one does." >&2
      problems=$((problems + 1))
    }
  fi
  [ "$problems" -eq 0 ] || exit 1
  echo "  the bun on this runner is the $row row's pinned binary"
}

# bunx_reading <bun> <pinned>: the bunx on this job's PATH, read beside that bun and against the
# version .bun-version pins, which is the reading an install of Bun is held to after the digest
# one.
# Bun's npm package holds the binary alone, so a Bun its second source served arrives with no
# bunx beside it and .github/actions/setup-bun links one again after the fetch; an install that
# left none is a job whose every reading of bun passes and whose first bunx fails, which is the
# lint, test, ci-caches and docs-site jobs of .github/workflows/ci.yaml and the merge-reports
# step of .github/workflows/dispatch-browser.yaml — during the very outage this proof exists to
# survive.
# A version alone would catch neither half of it: a bunx that is not there answers no version
# at all rather than a wrong one, and a bunx that resolves to some other Bun answers one of its
# own, so this reads three things — that a bunx is on this job's PATH, that it answers
# the pinned version, and that it runs the same bytes as the bun beside it, which an install
# already held to its row's digest.
# The two are compared by their bytes and never by their names: a bunx is a symbolic link to
# the bun beside it, so the two paths differ by design, and sha256sum follows a link, which
# makes each of these readings the bytes that name runs rather than the name itself.
# A bunx that is a copy of that bun, or a link to it from somewhere else, reads as the same
# bytes and passes, which is the statement this reading makes.
# It prints what it read and returns non-zero rather than refusing the job itself, so that
# `installed-bun` can finish its other readings before it refuses; `installed-bunx` refuses at
# once on that return.
bunx_reading() {
  [ "$#" -eq 2 ] ||
    die "bunx_reading takes the bun this job holds and the version .bun-version pins, and this call gave $#"
  local bun=$1 pinned=$2 bunx printed bun_bytes bunx_bytes problems=0
  # A bunx whose link target is gone is not executable, so `command -v` finds nothing for it,
  # which is the reading this branch makes: a name no later step can run is a name that is not
  # there.
  bunx=$(command -v bunx) || bunx=""
  if [ -z "$bunx" ]; then
    echo "::error::ci-tools-proof: no bunx is on this job's PATH, and the bun at $bun is, so this install left the binary with no runnable bunx beside it: every version reading of that bun passes, and the first bunx a later step runs finds nothing." >&2
    return 1
  fi
  printed=$("$bunx" --version) || printed="nothing, since it did not run"
  bunx_bytes=$(sha256sum -- "$bunx" | cut -d ' ' -f 1) || bunx_bytes="nothing this run could read"
  bun_bytes=$(sha256sum -- "$bun" | cut -d ' ' -f 1) || bun_bytes="nothing this run could read"
  echo "  bunx --version answers $printed, and .bun-version pins $pinned"
  echo "  command -v bunx gives $bunx, which resolves to $(readlink -f -- "$bunx")"
  echo "  that bunx runs sha256 $bunx_bytes, and the bun at $bun runs $bun_bytes"
  if [ "$printed" != "$pinned" ]; then
    echo "::error::ci-tools-proof: the bunx at $bunx answers $printed, and .bun-version pins $pinned, so every later step that runs bunx runs another Bun than the one this repository locks." >&2
    problems=$((problems + 1))
  fi
  if [ "$bunx_bytes" != "$bun_bytes" ]; then
    echo "::error::ci-tools-proof: the bunx at $bunx runs sha256 $bunx_bytes and the bun at $bun runs $bun_bytes, so this job's bunx is not the binary a row's digest was read against: that digest reading holds the bun alone, and a bunx resolving to anything else is a Bun nothing here answers for." >&2
    problems=$((problems + 1))
  fi
  [ "$problems" -eq 0 ] || return 1
  echo "  the bunx beside that bun runs its bytes and answers the version it is pinned to"
}

# installed_bunx: the reading above for a job that names no row here. The `tool-fallback` job
# reads its four head installs under the fault tool by tool with `version-answers`, each one's
# digest having been held by the action that installed it, so the reading left for the Bun of
# that list is the name beside it; `installed-bun`, which the arm64 job reads its two halves
# with, takes the same reading between its digest reading and `--expect-refused`.
installed_bunx() {
  [ "$#" -eq 0 ] || die "installed-bunx takes no argument, and this call gave $#"
  local bun pinned
  bun=$(command -v bun) || bun=""
  [ -n "$bun" ] ||
    die "installed-bunx: no bun is on this job's PATH, so this job installed none to read a bunx beside"
  pinned=$(tr -d '[:space:]' < "$root/.bun-version")
  note "the bunx beside the bun this $(uname -m) runner holds"
  bunx_reading "$bun" "$pinned" || exit 1
}

corrupt() {
  mkdir -p "$work"
  local row
  for row in "$@"; do
    ci_tools_field "$row" digest > /dev/null ||
      die "corrupt: '$row' is no row of .github/ci-tools.yaml"
  done
  printf '%s\n' "$*" > "$control"
  # Where both logs stand now, so the `report` of this case prints its own lines and no earlier
  # case's, and when this case began, so that `report` reads how long its install took.
  # Every case calls this verb, so every case has a mark of its own.
  {
    printf 'origin=%s\n' "$([ -f "$origin_log" ] && wc -l < "$origin_log" || echo 0)"
    printf 'fault=%s\n' "$([ -f "$fault_log" ] && wc -l < "$fault_log" || echo 0)"
    printf 'started=%s\n' "$(date +%s)"
  } > "$mark"
  if [ "$#" -eq 0 ]; then
    note "the origin now serves every row whole"
  else
    note "the origin now serves $* with one byte changed, and every other row whole"
  fi
}

# flip_last_byte <file>: that file with its last byte changed, and the sha256 it has afterwards.
# It is the origin's own corruption rule for a file nothing takes a member out of (write_origin
# above), applied to a file that stays on the runner rather than to one the origin serves: the
# smallest edit that moves the sha256 of the whole file, and the one that leaves an archive's own
# framing alone until the digest is read.
# The cases whose corrupted bytes are a binary on the runner rather than a body the origin
# serves use it.
flip_last_byte() {
  [ "$#" -eq 1 ] || die "flip-last-byte takes a file, and this call gave $#"
  python3 - "$1" <<'PY'
import sys

with open(sys.argv[1], "r+b") as handle:
    handle.seek(-1, 2)
    last = handle.read(1)
    handle.seek(-1, 2)
    handle.write(bytes([last[0] ^ 0x01]))
PY
  sha256sum "$1"
}

# payload_path <row>: the file `stage` wrote this row's own pinned bytes to, which is the name
# the origin serves them under on its ghcr route (payload_names above writes both names).
# A case that must put those bytes on the runner copies them from there, so this rig's own
# directory layout is named here and in no step of .github/workflows/ci.yaml.
payload_path() {
  [ "$#" -eq 1 ] || die "payload-path takes a row, and this call gave $#"
  local row=$1 second
  second=$(ci_tools_field "$row" second_source)
  [ "$second" = ghcr-mirror ] ||
    die "payload-path: no payload holds the pinned bytes of '$row' on their own; its second source is '${second:-nothing}', whose payload is the archive that service serves"
  printf '%s/sha256:%s\n' "$payload" "$(ci_tools_digest "$row")"
}

# seed_mise_jj <file>: that file as the jj binary inside mise's own install directory for the
# tool packages/daemon/docker/worker.Dockerfile pins, which is where .github/actions/install-jj
# reads an installed jj from.
# Measured at mise 2026.12.4: with that one file in place as mode 0755 and nothing else in the
# directory, `mise install github:sjawhar/jj@<version>` exits 0 having downloaded nothing —
# "already installed", and "installed but not activated" — and
# `mise x github:sjawhar/jj@<version> -- sh -c 'command -v jj'` prints that path.
# It is no offline install: that `mise install` still resolves the tool's release, from
# mise-versions.jdx.dev and not from api.github.com, so the fault, which does not hold that host,
# would not stop it; mise 2026.8.12 resolved it over api.github.com (CI run 42507815176), which is
# why the case that seeds it was put before the fault. The header above says what keeps it there.
# The jj-primary case is about the bytes mise installed and not about mise's fetch, and a live
# `mise install` inside the fault is what made this job red during an outage: jj's release asset
# is on the host the fault holds, so that install would spend the outage downloading through a
# 504 and the job that exists to prove the outage survivable would fail in it.
# Seeding the directory takes the download out of the case and leaves the reading it is about
# where it was.
seed_mise_jj() {
  [ "$#" -eq 1 ] || die "seed-mise-jj takes the file to seed mise's install with, and this call gave $#"
  local file=$1 dockerfile="$root/packages/daemon/docker/worker.Dockerfile" jj_tool version dir
  [ -f "$file" ] || die "seed-mise-jj: there is no file at '$file' to seed mise's install with"
  jj_tool=$(sed -n 's/^ARG JJ_TOOL=//p' "$dockerfile")
  [ -n "$jj_tool" ] || die "seed-mise-jj: $dockerfile names no ARG JJ_TOOL"
  version=${jj_tool##*@}
  [ "$version" != "$jj_tool" ] ||
    die "seed-mise-jj: the ARG JJ_TOOL '$jj_tool' names no version after an @, so this rig cannot name mise's install directory for it"
  # mise's own directory for a tool is derived from the spec (mise_tool_dir) rather than written
  # out: an ARG that moved to another fork would otherwise leave this rig seeding a directory mise
  # never reads, and the case would download the real jj and fail as "did not refuse", naming the
  # wrong cause. For the same reason it sits under the data directory mise reads, which is not
  # always ~/.local/share/mise.
  dir="$(mise_tool_dir "$jj_tool")/$version"
  # The directory holds this one file and nothing else, which is what the measurement above was
  # taken on: a half-written install an earlier `mise install` left behind is not that reading.
  rm -rf "$dir"
  mkdir -p "$dir"
  install -m 0755 -- "$file" "$dir/jj"
  note "mise's install of $jj_tool is now $dir/jj"
  sha256sum -- "$dir/jj"
}

# mise_spec <row>: the spec .github/actions/install-mise installs that row's tool under, built as
# its tool step builds it: mise's aqua name, which is the release repository the row's `primary`
# names, at the row's version. check:tool-pins holds that URL and that version
# to mise.lock and mise.toml, so the spec printed here is one the lock holds.
mise_spec() {
  local row=$1 address repo version
  # This first read runs in this shell, so the row it caches serves the two reads after it, each
  # in a command substitution of its own; where it refuses, the rig ends on its refusal.
  ci_tools_field "$row" primary > /dev/null
  address=$(ci_tools_field "$row" primary)
  case $address in
    https://github.com/*/*/releases/*) ;;
    *) die "mise-spec: the $row row's primary is '${address:-empty}', which names no GitHub release, and install-mise builds a tool's spec from that release's repository" ;;
  esac
  repo=${address#https://github.com/}
  repo=${repo%%/releases/*}
  version=$(ci_tools_field "$row" version)
  printf 'aqua:%s@%s\n' "$repo" "$version"
}

mise_spec_verb() {
  [ "$#" -eq 1 ] || die "mise-spec takes a row, and this call gave $#"
  mise_spec "$1"
}

# mise_tool_dir <spec>: mise's install directory of that spec's tool, which holds every version of
# it. mise names it after the spec with its `:` and its `/` written as `-`, under the data
# directory mise reads, as install-mise reads it too: MISE_DATA_DIR, then $XDG_DATA_HOME/mise,
# then ~/.local/share/mise.
mise_tool_dir() {
  local tool=${1%@*}
  tool=${tool//:/-}
  tool=${tool//\//-}
  printf '%s/installs/%s\n' "${MISE_DATA_DIR:-${XDG_DATA_HOME:-$HOME/.local/share}/mise}" "$tool"
}

# mise_holds <spec>: whether mise holds an install of that spec, which is its version's entry in
# the tool's directory: a directory mise installed, or the link `mise link` made, whose target
# may be gone.
mise_holds() {
  local dir
  dir="$(mise_tool_dir "$1")/${1##*@}"
  [ -e "$dir" ] || [ -L "$dir" ]
}

# take_mise_install <row>: mise's install of that row's tool, every version of it, moved under
# this rig's own directory, so the install after it fetches the tool rather than finds it. The
# install is moved and not deleted, because the steps after the cases read the install the
# head's own install-mise left (return_mise_install below).
take_mise_install() {
  [ "$#" -eq 1 ] || die "take-mise-install takes a row, and this call gave $#"
  local row=$1 spec tool_dir kept
  spec=$(mise_spec "$row")
  tool_dir=$(mise_tool_dir "$spec")
  kept="$work/kept-mise-install-$row"
  if ! mise_holds "$spec"; then
    note "mise holds no install of $spec, so there is none to take away"
    return 0
  fi
  [ ! -e "$kept" ] ||
    die "take-mise-install: an install of $spec is kept at $kept already, and mise holds another at $tool_dir, so an install since the first was taken away installed the tool"
  mkdir -p "$work"
  mv -- "$tool_dir" "$kept"
  note "mise's install of $spec is now kept at $kept, and mise holds none"
}

# return_mise_install <row>: what take_mise_install kept for that row, put back where mise reads
# it. Every install between the two refused, so an install of the row's spec that mise holds now
# is bytes one of them refused and installed anyway, and that is refused here.
return_mise_install() {
  [ "$#" -eq 1 ] || die "return-mise-install takes a row, and this call gave $#"
  local row=$1 spec tool_dir kept
  spec=$(mise_spec "$row")
  tool_dir=$(mise_tool_dir "$spec")
  kept="$work/kept-mise-install-$row"
  [ -e "$kept" ] ||
    die "return-mise-install: take-mise-install kept no install of $spec, so there is none to put back"
  if mise_holds "$spec"; then
    die "return-mise-install: mise holds an install of $spec at $tool_dir/${spec##*@}, and every install since take-mise-install took it away refused, so one of them left the tool it refused installed"
  fi
  rm -rf -- "$tool_dir"
  mv -- "$kept" "$tool_dir"
  note "mise's install of $spec is back at $tool_dir, as the head's own install-mise left it, and no install since left one of its own"
}

# move_as_owner <from> <to>: mv, under sudo where this job cannot write the directory <from> is in
# or <to> is going to. A client the runner image ships lives in a directory only root may write,
# and the cold bootstrap of ORAS must find that one off PATH as well.
move_as_owner() {
  local from=$1 to=$2
  if [ -w "$(dirname -- "$from")" ] && [ -w "$(dirname -- "$to")" ]; then
    mv -- "$from" "$to"
  else
    sudo mv -- "$from" "$to"
  fi
}

# hide_oci_clients: every OCI_CLIENTS command PATH finds, each copy of a name until none
# resolves, moved under this rig's directory, with one `<where it is now>\t<where it was>` line
# per move in hidden_record, which is what restore_oci_clients reads.
hide_oci_clients() {
  [ "$#" -eq 0 ] || die "hide-oci-clients takes no argument, and this call gave $#"
  [ ! -s "$hidden_record" ] ||
    die "hide-oci-clients: $hidden_record still lists the clients an earlier call hid, which restore-oci-clients has not put back, and a second record would lose where they were"
  mkdir -p "$hidden"
  : > "$hidden_record"
  local client found previous count kept
  for client in $OCI_CLIENTS; do
    count=0
    previous=""
    hash -r
    while found=$(command -v "$client"); do
      [ "$found" != "$previous" ] ||
        die "hide-oci-clients: $found still resolves after it was moved, so $client cannot be taken off this job's PATH"
      count=$((count + 1))
      kept="$hidden/$client.$count"
      move_as_owner "$found" "$kept"
      printf '%s\t%s\n' "$kept" "$found" >> "$hidden_record"
      note "$found is hidden at $kept"
      previous=$found
      hash -r
    done
    note "no $client resolves on this job's PATH"
  done
}

# restore_oci_clients: each client hide_oci_clients moved, back where it was. A path something
# else holds again is not overwritten: that client stays hidden, its line stays in the record, and
# the verb refuses once it has put the others back.
restore_oci_clients() {
  [ "$#" -eq 0 ] || die "restore-oci-clients takes no argument, and this call gave $#"
  if [ ! -s "$hidden_record" ]; then
    note "hide-oci-clients hid no client, so there is none to put back"
    return 0
  fi
  local kept found left="" occupied=""
  while IFS=$'\t' read -r kept found; do
    if [ -e "$found" ] || [ -L "$found" ]; then
      occupied="$occupied $found"
      left+="$kept"$'\t'"$found"$'\n'
      continue
    fi
    move_as_owner "$kept" "$found"
    note "$found is back"
  done < "$hidden_record"
  if [ -n "$occupied" ]; then
    printf '%s' "$left" > "$hidden_record"
    die "restore-oci-clients: something is at$occupied again, where hide-oci-clients took a client from, so this verb overwrote nothing there and left that client under $hidden; every other client is back"
  fi
  rm -f -- "$hidden_record"
}

# held_member <row> <archive> <member> <file>: that installed file held to the row it came from,
# where the row's digest is of an archive and the file is one member of it. The member is taken
# out with the helper's own ci_tools_extract, as stage_member takes one, so this rig reads an
# archive the one way an install does.
held_member() {
  [ "$#" -eq 4 ] ||
    die "held-member takes a row, an archive, the member of it and an installed file, and this call gave $#"
  local row=$1 archive=$2 member=$3 file=$4 taken report status=0
  [ -f "$file" ] || die "held-member: there is no installed file at '$file' to hold to the $row row"
  ci_tools_verify "$row" "$archive" "the archive held-member was handed" ||
    die "held-member: $archive is not the archive the $row row pins, so no member of it says what $file must be"
  mkdir -p "$work"
  taken="$work/held-member-$row"
  report=$(ci_tools_extract "$archive" "$member" "$taken" "$(ci_tools_field "$row" primary)") || status=$?
  if [ "$status" -ne 0 ]; then
    rm -f -- "$taken"
    die "held-member: $row: $report"
  fi
  if ! cmp -s -- "$taken" "$file"; then
    rm -f -- "$taken"
    die "held-member: $file is not the $member of the archive the $row row pins"
  fi
  rm -f -- "$taken"
  note "$file is the $member of the archive the $row row pins, byte for byte"
}

# install_bound: the bound above, printed and nothing else, for the one reader outside this
# script: the two nowhere-control steps use the same seconds as each case's report.
install_bound() {
  printf '%s\n' "$INSTALL_BOUND"
}

case_lines() {
  local log=$1 key=$2 skip
  skip=$(sed -n "s/^$key=//p" "$mark")
  [ -f "$log" ] || return 0
  awk -v skip="${skip:-0}" 'NR > skip' "$log"
}

# origin_served <route> <row>: whether the origin served that row's bytes on that route for this
# case, which is what says a source answered.
# The lines are read into a variable first: `grep -q` ends at its first match, and a pipeline
# into it under pipefail can answer with the writer's broken pipe rather than with grep's match.
origin_served() {
  local lines
  lines=$(case_lines "$origin_log" origin)
  grep -qE "^GET $1[^ ]* row=$2 corrupt=(yes|no) status=200" <<<"$lines"
}

# origin_served_count <route> <row>: how many times the origin served that row's bytes on that
# route for this case, counted from the same lines origin_served reads.
origin_served_count() {
  local lines
  lines=$(case_lines "$origin_log" origin)
  grep -cE "^GET $1[^ ]* row=$2 corrupt=(yes|no) status=200" <<<"$lines" || true
}

# route_of <source> <the caller a refusal names>: the origin route one source serves, read from
# the one word that source has — the name a refusal of .github/scripts/ci-tools.sh carries,
# which is also the manifest's own `second_source` word.
# It is the one place in this shell that turns a source word into a route: `payload_names`
# above decides which fields a row's second-source names come from by the route this answers,
# so nothing in this shell holds a second mapping of them.
# The places of this tree that decide a source word are listed at ci_tools__source_fetch in
# .github/scripts/ci-tools.sh — this function and the origin's own GITHUB_WORDS and URL_WORDS
# among them, the origin being a program of its own, started with the manifest and no word of
# this shell. That comment is where a new word is read off; this one keeps no count.
route_of() {
  case $1 in
    github-release) printf '/github/\n' ;;
    ghcr-mirror) printf '/ghcr/\n' ;;
    npm) printf '/npm/\n' ;;
    pypi | pulumi-releases | helm-releases) printf '/url/\n' ;;
    *) die "$2: '$1' is no source this rig serves (github-release, ghcr-mirror, npm, pypi, pulumi-releases or helm-releases)" ;;
  esac
}

report() {
  [ "$#" -ge 1 ] || die "report takes a case name and its expectations"
  local name=$1 outcome="" row="" expect_source="" expect_once="" expect_untried=""
  shift
  while [ "$#" -gt 0 ]; do
    case $1 in
      --outcome)
        outcome=$2
        shift 2
        ;;
      --row)
        row=$2
        shift 2
        ;;
      --expect-source)
        expect_source=$2
        shift 2
        ;;
      --expect-once)
        expect_once=$2
        shift 2
        ;;
      --expect-untried)
        expect_untried=$2
        shift 2
        ;;
      *) die "report: unknown argument '$1'" ;;
    esac
  done
  [ -n "$outcome" ] || die "report: --outcome is required"
  [ -n "$row" ] || die "report: --row is required"
  ci_tools_field "$row" digest > /dev/null ||
    die "report: '$row' is no row of .github/ci-tools.yaml"
  [ -f "$mark" ] ||
    die "report: the case '$name' called no corrupt verb, so this rig cannot tell its lines from another case's"
  # Every case of this job is a refusal, so this is the one outcome a case is held to.
  local wanted=failure problems=0

  # How long this case's install took, read from the mark its own `corrupt` wrote immediately
  # before it. The time is read here rather than given as an argument, so that the reading can
  # never drift away from the step it measures.
  # A mark whose started= line is missing or unreadable stops the rig: a case read with no clock
  # is exactly the case this clock exists to catch, so it may not pass quietly.
  local started elapsed
  started=$(sed -n 's/^started=//p' "$mark")
  case $started in
    '' | *[!0-9]*)
      die "report: the mark of case '$name' holds '${started:-no started= line}', so this rig cannot read how long that install took, and that reading is the one thing that tells an install the runner ended at its timeout-minutes from an install that refused the payload"
      ;;
  esac
  elapsed=$(($(date +%s) - started))

  local served asked
  served=$(case_lines "$origin_log" origin)
  asked=$(case_lines "$fault_log" fault)
  note "case $name, on row $row: the install step's outcome was $outcome, and this case is the proof that it refuses"
  echo "  what the origin served for this case:"
  if [ -n "$served" ]; then
    sed 's/^/    /' <<<"$served"
  else
    echo "    nothing: no source of this case was the origin"
  fi
  echo "  what the fault proxy logged for this case:"
  if [ -n "$asked" ]; then
    sed 's/^/    /' <<<"$asked"
  else
    echo "    nothing: this case asked no faulted host"
  fi
  echo "  the install of this case took ${elapsed}s, against the ${INSTALL_BOUND}s no timed install may reach"

  if [ "$outcome" != "$wanted" ]; then
    echo "::error::ci-tools-proof: case $name: the install step's outcome is $outcome, and this case is the proof that the install reaches $wanted: read the step's own log above for what it did instead." >&2
    problems=$((problems + 1))
  fi
  if [ "$elapsed" -ge "$INSTALL_BOUND" ]; then
    echo "::error::ci-tools-proof: case $name: the install took ${elapsed}s, which reaches the ${INSTALL_BOUND}s no timed install may, so the runner ended that step at its own timeout-minutes rather than the step refusing the payload: a step the runner ends leaves outcome=failure behind it, which the reading above accepts, so the wall time is the only reading that tells the two apart; read this job's step record (gh api repos/<owner>/<repo>/actions/jobs/<id> --jq .steps[]) for the step that ran to its bound, and that step's log for 'The action has timed out.'" >&2
    problems=$((problems + 1))
  fi
  if [ -n "$expect_source" ]; then
    local route
    route=$(route_of "$expect_source" report)
    if [ "$route" = /github/ ]; then
      # The primary of this case is the faulted real host or a binary a third party installed, so
      # the origin's github route serves nothing for it. What says the bytes came from the
      # primary path is then that no second source served this row.
      # A case whose second source is itself the release asset — the pulumi-cli row's is — the
      # origin did serve on this route, and that is the first reading below rather than this one.
      if ! origin_served /github/ "$row" &&
        { origin_served /ghcr/ "$row" || origin_served /npm/ "$row" || origin_served /url/ "$row"; }; then
        echo "::error::ci-tools-proof: case $name: this case is the refusal of the bytes $expect_source served, and the origin served a second source for $row above, so the step read another source than the one this case is about." >&2
        problems=$((problems + 1))
      fi
    elif ! origin_served "$route" "$row"; then
      echo "::error::ci-tools-proof: case $name: this case is the refusal of the bytes $expect_source served, and the origin served nothing for $row on its $route route, so the step never read that source." >&2
      problems=$((problems + 1))
    fi
  fi
  if [ -n "$expect_once" ]; then
    local once count
    once=$(route_of "$expect_once" report)
    count=$(origin_served_count "$once" "$row")
    if [ "$count" != 1 ]; then
      echo "::error::ci-tools-proof: case $name: the origin served $row on its $once route $count times, and this case is the refusal of the one fetch that refused those bytes: a second fetch of the same address is a refusal for another reason than the one this case is about." >&2
      problems=$((problems + 1))
    fi
  fi
  if [ -n "$expect_untried" ]; then
    local untried
    untried=$(route_of "$expect_untried" report)
    if origin_served "$untried" "$row"; then
      echo "::error::ci-tools-proof: case $name: the origin served $row on its $untried route, and this case is the rule that it must not: a digest mismatch is a supply-chain signal and never a reason to read another source." >&2
      problems=$((problems + 1))
    fi
  fi

  [ "$problems" -eq 0 ] || exit 1
  echo "  the case reads as it must"
}

ladder_report() {
  [ "$#" -eq 0 ] || die "ladder-report takes no argument, and this call gave $#"
  # The stand-in writes a line for every fetch it is handed, so a log that is not there or
  # holds nothing is a stand-in that never reached this job's PATH. This refusal is therefore
  # also the reading that says the appended bound applied on the runner at all.
  [ -s "$curl_log" ] ||
    die "ladder-report: there is no fetch at all in $curl_log, so the stand-in curl the shorten-ladder step above writes never ran: read that step for the directory it adds to this job's PATH, because a job that runs the runner's own curl rides the pinned ladder for every one of its refusals"
  local problems=0 names="" longest=0 bypass_records=0 unrecognised="" rode_out="" served=""
  local kept measured who
  local seconds decision host status bypass line
  note "every fetch the stand-in curl of the shorten-ladder step measured"
  while IFS= read -r line || [ -n "$line" ]; do
    # Every line is matched whole against the shape write_stand_in's printf writes, and a line
    # of any other shape refuses the job. The match holds seconds to six digits and exit to
    # three, so each [ … -le … ], [ … -lt … ], [ … -gt … ] and [ … -eq … ] below reads a number
    # bash can hold; a value past that limit makes such a test fail with `integer expression
    # expected` and read false, which would pass the job with no refusal. Each key carries its
    # `=`, and the `$` anchor ends the line at the fifth field.
    # The `|| [ -n "$line" ]` of the loop header reads a last line that has no newline, which a
    # plain `read` drops.
    [[ $line =~ ^seconds=([0-9]{1,6})\ decision=(full|shortened)\ host=([^ ]+)\ exit=([0-9]{1,3})\ full-ladder=([^ ]+)$ ]] ||
      die "ladder-report: this line of $curl_log is not the five-field line write_stand_in's printf writes (seconds= decision= host= exit= full-ladder=, each value without a space): $line"
    seconds=${BASH_REMATCH[1]} decision=${BASH_REMATCH[2]} host=${BASH_REMATCH[3]} status=${BASH_REMATCH[4]} bypass=${BASH_REMATCH[5]}
    printf '  %s: %s, curl exit %s, %ss, full-ladder %s\n' "$host" "$decision" "$status" "$seconds" "$bypass"
    if [ "$bypass" != none ]; then
      bypass_records=$((bypass_records + 1))
      case " $names " in
        *" $bypass "*) ;;
        *) names="$names $bypass" ;;
      esac
      [ "$seconds" -le "$longest" ] || longest=$seconds
    elif [ "$decision" = full ] && [ "$seconds" -ge "$LADDER_FLOOR" ]; then
      # curl's exit status is what tells the two apart. A fetch that spent a whole ladder and
      # failed is a refusal this job arranged whose shape the stand-in's rule did not
      # recognise, and that sleep is what this change exists to take out. A fetch that spent as
      # long and served the bytes rode out a flap of its source, which is the work the pinned
      # ladder is kept for, so refusing that one would be the opposite of what this change is
      # for.
      if [ "$status" -eq 0 ]; then
        rode_out="$rode_out $host"
      else
        unrecognised="$unrecognised $host"
      fi
    elif [ "$decision" = shortened ] && [ "$status" -eq 0 ]; then
      # A fetch this job arranged to fail cannot serve the bytes: the fault proxy refuses every
      # request for a host it holds, the dead address answers none, and a dead proxy carries
      # none. So a shortened fetch that exited 0 is a fetch this job meant to succeed, and
      # shortening it took the retries that ride out a flap of that source off a required job,
      # which is the opposite of what this rig claims below.
      served="$served $host"
    fi
  done < "$curl_log"
  kept=${names# }

  for who in $rode_out; do
    echo "::warning::ci-tools-proof: the fetch of $who stayed on the pinned ladder, took at least $LADDER_FLOOR s and served the bytes, so it rode out a flap of that source or it is one of this job's large downloads; that is the work this ladder is kept for, and this reading refuses nothing for it"
  done
  measured="$longest s"
  [ -n "$kept" ] || measured="no fetch at all"
  echo "  the case that keeps the pinned ladder must measure inside $LADDER_FLOOR..$LADDER_CEILING s, and it measured $measured"
  echo "  $bypass_records of those fetches carried CI_TOOLS_PROOF_FULL_LADDER, and this rig holds that count to $LADDER_RECORDS"

  if [ -z "$kept" ]; then
    echo "::error::ci-tools-proof: no fetch of this job carried CI_TOOLS_PROOF_FULL_LADDER, so no case kept the pinned ladder and this job measured that ladder nowhere: one case must carry that variable, and the window above is read of that one case." >&2
    problems=$((problems + 1))
  elif [ "$(wc -w <<<"$kept")" -gt 1 ]; then
    echo "::error::ci-tools-proof: these names kept the pinned ladder: $kept. This rig keeps one measurement of it and not several, so one case carries CI_TOOLS_PROOF_FULL_LADDER and every other case is shortened." >&2
    problems=$((problems + 1))
  elif [ "$longest" -lt "$LADDER_FLOOR" ]; then
    echo "::error::ci-tools-proof: the case that kept the pinned ladder ($kept) measured $longest s, under the floor of $LADDER_FLOOR s, so it stopped driving the real ladder: its fetch now ends before the back-off of 1+2+4+8+16+32 s does, and nothing in this job measures the ladder an outage is ridden out on." >&2
    problems=$((problems + 1))
  elif [ "$longest" -gt "$LADDER_CEILING" ]; then
    echo "::error::ci-tools-proof: the case that kept the pinned ladder ($kept) measured $longest s, over the ceiling of $LADDER_CEILING s, which is more than a minute of new attempts and one last attempt of a row's max_time of 60 s: read that fetch's flags against the ladder ci_tools_curl pins, because under them a source that refuses at once costs 63 s and one that hangs about 124 s, so a reading over this ceiling is a ladder those flags no longer bound." >&2
    problems=$((problems + 1))
  fi
  # This reading stands on its own and is no further arm of the chain above: a job whose kept
  # measurement is also out of window would otherwise take one of those arms and say nothing
  # of the records at all.
  if [ "$bypass_records" -gt "$LADDER_RECORDS" ]; then
    echo "::error::ci-tools-proof: $bypass_records fetches of this job carried CI_TOOLS_PROOF_FULL_LADDER, over the $LADDER_RECORDS this rig holds that count to, and the names they carried it under are: $kept. The variable belongs at one step's env: in .github/workflows/ci-job-tool-fallback.yaml and nowhere else, so a second step's env: that carries it is what to read that file for. Where instead the one kept case now makes more requests than it did, measure them again and move LADDER_RECORDS at the top of this script. Move .github/scripts/ci-tools-proof.test.sh with it: that file writes this number in the text of every case that reads the count and builds its fixture on a kept case of four records, so a bound moved alone reddens it, which is the reading that asks for the measurement." >&2
    problems=$((problems + 1))
  fi
  if [ -n "$unrecognised" ]; then
    echo "::error::ci-tools-proof: the fetch of$unrecognised stayed on the pinned ladder, took at least $LADDER_FLOOR s and failed, so this job arranged a refusal whose shape the stand-in curl does not recognise and slept a whole ladder for it: read the seam that carried it against FAULT_HOSTS and DEAD_ADDRESS at the top of this script." >&2
    problems=$((problems + 1))
  fi
  if [ -n "$served" ]; then
    echo "::error::ci-tools-proof: the fetch of$served was shortened and then served the bytes, so it is no refusal this job arranged: the shortening took the pinned ladder off a fetch this job means to succeed, and a flap of that source now reddens this job where the ladder rode it out. Read the point the shorten-ladder step runs at against the fetches this job makes before its fault is up." >&2
    problems=$((problems + 1))
  fi

  [ "$problems" -eq 0 ] || exit 1
  echo "  every fetch this job shortened is one it arranged to fail, and the one case that kept the pinned ladder measured it inside the window"
}

# ---------------------------------------------------------------- inventory

# inventory_facts: one tab-separated line per entry of the manifest, in its own order: `row`, the
# row's name, and `locked` where its `primary` is a linux-x64 or linux-arm64 `mise.lock#url`
# (empty where it is not); then `declined` and the name of each entry of `no_second_source:`.
# It reads the manifest .github/scripts/ci-tools.sh reads, and the mise.lock of that manifest's
# tree, so a disposable tree a test makes moves both with CI_TOOLS_MANIFEST.
# It refuses where either file cannot be read or holds no table of tools, where the manifest
# holds no row, and where an entry has no name a record can carry or shares one: such an entry is
# a tuple no record can prove, and a manifest of no rows is a matrix that passes having proved
# nothing.
inventory_facts() {
  local manifest=${CI_TOOLS_MANIFEST:-$root/.github/ci-tools.yaml}
  PYTHONDONTWRITEBYTECODE=1 python3 - "$manifest" "$(dirname -- "$manifest")/../mise.lock" <<'PY'
import re
import sys
import tomllib

import yaml

manifest, lock = sys.argv[1:3]
NAME = re.compile(r"\S+")


def refuse(message):
    sys.stderr.write(f"::error::ci-tools-proof: inventory: {message}\n")
    raise SystemExit(1)


try:
    with open(manifest) as handle:
        document = yaml.safe_load(handle)
except (OSError, yaml.YAMLError) as error:
    refuse(f"this run cannot read the manifest {manifest} ({error})")
try:
    with open(lock, "rb") as handle:
        locked_tools = tomllib.load(handle).get("tools")
except (OSError, tomllib.TOMLDecodeError) as error:
    refuse(f"this run cannot read {lock}, which says which rows install-mise installs ({error})")
if not isinstance(document, dict) or not isinstance(document.get("tools"), list) or not document["tools"]:
    refuse(f"{manifest} holds no list of rows under tools:")
if not isinstance(locked_tools, dict):
    refuse(f"{lock} holds no table of tools")
declined = document.get("no_second_source") or []
if not isinstance(declined, list):
    refuse(f"{manifest} holds no list under no_second_source:")

# The address mise installs each locked tool from on the two machines CI runs on. A macOS
# platform is no install a job makes, so it is not read.
locked = set()
for entries in locked_tools.values():
    for entry in entries if isinstance(entries, list) else []:
        for platform in ("linux-x64", "linux-arm64"):
            table = entry.get(f"platforms.{platform}") if isinstance(entry, dict) else None
            if isinstance(table, dict) and isinstance(table.get("url"), str):
                locked.add(table["url"])

seen = set()
for index, row in enumerate(document["tools"]):
    name = row.get("name") if isinstance(row, dict) else None
    if not isinstance(name, str) or not NAME.fullmatch(name) or name in seen:
        refuse(f"{manifest} tools[{index}] has no name of its own without a space ({name!r}), so no record can name it")
    seen.add(name)
    primary = row.get("primary")
    print(f"row\t{name}\t{'locked' if isinstance(primary, str) and primary in locked else ''}")
seen = set()
for index, entry in enumerate(declined):
    url = entry.get("url") if isinstance(entry, dict) else None
    name = re.split(r"[-_]", url.rsplit("/", 1)[-1], maxsplit=1)[0] if isinstance(url, str) else ""
    if not NAME.fullmatch(name) or name in seen:
        refuse(f"{manifest} no_second_source[{index}] has no asset name of its own ({url!r}), so no record can name it")
    seen.add(name)
    print(f"declined\t{name}")
PY
}

# inventory_tuples: every tuple of the inventory, one `row=<row> arch=<machine> caller=<caller>`
# line each, in the manifest's own order and then CONSUMERS' order of callers. An entry no caller
# installs is the one tuple `row=<name> arch=unknown caller=unknown`, which no record can prove,
# since a record's machine is x86_64 or aarch64.
# A caller CONSUMERS names that this tree does not hold stops the rig: that is this script's own
# defect, and a tuple of it would ask for a record of an install nothing can run.
inventory_tuples() {
  local facts kind name locked key row machines callers caller machine
  local -A machines_of=() callers_of=()
  facts=$(inventory_facts) ||
    die "inventory: the manifest and mise.lock gave no inventory, for the reason above"
  while read -r key machines callers; do
    [ -n "$key" ] || continue
    machines_of[$key]=$machines
    callers_of[$key]=$callers
  done <<<"$CONSUMERS"
  while IFS=$'\t' read -r kind name locked; do
    if [ "$kind" = declined ]; then
      row="no_second_source:$name"
      key=$row
    else
      row=$name
      key=${name%-aarch64}
    fi
    if [ "$kind" = row ] && [ "$locked" = locked ]; then
      machines=named
      callers=.github/actions/install-mise:rows
      # A locked tool may also bootstrap another real caller, independently of mise.
      if [ -n "${callers_of[$key]+held}" ]; then callers+=" ${callers_of[$key]}"; fi
    elif [ -n "${callers_of[$key]+held}" ]; then
      machines=${machines_of[$key]}
      callers=${callers_of[$key]}
    else
      printf 'row=%s arch=unknown caller=unknown\n' "$row"
      continue
    fi
    if [ "$machines" = named ]; then
      machines=x86_64
      [ "${row%-aarch64}" = "$row" ] || machines=aarch64
    fi
    for caller in $callers; do
      [ -e "$root/${caller%%:*}" ] ||
        die "inventory: CONSUMERS names the caller $caller for $row, and this tree holds no ${caller%%:*}"
      for machine in ${machines//,/ }; do
        printf 'row=%s arch=%s caller=%s\n' "$row" "$machine" "$caller"
      done
    done
  done <<<"$facts"
}

inventory() {
  [ "$#" -eq 0 ] || die "inventory takes no argument, and this call gave $#"
  local tuples tuple unknown=""
  tuples=$(inventory_tuples)
  printf '%s\n' "$tuples"
  while read -r tuple; do
    case $tuple in
      *" arch=unknown "*) unknown="$unknown ${tuple%% *}" ;;
    esac
  done <<<"$tuples"
  [ -z "$unknown" ] ||
    die "inventory: no caller of this tree installs$unknown, so the matrix holds a tuple no install record can prove: name its callers in CONSUMERS of this script, or pin the tool in mise.toml and mise.lock, from which install-mise's tools: rows installs it"
}

# Each job reads its own records; --machine all keeps the gathered-record comparison explicit.
matrix_report() {
  local selected
  selected=$(uname -m)
  if [ "${1:-}" = --machine ]; then
    [ "$#" -ge 2 ] || die "matrix-report: --machine needs x86_64, aarch64 or all"
    selected=$2
    shift 2
  fi
  case $selected in x86_64 | aarch64 | all) ;; *) die "matrix-report: unknown machine '$selected'" ;; esac
  local -a files=("$@")
  [ "$#" -gt 0 ] || files=("$installs_log")
  local tuples tuple file line reason row machine caller source status rejected=0 unproved=0
  local -A wanted=() known=() proved=()
  local inventory
  inventory=$(inventory_tuples)
  tuples=""
  while IFS= read -r tuple; do
    row=${tuple%% *}
    known[${row#row=}]=held
    if [ "$selected" = all ] || [[ $tuple == *" arch=$selected "* || $tuple == *" arch=unknown "* ]]; then
      tuples+="${tuples:+$'\n'}$tuple"
    fi
  done <<<"$inventory"
  while read -r tuple; do
    case $tuple in
      *" arch=unknown "*) ;;
      *)
        wanted[$tuple]=held
        ;;
    esac
  done <<<"$tuples"

  note "every install record, read against the inventory of the manifest"
  for file in "${files[@]}"; do
    if [ ! -e "$file" ]; then
      [ "$#" -eq 0 ] || die "matrix-report: there is no record file at $file"
      note "there is no $file, so this run recorded no install"
      continue
    fi
    while IFS= read -r line || [ -n "$line" ]; do
      reason=""
      if [[ $line =~ ^row=([^ ]+)\ arch=(x86_64|aarch64)\ caller=([^ ]+)\ source=([^ ]+)\ exit=([0-9]{1,3})\ installed=(/[^ ]*)$ ]]; then
        row=${BASH_REMATCH[1]} machine=${BASH_REMATCH[2]} caller=${BASH_REMATCH[3]}
        source=${BASH_REMATCH[4]} status=${BASH_REMATCH[5]}
        tuple="row=$row arch=$machine caller=$caller"
        if [ -z "${known[$row]+held}" ]; then
          reason="unknown-row"
        elif [ -z "${wanted[$tuple]+held}" ]; then
          reason=wrong-tuple
        # route_of is this shell's one reader of a source word, and it refuses any other word by
        # ending the process it runs in, so it is asked in a subshell of its own.
        elif ! (route_of "$source" matrix-report) > /dev/null 2>&1; then
          reason=no-source
        elif [ "$status" -ne 0 ]; then
          reason=failed
        else
          proved[$tuple]=held
        fi
      else
        reason=malformed
      fi
      if [ -n "$reason" ]; then
        printf 'rejected %s %s\n' "$reason" "$line"
        rejected=$((rejected + 1))
      fi
    done < "$file"
  done

  while read -r tuple; do
    if [ -n "${proved[$tuple]+held}" ]; then
      printf 'proved %s\n' "$tuple"
    else
      printf 'unproved %s\n' "$tuple"
      unproved=$((unproved + 1))
    fi
  done <<<"$tuples"

  if [ "$unproved" -gt 0 ] || [ "$rejected" -gt 0 ]; then
    echo "::error::ci-tools-proof: matrix-report: $unproved tuples of the inventory have no record that proves them and $rejected records were rejected; the lines above marked unproved and rejected name each. A tuple is proved only by the record of an install its own caller ran on its own machine, from a source, that exited 0: a package HEAD, a digest read out of the manifest, a tool found already installed and a failed install each prove nothing." >&2
    exit 1
  fi
  note "every tuple of the inventory has a record that proves it, and no record was rejected"
}

# ---------------------------------------------------------------- record

# A decline has no tools: row, so read its own digest and URL rather than inventing one.
declined_field() {
  python3 - "${CI_TOOLS_MANIFEST:-$root/.github/ci-tools.yaml}" "${1#no_second_source:}" "$2" <<'PY'
import re
import sys
import yaml
with open(sys.argv[1]) as handle:
    entries = yaml.safe_load(handle).get("no_second_source") or []
matches = [entry for entry in entries
           if re.split("[-_]", entry["url"].rsplit("/", 1)[-1], maxsplit=1)[0] == sys.argv[2]]
if len(matches) != 1 or not matches[0].get(sys.argv[3]):
    raise SystemExit("ci-tools-proof: no declined entry/field for " + sys.argv[2])
print(matches[0][sys.argv[3]])
PY
}

record_boundary() {
  local key=$1 value=0 candidate file
  for file in "$record_mark" "$mark"; do
    [ -f "$file" ] || continue
    candidate=$(sed -n "s/^$key=//p" "$file")
    [ -z "$candidate" ] || [ "$candidate" -le "$value" ] || value=$candidate
  done
  if [ "$key" = fault ] && [ -f "$fault_state" ]; then
    candidate=$(sed -n 's/^probed=//p' "$fault_state" | tail -n 1)
    [ -z "$candidate" ] || [ "$candidate" -le "$value" ] || value=$candidate
  fi
  printf '%s\n' "$value"
}

record_source() {
  local row=$1 primary second address host route word observed="" lines candidate corrupt
  if [[ $row == no_second_source:* ]]; then
    address=$(declined_field "$row" url)
    [[ $address == https://github.com/*/releases/download/* ]] ||
      die "record: $row has no known single source at $address"
    [ -f "$work/source-fault-row" ] && [ "$(<"$work/source-fault-row")" = "$row" ] &&
      [ -f "$work/source-fault-mode" ] && [ "$(<"$work/source-fault-mode")" = observe ] &&
      [ -f "$work/source-fault-hit" ] && [ "$(<"$work/source-fault-hit")" = "observed $row" ] ||
      die "record: no successful download observation for $row in this install"
    printf 'github-release\n'
    return
  fi
  ci_tools_source_name "$row" primary > /dev/null
  primary=$(ci_tools_source_name "$row" primary)
  second=$(ci_tools_source_name "$row" second)
  if [ -f "$origin_log" ]; then
    lines=$(awk -v skip="$(record_boundary origin)" -v row="$row" \
      'NR > skip && $1 == "GET" && $3 == "row=" row && $5 == "status=200" { print }' "$origin_log")
    while read -r _ address _ corrupt _; do
      [ -n "$address" ] || continue
      [ "$corrupt" = corrupt=no ] || die "record: $row received corrupted bytes from the origin"
      route=${address#/}
      route="/${route%%/*}/"
      word=""
      for candidate in "$primary" "$second"; do
        [ "$(route_of "$candidate" record)" != "$route" ] || word=$candidate
      done
      [ -n "$word" ] || die "record: $row was served on unknown route $route"
      [ -z "$observed" ] || [ "$observed" = "$word" ] ||
        die "record: more than one source served $row during this install"
      observed=$word
    done <<<"$lines"
  fi
  if [ -n "$observed" ]; then
    printf '%s\n' "$observed"
    return
  fi
  address=$(ci_tools_field "$row" primary)
  host=${address#*://}
  host=${host%%/*}
  # Empty primaries are fetched by the third-party installer. Its actual refused request,
  # rather than a URL invented here, is the reading that sends it to its declared alternate.
  if [ -f "$fault_log" ] && awk -v skip="$(record_boundary fault)" -v host="$host" '
    NR > skip && $2 == "504" {
      target=$4; sub(/^https?:\/\//, "", target); sub(/[:\/].*$/, "", target)
      if (host == "" || target == host) found=1
    }
    END { exit !found }' "$fault_log"; then
    printf '%s\n' "$second"
  else
    die "record: no observation says which source served $row during this install: the origin served it on no route and the fault proxy refused none of its primary requests, and a healthy-looking install read from the real hosts can be the primary or, after an unseen outage, its alternate; route the caller through the origin's seams or read it under the fault"
  fi
}

record() {
  local outcome="" expected="" index=-1 i machine source file mode executable tuple records="" pinned
  local -a rows=() callers=() installed=() answers=() versions=() archives=() members=() modes=() runnable=()
  while [ "$#" -gt 0 ]; do
    case $1 in
      --outcome) outcome=$2; shift 2 ;;
      --expect-source) expected=$2; shift 2 ;;
      --row)
        index=$((index + 1)); rows[index]=$2; callers[index]=""; installed[index]=""
        answers[index]=""; versions[index]=""; archives[index]=""; members[index]=""
        modes[index]=""; runnable[index]=false; shift 2 ;;
      --caller | --installed | --answers | --pinned | --mode | --member | --executable)
        [ "$index" -ge 0 ] || die "record: $1 needs a preceding --row"
        case $1 in
          --caller) callers[index]=$2; shift 2 ;;
          --installed) installed[index]=$2; shift 2 ;;
          --answers) answers[index]=$2; runnable[index]=true; shift 2 ;;
          --pinned) versions[index]=$2; shift 2 ;;
          --mode) modes[index]=$2; shift 2 ;;
          --member) archives[index]=$2; members[index]=$3; shift 3 ;;
          --executable) runnable[index]=true; shift ;;
        esac ;;
      *) die "record: unknown argument '$1'" ;;
    esac
  done
  [ -n "$outcome" ] || die "record: --outcome is required"
  [ "$index" -ge 0 ] || die "record: at least one --row is required"
  case $outcome in
    success) ;;
    failure | skipped | cancelled)
      note "record: outcome=$outcome; no successful install to record"
      return ;;
    *) die "record: unknown outcome '$outcome'" ;;
  esac
  machine=$(uname -m)
  local inventory
  inventory=$(inventory_tuples)
  for ((i=0; i<=index; i++)); do
    tuple="row=${rows[i]} arch=$machine caller=${callers[i]}"
    grep -Fxq -- "$tuple" <<<"$inventory" || die "record: no inventory tuple $tuple"
    file=${installed[i]}
    [[ $file == /* && $file != *[[:space:]]* ]] || die "record: installed path must be absolute without whitespace: $file"
    [ -f "$file" ] || die "record: no installed object at $file"
    if [ -f "$record_mark" ] && [ -z "$(find -L "$file" -maxdepth 0 -cnewer "$record_mark" -print)" ]; then
      die "record: $file predates this install window; an existing installation proves no fetch"
    fi
    mode=$(stat -Lc '%a' -- "$file")
    executable=no
    [ ! -x "$file" ] || executable=yes
    note "record: $tuple installed=$file mode=$mode executable=$executable"
    [ -z "${modes[i]}" ] || [ "$mode" = "${modes[i]}" ] ||
      die "record: $file mode=$mode, expected ${modes[i]}"
    [ "${runnable[i]}" = false ] || [ -x "$file" ] || die "record: $file is not executable"
    source=$(record_source "${rows[i]}")
    [ -z "$expected" ] || [ "$source" = "$expected" ] ||
      die "record: ${rows[i]} source=$source, expected $expected"
    if [ -n "${answers[i]}" ]; then
      [ -z "${archives[i]}" ] || die "record: --answers and --member are alternatives"
      pinned=${versions[i]}
      if [ -z "$pinned" ]; then pinned=$(ci_tools_field "${rows[i]}" version); fi
      [ -n "$pinned" ] || die "record: no pinned version for ${rows[i]}"
      printf '%s answers %q, pinned %s\n' "$file" "${answers[i]}" "$pinned"
      version_matches "${answers[i]}" "$pinned" || die "record: $file answers another version"
    elif [ -n "${archives[i]}" ]; then
      held_member "${rows[i]}" "${archives[i]}" "${members[i]}" "$file"
    elif [[ ${rows[i]} == no_second_source:* ]]; then
      ci_tools__verify_as "${rows[i]}" "$file" "$source" "$(declined_field "${rows[i]}" digest)" "the declared single-source archive"
    else
      ci_tools_verify "${rows[i]}" "$file" "$source"
    fi
    records+="$tuple source=$source exit=0 installed=$file"$'\n'
  done
  mkdir -p "$work"
  printf '%s' "$records" | tee -a "$installs_log"
  {
    printf 'origin=%s\n' "$([ -f "$origin_log" ] && wc -l < "$origin_log" || echo 0)"
    printf 'fault=%s\n' "$([ -f "$fault_log" ] && wc -l < "$fault_log" || echo 0)"
  } > "$record_mark"
}

# ---------------------------------------------------------------- model tools

model_tools() {
  [ "$#" -gt 0 ] || die "model-tools needs a tools directory"
  local directory=$1 java=false run=false consumer="" outcome="" expected="" suffix=""
  shift
  while [ "$#" -gt 0 ]; do
    case $1 in
      --java) java=true; shift ;;
      --run) run=true; shift ;;
      --through) consumer=$2; shift 2 ;;
      --outcome) outcome=$2; shift 2 ;;
      --expect-source) expected=$2; shift 2 ;;
      *) die "model-tools: unknown argument '$1'" ;;
    esac
  done
  case $(uname -m) in x86_64) ;; aarch64) suffix=-aarch64 ;; *) die "model-tools: unsupported machine" ;; esac
  mkdir -p "$directory" "$work"
  directory=$(realpath "$directory")
  local qrow=quint$suffix erow=quint-evaluator$suffix jrow=temurin-jre$suffix crow=conftest$suffix
  local qversion eversion jversion aversion apalache_answer quint home jre apalache output stderr expected_file row marker file key value
  # These rows are read again for their marker digests. Prime them in this shell so those
  # command substitutions reuse the row, preserving the original first-read order.
  ci_tools_field "$qrow" version > /dev/null
  qversion=$(ci_tools_field "$qrow" version)
  ci_tools_field "$erow" version > /dev/null
  eversion=$(ci_tools_field "$erow" version)
  jversion=$(ci_tools_field "$jrow" version); aversion=$(ci_tools_field apalache version)
  quint="$directory/quint-$qversion/quint"; home="$directory/quint-home"
  jre="$directory/jre-$jversion"; apalache="$home/apalache-dist-$aversion/apalache"
  output="$work/model-tools.stdout"; stderr="$work/model-tools.stderr"; expected_file="$work/model-tools.expected"
  printf 'QUINT=%s\nQUINT_VERSION=%s\nQUINT_HOME=%s\nQUINT_EVALUATOR_VERSION=%s\n' \
    "$quint" "$qversion" "$home" "$eversion" > "$expected_file"
  if $java; then printf 'JAVA_HOME=%s\nAPALACHE_VERSION=%s\n' "$jre" "$aversion" >> "$expected_file"; fi
  local -a args=() rows=("$qrow" "$erow") paths=("$directory/quint-$qversion" "$home/rust-evaluator-v$eversion") warm=()
  if $java; then args+=(--java); rows+=("$jrow" apalache); paths+=("$jre" "$home/apalache-dist-$aversion"); fi
  local i before=0 lines
  [ ! -f "$origin_log" ] || before=$(wc -l < "$origin_log")
  for ((i=0; i<${#rows[@]}; i++)); do
    warm[i]=false
    [ ! -f "${paths[i]}/.ci-tools-${rows[i]}" ] || warm[i]=true
  done
  if $run || [ -n "$consumer" ]; then
    if [ -n "$consumer" ]; then
      MODELS_TOOLS_DIR="$directory" "$consumer" tools "${args[@]}" > "$output" 2> "$stderr"
    else
      local prepared
      prepared=$(bash "$root/.github/actions/install-model-tools/prepare-conftest.sh" "$directory/.prerequisites" 2> "$stderr")
      CI_TOOLS_CONFTEST="$prepared" bash "$root/.github/actions/install-model-tools/install.sh" "${args[@]}" "$directory" > "$output" 2>> "$stderr"
    fi
    cat "$stderr" >&2
    cmp -s "$expected_file" "$output" || die "model-tools: stdout is not the exact ordered assignments (captured at $output)"
    cat "$output"
    for ((i=0; i<${#rows[@]}; i++)); do
      row=${rows[i]}
      if [ "${warm[i]}" = true ]; then
        grep -Eq "^install-model-tools: $row .*: existing-install, already installed; nothing to install$" "$stderr" ||
          die "model-tools: $row did not reuse its marker"
        if [ -f "$origin_log" ]; then
          lines=$(awk -v skip="$before" -v row="$row" 'NR > skip && $1=="GET" && $3=="row=" row {print}' "$origin_log")
          [ -z "$lines" ] || die "model-tools: warm $row fetched again"
        fi
      else
        grep -Eq "^ci-tools: $row: [^ ]+ served the bytes, sha256 " "$stderr" ||
          die "model-tools: $row has no fetch diagnostic on stderr"
      fi
    done
  else
    while IFS='=' read -r key value; do
      [ "${!key:-}" = "$value" ] || die "model-tools: action omitted or changed $key"
    done < "$expected_file"
    [ "$(command -v quint)" = "$quint" ] || die "model-tools: action did not put its Quint on PATH"
  fi
  local prerequisite_cache="$directory/.prerequisites"
  if ! $run && [ -z "$consumer" ]; then prerequisite_cache="$RUNNER_TEMP/model-tools-prerequisites"; fi
  local prerequisite
  prerequisite="$prerequisite_cache/$crow-$(ci_tools_digest "$crow")"
  [ -x "$prerequisite" ] && [ "$(stat -Lc '%a' "$prerequisite")" = 755 ] ||
    die "model-tools: prepared Conftest is missing or not mode 755"
  # A successful record validates this same archive/member before appending any tuple.
  # Every other mode still needs this independent readback, even when record will skip it.
  if [ "$outcome" != success ]; then
    held_member "$crow" "$(payload_path "$crow")" conftest "$prerequisite"
  fi
  for ((i=0; i<${#rows[@]}; i++)); do
    marker="${paths[i]}/.ci-tools-${rows[i]}"
    [ -f "$marker" ] && [ "$(<"$marker")" = "$(ci_tools_digest "${rows[i]}")" ] ||
      die "model-tools: wrong or missing marker $marker"
    note "$marker holds $(<"$marker")"
  done
  local -a executables=("$quint" "$home/rust-evaluator-v$eversion/quint_evaluator")
  if $java; then executables+=("$jre/bin/java" "$apalache/bin/apalache-mc"); fi
  for file in "${executables[@]}"; do
    [ -x "$file" ] && [ "$(stat -Lc '%a' "$file")" = 755 ] || die "model-tools: $file is not mode 755 executable"
    note "$file mode=755 executable=yes"
  done
  [ "$("$quint" --version)" = "$qversion" ] || die "model-tools: Quint version mismatch"
  if $java; then
    [ -f "$apalache/lib/apalache.jar" ] && [ "$(stat -Lc '%a' "$apalache/lib/apalache.jar")" = 644 ] ||
      die "model-tools: no mode 644 Apalache jar"
    "$jre/bin/java" -version > "$work/java.stdout" 2> "$work/java.stderr"
    grep -Fq "\"$jversion\"" "$work/java.stderr" || die "model-tools: JRE version mismatch"
    [ ! -s "$work/java.stdout" ] || die "model-tools: java version moved to stdout"
    apalache_answer=$(JAVA_HOME="$jre" PATH="$jre/bin:$PATH" "$apalache/bin/apalache-mc" version)
    [ "$apalache_answer" = "$aversion" ] ||
      die "model-tools: Apalache version mismatch"
    bash -c 'source "$1"; ci_tools_field apalache version' ci-tools "$root/.github/scripts/ci-tools.sh" \
      > "$work/apalache.stdout" 2> "$work/apalache.stderr"
    printf '%s\n' "$aversion" > "$work/apalache.expected"
    cmp -s "$work/apalache.expected" "$work/apalache.stdout" && [ ! -s "$work/apalache.stderr" ] ||
      die "model-tools: Apalache reader child did not print only the version"
  fi
  if [ -n "$outcome" ]; then
    local caller=.github/actions/install-model-tools
    $java && caller+=:java
    local -a records=(--outcome "$outcome" --expect-source "$expected"
      --row "$qrow" --caller "$caller" --installed "$quint" --mode 755 --executable
      --row "$erow" --caller "$caller" --installed "$home/rust-evaluator-v$eversion/quint_evaluator"
      --member "$(payload_path "$erow")" quint_evaluator --mode 755 --executable)
    records+=(--row "$crow" --caller "$caller" --installed "$prerequisite"
      --member "$(payload_path "$crow")" conftest --mode 755 --executable)
    if $java; then
      records+=(--row "$jrow" --caller "$caller" --installed "$jre/bin/java"
        --answers "$(<"$work/java.stderr")" --mode 755
        --row apalache --caller "$caller" --installed "$apalache/bin/apalache-mc" --answers "$apalache_answer" --mode 755)
    fi
    record "${records[@]}"
  fi
}

mask_avx2() {
  [ "$#" -eq 0 ] && [ "$(uname -m)" = x86_64 ] || die "mask-avx2 takes no arguments on x86_64"
  [ ! -e "$masked_cpuinfo" ] || die "mask-avx2: an earlier mask was not removed"
  mkdir -p "$work"
  sed 's/avx2//g' /proc/cpuinfo > "$masked_cpuinfo"
  sudo mount --bind "$masked_cpuinfo" /proc/cpuinfo
  ! grep -q avx2 /proc/cpuinfo || die "mask-avx2: host detection still sees avx2"
}

unmask_avx2() {
  [ "$#" -eq 0 ] || die "unmask-avx2 takes no arguments"
  [ -e "$masked_cpuinfo" ] || return 0
  sudo umount /proc/cpuinfo
  rm -- "$masked_cpuinfo"
}

installed_zsh() {
  [ "$#" -eq 1 ] || die "installed-zsh needs --absent, --installed or --existing"
  local file digest installs count=0
  if [ "$1" = --absent ]; then
    mkdir -p "$work/hidden-zsh"
    while file=$(command -v zsh); do
      count=$((count + 1))
      move_as_owner "$file" "$work/hidden-zsh/$count"
      hash -r
    done
    note "no zsh resolves on PATH; hid $count runner binaries for the package-path proof"
    return
  fi
  file=$(command -v zsh) || die "installed-zsh: no zsh"
  "$file" --version
  dpkg-query -W -f='${Package} ${Status} ${Version}\n' zsh zsh-common
  [ "$(dpkg-query -W -f='${Status}\n' zsh zsh-common | sort -u)" = "install ok installed" ] ||
    die "installed-zsh: packages are not installed"
  digest=$(sha256sum "$file"); digest=${digest%% *}
  installs=$(grep -cE ' (install|upgrade) zsh(-common)?:' /var/log/dpkg.log || true)
  case $1 in
    --installed) printf '%s %s %s\n' "$file" "$digest" "$installs" > "$zsh_state" ;;
    --existing)
      [ -f "$zsh_state" ] && [ "$(<"$zsh_state")" = "$file $digest $installs" ] ||
        die "installed-zsh: existing path changed zsh or installed packages" ;;
    *) die "installed-zsh: unknown argument '$1'" ;;
  esac
}

source_fault_start() {
  [ "$#" -ge 1 ] && [ "$#" -le 2 ] || die "source-fault-start needs omp or gitleaks and optional --observe"
  local name=$1 mode=corrupt url real pin owner repo version digest
  if [ "$#" -eq 2 ]; then
    [ "$2" = --observe ] || die "source-fault-start: unknown option $2"
    mode=observe
  fi
  mkdir -p "$work"
  if [ -f "$work/source-fault-real-curl" ]; then
    real=$(<"$work/source-fault-real-curl")
  else
    real=$(command -v curl)
    printf '%s\n' "$real" > "$work/source-fault-real-curl"
  fi
  mkdir -p "$work/source-fault-bin"
  case $name in
    omp)
      pin=$(<"$root/.omp-pin"); repo=${pin#github:}; version=${repo##*@}; repo=${repo%@*}
      owner=${repo%%/*}; repo=${repo#*/}
      url=$(declined_field no_second_source:omp url)
      url=${url//'${owner}'/"$owner"}
      url=${url//'${repo}'/"$repo"}
      url=${url//'${tag}'/"v$version"} ;;
    gitleaks)
      url=$(declined_field no_second_source:gitleaks url)
      digest=$(declined_field no_second_source:gitleaks digest)
      if [ "$mode" = corrupt ]; then
        mv -- "${RUNNER_TEMP}/release-push-gitleaks-$digest.tar.gz" "$work/gitleaks-cache"
      fi ;;
    *) die "source-fault-start: unknown decline $name" ;;
  esac
  printf '%s\n' "$url" > "$work/source-fault-url"
  printf '%s\n' "no_second_source:$name" > "$work/source-fault-row"
  printf '%s\n' "$mode" > "$work/source-fault-mode"
  date +%s > "$work/source-fault-started"
  rm -f "$work/source-fault-hit"
  {
    printf '#!/usr/bin/env bash\nset -euo pipefail\nreal=%q\nwork=%q\n' "$real" "$work"
    cat <<'SH'
output="" previous=""
for argument in "$@"; do
  case $previous in -o | --output) output=$argument ;; esac
  previous=$argument
done
"$real" "$@"
if [ -f "$work/source-fault-url" ]; then
  target=$(<"$work/source-fault-url")
  for argument in "$@"; do
    if [ "$argument" = "$target" ]; then
      [ -n "$output" ] || exit 1
      if [ "$(<"$work/source-fault-mode")" = observe ]; then
        printf 'observed %s\n' "$(<"$work/source-fault-row")" > "$work/source-fault-hit"
        break
      fi
      python3 - "$output" <<'PY'
import sys
with open(sys.argv[1], "r+b") as handle:
    handle.seek(-1, 2)
    byte = handle.read(1)
    handle.seek(-1, 2)
    handle.write(bytes([byte[0] ^ 1]))
PY
      printf 'changed received bytes\n' > "$work/source-fault-hit"
    fi
  done
fi
SH
  } > "$work/source-fault-bin/curl"
  chmod 755 "$work/source-fault-bin/curl"
  printf '%s\n' "$work/source-fault-bin" >> "${GITHUB_PATH:?source-fault-start needs GITHUB_PATH}"
}

source_fault_stop() {
  [ "$#" -eq 2 ] || die "source-fault-stop needs a decline and its step outcome"
  local name=$1 outcome=$2 problems="" elapsed digest mode
  mode=$(<"$work/source-fault-mode")
  elapsed=$(($(date +%s) - $(<"$work/source-fault-started")))
  if [ "$mode" = observe ]; then
    [ "$outcome" = success ] || problems+=" outcome=$outcome"
    [ -f "$work/source-fault-hit" ] &&
      [ "$(<"$work/source-fault-hit")" = "observed no_second_source:$name" ] ||
      problems+=" no-download-observation"
    rm -f "$work/source-fault-url" "$work/source-fault-hit"
    [ "$elapsed" -lt "$INSTALL_BOUND" ] || problems+=" elapsed=${elapsed}s"
    [ -z "$problems" ] || die "source-fault-stop:$problems"
    note "$name successful single-source download observed in ${elapsed}s"
    return
  fi
  [ "$outcome" = failure ] || problems+=" outcome=$outcome"
  [ "$elapsed" -lt "$INSTALL_BOUND" ] || problems+=" elapsed=${elapsed}s"
  [ -s "$work/source-fault-hit" ] || problems+=" no-changed-byte-receipt"
  rm -f "$work/source-fault-url"
  case $name in
    omp)
      [ ! -e "$RUNNER_TEMP/omp/bin/omp" ] && [ ! -e "$RUNNER_TEMP/omp.tar.gz" ] ||
        problems+=" refused-omp-left-installed" ;;
    gitleaks)
      digest=$(declined_field no_second_source:gitleaks digest)
      [ ! -e "$RUNNER_TEMP/release-push-gitleaks-$digest.tar.gz" ] ||
        problems+=" refused-gitleaks-left-cached"
      mv -- "$work/gitleaks-cache" "$RUNNER_TEMP/release-push-gitleaks-$digest.tar.gz" ;;
    *) die "source-fault-stop: unknown decline $name" ;;
  esac
  note "$name checksum refusal: outcome=$outcome elapsed=${elapsed}s; no successful install record"
  [ -z "$problems" ] || die "source-fault-stop:$problems"
}

model_consumer_control() {
  [ "$#" -eq 2 ] || die "model-consumer-control needs models and warm tools"
  local consumer=$1 directory=$2 fixture status kind expected crow=conftest prepared archive before
  case $(uname -m) in x86_64) ;; aarch64) crow+=-aarch64 ;; *) die "model-consumer-control: unsupported machine" ;; esac
  fixture=$(mktemp -d "$work/model-consumer-control.XXXXXX")
  mkdir -p "$fixture/.github/actions" "$fixture/.github/scripts" "$fixture/tools" "$fixture/rules/conftest"
  cp "$root/tools/go.mod" "$fixture/tools/go.mod"
  cp "$root/.github/ci-tools.yaml" "$fixture/.github/ci-tools.yaml"
  cp "$root/.github/scripts/ci-tools.sh" "$fixture/.github/scripts/ci-tools.sh"
  cp -R "$root/.github/actions/install-model-tools" "$fixture/.github/actions/install-model-tools"
  cp -R "$root/rules/conftest/quint-pairing" "$fixture/rules/conftest/quint-pairing"
  # Start with a missing prerequisite cache and restore only through real verified preparation.
  prepared=$(bash "$fixture/.github/actions/install-model-tools/prepare-conftest.sh" "$fixture/model-tools/.prerequisites")
  held_member "$crow" "$(payload_path "$crow")" conftest "$prepared"
  before=$(wc -l < "$origin_log")
  for kind in absent corrupt; do
    local engine=""
    if [ "$kind" = corrupt ]; then
      engine="$fixture/broken-conftest"
      : > "$engine"
      chmod 755 "$engine"
    fi
    status=0
    CI_TOOLS_CONFTEST="$engine" bash "$fixture/.github/actions/install-model-tools/install.sh" "$fixture/not-installed" \
      > "$fixture/stdout" 2> "$fixture/stderr" || status=$?
    expected=CI_TOOLS_CONFTEST
    if [ "$kind" = corrupt ]; then expected='evaluation failed'; fi
    [ "$status" -eq 1 ] && [ ! -s "$fixture/stdout" ] && [ ! -e "$fixture/not-installed" ] &&
      grep -Fq "$expected" "$fixture/stderr" ||
      die "model-consumer-control: $kind prepared engine did not refuse before model installation"
    note "$kind prerequisite refused by the direct caller (exit=$status, stdout empty, model target absent)"
  done
  archive="$prepared.tar.gz"
  printf 'corrupt prerequisite archive\n' > "$archive"
  status=0
  (cd "$fixture" && MODELS_TOOLS_DIR="$fixture/model-tools" "$consumer" tools --java) \
    > "$fixture/stdout" 2> "$fixture/stderr" || status=$?
  [ "$status" -eq 1 ] && [ ! -s "$fixture/stdout" ] &&
    grep -Fq 'model tools prerequisite preparation exited 1' "$fixture/stderr" &&
    grep -Fq 'not the pinned ones' "$fixture/stderr" &&
    [ ! -d "$fixture/model-tools/quint-home" ] &&
    [ "$(wc -l < "$origin_log")" -eq "$before" ] ||
    die "model-consumer-control: corrupt cached prerequisite was not a preparation-stage refusal without downloads"
  note "real models consumer refused corrupt cached prerequisite (exit=$status, stdout empty, no model payload)"
  rm -- "$archive"
  prepared=$(bash "$fixture/.github/actions/install-model-tools/prepare-conftest.sh" "$fixture/model-tools/.prerequisites")
  held_member "$crow" "$(payload_path "$crow")" conftest "$prepared"
  for kind in diagnostic omitted; do
    status=0
    if [ "$kind" = diagnostic ]; then
      printf '%s\n' 'printf "%s\n" "unexpected fetch diagnostic"' >> "$fixture/.github/actions/install-model-tools/install.sh"
      expected='unexpected model tools installer output'
    else
      mv "$fixture/.github/actions/install-model-tools/install.sh" "$fixture/.github/actions/install-model-tools/installer-body.sh"
      cat > "$fixture/.github/actions/install-model-tools/install.sh" <<'BASH'
set -euo pipefail
output=$(bash "$(dirname -- "$0")/installer-body.sh" "$@")
while IFS= read -r line; do
  if [[ $line != QUINT=* ]]; then printf '%s\n' "$line"; fi
done <<< "$output"
BASH
      expected='model tools installer omitted QUINT'
    fi
    (cd "$fixture" && MODELS_TOOLS_DIR="$directory" "$consumer" tools --java) \
      > "$fixture/stdout" 2> "$fixture/stderr" || status=$?
    [ "$status" -ne 0 ] && [ ! -s "$fixture/stdout" ] &&
      grep -Fq "$expected" "$fixture/stderr" ||
      die "model-consumer-control: real consumer did not refuse $kind output after preparation"
    note "real models consumer refused $kind output (exit=$status, stdout empty)"
    if [ "$kind" = diagnostic ]; then
      rm -- "$fixture/.github/actions/install-model-tools/install.sh"
      cp "$root/.github/actions/install-model-tools/install.sh" "$fixture/.github/actions/install-model-tools/install.sh"
    fi
  done
  rm -rf -- "$fixture"
}

# ---------------------------------------------------------------- registry proofs

registry_proof() {
  local mode=$1 binary="" base_helper="" base_ref=""
  shift
  while [ "$#" -gt 0 ]; do
    case $1 in
      --registry-binary | --base-helper | --base-ref)
        [ "$#" -ge 2 ] && [ -n "$2" ] || die "$mode: $1 needs a value"
        case $1 in
          --registry-binary) [ "$mode" = registry ] || die "$mode takes no --registry-binary"; binary=$2 ;;
          --base-helper) base_helper=$2 ;;
          --base-ref) base_ref=$2 ;;
        esac
        shift 2 ;;
      *) die "$mode: unknown argument '$1'" ;;
    esac
  done
  [ -z "$base_helper" ] || [ -z "$base_ref" ] || die "$mode: choose --base-helper or --base-ref"
  if [ "$mode" = registry ]; then
    [ -n "$binary" ] && [ -f "$binary" ] && [ -x "$binary" ] ||
      die "registry: --registry-binary must name the prepared Distribution v3.0.0 executable"
    local expected actual
    case "$(uname -s)/$(uname -m)" in
      Linux/x86_64) expected=7e293ee23c59f5f0e5ba162e483af1ce1bca074891d769302bd2cffefbe4363b ;;
      Linux/aarch64 | Linux/arm64) expected=8d39d27666a181c4bd6078e0c2eb0d496af54186e72719dd10b622710f6c09ef ;;
      *) die "registry: no pinned executable for this platform" ;;
    esac
    actual=$(sha256sum -- "$binary"); actual=${actual%% *}
    [ "$actual" = "$expected" ] || die "registry: executable SHA-256 mismatch; expected $expected, read $actual; nothing executed"
    binary=$(realpath "$binary")
  else
    [ -n "${GITHUB_ACTOR:-}" ] && [ -n "${GITHUB_TOKEN:-}" ] ||
      die "registry-roundtrip requires ci-images' existing GITHUB_ACTOR and GITHUB_TOKEN route"
    [[ ${GITHUB_RUN_ID:-} =~ ^[0-9]+$ && ${GITHUB_RUN_ATTEMPT:-} =~ ^[0-9]+$ ]] ||
      die "registry-roundtrip requires numeric GITHUB_RUN_ID and GITHUB_RUN_ATTEMPT"
  fi
  python3 - "$root" "$mode" "$binary" "$base_helper" "$base_ref" <<'PY'
import base64
import hashlib
import http.client
import http.server
import io
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
import threading
import time
import urllib.parse
import uuid
import yaml

root, mode, binary, base_helper, base_ref = sys.argv[1:]
root = Path(root)
scripts = root / ".github/scripts"
evidence = Path(tempfile.mkdtemp(prefix=mode + ".", dir=os.environ.get("RUNNER_TEMP") or
                               os.environ.get("TMPDIR") or "/tmp"))
print(f"{mode}: evidence={evidence}", flush=True)
manifest_path = Path(os.environ.get("CI_TOOLS_MANIFEST") or root / ".github/ci-tools.yaml")
document = yaml.safe_load(manifest_path.read_text())
oras_row = "oras-aarch64" if os.uname().machine in ("aarch64", "arm64") else "oras"
bootstrap = next(row.copy() for row in document["tools"] if row["name"] == oras_row)
helper = scripts / "ci-tools.sh"
copier = scripts / "mirror-ci-tools.sh"
servers, threads = [], []
registry_process = None
failures = []
requests = []
phase = "preparation"
fault = {}
assets = {}
canaries = []
local = mode == "registry"
package = "example/registry-proof/ci" if local else document["registry"].split("/", 1)[1]
registry = "ghcr.io/" + package if local else document["registry"]
front_base = ""
observed_clients = set()
backend_port = None
store = evidence / "store"

def sha(data):
    return hashlib.sha256(data).hexdigest()

def require(condition, message):
    if not condition:
        raise AssertionError(message)

def safe(text):
    # Signed query strings, including Distribution's upload state, are never evidence.
    text = re.sub(r"(https?://[^\s?\"']+)\?[^\s\"']*", r"\1?<query-omitted>", text)
    for value in canaries:
        text = text.replace(value, "<credential-omitted>")
    return text

def save(path, text):
    leaked = any(value in text for value in canaries)
    (evidence / path).write_text(safe(text))
    require(not leaked, "credential canary reached " + str(path))

def command(args, env=None, cwd=root):
    result = subprocess.run(args, cwd=cwd, env=env, stdout=subprocess.PIPE,
                            stderr=subprocess.STDOUT, text=True)
    return result.returncode, result.stdout

def shell(source, body, args=(), env=None):
    return command(["bash", "-c", 'source "$1"; shift; ' + body,
                    "registry-proof", str(source), *map(str, args)], env)

def anonymous(env):
    env = env.copy()
    env.pop("GITHUB_TOKEN", None)
    env.pop("GITHUB_ACTOR", None)
    return env

def base_consumer():
    if base_helper:
        source = Path(base_helper).resolve()
        require(source.is_file(), "base helper is missing")
        text = source.read_text()
        identity = str(source)
    else:
        ref = base_ref
        if not ref:
            if os.environ.get("GITHUB_ACTIONS") == "true":
                code, ref = command(["bash", str(scripts / "edited-migrations-base.sh")])
                require(code == 0, "could not fetch the CI comparison base: " + safe(ref))
                ref = ref.strip().splitlines()[-1]
            else:
                code, ref = command(["git", "merge-base", "HEAD", "origin/main"])
                require(code == 0, "base unavailable; supply --base-helper or --base-ref")
                ref = ref.strip()
        code, merge = command(["git", "merge-base", "HEAD", ref])
        require(code == 0, "cannot resolve comparison merge base")
        identity = merge.strip()
        code, text = command(["git", "show", identity + ":.github/scripts/ci-tools.sh"])
        require(code == 0, "base consumer unavailable; supply --base-helper")
    require("ci_tools_fetch_fallback()" in text, "base has no supported fallback interface")
    target = evidence / "base-ci-tools.sh"
    target.write_text(text)
    (evidence / "base-identity").write_text(identity + "\n")
    return target

def record(method, path, status, headers, response, source="front"):
    item = dict(phase=phase, source=source, method=method, path=urllib.parse.urlsplit(path).path,
                status=status, authorization=bool(headers.get("Authorization")),
                digest=response.get("Docker-Content-Digest", ""),
                media=response.get("Content-Type", ""))
    if "Location" in response:
        try:
            location = urllib.parse.urlsplit(response["Location"])
            item["location"] = ("absolute" if location.netloc else "relative")
            item["location_query"] = bool(location.query)
        except ValueError:
            item["location"] = "malformed"
    requests.append(item)
    with (evidence / "requests.jsonl").open("a") as output:
        output.write(json.dumps(item, sort_keys=True) + "\n")

def backend(method, path, body=b"", headers=None):
    connection = http.client.HTTPConnection("127.0.0.1", backend_port, timeout=10)
    connection.request(method, path, body, headers or {})
    response = connection.getresponse()
    result = response.status, dict(response.getheaders()), response.read()
    connection.close()
    return result

class Front(http.server.BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def body(self):
        if self.headers.get("Transfer-Encoding", "").lower() != "chunked":
            return self.rfile.read(int(self.headers.get("Content-Length", 0)))
        # Preserve chunk framing as well as bytes when forwarding an upload.
        parts = []
        while True:
            line = self.rfile.readline()
            parts.append(line)
            size = int(line.split(b";", 1)[0], 16)
            if not size:
                while True:
                    trailer = self.rfile.readline()
                    parts.append(trailer)
                    if trailer == b"\r\n":
                        return b"".join(parts)
            parts.append(self.rfile.read(size + 2))

    def handle_request(self):
        path = urllib.parse.urlsplit(self.path).path
        body = self.body()
        if local and path == "/token":
            data = json.dumps({"token": dummy_pull}).encode()
            status, headers = 200, {"Content-Type": "application/json", "Content-Length": str(len(data))}
        elif path in assets:
            value = assets[path]
            status, data = (404, b"") if value is None else (200, value)
            headers = {"Content-Length": str(len(data))}
        elif local and path.startswith("/v2/"):
            matched = (fault.get("method") == self.command and
                       re.search(fault.get("path", r"(?!)"), path))
            if matched and fault.get("status") == "disconnect":
                record(self.command, self.path, 0, self.headers, {})
                self.close_connection = True
                return
            if matched and fault.get("status") == "malformed":
                record(self.command, self.path, 0, self.headers, {})
                self.wfile.write(b"not an HTTP response\r\n\r\n")
                self.close_connection = True
                return
            if matched and isinstance(fault.get("status"), int):
                status, headers, data = fault["status"], {"Content-Length": "0"}, b""
            else:
                connection = http.client.HTTPConnection("127.0.0.1", backend_port, timeout=10)
                connection.putrequest(self.command, self.path, skip_host=True, skip_accept_encoding=True)
                for key, value in self.headers.items():
                    connection.putheader(key, value)
                connection.endheaders(body)
                response = connection.getresponse()
                status, headers, data = response.status, dict(response.getheaders()), response.read()
                connection.close()
                if matched and fault.get("location") and status == 202:
                    headers["Location"] = "http://[invalid"
                if (fault.get("delete_after") == path and self.command == "PUT" and status == 201):
                    digest = json.loads(body)["layers"][0]["digest"]
                    deletion = "/v2/" + package + "/blobs/" + digest
                    deleted, dh, _ = backend("DELETE", deletion)
                    record("DELETE", deletion, deleted, {}, dh, "owned-fault")
                    require(deleted == 202, "post-fill owned blob deletion failed")
                    fault.pop("delete_after")
        else:
            status, headers, data = 404, {"Content-Length": "0"}, b""
        record(self.command, self.path, status, self.headers, headers,
               "front" if local else "fixture-origin")
        self.send_response(status)
        for key, value in headers.items():
            if key.lower() not in ("connection", "transfer-encoding", "server", "date"):
                self.send_header(key, value)
        self.end_headers()
        if self.command != "HEAD":
            self.wfile.write(data)

    do_GET = do_HEAD = do_POST = do_PATCH = do_PUT = do_DELETE = handle_request

def start_front():
    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Front)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    servers.append(server)
    return "http://127.0.0.1:" + str(server.server_port)

def api(method, path, body=None):
    connection = http.client.HTTPConnection(urllib.parse.urlsplit(front_base).netloc, timeout=10)
    connection.request(method, "/v2/" + package + path, body,
                       {"Accept": "application/vnd.oci.image.manifest.v1+json"})
    response = connection.getresponse()
    result = response.status, dict(response.getheaders()), response.read()
    connection.close()
    return result

def row(name, member=False):
    data = ("unique disposable registry payload " + name + " " + uuid.uuid4().hex + "\n").encode()
    title = "probe" if member else name + ".tar.gz"
    url = bootstrap["primary"].rsplit("/", 1)[0] + "/" + name + ".tar.gz"
    value = data
    if member:
        buffer = io.BytesIO()
        with tarfile.open(fileobj=buffer, mode="w:gz") as archive:
            entry = tarfile.TarInfo("bin/probe")
            entry.size = len(data)
            archive.addfile(entry, io.BytesIO(data))
        value = buffer.getvalue()
    assets[urllib.parse.urlsplit(url).path] = value
    result = dict(name=name, version="1.0.0", digest=sha(data),
                  digest_of="unique disposable probe payload", primary_source="github-release",
                  primary=url, primary_digest="", primary_digest_of="", primary_member="",
                  second_source="ghcr-mirror", max_time=5, mirror_from=url,
                  mirror_member="bin/probe" if member else "")
    return result, data, title

def tag(row):
    return "tool-" + row["name"] + "-" + row["version"] + "-" + row["digest"][:8]

def write_manifest(rows):
    path = evidence / ("manifest-" + phase + ".yaml")
    path.write_text(yaml.safe_dump(dict(registry=registry, tools=rows), sort_keys=False))
    return path

def run_copier(rows):
    env = run_env.copy()
    env["CI_TOOLS_MANIFEST"] = str(write_manifest(rows))
    start = len(requests)
    then = time.monotonic()
    process = subprocess.Popen(["bash", str(copier)], cwd=root, env=env,
                               stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    stopped = threading.Event()
    argv_leaks = []
    def audit_children():
        seen = set()
        def visit(pid):
            try:
                arguments = Path(f"/proc/{pid}/cmdline").read_bytes().split(b"\0")
                arguments = [arg.decode(errors="replace") for arg in arguments if arg]
                if arguments and Path(arguments[0]).name in ("curl", "oras"):
                    key = (pid, tuple(arguments))
                    if key not in seen:
                        seen.add(key)
                        observed_clients.add(Path(arguments[0]).name)
                        text = json.dumps(dict(phase=phase, argv=arguments))
                        if any(value in text for value in canaries):
                            argv_leaks.append("credential canary reached client argv")
                        with (evidence / "clients.jsonl").open("a") as handle:
                            handle.write(safe(text) + "\n")
                children = Path(f"/proc/{pid}/task/{pid}/children").read_text().split()
                for child in children:
                    visit(int(child))
            except (FileNotFoundError, ProcessLookupError, PermissionError):
                pass
        while not stopped.is_set():
            visit(process.pid)
            stopped.wait(0.01)
    auditor = threading.Thread(target=audit_children, daemon=True) if local else None
    if auditor:
        auditor.start()
    output, _ = process.communicate()
    code = process.returncode
    stopped.set()
    if auditor:
        auditor.join()
    require(not argv_leaks, "; ".join(argv_leaks))
    save(phase + ".copier.log", output)
    with (evidence / "timings.jsonl").open("a") as handle:
        handle.write(json.dumps(dict(phase=phase, seconds=round(time.monotonic() - then, 3),
                                    exit=code)) + "\n")
    return code, output, requests[start:]

def no_write(records):
    return not any(r["method"] in ("POST", "PATCH", "PUT", "DELETE") for r in records)

def no_source(records, target=None):
    return not any(r["method"] == "GET" and
                   (r["path"] == urllib.parse.urlsplit(target["mirror_from"]).path if target else
                    not r["path"].startswith(("/v2/", "/token"))) for r in records)

def filled(target):
    code, output, records = run_copier([target, bootstrap])
    require(code == 0 and "filled " + target["name"] + " " in output,
            "initial fill did not succeed: " + safe(output))
    require(any(r["method"] == "HEAD" and r["path"].endswith("/blobs/sha256:" + target["digest"]) and
                r["status"] == 200 for r in records), "no successful post-fill HEAD")
    return output, records

def consumers(target, data, title, base):
    env = anonymous(run_env)
    env["CI_TOOLS_MANIFEST"] = str(write_manifest([target, bootstrap]))
    for label, source in (("delivered", helper), ("base", base)):
        destination = evidence / (phase + "." + label + ".payload")
        code, output = shell(source, 'ci_tools_fetch_fallback "$1" "$2"',
                             (target["name"], destination), env)
        save(phase + "." + label + ".log", output)
        require(code == 0 and destination.read_bytes() == data and sha(destination.read_bytes()) == target["digest"],
                label + " consumer bytes/digest mismatch")
    if local:
        status, headers, body = api("GET", "/manifests/" + tag(target))
        require(status == 200, "published tag cannot be read")
    else:
        # The delivered read transport holds the bearer to the initial request. Store grants
        # are not recorded.
        code, output = shell(helper, '''
token=$(ci_tools_ghcr_token) || exit
url=$(ci_tools_registry_url) || exit
printf 'Authorization: Bearer %s' "$token" |
  ci_tools__curl_held "$2" 60 "$url/manifests/$1" -H @- -H 'Accept: application/vnd.oci.image.manifest.v1+json'
''', (tag(target), evidence / "published-manifest.json"), env)
        save("manifest-read.log", output)
        require(code == 0 and output.strip().split(" ", 1)[0] == "200", "manifest GET did not answer 200")
        body = (evidence / "published-manifest.json").read_bytes()
        status, headers = 200, {}
    actual = json.loads(body)
    require(actual["mediaType"] == "application/vnd.oci.image.manifest.v1+json", "wrong manifest media type")
    require(len(actual["layers"]) == 1, "expected exactly one layer")
    layer = actual["layers"][0]
    media = "application/octet-stream" if target["mirror_member"] else "application/vnd.oci.image.layer.v1.tar+gzip"
    require((layer["digest"], layer["size"], layer["mediaType"],
             layer["annotations"]["org.opencontainers.image.title"]) ==
            ("sha256:" + target["digest"], len(data), media, title), "layer descriptor mismatch")
    save(phase + ".published-manifest.json", body.decode())
    save(phase + ".layer.json", json.dumps(layer, sort_keys=True) + "\n")
    code, output = shell(helper, '''
headers=$(mktemp) || exit
trap 'rm -f "$headers"' EXIT
token=$(ci_tools_ghcr_token) || exit
url=$(ci_tools_registry_url) || exit
ci_tools_registry_head "$token" "$headers" "$url/manifests/$1" -H 'Accept: application/vnd.oci.image.manifest.v1+json'
python3 - "$headers" <<'HEADERS'
import sys
for line in open(sys.argv[1]):
    key, _, value = line.partition(":")
    if key.lower() in ("docker-content-digest", "content-type"):
        print(key.lower() + ": " + value.strip())
HEADERS
''', (tag(target),), env)
    save(phase + ".tag-head.log", output)
    require(code == 0 and output.splitlines()[0] == "200", "tag HEAD did not answer 200")
    require("docker-content-digest: sha256:" + sha(body) in output and
            "content-type: application/vnd.oci.image.manifest.v1+json" in output, "tag HEAD descriptor mismatch")
    print(f"readback tag={tag(target)} GET=200 HEAD=200 manifest=sha256:{sha(body)} layer=sha256:{target['digest']} "
          f"bytes={len(data)} media={media} title={title} delivered=exact base=exact", flush=True)

def corrupt(target):
    digest = target["digest"]
    file = store / "docker/registry/v2/blobs/sha256" / digest[:2] / digest / "data"
    data = file.read_bytes()
    file.write_bytes(bytes([data[0] ^ 1]) + data[1:])

def outcome(name, state, action):
    global phase
    phase = name
    try:
        line = action()
        print(f"{name} state={state} copier={safe(line)!r} PASS", flush=True)
    except Exception as error:
        failures.append(name)
        print(f"{name} state={state} FAIL: {safe(str(error))}", flush=True)
    finally:
        fault.clear()

try:
    base = base_consumer()
    run_env = os.environ.copy()
    for key in ("CI_TOOLS_GHCR_BASE", "CI_TOOLS_GITHUB_BASE", "CI_TOOLS_REDIRECT_HTTP"):
        run_env.pop(key, None)
    if local:
        for key in ("HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"):
            run_env.pop(key, None)
        run_env.update(NO_PROXY="*", no_proxy="*")
        real_oras = shutil.which("oras")
        require(real_oras is not None, "registry needs prepared ORAS 1.4.0 on PATH")
        code, version = command([real_oras, "version"])
        require(code == 0 and re.search(r"^Version:\s+1\.4\.0$", version, re.M), "registry needs ORAS 1.4.0")
        save("oras-version", version)
        dummy_secret = "probe-secret-" + uuid.uuid4().hex
        dummy_pull = "probe-pull-" + uuid.uuid4().hex
        canaries = [dummy_secret, dummy_pull, base64.b64encode(("probe:" + dummy_secret).encode()).decode()]
        run_env.update({"GITHUB_ACTOR": "probe", "GITHUB_TOKEN": dummy_secret})
        config = evidence / "registry.yaml"
        config.write_text(yaml.safe_dump(dict(version=0.1,
            log=dict(level="info", accesslog=dict(disabled=True)),
            storage=dict(filesystem=dict(rootdirectory=str(store)), delete=dict(enabled=True)),
            http=dict(addr="127.0.0.1:0"))))
        registry_process = subprocess.Popen([binary, "serve", str(config)], stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT, text=True, env=dict(anonymous(run_env), OTEL_TRACES_EXPORTER="none"))
        ready = threading.Event()
        def registry_log():
            global backend_port
            for line in registry_process.stdout:
                match = re.search(r"listening on 127\.0\.0\.1:(\d+)", line)
                if match:
                    backend_port = int(match[1])
                    (evidence / "registry-startup.log").write_text("Distribution v3.0.0 " + match[0] + "\n")
                    ready.set()
        thread = threading.Thread(target=registry_log, daemon=True)
        thread.start()
        threads.append(thread)
        require(ready.wait(10), "Distribution did not listen within 10 seconds")
        print("serving: pinned Distribution v3.0.0 process, filesystem store, loopback fault/token front", flush=True)
        archive = evidence / "oras.tar.gz"
        with tarfile.open(archive, "w:gz") as handle:
            handle.add(os.path.realpath(real_oras), arcname="oras")
        bootstrap.update(digest=sha(archive.read_bytes()), primary_digest="", primary_digest_of="",
                         primary_member="", digest_of="disposable archive of prepared ORAS 1.4.0")
        assets[urllib.parse.urlsplit(bootstrap["primary"]).path] = archive.read_bytes()
        # Record argv for the same canary check as the copier harness. Only the loopback
        # proof uses this wrapper; real registry grants never enter an argv evidence file.
        bin_dir = evidence / "bin"
        bin_dir.mkdir()
        curl = shutil.which("curl")
        (bin_dir / "curl").write_text("#!/usr/bin/env bash\nprintf '%s\\0' \"$@\" >> " +
            "'" + str(evidence / "curl.argv") + "'\nexec '" + curl + "' \"$@\" --retry-max-time 1\n")
        (bin_dir / "oras").write_text("#!/usr/bin/env bash\nexit 97\n")
        for file in bin_dir.iterdir():
            file.chmod(0o755)
        run_env["PATH"] = str(bin_dir) + ":" + run_env["PATH"]
    else:
        # Stage with the real row before applying the origin seam, through the fetch helper's
        # own primary-then-copy sequence and digest check, so a release-host outage does not
        # fail this proof. Preserve every primary field and digest in the temporary manifest.
        archive = evidence / "oras.tar.gz"
        code, output = shell(helper, 'ci_tools_fetch "$1" "$2"',
                             (oras_row, archive), anonymous(run_env))
        save("bootstrap-preparation.log", output)
        require(code == 0, "pinned bootstrap archive preparation failed")
        assets[urllib.parse.urlsplit(bootstrap["primary"]).path] = archive.read_bytes()
    bootstrap.update(second_source="github-release", second_url=bootstrap["primary"],
                     second_member=bootstrap.get("primary_member", ""))
    bootstrap.pop("mirror_from", None)
    bootstrap.pop("mirror_member", None)
    front_base = start_front()
    run_env["CI_TOOLS_GITHUB_BASE"] = front_base
    if local:
        run_env.update(CI_TOOLS_GHCR_BASE=front_base, CI_TOOLS_REDIRECT_HTTP="1")
    home = evidence / "home"
    home.mkdir()
    run_env.update(HOME=str(home), RUNNER_TEMP=str(evidence), TMPDIR=str(evidence))
    if not local:
        phase = "registry-roundtrip"
        name = "probe-" + os.environ["GITHUB_RUN_ID"] + "-" + os.environ["GITHUB_RUN_ATTEMPT"] + "-" + uuid.uuid4().hex[:12]
        probe, data, title = row(name)
        code, output, _ = run_copier([probe, bootstrap])
        require(code == 0 and "filled " + name + " " in output and
                "none " + oras_row + " needs no copy" in output, "owned probe was not filled")
        print(safe(output), end="", flush=True)
        consumers(probe, data, title, base)
        print("registry-roundtrip PASS; one owned probe version retained; no deletion requested", flush=True)
    else:
        # Seed all held states through the delivered copier, never by constructing a manifest.
        def held_case():
            global phase
            target, data, title = row("held")
            phase = "seed-held"
            filled(target)
            phase = "M-held"
            code, output, records = run_copier([target, bootstrap])
            require(code == 0 and "held held " in output and no_write(records) and no_source(records),
                    "held row fetched or wrote")
            return next(line for line in output.splitlines() if line.startswith("held "))
        outcome("M-held", "200/200", held_case)

        def repair_case():
            global phase
            target, data, title = row("repair")
            phase = "seed-repair"
            filled(target)
            # Seed ORAS's own copy as well: during repair even its primary is unavailable,
            # and its empty fixture primary goes straight to the verified registry copy.
            copied_oras = bootstrap.copy()
            copied_oras.update(second_source="ghcr-mirror", mirror_from=bootstrap["primary"], mirror_member="")
            copied_oras.pop("second_url")
            copied_oras.pop("second_member")
            phase = "seed-repair-oras"
            seeded, seeded_output, _ = run_copier([copied_oras])
            require(seeded == 0 and "filled " + oras_row in seeded_output, "could not seed ORAS's own copy")
            copied_oras["primary"] = ""
            require(api("DELETE", "/manifests/" + tag(target))[0] == 202, "tag deletion failed")
            assets[urllib.parse.urlsplit(target["mirror_from"]).path] = None
            oras_path = urllib.parse.urlsplit(bootstrap["primary"]).path
            assets[oras_path] = None
            phase = "M-tag-repair"
            try:
                code, output, records = run_copier([target, copied_oras])
                require(code == 0 and "held repair " in output and no_source(records),
                        "tag repair depended on upstream or failed")
                require(any(r["method"] == "GET" and r["path"].endswith("/blobs/sha256:" + target["digest"])
                            for r in records), "held bytes were not read")
                require("ghcr-mirror served the bytes" in output, "ORAS was not prepared from its verified copy")
                consumers(target, data, title, base)
                return next(line for line in output.splitlines() if line.startswith("held "))
            finally:
                assets[oras_path] = archive.read_bytes()
                require(api("DELETE", "/manifests/" + tag(copied_oras))[0] == 202, "owned ORAS tag deletion failed")
                require(api("DELETE", "/blobs/sha256:" + copied_oras["digest"])[0] == 202, "owned ORAS blob deletion failed")
        outcome("M-tag-repair", "200/404 upstream unavailable", repair_case)

        def missing_case():
            global phase
            target, _, _ = row("missing")
            phase = "seed-missing"
            filled(target)
            require(api("DELETE", "/blobs/sha256:" + target["digest"])[0] == 202, "blob deletion failed")
            phase = "M-missing"
            code, output, records = run_copier([target, bootstrap])
            require(code != 0 and "holds no blob" in output and no_write(records) and no_source(records),
                    "missing blob behind tag accepted or refilled")
            return output.strip().splitlines()[-1]
        outcome("M-missing", "404/200", missing_case)

        def cold_case(bootstrap_cold=False):
            global phase
            target, _, _ = row("cold-bootstrap" if bootstrap_cold else "cold")
            assets[urllib.parse.urlsplit(target["mirror_from"]).path] = None
            rows = [target]
            if bootstrap_cold:
                held, _, _ = row("bootstrap-held")
                phase = "seed-bootstrap-held"
                filled(held)
                phase = "M-bootstrap-cold"
                rows.insert(0, held)
                cold_oras = bootstrap.copy()
                cold_oras.update(second_source="ghcr-mirror", mirror_from=bootstrap["primary"], mirror_member="")
                assets[urllib.parse.urlsplit(bootstrap["primary"]).path] = None
                rows.append(cold_oras)
            try:
                code, output, records = run_copier(rows)
                require(code == 0 and "cold " + target["name"] in output and "::warning::" in output and no_write(records),
                        "cold run did not remain green without a push")
                if bootstrap_cold:
                    require("cold " + oras_row in output and "held bootstrap-held " in output and
                            "served the bytes" not in output, "cold run prepared ORAS or lost the held row")
                return next(line for line in output.splitlines() if line.startswith("cold "))
            finally:
                assets[urllib.parse.urlsplit(bootstrap["primary"]).path] = archive.read_bytes()
        outcome("M-cold", "404/404 source unavailable", cold_case)
        outcome("M-bootstrap-cold", "cold rows; no ORAS prepared", lambda: cold_case(True))

        for member in (False, True):
            def fill_case(member=member):
                target, data, title = row("fill-member" if member else "fill-whole", member)
                output, _ = filled(target)
                consumers(target, data, title, base)
                return next(line for line in output.splitlines() if line.startswith("filled "))
            outcome("M-fill-member" if member else "M-fill-whole", "404/404", fill_case)

        for kind in ("source", "member", "held"):
            def bad_bytes_case(kind=kind):
                global phase
                target, _, _ = row("bad-" + kind, kind == "member")
                if kind == "held":
                    phase = "seed-bad-held"
                    filled(target)
                    require(api("DELETE", "/manifests/" + tag(target))[0] == 202, "tag deletion failed")
                    corrupt(target)
                    phase = "M-bad-bytes-held"
                else:
                    path = urllib.parse.urlsplit(target["mirror_from"]).path
                    if kind == "member":
                        with tarfile.open(fileobj=io.BytesIO(assets[path]), mode="r:gz") as handle:
                            changed = handle.extractfile("bin/probe").read() + b"changed\n"
                        buffer = io.BytesIO()
                        with tarfile.open(fileobj=buffer, mode="w:gz") as handle:
                            entry = tarfile.TarInfo("bin/probe")
                            entry.size = len(changed)
                            handle.addfile(entry, io.BytesIO(changed))
                        assets[path] = buffer.getvalue()
                    else:
                        assets[path] = assets[path] + b"changed\n"
                code, output, records = run_copier([target, bootstrap])
                require(code != 0 and "not the pinned ones" in output and no_write(records),
                        "bad bytes were not refused before publication")
                return next(line for line in output.splitlines() if "not the pinned ones" in line)
            outcome("M-bad-bytes-" + kind, "wrong " + kind + " bytes", bad_bytes_case)

        for side in ("blob", "tag"):
            for status in (401, 403, 429, 500, "disconnect", "malformed"):
                def bad_state_case(side=side, status=status):
                    target, _, _ = row("state-" + side + "-" + str(status))
                    fault.update(method="HEAD", path="/blobs/" if side == "blob" else "/manifests/", status=status)
                    code, output, records = run_copier([target, bootstrap])
                    require(code != 0 and "a HEAD of " in output and no_write(records) and no_source(records),
                            "unexpected state was accepted")
                    return output.strip().splitlines()[-1]
                outcome("M-bad-state-" + side + "-" + str(status), side + "=" + str(status), bad_state_case)

        for kind in ("upload", "location", "manifest"):
            def upload_case(kind=kind):
                global phase
                target, _, _ = row("refused-" + kind)
                if kind == "upload":
                    fault.update(method="POST", path="/blobs/uploads/", status=403)
                elif kind == "location":
                    fault.update(method="POST", path="/blobs/uploads/", location=True)
                else:
                    fault.update(method="PUT", path="/manifests/", status=403)
                code, output, records = run_copier([target, bootstrap])
                require(code != 0 and "oras push of " in output and "filled " + target["name"] not in output,
                        "failed upload claimed a fill")
                require(any(r["method"] in ("POST", "PUT") for r in records), "fault did not exercise an upload")
                if kind == "manifest":
                    fault.clear()
                    phase = "M-upload-manifest-repair"
                    repaired, repaired_output, repaired_records = run_copier([target, bootstrap])
                    require(repaired == 0 and "held " + target["name"] in repaired_output and
                            no_source(repaired_records, target), "partial manifest upload was not repaired from held bytes")
                return output.strip().splitlines()[-1]
            outcome("M-upload-" + kind, "deliberate " + kind + " fault", upload_case)

        def readback_case():
            target, _, _ = row("readback")
            fault["delete_after"] = "/v2/" + package + "/manifests/" + tag(target)
            code, output, records = run_copier([target, bootstrap])
            require(code != 0 and "a defect of the fill" in output and
                    "filled readback " not in output, "copier accepted post-fill absence (availability operation missing)")
            require(any(r["source"] == "owned-fault" and r["status"] == 202 for r in records),
                    "owned post-fill blob was not deleted")
            return output.strip().splitlines()[-1]
        outcome("M-readback", "actual blob deleted after manifest PUT", readback_case)

        def none_case():
            rows = []
            for source in ("github-release", "npm", "pypi", "pulumi-releases", "helm-releases"):
                target, _, _ = row("none-" + source)
                target.update(second_source=source, second_url=target["primary"], second_member="")
                if source == "npm":
                    target.update(npm_package="example-probe/-/example-probe-1.0.0.tgz", npm_member="package/probe")
                rows.append(target)
            code, output, records = run_copier([*rows, bootstrap])
            require(code == 0 and all("none " + target["name"] + " needs no copy" in output for target in rows) and
                    no_write(records) and no_source(records) and
                    not any(r["path"].startswith("/v2/") for r in records), "non-copy row accessed storage")
            return " | ".join(line for line in output.splitlines() if line.startswith("none none-"))
        outcome("M-none", "all five non-GHCR second sources", none_case)

        def integrity_case():
            global phase
            target, data, title = row("consumer-integrity")
            phase = "seed-consumer-integrity"
            filled(target)
            consumers(target, data, title, base)
            corrupt(target)
            phase = "M-consumer-integrity"
            env = anonymous(run_env)
            env["CI_TOOLS_MANIFEST"] = str(write_manifest([target, bootstrap]))
            for label, source in (("delivered", helper), ("base", base)):
                dest = evidence / ("corrupt-" + label)
                code, output = shell(source, 'ci_tools_fetch_fallback "$1" "$2"', (target["name"], dest), env)
                save(phase + "." + label + ".log", output)
                require(code != 0 and not dest.exists() and "not the pinned ones" in output,
                        label + " consumer accepted modified stored layer (digest check missing)")
            return "delivered and base consumers refused modified actual stored layer"
        outcome("M-consumer-integrity", "modified stored layer under original digest", integrity_case)

        # Every captured surface is checked, including client argv, HOME and actual store.
        require("oras" in observed_clients and "curl" in observed_clients, "client argv audit observed no real clients")
        for file in evidence.rglob("*"):
            if file.is_file():
                content = file.read_bytes()
                require(not any(value.encode() in content for value in canaries),
                        "credential canary leaked to " + str(file.relative_to(evidence)))
        print(f"registry: {len(failures)} failed matrix rows; evidence={evidence}", flush=True)
    require(not failures, "failed rows: " + ", ".join(failures))
except Exception as error:
    print(f"{mode}: FAIL: {safe(str(error))}; evidence={evidence}", flush=True)
    sys.exit(1)
finally:
    for server in servers:
        server.shutdown()
        server.server_close()
    if registry_process:
        registry_process.terminate()
        try:
            registry_process.wait(timeout=5)
        except subprocess.TimeoutExpired:
            registry_process.kill()
            registry_process.wait()
    for thread in threads:
        thread.join(timeout=2)
PY
}

verb=${1:-}
[ "$#" -ge 1 ] ||
  die "usage: $(basename "$0") <origin-start|stage|shorten-ladder|start-fault|stop-fault|probe|version-answers|refusals|installed-bun|installed-bunx|corrupt|flip-last-byte|payload-path|seed-mise-jj|mise-spec|take-mise-install|return-mise-install|hide-oci-clients|restore-oci-clients|held-member|record|model-tools|model-consumer-control|mask-avx2|unmask-avx2|installed-zsh|source-fault-start|source-fault-stop|install-bound|report|ladder-report|inventory|matrix-report|registry|registry-roundtrip> [argument…]"
shift
case $verb in
  origin-start) origin_start "$@" ;;
  stage) stage "$@" ;;
  shorten-ladder) shorten_ladder "$@" ;;
  start-fault) start_fault "$@" ;;
  stop-fault) stop_fault "$@" ;;
  probe) probe "$@" ;;
  version-answers) version_answers "$@" ;;
  refusals) refusals "$@" ;;
  installed-bun) installed_bun "$@" ;;
  installed-bunx) installed_bunx "$@" ;;
  corrupt) corrupt "$@" ;;
  flip-last-byte) flip_last_byte "$@" ;;
  payload-path) payload_path "$@" ;;
  seed-mise-jj) seed_mise_jj "$@" ;;
  mise-spec) mise_spec_verb "$@" ;;
  take-mise-install) take_mise_install "$@" ;;
  return-mise-install) return_mise_install "$@" ;;
  hide-oci-clients) hide_oci_clients "$@" ;;
  restore-oci-clients) restore_oci_clients "$@" ;;
  held-member) held_member "$@" ;;
  record) record "$@" ;;
  model-tools) model_tools "$@" ;;
  mask-avx2) mask_avx2 "$@" ;;
  unmask-avx2) unmask_avx2 "$@" ;;
  installed-zsh) installed_zsh "$@" ;;
  source-fault-start) source_fault_start "$@" ;;
  source-fault-stop) source_fault_stop "$@" ;;
  model-consumer-control) model_consumer_control "$@" ;;
  install-bound) install_bound "$@" ;;
  report) report "$@" ;;
  ladder-report) ladder_report "$@" ;;
  inventory) inventory "$@" ;;
  matrix-report) matrix_report "$@" ;;
  registry | registry-roundtrip) registry_proof "$verb" "$@" ;;
  *) die "'$verb' is no verb of this rig; run it without arguments for the verb list" ;;
esac
