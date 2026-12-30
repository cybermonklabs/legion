## Released-host natural replaced-stream proof

Listener candidate `1b38c3b614afaa9832738fa0a266b6f8d59b2876` versus base `2241f3a06c071653350891e15129c422a19b8de5`; all three real pinned hosts use released plugin `442ad5d6019c02793e527c4b37e4e3efaafeb2f0`.

| Observed after the return, on each host | Base | Candidate |
| --- | --- | --- |
| Old topic T1: wire copies / conversation lines | 0 / 1 | 1 / 1 |
| New offline topic P: wire copies / conversation lines | 0 / 0 | 1 / 1 |
| New direct D1: wire copies / conversation lines | 1 / 1 | 1 / 1 |
| Earlier direct D0: conversation lines | 1 | 1 |
| Returning consumer starts at sequence | 3 | 1 |

[Candidate run 52495093882](https://github.com/cybermonklabs/legion/actions/runs/52495093882) and [base run 52495136067](https://github.com/cybermonklabs/legion/actions/runs/52495136067) both completed. The base's expected missing P was observed on Oh My Pi, Claude Code and Codex. The candidate fixes it without an additional visible repeat. Every actual copy was answered `received`, then `done`; full captured relay logs contain no `nak`. There are exactly two pre-kill deliveries plus one post-return delivery on base, and two plus three on the candidate. Uncollapsed copy arrays were checked, not only a set of message names.

Each real stream replacement changed a nonempty stream ID. The plugin retained its old-stream resume point and its handled ledger; the session's listener row still followed T and was not stopped; no session consumer existed just before return. Each host showed exactly one `stream recreated` notice: `Envoy's notification stream was recreated, so messages published to this session before that may be lost.` None showed a separate `messages may be missing` notice.

Immutable driver `ab10d26d` passed selector, bundle and strict driver-type qualification. Wrapper commits `1e0b8632` and `3446fe16` change no Envoy or daemon source relative to candidate `1b38c3b6`; each workflow built listener and Legion from its explicit candidate/base commit. Listener binary hashes differ between arms and match across all three hosts within each arm. All three plugin-base pins are recorded as `442ad5d6`.

Independent reader checked both complete captured arms, per-message copy multiplicity, ACKs, stream headers and consumer start positions. The missing P on base follows from its consumer starting at sequence 3, after P's sequence 2, not only a short quiet wait.

Scope: natural replaced stream, synthetic agent direct/topic messages, released plugins. D0 was not republished, so this is not broader direct-message deduplication proof. Synthetic resume-only loss and actual missing-replay-file variants remain separate runs and are not passed by this result. Extra T1 wire delivery is expected and hidden by the host's existing ledger; there is no additional conversation effect.
