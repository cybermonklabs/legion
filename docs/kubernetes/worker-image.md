# Worker image

Every Legion agent process under `runtime: kubernetes` runs from the public `ghcr.io/cybermonklabs/legion-worker` image.
The image supports Oh My Pi, phase workers on Claude Code and the Codex implementer on a microVM with a kept issue volume.
It carries:

- the Oh My Pi fork build `.omp-pin` names
  — the linux-x64 archive of the release `.omp-pin` names, fetched at build time from that release's download address and checked against the Dockerfile's `ARG OMP_SHA256`, and laid out as a tmux host's `mise x github:cybermonklabs/oh-my-pi@<version>` lays it out;
  installed at `/opt/omp/bin/omp` (`LEGION_OMP_PATH`).
  Bazel verifies the same archive against the `omp` row in `.github/ci-tools.yaml`.
  When you bump `.omp-pin`, update both digest values, and in `bazel/images/worker_notice_sources.bzl` the digests of Oh My Pi's two `THIRD-PARTY-NOTICES.txt` files.
  A bump to a new upstream base needs more than that: see [Moving the pin to a new upstream base](#moving-the-pin-to-a-new-upstream-base).
  A figure measured on that binary names its build: read the source at the fork tag `.omp-pin` names (`git ls-remote --tags https://github.com/cybermonklabs/oh-my-pi.git 'v<version>'`), and compare `sha256sum "$LEGION_OMP_PATH"` with the `bin/omp` of that release's linux-x64 archive, since a pod's binary can be another build and on the 18.18.6 line `--version` prints only the upstream version, the same for every fork release of it; a release on 19.9 prints its whole tag.

- `legion` (`packages/daemon`), compiled from the same commit at `go.work`'s Go version, static, at `/opt/legion/bin/legion` — the `legion` on `PATH` and the image's `ENTRYPOINT` — with the `agent-secrets` client beside it at `/opt/legion/bin/agent-secrets`.
  It links the commit it was built from: `docker run --rm ghcr.io/cybermonklabs/legion-worker@sha256:… version` prints `legion (devel) commit <sha>`.
  The image also carries `legiond` from the same commit at `/opt/legion/bin/legiond`, beside `legion`.
  It embeds Legion's role prompts under `packages/daemon/internal/prompts`.
  `packages/daemon/internal/prompts` composes each role's prompt from the parts in `roles`.
  The daemon snapshots its own into its state directory before a pane can read them and inlines that snapshot into each pod it runs, and `legion probe-image`, given no `--role-references`, resolves the task agents and skills named by the prompts the image's own `legion` embeds (`packages/daemon/cmd/legion/probe_image.go`);

- `legion-carry` (`tools/moves`), built statically from the same commit's tools module at `/opt/legion/bin/legion-carry`, on every worker's `PATH`.
  It carries a branch's edits across structural moves, as `tools/moves/README.md` describes.
  A runtime-stage build check carries edits across a file split and a rename with that binary, and fails the build on a wrong exit status, merge parent or carried tree.

- `@sjawhar/pi-envoy` and `@sjawhar/pi-legion` packed from that commit's `packages/pi-envoy` and `packages/pi-legion` (the exact `bun pm pack` steps `release.yaml`'s `pi_envoy_build` and `pi_legion_build` jobs run), unpacked at `/opt/legion/pi-envoy` and `/opt/legion/pi-legion`, the two roots a pod names as Oh My Pi's explicit extensions
  — a role relaunched onto a newer plugin contract in a kept pod loads the generation directory's copies instead, installed from npm at `$XDG_STATE_HOME/legion-plugins/g<generation>/node_modules/@sjawhar/{pi-envoy,pi-legion}` ([Contract discipline](contract-discipline.md#contract-discipline))
  — the Envoy plugin first, with extension discovery on.
  Neither is linked into the OMP profile: a plugin both installed and named by `--extension` loads twice, and the image probe refuses an image whose Envoy plugin does.
  A human debugging inside a pod with a bare `omp` has the CodeGraph tool and the repository's extensions but no Legion or Envoy tools unless it passes `--extension /opt/legion/pi-envoy --extension /opt/legion/pi-legion`;

- no Oh My Pi rule as a file.
  Legion's GitHub API budget rule, `packages/daemon/internal/runtime/omprules/rules/github-api-budget.md`, is compiled into the daemon (`legiond`) by design, and the daemon writes it at each launch of an Oh My Pi role, as the start file `omp-rules/rules/github-api-budget.md` under the generation's private directory (`launcherCommand`, `packages/daemon/internal/runtime/sandbox/launcher.go`).
  The pod names that `omp-rules` directory as a third `--extension`, after the Envoy and Legion plugins, and Oh My Pi loads each rule in its `rules/`.
  The launcher refuses a start whose files hold the rule while its command names no such extension of its generation, or whose command names an `omp-rules` extension, of any generation, while its files hold no rule, and the error names the rule and the extension; it writes no file of that generation and starts no process (`CheckLaunchRules`, `packages/daemon/internal/launcher/launchrules.go`).
  A start with neither, as every Claude Code and Codex start is, passes unchanged.
  A launcher whose hello does not say `nestedFiles` gets neither the file nor the extension, so a pod of an older image starts as before.
  Claude Code and Codex roles read no Oh My Pi rule;

- `@sjawhar/pi-dispatch`, packed from that commit's `plugins/pi-dispatch` with the `bun pm pack` step `release.yaml`'s `pi_dispatch_build` job runs, at the version the commit holds, unpacked at `/opt/legion/pi-dispatch`:
  the `dispatch` command (`bin/dispatch`), which the image build runs ([The image is probed before it publishes](the-image-is-probed-before-it-publishes.md#the-image-is-probed-before-it-publishes)), and the Dispatch skills.
  No pod names it as an extension;

- the pin of Claude Code (`@anthropic-ai/claude-code`) and nothing else of it:
  the committed `package.json` and `package-lock.json` of `packages/daemon/docker/claude-code`, which pin one exact version and carry the npm `sha512` integrity of every tarball, at `/opt/legion/claude-code`.
  The image carries no Claude Code: its licence reserves every right and grants no redistribution, and `ghcr.io/cybermonklabs/legion-worker` is public.
  A pod whose role runs on the `claude` backend installs the pinned release at every launch instead, in its generation's start script (`claudeCodeBlock`, `packages/daemon/internal/runtime/rolestart/argv.go`):
  it removes every earlier generation's install under `<agent state home>/legion-claude-code` on the issue pod's disk, reads the machine with `uname -m`, copies the pin into that root's `g<generation>`, runs `npm ci --ignore-scripts --omit=dev` from it under a bounded `flock` on the issue's npm cache
  — `npm ci` holds each tarball to the lockfile's integrity, and installs only the per-platform package whose CPU and C library match the machine — and then holds that package's binary's `--version` to the pin.
  The binary is `node_modules/@anthropic-ai/claude-code-linux-x64/claude` on an x86_64 node and `node_modules/@anthropic-ai/claude-code-linux-arm64/claude` on an aarch64 one, a self-contained ELF (with scripts off, the npm package's own `bin` stub stays a stub).
  Once it verifies, the start script links the generation's `claude` to it, and the agent command names that link, which is one path on either machine, since the daemon renders the command before it knows the node the pod lands on.
  On any other machine the launch fails before npm runs, with `legion claude-code: uname -m answered <machine>, and Claude Code is installed only on x86_64 and aarch64`.
  A fetch that fails or does not verify prints a `legion claude-code: …` line and fails that launch loudly, before anything execs, and the daemon charges it as a launch failure;
  there is no Claude Code in the image to fall back to.
  And `@sjawhar/claude-envoy` from the same commit at `/opt/legion/claude-envoy` — the plugin root a phase worker on the `claude` backend loads:
  Its `dist/envoy-channel.js` is the worker's MCP server for the Legion tool, the claim, Envoy tools, and the phase reminder.
  Claude Code loads the role's generated Legion plugin and one plugin for each community package Legion pins, under that package's original name, from `legion/roles/<role>/`.
  Those plugins include the helpers the skills run, with their executable paths intact.
  claude-envoy ships as a build of that commit's source, which the image's `plugin` stage makes (`scripts/build.ts --out` on the Bun `.bun-version` pins).
  No commit holds its `dist/` and `legion/`, which the repository ignores (`.gitignore`), so a checkout has them only once it is built there, and the image installs no npm release of it.
  The image is where a Kubernetes deployment gets it.
  The image build's probe checks the Claude Code pin and plugin in `legion probe-image`'s Claude lane ([The image is probed before it publishes](the-image-is-probed-before-it-publishes.md#the-image-is-probed-before-it-publishes)) and its `claude-code` row.
  The daemon's boot probe checks them in the `claude-code` row alone, which reads the pin and the root's files, `dist/envoy-channel.js` and each role's generated plugins, `legion/roles/<role>/<plugin>/.claude-plugin/plugin.json` for `legion`, `superpowers` and `compound-engineering`, but not the daemon API contract the root's manifest declares.
  No build and no probe fetches Claude Code;

- Codex CLI at `/opt/legion/codex/bin/codex`, installed from the npm archive named by `.codex-pin` and verified against its integrity.
  The image carries the Codex Envoy and Dispatch plugin under `/opt/legion/codex-envoy` and the separate Legion role server under `/opt/legion/claude-envoy/legion/codex-role-server.js`.
  A derived image that serves Codex workers needs these paths and Bun.
  [Native Codex worker replacement](../../scripts/e2e/docs/codex-worker-release.md) checks the packages and the retained native thread on a replacement pod.

- `@bopstack/pi-codegraph`, installed at `/opt/omp-plugins` from the committed lockfile at `packages/daemon/docker/omp-plugins` (its `package.json` is the pin;
  the build resolves nothing from npm) with the patch in that directory's `patches/`, which the frozen install applies, the one plugin linked into the OMP profile `legion` (`OMP_PROFILE=legion`;
  plugins resolve to `/home/legion/.omp/profiles/legion/plugins/node_modules`), backed by the CodeGraph CLI (`@colbymchenry/codegraph`, installed at `/opt/codegraph` from the committed lockfile at `packages/daemon/docker/codegraph`) at `/opt/codegraph/bin` (`PATH`)
  — the `codegraph` tool that issue roles use to read code.
  After the patch, no line the tool gives a session, a task subagent's included, which gets no role prompt, tells it to run `init`, `index`, `sync` or `unlock` or to build, sync or repair the index, and each line that speaks of the index says that only the launcher's warm-up builds it ([Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod) says why).
  Beyond the tool's own text, the patch filters the CLI's advice out of each answer, puts a CLI warning that a build runs before the output, and changes the runner, which spills each stream to a raw file, writes the filtered saved output after the CLI exits and saves none for a call that timed out or was aborted; that directory's `package.json` states the whole scope.
  A pod's agent has that tool because its launch loads profile plugins (dispatch://LEGION-629), which the capability report's `codegraph` row says ([The deployment's capability report](the-deployments-capability-report.md#the-deployments-capability-report));

- OMP's native module, extracted at build into `/home/legion/.omp/natives/<version>-<digest prefix>/` (the version and the first 12 hexadecimal digits of the embedded addons' digest):
  from 18.11.0 OMP writes only the variant the CPU selects (AVX2 or not), so this is the build runner's variant, and a pod whose node selects the same one extracts nothing, while a node that selects the other has each role write that one (125 MiB) into its own home overlay, on the issue volume outside a microVM, at its first OMP run;

- watchman at `/usr/local/bin/watchman`, the release `ARG WATCHMAN_TOOL` pins, which needs nothing of the image but its C and C++ runtime libraries, and the empty directory `/var/run/legion/watchman`, owned by the runtime user, for the socket every role is told, watchman's listener, its statefile and its log: the pod's launcher runs it as jj's file monitor for the issue's workspace ([Watchman in the pod](watchman-in-the-pod.md#watchman-in-the-pod));

- pinned Bun, `jj` (a fork of jj, the version the dogfood daemon runs) and `gh` at `/usr/local/bin`, and `git` at `/usr/bin/git` from the `debian:trixie-slim` base
  — jj's git backend requires git >= 2.42, so the build also proves the image's jj accepts its git with a network-free `jj git clone` of a scratch bare repository before the probes run, and the step that runs the probes runs `/usr/bin/git --version`, the real git behind the wrapper below;

- Legion's wrappers of those two and their pre-push hook, which make a pod's own pushes pass Legion's leak guard before a byte reaches a remote, all but a push that can only write to a local path (the next item):
  `/opt/legion/bin/git` and `/opt/legion/bin/jj`, root-owned wrappers that lead every pod's `PATH`, and `/opt/legion/githooks/pre-push`, root's hook in a root-owned directory no role can write (`packages/daemon/docker/git`, `docker/jj` and `docker/githooks/pre-push`).
  The git wrapper changes two commands, a commit and a push, and runs every other one unchanged.
  A commit goes to `legion git --real /usr/bin/git`, which adds the commit's `Omp-Session` and `Legion-Role` trailers and then runs the real git.
  It adds each line only when its value is valid, and only when git alone would accept the commit's message and the two lines change nothing else.
  It adds none when the caller asks git for an isolated configuration, as hermetic tests do: `GIT_CONFIG_NOSYSTEM` set to a value git reads as true, or `GIT_CONFIG_GLOBAL=/dev/null`.
  The two lines record which session and which role made the commit, and they guard nothing.
  A push runs with `-c core.hooksPath=/opt/legion/githooks` immediately before the subcommand, after the caller's own global options, and with every spelling git reads as `--no-verify` taken out (`--no-veri`, `--no-verif` and `--no-verify`):
  git itself computes the update lines and hands them to that hook, which runs `legion leak-check pre-push`, and `jj git push` makes its push by shelling out to the `git` its `PATH` names, so this one wrapper catches a role's own push and jj's.
  git takes the last `-c` of a name, so that placement outranks a caller's own `-c core.hooksPath` and the runtime's `core.hooksPath=/dev/null` pin alike, and the pin still holds for every other command.
  When a Kubernetes container supplies numbered Git includes, the wrapper omits those includes from pushes without changing the role's configuration for fetches.
  The jj wrapper gives jj that wrapper as `git.executable-path` on every command line, and once more as the line's last layer after a push, which outranks every configuration file and a `[[--scope]]` for one command alike.
  It reads a command as jj does, aliases and `ui.default-command` expanded, runs the expansion it read, and before a `jj git push` or a `jj gerrit upload` checks that the git jj would run is that wrapper, by `PATH` and by jj's own `git.executable-path`, refusing in the shared check's own setup-error words where it is not, or where it cannot read the command.
  Then it hands a `jj git push` to `legion jj --real /usr/local/bin/jj`, which runs the push step and then the real jj with the line it read, but for a revision argument whose meaning the rewrite changed, which then names the commits it named before the step, as the step left them, and with `--ignore-working-copy` where the step took its one snapshot of the working copy, so the push takes no second one (`docs/deployment.md`, "What a pane's `gh`, `git` and `jj` are").
  The step gives each commit the push sends the author of the role its first `Legion-Role` trailer names, from `LEGION_ROLE_IDENTITIES` (contract entry `20261125161436` in [Pinning a release that drops what a running pod still uses](pinning-a-release-that-drops-what-a-running-pod-still-uses.md#pinning-a-release-that-drops-what-a-running-pod-still-uses)), and prints one `legion jj:` line for each commit it rewrote.
  It sets no author on an immutable commit, one a remote bookmark holds, one only a git tag names or one whose role has no identity, nor, but for an empty author, where it prints that it could not.
  The step that runs the image's probes asserts that each wrapper is first on `PATH` with the real binary behind it and that the hook is root's and executable;

- what that hook clears with no check, a push that can only write to a local path:
  `legion leak-check pre-push` clears it before the leak guard runs, with exit 0 and nothing printed (`Guard.StaysLocal`, `packages/daemon/internal/leakguard/local.go`).
  A push can only write to a local path when all of these hold:

  - the URL git hands the hook begins with `/`, `./`, `../` or `file:///` and holds no `::`, and so does every fetch and push URL of every remote of the repository, read after `insteadOf` and `pushInsteadOf`, the remotes of the legacy `remotes` and `branches` files included;

  - no key of the repository's configuration, in any scope down to the command line's, is `remote.<name>.vcs` or `remote.<name>.receivepack`;

  - every name of the hook's environment that begins with `GIT_` is one the leak guard knows, and every key of that configuration's section `remote` is a `remote.<name>.<variable>` key with a name that is not empty and a variable the leak guard knows (`knownGitNames` and `knownRemoteKeys` in `local.go`):
    a name or a key it does not know, `GIT_CONFIG`, `GIT_NAMESPACE` and `remote.<name>.proxy` among them, keeps the push guarded, as does a key of that section with no name, such as `remote.pushDefault`, or with an empty one, such as `remote..receivepack`, which git applies to the remote named `.receivepack`;
    the guard reads the configuration as the push reads it, with no `GIT_CONFIG`, which `git config` alone reads;

  - the git wrapper did not mark the push as one that names its own receive-pack program: it exports `LEGION_PUSH_NAMES_RECEIVE_PACK=1` for a push with a word after the subcommand that is `--<P>` or `--<P>=<value>`, `<P>` a prefix of `receive-pack` or of `exec` of one letter or more, and the hook clears no push that carries that variable;

  - `GIT_EXEC_PATH` is unset or names git's own exec path.

  Such a push copies bytes already on the pod's disk, and a later push of them to a host through the git wrapper meets the hook again.
  A cleared push runs the destination repository's own hooks, and a hook there that pushes onward runs the real git with no wrapper and no leak guard, since git puts its own exec path (`/usr/lib/git-core`) first on a hook's `PATH`.
  Every other push gets the leak guard, then the push step below where the destination is listed, and then one reread of its sources as git's push resolves them, the local refs matched first and an object name read only where none matches; a source that moved during either is refused.
  A source can still move between that reread and the transport sending the push, after the hook exits;

- the push step that hook runs once the leak guard clears a push that is not local, for a destination on the deployment's trusted list (`prepush-repositories.txt`, [Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod)), which is empty, so that no push runs the step, until the deployment lists a repository:
  `/opt/legion/githooks/prepush-check`, root's, beside the hook in the same root-owned directory (`packages/daemon/docker/githooks/prepush-check`), and its work, `/opt/legion/githooks/prepush-work`, root's beside it (`packages/daemon/docker/githooks/prepush-work`).
  `legion leak-check pre-push` reads the list after the leak guard has cleared the push, and for a URL the list does not hold it starts nothing, prints nothing and reads nothing more (`prepushStepOf`, `packages/daemon/cmd/legion/leak_check.go`).
  For a listed destination it runs the script as a child, with its own environment, git's update lines on standard input, byte for byte as git handed them to the hook, and three arguments: the remote's name, the URL, and the remote-tracking ref of the destination's default branch; a nonzero status is the hook's, and a zero status is followed by the source reread.
  That ref is `refs/remotes/<remote>/HEAD` when git names a remote, for a push to a URL that ref of the first remote, in `git remote` order, whose URL names the same listed repository, and empty for none (`Guard.DefaultBranchRef`, `packages/daemon/internal/leakguard/push.go`).
  Its reads, `git remote` and `git remote get-url`, share one bound of 5 seconds; a `git remote` that fails, or a read the bound stops, prints one `prepush:` line, `prepush: the default branch's remote-tracking ref was not read within 5 s` for the bound, and leaves the ref empty, and a remote whose `git remote get-url` fails is passed over with nothing printed.
  A list that cannot be read trusts no repository, with one `prepush:` line that says so.
  A script that cannot start, since its standard input cannot be kept for it or it cannot be run, prints `prepush: the push step could not start (<what failed>), not checked` and lets the push go on to the source reread.
  The script reads each pushed commit's own `bazel/prepush.sh` out of that commit and runs it as `bazel/prepush.sh <commit> <ref>` once on each pushed commit, all of them under one bound of 240 seconds, and prints `prepush: started at <epoch seconds>, bound 240 s` and then one line for each commit: pass, FAIL, or why it was not checked or is incomplete.
  A commit whose tree holds no `bazel/prepush.sh` is incomplete, `prepush <commit>: incomplete, the commit holds no bazel/prepush.sh`, and the push goes on.
  The verdict is that script's exit status: 0 a pass, 1 a FAIL, 3 incomplete, and any other status incomplete; the script's header states the rest of what it gives `bazel/prepush.sh` and reads back from it.
  Once the work has ended, on every path, the script kills the work's session and reads each commit's native failure records before it removes anything, and a nonempty record makes the commit a FAIL whatever its script's exit status, so a check that failed before a kill still refuses the push.
  With no ref, or one the repository lacks, it prints `prepush: no remote-tracking ref of the destination's default branch here, not checked`.
  It exits 0 when no commit is a FAIL, so an incomplete run, a missing remote-tracking ref and the bound let the push go on; 1 for a FAIL, with a line below the checks' own output that names each failing commit; and 128 plus the signal for a SIGINT, SIGTERM or SIGHUP that stopped it; git stops the push on any status but 0.
  It runs its work, `prepush-work` by its path, in a session of its own under `setsid -w timeout -k 10 215`, reads that session's id with `ps`, and once the work has ended sends every process left in that session SIGTERM with `pkill -s`, waits up to 3 seconds while `pgrep -s` finds one, and sends each one left SIGKILL, so a process that started a session of its own, as Bazel's process-wrapper does for each action, is ended by its parent on that SIGTERM; the image installs `procps` (`pgrep`, `pkill`, `ps`) and `util-linux` (`setsid`) for it (`worker.Dockerfile`);

- the rules engine that hook and those wrappers run:
  `legion leak-check` is the shell door to `packages/daemon/internal/leakguard`, and the engine the rules run through, gitleaks, is linked into the `legion` binary as a library, so no pod can meet an absent engine.
  The binary embeds no rule file:
  the private-name rules a pod runs are the deployment's own, which the daemon hands each launch ([The deployment's private-name rules](the-deployments-private-name-rules.md#the-deployments-private-name-rules)).
  So a pod can meet a rule file that is missing or that the guard cannot use, and the guard then refuses every write but a push that can only write to a local path as a setup failure.
  One form runs neither those rules nor the shared check, `legion leak-check credentials <kind>` ([The leak check's credentials form](the-leak-checks-credentials-form.md#the-leak-checks-credentials-form)).
  The rules scan each record of a push as it arrives, and a refusal shows at most 40 lines and counts the rest.
  A commit of at most one parent is read from its blobs: git lists the files it changes one entry at a time, and one `git cat-file --batch` for the commit hands the guard one file at a time, so the pass holds the record in hand, one commit's object and its author, committer and message, the changed file being read (at most 32 MiB, [What the rules read](the-deployments-private-name-rules.md#the-deployments-private-name-rules)), the set of that file's distinct lines, and one line of the file it is compared with, held whole however long.
  A merge is read from its files the same way, each file that differs from the file of every parent compared with each parent's file at its path, so the pass holds no more for a merge than for a commit, beside the paths that the merge's diff against its first parent lists.
  A tag of the push is read whole, one tag of its chain at a time, as a commit's object is.
  What grows with the push is the list of its commit ids and the set of the ids it has read, which starts with every tag, blob and tree id the destination advertises that the clone has, and with a commit the entries it holds back for git's answer on a file with a zero byte, with that answer for each of their paths.

- the shared public leak check those wrappers and that hook run, which is not in the image:
  it is published by tag from a repository the deployment names, and the image carries the pin alone (`ARG LEAK_CHECK_TAG`, exported as `ENV LEGION_LEAK_CHECK_TAG`), so moving the pin is an image build, and a deployment that names a manifest digest (below) moves its `manifest_sha256` in the same change.
  The deployment names the check with one operator setting of two values, set together or not at all: the repository it is published from (`owner/name`) and the check's manifest digest at that tag (64 lowercase hex digits).
  The digest hashes the `sha256sum` output for the tag's home files in the order that tag's `shared/leakcheck/install-files.txt` lists them.
  For `leak-check-v69` and later, run `(cd leak-check && sha256sum public-leak-check.sh public_leak_check.py README.md must-pass-lines.txt gitleaks.toml) | sha256sum`.
  For earlier tags, omit `gitleaks.toml`.
  A launcher script edited beside an unchanged program is therefore another check.
  The two values are `LEGION_LEAK_CHECK_REPOSITORY` and `LEGION_LEAK_CHECK_MANIFEST_SHA256` in the daemon's environment, or the `leak_check` block of `legion.yaml`, whose `repository` and `manifest_sha256` override the two variables one by one:

  ```yaml
  leak_check:
    repository: example-org/deployment
    manifest_sha256: <the manifest digest of the pinned tag's leak-check directory>
  ```

  The loader refuses one value without the other, naming the one that is set and the two places the missing one may come from, a repository that is no `owner/name`, and a digest that is not 64 lowercase hex digits.
  A daemon before the setting refuses the `leak_check` key and ignores the two variables, so a deployment sets the variables first and the release that reads them follows.
  At boot the daemon logs which check it runs: `daemon: the deployment leak check is configured: …`, with the setting's `repository` and `manifest_sha256` as fields of the line.

- the shared check's way into a pod, which takes the setting above:
  the pod's launcher names its pin in its hello, and the daemon reads the check at that tag from the named repository with a read-only token of its own, which its implement App mints as a read lease on that repository's owner (`leakCheckToken`, `internal/daemon/kubernetes.go`).
  The daemon reads each tag once and keeps that served tarball and its manifest digest in memory (`leakguard.Source`).
  It pushes the check's directory to the launcher before it sends any start (`serveLeakCheck`, `internal/runtime/sandbox/launcher.go`).
  The launcher installs it once per launcher process, before any role starts:
  it unpacks the check into a staging directory, records the tag there, runs the check once with `--help` to see that it names its own shapes, and renames the result over `/legion/scratch/leak-check/` (`checkInstall`, `internal/launcher/leakcheck.go`).
  Every role is told that copy as `PUBLIC_LEAK_CHECK`, and the manifest digest as `LEGION_LEAK_CHECKER_MANIFEST_SHA256` (`mainEnvironment`, `internal/runtime/sandbox/manifest.go`, which names the install's own constant).
  The digest a role is told is the one its pod was built under, which the pod's template records (`legion.dev/leak-checker-manifest-sha256`): a pod kept after the deployment moved its worker image's pin and its `manifest_sha256` together holds the install of the old pin, so a role started in it is told the old digest and starts, and every push it makes but one that can only write to a local path is checked by the old pin's check (`keptPod.checker`, `launch.leakChecker`).
  A recorded digest other than the setting's is drift that drains (`leakCheckDrift`): it opens no update round, and the pod keeps its pin until the pod is next made, so a corrected digest, or a moved repository, reaches each issue's next pod ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
  A pod that records none was built under no setting or by a daemon before the record.
  If its reconnected launcher holds no install, the daemon computes the manifest of the tarball it will push to that exact session, records and tells that served digest before the first slice, then starts the role only after that session installs it.
  A served digest other than the setting is drift that drains too, so the kept pod starts safely under its own pin and keeps it until the pod is next made.
  If its launcher holds an install from before, the role is told none and that install runs unhashed, as every check did before the setting, until the pod is next replaced.
  The role's name for the digest is not the daemon's, so a configuration a role loads, `legion config check` among them, never reads one half of the daemon's setting without the other.
  A `legion gh` call that writes nothing is read by the check alone only where the check's `public_leak_check.py` hashes to the sha256 this release's read rule was proven against, which the release compiles in (`ghroute.ReadsProvenCheckSHA256`, `internal/ghroute/reads.go`); under any other check it gets the whole guard, and the digest a role is told plays no part in it.
  Each role's `legion worker-shim` only reads the install, and starts no agent when the install is absent, records another tag, its tag file is refused, or it has a manifest digest other than the one the role is told (`leakguard.Installed`, read by `spawnOnce`, `internal/shim/shim.go`): so a pin moved without the deployment's `manifest_sha256` starts no role.
  Under the digest, the guard of every write but a push that can only write to a local path holds the check it finds to it as well: a check whose manifest digest is anything else, or that misses a file of it, refuses the call, a `legion gh` read included, with `LEAK CHECK SETUP ERROR: <the write>: the shared public leak check found is not the one the deployment names`, naming the digest told and the digest found (`Guard.sharedCheck`, `internal/leakguard/check.go`).
  Where the environment names no check, the shim names the install for everything it starts.
  The pod holds no credential for that repository and reads nothing of Dispatch.

- the shared check's bytecode pair, which keeps each call from compiling the module:
  the pod's launcher runs the served check, its `--help` and, where that help names `--build-bytecode`, its `--build-bytecode`, only from its own copy of the served bytes, unpacked under its build directory (`ServedInstall.BuildDir`, `verifyServed` and `buildServedBytecode` in `internal/leakguard/install.go`).
  The launcher unpacks that copy under the role homes volume, which role-init covers with the rest of the roles directory in every role's namespace, binding back only each role's own directories.
  The launcher runs nothing from the staging copy under the scratch, which every role can write, and only writes there, so no code a role wrote runs in the launcher's namespace during the install.
  It writes the pair its own copy built into the staging copy before the rename, over whatever is there (`placeBytecode`), so the install lands with the bytecode of the check's program and its hash file (`__pycache__/public_leak_check.<cache tag>.pyc` and `.sha256`).
  A pair a role writes into the staging copy before then is replaced; a launcher a role puts there, or a pair it writes there after, lands in the install, and every role refuses that install, since its digests are not the ones the role is told.
  Where the install built a pair, the launcher tells every role it starts the pair's digest too, as `LEGION_LEAK_CHECKER_BYTECODE_SHA256`, `<cache tag>:<sha256>` (`bytecodeCheckerEnv`, `internal/launcher/leakcheck.go`).
  No runtime sets that name: `CheckPod` refuses it in `pod.env` and as a provider key (`launcherOwned`, `internal/runtime/sandbox/manifest.go`), the tmux runtime refuses it in a launch spec, a pane variable and a provider key, and the pod's launcher replaces any value a Kubernetes launch spec carries.
  Where the role is told the pair's digest, its shim starts no agent unless the install holds that pair, built from the install's own program (`readHeldBytecode`, `internal/leakguard/setting.go`), and the guard holds the pair to it in the same read, refusing the call the same way for a missing or changed pair and copying the pair into its private copy beside the manifest files so the check loads verified bytecode and compiles nothing.

- a deployment that names no check, which runs none:
  the daemon logs once at boot that the deployment leak check is not configured, naming the two variables; it pushes no check to any launcher, whatever pin its hello names; its roles are told neither `PUBLIC_LEAK_CHECK` nor the checker, so each shim reads no install and starts its agent; and a write with no check named anywhere is not refused for the check's absence, the guard's visibility read and the deployment's private-name rules still running over every such write but a push that can only write to a local path, where the deployment names a rule file ([The deployment's private-name rules](the-deployments-private-name-rules.md#the-deployments-private-name-rules)).
  A deployment that names neither a check nor a rule file has every write cleared with nothing read.

- the check's launches, rollbacks and tmux panes:
  a launcher whose process installed its pin says so in its hello and is pushed nothing, and a launcher of an older image names no tag and is pushed nothing.
  A new launcher process installs over what the directory held, so the controller's persistent volume never keeps an old check.
  The tag file is read without following a link or waiting on a fifo, and one that is no regular file or is past 256 bytes is read as no install of the pin (`installedTag`).
  A start whose check could not be installed is never sent, and is charged as a launch failure.
  The claim then carries the refusal's sentence as `leakCheckCause`, which begins `the shared public leak check could not be installed:` and says what failed.
  The daemon and the image pins move together, and a rollback of one is a rollback of the other:
  an older daemon pushes nothing and tells no digest, so a new image's shim starts the role, and every write it makes but a push that can only write to a local path is refused for the check its environment names and its pod does not hold.
  A tag of that repository need not be protected for a role to run under the check the deployment named: a tag force-moved to other bytes has another manifest digest, which every shim and guard told the deployment's refuses; the daemon serves its earlier copy of the tag until it restarts.
  A tmux pane installs nothing, because no pin is set there and such a machine carries the check through the check's own installer.
  The daemon resolves that machine's check once per launch and tells the pane where it is, and the manifest digest as `LEGION_LEAK_CHECKER_MANIFEST_SHA256` where the deployment names one (`docs/deployment.md`, "What a pane's `gh`, `git` and `jj` are");

- the leak guard's answers to a role: a refused write is a command that wrote nothing and one of three lines on standard error:
  `LEAK CHECK: refusing <the write>: <the reason>` names a finding or a source ref that moved.
  A private-name refusal shows each match with its record, the rule's description and its line, within the bounds of [The deployment's private-name rules](the-deployments-private-name-rules.md#the-deployments-private-name-rules).
  It shows the text because the agent that would make the write wrote it.
  `<the write>: GitHub answers 404 for <repo>, …` is a wrong name or a credential that cannot see it.
  `LEAK CHECK SETUP ERROR: <the write>: <what could not be made to run>` means a check or a necessary read failed, not that the write names something private.
  `legion leak-check` exits 0 for a write the guard cleared, 3 for one it refused and 2 for either of the other two — the shared check's own statuses — and 128 plus the signal when a SIGINT, SIGTERM or SIGHUP reaches it before it reports the guard's answer, whatever that answer was, and git stops the push on any of them but the first.
  A push can also print one `legion leak-check:` line on standard error if the guard could not read a fork's parent, one if it could not remove a scratch repository, and one if, in a partial clone, it could not fetch in one batch the files of the push that the clone lacks.
  No such line refuses the push or counts as one of the three answers.
  `legion leak-check pre-push` exits 0 with nothing printed for a push that can only write to a local path, which it clears before the guard runs.
  For a push the guard cleared to a destination on the trusted list, a nonzero push-step status is the hook's; a zero status goes on to the source reread (the push step, above).
  A SIGINT, SIGTERM or SIGHUP that reaches the hook before the push step starts ends the hook with 128 plus the signal and starts no step; one that reaches it while the step runs is sent on to the step, whose 128 plus the signal is then the hook's, as it is for a step that exits 0 after it, and a step that has not ended 240 seconds after it, the length of its own bound, is killed.
  A signal sent to the hook's process alone reaches the step once; a terminal's signal goes to the whole foreground group, the step among it, so the step gets it twice, and the step's `stop` ignores the repeat.
  `scripts/e2e/leak-guard-image-job.sh` drives all of this on a published digest, such a push included, as one Job of this section's own shape ([Running a workload in the cluster from a role](running-a-workload-in-the-cluster-from-a-role.md#running-a-workload-in-the-cluster-from-a-role));

- `mise` at `/usr/local/bin/mise`, the binary the Dockerfile's `tools` stage checks against `ARG MISE_SHA256` (the build itself resolves no pin with it):
  two scripts a role runs, `scripts/e2e/lib/install-plugin-profile.sh` and the skill-scenario rig (`packages/pi-legion/scripts/skill-scenarios/rig.sh`), resolve the Oh My Pi pin with `mise where` and `mise x`.
  The image seeds no mise store, so the rig's first run in a fresh pod downloads the pin from GitHub into the role's own `MISE_DATA_DIR`, and mise reads `MISE_GITHUB_TOKEN` when it is set;

- `socat` from Debian trixie's archive, at `/usr/bin/socat`:
  a byte pipe that carries a connection over `kubectl exec` to a port the pod listens on at `127.0.0.1`, such as a dev server an agent runs (`kubectl -n legion exec -i <pod> -c roles -- socat - TCP:127.0.0.1:<port>`).
  `kubectl port-forward` reaches no listener in the pod under gVisor:
  the kubelet dials the pod's host-side network namespace, while the pod's sockets live in gVisor's own network stack.
  socat is one such pipe; `python3` or bash's `/dev/tcp` over the same `kubectl exec` works too.
  A listener bound to `0.0.0.0` is also reachable on the pod IP from inside the cluster, unless the deployment's NetworkPolicy denies that ingress;

- `unzip` from Debian trixie's archive, at `/usr/bin/unzip`:
  `model-gateway/apply_test.sh` of example-org/deployment calls it, and no package runner in the image reaches it.
  A role cannot install it in its pod either:
  the pod's `/usr/local/bin` and `/opt` are read-only, and `apt-get` cannot take dpkg's lock;

- `patch` from Debian trixie's archive, at `/usr/bin/patch`:
  GNU patch, which `packages/envoy/scripts/forced-order.sh` applies its nats-server hooks with, passing GNU patch's `--batch --forward --fuzz=0 --no-backup-if-mismatch`, and which `approve-check.sh` makes its control builds with (`patch -s -p1`).
  No package runner in the image reaches it.
  A role cannot install it in its pod either:
  the pod's `/usr/local/bin` and `/opt` are read-only, and `apt-get` cannot take dpkg's lock;

- `xz`, `unxz` and `lzma` from Debian trixie's `xz-utils` (`lzma` being the alternatives system's link to `xz`), `bzip2`, `pigz` and `unpigz` from its `bzip2` and `pigz`, and `zstd` and `unzstd` from its `zstd`, at `/usr/bin`:
  a repository the workers work reads tar members through `bzip2 -dc`, `xz --format=xz -dc` and `xz --format=lzma -dc` in its binary-scan tests, which read zstd members through `zstd -dc` too, and its farm-shipping script compresses and reads its tarball with `pigz` and stops with `no pigz` where `command -v pigz` finds nothing, so without the four, tests its CI passes fail in a pod.
  The image's `libzstd1` is the zstd library alone, with no `zstd` command.
  No package runner in the image reaches any of the four, and `busybox`, which installs no applet links, puts no `xz` or `bzip2` on `PATH`.
  A role cannot install them in its pod either:
  the pod's `/usr/local/bin` and `/opt` are read-only, and `apt-get` cannot take dpkg's lock;

- GNU tar at `/usr/bin/tar`, which is not Debian's binary but the Dockerfile's `tar` stage's static build on musl of Ubuntu's tar source package, at the version `ARG TAR_VERSION` pins:
  Debian 13's tar follows a link that an earlier archive left and writes outside the extraction folder (CVE-2025-45582), while Ubuntu's own fixed tar, which calls glibc's `openat2`, fails every extraction of a nested member where `openat2` answers `ENOSYS`.
  This build carries gnulib's `openat2`, whose fallback walks the member's path itself when the call answers `ENOSYS`, so it refuses that write and extracts nested members both where `openat2` answers and where it answers `ENOSYS`.
  A patch of this repository makes gnulib's `openat2` retry the kernel's `EAGAIN` from such a lookup up to 16 attempts, so a rename elsewhere on the system does not fail an extraction.
  This tar refuses to extract through a link already in the folder that points outside the folder, or through any absolute link, even one that points inside the folder.
  Debian's tar follows both kinds of link.
  `dpkg-divert` keeps a later install of Debian's `tar` package off `/usr/bin/tar`:
  Debian's binary then lands at `/usr/libexec/tar.debian`, on no `PATH`.
  Against Debian's tar it lacks SELinux context support (`--selinux` says "SELinux support is not available", and no caller in this repository passes it) and message catalogues, and it resolves user and group names through `/etc/passwd` and `/etc/group` alone, the one source the image's `/etc/nsswitch.conf` names for them.
  The build fails unless the image's `tar` is that binary, by path and by SHA-256, the diversion holds, and the checks in `packages/daemon/docker/tar/` pass (the tar gate, which the Dockerfile's header describes).
  `tar-check.sh` runs the tar commands and link cases both where `openat2` answers and where it answers `ENOSYS`.
  `tar-options.sh` runs its fixed option-compatibility cases, the tar options this repository called when each case was written, where `openat2` answers `ENOSYS`.

- `busybox` from Debian trixie's archive, `/usr/bin/busybox` alone:
  the `broker/` tests of example-org/deployment run their scripts under `busybox sh`, and without it they fail with "busybox is not on PATH".
  The package installs no applet links, so `wget` and `sh` stay GNU wget and dash, and a role runs an applet as `busybox <applet>`.
  Its `wget` and `ssl_client` applets check no TLS certificate, so no applet may become the image's `wget`: a role's `wget` would then fetch over https with no certificate check;

- `tmux` from Debian trixie's archive, at `/usr/bin/tmux`:
  the skill-scenario rig's panes need it, and without it in the image a role builds one from source after every pod replacement;

- WebKit's host libraries:
  the 56 Debian packages Playwright 1.64.1, the version `packages/dispatch` locks, names for WebKit on Debian 13, so a role runs the Dispatch browser suite's WebKit projects as the runtime user, which cannot run Playwright's `install-deps`.
  The image carries the libraries and not the browser, which `bun run e2e:install` downloads.
  The Worker Image workflow's build launches that Playwright's WebKit once ([The image is probed before it publishes](the-image-is-probed-before-it-publishes.md#the-image-is-probed-before-it-publishes)).
  A Playwright bump fails this check if its WebKit needs a library the image lacks.

- Liberation Sans, Liberation Serif and Liberation Mono from Debian trixie's `fonts-liberation`, the only fonts fontconfig finds in the image, and fontconfig rules at `/etc/fonts/local.conf` (`packages/daemon/docker/fonts/local.conf`) that give `sans-serif` and `system-ui` Liberation Sans, `serif` Liberation Serif and `monospace` Liberation Mono:
  without them, fontconfig would give Liberation Mono to `sans-serif`, `serif` and `system-ui`, and Chrome would draw CSS `system-ui` in Liberation Mono, as it would a stack such as `Inter, ui-sans-serif, system-ui, sans-serif` where no Inter is installed; with them, Chrome draws both in Liberation Sans.
  The build fails if `fc-match` exits non-zero or names another font for any of the four (`packages/daemon/docker/fonts/check.sh`).

- a generic toolchain for the repositories the workers work, specific to none of them:
  `uv` and `uvx`; `node`, `npm`, `npx` and `corepack` from Node 24 LTS, with `pnpm`, `pnpx`, `yarn` and `yarnpkg` linked to corepack's shims (the links `corepack enable` would write, which uid 1000 cannot);
  the Go toolchain at `go.work`'s version — `go` and `gofmt`, the tree at `/opt/go` (its `GOROOT`, which `go` finds by resolving the `/usr/local/bin/go` symlink;
  the image sets no `GOROOT`), with the warm module cache of the daemon, Envoy and tools modules `go.work` binds, which the second paragraph after this list places;
  the AWS CLI v2's `aws`;
  the Google Cloud SDK 594.0.0's `gcloud` and `bq` and its `gke-gcloud-auth-plugin`, the SDK at `/opt/google-cloud-sdk` with `gsutil` left inside it and off `PATH` (the name and SHA-256 of the plugin's archive are those of the SDK release's manifest, `https://dl.google.com/dl/cloudsdk/channels/rapid/components-v594.0.0.json`);
  azure-cli 2.93.0's `az`, a virtual environment at `/opt/azure-cli` on a CPython 3.13 that uv installs beside it, so the tree runs in any image that copies it whole;
  mikefarah's `yq` 4, the YAML processor, fetched rather than installed from apt because Debian's `yq` is a different program (kislyuk's Python wrapper over `jq`, 3.4.3 in trixie);
  and `kubectl` 1.35, the minor version of the API server of the production cluster the workers run on, which Kubernetes' version skew policy requires within one minor of kubectl (a deployment whose cluster runs another minor layers its own `kubectl` on the image:
  [Per-deployment toolchains layer on top](per-deployment-toolchains-layer-on-top.md#per-deployment-toolchains-layer-on-top)) — all at `/usr/local/bin`, which is on the image's `PATH` and every pod's.
  Each is a pinned release whose linux/amd64 download the build checks against a pinned SHA-256 before unpacking or installing it (the `ARG`s at the top of `worker.Dockerfile`;
  `kubectl`'s is the SHA-256 Kubernetes publishes beside the binary, taken once the binary's Sigstore signature verifies).
  The Google Cloud SDK's pin is the SHA-256 of its versioned archive as it was downloaded on 2026-11-18, since Google publishes none for a versioned archive.
  azure-cli installs from wheels alone, each held to the hash its lock, `packages/daemon/docker/azure-cli/requirements.txt`, names, and uv checks the CPython it runs on against the SHA-256 uv carries for that release.
  The image carries the client and no credential for it: what a worker reaches with `kubectl` is whatever Kubernetes identity the operator's pod gives it.
  A corepack shim runs the version a project's `packageManager` names, or else the default that corepack ships (the image sets `COREPACK_DEFAULT_TO_LATEST=0`, so never npm's newest release), fetched on first use into the user's corepack cache.
  Node, Go, the AWS CLI, the Google Cloud SDK and azure-cli keep their trees at `/opt/node`, `/opt/go`, `/opt/aws-cli`, `/opt/google-cloud-sdk` and `/opt/azure-cli`, outside `HOME`, so no volume a pod mounts under `HOME` shadows any of it;

- `agent-browser` 0.45.0, the browser driver compound-engineering's `ce-dogfood` skill runs when the session offers no built-in browser that covers its test matrix (the tester's and the architect's skill rows hold that skill):
  the release's own linux-x64 binary at `/opt/agent-browser/bin/agent-browser-linux-x64`, checked against the `digest` GitHub gives that asset, and beside it the `skill-data/` and `skills/` of the npm package `agent-browser` at the same version, checked against the sha512 `dist.integrity` the registry gives it.
  The binary serves those files with its `skills` command, so `agent-browser skills get core`, the first step of `ce-dogfood`'s driver, reads the pinned release's guide and downloads nothing.
  `/usr/local/bin/agent-browser` is a link to a wrapper, `packages/daemon/docker/agent-browser/agent-browser`, which runs that binary with `AGENT_BROWSER_USE_SYSTEM_CA=1` only when that variable is unset or empty, for the reason `az`'s wrapper gives ([Per-deployment toolchains layer on top](per-deployment-toolchains-layer-on-top.md#per-deployment-toolchains-layer-on-top)); the paragraph on Debian's root bundle after this list says what the variable reaches and how a caller keeps the release's own roots.
  The wrapper sets no browser executable: agent-browser's own discovery (`find_chrome` in `cli/src/native/cdp/chrome.rs`) takes a browser that `agent-browser install` downloaded into `~/.agent-browser/browsers`, else the first of `google-chrome`, `google-chrome-stable`, `chromium-browser` and `chromium` on `PATH`.
  The image holds none of those but `/usr/local/bin/chromium`, the pinned first-use launcher below, so a Chrome launch runs the pinned build, and every other engine, `--executable-path`, `AGENT_BROWSER_EXECUTABLE_PATH` and the config's `engine` and `executablePath` act as upstream reads them.
  The wrapper sets no browser launch argument or sandbox default.
  `agent-browser install` is upstream's own command: it downloads current Stable into `~/.agent-browser/browsers`, which agent-browser then prefers until that directory is removed.
  agent-browser keeps its sessions' state under `$HOME/.agent-browser`;

- what the capability check (`packages/daemon/internal/capabilities`, which `legion probe-image` runs
  — [the probe subsection](the-image-is-probed-before-it-publishes.md#the-image-is-probed-before-it-publishes)) requires of the image, each outside `HOME` for the same reason:
  the language servers Oh My Pi's LSP tools start when a working directory carries their root markers
  — `gopls` (built static in the Dockerfile's `gopls` stage, at `/usr/local/bin/gopls`), `typescript-language-server` and `pyright-langserver`, the latter two installed under `/opt/language-servers/node_modules` by `npm ci --ignore-scripts` from `packages/daemon/docker/language-servers`'s own `package.json` and `package-lock.json` (the pins live in that `package.json`), with their launchers (and TypeScript's `tsc` and `tsserver`, and the `pyright` CLI) linked at `/usr/local/bin`.
  TypeScript stays on this repository's own major, since `typescript-language-server` runs `tsserver`, which TypeScript 7 no longer ships;
  the server resolves the TypeScript installed beside it unless the repository's own `node_modules` holds one, which it prefers.
  From Debian trixie's archive, at `/usr/bin`:

  - `python3` (the interpreter Oh My Pi's Python eval runs
    — `omp setup python --check` answers `available: true` on it) with Debian's PyYAML, `python3-yaml`, so `python3 -c "import yaml"` answers in a pod (the third paragraph after this list names the gates that need it)

  - `curl`, `wget`, `jq`

  - `flock` (from `util-linux`: the install Legion renders for an installing launch serialises on the issue's shared bun install cache with `/usr/bin/flock`, so a `roles` container whose image lacks it fails every installing launch;
    the apt line names the package even though Debian's `priority:required` set already brings it into the base, so the day a base drops it the build fails instead of every launch in the fleet)

  - `ssh-keygen` (from `openssh-client`, which also brings `ssh`, `scp` and `sftp`:
    they reach no host that `curl`, `wget`, `git`, `python3` and `socat` on the same apt line could not already reach, and what a pod may reach is Legion's decision, the withheld `network` capability row
    — dispatch://LEGION-5, the pod is the boundary, except a workload a role starts where its deployment's cluster admits it and the Service fronting it ([Running a workload in the cluster from a role](running-a-workload-in-the-cluster-from-a-role.md#running-a-workload-in-the-cluster-from-a-role))
    — a declaration the capability report renders, not a network control this repository ships;
    the package's setuid `/usr/lib/openssh/ssh-keysign` and setgid `/usr/bin/ssh-agent` lose those bits in the `runtime-base` stage, and the step that runs the image's probes refuses an image where any file under `/usr/lib/openssh` or `/usr/bin/ssh-agent` carries one)

  - `psql` (from `postgresql-client`: the Dispatch browser suite, which a reader-facing Dispatch change must pass before it merges, is the pair `bun run e2e` and `bun run e2e:clock`, the second running the three wall-clock projects that are out of the first's selection, and both reach `psql` through `packages/dispatch/e2e/psql.ts` — `packages/dispatch/e2e/reset.ts` calls it for every spec's database reset
    — and the local stack `bun run dispatch:local` (`packages/dispatch/e2e/local-instance.ts`) refuses to start without `go`, `psql`, `flock`, `openssl` and `python3` on `PATH`, and without `docker` too unless a `DATABASE_URL` is given;
    the image carries `go`, `flock`, `openssl` and `python3`, a `DATABASE_URL` stands in for `docker`, and `psql` was the one a role had no way to supply, so a role on a digest without it cannot run the suite its own change owes
    — Debian's `psql` is a Perl wrapper around the versioned client, and it resolves because `perl-base` is in the image)

  - `redis-cli` (from `redis-tools`: no repository of the project speaks Redis today, and it is carried anyway, at about a megabyte, because a second image roll costs more than a megabyte)

  - `sqlite3` (a repository's own SQLite fixture or database has no other way to open from a shell, and Oh My Pi's own profile databases under `~/.omp/profiles/legion` are SQLite as well;
    a role's session is not one of them — it is `results.jsonl`, `state.json` and `title` under `XDG_STATE_HOME`, and the session store these pods otherwise use is Postgres)

  - `nc` (from `netcat-openbsd`, for the reachability check a role would otherwise write as an inline Python loop:
    the package ships `/usr/bin/nc.openbsd` and the `nc` name comes from the alternatives system rather than being a file of the package, so every gate asks for `nc` and never `nc.openbsd`)

  - `dig` (from `bind9-dnsutils`, the package trixie's virtual `dnsutils` resolves to:
    how a role whose connection to a service name fails tells "the name does not resolve" from "the packets are dropped")

  - `gcc` (with `libc6-dev`, the libc headers and startup files it links with:
    the C compiler Go's cgo builds with, and Go refuses `-race` without cgo, so they are what lets a role run the race detector;
    the paragraph after the list of what the image carries says how cgo's default is kept)

  - `chromium`, a launcher at `/usr/local/bin/chromium`, not a browser in the image.
    `/opt/chromium-launcher/pin` holds the exact `CHROMIUM_VERSION` and `CHROMIUM_SHA256` from `worker.Dockerfile`.
    Its first real browser call installs that Chrome for Testing in the pod's shared cache, or fails and runs no browser, with no fallback to another browser ([Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod) says how).
    The launcher forwards the caller's arguments unchanged, including Oh My Pi's `--no-sandbox --disable-setuid-sandbox`; it adds no sandbox default.
    The image installs the shared libraries listed in the pinned archive's `deb.deps` directly, not Debian's `chromium` package, so no image layer contains either browser.
    Chrome and its runtime `ABOUT` and `chrome://credits` notices arrive only in the pod's cache; the public image ships none of them.
    `chromium --version` reads the pin and prints `Chrome for Testing <version>` with an explanation that this is the launcher's pin.
    It downloads nothing, creates no browser cache and loads no Chrome shared libraries.
    The image build and browser capability check use that version path; a real browser launch, not that check, proves the downloaded browser can load.
    Oh My Pi and agent-browser both find `chromium` on `PATH`, so their normal browser launch uses this pinned installer rather than downloading a browser of their own.
    The image sets no `PUPPETEER_EXECUTABLE_PATH`; an operator who supplies another executable has chosen another browser, whose own `--version` the capability check runs.

  `jq` and `ssh-keygen` are real binaries so a worker's subprocesses
  — `bun test`, a script, a subagent's shell — find them, where the harness's `jq` builtin reaches only the bash tool.
  A subprocess's `jq` is therefore the image's `/usr/bin/jq`, trixie's, while the bash tool's own `jq` stays the harness's builtin, a different engine (jaq), so an expression is checked with the engine the script will run (`docs/solutions/legion/worker-pane-shell-gotchas.md`, "The bash tool's `jq` is jaq").
  `uv` still installs each project's own Python, from its `.python-version` or `requires-python`, the first time the project runs (`uv sync`, `uv run`):
  in a Sandbox pod that is on the issue's volume ([Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod));
  elsewhere it is uv's default, `~/.local/share/uv/python`.
  The image's `python3` is for Oh My Pi's own eval, not a project's interpreter.

`gcc` on `PATH` would turn cgo on by default (stock Go does whenever it finds a C compiler), so the image keeps it off and a role opts in per command, `CGO_ENABLED=1 go test -race …`, with no `CC`, zig or linker override.
Two places hold the default.
The image's `ENV CGO_ENABLED=0` reaches every process that inherits the image's environment:
the bash tool, subagents, `go test`'s test binaries, a `go/build` reader such as `go/types`' source importer (which reads only the process environment), and a toolchain Go switches to for `GOTOOLCHAIN` or a `go.mod` `toolchain` line.
A `CGO_ENABLED=0` line the build appends to `/opt/go/go.env`, the file Go reads for a distributor's defaults, holds where that environment is scrubbed:
Oh My Pi's Python eval kernel, which starts from an allowlisted environment without `CGO_ENABLED`, and a test that runs `go` under an environment it builds.
The build's toolchain step reads `go env CGO_ENABLED` with the variable removed from the environment and fails unless it is `0`, so the build fails if the `go.env` line is ever lost.
`go env -w CGO_ENABLED=1` does not override the image's `ENV`, because Go ranks the process environment above its `go env -w` file;
and `runtime.kubernetes.pod.env` refuses `CGO_ENABLED`, as it refuses every variable the image's `ENV` sets.
Two cases get Go's own default, cgo on: a scrubbed environment that also switches toolchain (the switched toolchain's `go.env` lacks the line), and a `go/build` reader under a scrubbed environment (it never reads `go.env`).
With `gcc` present both work: the switched toolchain's builds succeed, linked dynamically, and the reader's cgo processing runs.
A deployment still pinning an older image digest has no `gcc` and needs zig as `CC` (`docs/solutions/testing/the-race-detector-runs-in-a-worker-pod-with-zig-as-the-c-compiler-and-a-library-callback-from-an-earlier-test-writes-your-log-sink-INFRA-182.md`).

The image also carries the Go module cache of the daemon, Envoy and tools modules `go.work` binds, so a role's first Go build in this repository reads no package registry.
The build fills it in the Dockerfile's `go-modules` stage, which copies `go.work`, `go.work.sum` and each module's `go.mod` and `go.sum`, runs `go mod download` and copies no source, so a commit never rebuilds it.
The runtime stage copies the download cache alone
— the module zips, `.mod` and `.info` files and their hashes, 380 MiB over 419 module zips
— to `/home/legion/go/pkg/mod/cache/download`, as the runtime user, its files 0644 in 0755 directories, so a role can add a module the cache does not hold.
The extracted module trees are left out:
`go` extracts what a build needs from the zips, and the whole module cache
— those trees and this download cache together — is 2.2 GiB, which buys nothing in every pull.
A pod tells every role `GOMODCACHE=/legion/go/mod` on the issue's volume (`RoleEnvironment`, `packages/daemon/internal/runtime/rolestart/env.go`), which is empty on a new volume and goes with that volume ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod), [A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)), so the image's copy reaches a role as a proxy rather than as its `GOMODCACHE`:
the build rewrites `/opt/go/go.env`'s `GOPROXY` line to `file:///home/legion/go/pkg/mod/cache/download|https://proxy.golang.org|direct`, and the `|` makes a go command fall through to the public proxy after any error, so a module the cache does not hold still resolves.
The `go-modules` stage deletes every `@v/list` and `@latest` file from the cache before the runtime stage copies it, and the final stage's toolchain step fails the build if one is there.
Such a file would name the versions of this image and no other, and a file proxy answers a list request from it with no error, so `go get X@latest`, `go get -u`, `go list -m -u all` and `go list -m -versions` would stop at this image's pins in every repository a role opens.
Without those files the file proxy answers a version query with a 404, and the query falls through to `proxy.golang.org`, while the `.info`, `.mod` and `.zip` of a pinned version still come from the cache.
`go.env` is the place for it rather than the final stage's `ENV`, for the reason the cgo paragraph above gives in reverse:
a variable the image's `ENV` sets is one `runtime.kubernetes.pod.env` may not set, while a `go.env` default leaves `GOPROXY` to an operator, a role, or one command, each of which outranks it through the process environment.
The `go-modules` stage's `go mod download` needs only the checksums in `go.work.sum` and the three modules' `go.sum` files.
Keep those checksums complete so the download makes no checksum database request and creates no `sumdb` directory.
On a branch the check has not run on, a missing checksum can make Go fetch tiles and lookups that vary by hour, so the stage still deletes `sumdb` to ship the same cache bytes for the same module files.
A pod's go reads the cache only through the file proxy, which has never served the checksum database (a go asks for it at `<proxy>/sumdb/<name>/supported`); a go whose own `GOMODCACHE` is the image's fetches from `sum.golang.org` the checksums it lacks, as it does for any module the cache does not hold.

The worker image includes Debian's `python3-yaml` for the release credential check and other scripts that inspect YAML.
Debian's package is the route rather than `pip`, because the image installs system packages in one `apt` step and trixie marks its `python3` externally managed (PEP 668).

`gcloud`, `bq` and `az` trust Debian's root bundle, `/etc/ssl/certs/ca-certificates.crt`, so, as the image's other clients do, they refuse a chain that ends at the distrusted emSign or AAA root.
As the SDK ships, `gcloud` and `bq` trust the CA files it bundles, which hold the compromised emSign and AAA roots.
So the build sets the SDK's installation property `core/custom_ca_certs_file` to Debian's bundle, and turns off the SDK's update check and its usage reporting.
A role's own gcloud configuration, or `CLOUDSDK_CORE_CUSTOM_CA_CERTS_FILE`, overrides that property, as a role's `AWS_CA_BUNDLE` overrides the image's.
`/usr/local/bin/az` is a link to a wrapper, `packages/daemon/docker/azure-cli/az`, which sets `REQUESTS_CA_BUNDLE` to Debian's bundle and `AZURE_CORE_COLLECT_TELEMETRY=no`, each only when it is unset or empty.
The wrapper sets them rather than the image's `ENV`, because Oh My Pi's Python tool starts its kernel with an allowlisted environment, which an `ENV` default would not reach ([Per-deployment toolchains layer on top](per-deployment-toolchains-layer-on-top.md#per-deployment-toolchains-layer-on-top)).
azure-cli 2.93.0 has no setting that stops its version check:
`az` reads `https://azcliprod.blob.core.windows.net/cli` at the first command in a configuration directory, at the first command after its own version changes, and at every `az version` and `az --version` (the wrapper's comment cites the source).
`agent-browser`'s `--use-system-ca` and its variable, `AGENT_BROWSER_USE_SYSTEM_CA`, choose the trust store of four kinds of request the CLI makes itself: those of `read`, `install`, `upgrade` and `doctor`'s network checks.
Without the choice they trust the Mozilla roots the release compiles in (webpki-roots 1.0.5 at 0.45.0), which hold emSign ECC Root CA - G3, a root Debian's bundle in the image does not carry (read in an issue pod on 2026-12-07).
So the wrapper, `packages/daemon/docker/agent-browser/agent-browser`, sets `AGENT_BROWSER_USE_SYSTEM_CA=1`, the system trust store, Debian's bundle, only when the variable is unset or empty.
It reaches nothing else: every other HTTPS request the CLI makes keeps the compiled-in roots, among them the Chrome release feed it reads to warn of an outdated browser (`AGENT_BROWSER_NO_VERSION_CHECK=1` stops that read), a remote browser's endpoint under `--cdp` or `connect`, a `--provider`'s API and a flow replay's requests, and the pages the browser opens are the browser's to verify, against the Chrome Root Store revision the pinned Chrome for Testing carries.
A caller keeps the compiled-in roots with `AGENT_BROWSER_USE_SYSTEM_CA=0` (or `false`, or `no`) or with `--use-system-ca false`, which outranks the variable.
The variable outranks the `useSystemCa` of `~/.agent-browser/config.json`, so under the wrapper that setting has no effect.

With no kubeconfig, `kubectl --request-timeout` dials `localhost:8080` ([kubernetes/kubernetes#93474](https://github.com/kubernetes/kubernetes/issues/93474)), so use `timeout`.

It runs as user `legion` (uid 1000, declared numerically so `runAsNonRoot` can verify it from the image alone) with `HOME=/home/legion`, which must be writable (OMP writes logs and `models.db` under `~/.omp/profiles/legion`;
every session is a row in the session database).
The image sets `USER=legion` too, so a process that reads `USER` finds the runtime user's name there (the skill-scenario rig's scripts run under `set -u`).
Like every variable the image's `ENV` sets, `runtime.kubernetes.pod.env` may not set `USER`: `legion start`, `legion config check` and the daemon's boot refuse it, whatever digest the deployment pins (`ImageEnv`, `packages/daemon/internal/runtime/sandbox/operatorpod.go`).
Mount writable volumes below the profile directory, never at `/home/legion` itself:
everything the image-time probe proved lives under `HOME` — the CodeGraph plugin's link and the lock at `~/.omp/profiles/legion/plugins`, the natives at `~/.omp/natives`, the warm Go module cache at `~/go/pkg/mod/cache/download` — and a volume at `HOME` (an `emptyDir`, or a `HOME` volume under `readOnlyRootFilesystem`) shadows all of it silently.
It is `linux/amd64` only: the OMP fork release has no linux/arm64 build.
One commit ⇒ one image, with one exception:
a fresh pod still loads the image's own copies of `@sjawhar/pi-envoy` and `@sjawhar/pi-legion`, from the commit, never from an npm release, but a role relaunched onto a newer plugin contract in a kept pod loads the release's published pair, installed from npm under the generation directory ([Contract discipline](contract-discipline.md#contract-discipline))
— what the image does take from npm is pinned:
the CodeGraph CLI, the CodeGraph plugin, TypeScript and the two npm language servers all by the committed lockfiles under `packages/daemon/docker/` (`codegraph`, `omp-plugins`, `language-servers`), and `agent-browser`'s skill files by the sha512 the registry gives its package (`ARG AGENT_BROWSER_PACKAGE_SHA512`).

## Distribution image

To keep the operating-system and toolchain layers cached across Legion releases, copy Legion's files after installing the base and toolchain:

```dockerfile
FROM ghcr.io/cybermonklabs/legion-dist@sha256:<distribution-index-digest> AS legion-dist
FROM <your-linux-amd64-worker-base>
COPY --from=legion-dist / /
```

Use the distribution digest in the `publish_worker` job summary of the `Publish Legion packages and worker` workflow for `legion-v<version>`.
The registry tags that same index with `<version>`.
Verify the index digest against the source commit of `legion-v<version>`:

```sh
gh attestation verify "oci://ghcr.io/cybermonklabs/legion-dist@$DIST_DIGEST" \
  --repo cybermonklabs/legion \
  --cert-identity 'https://github.com/cybermonklabs/legion/.github/workflows/worker-image.yaml@refs/heads/main' \
  --cert-oidc-issuer 'https://token.actions.githubusercontent.com' \
  --source-ref refs/heads/main --source-digest "$RELEASE_COMMIT" \
  --deny-self-hosted-runners
```
If an infrastructure failure interrupts publication, re-run the failed jobs from that release so they use the same reservation.
A new plan can skip the distribution if the Legion version is already public.
GitHub creates the package as private on the first upload.
Package visibility is separate from publication.
The distribution image has no operating system or entry point and cannot run by itself.

Use a Linux amd64 base with glibc 2.41 or newer, the supported baseline from Debian 13.
The base provides the Legion user and writable home, the launcher mount points, CA certificates, shells, and any tools your worker needs.
Install Git at `/usr/bin/git`, Jujutsu at `/usr/local/bin/jj`, and GitHub CLI at `/usr/local/libexec/gh-real` for the copied wrappers.
Install stock kubectl at `/usr/local/bin/kubectl` in the base.
Install any deployment-specific wrappers for the copied executables after this copy.
Legion's bundled plugins run on Oh My Pi or Bun, both included.
The image also carries Pi Dispatch at `/opt/legion/pi-dispatch`.
The distribution includes the checksum-pinned Codex runtime and its notices, the Codex Envoy plugin and the Codex role server.
The base must supply each capability the daemon checks at boot.
Install `node`, `npm`, `gopls`, `typescript-language-server`, and `pyright-langserver` on `PATH`.
Install Chromium on `PATH` or set `PUPPETEER_EXECUTABLE_PATH` to its executable.
Install the CodeGraph command and link its Oh My Pi plugin into the Legion profile.
Provide a Python interpreter that passes `omp setup python --check --json`.
Provide the other commands in the [toolchain row of the boot probe](../../packages/daemon/internal/capabilities/capabilities.go).

Set the final image's `org.opencontainers.image.source`, `org.opencontainers.image.version` and `org.opencontainers.image.revision` labels from the distribution image's configuration.
Set the worker user, its home as the working directory, and `ENTRYPOINT ["legion"]`.
Set these values in the final image's environment:

```text
AWS_CA_BUNDLE=/etc/ssl/certs/ca-certificates.crt
CGO_ENABLED=0
CODEGRAPH_NO_WAL_DEFER=1
COREPACK_DEFAULT_TO_LATEST=0
DO_NOT_TRACK=1
HOME=/home/legion
LEGION_OMP_PATH=/opt/omp/bin/omp
OMP_PROFILE=legion
PATH=/opt/legion/bin:/opt/omp/bin:/opt/codegraph/bin:/usr/local/bin:/usr/bin:/bin
PUBLIC_LEAK_CHECK_GITLEAKS=/usr/local/bin/gitleaks
USER=legion
```

Copy `LEGION_LEAK_CHECK_TAG` from the distribution image's configuration and install the matching Gitleaks binary at `PUBLIC_LEAK_CHECK_GITLEAKS`.
`legion probe-image` reads `LEGION_OMP_PATH` from the probe container's environment.

The `legion-dist-inventory` artifact on the release run lists every packaged file and link in `dist-files.txt`.
The distribution does not carry cloud SDKs, build toolchains, browsers, CodeGraph, or a home directory.
Run the image build's probe as the Legion user on the completed image, with the base tools installed.

```sh
legion probe-image \
  --plugin-root /opt/legion/pi-legion --envoy-plugin-root /opt/legion/pi-envoy \
  --skip-agent-models
```

## Moving the pin to a new upstream base

Oh My Pi can change what an agent without a terminal gets, while the suites of both plugins stay green.
Before you move `.omp-pin` to a release on a new upstream base:

1. Search the new source for `isInteractiveHost`, `hasUI` and `isRpcMode`, and list each setting that the new release adds, whatever its default.
   Compare each with the release that runs today.
   The daemon's `omp-worker-settings.yml` (`OMPWorkerSettingsYAML` in `packages/daemon/internal/runtime/omp_worker_settings.go`) sets what a role must keep.

2. Begin a session with the release that runs today, continue it with the new one in RPC mode, and have it call `handoff_complete`.
   An old session goes on sending fields that the new release no longer takes off a call, and a tool that refuses an unknown field then refuses the handoff.

3. Run `//packages/daemon/internal/daemon:daemon_step_models_chain_test`, in which several roles hand off to each other with the real program.
   The required `ci` does not run it.
