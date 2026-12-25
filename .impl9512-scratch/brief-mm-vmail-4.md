# Brief: block mm-vmail, split across three workers (INFRA-9512)

Read `/legion/scratch/tmp/impl9512/brief-common.md` first, then `brief-mm-vmail.md` (block, sources, controls), `brief-mm-vmail-2.md` (the remote route and the script) and `brief-mm-vmail-3.md`, then `report-mm-vmail.md` whole; its last section, "Where to resume (MmVmailC, after the control runs, ~10:40Z)", is the state. Your block: `blocks/mm-vmail.md`; its rows: `blocks/rows-mm-vmail.md`. The bar is spec v19, Verification v17 and copy rules v7.

## Who does what now
- **MmVmailC** keeps the rig (`markcheck/rig.go`, `scaled.go`, `catchup.go`, `catchupmain`, `remote-case.sh`) and case (1). Every other worker asks it for rig changes.
- **MmVmailD**: cases (3) and (4), file(s) `markcheck/marks_vmail3_live_test.go`, `marks_vmail4_live_test.go` (already written; you own them now). First (3)'s catch-up read: "no responders" on `envoy.catchup.v1.catchup.session.<sid>.<ctx>` though `StartCatchup` saw /readyz 200; the report's case (3) section lists the next checks (catch-up's answering identity and its subscriptions in SERVING, SESSION's import form, catch-up's own log in the give-up output). If the cause is in the rig (`catchup.go`, `catchupmain`, nativeaccounts rows of the rig), write the fix and send it to MmVmailC to apply, or, if MmVmailC agrees, apply it yourself in `catchup.go` alone. If it is in catch-up's or fan-out's production code, stop and write it up with evidence for your caller. Then (3) scaled and record, its controls (hide-gap, ttl-other, retire-absent exist; keep-position to write), then (4) scaled, record and its three controls.
- **MmVmailE**: cases (5), (5a), (5b), (6), (7), (8), (9), (10), each in its own file `markcheck/marks_vmail<case>_live_test.go`, with their controls. (8) is the listener case: the listener must be rendered into the rig (MmVmailC's; ask it where it stands, and agree who writes `StartListener` and the block's listener helpers; MmVowner's case (12) needs the same helpers).

## Working rules
- Run each remote run as a background job (`bash` with `async: true`), and do other work meanwhile; wait for each before your turn ends or list it in "Where to resume". At most 6 remote runs at a time per worker.
- Pod `go test`/`go vet` only through `/legion/scratch/tmp/impl9512/podgo.sh <command...>` (three shared slots; ten workers share the pod).
- Your remote commits go to `refs/heads/scratch/INFRA-9512-<yourname-lowercase>` from a worktree under `$TMPDIR` made from the latest snapshot on origin's `scratch/INFRA-9512-implementer` (ask your caller for its sha).
- Each top-level test stays well under main's 60 s case cap in its scaled form.
- Report: append your own section to `report-mm-vmail.md` ("MmVmailD" or "MmVmailE"), kept current, ending with "Where to resume (<name>)".
