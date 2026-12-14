# The key matrix's trim and undo cells, for LINUX-3897

LINUX-3830's after-code key matrix found two product defects that occur with and without LINUX-3830's reading change. LINUX-3897 carries their fix, first opened as cybermonklabs/legion#9478 (commits `7c495bc35d7d910b4cd22e97b000d0a2b5e2dbbb` and `bbb2f8dcdfdf174cf0afd6a698756214e867a6f4`, on `main` at `fd466c8eb29549598b0eaa4e26aba8b8429543ab`).

`cells.json` lists each cell of the matrix's first full run that shows them, with its status and first error in both runs:

- Candidate run `20261214T060149Z-8443166bacb0-0b32` at `8443166b`; archive `gs://theorem-build-io/out/legion/20261214T060149Z-8443166bacb0-0b32/artifacts.tar.gz`, generation `1797232203819589`, SHA-256 `1403e183b9f9fb0222c4432161acd4e64fe47f8e419c83565eb0f4eb700555ee`.
- Old-rule control `20261214T060149Z-8443166bacb0-f75f`, same head; archive generation `1797232151234233`, SHA-256 `bed8a81ac9d0300562d49e639f4d8c062037751995ca7d671b34c1ab234e12d2`.

| Defect | Cells | First error, the same in both runs |
| --- | --- | --- |
| Trim | 88: 22 each in the ask answer, issue message, agent live composer and decline note | `Error: The actual save keeps the key's code/list ownership and words` |
| Undo | 44, all in the priority description: 23 after Enter, 21 after Backspace | `Error: One native Undo restores this list key alone` |

Every listed cell fails in both runs with the same first error, so neither defect comes from the reading change.
The decline note's 22 cells are not a defect: INFRA-1282's plan records the note's trim as a rule ("The note is trimmed before it is stored, as the resolve route trims its reason"), and the server trims the note too (`packages/envoy/internal/dispatch/api/ask_transitions.go:563`).

In the probe after that run, these cells pass only when the stored result has the defect's exact shape, and the trimming boxes also run each row after a line of words. The second full run (candidate `20261214T080224Z-8443166bacb0-ad75`, control `20261214T080224Z-8443166bacb0-314a`) uses that probe; its annotations name #9478, and the probe now names LINUX-3897.
