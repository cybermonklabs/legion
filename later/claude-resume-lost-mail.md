## D efafa944: resuming the original Claude session acknowledges unseen topic mail

Observed in [run 52569188215](https://github.com/cybermonklabs/legion/actions/runs/52569188215), product `efafa944cb8d90c4b6383408c1a90fd0cd6e53ed`, tested commit `2ec7ad19020947f0575f6a9a3e7b2288d3d69d93`, on Claude Code 2.1.311 and 2.1.358.

### Reproduction

1. In original session A, follow topics X and B; unfollow X.
2. Fork in the same program to session F. F keeps B.
3. Publish a B-topic post while A is inactive. F shows it.
4. `/clear` F, then publish another B-topic post while A remains inactive.
5. `/resume F`, publish another B-topic post, and let F show it.
6. `/resume A`. Its real mailbox delivers those three B posts to A.

A answers each `received` and `done`, within milliseconds, but none appears in A's final transcript or saved replay ledger. Its consumer position advances past all three. A subsequent fresh B post does show, so the resumed session remains live.

| Version | Original A | Lost stream positions | Consumer position afterward | Raw relay evidence |
| --- | --- | --- | --- | --- |
| 2.1.311 | `7579d89d-a0d0-478e-89f9-8da0300c9c52` | 8, 13, 20 | 26 | `tester-claude-fork-topics-311/evidence/follows-clear-after-fork/relay.jsonl:74-82` |
| 2.1.358 | `f710de66-6c2b-4520-8ff8-c30803a5026d` | 8, 14, 20 | 27 | `tester-claude-fork-topics-358/evidence/follows-clear-after-fork/relay.jsonl:57-65` |

For each version, under `claude/follows/clear-after-fork/`, `programs.jsonl` identifies A, `final-transcript.jsonl` omits the exact markers, and `after-the-resume-replay.json` omits the event ids while recording the later consumer position. Exact ids, markers, times and answers are preserved in `claude-resume-lost-mail-evidence.json`. The raw run artifacts contain the full proof.

Spec47 R2 says another session's handled record hides nothing here. Verification42 `c-follows` requires every owed post to show once. A was not the session replaced by `/clear`, and remains resumable with its own B follow.

The fixture's current `clear-after-fork` result is a false green: `topicMail` checks only posts published in the current round, not the waiting B posts from earlier rounds. Its replacement is being repaired to assert these identities in A's own transcript. The old green counts for nobody.

[The architect read the same fault on main and places its repair in E](dispatch://INFRA-8612/comment/5bb49c88-ec6e-4ed0-9112-00930cd66a61).
Its source cause is the program-wide event-only `createDeliveryDedupe` guard before the session ledger, not the earlier inferred in-memory ledger reuse.
D deliberately leaves that Claude path unchanged, so this inherited fault is not a D regression.
E's session records bypass the guard; the repaired fixture must show each waiting post once on both versions, using this captured D loss as its control.
No test or product was rerun to confirm this already captured failure.
