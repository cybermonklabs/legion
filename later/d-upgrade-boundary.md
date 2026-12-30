# The four Claude Code upgrade schedules, cut at the upgrade

Four schedules start a session on one build and then upgrade it: `upgrade/legacy-takeover`, `upgrade/return-and-back`, `upgrade/cut-command` and `upgrade/pasted-card`. Their first halves check ordinary Claude Code handling and the absence of Claude Code host records on exact D. Their second halves need E. These four first halves are not evidence of every old-plugin behavior that D may have to keep.

Observed runs and their narrow limits are recorded in `d-claude-efafa944-evidence.md` and `d-records-on-evidence-append.md`. No observation here passes a Verification check or proves E.

## Add it to the driver

The immutable driver overlay already contains the effects of `d-upgrade-boundary.py wire`; do not wire it twice.
`driver.sh` copies `host-records-upgrade-boundary.ts` with the other fixtures.
The standalone `wire` command is only for an older, unmodified driver and refuses any missing or repeated anchor.

## Commands

    python3 d-upgrade-boundary.py first --build FINAL_D --role d
    python3 d-upgrade-boundary.py first --build MAIN_SHA --role reference --rig DRIVER_RUNTIME_SHA
    python3 d-upgrade-boundary.py paired --d FINAL_D --e FINAL_E
    python3 d-upgrade-boundary.py read EVIDENCE_DIR... --d PACKED_BASE_SHA --tested REVIEWED_DRIVER_COMMIT [--rig DRIVER_RUNTIME_SHA] [--e FINAL_E]
    python3 d-upgrade-boundary.py read-control RECORDS_ON_EVIDENCE_DIR... --build RECORDS_ON_SHA --tested REVIEWED_DRIVER_COMMIT [--rig DRIVER_RUNTIME_SHA]

`first` and `paired` start nothing. Each writes a matrix and prints the `driver.sh` and `sched.sh` commands for it. The D, reference and paired matrices each have four rows: two schedules a row, on 2.1.311 and on 2.1.358. The records-on matrix has two rows, one `return-and-back` on each version.

`first` has two more roles, to check the driver itself:

- `reference`, on a commit of `main`, expects complete first halves. A red one there is no fault of D.
- `records-on`, on a build whose Claude Code keeps records (for example `ca10871684dcb8448c7228ff380c0e92161795f7`), expects `return-and-back` to fail with "The base release kept host records for Claude Code". First the fixture checks that the session started once on the packed base plugin, handled messages, showed each once and answered each `done` without `nak`. It then saves `setupComplete: true` before checking the records. A failure before that point is no control result.

`read` and `read-control` require each report's `testedCommit` to be an explicitly named, reviewed `--tested` commit; repeat that option for multiple inputs. Their parent must equal the named rig (the packed base by default). They check the first-half base and version, a nonzero SHA-256-shaped hash, `/stack/base/plugin`, generation 1 and each session's exact plugin entry point. The reviewed stack script must pack that directory from `HOST_RECORDS_BASE`; metadata alone does not independently rebuild or reproduce the package hash. The workflows did not preserve the package, so no independent package-hash comparison is claimed.

`read-control` additionally requires one `return-and-back` result per report, ordinary setup completed, nonempty actual record-file lists, the exact no-host-records assertion, an incomplete first half, no unrun schedule and clean stack exit on both versions. A refusal, another failure, missing metadata or a pass does not qualify. This controls only local `return-and-back` with one session and gives no D credit. It does not control row counts, acknowledgements or legacy-file naming. The main `reference` baseline is separate.

## Where each first half ends

| Schedule | On D before the end | The end |
| --- | --- | --- |
| `legacy-takeover` | Two follows; a card, a person's message, and a message under a forged Dispatch id | After D stops, before the driver edits D's files |
| `return-and-back` | One follow, a card and a person's message | Before the first `changeBuild("head")` |
| `cut-command` | One card | Before the first `changeBuild("head")` |
| `pasted-card` | Two cards in a second session; a person's post of each in the first session, one in a running turn and one while idle | After the driver reads D's file of turns, before it edits that file |

The later returns to D in `return-and-back` and `cut-command` need E's files, so they belong to the second half.

## What must hold at the end

Checked in this order, for each session:

1. The session started once, on the packed base plugin.
2. The first half handled at least one message. The conversation shows each message once, and the relay got `done` and no `nak` for it.
3. `first-half.json` records `setupComplete: true`.
4. No file under the session's directory has `envoy-host-records` in its name.
5. D's own files name each message: a card in the `ledger` of `replay-<session>.json`, a person's message as `<message id>#1` in `handled` of `turns/<session>.json`.

The schedule's own checks before the end stay as they were. In `pasted-card` they include that D's file names the row of the first post.

Point 5 matters in `legacy-takeover`: the driver later adds the person's message to D's file itself if D did not, so a whole run would not show that fault.

## Results

- `HOST_RECORDS_UPGRADE_HALF=first` ends each schedule at the end of its first half. The runner refuses any other value, and any other schedule with it.
- Such a run says `FIRST-HALF`, never `PASS`. Its report has the verdict `first-half`, `complete: false` and `onlyFirstHalf: true`, and each result has `secondHalf: "not run"`.
- `first-half.json` in the schedule's directory holds what was seen. It is written with `complete: false` and `setupComplete: false` before the checks. After ordinary handling passes it is saved with `setupComplete: true`; only after the no-records and own-file checks pass is it saved with `complete: true`. D's own files are beside it in `base-files/`.
- A schedule that ends well without a complete `first-half.json` fails.
- A whole run does the same checks at the same place and goes on. A red after a complete first half belongs to the second half. An incomplete first half remains red evidence for D, including in a paired run.

`read` succeeds only if all eight first halves have complete first-half-only evidence on the requested packed base. Each report's `testedCommit` must be explicitly reviewed and have exactly one parent equal to `--rig`, or to `--d` when no rig is supplied. A paired run never gives green first-half credit, even with an explicit rig; its second half may describe E. A failed first half is retained even if another run of that schedule is complete. A first-half run that fails in cleanup does not count as complete.

The reader refuses a missing `testedCommit`, `onlyFirstHalf` or supported Claude version. A missing or incomplete `first-half.json`, base-plugin path or SHA-256, setup marker, base/version match or half-mode match cannot count as complete. Name only the directories that should count.

The wiring guards the caller's `returned-and-back` capture with `host.active`. A first-half run has already captured and killed that host. A whole run still captures its active returned host.

## What this does not show

- No first half runs a person's command on D. `cut-command` sends its command only after the upgrade, and the command marks in `legacy-takeover` are the driver's own edits.
- For D, both versions decide. For E, 2.1.311 decides and 2.1.358 is diagnostic (`final-receipts.md`).
- These first halves do not kill D between taking a message and saving its note or record. The attempt-only message and command marks in `legacy-takeover` are written by the driver after this boundary. Whether D needs a separate real take-before-record case is an authority question outside this fixture repair.
- These first halves never restart D. Reading its files does not show that D honours them on redelivery.
- They save the observed follows but assert no follow list at this boundary and deliver no followed-topic message on D. Registration is checked when a follow is made; this is not follow-recovery evidence.
- They run no side question on D.
- Only the no-host-records rule has a negative control. The row, `done` and own-file naming rules have none here. Their expectations come from reading the legacy replay and turn-state sources, not from a control result.
- `d-extra.sh` refuses the exact withdrawn D products `dec5ec71`, `9b8f8ab8` and `d1d5492c` before it prepares or pushes a fixture. This does not reject descendants of those products or establish that a different product is final D.
