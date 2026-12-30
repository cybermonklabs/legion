# ce-controls.py

Makes the runs that must fail: the product less one rule, on the same schedule that is green without the change.
C's controls are assembled on final C and not started. They need the corrected driver first. E and D wait for their final commits.

| Part | Controls | Positive runs it brings | State |
| --- | --- | --- | --- |
| `c` | 36, from 27 listed controls and the start limit | 1 | Every patch fits C `a284c746`. Assembled once, on driver `2db90ff5`, which a corrected one replaces |
| `e` | 25: the 19 listed, 2 for the cut-off turn, 2 for the start limit, 2 for lost mail | 0 | Needs final E, its driver and its proof patches |
| `d-cut-off` | 1, beside the 29 of `d-launch-controls.py` | 0 | Needs final D and a driver whose cut-off fixture exactly matches `later/`; both starters must reach the attributed lost-message state |
| `d-process-held` | 8, also beside the existing 29 | 0 | Three stopped-live controls, three after-step controls, and two no-finished-note recovery controls; needs final D, its proof patch and matching fixtures |
| `d-loss` | 1, also beside the existing 29 | 0 | Needs final D and its driver |

No control here has run. Nothing was pushed, built or tested.

## Start C

Do not start `ce-controls/c-a284c746-2db90ff5`: its driver is out of date. It shows the rows and counts, which stay the same.
A green run on `2db90ff5` does not count for the new controls either, because `positiveTree` changes with the driver.

```bash
cd /legion/scratch/tmp/tester/later
C=a284c746e1291d489bf8e5fdcd6be17253790366
V=<corrected driver, 40 characters>
P=ce-controls/patches-c-a284c746
O=ce-controls/c-a284c746-${V:0:8}
python3 ce-controls.py c $C $V ../sched-c-a284c746-file-plain/wf.yaml --patches $P --prepare-only    # then read $O/prepared.json

# Qualify. The first two are quick; the third checks the selections, the build and the types.
python3 -c 'import ast,sys; [ast.parse(open(f).read(), f) for f in sys.argv[1:]]' ce-controls.py cutoff-controls.py
python3 -c 'import yaml,sys; print(len(yaml.safe_load(open(sys.argv[1]))["jobs"]["relay"]["strategy"]["matrix"]["include"]))' $O/workflow.yaml    # 37
./driver.sh $C $O/matrix.txt $O/qualified.commit

python3 ce-controls.py c $C $V ../sched-c-a284c746-file-plain/wf.yaml --patches $P --start
```

`--start` prepares everything again and refuses if anything differs from `prepared.json`. That took almost five minutes here, so give the command 15.
It pushes one branch for each control and one for the workflow, together and without force.
It writes `launched.json` only after the push succeeded, and refuses a second start.

## Prepare E and D

```bash
S=/legion/scratch/tmp/infra8612.qSP3vY/dueproofs.qNx4q0
P=ce-controls/patches-e-<8 characters>; mkdir -p $P
cp $S/runs/controls-e/*.patch $P/
python3 $S/controls-parts.py <final E> $P claude      # writes again those that it knows
python3 cutoff-controls.py claude <final E> $P
python3 ce-controls.py e <final E> <driver> <wf.yaml> --patches $P --proof <Codex proof> --proof <Claude Code proof> --prepare-only

P=ce-controls/patches-d-<8 characters>
python3 $S/controls-parts.py <final D> $P codex       # d-loss uses only its loss-not-said
python3 cutoff-controls.py codex <final D> $P cut-off-mail-not-queued
python3 ce-controls.py d-cut-off <final D> <driver> <wf.yaml> --patches $P --prepare-only
python3 code-mode-controls-extra.py <final D> $P
python3 ce-controls.py d-process-held <final D> <driver> <wf.yaml> --patches $P --proof <Codex proof> --prepare-only
python3 ce-controls.py d-loss <final D> <driver> <wf.yaml> --patches $P --prepare-only
```

- **`<driver>`** is the commit that `driver.sh` made for that product. A driver of another product is refused.
- **`<wf.yaml>`** is any file that `sched.sh` rendered. Only its steps are used.
- **`--proof`** takes a file, or `@path` for a file of the product's own commit. The two old proof patches do not fit E `ca108716`, so E needs new ones. C takes `pi.patch` from its own commit.
- **A patch that does not fit** stops the whole preparation. No row is left out.

## When a control counts

All three must hold:

1. The run that `positive` names is green on the tree `positiveTree`. For controls with a proof patch, that is the product with the same proof patch.
2. The control's own `verdict` is `fail`.
3. `expected` finds the `reason`.

Both fields are in `evidence/<case>-<schedule>/verdicts.jsonl` of the artifact `tester-<label>`.
A job that is red proves nothing by itself: a failed build and a missed cut are red too.
`refused`, no verdict or another reason means unqualified. `pass` means that the schedule did not see the fault.

## Codex: a hook that still runs

`d-process-held` runs one mutation on the three code-mode cases. It makes `hasProcessEnded` say yes for every PID.
The positive must first show that the taken file stays with the stopped hook for several seconds.

The control counts only from `requireHeldAlone` or `stopAtTheTake`. Before either checks the message, the driver must record and require:

- the original PID and start time still name the hook, whose state is `T`;
- the take's own `finished/<id>.json` is absent.

Read phase `hook-stands-still-in-its-take` in `code-mode.jsonl`. It must have `state: "T"` and `finished: null`.
A failure from `shownOnce`, after the hook ended, does not count. The expected pattern checks both the text and the function that raised it.

I expect all three controls to fail soon after the take, before the second tool, turn end or Escape. They show that the common check sees a message leave a live hook. They do not prove those later steps separately.

## C: what runs where

The controls come from the three closed lists and from the census `c-driver-proof-notes.md`, lines 182 and 194 to 219.
`prepared.json` names every list and wording of each control under `listed`.
The census has 8 controls that the lists lack. The lists have one that the census lacks, `pi-kill-answer-first`; it stays.
`fit-c.sh` alone is not enough for C. It does not write `line-cuts-the-turn`, `line-starts-a-turn`, `line-said-twice`, `loss-not-said` and `command-start-limit`. All five are in `patches-c-a284c746` and fit.

- **Both stores, 7 controls:** `pi-cut-command-no-mark`, `pi-no-result-kept`, `pi-notice-at-each-try`, `pi-notice-for-an-outage`, `pi-kill-rows-not-read`, `pi-kill-answer-first`, `pi-retry-killed-takes-the-first-line`. The first four were asked for on both. The other three depend on how a row is saved or read back.
- **Database only, 5 and `pi-start-limit-store`:** the schedule itself stops the database, kills in its save, or fixes that store.
- **Local files only, 15 and `pi-start-limit-restart`:** the removed rule is a notice, a line, a follow or an index above the store. Five notes on these:
  - `pi-sign-in-untold` brings its own green run, because no list has `handled/answer-behind-a-proxy`.
  - `pi-loss-not-said` takes the listener `2241f3a0` from the expiry row of the plain list.
  - `pi-cannot-tell-nothing-remembered` has the same mutation as `pi-stall-nothing-remembered`, which covers the database.
  - `pi-records-told-twice` has its green run on local files only.
  - `new-late-stop-unanswered` uses the database for the late Stop in any case, because its schedule fixes that.

## Read these before you count them

- **`pi-answers-before-the-save` and `pi-killed-answers-before-the-save`:** on `9b57364a` both schedules failed without any mutation, with exactly the text that these controls expect. They say nothing until their positive is green.
- **`pi-kill-answer-first`:** it passed in an older run, so the schedule did not see the fault. If it passes again, that is a finding, not a control to drop.
- **`pi-left-follows-come-back`:** its list also accepts "durable effect repeated (1, expected 0)", which does not name a follow. Read the evidence.
- **`pi-gap-not-told`:** I narrowed the wording to `the notice of missing mail (head`. The listed wording would also accept a failure of the base release, which the mutation does not touch.
- **`pi-retry-killed-takes-the-first-line`:** the lists have two wordings, and either counts. The last real failures had "A card shows the attempt that already stands".
- **`pi-record-before-notice`:** one list has it without the proof patch. It runs with it, because the schedule cannot hold its step without it.
- **`cc358-kill-rows-not-read`:** it is diagnostic. For the cut-off turn, both versions of Claude Code decide.
- **The cut-off controls:** `cutoff-controls.md` says what could keep them green.

## Not here

- **An old Oh My Pi host that still runs:** `HOST_RECORDS_OLD_HOST_RECLAIMS=1` on `outage/old-host-fence`. The proof is the fixture with two containers.
- **A fork on Oh My Pi:** its fixture brings its own control.
- **The periodic save of a receipt:** `final-receipts.sh` for `claude sql` with `--negative-control`.
- **Lost mail on the database (Oh My Pi):** `pi-loss-not-said` runs on local files only, although both lists have the schedule. The removed line writes the notice's words and reads no store.
