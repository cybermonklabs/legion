# The after-code key matrix at 8443166b: the result

Both runs ran at `8443166bacb002abb3f6103cb5410c693c9e14f0` (pull request #9463's head) in `builds-linux`, class `build-long-ondemand`, with `--browser`, one pod each. `probe/` is the bundle they ran, unpacked: `keys.tar.gz`, SHA-256 `560cbbb62b46a282dee6602e8b02944bce1b887b5bcf40a8a93d35bbcebc17a5` (`inputs.txt` gives its object and generation). `probe/report.md` describes every cell and the changes since the first run.

| Run | Mode | Passed | Failed | Archive (`gs://theorem-build-io/out/legion/<run>/artifacts.tar.gz`) |
| --- | --- | --- | --- | --- |
| `20261214T085511Z-8443166bacb0-b9df` | candidate | 726 | 0 | generation `1797241676034343`, SHA-256 `17a3c06fb3666caa1c966239e4752042d095a10330a538fbb5d50d871a27b799` |
| `20261214T085511Z-8443166bacb0-c443` | old-rule control | 718 | 8 | generation `1797241712880145`, SHA-256 `653471851052e6a011b1b2256bcc2cc3e2a9eb33fb406cb46e089dd81376f667` |

No test was skipped or flaky. The candidate's run command exited 0, the control's 1. `old-rule-mutation.json` is the control's change: only the interruption exception of micromark pull request 273 is removed from micromark 4.0.2's `lib/initialize/document.js` and `dev/lib/initialize/document.js`; the UI, the probe and every other patch are unchanged.

`comparison.txt` is `python3 compare-runs.py <candidate report> <control report>`:

- **Negative control.** The 8 tests the control fails are `K-tab-code` Tab in all 8 textarea boxes, and nothing else. Each passes at the candidate. So restoring the old rule breaks the class's key, and the probe sees it.
- **Every other test passes in both runs**, including all 96 words-led variants and every fenced-code control.
- **Known defects, recorded the same way in both runs.** A known-defect cell passes only when the stored result has the defect's exact shape.
  - Trim of opening indented code in the ask answer, issue message and agent live composer: 66 tests. LINUX-3897 fixes it.
  - The decline note's trim, INFRA-1282's recorded rule: 22 tests.
  - One Undo after a first Enter or Backspace emptying the priority description: 44 tests. LINUX-3897 fixes it.
  - Enter in a checked task making the new item checked: 3 tests (each of its two variants records it). LINUX-2760's #8311 fixes it.

## Changes from the second run (`../keys-full2-8443166b/`)

The probe changed in one line of `storable()`: a task item whose first paragraph is empty is expected as a plain item, as the writer stores it (`sublistOnMarkerLineSchema` in proof-editor's `empty-list-paragraph.ts`). Children are not changed, so the writer dropping an item's empty first paragraph would still fail. The cell citations now name LINUX-3897.

In both modes the same three tests changed, and no other test changed status or known-defect records:

| Test | Second run | Third run | Why |
| --- | --- | --- | --- |
| `after-code live document: T-empty-task-after-code: Enter` | failed at the indented variant's save | passed | The save holds the new empty item as a plain item, which the probe now expects; the fenced variant now runs too. |
| `after-code live issue-page row: T-empty-task-after-code: Enter` | same | passed | same |
| `after-code live priority description: T-empty-task-after-code: Enter` | same | passed | same |

Their known-defect records doubled (2 to 4, and 4 to 8 for the priority description, which also records its Undo defect) because the fenced variant, which never ran in the second run, records the same defects.

In each of the three, the indented and the fenced variant stored the same reading, which the cell asserts: `["doc",[["bullet",[["item",null,[["p","a"],["code","code"],["bullet",[["item",null,[["p",""]]],["item",true,[["p","b"]]]]]]]]]]]`. The new empty item is a plain item and `b` keeps its checked box.
