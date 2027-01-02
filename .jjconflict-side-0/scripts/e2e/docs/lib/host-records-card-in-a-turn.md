# lib/host-records-card-in-a-turn.ts

`cardsInATurn` is `upgrade/card-in-a-turn` of the [relay proof](../host-records-relay.md): an upgrade repeats no card that today's release showed during a turn.

From 2.1.326 on, Claude Code stores what a plugin adds as an `attachment` row of the type `plugin_note`.
Before, it was a `user` row.
The base release writes no mark into its cards, so the upgraded host has to know them by the row alone.

It runs on a terminal of Claude Code 2.1.326 or later, and starts on the base release:

```sh
bash scripts/e2e/host-records-relay.sh --host claude --case upgrade --schedule card-in-a-turn \
  --claude-version 2.1.358 --base <main commit> --evidence-dir "$OUT"
```

1. Another session's message and a topic post come while the base release's agent is in a turn, and both are handled.

2. The host stops, and the build under test starts on the same session.

3. Each message comes again as a copy of the same delivery, and as a new message with the same event.

4. The host restarts, and both copies come once more.

Each message has to stand in the conversation once.
The schedule refuses a Claude Code that stores the two cards in another form, since it would then prove nothing of this one.

Control: a build whose reader knows no `plugin_note` shows each card a second time.
`cards-in-a-turn.jsonl` has the type of each row.
