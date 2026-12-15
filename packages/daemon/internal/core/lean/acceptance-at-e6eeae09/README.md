# Refutations of the settle attestation rule at e6eeae0941b6

These modules import `Cores.Workflow.SettleAttest`, which exists at `origin/infra-6532/lc-wfproofs` `e6eeae0941b6` and not at the join head `5139013039e7`, so they sit outside `Cores/` and no `lake build` of this branch reads them.

To build them, check out `e6eeae0941b6`, copy `Settle/` to `packages/daemon/internal/core/lean/Cores/Acceptance/Settle/`, and run, from `packages/daemon/internal/core/lean`:

```sh
lake build Cores.Acceptance.Settle.Common Cores.Acceptance.Settle.DoneUnattested Cores.Acceptance.Settle.GateIdentity \
  Cores.Acceptance.Settle.MoveOnUnconstrained Cores.Acceptance.Settle.OneRound Cores.Acceptance.Settle.ReadNotAsked \
  Cores.Acceptance.Settle.Rejections Cores.Acceptance.Settle.RejoinKeepsOwed Cores.Acceptance.Settle.StayMoved
```

Each theorem prints `[propext, Classical.choice, Quot.sound]`.
`Common.lean` restates `settle_moves` and `settle_passes` over a given pass (`SettleMovesFor`, `SettlePassesFor`) and checks the registered proofs against both, so the restatements are the registered statements.
Every other module except `Rejections.lean` plants a wrong pass that satisfies both statements; `Rejections.lean` holds the planted passes the statements reject.
