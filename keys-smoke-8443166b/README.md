# After-code key smoke at `8443166b`

This directory holds the first real-Chromium run of the after-indented-code key probe, at the pushed candidate `8443166bacb002abb3f6103cb5410c693c9e14f0`, on the repository's own e2e harness with the CI browser image.
It ran one row: `after-code textarea comment: K-tab-code: Tab`.
It is a smoke of the probe, not the `c-keys` result: the full matrix and the old-rule control are separate runs.

## The passing run

Run `20261214T055107Z-8443166bacb0-95d6`, Job `legion-rt-wnh6v` in `builds-linux`, one pod attempt.
The archive is `gs://theorem-build-io/out/legion/20261214T055107Z-8443166bacb0-95d6/artifacts.tar.gz`, generation `1797227927473638`, SHA-256 `a0a12c5f9fe92d218b50fac8e7b48cf86f164e8c04b7e698ea0cbfb9460f27e3`, copied here as `artifacts.tar.gz`, with the pod's log as `pod.log`.
Its inputs are in `inputs.txt`: the probe bundle `keys.tar.gz` (SHA-256 `ce19542a23b086df9728bb2fc63839e0c21e6573aa9952564e43e54bca502922`) and the job script `keys-smoke.sh`.

- Four wrong invocations of `run.sh` (a wrong mode, no mode, extra arguments, an empty grep) each exited 64 before they made any directory.
- The filtered row exited 0. Playwright's report counts 1 expected, 0 unexpected, 0 skipped, 0 flaky.
- Its `pair.json` holds the stored text after the real Tab key, read by the built browser, Go's served tree and the ask-block readers: a bullet item holding `a`, the code block `code`, and a nested bullet with one empty item. The indented and fenced variants give the same reading.
- The build this run tested is `8443166b`: `build-inputs.json` names it as both `head` and `candidate`. The `candidate` field in `pair.json`'s `provenance` (`9828ae9e`) is the commit the probe's inputs were written for, not the build. The probe now names that field `inputsWrittenFor`.

The runner that followed this Job was stopped when this session's process restarted, after the pod had written `llvm ready`.
The Job stayed on the manager, ran to its end, and stored its log and archive; the session then read them and deleted the Job.
`keys-smoke.client.log` is the stopped runner's partial log.

## The attempt before it

Run `20261214T054255Z-8443166bacb0-53af` (in `attempt-1/`) passed the same four refusals, built the application, and then stopped in the probe's own `record-build.cjs`: it resolved `micromark` from `packages/proof-editor/package.json`, which does not depend on it directly, and Bun's isolated install links a package's dependencies beside that package alone.
No test ran.
`record-build.cjs` and `restore-old-rule.cjs` now resolve it through `remark-parse` and `mdast-util-from-markdown`.
