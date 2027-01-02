# After a new pod: how to go on

1. Folders, each a clone with the branches of GitHub (`$TMPDIR/pc`, or any path):
   - `src`, the reads: `INFRA-10582/project-reads-build-4`, pushed to `legion/INFRA-10582.project-calls` too.
   - `wsrc`, the writes: `INFRA-10582/project-writes-build`.
   - `dsrc`, the callers: `INFRA-10582/project-callers-build-2`.
   Each is made with `git clone --shared --no-checkout /legion/repos/github.com/cybermonklabs/legion/.git <dir>`, then `git remote set-url origin https://github.com/cybermonklabs/legion`,
   `git sparse-checkout set .dispatch docs/testing packages/contracts/schemas packages/daemon packages/envoy tools`, a fetch of the branch, and a checkout of it.
2. `build/` is the folder `cluster/` of this branch, and `pr/` is its folder `pr/`. `chmod +x build/*.sh`, `: > build/empty.patch`.
3. The task's jj working copy: `legion working-copy --branch legion/INFRA-10582.project-calls`.
4. Runs on the cluster (context theorem-multikueue, namespace builds). For each: `mkdir -p runs/<name>; echo <job> > runs/<name>/jobname; ./result.sh <name>`.
   - `writes3`: job legion-rt-pzxdg, run 20270102T074153Z-d1fe6022ac7f-8d8f, the writes at d1fe6022ac, command `writes3.cmd`.
   - `reads11`: job legion-rt-8v47b, run 20270102T074403Z-48f8cfcc51c0-fbb8, `closes_test_shard_2` and `issues_test_shard_1`, `_2` at 48f8cfcc51. Its result goes to the architect, and the body of #22664 says that it goes to the issue.
   - If a job object is gone, its files stand at `gs://theorem-build-io-us-central1/results/legion/<run>/artifacts.tar.gz`.
5. Not sent: `d-8`, the callers at 3e1d7f3045 with `d7.cmd`. Send it when fewer than two of our jobs run.
