# Genuine Codex cut-off turn

Acceptance is the clarification dispatch://INFRA-8612/comment/cf9e622c-2388-43e8-8e03-329a9703dfd6 of dispatch://INFRA-8612/comment/18b663e7-1801-4c18-8312-6afc2b3d7433.

Two real Codex runs: an agent publication starts one turn, a person's message starts the other. The scripted model holds the real request before any output item. The opposite type of message arrives while the first waits. The fixture reads the saved rollout at the cut. A message with a saved line must appear in the literal first request after the next prompt; a message without a line may come in a later request of its own. Both must eventually have exactly one row, one completion and correctly ordered done. After a real kill/resume, fresh-stream-sequence replay and same-frame redelivery, each still has one row and remains in the active conversation.

The plain driver calls `codexCutOffTurn` through the composed registration.
It uses no product seam, tool call or code mode.
Setup is refused if the second message has already reached the model, the held turn produced output, the cut lacks its matching abort, the composer cannot be emptied or the first post-cut request is not the typed prompt.
The saved starter and pending second message are judged separately.
The four older mail-after-Escape rows remain separate.

The negative control must lose both pending messages without a queue attempt or queue process, while each saved starter survives.
It must leave the second message in the plugin's `queued/` directory.
The positive must pass first on the same tree and fixture.
No revised real-host result is claimed.
Claude Code `handled/cut-off-turn` runs once at the same D source, pinned 2.1.311, for shared-file compatibility; E's two versions decide E.
