#!/usr/bin/env bash
# Release source-state publisher, shared by the release workflows.
#
# The workflows split each release into a build job, which runs the
# dependencies' code and holds no credential, and a publish job, which holds
# the credentials and runs no dependency code. `version`, `check-built`,
# `extract-built`, `no-credential`, `fold-notes`, `pair-version` and
# `legion-targets` are the build job's; `release`, `add-asset`,
# `release-section`, `section-sha256`, `release-gaps`, `restart`, `push-tag`, `push-pin`,
# `hand-over`, `plugin-pair`, `legion-assets` and `aws-provider-notes` the publish job's; `tag`,
# `tagged` and `handed` serve both; `aws-provider-decision` is a job's that holds the
# repository's read alone; `fold-orphans`, `fold-check` and `version-paths` are
# a pull request's; `pin-commit` is for whoever opens or updates the release-pin
# pull request.
#
# A release's version is X.Y.Z, each field a number without leading zeros,
# except under the tag prefix envoy-infra-aws-v, the patched AWS provider
# plugin's own releases, whose version is X.Y.Z-infra8591.N, N above 0
# (packages/envoy/infra/aws-provider/pins.json): `tag`, `tagged` and `handed`
# hold each prefix to its own form, below written X.Y.Z for both.
#
# version:   the one version step every build job calls: print the release
#            this checkout gets, as the three lines `version=`, `tag=` and
#            `skip=` the caller appends to $GITHUB_OUTPUT (on skip, version
#            and tag are empty). A tag an earlier attempt pushed for this
#            checkout (`tagged`, below) is released again. Otherwise the
#            newest <tag-prefix> tag is the previous release, and
#            release-bump.sh, beside this script, computes the next version
#            from the commits since it that touch the <paths> after --, with
#            every --patch-path passed through. Without such a tag the release
#            line has not started, which is an error, unless --first-npm names
#            the npm package whose published version stands in for the tag,
#            over the whole history: 0.0.0 when the error code of npm's JSON
#            answer (`npm view --json`) is E404, that it has no such package,
#            and an ::error:: when npm fails any other way, or when no jq is
#            on PATH to read that answer, which npm is then not asked for.
#            `.github/scripts/release-bump.sh#empty` (no commit in the paths) and `none` (no version-bumping
#            commit: a ::notice and a job-summary line) both give skip=true.
#            --expect <X.Y.Z> is for a publish job checking what its build job
#            handed it. When the tags now give another version, or nothing to
#            release, another run took the tag first: a ::notice says so, and
#            the command exits 3 when nothing of this checkout is left to
#            release (the tags give nothing to release, or another run tagged
#            this checkout itself) or 4 when the tags give a version for
#            commits no release holds yet, which a new run must build. No other
#            outcome exits 3 or 4. Every log line, notice and error goes to
#            stderr, so stdout holds the three lines on exit 0 and nothing
#            otherwise.
# version-paths: print the <paths> of `version`'s own arguments, the words
#            after its --, each ended by a NUL, and nothing else. It runs
#            `version`'s one parse of them, so a word `version` reads as an
#            option or an option's value is not printed, and what `version`
#            refuses before it reads a tag is refused here, with the same
#            ::error:: and exit 2. It reads no repository, tag or npm.
#            .github/scripts/check-legion-release-paths.sh runs it over
#            release.yaml's LEGION_VERSION_ARGS to learn which words reach git
#            as the release's paths.
# restart:   what a publish job runs when `version --expect` exited 4: see to
#            it that a run of <workflow-file> on this run's branch
#            ($GITHUB_REF_NAME, which is main for every publish job) releases
#            this checkout, with $GH_TOKEN for gh. The branch is fetched right
#            after the runs are listed, so every listed run's commit is here. A
#            run of the workflow on the branch with a higher run number than
#            $GITHUB_RUN_NUMBER, not finished, whose commit holds HEAD, is
#            left to release it: it publishes a release holding HEAD, loses in
#            turn and runs this itself, or fails where a person sees it. A
#            ::notice names it and nothing is started. Only a later run counts,
#            so two runs of one commit never each leave the release to the
#            other. Otherwise a workflow_dispatch of <workflow-file> on the
#            branch with lost_races=<lost-races>+1 starts a run, which decides
#            the version again from the tags as they are then, and a ::notice
#            names the run URL gh printed. <lost-races> is how many runs
#            before this one each lost their version and started the next, a
#            count from 0 to 99 (anything else exits 2, starting nothing). At 3
#            nothing is started and the command fails with an ::error:: naming
#            the command a person runs: each loss means another run published
#            in between, so a chain that long means something keeps moving the
#            tags. A commit left to another run loses an image and a version
#            number of its own, never its change:
#            .github/ci-notes/release-envoy-listener.md#why-only-the-newest-waiting-push-builds-and-why-a-dispatch-is-never-replaced
#            says why, and is the one copy of that reasoning. The run started
#            here is a workflow_dispatch, which release-envoy-listener.yaml's
#            workflow-level group keys on its run id, so it is a group of its
#            own and no newer push replaces it while it waits.
# tag:       create the release tag <tag> on $GITHUB_SHA, the commit the
#            release run started on, which main contains, as the legion-v,
#            legion-envoy-v and envoy-infra-v tags always named it; pushes
#            nothing (`push-tag` pushes) and commits nothing. Nothing of a
#            release is committed: the tags record every version, so no file
#            of this checkout is written and a package's committed manifest
#            keeps whatever version was last written to it. Only a publish job
#            runs it: nothing else needs the tag, since fold-notes bounds a
#            release's entries by HEAD, the commit this tags. <version> is the
#            release's version, of the form <tag>'s prefix takes, and a <tag>
#            under envoy-infra-aws-v must be that prefix and <version>;
#            $GITHUB_SHA must be 40 lower-case hex; any of them refused is an
#            ::error:: and exit 1. The tags are
#            fetched first, so a tag pushed since the checkout is seen. A tag
#            of that name already on $GITHUB_SHA is reused; one on any other
#            commit is an ::error:: naming both commits, and nothing is
#            tagged.
# tagged:    print the release tag an earlier attempt pushed for this
#            checkout, or nothing: the newest <tag-prefix> tag on HEAD itself,
#            the commit `tag` tags. A re-run of a release job checks out the
#            same commit, with every tag its first attempt pushed, and a
#            second run on the same commit sees the first run's tag; `version`
#            reads this to release that tag again, where computing the next
#            version from the tag would find an empty range and skip. The
#            version is the tag's name, which anyone who can push a tag
#            chooses, so that tag must be <tag-prefix>X.Y.Z, each field a
#            number without leading zeros: any other name fails with an
#            ::error:: on stderr naming it. A tag listing git fails to make is
#            an ::error:: too, never nothing, which `version` would read as no
#            earlier attempt.
# pair-version: print the version npm carries for a package in this run:
#            <released version> when the caller gives one, else the version of
#            the newest <tag-prefix> tag when that tag's name is
#            <tag-prefix>X.Y.Z, else nothing. The newest is the highest by
#            version order of the name (`--sort=-v:refname`), picked first and
#            checked after: a newest tag no release made prints nothing
#            instead of reaching past it to an older one. release.yaml's
#            legion_build (release-plugin-versions.sh) and `plugin-pair`,
#            which its publish job runs, each decide for themselves which
#            build result, skip output and step outcome mean "this run
#            released it" and hand the version over; a package that released
#            nothing in the run carries the version of its newest tag, since a
#            release commits nothing and the tags alone say what was published.
#            A <released version> that is given and is not X.Y.Z is an
#            ::error:: and exit 1, never the newest tag: the caller means a
#            release it just made, and falling through would link the previous
#            plugin with no word said. Nothing printed is a release that did
#            not publish, which both callers refuse.
# plugin-pair: print the plugin pair npm carries for this run, which
#            release.yaml's publish job checks before legion is released and
#            the worker image attested: for @sjawhar/pi-envoy and
#            @sjawhar/pi-legion each, the version it carries once the run is
#            through, or nothing when its release in this run did not publish.
#            It takes no argument and reads four variables of the step's env
#            for each plugin, PI_ENVOY_* and PI_LEGION_*: _RESULT, its build
#            job's result; _SKIP, that job's skip output; _RELEASED, the
#            outcome of the publish job's "Create GitHub release" step for it;
#            and _VERSION, the version its build job handed over. A build that
#            did not succeed gives nothing, and so does one that released
#            whose release step did not succeed; one that released gives its
#            version and one that skipped the version of its newest tag, each
#            through `pair-version`. Each plugin with nothing is a ::warning::
#            on stderr. Stdout holds the three lines `ok=` (true only when
#            both plugins have a version), `pi_envoy_version=` and
#            `pi_legion_version=`, which the caller appends to $GITHUB_OUTPUT,
#            on exit 0, and nothing otherwise: a released version that is not
#            X.Y.Z is `pair-version`'s ::error:: and exit 1.
# why: .github/ci-notes/release.md#what-the-plugin-pair-check-decides
# release:   make the GitHub release of <tag>, in $GITHUB_REPOSITORY, carry
#            this run's <asset>s and be published. A release that does not
#            exist is created (`--verify-tag`, with generated notes, or the
#            --notes given). A published one is reused as it is, or, with
#            --upload-to-published, gets these assets over its own. A draft gets
#            these assets over its own (`--clobber`) and is then published. A
#            draft is one an earlier attempt's `gh release create` left between
#            creating and publishing it: gh deletes that draft itself when an
#            upload fails, so only a job cancelled or lost mid-upload leaves
#            one, possibly short of assets. A failed upload leaves the draft
#            unpublished; either failure fails the step, naming the release.
# add-asset: put <asset>, one file, on the published GitHub release of <tag>,
#            in $GITHUB_REPOSITORY, as a new asset named for the file, and
#            never over an asset the release holds. The release is read
#            through GitHub's REST route for a tag, which answers a published
#            release alone: its 404 (a draft, or no release), any other failed
#            read and an answer whose draft is not false are each an ::error::
#            and exit 1, with nothing written. The asset then passes the leak
#            guard, and `gh release upload` runs without --clobber: gh refuses
#            a name the release holds by its own read of the release, and
#            GitHub refuses one an asset took after that read (422,
#            already_exists), so neither replaces an asset. After a failed
#            upload the release is read again, and when it holds an asset of
#            that name the command says so and exits 3, for the caller to
#            compare that asset with <asset>; any other failure exits 1, and a
#            usage error 2. It creates no release, publishes no draft and
#            edits nothing. The read and gh's upload are separate requests, so
#            a release made a draft between them can still get the asset, and
#            stays a draft.
# release-section: write one section into the body of the GitHub release of
#            <tag>, in $GITHUB_REPOSITORY: the <heading> line, a blank line and
#            the bytes of <content-file>, which is '-' to read the content from
#            standard input. Every other line of the body gh prints is kept in
#            its order, and a section the body already holds under that heading
#            - that line, trailing blanks and a CR apart, and everything down to
#            the next heading of level one or two - is dropped before the new
#            one is appended. The write is a replace and not an append because
#            every caller is a step a re-run runs again: it renders the same
#            entries, or names the digest the version tag points at now, and an
#            append would leave the body holding that section twice. A body
#            already holding exactly what would be written, trailing newlines
#            apart, is left alone and nothing is edited; which of the two it did
#            is said on stdout. The heading must be a level-two heading line
#            ('## ' and a title), the one shape a later run finds again, and the
#            content must be a file that is not empty, or the heading would
#            stand over nothing: either is an ::error:: naming it, with nothing
#            written. It runs gh, awk, sha256sum, cut, sleep, the shell and the
#            leak guard below alone, as every caller is a job holding a
#            credential. GitHub can answer a read of a release it has just
#            created as no release, or a read of a body it has just edited with
#            the body before the edit, so the body is read up to six times, with
#            waits of 1, 2, 4, 8 and 16 seconds between the reads, until a read
#            succeeds and, with --after <heading> <sha256>, the body it gives
#            holds that heading's section with the content whose
#            `section-sha256` that is: a section an earlier step wrote, which a
#            write over an older body would drop or roll back. A body no read
#            gives so is an ::error:: naming why, and nothing is written. The
#            --after heading is held to the same shape as <heading>, and its
#            digest must be 64 lower-case hex and not the digest of no text,
#            which a body without that section would match.
# section-sha256: print the digest release-section --after compares, of
#            <content-file>, which must hold a line of text: the sha256 of its
#            text with a carriage return dropped from each line's end and the
#            blank lines before its first line of text and after its last
#            dropped, which is what a later read of the body gives under the
#            heading release-section wrote it under. A file of blank lines is
#            refused, as its digest is that of a body without the section, and
#            so is a file with a line starting '# ' or '## ': in a body that
#            line ends the section, so no read would give the whole content.
# aws-provider-decision: decide what release-envoy-infra.yaml's AWS provider
#            route does with <tag>, envoy-infra-aws-v and the version
#            pins.json names, from the checkout's source identity <identity>
#            (64 lower-case hex, `build.sh identity`), and print the one line
#            `action=` the caller appends to $GITHUB_OUTPUT, on exit 0. A
#            complete release of <tag> is a published one holding each <file>,
#            <record> and SHA256SUMS, whose SHA256SUMS lists <record> and each
#            <file> once and <record>'s own digest, and whose <record> (a JSON
#            file, `build.sh record`'s) holds an `identity`. The tags are
#            fetched first, as `tag` fetches them. No tag <tag>: build. A
#            complete release recording <identity>: none, nothing to do. A
#            release whose <record> records another identity: an ::error::
#            naming both, since the build inputs changed under a version a
#            release holds and pins.json needs a new one. A tag whose release
#            is not complete, published short of files or not published:
#            finish, a build that publishes the files that release lacks to
#            that tag, where the tag names $GITHUB_SHA (40 lower-case hex), and
#            elsewhere an ::error:: naming both commits. A published SHA256SUMS
#            that does not list <record> and each <file> once, or whose digest
#            of a published <record> is not that file's, is an ::error:: too,
#            since a published checksum file is never changed. Each refusal
#            exits 1 and prints no action, as does a lookup that fails other
#            than with GitHub's 404, which the REST route for a tag answers
#            for a draft and for no release alike.
#            Each <record> and <file> is a file name of letters, digits, '.',
#            '_' and '-', which gh reads as a pattern.
# release-gaps: name what a publish job uploads to the GitHub release of <tag>,
#            in $GITHUB_REPOSITORY, from <dir>, which holds each <file> this run
#            built and no SHA256SUMS, and print `published=`, then the
#            multiline outputs `subjects` (the files to attest) and `files`
#            (the files to upload), each as <dir>/<name>, which the caller
#            appends to $GITHUB_OUTPUT, on exit 0. Where the REST route for a
#            tag answers GitHub's 404, a draft or no release: published=false,
#            <dir>/SHA256SUMS written over every <file>, every <file> attested
#            and every <file> and SHA256SUMS uploaded, by `release`. Where it
#            answers a published release: published=true, and the files it
#            lacks alone are attested and uploaded, each by `add-asset`, which
#            replaces no asset. A published SHA256SUMS is never changed, so
#            each lacking file must be one it lists once with the digest this
#            run built; any other is an ::error:: naming each such file and
#            both digests, with nothing uploaded. A published release without
#            SHA256SUMS gets one, written into <dir> from the digests of the
#            files it holds, downloaded, and of the files this run built that
#            it lacks.
# aws-provider-notes: print the "## AWS provider" section a component release
#            <tag>, envoy-infra-vX.Y.Z, carries when the AWS provider version
#            it accepts, pins.json's version at <tag>, is not the previous
#            release's: the highest envoy-infra-vX.Y.Z tag below <tag>, read at
#            that tag, where no such tag and no pins.json there each count as
#            another version. The section names the version, its release's tag
#            envoy-infra-aws-v<version> in $GITHUB_REPOSITORY and that
#            release's download URL, each with the version written out, then
#            copies the consumer contract from its one source,
#            packages/envoy/infra/README.md at <tag>: the section under the
#            heading line `#### The consumer contract`, down to the next heading
#            of level one to four (provider_contract), with each
#            `envoy-infra-aws-v<version>` and `${VERSION}` in it written as
#            that tag and that version, so the notes name the one release
#            to select and hold neither pattern. It prints nothing where
#            the version is the previous release's or <tag> holds no pins.json,
#            and an ::error:: and exit 1 for a <tag> the checkout lacks, a git
#            read that fails, a pins.json version of another form, and a
#            README.md without that heading or with nothing under it. The
#            caller writes what it prints with `release-section`.
# Every GitHub call of `restart`, `release`, `add-asset`, `release-section`,
#            `release-gaps` and `aws-provider-decision` goes through gh_wait_reset of gh-read.sh,
#            beside this file, which waits out a spent API budget within the
#            step's JOB_TIMEOUT_MINUTES and fails by name past it; it runs gh,
#            the shell, mktemp, cat, rm, grep, head, date, sleep, timeout, awk
#            and getconf, reads /proc, and sources nothing. A `release` create
#            GitHub refuses after gh created the draft leaves the draft, which
#            the step's re-run publishes, as any other failed upload does.
# push-tag:  push the local tag <tag> to $GITHUB_REPOSITORY on GitHub over SSH
#            with the deploy key in $DEPLOY_KEY, for a job whose checkout keeps
#            no credential. The key and GitHub's host keys, pinned below, go
#            into a directory of its own that only the runner's user can read,
#            removed when the script exits, pushed or not (deploy_key_env).
#            ssh reads no config file,
#            offers only that key, never prompts, and refuses any host key but
#            the pinned ones; GitHub publishes them at `gh api meta --jq
#            .ssh_keys`, which release-push.test.sh compares with these when
#            it can reach GitHub.
# push-pin:  for the release <tag> names, which must be the run's commit
#            $GITHUB_SHA, write the commit that moves PREVIOUS_RELEASE_COMMIT
#            of packages/envoy/scripts/dispatch-build-pins.txt to $GITHUB_SHA,
#            on $GITHUB_SHA, with git's plumbing alone (no checkout, index or
#            work tree of the clone is written), force-push it to the branch
#            release-pin with the deploy key, as push-tag pushes a tag, and
#            read the branch back. One branch, moved to each release, so no
#            release leaves a branch nobody merges; INFRA's controller opens or
#            updates the one pull request from it (INFRA-7803's spec, "Who
#            moves the pins"), and no workflow does, since GitHub starts no
#            workflow for a pull request GITHUB_TOKEN opened, which could then
#            never pass its checks. A tag outside legion-envoy-v*, a file with
#            no single PREVIOUS_RELEASE_COMMIT line, a tag this clone lacks, a
#            tag on another commit, a refused push, and a branch that after the
#            push holds another commit, are each an ::error::, with nothing
#            pushed or the branch head named. The commit is pin_commit_for's,
#            one value for a release wherever it is written, which pin-commit
#            prints. Before the push it exits 0 with a ::notice::, pushing
#            nothing, where $GITHUB_SHA is an ancestor of the commit main pins
#            (a re-run of an older release's job after the pin pull request
#            merged), or of the commit the branch pins while the branch's head
#            is that later release's own pin commit (a re-run after a later
#            release moved the branch). Any other head is replaced.
# pin-commit: print the commit push-pin pushes for the release <tag> names,
#            written as push-pin writes it (pin_commit_for): its author is
#            github-actions[bot], both its dates the release commit's, and its
#            message names the release, with a type that bumps no version. It
#            needs no key and no GITHUB_SHA, and pushes nothing, so whoever opens
#            or updates the release-pin pull request compares the branch's head
#            with it (.github/ci-notes/release-envoy-listener.md). A tag this
#            clone lacks, and a file with no single PREVIOUS_RELEASE_COMMIT line,
#            are each an ::error::.
# check-built: check <tar>, a build of the Claude Envoy plugin, for what
#            extract-built and the plugin's release accept, holding no
#            credential and writing nothing.
#            packages/claude-envoy/scripts/verify-build.sh runs it (that
#            script's header names the jobs that run it), so a pull request
#            fails for whatever a release's build job would refuse. <tar>
#            holds the package's dist/ and legion/ (`tar -cf <tar> -C
#            packages/claude-envoy dist legion`) and is checked from its listing:
#            every member a regular file or a directory (no symlink, no hard
#            link, nothing else); every name dist or legion, then path
#            components of letters, digits, '.', '_' and '-' only, so no
#            absolute path, no member outside the two directories, and no '..'
#            component; every member under legion/ a part of a role's
#            generated plugins, legion/roles/<role>/<plugin> for a
#            row of the role skill table and a plugin of legion, superpowers
#            and compound-engineering: its .claude-plugin/plugin.json and
#            skills/, and also agents/ and hooks/hooks.json for legion and
#            LICENSE for the other two; no regular member with an execute,
#            setuid, setgid or sticky bit but a script a skill runs by its
#            path (skill_scripts below), which must be -rwxr-xr-x wherever its
#            skill is, beside each sibling skill whose scripts it runs; and
#            the files every build holds present: dist/envoy-channel.js,
#            dist/session-hook.js, dist/session-title-hook.js,
#            dist/dispatch.js, dist/THIRD_PARTY_NOTICES, and, for each role, each
#            plugin's manifest, a community plugin's LICENSE, and legion's
#            hooks/hooks.json and a file under its agents/. Each refusal is an
#            ::error:: naming the member, and exit 1.
# extract-built: put <tar>, a build of the Claude Envoy plugin, into this
#            checkout, holding no credential. The tar is checked as
#            check-built checks it, each refusal an ::error:: naming the
#            member with nothing changed. Then packages/claude-envoy/dist and
#            packages/claude-envoy/legion under the repository's root (`git
#            rev-parse --show-toplevel`) are replaced by the tar's content, so
#            a file the tar lacks is deleted; a failed extraction is an
#            ::error::. release.yaml's claude_envoy_build runs it to pack the
#            build into the release's tarball, in its own disposable checkout.
#            Neither directory is tracked, and nothing a person runs locally
#            writes them.
# handed:    check what a build job handed a publish job before the publish job
#            acts on it, and print the release tag, <tag-prefix><version>. The
#            version is the build job's output, so it must be X.Y.Z, each field
#            a number without leading zeros. <dir> must hold exactly the
#            <file>s, each a regular file (a symlink is not), and nothing else
#            at any depth. The caller builds the <file> names from the version
#            and its own checkout, so the build job chooses the files' bytes but
#            not their names; what the publish job writes into <dir> itself,
#            such as SHA256SUMS, it writes after this check. Every refusal is an
#            ::error:: on stderr naming what is wrong, and prints no tag.
# hand-over: the first step of each npm package's publish in release.yaml's
#            publish job: check what its build job handed over, and print the
#            three lines `tag=`, `name=` and `stem=` the caller appends to
#            $GITHUB_OUTPUT, on exit 0, and nothing otherwise. It puts the
#            checkout back on $GITHUB_SHA, the run's commit, which must be 40
#            lower-case hex (`git checkout --force --detach`, then `git clean
#            -ffdx`, whose lines go to stderr), and reads the package's name
#            from <manifest>, a package.json of that commit. The stem is the
#            name without its @ and with each / a -, then -<version>, as Bun
#            names a packed tarball (sjawhar-pi-legion-1.2.3.tgz), so the build
#            job chooses the tarball's bytes and not its name. `handed`'s
#            check of <tag-prefix>, <version> and <dir>, holding exactly
#            <stem>.tgz, then refuses what it refuses and gives the tag. A
#            <version> that is not X.Y.Z is refused before the checkout moves.
#            The Codex plugin has no tag of its own: its step passes
#            claude-envoy-v, and the steps after it read only name and stem.
# why: .github/ci-notes/release.md#what-the-envoy-plugins-hand-over-check-refuses
# legion-targets: print the targets .github/go-release-targets.json lists for
#            legion, one <os>/<arch> a line in the list's order, and nothing
#            else. Every script and workflow step of this repository that
#            acts on that list runs it and reads its lines as they are:
#            release-build-legion.sh, which builds the targets it prints;
#            check-legion-release-paths.sh, a pull request's release path
#            check; `legion-assets`, which release.yaml's publish job runs and
#            which names the archives it checks after them; and
#            go-release-notices.sh, which writes each target's notices and
#            checks Bazel's legion builds (//.github/scripts:go_release_notices).
#            No other reader holds a rule of the list: a list this refuses fails
#            that target and check_legion_release_paths, which a change to the list
#            runs. Each entry must
#            be two names of lower-case letters and digits on each side of
#            one /, as every GOOS and GOARCH go knows is: go builds an empty
#            GOOS or GOARCH for the host's own and refuses a padded one only
#            when it builds, and a reader that split the list into words
#            would read either another way. An empty list, an entry of
#            another shape, named as JSON, a list jq cannot read and a
#            legion key that is no list are each an ::error:: and exit 1,
#            with nothing printed, so no caller keeps a rule of its own for
#            them. It reads the list beside this script, at
#            ../go-release-targets.json, so the checkout whose copy runs is
#            the one whose list it reads.
# legion-assets: the first step of legion's publish in release.yaml's publish
#            job: put the checkout back on $GITHUB_SHA as `hand-over` does,
#            name the archives legion-<os>-<arch>.tar.gz after the targets
#            `legion-targets` prints from that commit's list, run `handed`'s
#            check of legion-v, <version> and <dir>, holding exactly those
#            archives, and write <dir>/SHA256SUMS over them. Stdout holds what
#            the caller appends to $GITHUB_OUTPUT, on exit 0, and nothing
#            otherwise: `tag=`, then the two multiline outputs `subjects`,
#            each archive's path, between `subjects<<SUBJECTS` and `SUBJECTS`,
#            and `files`, those paths and then SHA256SUMS's, between
#            `files<<FILES` and `FILES`. A <version> that is not X.Y.Z is
#            refused before the checkout moves; a list `legion-targets`
#            refuses, and archives `handed` refuses, are their ::error:: and
#            exit 1, with no SHA256SUMS written.
# why: .github/ci-notes/release.md#what-legions-hand-over-check-refuses-and-where-sha256sums-is-written
# no-credential: the tripwire a build job runs last: fail when a credential is
#            reachable from the job. It prints presence and names, never a
#            value: git configuration matching credential, insteadOf,
#            sshCommand or extraHeader (names only), what ~/.ssh holds beyond
#            known_hosts, and whether GIT_SSH_COMMAND, SSH_AUTH_SOCK,
#            DEPLOY_KEY or the OIDC token variables are set. Configuration or
#            a ~/.ssh it cannot read fails it, as a credential does. It is a check
#            over configuration, not a sandbox: dependency code that already
#            ran in the job could have planted a `git` for this very step, so
#            the build/publish split is the boundary and this only catches a
#            credential wired into a build job by mistake.
# fold-orphans: fail when HEAD's tree holds a file under the .changes/ of a
#            package no <package-dir> names: one ::error:: naming every such
#            path, sorted, the directories it was given and what to do (remove
#            the file, or give its package a .changie.yaml and a CHANGELOG.md
#            and add it to .github/changelog-packages), and exit 1; nothing is
#            printed and the exit is 0 when HEAD holds no such file, and a
#            listing of HEAD's tree git fails to make (no repository, as in a
#            `git archive` copy) is an ::error::, never that exit 0. It reads
#            HEAD's tree alone - no history, no tag, no working tree, no
#            CHANGELOG.md - so a shallow checkout without the tags is enough
#            for it. //.github/scripts:release_push_fold_orphans runs it over
#            .github/changelog-packages in a test leg of ci.yaml, inside a
#            required check: a fragment of a package no release and no
#            documentation page renders is refused there. Each <package-dir>
#            is a relative path of letters, digits, '.', '_' and '-'; no
#            directory at all, or one of another shape, is refused.
# fold-notes: render one release of one package: the changelog entries
#            <version> ships, with changie, which is dependency code, into
#            <notes-file>. <package-dir> is the package and <tag-prefix> the
#            tags of its own release line, which bound the release: a package
#            with no release line ships no release notes.
#            The entries are the fragments directly in
#            <package-dir>/.changes/unreleased/ that HEAD holds (git's tree,
#            never the working tree) whose first-adding commit is in the
#            release's group: the commits HEAD holds that no lower
#            <tag-prefix>X.Y.Z tag holds (`git rev-list HEAD --not <every
#            lower tag>`), which are exactly the commits the release's own tag
#            will contain and no release before it did. HEAD is the commit
#            that tag names, so nothing need be tagged before this runs, and
#            other names under the prefix are no releases and bound nothing.
#            The first-adding commit is the one that gave the file its name,
#            following renames: a commit that deletes a file and adds one git
#            pairs with it as a rename, as `git mv` does, renames the entry; a
#            fragment deleted in one commit and added again in another is a
#            new entry, and a copy is never followed. A fragment's path is one
#            file to git, never a pattern: a name holding a glob character
#            gets the commit that added that very file.
#            Each entry directly in the unreleased directory must be a regular
#            file (mode 100644 or 100755) whose name ends in .yaml: any other
#            entry, such as a subdirectory, a symlink, a submodule or a .yml
#            file, is rendered nowhere, so the command fails with one
#            ::error:: naming every such entry, sorted, and tells the author
#            to move or rename a fragment in one commit with `git mv`.
#            A release whose group holds no fragment writes no file. Otherwise
#            the group's fragments are rendered by `changie batch 0.0.0` in a
#            directory of their own beside a copy of
#            <package-dir>/.changie.yaml, as HEAD holds both, and the notes
#            become <notes-file>. A package holding no .changie.yaml at HEAD
#            is an ::error::, whether or not the release holds a fragment of
#            it, and so is a fragment changie refuses, naming the
#            package, the version, each fragment changie refuses on its own
#            and changie's output. A git read it makes that fails - the
#            fragments, the tags, the release's commits, the commit that added
#            each fragment - is an ::error:: naming it, never an empty answer.
#            Stdout holds one line on exit 0 and nothing otherwise, as
#            `version` holds its three: `notes=true` when <notes-file> was
#            written and is not empty, else `notes=false`, which the caller
#            appends to $GITHUB_OUTPUT. Every log line goes to stderr.
#            Before it reads the commits, it writes HEAD's commit graph with
#            changed-path filters into the clone (.git/objects/info): an index
#            alone, which speeds the walk once per fragment; a write that
#            fails is a ::warning:: and the same answer.
# fold-check: render every changelog fragment HEAD holds under each
#            <package-dir>'s .changes/unreleased/ with changie, writing
#            nothing, and fail with one ::error:: naming every fragment
#            changie refuses, each with what changie said about it; a package
#            with no fragment renders nothing, and no fragment at all exits 0.
#            Only a listing git made counts as no fragment: a <package-dir>
#            whose .changie.yaml HEAD lacks is no package, and one ::error::
#            names every such directory; a listing git fails to make (no
#            repository, as in a `git archive` copy) is an ::error:: naming
#            the package. Either exits 1, so a fragment no read reached never
#            passes as one that renders. A render that could not run (a read
#            at HEAD or the directory to render in failing) is an ::error::
#            naming what failed, never a fragment changie refused.
#            This is the pull request's check that every fragment renders:
#            nothing renders a fragment between the merge and the release that
#            first ships it, and a fragment changie refuses - one of a kind
#            the package's .changie.yaml does not list, say - would fail that
#            release's build job, and through the publish job's pair check the
#            legion release and the image attestation, on every run until a
#            fix merges. The fragments and their refusals are fold-notes', and
#            each <package-dir> is one of fold-orphans'. changie is what
#            renders them, so the command looks for it before anything else
#            and refuses naming it where it is not on PATH.
#            //.github/scripts:release_push_fold_check runs it over
#            .github/changelog-packages in a test leg of ci.yaml, with the
#            changie the leg installs (.github/actions/install-changie).
# leak guard: every write this script makes to a public GitHub repository
#            passes this repository's own private-name rules before it is made,
#            and is refused when they match: `release`'s create, its upload to
#            a draft, that draft's publish and its upload to a published
#            release, `add-asset`'s upload, `release-section`'s edit of a
#            release body, and `push-tag`'s push of a tag. leak_guard below is
#            the whole of it, and says what each write is checked over, what a
#            refusal prints and why it prints no more, and how the engine is
#            pinned, fetched and stood in for.
set -euo pipefail
# A function run in a command substitution keeps -e, so a command failing in it
# fails the assignment, as it would outside one. bash still ignores -e in a
# function called as a condition (if, &&, ||), so a read there is checked by hand.
# A listing is read through a pipeline whose last part, the loop that reads it,
# runs in this shell (lastpipe), and pipefail gives the status of every part, so
# a read that failed is refused rather than taken for an empty one. A process
# substitution's status read with `wait "$!"` is not reliable: bash 5.2 answers
# it with a status that is not the command's (-1) about once in 2,000 reads of
# a listing git made in full (measured on 5.2.21, Ubuntu 24.04's, and 5.2.37).
shopt -s inherit_errexit lastpipe

command=${1:?usage: release-push.sh version <tag-prefix> [--first-npm <npm package>] [--expect <X.Y.Z>] [--patch-path <path>]... -- <paths>... | release-push.sh version-paths <tag-prefix> [--first-npm <npm package>] [--expect <X.Y.Z>] [--patch-path <path>]... -- <paths>... | release-push.sh restart <workflow-file> <lost-races> | release-push.sh tag <version> <tag> | release-push.sh tagged <tag-prefix> | release-push.sh pair-version <tag-prefix> [<released version>] | release-push.sh plugin-pair | release-push.sh release [--notes <text>] [--upload-to-published] <tag> <title> <asset>... | release-push.sh add-asset <tag> <asset> | release-push.sh release-gaps <tag> <dir> <file>... | release-push.sh release-section [--after <heading> <sha256>] <tag> <heading> <content-file> | release-push.sh section-sha256 <content-file> | release-push.sh aws-provider-decision <tag> <identity> <record> <file>... | release-push.sh aws-provider-notes <tag> | release-push.sh push-tag <tag> | release-push.sh push-pin <tag> | release-push.sh pin-commit <tag> | release-push.sh check-built <tar> | release-push.sh extract-built <tar> | release-push.sh handed <tag-prefix> <version> <dir> <file>... | release-push.sh hand-over <manifest> <tag-prefix> <version> <dir> | release-push.sh legion-targets | release-push.sh legion-assets <version> <dir> | release-push.sh fold-orphans <package-dir>... | release-push.sh fold-notes <version> <notes-file> <package-dir> <tag-prefix> | release-push.sh fold-check <package-dir>... | release-push.sh no-credential}

# is_plain_version <value>: true when <value> is X.Y.Z, each field a number
# without leading zeros (release-bump.sh does arithmetic on the fields, where a
# leading zero reads as octal).
is_plain_version() { [[ $1 =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; }

# The tag prefix of the patched AWS provider plugin's own releases, whose
# version is the Pulumi AWS release it is built from, then infra8591 and a
# build number N (packages/envoy/infra/aws-provider/pins.json).
provider_prefix=envoy-infra-aws-v

is_provider_version() { [[ $1 =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)-infra8591\.[1-9][0-9]*$ ]]; }

# is_release_version <tag-prefix> <value>: true when <value> is a version of
# <tag-prefix>'s releases: X.Y.Z-infra8591.N for the provider's prefix, X.Y.Z
# for every other. version_shape and version_rule name that form in a refusal.
is_release_version() {
  if [ "$1" = "$provider_prefix" ]; then is_provider_version "$2"; else is_plain_version "$2"; fi
}
version_shape() {
  if [ "$1" = "$provider_prefix" ]; then echo X.Y.Z-infra8591.N; else echo X.Y.Z; fi
}
version_rule() {
  if [ "$1" = "$provider_prefix" ]; then
    echo 'X.Y.Z-infra8591.N, each field a number without leading zeros and N above 0'
  else
    echo 'X.Y.Z, each field a number without leading zeros'
  fi
}

is_commit_sha() { [[ $1 =~ ^[0-9a-f]{40}$ ]]; }

quote_all() {
  local quoted
  printf -v quoted '%q ' "$@"
  printf '%s' "${quoted% }"
}

github_known_hosts() {
  cat <<'KNOWN_HOSTS'
github.com ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl
github.com ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBEmKSENjQEezOmxkZMy7opKgwFB9nkt5YRrYMjNuG5N87uRgg6CLrbo5wAdT/y6v0mKV0U2w0WZ2YB/++Tpockg=
github.com ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABgQCj7ndNxQowgcQnjshcLrqPEiiphnt+VTTvDP6mHBL9j1aNUkY4Ue1gvwnGLVlOhGeYrnZaMgRK6+PKCUXaDbC7qtbW8gIkhL7aGCsOr/C56SJMy/BCZfxd1nWzAOxSDPgVsmerOBYfNqltV9/hWCqBywINIR+5dIg6JTJ72pcEpEjcYgXkE2YEFXV1JHnsKgbLWNlhScqb2UmyRkQyytRLtL+38TGxkxCflmO+5Z8CSSNY7GidjMIZ7Q4zMjA2n1nGrlTDkzwDCsw+wqFPGQA179cnfGWOWRVruj16z6XyvxvjJwbz0wQZ75XK5tKSb7FNyeIEs4TT4jk+S4dhPeAUC5y+bDYirYgM4GC7uEnztnZyaVWQ7B381AK4Qdrwt51ZqExKbQpTUNn+EjqoTwvqNj4kqx5QUCI0ThS/YkOxJCXmPUWZbhjpCg56i+2aB6CmK2JGhn57K5mj0MNdBXA4/WnwH6XoPWJzK5Nyu2zB3nAZp+S5hpQs+p1vN1/wsjk=
KNOWN_HOSTS
}

fail_error() {
  echo "::error::release-push.sh $command: $1" >&2
  exit 1
}

exit_removes=()
on_exit_remove() {
  exit_removes+=("$1")
  trap 'rm -rf "${exit_removes[@]}"' EXIT
}

# The leak guard's engine: gitleaks, the version packages/daemon/go.mod holds
# for github.com/zricethezav/gitleaks/v8 (8.30.1), so the binary this script
# runs and the library the daemon's leakguard links are one release. The
# archive is pinned by the sha256 its own gitleaks_8.30.1_checksums.txt gives
# for it. It is fetched here, by this script, rather than installed by a step or
# an action of the publish job, because .github/scripts/check-release-credentials.sh
# refuses a credentialed job that runs any `scripts/` program but this one and
# every `uses:` outside its five-action allow-list, while curl, tar and
# sha256sum are not dependency commands.
leak_engine_url=https://github.com/gitleaks/gitleaks/releases/download/v8.30.1/gitleaks_8.30.1_linux_x64.tar.gz
leak_engine_sha256=551f6fc83ea457d62a0d98237cbad105af8d557003051f41f3e7ca7b3f2470eb
# gitleaks exits 0 for a scan that found nothing and the --exit-code value for
# one that found something; a failure of its own, a rule file it cannot load
# among them, is a 1. So the finding status is a value of its own here, and
# every other non-zero status is a setup failure rather than a clean scan.
leak_found=7
leak_rules=''
leak_engine=''

# leak_guard <write> [<asset>...] -- <text>...: refuse <write>, and with it the
# command, unless every <text> and every <asset> passes this repository's own
# private-name rules, the rule file
# .github/private-names.toml as this checkout holds
# it. That rule file alone is run, and no shared check: this job holds no
# credential for the private repository that publishes the shared one and needs
# none, since every refusal of the measured window was of this repository's own
# classes.
#
# <write> names the write in the refusal. It is a fixed phrase, never anything
# read from the release, so the refusal carries no private name of its own. An
# <asset> is checked by its own file name and by the member names of the archive
# it is, which is the shared check's policy for a compressed file; an asset that
# is no archive this lane lists - the releases ship SHA256SUMS - is checked by
# its bytes.
#
# A refusal says that it refused and which write it refused, and neither the
# line that matched nor the class that matched it: a public repository's Actions
# log is world-readable, and the engine's own output, which carries both, is
# discarded. For the same reason an asset is named by its position and not by
# its name. A setup failure - the engine cannot be fetched or verified, the rule
# file is absent, the rule file does not parse, an asset cannot be listed - says
# it is one, names what it met, and refuses the write just the same.
#
# Each invocation verifies the pinned archive and extracts a private copy of the
# scanner. In GitHub Actions the first successful fetch keeps the verified archive
# in that job's runner temp directory, so later writes do not need the network.
# Tests can name a stand-in with $RELEASE_PUSH_LEAK_ENGINE instead.
leak_guard() {
  local write=$1 assets=() texts=() asset listed material='' dir archive cached='' reused=false status=0 index=0
  local setup="the leak guard could not run, so $write is refused and nothing was written:"
  shift
  while [ $# -gt 0 ]; do
    case $1 in
      --) shift; texts=("$@"); break ;;
      *) assets+=("$1"); shift ;;
    esac
  done
  if [ -z "$leak_engine" ]; then
    leak_rules="$(dirname -- "${BASH_SOURCE[0]}")/../private-names.toml"
    [ -f "$leak_rules" ] ||
      fail_error "$setup the rule file .github/private-names.toml is not in this checkout"
    if [ -n "${RELEASE_PUSH_LEAK_ENGINE:-}" ]; then
      leak_engine=$RELEASE_PUSH_LEAK_ENGINE
    else
      if [ "${GITHUB_ACTIONS:-}" = true ] && [ -n "${RUNNER_TEMP:-}" ]; then
        dir=$(mktemp -d "$RUNNER_TEMP/release-push.XXXXXXXX")
        cached="$RUNNER_TEMP/release-push-gitleaks-$leak_engine_sha256.tar.gz"
      else
        dir=$(mktemp -d)
      fi
      on_exit_remove "$dir"
      archive=$dir/gitleaks.tar.gz
      if [ -n "$cached" ] && { [ -e "$cached" ] || [ -L "$cached" ]; }; then
        [ -f "$cached" ] && [ ! -L "$cached" ] && cp -- "$cached" "$archive" ||
          fail_error "$setup the job's scanner archive could not be read"
        reused=true
      else
        curl --fail --silent --show-error --location --retry 3 --retry-all-errors --max-time 120 \
          --output "$archive" "$leak_engine_url" ||
          fail_error "$setup $leak_engine_url could not be fetched"
      fi
      printf '%s  %s\n' "$leak_engine_sha256" "$archive" > "$dir/SHA256SUMS"
      sha256sum --check --strict "$dir/SHA256SUMS" > /dev/null ||
        fail_error "$setup the scanner archive is not the pinned bytes, sha256 $leak_engine_sha256"
      if [ -n "$cached" ] && ! "$reused"; then
        ln -T -- "$archive" "$cached" ||
          fail_error "$setup the verified scanner archive could not be saved for the job"
      fi
      tar -xzf "$archive" -C "$dir" gitleaks ||
        fail_error "$setup the fetched archive holds no gitleaks binary"
      leak_engine=$dir/gitleaks
    fi
    # The probe: a text no rule of the file matches must scan clean. A rule file
    # the engine cannot read is met here, once, instead of passing as a clean
    # scan at every write.
    printf 'release-push.sh leak guard probe\n' |
      "$leak_engine" stdin --config "$leak_rules" --no-banner \
        --ignore-gitleaks-allow --exit-code "$leak_found" > /dev/null 2>&1 ||
      status=$?
    [ "$status" = 0 ] ||
      fail_error "$setup gitleaks exited $status over a text no rule matches, so the rule file .github/private-names.toml does not parse, or this gitleaks refused it"
  fi
  for asset in "${texts[@]}"; do material+=$asset$'\n'; done
  for asset in "${assets[@]}"; do
    index=$((index + 1))
    material+=$asset$'\n'
    case $asset in
      *.tgz | *.tar.gz)
        listed=$(tar -tzf "$asset" 2> /dev/null) ||
          fail_error "$setup asset $index of ${#assets[@]} could not be listed as a gzipped tar" ;;
      *.zip)
        listed=$(unzip -Z1 "$asset" 2> /dev/null) ||
          fail_error "$setup asset $index of ${#assets[@]} could not be listed as a zip" ;;
      *)
        listed=$(cat -- "$asset" 2> /dev/null) ||
          fail_error "$setup asset $index of ${#assets[@]} is no archive this lane lists and could not be read" ;;
    esac
    material+=$listed$'\n'
  done
  status=0
  # --ignore-gitleaks-allow turns off the engine's own inline escape. gitleaks
  # drops every finding of a line holding `gitleaks:allow`, and
  # .github/scripts/check-private-names.sh, the script these rules are ported
  # from, honours no such thing: left on, a release note or an archive member
  # name carrying that comment would publish a private name this lane is here
  # to refuse. The daemon's own engine is turned off the same way
  # (packages/daemon/internal/leakguard/rules.go). The cost is that a
  # legitimate text holding those two words beside a name of one of the three
  # classes is refused like any other, and its writer rewrites the name.
  printf '%s' "$material" |
    "$leak_engine" stdin --config "$leak_rules" --no-banner \
      --ignore-gitleaks-allow --exit-code "$leak_found" > /dev/null 2>&1 ||
    status=$?
  case $status in
    0) ;;
    "$leak_found")
      fail_error "this repository's private-name rules refused $write, so nothing was written. Neither the text that matched nor the class it matched is printed here: this repository's Actions log is world-readable. Run .github/scripts/check-private-names.sh over what this step publishes, where a person alone reads it, to find it." ;;
    *) fail_error "$setup gitleaks exited $status over the material of $write" ;;
  esac
}

ssh_dir=''

deploy_key_env() {
  local key known_hosts
  [ -z "$ssh_dir" ] || return 0
  [ -n "${DEPLOY_KEY:-}" ] || fail_error "DEPLOY_KEY holds the deploy key to reach GitHub with; it is unset or empty."
  [ -n "${GITHUB_REPOSITORY:-}" ] || fail_error "GITHUB_REPOSITORY names the repository on GitHub; it is unset or empty."
  ssh_dir=$(mktemp -d)
  on_exit_remove "$ssh_dir"
  (
    umask 077
    printf '%s\n' "$DEPLOY_KEY" > "$ssh_dir/key"
    github_known_hosts > "$ssh_dir/known_hosts"
  )
  printf -v key '%q' "$ssh_dir/key"
  printf -v known_hosts '%q' "$ssh_dir/known_hosts"
  export GIT_SSH_COMMAND="ssh -F /dev/null -i $key -o IdentitiesOnly=yes -o BatchMode=yes -o UserKnownHostsFile=$known_hosts -o GlobalKnownHostsFile=/dev/null -o StrictHostKeyChecking=yes"
  remote="git@github.com:$GITHUB_REPOSITORY.git"
}

# version_gt <a> <b>: true when version <a> is higher than <b>, field by field.
# Both are X.Y.Z with no leading zeros, which every caller checks with
# is_plain_version first, so of two fields the longer is the higher, and of two
# as long the later in text order: any length compares, where bash's arithmetic
# would overflow past 2^63. No command runs, so no failure reads as "not higher".
version_gt() {
  local -a a b
  local i
  IFS=. read -ra a <<<"$1"
  IFS=. read -ra b <<<"$2"
  for i in 0 1 2; do
    if [ "${#a[i]}" != "${#b[i]}" ]; then
      [ "${#a[i]}" -gt "${#b[i]}" ]
      return
    fi
    if [ "${a[i]}" != "${b[i]}" ]; then
      [[ ${a[i]} > ${b[i]} ]]
      return
    fi
  done
  return 1
}

# newest_tag <tag-prefix>: print the newest <tag-prefix> tag, the highest by
# version order of its whole name, or nothing when there is none. The name is
# whatever its pusher chose: `pair-version` prints the version of this tag
# when it is <tag-prefix>X.Y.Z, and `version` bumps from it.
newest_tag() {
  git for-each-ref --count=1 --sort=-v:refname --format='%(refname:strip=2)' "refs/tags/$1*"
}

# pair_version <tag-prefix> <released version>: the `pair-version` command,
# which `plugin-pair` runs for each plugin too.
pair_version() {
  local prefix=$1 released=$2 tag version
  if [ -n "$released" ]; then
    # The version the caller says this run released, which wins. A value
    # that is not X.Y.Z is refused rather than falling through to the newest
    # tag: the caller means a release it just made, and the fall-through
    # would link the previous plugin with no word said.
    is_plain_version "$released" ||
      fail_error "the released version $(quote_all "$released") is not X.Y.Z, each field a number without leading zeros; refusing it"
    printf '%s\n' "$released"
  else
    # A package that released nothing in the run hands over nothing, and
    # carries the version of its newest tag, which npm has. The newest tag
    # decides, and is checked after: a name no release made prints nothing
    # rather than reaching past it to an older tag.
    tag=$(newest_tag "$prefix")
    version=${tag#"$prefix"}
    if is_plain_version "$version"; then
      printf '%s\n' "$version"
    fi
  fi
}

# pair_member <build result> <skip> <release outcome> <released version> <tag prefix>:
# the version npm carries for the package, or nothing when its release did not publish.
# plugin-pair's own dispatch is which of the three a run is in; pair_version turns that
# answer into a version, reading the newest tag for a package that released nothing in
# this run.
pair_member() {
  local released=''
  [ "$1" = success ] || return 0
  if [ "$2" != true ]; then
    [ "$3" = success ] || return 0
    released=$4
  fi
  pair_version "$5" "$released"
}

# pushed_tag <tag-prefix>: print the release tag an earlier attempt pushed for
# this checkout, or nothing (the header's `tagged` paragraph). A tag that is
# not <tag-prefix> and its version form (is_release_version) fails with an
# ::error::.
pushed_tag() {
  local prefix=$1 head tags candidate commit shown
  head=$(git rev-parse HEAD) || fail_error "reading HEAD failed"
  # The prefix's tags on HEAD and its descendants, newest version first. Ref
  # names hold no whitespace, so the list splits into one tag per word. A list
  # git fails to make is refused: read as no tag, `version` would take this
  # checkout for one no earlier attempt released.
  tags=$(git tag --list "$prefix*" --contains HEAD --sort=-v:refname) ||
    fail_error "listing the $prefix* tags on HEAD failed"
  for candidate in $tags; do
    commit=$(git rev-parse "$candidate^{commit}") ||
      fail_error "reading the commit of tag $(quote_all "$candidate") failed"
    if [ "$commit" = "$head" ]; then
      if ! is_release_version "$prefix" "${candidate#"$prefix"}"; then
        printf -v shown '%q' "$candidate"
        echo "::error::release-push.sh $command: $shown, the release tag for this checkout, is not ${prefix}$(version_shape "$prefix"); refusing it" >&2
        return 1
      fi
      echo "$candidate"
      return 0
    fi
  done
}

# Every role loads its rebuilt generated plugins under legion/roles/<role>/<plugin>:
# one plugin for each source in the role skill table (packages/pi-shared/src/role-skills.json).
# No legacy root plugin is generated or packed.
built_roles=(architect planner implementer tester reviewer merger controller)
built_plugins='legion|superpowers|compound-engineering'
# skill_scripts: the scripts of a superpowers skill that a skill runs by their path, by skill; and
# skill_siblings: the sibling skills whose scripts that skill runs in turn (SKILL_EXECUTABLES in
# packages/claude-envoy/scripts/build.ts, which keeps their execute bits). They are the only
# executable files a build holds.
declare -A skill_scripts=(
  [executing-plans]='task-done task-start'
  [subagent-driven-development]='review-package sdd-workspace task-brief'
)
declare -A skill_siblings=([executing-plans]='subagent-driven-development')

check_built() {
  local tar_file=$1 shown_tar names listing i member mode shown need role skill sibling script roles root
  local -a members modes
  local -A regular=() executable=() role_agents=()
  roles=$(IFS='|' && printf '%s' "${built_roles[*]}")
  root="legion/roles/($roles)"
  shown_tar=$(quote_all "$tar_file")
  # Every member's name from -t, one per line (GNU tar escapes a newline in a
  # name), and its type and mode from the first field of the same line of -tv.
  names=$(tar -tf "$tar_file") || fail_error "listing $shown_tar failed"
  listing=$(tar -tvf "$tar_file") || fail_error "listing $shown_tar failed"
  [ -n "$names" ] || fail_error "$shown_tar holds no member"
  mapfile -t members <<<"$names"
  mapfile -t modes <<<"$listing"
  if [ "${#members[@]}" != "${#modes[@]}" ]; then
    fail_error "$shown_tar lists ${#members[@]} names but ${#modes[@]} entries; refusing it"
  fi
  for i in "${!members[@]}"; do
    member=${members[i]} mode=${modes[i]%% *}
    shown="member $(quote_all "$member") of $shown_tar"
    case $mode in
      -* | d*) ;;
      l*) fail_error "$shown is a symlink; only regular files and directories are accepted" ;;
      h*) fail_error "$shown is a hard link; only regular files and directories are accepted" ;;
      *) fail_error "$shown is of type '${mode:0:1}', not a regular file or a directory" ;;
    esac
    if [[ $member == /* ]]; then
      fail_error "$shown is an absolute path"
    fi
    if [[ /$member/ == */../* ]]; then
      fail_error "$shown has a '..' component"
    fi
    if ! [[ $member =~ ^(dist|legion)(/[A-Za-z0-9._-]+)*/?$ ]]; then
      fail_error "$shown is not dist, legion or a path under them in letters, digits, '.', '_' and '-'"
    fi
    if [[ $member == legion/* ]] && ! {
      [[ $member =~ ^legion/(roles/(($roles)/)?)?$ ]] ||
        [[ $member =~ ^$root/($built_plugins)/(\.claude-plugin/(plugin\.json)?|skills/.*)?$ ]] ||
        [[ $member =~ ^$root/legion/(agents/.*|hooks/(hooks\.json)?)$ ]] ||
        [[ $member =~ ^$root/(superpowers|compound-engineering)/LICENSE$ ]]
    }; then
      fail_error "$shown is no part of a role's generated plugins, legion/roles/<role>/<plugin>: each plugin's .claude-plugin/plugin.json and skills/, legion's agents/ and hooks/hooks.json, and another plugin's LICENSE"
    fi
    if [[ $mode == -* ]]; then
      if [ "${mode:3:1}${mode:6:1}${mode:9:1}" != --- ]; then
        if [ "$mode" != -rwxr-xr-x ] ||
          ! [[ $member =~ ^$root/superpowers/skills/([a-z-]+)/scripts/([a-z-]+)$ ]] ||
          [[ " ${skill_scripts[${BASH_REMATCH[2]}]:-} " != *" ${BASH_REMATCH[3]} "* ]]; then
          fail_error "$shown has the mode $mode, with an execute, setuid, setgid or sticky bit; no file of the plugin is executable but a script a skill runs by its path, which is -rwxr-xr-x"
        fi
        executable[$member]=1
      fi
      [[ $member =~ ^legion/roles/([^/]+)/legion/agents/ ]] && role_agents[${BASH_REMATCH[1]}]=1
      regular[$member]=1
    fi
  done
  for need in dist/envoy-channel.js dist/session-hook.js dist/session-title-hook.js dist/dispatch.js \
    dist/THIRD_PARTY_NOTICES; do
    if [ -z "${regular[$need]:-}" ]; then
      fail_error "$shown_tar lacks $need, a file every build of the plugin holds"
    fi
  done
  # Each row's generated plugins, which a role's launch loads all of, and the agents and hooks of
  # its Legion plugin: a role whose plugin the build left out could not start.
  for role in "${built_roles[@]}"; do
    for need in "legion/roles/$role/"{legion,superpowers,compound-engineering}/.claude-plugin/plugin.json \
      "legion/roles/$role/"{superpowers,compound-engineering}/LICENSE "legion/roles/$role/legion/hooks/hooks.json"; do
      if [ -z "${regular[$need]:-}" ]; then
        fail_error "$shown_tar lacks $need, a file every build of the plugin holds"
      fi
    done
    if [ -z "${role_agents[$role]:-}" ]; then
      fail_error "$shown_tar holds no file under legion/roles/$role/legion/agents/, which every build of the plugin fills"
    fi
    # The scripts a skill of the row runs by their path: executable wherever that skill is, and
    # beside each sibling skill whose scripts it runs.
    for skill in "${!skill_scripts[@]}"; do
      [ -n "${regular[legion/roles/$role/superpowers/skills/$skill/SKILL.md]:-}" ] || continue
      for sibling in ${skill_siblings[$skill]:-}; do
        if [ -z "${regular[legion/roles/$role/superpowers/skills/$sibling/SKILL.md]:-}" ]; then
          fail_error "$shown_tar gives the $role the superpowers skill $skill without $sibling, whose scripts it runs by their path"
        fi
      done
      for script in ${skill_scripts[$skill]}; do
        need=legion/roles/$role/superpowers/skills/$skill/scripts/$script
        if [ -z "${executable[$need]:-}" ]; then
          fail_error "$shown_tar lacks $need as a file every user may execute (-rwxr-xr-x), which the $skill skill of the $role's row runs by its path"
        fi
      done
    done
  done
}

extract_built() {
  local tar_file=$1 root shown_tar
  # The tar's path is made absolute before the move to the checkout's root,
  # where the package's paths below are read.
  case $tar_file in /*) ;; *) tar_file=$PWD/$tar_file ;; esac
  shown_tar=$(quote_all "$tar_file")
  root=$(git rev-parse --show-toplevel) || fail_error "finding the repository's root failed"
  cd "$root"
  check_built "$tar_file"
  # The tar is the whole of both directories: a file it lacks is deleted.
  rm -rf packages/claude-envoy/dist packages/claude-envoy/legion
  tar -xf "$tar_file" -C packages/claude-envoy --no-same-owner || fail_error "extracting $shown_tar into packages/claude-envoy failed"
}

legion_targets() {
  local file listed entry
  local -a entries targets=()
  file="$(dirname -- "${BASH_SOURCE[0]}")/../go-release-targets.json"
  # One line for each entry, as JSON, so an entry that holds a newline or is no string is still
  # one line, and is refused below.
  if ! listed=$(jq -r '.legion | if type == "array" then .[] | tojson else error("its legion key is no list") end' "$file" 2>&1); then
    echo "::error file=.github/go-release-targets.json::release-push.sh legion-targets: could not read the legion targets of $file: $listed" >&2
    exit 1
  fi
  if [ -z "$listed" ]; then
    echo "::error file=.github/go-release-targets.json::release-push.sh legion-targets: .github/go-release-targets.json lists no legion target; refusing the list" >&2
    exit 1
  fi
  mapfile -t entries <<<"$listed"
  for entry in "${entries[@]}"; do
    if ! [[ $entry =~ ^\"([a-z0-9]+/[a-z0-9]+)\"$ ]]; then
      echo "::error file=.github/go-release-targets.json::release-push.sh legion-targets: the legion target $entry is not <os>/<arch>, two names of lower-case letters and digits on each side of one /; refusing the list" >&2
      exit 1
    fi
    targets+=("${BASH_REMATCH[1]}")
  done
  printf '%s\n' "${targets[@]}"
}

check_hand_over() {
  local dir=$1 what=$2 file entry listed refused=false missing=() irregular=() unlisted=()
  shift 2
  for file in "$@"; do
    if [ -z "$file" ] || [ "$file" = . ] || [ "$file" = .. ] || [[ $file == */* ]]; then
      fail_error "$(quote_all "$file") is not a file name: each <file> is a name in <dir>, with no /"
    fi
  done
  if [ ! -d "$dir" ] || [ -L "$dir" ]; then
    fail_error "$(quote_all "$dir") is not a directory"
  fi

  for file in "$@"; do
    if [ -L "$dir/$file" ] || { [ -e "$dir/$file" ] && [ ! -f "$dir/$file" ]; }; then
      irregular+=("$file")
    elif [ ! -e "$dir/$file" ]; then
      missing+=("$file")
    fi
  done
  # Everything under <dir>, at any depth, sorted so a refusal names it the same
  # way every time. Read through a pipeline, not a temporary file, so nothing is
  # left to remove and no EXIT trap is needed; pipefail gives the status of find
  # and sort.
  if ! find "$dir" -mindepth 1 -print0 | sort -z |
    while IFS= read -r -d '' entry; do
      entry=${entry#"$dir"/}
      listed=false
      for file in "$@"; do
        [ "$file" != "$entry" ] || listed=true
      done
      "$listed" || unlisted+=("$entry")
    done; then
    fail_error "listing $(quote_all "$dir") failed"
  fi

  if [ ${#missing[@]} -gt 0 ]; then
    echo "::error::release-push.sh $command: $(quote_all "$dir") lacks $(quote_all "${missing[@]}")" >&2
    refused=true
  fi
  for file in "${irregular[@]}"; do
    echo "::error::release-push.sh $command: $(quote_all "$file") in $(quote_all "$dir") is not a regular file" >&2
    refused=true
  done
  if [ ${#unlisted[@]} -gt 0 ]; then
    echo "::error::release-push.sh $command: $(quote_all "$dir") holds what $what: $(quote_all "${unlisted[@]}")" >&2
    refused=true
  fi
  if "$refused"; then
    exit 1
  fi
}

# handed_version <tag-prefix> <version>: refuse a <version> that is not of
# <tag-prefix>'s version form (is_release_version), as `handed` does: it is a
# build job's output, and the publish job names files and a tag after it.
handed_version() {
  is_release_version "$1" "$2" ||
    fail_error "version $(quote_all "$2") is not $(version_rule "$1"); refusing it"
}

# handed_tag <tag-prefix> <version> <dir> <file>...: the `handed` command after
# its version check, which `hand-over` and `legion-assets` run too: each of
# those three commands runs handed_version on <version> first. Print the release
# tag once <dir> holds exactly the <file>s.
handed_tag() {
  local prefix=$1 version=$2 dir=${3%/}
  shift 3
  check_hand_over "$dir" "the release does not ship" "$@"
  printf '%s\n' "$prefix$version"
}

# run_commit_sha: refuse a $GITHUB_SHA that is not 40 lower-case hex: `tag`
# and checkout_run_commit name the commit the run releases by it.
run_commit_sha() {
  is_commit_sha "${GITHUB_SHA:-}" ||
    fail_error "GITHUB_SHA names the commit this run releases; $(quote_all "${GITHUB_SHA:-}") is not 40 lower-case hex"
}

# The branch push-pin moves to each release: one branch, so no release leaves a branch nobody
# merges, and INFRA's controller opens or updates the one pull request from it (INFRA-7803's spec,
# "Who moves the pins"; .github/ci-notes/release-envoy-listener.md).
readonly pin_branch=release-pin
readonly pins_file=packages/envoy/scripts/dispatch-build-pins.txt
readonly pin_tag_prefix=legion-envoy-v

# pin_commit_for <tag> [<run commit>]: write the commit that moves PREVIOUS_RELEASE_COMMIT of
# $pins_file to the release commit <tag> names, on that commit, with git's plumbing alone (no
# checkout, index or work tree of the clone is written), and set pin_commit to it. Its author is
# github-actions[bot], both its dates are the release commit's, it is never signed, and its
# message names the release, so one release has one pin commit wherever it is written: push-pin
# pushes it and pin-commit prints it. With <run commit>, a tag on another commit is refused before
# anything is written. It also sets release_commit, pinned (the commit the release's file pins)
# and pin_message.
pin_commit_for() {
  local tag=$1 listed mode text blob scratch tree date
  release_commit=$(git rev-parse -q --verify "refs/tags/$tag^{commit}") ||
    fail_error "this clone has no tag $(quote_all "$tag")"
  [ -z "${2:-}" ] || [ "$release_commit" = "$2" ] ||
    fail_error "the tag $(quote_all "$tag") names $release_commit, not the run's commit $2"
  listed=$(git ls-tree "$release_commit" -- "$pins_file") || fail_error "reading $pins_file at $release_commit failed"
  [[ $listed =~ ^(100644|100755)\ blob\ [0-9a-f]{40}$'\t' ]] ||
    fail_error "$release_commit holds no regular file $pins_file"
  mode=${listed%% *}
  text=$(git cat-file blob "$release_commit:$pins_file") || fail_error "reading $pins_file at $release_commit failed"
  pinned=$(printf '%s\n' "$text" | sed -n 's/^PREVIOUS_RELEASE_COMMIT=//p')
  is_commit_sha "$pinned" ||
    fail_error "$pins_file at $release_commit gives PREVIOUS_RELEASE_COMMIT no single commit of 40 lower-case hex"
  pin_message="ci(dispatch): the two-build tests' previous release is $tag"
  blob=$(printf '%s\n' "$text" | sed "s/^PREVIOUS_RELEASE_COMMIT=.*/PREVIOUS_RELEASE_COMMIT=$release_commit/" |
    git hash-object -w --stdin) || fail_error "writing the moved $pins_file failed"
  scratch=$(mktemp -d)
  on_exit_remove "$scratch"
  GIT_INDEX_FILE=$scratch/index git read-tree "$release_commit" || fail_error "reading the tree of $release_commit failed"
  GIT_INDEX_FILE=$scratch/index git update-index --cacheinfo "$mode,$blob,$pins_file" || fail_error "moving $pins_file in the index failed"
  tree=$(GIT_INDEX_FILE=$scratch/index git write-tree) || fail_error "writing the tree failed"
  # Gone before any push, so nothing of this command is on disk while it pushes.
  rm -rf -- "$scratch"
  date=$(git -c log.showSignature=false log -1 --format=%cI "$release_commit") || fail_error "reading the date of $release_commit failed"
  # The identity as environment variables, which git takes over any user.name or GIT_AUTHOR_* of
  # the reader's own, so pin-commit in an agent's pane prints the commit push-pin pushed.
  pin_commit=$(GIT_AUTHOR_NAME='github-actions[bot]' GIT_AUTHOR_EMAIL='41898282+github-actions[bot]@users.noreply.github.com' \
    GIT_COMMITTER_NAME='github-actions[bot]' GIT_COMMITTER_EMAIL='41898282+github-actions[bot]@users.noreply.github.com' \
    GIT_AUTHOR_DATE=$date GIT_COMMITTER_DATE=$date \
    git -c i18n.commitEncoding=UTF-8 commit-tree --no-gpg-sign "$tree" -p "$release_commit" -m "$pin_message") ||
    fail_error "writing the commit failed"
}

# genuine_pin <head> <held>: true when <head> is the commit pin-commit gives a $pin_tag_prefix tag
# of this clone that names <held>, as push-pin pushed it; a head anyone else wrote is not.
genuine_pin() {
  local head=$1 held=$2 candidate expected
  while IFS= read -r candidate; do
    # An empty exit list in the subshell: pin_commit_for's on_exit_remove sets the EXIT trap over
    # the list it holds, and a copy holding push-pin's key directory would delete the key on exit.
    expected=$( (exit_removes=(); pin_commit_for "$candidate" && printf '%s\n' "$pin_commit") 2> /dev/null) || continue
    [ "$expected" = "$head" ] && return 0
  done < <(git tag --points-at "$held" --list "$pin_tag_prefix*")
  return 1
}

# checkout_run_commit: put the checkout back on $GITHUB_SHA, the commit the run
# releases, with nothing untracked left in it, so what a publish step names from
# the checkout's files is that commit's. git's lines go to stderr: stdout is
# what the caller appends to $GITHUB_OUTPUT.
checkout_run_commit() {
  run_commit_sha
  git checkout --force --detach "$GITHUB_SHA" >&2
  git clean -ffdx >&2
}

# added_in_group <path>: true when the commit that first added <path>, a file
# HEAD holds, is in in_group, following renames. The commit that gave the file
# its name is the one that added <path>; when that commit also deleted a file
# git pairs with it as a rename (diff-tree -M, a deleted file and an added one
# alike enough), the file had another name before, and the search goes on for
# that name from the commit's parent. A copy is not followed: `git log --follow`
# follows copies too (it finds them among every file the parent holds), and
# fragments are alike enough that a new one reads as a copy of an older one, so
# it would give the new one the older one's commit. Every name is read
# literally. The answer is false at the first commit outside in_group, before
# diff-tree reads it: a lower tag holds that commit and every commit before it,
# where a followed rename leads, so the first add is outside too. legion_build
# clones without old file versions (`filter: blob:none`), and diff-tree -M
# fetches the deleted files of each commit it reads, one round trip per commit,
# so each fragment an earlier release shipped would cost one. No commit at all
# (a file that only a merge added) goes on to diff-tree, which refuses it.
added_in_group() {
  local path=$1 rev=HEAD commit status from to renamed
  while :; do
    commit=$(git --literal-pathspecs log -1 --diff-filter=A --format=%H "$rev" -- "$path") ||
      fail_error "reading the commit that added $(quote_all "$path") failed"
    if [ -n "$commit" ] && [ -z "${in_group[$commit]:-}" ]; then
      return 1
    fi
    renamed=''
    # pipefail gives git's status: a commit git could not read names no rename.
    if ! git diff-tree -r -z -M --root --no-commit-id --name-status "$commit" |
      while IFS= read -r -d '' status; do
        if [[ $status == R* ]]; then
          IFS= read -r -d '' from && IFS= read -r -d '' to
          [[ $to != "$path" ]] || renamed=$from
        else
          IFS= read -r -d '' to
        fi
      done; then
      fail_error "reading what commit $commit changed failed"
    fi
    [ -n "$renamed" ] || return 0
    path=$renamed rev=$commit^
  done
}

# A package directory, which fold-orphans, fold-notes and fold-check all take.
# It goes into paths and pathspecs, so package_dir_re keeps it free of
# pathspec magic (a leading ':') and of glob characters and it needs no
# --literal-pathspecs; a fragment's name is anything git holds, so each git
# call given one reads it literally.
package_dir_re='^[A-Za-z0-9_-][A-Za-z0-9._-]*(/[A-Za-z0-9_-][A-Za-z0-9._-]*)*$'

# A tag prefix, which `version` and fold-notes both take. It names the tags to
# list and becomes part of the tag a release is given, so it is letters,
# digits, '.', '_' and '-' and nothing else.
tag_prefix_re='^[A-Za-z0-9._-]+$'

check_package_dirs() {
  local dir
  [ $# -gt 0 ] || fail_error "no package directory given; each is a relative path of letters, digits, '.', '_' and '-'"
  for dir in "$@"; do
    if ! [[ $dir =~ $package_dir_re ]]; then
      fail_error "package directory $(quote_all "$dir") is not a relative path of letters, digits, '.', '_' and '-'"
    fi
  done
}

# The commits of the release fold-notes renders, one key each, which
# group_commits fills. Declared here, with its type: `in_group=()` on an
# undeclared name would make an indexed array, where a commit sha is read as
# arithmetic.
declare -A in_group=()

# group_commits <tag-prefix> <version>: set in_group to the commits the release
# <version> ships: the commits HEAD holds that no lower <tag-prefix>X.Y.Z tag
# holds. HEAD is the commit the release tags, so these are exactly the commits
# that tag will contain and no release before it did, whether or not it exists
# yet; other names under the prefix are no releases and bound nothing, and with
# no lower tag at all the group is everything HEAD holds, as a first release's
# tag would contain it. Reading them in one `git rev-list` is what keeps a
# release's build job from walking every tag of the prefix once per fragment,
# and every fragment a release ever shipped stays under .changes/unreleased/.
group_commits() {
  local prefix=$1 version=$2 tags candidate tag_version commit
  local -a lower=()
  in_group=()
  # A list git fails to make is refused: read as no tag, the release would
  # ship every fragment HEAD holds. Ref names hold no whitespace.
  tags=$(git tag --list "$prefix*") || fail_error "listing the $prefix* tags failed"
  for candidate in $tags; do
    tag_version=${candidate#"$prefix"}
    is_plain_version "$tag_version" || continue
    version_gt "$version" "$tag_version" || continue
    lower+=("$candidate")
  done
  if ! git rev-list HEAD --not "${lower[@]}" | while IFS= read -r commit; do in_group[$commit]=1; done; then
    fail_error "listing the commits HEAD holds that no lower $prefix tag holds failed"
  fi
}

# changie_config_at_head <package-dir>: true when HEAD's tree holds
# <package-dir>/.changie.yaml, false when it does not. The tree is listed with
# its status read, and only the entry decides: a listing git fails to make is
# refused as what failed, never taken for a package with no .changie.yaml, and
# a blob git cannot read is left to the render, which refuses it by name.
changie_config_at_head() {
  local listed
  listed=$(git ls-tree HEAD -- "$1/.changie.yaml") ||
    fail_error "reading whether HEAD holds $1/.changie.yaml failed"
  [ -n "$listed" ]
}

# fragments_of <package-dir>: set fragments to the changelog fragments of
# <package-dir> that HEAD holds, in name order, which fold-notes and fold-check
# both render: the entries directly in <package-dir>/.changes/unreleased/
# (git's tree, never the working tree) that are regular .yaml files. Any other
# entry there is rendered nowhere, so one ::error:: names every such entry of
# the package, sorted, and the command fails.
fragments_of() {
  local dir=$1 entry meta path
  local -a unexpected=()
  fragments=()
  # No -r, so a subdirectory is one tree entry, refused below with the rest.
  # pipefail gives git's status. A listing git could not make, as in a copy of
  # the tree with no repository, read no fragment: it is refused, never taken
  # for a package with none.
  if ! git ls-tree -z HEAD -- "$dir/.changes/unreleased/" |
    while IFS= read -r -d '' entry; do
      meta=${entry%%$'\t'*} path=${entry#*$'\t'}
      if ! [[ $meta == 100644\ blob\ * || $meta == 100755\ blob\ * ]] || [[ $path != *.yaml ]]; then
        unexpected+=("$path")
        continue
      fi
      [[ $path != *[$'\t\n']* ]] || fail_error "fragment $(quote_all "$path") has a tab or a newline in its name; rename it"
      fragments+=("$path")
    done; then
    fail_error "listing the fragments of $dir at HEAD failed, so none of them was read"
  fi
  if [ ${#unexpected[@]} -gt 0 ]; then
    printf '%s\0' "${unexpected[@]}" | LC_ALL=C sort -z | mapfile -d '' -t unexpected ||
      fail_error "sorting the entries of $dir/.changes/unreleased/ failed"
    fail_error "$(quote_all "${unexpected[@]}") at HEAD: each entry in a package's .changes/unreleased/ must be a regular file whose name ends in .yaml, a changie fragment, or no release renders it; move it, rename it or remove it. Move or rename a fragment in one commit, with git mv: a fragment removed in one commit and added again in another is a new entry, which the release after it ships"
  fi
}

# unlisted_files <package-dir>...: set unlisted to every path HEAD's tree holds
# under the .changes/ of a package no <package-dir> names, sorted; an empty
# array when there is none. fold-orphans refuses them (the header's paragraph
# for it). It reads HEAD's tree, as fragments_of does, never the working tree,
# and the package a path belongs to is read from the path with a bash regex, so
# the only pathspec is packages/, which holds no magic.
unlisted_files() {
  local dir path listed=' '
  unlisted=()
  for dir in "$@"; do
    listed+="$dir "
  done
  # pipefail gives git's status: a listing git could not make read no file, and
  # is refused rather than taken for a tree holding none.
  if ! git ls-tree -r -z --name-only HEAD -- packages/ |
    while IFS= read -r -d '' path; do
      [[ $path =~ ^(packages/[^/]+)/\.changes/ ]] || continue
      [[ $listed == *" ${BASH_REMATCH[1]} "* ]] || unlisted+=("$path")
    done; then
    fail_error "listing the files HEAD holds under packages/ failed, so none of them was read"
  fi
  if [ ${#unlisted[@]} -gt 0 ]; then
    printf '%s\0' "${unlisted[@]}" | LC_ALL=C sort -z | mapfile -d '' -t unlisted ||
      fail_error "sorting the files under packages/ failed"
  fi
}

# unlisted_message <package-dir>...: what fold-orphans' ::error:: says about the
# paths unlisted_files left in unlisted: every one of them, the directories the
# command was given, and what to do with the file.
unlisted_message() {
  printf '%s at HEAD: each is under the .changes/ of a package this command was not given, here %s, and it reads the fragments of the packages it is given alone, so no release renders it and it stays where it is; remove it, or give its package a .changie.yaml and a CHANGELOG.md and add it to .github/changelog-packages' "$(quote_all "${unlisted[@]}")" "$(quote_all "$@")"
}

# render_notes <package-dir> <out> <fragment>...: run `changie batch 0.0.0` over
# those fragments, as HEAD holds them, in a directory of their own beside a copy
# of <package-dir>/.changie.yaml, and copy the notes it renders to <out> (none
# when <out> is empty). On a failure changie_output says why, and the status
# says whose: 1 when changie refused the fragments, 2 when a step around it
# failed (the directory to render in, a read at HEAD, the copy of the notes),
# so changie's verdict was never had and no fragment may be named refused.
render_notes() {
  local package_dir=$1 out=$2 fragment render status=0
  shift 2
  # An empty render would run changie in the current directory, over the
  # checkout's own fragments.
  render=$(mktemp -d) || {
    changie_output='making a directory to render in failed, so changie did not run'
    return 2
  }
  mkdir -p "$render/.changes/unreleased" || status=2
  git show "HEAD:$package_dir/.changie.yaml" > "$render/.changie.yaml" || status=2
  for fragment in "$@"; do
    git show "HEAD:$fragment" > "$render/.changes/unreleased/${fragment##*/}" || status=2
  done
  if [ "$status" != 0 ]; then
    changie_output="putting $package_dir's .changie.yaml and fragments, as HEAD holds them, where changie renders them failed, so changie did not run"
  elif changie_output=$(cd "$render" && changie batch 0.0.0 2>&1 </dev/null); then
    if [ -n "$out" ] && ! cp "$render/.changes/0.0.0.md" "$out"; then
      changie_output="copying the notes changie rendered to $out failed"
      status=2
    fi
  else
    status=1
  fi
  rm -rf "$render"
  return "$status"
}

provider_pins=packages/envoy/infra/aws-provider/pins.json

# provider_version_at <rev>: the AWS provider version the envoy-infra component
# of <rev> accepts, pins.json's version there, or nothing where <rev> holds no
# pins.json.
provider_version_at() {
  local listed found
  listed=$(git ls-tree "$1" -- "$provider_pins") ||
    fail_error "reading whether $1 holds $provider_pins failed"
  [ -n "$listed" ] || return 0
  found=$(git show "$1:$provider_pins" | jq -er '.version | strings') ||
    fail_error "reading the version of $provider_pins at $1 failed"
  is_provider_version "$found" ||
    fail_error "$provider_pins at $1 holds the version $(quote_all "$found"), not $(version_rule "$provider_prefix")"
  printf '%s\n' "$found"
}

provider_readme=packages/envoy/infra/README.md

# provider_contract <rev>: the consumer contract of the corrected AWS provider,
# copied from its one source, README.md at <rev>: the lines under the heading
# line `#### The consumer contract` down to the next heading of level one to
# four outside a code fence, without leading and trailing blank lines. No such
# heading, or a section of no text, is an ::error::.
provider_contract() {
  local readme text status=0
  readme=$(git show "$1:$provider_readme") || fail_error "reading $provider_readme at $1 failed"
  text=$(awk '
    found && /^```/ { fence = !fence }
    found && !fence && /^(#|##|###|####) / { exit }
    found { if (NF == 0) { if (started) blank++; next } for (; blank > 0; blank--) print ""; print; started = 1; next }
    $0 == "#### The consumer contract" { found = 1 }
    END { if (!found) exit 3 }
  ' <<<"$readme") || status=$?
  [ "$status" != 3 ] ||
    fail_error "$provider_readme at $1 holds no heading line '#### The consumer contract', the text an AWS provider section copies"
  [ "$status" = 0 ] || fail_error "reading the consumer contract of $provider_readme at $1 failed"
  [ -n "$text" ] || fail_error "the '#### The consumer contract' section of $provider_readme at $1 holds no text"
  printf '%s\n' "$text"
}

version_args() {
  local usage="usage: release-push.sh $command <tag-prefix> [--first-npm <npm package>] [--expect <X.Y.Z>] [--patch-path <path>]... -- <paths>..."
  if [ $# -lt 1 ] || [[ $1 == -* ]]; then
    echo "::error::release-push.sh $command: a tag prefix is needed; $usage" >&2
    exit 2
  fi
  prefix=$1
  shift
  if ! [[ $prefix =~ $tag_prefix_re ]]; then
    echo "::error::release-push.sh $command: tag prefix $(quote_all "$prefix") holds more than letters, digits, '.', '_' and '-'; refusing it" >&2
    exit 2
  fi
  first_npm='' expect=''
  bump_args=()
  while [ $# -gt 0 ]; do
    case $1 in
      --first-npm | --expect | --patch-path)
        if [ $# -lt 2 ]; then
          echo "::error::release-push.sh $command: $1 needs a value; $usage" >&2
          exit 2
        fi
        case $1 in
          --first-npm) first_npm=$2 ;;
          --expect)
            if ! is_plain_version "$2"; then
              echo "::error::release-push.sh $command: --expect $(quote_all "$2") is not X.Y.Z, each field a number without leading zeros; refusing it" >&2
              exit 2
            fi
            expect=$2
            ;;
          --patch-path) bump_args+=(--patch-path "$2") ;;
        esac
        shift 2
        ;;
      --) shift; break ;;
      *) echo "::error::release-push.sh $command: unknown option $(quote_all "$1"); $usage" >&2; exit 2 ;;
    esac
  done
  paths=("$@")
}

# section_sha256 <file>: the sha256 of a section's text as release-section compares it: each
# line without a carriage return at its end, and the blank lines before the first line of text
# and after the last dropped. The same digest of a content file before release-section writes it
# and of the section a later read of the body gives says that section holds that content.
section_sha256() {
  awk '
    { sub(/\r$/, ""); lines[NR] = $0 }
    END {
      first = 1
      while (first <= NR && lines[first] ~ /^[ \t]*$/) first++
      last = NR
      while (last >= first && lines[last] ~ /^[ \t]*$/) last--
      for (i = first; i <= last; i++) print lines[i]
    }
  ' "$1" | sha256sum | cut -d' ' -f1
}

# body_section <heading> <body-file>: the lines of <body-file> under <heading>'s line (trailing
# blanks and a CR apart), down to the next heading of level one or two; nothing where the body
# holds no such line.
body_section() {
  section_heading=$1 awk '
    { line = $0; sub(/[ \t\r]+$/, "", line) }
    on && /^##? / { exit }
    on { print }
    line == ENVIRON["section_heading"] { on = 1 }
  ' "$2"
}

case "$command" in
  tag)
    version=${2:?version}
    tag=${3:?tag}
    prefix=''
    [[ $tag != "$provider_prefix"* ]] || prefix=$provider_prefix
    is_release_version "$prefix" "$version" ||
      fail_error "the release version $(quote_all "$version") is not $(version_rule "$prefix"); refusing it"
    [ -z "$prefix" ] || [ "$tag" = "$prefix$version" ] ||
      fail_error "the tag $(quote_all "$tag") is not $prefix$version, the tag of version $version; refusing it"
    run_commit_sha
    sha=$GITHUB_SHA
    # The tags are fetched so a tag pushed since the checkout is seen: a
    # re-run, or a second run on this commit, reuses it instead of failing to
    # make it. Nothing is committed and nothing is written: the tag names the
    # commit the run started on, and the tags record every version. The tags
    # alone, which is what `--tags` adds, without the remote's branches beside
    # them: a checkout that fetched only its own history would otherwise fetch
    # every branch here.
    git fetch origin 'refs/tags/*:refs/tags/*'
    if git rev-parse -q --verify "refs/tags/$tag" >/dev/null; then
      tagged_commit=$(git rev-parse "$tag^{commit}")
      if [ "$tagged_commit" != "$sha" ]; then
        fail_error "tag $tag already exists on $tagged_commit, not $sha, the commit this run releases"
      fi
      echo "Tag $tag already exists for version $version; reusing it"
    else
      git tag "$tag" "$sha"
    fi
    ;;
  tagged)
    pushed_tag "${2:?tag prefix}"
    ;;
  pair-version)
    [ $# -ge 2 ] && [ $# -le 3 ] ||
      fail_error "usage: release-push.sh pair-version <tag-prefix> [<released version>]"
    pair_version "$2" "${3:-}"
    ;;
  plugin-pair)
    [ $# -eq 1 ] ||
      fail_error "takes no argument, reading PI_ENVOY_* and PI_LEGION_* from the environment; usage: release-push.sh plugin-pair"
    pi_envoy=$(pair_member "${PI_ENVOY_RESULT:-}" "${PI_ENVOY_SKIP:-}" "${PI_ENVOY_RELEASED:-}" "${PI_ENVOY_VERSION:-}" pi-envoy-v)
    pi_legion=$(pair_member "${PI_LEGION_RESULT:-}" "${PI_LEGION_SKIP:-}" "${PI_LEGION_RELEASED:-}" "${PI_LEGION_VERSION:-}" pi-legion-v)
    ok=true
    if [ -z "$pi_envoy" ]; then
      echo "::warning::@sjawhar/pi-envoy had a release in this run that did not publish, so legion is not released and the worker image is not attested" >&2
      ok=false
    fi
    if [ -z "$pi_legion" ]; then
      echo "::warning::@sjawhar/pi-legion had a release in this run that did not publish, so legion is not released and the worker image is not attested" >&2
      ok=false
    fi
    printf 'ok=%s\npi_envoy_version=%s\npi_legion_version=%s\n' "$ok" "$pi_envoy" "$pi_legion"
    ;;
  version)
    shift
    version_args "$@"
    summary_line='' on_head=false
    tag=$(pushed_tag "$prefix")
    if [ -n "$tag" ]; then
      version=${tag#"$prefix"}
      skip=false on_head=true
      log="Releasing $tag, already pushed for this checkout"
    else
      prev_tag=$(newest_tag "$prefix")
      if [ -n "$prev_tag" ]; then
        prev_version=${prev_tag#"$prefix"}
        range="$prev_tag..HEAD"
      elif [ -n "$first_npm" ]; then
        # npm's JSON answer carries its own error code: E404 says it has no
        # such package, whose line starts at 0.0.0. Its log lines are not read,
        # since its loglevel and colour settings hide or change them. Any other
        # failure, or none it names, gave no version and is refused: read as
        # none, the release would number itself from 0.0.0 over a package npm
        # may carry. jq reads that answer, so a missing jq is one refusal
        # naming it, before npm is asked: read without it, a version npm gave
        # would be refused as no version string, and E404 as no error code.
        command -v jq >/dev/null ||
          fail_error "jq is not on PATH, and this command reads npm's JSON answer with it, so npm was not asked for $first_npm's version"
        npm_out=$(mktemp)
        on_exit_remove "$npm_out"
        npm_err=$(mktemp)
        on_exit_remove "$npm_err"
        if npm view --json "$first_npm" version >"$npm_out" 2>"$npm_err"; then
          prev_version=$(jq -er 'if type == "string" then . else error("no version string") end' "$npm_out") || {
            echo "::error::release-push.sh version: npm view --json $first_npm answered no version string, so the version npm carries is unknown; its answer follows" >&2
            cat "$npm_out" >&2
            exit 1
          }
        else
          npm_code=$(jq -r '.error.code // empty' "$npm_out" 2>/dev/null) || npm_code=''
          if [ "$npm_code" = E404 ]; then
            prev_version=0.0.0
          else
            echo "::error::release-push.sh version: npm view $first_npm failed with ${npm_code:-no error code in its JSON answer}, not E404, so the version npm carries is unknown; npm's own output follows" >&2
            cat "$npm_out" "$npm_err" >&2
            exit 1
          fi
        fi
        range=HEAD
      else
        echo "::error::release-push.sh version: no $prefix* tag; a release line starts from a tag (push ${prefix}0.0.0 on the first release's parent commit)" >&2
        exit 1
      fi
      # release-bump.sh refuses a previous version that is not X.Y.Z (the
      # newest tag's name is whatever its pusher chose); that failure is this
      # command's, with nothing on stdout. Its status passes through, except a 3
      # or 4 (a sed it pipes into exits 4 on an I/O error), which --expect's
      # caller would read as another run's tag: that is a 1.
      next=$("$(dirname "${BASH_SOURCE[0]}")/release-bump.sh" "$prev_version" "$range" "${bump_args[@]}" -- "${paths[@]}") || {
        status=$?
        case $status in 3 | 4) exit 1 ;; *) exit "$status" ;; esac
      }
      since=${prev_tag:-the beginning}
      case $next in
        empty)
          version='' tag='' skip=true
          log="No commits in the release's paths since $since"
          ;;
        none)
          version='' tag='' skip=true
          log="::notice title=No release published::No version-bumping commits since $since"
          summary_line="**No release published** — No version-bumping commits since $since"
          ;;
        *)
          version=$next tag=$prefix$next skip=false
          log="Bumping ${prev_tag:-v$prev_version} -> $prefix$next"
          ;;
      esac
    fi
    if [ -n "$expect" ]; then
      if $skip; then result='nothing to release'; else result=$version; fi
      if [ "$result" != "$expect" ]; then
        # The tags moved since the build job read them: another run took the
        # tag first. The caller acts on which of the two statuses this is.
        lead="release-push.sh version: the build job handed v$expect"
        if $skip; then
          echo "::notice title=Nothing left to release::$lead; the tags now give nothing to release: another run took the tag first, and nothing of this checkout is left to release" >&2
          exit 3
        elif $on_head; then
          echo "::notice title=Released by another run::$lead; another run took the tag first and released this checkout as $tag" >&2
          exit 3
        fi
        echo "::notice title=Version taken by another run::$lead; the tags now give $version: another run took the tag first, and this checkout holds commits no release holds yet, so a new run must compute the version again and build them" >&2
        exit 4
      fi
    fi
    if [ -n "$version" ] && ! is_plain_version "$version"; then
      echo "::error::release-push.sh version: the version $(quote_all "$version") is not X.Y.Z; refusing it" >&2
      exit 1
    fi
    echo "$log" >&2
    if [ -n "$summary_line" ] && [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
      printf '%s\n' "$summary_line" >> "$GITHUB_STEP_SUMMARY"
    fi
    printf 'version=%s\ntag=%s\nskip=%s\n' "$version" "$tag" "$skip"
    ;;
  version-paths)
    shift
    version_args "$@"
    # One printf per path list, never one with no path: printf repeats its
    # format at least once, so an empty list would print a lone NUL.
    if [ ${#paths[@]} -gt 0 ]; then
      printf '%s\0' "${paths[@]}"
    fi
    ;;
  restart)
    usage='usage: release-push.sh restart <workflow-file> <lost-races>'
    if [ $# -ne 3 ]; then
      echo "::error::release-push.sh restart: $usage" >&2
      exit 2
    fi
    workflow=$2 lost=$3
    if [ -z "${GITHUB_REPOSITORY:-}" ] || [ -z "${GITHUB_REF_NAME:-}" ] ||
      ! [[ ${GITHUB_RUN_NUMBER:-} =~ ^[1-9][0-9]*$ ]]; then
      echo "::error::release-push.sh restart: needs \$GITHUB_REPOSITORY, \$GITHUB_REF_NAME and \$GITHUB_RUN_NUMBER as GitHub Actions sets them" >&2
      exit 2
    fi
    branch=$GITHUB_REF_NAME
    by_hand="gh workflow run $workflow --repo $GITHUB_REPOSITORY --ref $branch"
    # The count goes into arithmetic below, where bash would run a[$(…)].
    if ! [[ $lost =~ ^(0|[1-9][0-9]?)$ ]]; then
      echo "::error title=No release run started::release-push.sh restart: lost_races $(quote_all "$lost") is not a count from 0 to 99; start a run by hand: $by_hand" >&2
      exit 2
    fi
    head=$(git rev-parse HEAD)
    # shellcheck source=.github/scripts/gh-read.sh
    source "$(dirname -- "${BASH_SOURCE[0]}")/gh-read.sh"
    # Each in a command substitution, so a gh or jq failure fails the command.
    runs=$(gh_wait_reset gh run list --repo "$GITHUB_REPOSITORY" --workflow "$workflow" \
      --branch "$branch" --limit 50 --json databaseId,number,headSha,status)
    later=$(jq -r --argjson self "$GITHUB_RUN_NUMBER" \
      '.[] | select(.status != "completed" and .number > $self) | "\(.databaseId) \(.headSha)"' <<< "$runs")
    # The branch is fetched after the list, so every run the list names has its commit here; a
    # commit still missing counts as not holding HEAD, and a run is started.
    git fetch -q origin "refs/heads/$branch"
    while read -r id sha; do
      { [[ $id =~ ^[0-9]+$ ]] && is_commit_sha "$sha"; } || continue
      if git merge-base --is-ancestor "$head" "$sha" 2>/dev/null; then
        echo "::notice title=No release run started::another run took this run's version first; run ${GITHUB_SERVER_URL:-https://github.com}/$GITHUB_REPOSITORY/actions/runs/$id, started later and not finished, is on $branch at $sha, which holds this commit: it releases this commit, or fails where a person sees it" >&2
        exit 0
      fi
    done <<< "$later"
    if [ "$lost" -ge 3 ]; then
      echo "::error title=No release run started::release-push.sh restart: this run and the $lost before it each lost their version to another run; start a run by hand once releases stop landing: $by_hand" >&2
      exit 1
    fi
    next=$((lost + 1))
    # This `gh workflow run` is deliberately outside the leak guard, and stays
    # there: its whole payload is lost_races, the count of 0 to 99 checked
    # above, and nothing of this checkout reaches the run it starts.
    # gh prints the new run's URL: gh 2.102.0 on ubuntu-24.04 did on 2026-10-25.
    started=$(gh_wait_reset gh workflow run "$workflow" --repo "$GITHUB_REPOSITORY" --ref "$branch" \
      -f "lost_races=$next")
    echo "::notice title=Release run started::another run took this run's version first, so a new run on $branch, ${started:-the newest run of $workflow}, releases this commit (lost_races $next)" >&2
    ;;
  release)
    shift
    usage='usage: release-push.sh release [--notes <text>] [--upload-to-published] <tag> <title> <asset>...'
    notes=(--generate-notes)
    upload_to_published=false
    while [ $# -gt 0 ]; do
      case $1 in
        --notes)
          if [ $# -lt 2 ]; then
            echo "::error::release-push.sh release: --notes needs a text; $usage"
            exit 2
          fi
          notes=(--notes "$2")
          shift 2
          ;;
        --upload-to-published) upload_to_published=true; shift ;;
        -*) echo "::error::release-push.sh release: unknown option $1; $usage"; exit 2 ;;
        *) break ;;
      esac
    done
    if [ $# -lt 3 ]; then
      echo "::error::release-push.sh release: a tag, a title and at least one asset are needed; $usage"
      exit 2
    fi
    tag=$1 title=$2
    shift 2
    repo=${GITHUB_REPOSITORY:?GITHUB_REPOSITORY must name the repository as owner/repo}
    # shellcheck source=.github/scripts/gh-read.sh
    source "$(dirname -- "${BASH_SOURCE[0]}")/gh-read.sh"
    # The release, in one request gh-read.sh can read at a time. GitHub's REST route for a tag
    # answers a published release alone (docs.github.com, REST API, "Get a release by tag name"),
    # on the core budget, so a re-run of a published release needs no graphql budget. Where it
    # answers anything else (a 404 for a draft or for no release, or a refusal), the GraphQL
    # lookup gh release view makes for a draft tells a draft from no release, both answered with
    # HTTP 200. gh release view itself sends both requests at once, so gh-read.sh could read
    # neither answer.
    is_draft=$(gh_wait_reset --stderr /dev/null gh api "repos/$repo/releases/tags/$tag" --jq .draft) &&
      viewed=0 || viewed=$?
    # A spent budget the view could not wait for says nothing of the release, and the create
    # would meet the same budget: gh-read.sh has named it, and nothing is written.
    [ "$viewed" -ne 75 ] || exit 1
    if [ "$viewed" -ne 0 ]; then
      is_draft=$(gh_wait_reset --stderr /dev/null gh api graphql \
        -f query='query($owner: String!, $name: String!, $tag: String!) { repository(owner: $owner, name: $name) { release(tagName: $tag) { isDraft } } }' \
        -f owner="${repo%%/*}" -f name="${repo#*/}" -f tag="$tag" \
        --jq '.data.repository.release | if . == null then "none" else .isDraft end') && viewed=0 || viewed=$?
      [ "$viewed" -ne 75 ] || exit 1
    fi
    if [ "$viewed" -ne 0 ] || [ "$is_draft" = none ]; then
      # What the create publishes: the tag, the assets, the title, and the notes
      # where this lane wrote them itself. Where it passes --generate-notes,
      # GitHub composes that body server-side from the merged pull requests'
      # titles after this call, so no read before the create can see it, and
      # .github/scripts/check-pr-text.sh at the merge is what holds that half.
      leak_guard 'the release create' "$@" -- "$tag" "$title" "${notes[@]}"
      gh_wait_reset gh release create "$tag" "$@" --repo "$repo" --title "$title" "${notes[@]}" \
        --verify-tag
      exit 0
    fi
    case $is_draft in
      true)
        leak_guard 'the asset upload to the draft release' "$@" --
        gh_wait_reset gh release upload "$tag" "$@" --repo "$repo" --clobber || {
          echo "::error::Uploading this run's assets to the draft release $tag failed; the draft is left unpublished."
          exit 1
        }
        # The draft as GitHub holds it now, which publishing it makes public: an
        # earlier attempt wrote that title and body, and this run has not read
        # them before.
        draft=$(gh_wait_reset gh release view "$tag" --repo "$repo" --json name,body -q '.name, .body') || {
          echo "::error::Reading the draft release $tag back before publishing it failed; it is left unpublished."
          exit 1
        }
        leak_guard 'the draft release publish' -- "$draft"
        gh_wait_reset gh release edit "$tag" --repo "$repo" --draft=false || {
          echo "::error::Publishing the draft release $tag failed; it holds this run's assets and is still a draft."
          exit 1
        }
        echo "Published the draft release $tag with this run's assets"
        ;;
      false)
        if [ "$upload_to_published" = true ]; then
          leak_guard 'the asset upload to the published release' "$@" --
          gh_wait_reset gh release upload "$tag" "$@" --repo "$repo" --clobber || {
            echo "::error::Uploading this run's assets to the published release $tag failed."
            exit 1
          }
          echo "Release $tag already exists; uploaded this run's assets over its own"
        else
          echo "Release $tag already exists; reusing it"
        fi
        ;;
      *)
        printf -v shown '%q' "$is_draft"
        echo "::error::GitHub's release lookup for $tag answered $shown for isDraft, not true or false"
        exit 1
        ;;
    esac
    ;;
  add-asset)
    usage='usage: release-push.sh add-asset <tag> <asset>'
    if [ $# -ne 3 ]; then
      echo "::error::release-push.sh add-asset: a tag and one asset are needed; $usage" >&2
      exit 2
    fi
    tag=$2 asset=$3 name=${3##*/}
    repo=${GITHUB_REPOSITORY:?GITHUB_REPOSITORY must name the repository as owner/repo}
    answers=$(mktemp -d)
    on_exit_remove "$answers"
    # shellcheck source=.github/scripts/gh-read.sh
    source "$(dirname -- "${BASH_SOURCE[0]}")/gh-read.sh"
    # GitHub's REST route for a tag answers a published release alone, and a 404 for a draft or
    # for no release (docs.github.com, REST API, "Get a release by tag name").
    draft=$(gh_wait_reset --stderr "$answers/read" gh api "repos/$repo/releases/tags/$tag" --jq .draft) &&
      looked=0 || looked=$?
    if [ "$looked" -ne 0 ]; then
      if grep -qF '(HTTP 404)' "$answers/read"; then
        fail_error "$tag is no published release, so nothing was put on it"
      fi
      cat "$answers/read" >&2
      fail_error "GitHub's release lookup for $tag failed, as gh says above, so nothing was put on it"
    fi
    [ "$draft" = false ] ||
      fail_error "GitHub's release lookup for $tag answered $(quote_all "$draft") for draft, not false, so nothing was put on it"
    leak_guard 'the new asset upload to the published release' "$asset" --
    # No --clobber: an asset of that name the release holds is refused, by gh from its own read of
    # the release, or by GitHub for one an asset took since (docs.github.com, REST API, "Upload a
    # release asset": a second asset of one name is refused until the first is deleted), and
    # never replaced.
    uploaded=0
    gh_wait_reset gh release upload "$tag" "$asset" --repo "$repo" || uploaded=$?
    if [ "$uploaded" -eq 0 ]; then
      echo "Put $name on the published release $tag"
      exit 0
    fi
    # Which refusal it was is read from what the release holds now, not from gh's words: an asset
    # of that name there is one this upload did not replace, whatever refused it.
    names=$(gh_wait_reset gh api "repos/$repo/releases/tags/$tag" --jq '.assets[].name') &&
      looked=0 || looked=$?
    if [ "$looked" -eq 0 ] && grep -qxF -- "$name" <<< "$names"; then
      echo "release-push.sh add-asset: $tag holds an asset named $name already, and it was not replaced; compare it with $(quote_all "$asset")" >&2
      exit 3
    fi
    fail_error "uploading $name to the published release $tag failed, as gh says above"
    ;;
  release-gaps)
    usage='usage: release-push.sh release-gaps <tag> <dir> <file>...'
    [ $# -ge 4 ] || fail_error "a tag, a directory and at least one file are needed; $usage"
    tag=$2 dir=${3%/}
    shift 3
    for name in "$@"; do
      { [[ $name =~ ^[A-Za-z0-9._-]+$ ]] && [ "$name" != SHA256SUMS ]; } ||
        fail_error "$(quote_all "$name") is not a file name of letters, digits, '.', '_' and '-' other than SHA256SUMS, which this command writes; refusing it"
      [ -f "$dir/$name" ] && [ ! -L "$dir/$name" ] || fail_error "$(quote_all "$dir/$name") is not a regular file"
    done
    [ ! -e "$dir/SHA256SUMS" ] || fail_error "$(quote_all "$dir") already holds a SHA256SUMS, which this command writes"
    repo=${GITHUB_REPOSITORY:?GITHUB_REPOSITORY must name the repository as owner/repo}
    answers=$(mktemp -d)
    on_exit_remove "$answers"
    # shellcheck source=.github/scripts/gh-read.sh
    source "$(dirname -- "${BASH_SOURCE[0]}")/gh-read.sh"
    held=$(gh_wait_reset --stderr "$answers/read" gh api "repos/$repo/releases/tags/$tag" --jq '.draft, .assets[].name') &&
      looked=0 || looked=$?
    if [ "$looked" -ne 0 ]; then
      if ! grep -qF '(HTTP 404)' "$answers/read"; then
        cat "$answers/read" >&2
        fail_error "GitHub's release lookup for $tag failed, as gh says above, so nothing was written"
      fi
      (cd "$dir" && sha256sum -- "$@" > SHA256SUMS)
      published=false subjects=("$@") uploads=("$@" SHA256SUMS)
    else
      mapfile -t lines <<<"$held"
      [ "${lines[0]}" = false ] ||
        fail_error "GitHub's release lookup for $tag answered $(quote_all "${lines[0]}") for draft, not false"
      declare -A held_names=()
      for name in "${lines[@]:1}"; do
        held_names[$name]=1
      done
      missing=() present=()
      for name in "$@"; do
        if [ -n "${held_names[$name]:-}" ]; then present+=("$name"); else missing+=("$name"); fi
      done
      published=true subjects=("${missing[@]}") uploads=("${missing[@]}")
      if [ -n "${held_names[SHA256SUMS]:-}" ]; then
        gh_wait_reset gh release download "$tag" --repo "$repo" --dir "$answers/sums" --pattern SHA256SUMS >&2 ||
          fail_error "downloading SHA256SUMS of the release $tag failed, as gh says above"
        refused=()
        for name in "${missing[@]}"; do
          listed=$(awk -v n="$name" '$2 == n { print $1 }' "$answers/sums/SHA256SUMS")
          built=$(sha256sum -- "$dir/$name" | cut -d' ' -f1)
          if [ -z "$listed" ] || [[ $listed == *$'\n'* ]]; then
            refused+=("$name, which it does not list once")
          elif [ "$listed" != "$built" ]; then
            refused+=("$name, which it lists as $listed and this run built as $built")
          fi
        done
        if [ ${#refused[@]} -gt 0 ]; then
          joined=$(printf '%s; ' "${refused[@]}")
          fail_error "the published release $tag holds a SHA256SUMS, which is never changed, and it does not hold this run's ${joined%; }: nothing was uploaded"
        fi
      else
        if [ ${#present[@]} -gt 0 ]; then
          patterns=()
          for name in "${present[@]}"; do
            patterns+=(--pattern "$name")
          done
          gh_wait_reset gh release download "$tag" --repo "$repo" --dir "$answers/published" "${patterns[@]}" >&2 ||
            fail_error "downloading the files the published release $tag holds, to write its SHA256SUMS, failed, as gh says above"
        fi
        for name in "$@"; do
          if [ -n "${held_names[$name]:-}" ]; then
            printf '%s  %s\n' "$(sha256sum -- "$answers/published/$name" | cut -d' ' -f1)" "$name"
          else
            printf '%s  %s\n' "$(sha256sum -- "$dir/$name" | cut -d' ' -f1)" "$name"
          fi
        done > "$dir/SHA256SUMS"
        uploads+=(SHA256SUMS)
      fi
    fi
    echo "published=$published"
    echo "subjects<<SUBJECTS"
    [ ${#subjects[@]} -eq 0 ] || printf '%s\n' "${subjects[@]/#/$dir/}"
    echo "SUBJECTS"
    echo "files<<FILES"
    [ ${#uploads[@]} -eq 0 ] || printf '%s\n' "${uploads[@]/#/$dir/}"
    echo "FILES"
    ;;
  release-section)
    shift
    usage='usage: release-push.sh release-section [--after <heading> <sha256>] <tag> <heading> <content-file>'
    afters=()
    if [ "${1:-}" = --after ] && [ $# -ge 3 ]; then
      afters=("$2")
      after_sha256=$3
      shift 3
    fi
    if [ $# -ne 3 ]; then
      echo "::error::release-push.sh release-section: a tag, a heading and a content file are needed; $usage" >&2
      exit 2
    fi
    tag=$1 heading=$2 content=$3
    after=${afters[0]-}
    repo=${GITHUB_REPOSITORY:?GITHUB_REPOSITORY must name the repository as owner/repo}
    # The heading is how a later run finds the section it must replace, so it is
    # refused unless it is a level-two heading line: under any other heading the
    # awk below would find nothing and a re-run would add a second copy. An
    # --after heading is found by the same line, so it is held to the same shape.
    for line in "$heading" "${afters[@]}"; do
      if [[ $line != '## '[^[:space:]]* ]] || [[ $line == *[[:space:]] ]] || [[ $line == *[$'\n\r']* ]]; then
        echo "::error::release-push.sh release-section: the heading $(quote_all "$line") is not a level-two heading line ('## ' and a title); refusing it" >&2
        exit 2
      fi
    done
    if [ -n "$after" ] && [[ ! $after_sha256 =~ ^[0-9a-f]{64}$ ]]; then
      echo "::error::release-push.sh release-section: --after $(quote_all "$after") names the digest $(quote_all "$after_sha256"), not 64 lower-case hex; refusing it" >&2
      exit 2
    fi
    # The digest of no text is what a body without the --after section gives, so it would pass a
    # body that lacks the section the caller waits for.
    if [ -n "$after" ] && [ "$after_sha256" = "$(sha256sum < /dev/null | cut -d' ' -f1)" ]; then
      echo "::error::release-push.sh release-section: --after $(quote_all "$after") names the digest of no text, which a body without that section matches too; refusing it" >&2
      exit 2
    fi
    section_dir=$(mktemp -d)
    on_exit_remove "$section_dir"
    if [ "$content" = - ]; then
      shown='standard input'
      content=$section_dir/content.md
      cat > "$content"
    else
      shown=$(quote_all "$content")
    fi
    # A heading over nothing is no section, and an empty file is a caller whose
    # content was never rendered: either way the body is left as it is.
    [ -s "$content" ] ||
      fail_error "nothing to write into the $heading section of release $tag: $shown holds no content"
    body=$section_dir/body.md new=$section_dir/new-body.md held=$section_dir/held.md
    # shellcheck source=.github/scripts/gh-read.sh
    source "$(dirname -- "${BASH_SOURCE[0]}")/gh-read.sh"
    # A read GitHub refuses, or a body whose --after section is not the content an
    # earlier step wrote there, is read again.
    for wait in 1 2 4 8 16 0; do
      if gh_wait_reset gh release view "$tag" --repo "$repo" --json body -q .body > "$body"; then
        [ -z "$after" ] && break
        body_section "$after" "$body" > "$held"
        [ "$(section_sha256 "$held")" = "$after_sha256" ] && break
        why="the $after section of the body GitHub gives is not the one an earlier step wrote (sha256 $after_sha256)"
      else
        why="GitHub's read of the release failed, as gh says above"
      fi
      if [ "$wait" = 0 ]; then
        fail_error "$why, in six reads with waits of 1, 2, 4, 8 and 16 seconds between them, so nothing was written into the $heading section of release $tag"
      fi
      echo "Release $tag: $why; reading it again in ${wait}s"
      sleep "$wait"
    done
    # Every other line of the body is kept in its order; the section runs to the
    # next heading of level 1 or 2. The heading goes to awk through the
    # environment, which passes it as it is, where -v would read a backslash in
    # it as an escape and so match no line of the body.
    rest=$(section_heading=$heading awk '
      { line = $0; sub(/[ \t\r]+$/, "", line) }
      line == ENVIRON["section_heading"] { skip = 1; next }
      skip && /^##? / { skip = 0 }
      !skip
    ' "$body")
    if [ -n "$rest" ]; then
      printf '%s\n\n' "$rest" > "$new"
    else
      : > "$new"
    fi
    { printf '%s\n\n' "$heading"; cat "$content"; } >> "$new"
    # $(<…) drops trailing newlines, so a body differing only in those is unchanged.
    if [ "$(<"$body")" = "$(<"$new")" ]; then
      echo "Release $tag already holds this $heading section"
      exit 0
    fi
    # The bytes of $new are the release's public body after this edit.
    leak_guard 'the release-section body write' -- "$(<"$new")"
    gh_wait_reset gh release edit "$tag" --repo "$repo" --notes-file "$new"
    echo "Wrote the $heading section into the body of release $tag"
    ;;
  section-sha256)
    [ $# -eq 2 ] && awk '/[^[:space:]]/ { text = 1; exit } END { exit !text }' "$2" ||
      fail_error "usage: release-push.sh section-sha256 <content-file>, a file that holds a line of text"
    # release-section, and a later read of the body, end a section at the next heading of level one
    # or two, so such a line in the content would cut short the section a read gives.
    ! awk '/^##? / { found = 1; exit } END { exit !found }' "$2" ||
      fail_error "$(quote_all "$2") holds a line starting '# ' or '## ', which would end its section in a release body before its content ends; refusing it"
    section_sha256 "$2"
    ;;
  aws-provider-decision)
    usage='usage: release-push.sh aws-provider-decision <tag> <identity> <record> <file>...'
    [ $# -ge 5 ] || fail_error "a tag, a source identity, a record and at least one file are needed; $usage"
    tag=$2 identity=$3 record=$4
    shift 4
    { [[ $tag == "$provider_prefix"* ]] && is_provider_version "${tag#"$provider_prefix"}"; } ||
      fail_error "the tag $(quote_all "$tag") is not $provider_prefix$(version_shape "$provider_prefix"); refusing it"
    [[ $identity =~ ^[0-9a-f]{64}$ ]] ||
      fail_error "the source identity $(quote_all "$identity") is not 64 lower-case hex; refusing it"
    for name in "$record" "$@"; do
      [[ $name =~ ^[A-Za-z0-9._-]+$ ]] ||
        fail_error "$(quote_all "$name") is not a file name of letters, digits, '.', '_' and '-'; refusing it"
    done
    run_commit_sha
    repo=${GITHUB_REPOSITORY:?GITHUB_REPOSITORY must name the repository as owner/repo}
    git fetch --tags origin >&2 || fail_error "fetching the tags of origin failed"
    tagged_commit=''
    if git rev-parse -q --verify "refs/tags/$tag" >/dev/null; then
      tagged_commit=$(git rev-parse "$tag^{commit}") || fail_error "reading the commit of tag $tag failed"
    fi
    if [ -z "$tagged_commit" ]; then
      echo "No tag $tag yet: this run builds its release" >&2
      echo action=build
      exit 0
    fi
    answers=$(mktemp -d)
    on_exit_remove "$answers"
    # shellcheck source=.github/scripts/gh-read.sh
    source "$(dirname -- "${BASH_SOURCE[0]}")/gh-read.sh"
    held=$(gh_wait_reset --stderr "$answers/read" gh api "repos/$repo/releases/tags/$tag" --jq '.draft, .assets[].name') &&
      looked=0 || looked=$?
    if [ "$looked" -ne 0 ]; then
      if ! grep -qF '(HTTP 404)' "$answers/read"; then
        cat "$answers/read" >&2
        fail_error "GitHub's release lookup for $tag failed, as gh says above, so nothing was decided"
      fi
      [ "$tagged_commit" = "$GITHUB_SHA" ] ||
        fail_error "tag $tag names $tagged_commit, not $GITHUB_SHA, the commit this run builds, and has no published release: only a run at $tagged_commit finishes it, so nothing was built"
      echo "Tag $tag names this commit and has no published release: this run builds it and finishes that release" >&2
      echo action=finish
      exit 0
    fi
    mapfile -t lines <<<"$held"
    [ "${lines[0]}" = false ] ||
      fail_error "GitHub's release lookup for $tag answered $(quote_all "${lines[0]}") for draft, not false"
    declare -A held_names=()
    for name in "${lines[@]:1}"; do
      held_names[$name]=1
    done
    missing=()
    for name in "$@" "$record" SHA256SUMS; do
      [ -n "${held_names[$name]:-}" ] || missing+=("$name")
    done
    patterns=()
    for name in "$record" SHA256SUMS; do
      [ -z "${held_names[$name]:-}" ] || patterns+=(--pattern "$name")
    done
    if [ ${#patterns[@]} -gt 0 ]; then
      gh_wait_reset gh release download "$tag" --repo "$repo" --dir "$answers/files" "${patterns[@]}" >&2 ||
        fail_error "downloading $record and SHA256SUMS of the release $tag, those it holds, failed, as gh says above"
    fi
    sums=$answers/files/SHA256SUMS
    if [ -n "${held_names[SHA256SUMS]:-}" ]; then
      for name in "$@" "$record"; do
        count=$(awk -v n="$name" '$2 == n' "$sums" | wc -l)
        [ "$count" -eq 1 ] || fail_error "the SHA256SUMS of the release $tag lists $name $count times, not once, and a published checksum file is never changed: give pins.json a version no release holds; nothing was built"
      done
      if [ -n "${held_names[$record]:-}" ]; then
        [ "$(awk -v n="$record" '$2 == n { print $1 }' "$sums")" = "$(sha256sum "$answers/files/$record" | cut -d' ' -f1)" ] ||
          fail_error "$record of the release $tag is not the file its SHA256SUMS lists"
      fi
    fi
    if [ -n "${held_names[$record]:-}" ]; then
      recorded=$(jq -er '.identity | strings' "$answers/files/$record") ||
        fail_error "$record of the release $tag records no source identity"
      [ "$recorded" = "$identity" ] ||
        fail_error "the release $tag records the source identity $recorded, and this checkout's is $identity: the build inputs changed under a version a release holds, so give pins.json a new version; nothing was built"
    fi
    if [ ${#missing[@]} -eq 0 ]; then
      echo "The release $tag is complete and records this checkout's source identity: nothing to build" >&2
      echo action=none
      exit 0
    fi
    [ "$tagged_commit" = "$GITHUB_SHA" ] ||
      fail_error "tag $tag names $tagged_commit, not $GITHUB_SHA, the commit this run builds, and its published release lacks $(quote_all "${missing[@]}"): only a run at $tagged_commit finishes it, so nothing was built"
    echo "The published release $tag lacks $(quote_all "${missing[@]}"): this run builds it at its tag's commit and uploads those files alone" >&2
    echo action=finish
    ;;
  aws-provider-notes)
    [ $# -eq 2 ] || fail_error "usage: release-push.sh aws-provider-notes <tag>"
    tag=$2
    { [[ $tag == envoy-infra-v* ]] && is_plain_version "${tag#envoy-infra-v}"; } ||
      fail_error "the tag $(quote_all "$tag") is not envoy-infra-vX.Y.Z; refusing it"
    repo=${GITHUB_REPOSITORY:?GITHUB_REPOSITORY must name the repository as owner/repo}
    git rev-parse -q --verify "refs/tags/$tag" >/dev/null || fail_error "this checkout holds no tag $tag"
    current=$(provider_version_at "$tag")
    if [ -z "$current" ]; then
      echo "$tag accepts no AWS provider version, so it carries no AWS provider section" >&2
      exit 0
    fi
    version=${tag#envoy-infra-v}
    tags=$(git for-each-ref --sort=-v:refname --format='%(refname:strip=2)' 'refs/tags/envoy-infra-v*') ||
      fail_error "listing the envoy-infra-v* tags failed"
    previous_tag=''
    for candidate in $tags; do
      if is_plain_version "${candidate#envoy-infra-v}" && version_gt "$version" "${candidate#envoy-infra-v}"; then
        previous_tag=$candidate
        break
      fi
    done
    previous=''
    [ -z "$previous_tag" ] || previous=$(provider_version_at "$previous_tag")
    if [ "$current" = "$previous" ]; then
      echo "$tag accepts the AWS provider $current, as $previous_tag did, so it carries no AWS provider section" >&2
      exit 0
    fi
    if [ -z "$previous_tag" ]; then
      before='No earlier envoy-infra release exists.'
    elif [ -z "$previous" ]; then
      before="The previous release, $previous_tag, accepted no corrected AWS provider."
    else
      before="The previous release, $previous_tag, accepted $previous."
    fi
    provider_tag=$provider_prefix$current
    contract=$(provider_contract "$tag")
    contract=${contract//"${provider_prefix}<version>"/"$provider_tag"}
    # shellcheck disable=SC2016 # Pulumi's placeholder as README.md writes it, which the notes name concretely
    contract=${contract//'${VERSION}'/"$current"}
    printf 'This release'\''s `aws:NatsService` accepts the corrected AWS provider plugin pulumi-resource-aws `%s` alone. %s\n\n' \
      "$current" "$before"
    printf -- '- version: `%s`\n' "$current"
    printf -- '- provider release: [%s](https://github.com/%s/releases/tag/%s)\n' "$provider_tag" "$repo" "$provider_tag"
    printf -- '- download URL: `https://github.com/%s/releases/download/%s`\n\n%s\n' "$repo" "$provider_tag" "$contract"
    ;;
  push-tag)
    tag=${2:?tag}
    # Before the deploy key is written at all: a refused push needs no key, and
    # the tag name is the whole of what this write puts on GitHub.
    leak_guard 'the tag push' -- "$tag"
    deploy_key_env
    git push "$remote" "refs/tags/$tag"
    ;;
  push-pin)
    [ $# -eq 2 ] || fail_error "usage: release-push.sh push-pin <tag>"
    tag=$2
    [[ $tag == "$pin_tag_prefix"* ]] ||
      fail_error "the tag $(quote_all "$tag") is no $pin_tag_prefix* release: release-pin pins the previous Dispatch release alone"
    run_commit_sha
    pin_commit_for "$tag" "$GITHUB_SHA"
    # Before the deploy key is written at all: the branch's name and the commit's message are what
    # this write puts on GitHub beside the moved line.
    leak_guard 'the pin push' -- "$pin_branch" "$pin_message"
    commit=$pin_commit
    deploy_key_env
    # A re-run of an older release's job must not move the pin back. main is protected, so a main
    # that already pins a commit this release's commit is an ancestor of (as after the pin pull
    # request merged and the branch was deleted) means no move. The branch is not protected, so it
    # is believed only when its head is the pin commit of the release it names (genuine_pin);
    # any other head is replaced.
    main_head=$(git ls-remote "$remote" refs/heads/main | cut -f1) || fail_error "reading main's head failed"
    if [ -n "$main_head" ]; then
      git fetch -q --no-tags --no-write-fetch-head "$remote" "$main_head" ||
        fail_error "fetching main's head $main_head failed"
      main_pin=$(git cat-file blob "$main_head:$pins_file" 2> /dev/null | sed -n 's/^PREVIOUS_RELEASE_COMMIT=//p') || main_pin=
      if is_commit_sha "$main_pin" && git merge-base --is-ancestor "$GITHUB_SHA" "$main_pin" 2> /dev/null; then
        echo "::notice::main already pins $main_pin, which holds this release's $GITHUB_SHA, so $pin_branch is left as it is"
        exit 0
      fi
    fi
    branch_head=$(git ls-remote "$remote" "refs/heads/$pin_branch" | cut -f1) ||
      fail_error "reading the head of $pin_branch failed"
    if [ -n "$branch_head" ]; then
      git fetch -q --no-tags --no-write-fetch-head "$remote" "$branch_head" ||
        fail_error "fetching $pin_branch's head $branch_head failed"
      held=$(git cat-file blob "$branch_head:$pins_file" 2> /dev/null | sed -n 's/^PREVIOUS_RELEASE_COMMIT=//p') || held=
      if is_commit_sha "$held" && [ "$held" != "$GITHUB_SHA" ] &&
        git merge-base --is-ancestor "$GITHUB_SHA" "$held" 2> /dev/null && genuine_pin "$branch_head" "$held"; then
        echo "::notice::$pin_branch already pins $held, a later release than this release's $GITHUB_SHA, so it stays at $branch_head"
        exit 0
      fi
    fi
    # One branch for every release, moved to each, so no release leaves a branch nobody merges:
    # INFRA's controller opens or updates the one pull request from it (INFRA-7803's spec, "Who
    # moves the pins").
    if ! git push --force "$remote" "$commit:refs/heads/$pin_branch"; then
      head=$(git ls-remote "$remote" "refs/heads/$pin_branch" | cut -f1)
      fail_error "pushing $pin_branch was refused; its head is $(quote_all "${head:-none}"), not this job's commit $commit"
    fi
    head=$(git ls-remote "$remote" "refs/heads/$pin_branch" | cut -f1)
    [ "$head" = "$commit" ] ||
      fail_error "after the push, $pin_branch holds $(quote_all "${head:-none}"), not this job's commit $commit"
    echo "pushed $pin_branch at $commit, which moves PREVIOUS_RELEASE_COMMIT from $pinned to $GITHUB_SHA"
    ;;
  pin-commit)
    [ $# -eq 2 ] || fail_error "usage: release-push.sh pin-commit <tag>"
    pin_commit_for "$2"
    printf '%s\n' "$pin_commit"
    ;;
  check-built)
    [ $# -eq 2 ] || fail_error "usage: release-push.sh check-built <tar>"
    check_built "$2"
    ;;
  extract-built)
    [ $# -eq 2 ] || fail_error "usage: release-push.sh extract-built <tar>"
    extract_built "$2"
    ;;
  handed)
    if [ $# -lt 5 ]; then
      echo "::error::release-push.sh handed: usage: release-push.sh handed <tag-prefix> <version> <dir> <file>..." >&2
      exit 1
    fi
    handed_version "$2" "$3"
    handed_tag "$2" "$3" "$4" "${@:5}"
    ;;
  hand-over)
    [ $# -eq 5 ] ||
      fail_error "usage: release-push.sh hand-over <manifest> <tag-prefix> <version> <dir>"
    manifest=$2
    prefix=$3
    version=$4
    dir=$5
    handed_version "$prefix" "$version"
    checkout_run_commit
    name=$(jq -r .name "$manifest") ||
      fail_error "reading the package name of $(quote_all "$manifest") failed"
    stem=${name#@}
    stem="${stem//\//-}-$version"
    tag=$(handed_tag "$prefix" "$version" "$dir" "$stem.tgz")
    printf 'tag=%s\nname=%s\nstem=%s\n' "$tag" "$name" "$stem"
    ;;
  legion-targets)
    if [ $# -ne 1 ]; then
      echo "::error::release-push.sh legion-targets takes no argument; usage: release-push.sh legion-targets" >&2
      exit 1
    fi
    legion_targets
    ;;
  legion-assets)
    [ $# -eq 3 ] || fail_error "usage: release-push.sh legion-assets <version> <dir>"
    version=$2
    dir=${3%/}
    handed_version legion-v "$version"
    checkout_run_commit
    list=$(legion_targets)
    mapfile -t targets <<<"$list"
    archives=()
    for target in "${targets[@]}"; do
      archives+=("legion-${target%/*}-${target#*/}.tar.gz")
    done
    tag=$(handed_tag legion-v "$version" "$dir" "${archives[@]}")
    (cd "$dir" && sha256sum -- "${archives[@]}" > SHA256SUMS)
    echo "tag=$tag"
    echo "subjects<<SUBJECTS"
    printf '%s\n' "${archives[@]/#/$dir/}"
    echo "SUBJECTS"
    echo "files<<FILES"
    printf '%s\n' "${archives[@]/#/$dir/}" "$dir/SHA256SUMS"
    echo "FILES"
    ;;
  fold-orphans)
    shift
    check_package_dirs "$@"
    unlisted_files "$@"
    [ ${#unlisted[@]} -eq 0 ] || fail_error "$(unlisted_message "$@")"
    ;;
  fold-notes)
    shift
    [ $# -eq 4 ] ||
      fail_error "usage: release-push.sh fold-notes <version> <notes-file> <package-dir> <tag-prefix>"
    version=$1 notes_file=$2 dir=$3 prefix=$4
    is_plain_version "$version" ||
      fail_error "the release version $(quote_all "$version") is not X.Y.Z, each field a number without leading zeros; refusing it"
    check_package_dirs "$dir"
    [[ $prefix =~ $tag_prefix_re ]] ||
      fail_error "tag prefix $(quote_all "$prefix") holds more than letters, digits, '.', '_' and '-'; refusing it"
    fragments_of "$dir"
    # fragments_of read HEAD's tree, so a .changie.yaml HEAD's tree does not
    # list is absent: the directory is no package, and its empty listing is
    # refused rather than read as a release with no entries.
    changie_config_at_head "$dir" ||
      fail_error "$dir holds no .changie.yaml at HEAD to render its fragments with"
    # added_in_group walks HEAD's history once per fragment, and every fragment
    # a release shipped stays, so the walks are what this command costs:
    # changed-path filters let each skip the trees of the commits that touched
    # no such path (release-envoy-listener.yaml's 1,499 fragments took 144 s
    # without them and 18 s with them). They are an index alone, so a failed
    # write leaves the walks as they were and the answer the same.
    git rev-parse HEAD | git commit-graph write --stdin-commits --changed-paths >&2 ||
      echo "::warning::release-push.sh fold-notes: writing the commit graph of HEAD's history failed, so each fragment's walk reads every tree" >&2
    group_commits "$prefix" "$version"
    # The release's own entries: the fragments the commits of this release
    # first added, which is what its tag will hold and no tag before it does.
    group=()
    for fragment in "${fragments[@]}"; do
      if added_in_group "$fragment"; then group+=("$fragment"); fi
    done
    if [ ${#group[@]} -eq 0 ]; then
      echo "No changelog fragment of $dir is new in $version; wrote no notes file" >&2
      printf 'notes=false\n'
      exit 0
    fi
    rendered=0
    render_notes "$dir" "$notes_file" "${group[@]}" || rendered=$?
    [ "$rendered" != 2 ] || fail_error "$changie_output"
    if [ "$rendered" != 0 ]; then
      # changie does not name the fragment of every refusal (an unknown kind):
      # each fragment is rendered alone to find the ones it refuses.
      output=$changie_output
      refused=()
      for fragment in "${group[@]}"; do
        rendered=0
        render_notes "$dir" '' "$fragment" || rendered=$?
        [ "$rendered" != 2 ] || fail_error "$changie_output"
        [ "$rendered" = 0 ] || refused+=("$fragment")
      done
      if [ ${#refused[@]} -gt 0 ]; then
        output="refused alone: $(quote_all "${refused[@]}"); changie said: $output"
      fi
      fail_error "changie could not render $dir's notes for $version; ${output//$'\n'/ }"
    fi
    echo "Wrote $notes_file from ${#group[@]} fragments" >&2
    # The one line the caller appends to $GITHUB_OUTPUT: a render that left an
    # empty file is a release with nothing to upload, as no file is.
    if [ -s "$notes_file" ]; then printf 'notes=true\n'; else printf 'notes=false\n'; fi
    ;;
  fold-check)
    shift
    # Every fragment below is rendered with changie, so a missing changie is
    # one refusal naming it: rendering without it would report each fragment
    # refused, with `changie: command not found` inside the message.
    command -v changie >/dev/null ||
      fail_error "changie is not on PATH, and this command renders every fragment with it; .github/actions/install-changie installs the version the packages' .changie.yaml files are written for"
    check_package_dirs "$@"
    refused=() unconfigured=()
    for dir in "$@"; do
      fragments_of "$dir"
      # fragments_of read HEAD's tree, so a .changie.yaml HEAD's tree does not
      # list is absent: the directory is no package, and its empty listing is no
      # package without fragments. Every such directory is named below.
      if ! changie_config_at_head "$dir"; then
        unconfigured+=("$dir")
        continue
      fi
      [ ${#fragments[@]} -gt 0 ] || continue
      # A render that could not run (status 2) is refused as what failed:
      # changie never judged the fragments, so none is named refused.
      rendered=0
      render_notes "$dir" '' "${fragments[@]}" || rendered=$?
      [ "$rendered" != 2 ] || fail_error "$changie_output"
      if [ "$rendered" != 0 ]; then
        # changie does not name the fragment of every refusal (an unknown
        # kind): each is rendered alone to find which ones it refuses and what
        # it says about each.
        batch=${changie_output//$'\n'/ }
        named=false
        for fragment in "${fragments[@]}"; do
          rendered=0
          render_notes "$dir" '' "$fragment" || rendered=$?
          [ "$rendered" != 2 ] || fail_error "$changie_output"
          if [ "$rendered" != 0 ]; then
            refused+=("$(quote_all "$fragment"), where changie said: ${changie_output//$'\n'/ }")
            named=true
          fi
        done
        # Every fragment renders alone but not together: changie's own words
        # about the package are all there is to name.
        "$named" || refused+=("every fragment of $dir, which render one by one but not together, where changie said: $batch")
      fi
    done
    if [ ${#unconfigured[@]} -gt 0 ]; then
      echo "::error::release-push.sh $command: $(quote_all "${unconfigured[@]}") at HEAD: each holds no .changie.yaml to render its fragments with, so it is no package and a fragment under it would pass unread; name each package's directory, as .github/changelog-packages does" >&2
    fi
    if [ ${#refused[@]} -gt 0 ]; then
      joined=$(printf '%s; ' "${refused[@]}")
      echo "::error::release-push.sh $command: changie refuses a changelog fragment of this checkout, and the release that first ships it would fail its build job: ${joined%; }" >&2
    fi
    [ ${#unconfigured[@]} -eq 0 ] && [ ${#refused[@]} -eq 0 ] || exit 1
    ;;
  no-credential)
    status=0
    echo "git config entries matching credential|insteadof|sshcommand|extraheader (names only):"
    # --get-regexp exits 1 on no match, in or out of a repository (outside one
    # it still reads the global and system files); any other failure means the
    # configuration could not be read, which is not the clean case.
    rc=0
    matches=$(git config --show-origin --name-only --get-regexp 'credential|insteadof|sshcommand|extraheader') || rc=$?
    case $rc in
      0)
        printf '  %s\n' "${matches//$'\n'/$'\n  '}"
        echo "::error::git holds credential or SSH configuration"
        status=1
        ;;
      1) echo "  none" ;;
      *)
        echo "::error::git config --get-regexp exited $rc, so the git configuration could not be read"
        status=1
        ;;
    esac
    # shellcheck disable=SC2088 # the label of the listing, not a path
    echo "~/.ssh:"
    # The trailing slash follows a ~/.ssh that is a symlink to a directory; anything else at that
    # path (a file, a dangling link) is no runner's own and is refused like a key.
    if [ -d ~/.ssh/ ]; then
      ls -la ~/.ssh/
      # find's status is read: a listing it fails to make is no ~/.ssh
      # holding known_hosts alone.
      rc=0
      extra=$(find ~/.ssh/ -mindepth 1 ! -name known_hosts) || rc=$?
      if [ "$rc" != 0 ]; then
        echo "::error::find exited $rc listing ~/.ssh, so what it holds could not be read"
        status=1
      elif [ -n "$extra" ]; then
        echo "::error::~/.ssh holds entries other than known_hosts"
        status=1
      fi
    elif [ -e ~/.ssh ] || [ -L ~/.ssh ]; then
      ls -la ~/.ssh
      echo "::error::~/.ssh is not a directory"
      status=1
    else
      echo "  absent"
    fi
    for var in GIT_SSH_COMMAND SSH_AUTH_SOCK DEPLOY_KEY ACTIONS_ID_TOKEN_REQUEST_URL ACTIONS_ID_TOKEN_REQUEST_TOKEN; do
      if [ -n "${!var+x}" ]; then
        echo "$var: set"
        echo "::error::$var is set"
        status=1
      else
        echo "$var: unset"
      fi
    done
    if [ "$status" = 0 ]; then echo "no credential reachable"; fi
    exit "$status"
    ;;
  *)
    echo "::error::unknown release-push command: $command"
    exit 1
    ;;
esac

