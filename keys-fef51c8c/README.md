# The after-code key matrix at fef51c8c

Both runs ran at `fef51c8cc8f10b9a2cae21fc85db24bc94d209fa` in `builds-linux`, class `build-long-ondemand`, with `--browser`, one pod each. This commit merges the base `legion/LINUX-3461` at `a5139bdd` into pull request #9463's branch. They used the same probe bundle as the third run at `8443166b` (`../keys-full3-8443166b/probe/`): `keys.tar.gz`, SHA-256 `560cbbb62b46a282dee6602e8b02944bce1b887b5bcf40a8a93d35bbcebc17a5`. `inputs.txt` gives the object and generation of the bundle and of `keys-run.sh`.

| Run | Mode | Passed | Failed | Archive (`gs://theorem-build-io/out/legion/<run>/artifacts.tar.gz`) |
| --- | --- | --- | --- | --- |
| `20261214T133728Z-fef51c8cc8f1-5a84` | candidate | 726 | 0 | generation `1797258306276263`, SHA-256 `3c3740d6505ce6b438312b25d2b61082407f4f907d08f79512396e0e63454e51` |
| `20261214T133728Z-fef51c8cc8f1-6b76` | old-rule control | 718 | 8 | generation `1797258231209773`, SHA-256 `ff7aeb1f6f24e2002271b12a0a6f3dacd3ab24fa162737637d11f59738a4c2f1` |

No test was skipped or flaky. The candidate's run command exited 0, the control's 1. `old-rule-mutation.json` is the control's change. It removes only the interruption exception of micromark pull request 273 from micromark 4.0.2's `lib/initialize/document.js` and `dev/lib/initialize/document.js`.

`comparison.txt` is `python3 compare-runs.py <candidate report> <control report>`:

- **Negative control.** The control fails only the 8 `K-tab-code` Tab tests, one in each textarea box, and the candidate passes each of them.
- **Every other test passes in both runs**, including all 96 words-led variants and every fenced-code control.
- **Known defects** are recorded per test exactly as at `8443166b`:
  - Trim of opening indented code: 66 tests, carried by LINUX-3897.
  - The decline note's trim, INFRA-1282's recorded rule: 22 tests.
  - One Undo after the priority description's first Enter or Backspace: 44 tests, carried by LINUX-3897.
  - Enter in a checked task: 3 tests, fixed by LINUX-2760's #8311.

## Against the third run at 8443166b

Every test has the same status and the same known-defect records in both modes as in `../keys-full3-8443166b/`. Pull request #9463's head is now `ede38108`, which adds to `fef51c8c` only `.github/go-legs/packages/envoy/internal/dispatch/pmdoc.yaml`, so this result also holds at `ede38108`.
