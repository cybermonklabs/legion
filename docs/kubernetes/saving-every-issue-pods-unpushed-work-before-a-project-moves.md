# Saving every issue pod's unpushed work before a project moves

`legion project save-workspaces` saves the commits that a project's issue pods hold and GitHub lacks, for every issue pod at once, run from an operator's shell before the project moves to another database or another release.
It is not [Carrying unpushed work out of an issue's pod](carrying-unpushed-work-out-of-an-issues-pod.md#carrying-unpushed-work-out-of-an-issues-pod) for every pod: it saves commits alone.
It lists each tracked file a role edited and committed nowhere, and saves none of them, and it neither saves nor lists a new file that jj has not snapshotted yet, which is in no commit and not in the copy's git index.
For a pod whose edits you want to keep, run [Carrying unpushed work out of an issue's pod](carrying-unpushed-work-out-of-an-issues-pod.md#carrying-unpushed-work-out-of-an-issues-pod) on it as well.
It reads each working copy the daemon gave an issue or one of its tasks, pushes the commits under its HEAD that no branch, tag or pull request head on GitHub holds to a branch of its own, up to jj's working-copy commit where the copy is a jj workspace whose snapshot holds an edit, and lists what it did not save.
A pull request's merge ref (`refs/pull/<n>/merge`) does not count: GitHub recomputes it, so a commit only that ref holds can vanish.

```sh
kubectl -n legion port-forward deploy/legion-<project>-daemon 13370:13370 &
legion project pause --reason 'the move to the new engine' --port 13370 --operator-token-file operator-token
legion state --port 13370 --operator-token-file operator-token   # its paused line must wait on no claim
legion project save-workspaces --work-dir ~/legion-cutover --port 13370 --operator-token-file operator-token
```

The command refuses a project that is not paused, and one whose pause still waits on a role to stop, and reads no pod then:
those agents can still change a working copy while it is read.
A pause that waits on no claim is all the daemon can say, though: a process the runtime could not stop, whose claim the daemon then suspended or failed, is in no list the state serves.
So the run checks twice more.
It lists each pod's disk again once it has read the pod, and reports a pod whose clones' `HEAD`, refs, stash reflog, worktree records, jj operation log, or working copies' `.git` or `.jj` changed meanwhile as not read, naming what changed.
Once every pod is read it reads the pause again, and its last line says whether the same pause still stands and waits on no claim.
Those checks show that git's records on each disk did not change while the run read them, and that the daemon started no role meanwhile;
they cannot show that a process nobody stopped left those records alone and edited a working file, or that nothing wrote after the run's last read.
It finds the daemon as `legion state` does, through `--port`, `--config` or `LEGION_DAEMON_URL`, and reads the pause from the state route with the operator's bearer, as every state read needs: `--operator-token-file`, or else the `operator_token_file` of the `legion.yaml` it reads.
`--kube-context` names the cluster's kubectl context, and kubectl's current context is the default.
`--date` names the date the branches carry, today's in UTC by default.

The commits of the issue's own working copy go to `legion/<KEY>.cutover-<YYYYMMDD>`, and a task's copy adds its own part: `legion/<KEY>.cutover-<YYYYMMDD>.<task>`.
`legion/<KEY>.cutover-<YYYYMMDD>` is also the branch of a task of that issue whose slug is `cutover-<YYYYMMDD>`, which a person can delete with its task, so the run neither moves nor counts on a branch of that name that it did not make.
Where origin has no such branch, the push creates it, and is refused where the branch appeared after the run fetched origin.
Where origin has one, the run takes it only where its tip is one that a run in the same `--work-dir` pushed, which the clone there records under `refs/legion-pushed/heads/`:
where that tip already holds the copy's commit, the run says so and moves nothing, and where the copy's commit descends from it, the run fast-forwards it.
Any other tip refuses that copy, one that already holds its commits included, and you push its commits by hand to a branch of another name.
Every push leases the tip the run read (`--force-with-lease`), so it creates the branch or fast-forwards it from that tip, and is never a force.
So a second run of the same day in the same `--work-dir` adds what the first did not have.
Commits that change a file under `.github/workflows/` and are not held by an origin branch or tag are listed and not pushed, because your own credential may push a workflow that the agents' App could not.
A pull request head alone does not establish that the base repository has accepted its workflow.

A working copy that is a jj workspace has a working-copy commit, which jj makes of the files it snapshotted.
The run finds it in jj's view under the workspace's name, which Legion takes from the copy's directory.
Where it holds an edit or a description, the run pushes it in the place of `HEAD`, with the commits under it, and a file that matches it counts as saved.
An unrelated git `HEAD` is compared with origin separately, and work the run cannot save is listed.
An empty working-copy commit with no description and no work above `HEAD` is not pushed.
jj makes a new working-copy commit at each snapshot, so a run after an agent edited the copy again finds the copy's branch at an earlier working-copy commit that the new one does not descend from, and refuses the copy.

A push goes only to the repository that the daemon's record of the pod's issue names (its `repo` in `legion state`), never to one the pod's disk names:
a role writes the directories of its pod's disk, and could plant a clone of any repository your credential may push to.
A clone of any other repository is neither fetched nor pushed.
The run reports it as not read, and lists each working copy's HEAD and each ref and jj head of it that no remote-tracking ref of that clone names, for you to read and push by hand.
Each push names its commit by id, after the leak guard (`internal/leakguard`) has cleared it, so what goes is what the guard read.
The run reads the issue pod's recorded checker manifest digest from the pod's annotation or, for a kept pod served a check later, its owning Sandbox's record.
It resolves a shared check on the operator's machine (`PUBLIC_LEAK_CHECK`, a `public-leak-check.sh` on `PATH`, or its pointer file), and holds it to that digest when one is recorded.
If the named checker cannot be resolved or its digest differs, the guard refuses the push with the reason.
If the pod records no checker digest, the report says so; the guard runs any shared check the operator's machine resolves without a digest comparison.
If the pod's template records no checker digest and the Sandbox's push record names another pod, the run withholds that pod's pushes because it cannot determine the pod's checker.
The guard also reads the private-name rules of the file `LEGION_PRIVATE_NAME_RULES_FILE` names or, where your environment names none, of the file the daemon's settings name (`private_name_rules_file`).
A rule file this machine cannot read refuses every push.
A copy whose commits the guard refuses is listed with the guard's report and not pushed.

Beside the working copies, the run compares with origin each commit that a ref of a clone or jj names:
the clone's own `HEAD`, every ref but `refs/remotes/*` and `refs/jj/*` (a branch, a tag, `refs/stash`, `refs/notes/*`, a ref of any other name), the older stashes in `refs/stash`'s reflog, each git worktree's own refs (`.git/worktrees/<id>/refs/`), and each head that jj shows as visible.
It reads jj's visible heads from the operation log and the view in the clone's `.jj/repo` (`op_heads` and `op_store`, as jj 0.46 writes them), not from `refs/jj/keep/*`, which also holds the commits jj hid.
Each of them whose commits origin lacks, which no saved working copy holds, and one of which has a description or a change is listed and not pushed, as `workspace.ReadAllWork` counts work before the daemon deletes a paused pod;
so an empty working-copy commit that jj made with no description is not listed, and one with a change that the run did not push with its copy, such as one of a workspace no git worktree names, is listed as the working copy of its workspace.
jj keeps visible the commits a role's fetch left behind when origin rewrote or deleted a branch, so the list can name other issues' rewritten commits too.
Where jj's view cannot be read, or the clone holds `refs/jj/*` and no `.jj`, the clone counts as not read.
So does a directory at `workspaces/<owner>/<repo>/<dir>` that holds a `.git` or a `.jj` and that no git worktree of a clone on the disk names, a working copy whose `.jj/repo` names another repository than its clone's, a clone whose origin could not be fetched, and each kept volume of the project ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)) that no running issue pod mounts, which the run finds by its `legion.dev/volume=kept` label.
A git worktree whose record names a directory outside the workspaces, such as the scratch checkout that a pod's pre-push check makes below `TMPDIR` and a kill can leave the record of, is no working copy:
nothing of it is pushed, its `HEAD` is compared with origin as a ref is, and its tracked files as a copy's are.

A tracked file is listed when it matches neither the commit the copy's HEAD names, nor, where the copy's own bookmark on origin is a child of that commit, the bookmark's commit, nor jj's working-copy commit of the copy once the run pushed it or found origin holding it: a file that matches either of the last two counts as saved, since origin holds it.
Each listed file has a status, as `git status` writes it where git has one:
`M` for its content or executable bit, `D` for a file that is gone, `T` for one that is no longer a file of its kind, `A` for a file the index holds and no tree does (one `git add`ed, or one jj's working-copy commit added, which jj marks intent-to-add), `U` for an unmerged path, and `?` with a reason for a path the run could not compare, such as a submodule, whose own working copy the run does not read, or a directory it could not read.
A working copy with a `?` path counts as not read.
A file whose bytes differ from its commit only in line endings is listed as `M`, even where git normalizes those line endings.
A file whose content is the Git LFS object its pointer names is clean.
A file under another clean filter is listed as `M`.

The run changes nothing on a pod's disk, and brings no credential into a pod.
In the pod it runs `sh`, `tar` and `python3 -I` alone, which read no git or jj configuration, so no program a role wrote into the clone's configuration runs ([Carrying unpushed work out of an issue's pod](carrying-unpushed-work-out-of-an-issues-pod.md#carrying-unpushed-work-out-of-an-issues-pod) says why that matters).
`python3` lists the disk and compares each working copy's files, opening every directory below the disk's root without following a link, and a listing that hits a link where the layout has a directory, or any read error, fails that pod rather than reading as a smaller disk.
Something that is no directory where the layout has one, such as a file where a clone's directory belongs, holds no clone or working copy and is passed over, and so is a ref, an index or a pointer that is no regular file.
Every git that reads the pod's raw objects runs in a container of the daemon's worker image with no network and no credential, which makes a bundle of what the pod holds and origin lacks.
The clone in `--work-dir` reads the bundle's header itself and stores the bundle's objects only through `git index-pack --strict`, which checks each object, and each object it names, on any git; a fetch of a bundle checks them only from git 2.46.
Of the pod's objects, git outside the container reads only those that check passed, and a malformed object refuses every working copy, ref and jj head whose commits that bundle was made to bring.
So the machine that runs it needs `kubectl` with an operator's context that may list the namespace's pods, Sandboxes and persistent volume claims and exec into the pods, `docker`, and a `git` whose credential may push the repositories the daemon's records of the issues name.

`--work-dir` holds one bare clone of each repository a pod's issue's record names, cloned from GitHub in its object format and fetched at the run's start, the record of each branch a run pushed, and the last bundle made of each pod; the archive of a pod's objects is deleted once its bundle is stored.
A later run reuses those clones, so it fetches and copies less; the directory holds the project's source and no credential, and you delete it when the move is done.
The command exits 1 when a pod, a clone, a working copy or a kept volume could not be read, a pod's disk changed while it was read, a commit origin lacks was not pushed or is held by a ref or a jj head the run did not save, or the pause did not hold until the last pod was read.
Its next-to-last line counts what it saved and what it could not, and its last line says whether the pause held.
