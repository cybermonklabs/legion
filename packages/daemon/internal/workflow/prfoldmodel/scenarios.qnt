// Rows 0-3 offer all enabled events of their lane. Every other row is an input sequence those
// unrestricted rows can take too. The entry gives the unrestricted rows at least half its samples.
module prfold_scenarios {
  pure val APPROVED = [("settle", 0), ("gh-state", 0), ("merge-read", 0), ("submit", 0), ("complete", 0)]
  pure val SCRIPTS = [
    ("fold", []), ("review", []), ("gate", []), ("admit", []),
    // 4: INFRA-6661, with the push last.
    ("fold", [("sync", 0), ("settle", 0), ("settle", 1), ("settle", 0), ("push", 0)]),
    // 5: a reopen naming no head, after a push naming no head.
    ("fold", [("push", 0), ("sync", 0), ("settle", 0), ("push", 3), ("reopen", 0)]),
    // 6: a settlement arriving before its head, without redelivery.
    ("fold", [("settle", 0), ("push", 0), ("sync", 0)]),
    // 7: webhook movement between the follow's record read and each apply.
    ("fold", [("follow-begin", 0), ("sync", 75), ("follow-push", 0), ("follow-sync", 0)]),
    // 8: a read at h2, then a move to h3; older/other-head/zero-time reads.
    ("fold", [("push", 0), ("sync", 1), ("read", 0), ("read", 1), ("read", 2), ("push", 1), ("sync", 2)]),
    // 9: one permanently absent push; 32 reopens push the waiting head past its 32-step bound.
    ("fold", range(0, 32).foldl([("sync", 0)], (acc, i) => acc.append(("reopen", 0)))),
    // 10-12: completion's missing webhook; newest decision; transport copies.
    ("review", APPROVED),
    ("review", [("submit", 0), ("tick", 0), ("submit", 1), ("complete", 0)]),
    ("review", [("submit", 0), ("deliver", 0), ("pass", 0), ("deliver", 0)]),
    // 13-17: refused candidates, read failure, late changes, bounded reread, lingering refusal.
    ("review", [("submit", 3), ("submit", 4), ("complete", 0)]),
    ("review", [("read-fails", 0), ("complete", 0)]),
    ("review", [("submit", 1), ("tick", 0), ("read-fails", 0), ("complete", 0), ("deliver", 1)]),
    ("review", [("complete", 0), ("tick", 0), ("tick", 0), ("tick", 0), ("submit", 0), ("reread", 0)]),
    ("review", [("linger", 0), ("complete", 0)]),
    // 18-23: READY's read, ladder, forged input, per-login list, retro base push, issue branch.
    ("review", APPROVED.concat([("sign-off", 0), ("retro-done", 0), ("gh-merge", 0), ("ready", 0)])),
    ("review", [("complete", 0), ("gh-state", 0), ("ladder-read", 0)]),
    ("review", [("deliver", 0), ("merged-event", 0)]),
    ("review", [("submit", 0), ("tick", 0), ("submit", 1), ("submit", 2), ("pass", 0)]),
    ("review", APPROVED.concat([("sign-off", 0), ("base-push", 0), ("base-read", 0), ("tick", 0), ("base-read", 0)])),
    ("review", [("issue-branch-push", 0)]),
    // 24-31: approval/completion order, old round, limit reset, own move, merged undecided,
    // two unmergeable reads, later clean read, non-default merge.
    ("review", [("settle", 0), ("gh-state", 0), ("merge-read", 0), ("submit", 0), ("deliver", 0), ("complete", 0)]),
    ("review", [("submit", 0), ("readmit", 0), ("deliver", 0)]),
    ("review", [("rate-limit", 0), ("pass", 0), ("tick", 0), ("tick", 0), ("owed-read", 0)]),
    ("review", [("submit", 1), ("deliver", 1), ("complete", 0)]),
    ("review", [("gh-merge", 0), ("merged-event", 0), ("complete", 0)]),
    ("review", [("settle", 0), ("submit", 0), ("complete", 0), ("gh-state", 1), ("merge-read", 0), ("tick", 0), ("tick", 0), ("merge-read", 0)]),
    ("review", [("settle", 0), ("submit", 0), ("complete", 0), ("gh-state", 1), ("merge-read", 0), ("tick", 0), ("gh-state", 0), ("merge-read", 0)]),
    ("review", APPROVED.concat([("sign-off", 0), ("retro-done", 0), ("retarget", 1), ("gh-merge", 1), ("ready", 0), ("merged-event", 0)])),
    // 32-34: aggregate-only CI; CI-held merge ask settled red; two-hour release with no settlement.
    ("review", [("settle", 1)]),
    ("review", [("ci-start", 0), ("conflict-read", 0), ("settle", 2), ("merge-read", 0)]),
    ("review", [("ci-start", 0), ("conflict-read", 0), ("tick", 0), ("tick", 0), ("tick", 0)]),
    // 35-39: changes while waiting, off -> gated at same/new version, answer once,
    // an old answer after hand-back, a superseded changes task after approval.
    ("gate", [("register", 0), ("hand-back", 0), ("changes", 0)]),
    ("gate", [("register", 0), ("switch", 0), ("register", 0), ("register", 1)]),
    ("gate", [("switch", 0), ("register", 0), ("hand-back", 0), ("answer", 0), ("reconcile", 0), ("turn", 0), ("relaunch", 0), ("reconcile", 0)]),
    ("gate", [("register", 0), ("answer", 0), ("hand-back", 0), ("reconcile", 0)]),
    ("gate", [("register", 0), ("changes", 0), ("register", 1), ("approve", 0), ("turn", 0), ("replay-changes", 0)]),
    // 40-46: blockers loaded in either pass, wait changes/end, catch-up, parent edits, no-op,
    // retirement refused for a live member then committed before release.
    ("admit", [("child-held", 0), ("x-done", 0), ("y-done", 0)]),
    ("admit", [("tick", 0), ("tick", 0), ("tick", 0), ("x-done", 0), ("y-done", 0)]),
    ("admit", [("catch-up-begin", 0), ("catch-up-event", 0), ("catch-up-event", 0), ("catch-up-end", 0)]),
    ("admit", [("parent-cleared", 0), ("todo", 0)]),
    ("admit", [("parent-moved", 0), ("todo", 0)]),
    ("admit", [("fact-noop", 0)]),
    ("admit", [("admit-member", 0), ("close", 0), ("member-ends", 0), ("close", 0), ("release", 0)]),
    // 47: INFRA-6661 with the push first.
    ("fold", [("push", 0), ("sync", 0), ("settle", 0), ("settle", 1), ("settle", 0)]),
    // 48-53: every production history bound, not scaled-down substitutes.
    ("fold", range(4, 21).foldl([], (acc, i) => acc.append(("push", i)))),
    ("fold", range(0, 18).foldl([], (acc, i) => acc.append(("push", 0)))),
    ("fold", range(0, 18).foldl([("sync", 0)], (acc, i) => acc.append(("push", 0)))),
    ("fold", range(5, 38).foldl([], (acc, i) => acc.append(("sync", i)))),
    ("fold", range(1, 17).foldl([("settle", 3)], (acc, i) => acc.concat([("sync", i + 4), ("settle", i + 6)]))),
    ("fold", range(39, 72).foldl([("sync", 2)], (acc, i) => acc.append(("sync", i)))),
    // 54: retirement with no live member; the runtime observes the committed retired claim.
    ("admit", [("close", 0), ("release", 0)]),
    // 55-59: empty versus nil, mixed attempts, cancellation, status-only, equal-second status.
    ("fold", [("push", 0), ("sync", 0), ("settle", 24), ("settle", 24), ("settle", 25)]),
    ("fold", [("push", 0), ("sync", 0), ("settle", 26), ("settle", 27)]),
    ("fold", [("push", 0), ("sync", 0), ("settle", 26), ("settle", 27), ("settle", 28)]),
    ("fold", [("push", 0), ("sync", 0), ("settle", 28), ("settle", 29), ("settle", 28)]),
    ("fold", [("push", 0), ("sync", 0), ("settle", 28), ("settle", 29), ("settle", 30), ("settle", 31)]),
    // 60: a missing skipped synchronize arrives late at the run's starting second.
    ("fold", [("push", 0), ("push", 1), ("sync", 2), ("sync", 76)]),
    // 61: three tied skipped moves admit two orders; neither may close the waiting run.
    ("fold", [("push", 0), ("push", 2), ("push", 25), ("sync", 77),
      ("sync", 1), ("sync", 79), ("sync", 78), ("push", 26)]),
    // 62: a late synchronize without a run, followed by a duplicate arrival.
    ("fold", [("push", 0), ("sync", 1), ("sync", 76), ("sync", 1)]),
    // 63-64: two sessions of the same App share a login; a superseded-head review is not at head.
    ("review", [("submit", 0), ("tick", 0), ("submit", 3), ("pass", 0)]),
    ("review", [("submit", 0), ("push", 0), ("sync", 0), ("pass", 0)]),
    // 65: every move of the lifecycle is refused while lingering.
    ("review", [("linger", 0), ("complete", 0), ("readmit", 0)]),
    // 66: failed completion read is retried; repeating the completed entry is a no-op.
    ("review", [("read-fails", 0), ("complete", 0), ("complete", 0)]),
    // 67: same-version changes while the architect works, not only while it waits.
    ("gate", [("register", 0), ("changes", 0)]),
    // 68: a post-review conflict read never undoes accepting, retro or merging.
    ("review", APPROVED.concat([("sign-off", 0), ("gh-state", 1), ("base-push", 0), ("merge-read", 0)])),
    // 69: a version-write hand-back, taken through one turn, is not sent at the next launch.
    ("gate", [("register", 0), ("hand-back", 0), ("register", 1), ("version-hand-back", 0),
      ("reconcile", 0), ("turn", 0), ("relaunch", 0), ("reconcile", 0)]),
    // 70: a successful list read can leave the record unchanged and still owe refusal details.
    ("review", [("submit", 2), ("pass", 0), ("complete", 0)]),
    // 71: a changed wait after nine unchanged passes still logs exactly that change.
    ("admit", range(0, 9).foldl([], (acc, i) => acc.append(("tick", 0))).append(("x-done", 0)))
  ]
}
