# The after-code key matrix's second full run at 8443166b

Both runs ran at `8443166bacb002abb3f6103cb5410c693c9e14f0` (pull request #9463's head) in `builds-linux`, class `build-long-ondemand`, with `--browser`. They used the inputs `inputs.txt` names: probe bundle `keys.tar.gz` (SHA-256 `e7530dc5fa59df39b3bf304f7ff29d1e5f9843dba241167785fdf07022ce9a88`) and `keys-run.sh` (SHA-256 `c8956d6e5babdc7ece47706a98936b33b7d139f69a0f298bdfb11cc238190a89`).

| Run | Mode | Passed | Failed | Archive (`gs://theorem-build-io/out/legion/<run>/artifacts.tar.gz`) |
| --- | --- | --- | --- | --- |
| `20261214T080224Z-8443166bacb0-ad75` | candidate | 723 | 3 | generation `1797238224442318`, SHA-256 `6c23f9322ec04d50375e21892fb3173ac8b96bd08422b5017313b66b3a98f1ac` |
| `20261214T080224Z-8443166bacb0-314a` | old-rule control | 715 | 11 | generation `1797238187179968`, SHA-256 `5ceacb624fd56f392f14c1be066a858b62cb5d28d331fa27fa9b48e1e75a897b` |

None was skipped or flaky. Each archive holds its run's `playwright-report.json`, `build-inputs.json`, `oracle-pin.json` and every test's attachments. `old-rule-mutation.json` is the control's: only the interruption exception of micromark pull request 273 is removed from `lib/initialize/document.js` and `dev/lib/initialize/document.js`.

`comparison.txt` is `python3 compare-runs.py <candidate report> <control report>`:

- The only tests whose result differs are `K-tab-code` Tab in all 8 textarea boxes: they pass at the candidate and fail under the old rule.
- The 3 tests that fail at the candidate also fail under the old rule with the same first error: `T-empty-task-after-code` Enter in the document, the priority description and the issue-page row. The new empty item comes out checked (#8311's defect, recorded), and the writer stores an empty task item as a plain item, while the probe compared the save with the checked box. The probe after this run reads such an item as the writer stores it (`../../keys/report.md` in the parent's scratch, "The second full run, and one more change").
- Cells that recorded a known defect, the same in both runs: trim in the ask answer, issue message and agent live composer, 66 tests (LINUX-3897 fixes it; the annotations of this run name #9478, whose commits LINUX-3897 carries); the decline note's recorded trim rule, 22 tests; one Undo emptying the priority description after a first Enter or Backspace, 44 tests (LINUX-3897); a checked task's Enter making the new item checked, 3 tests (LINUX-2760's #8311).
- All 96 words-led variants (`(after words)`) passed.

A later run with the fixed probe replaces this one as the matrix's result.
