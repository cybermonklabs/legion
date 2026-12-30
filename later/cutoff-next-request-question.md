The [cut-off clarification](dispatch://INFRA-8612/comment/cf9e622c-2388-43e8-8e03-329a9703dfd6) settles the earlier next-request question.
A starter already saved by Codex must stand exactly once in the literal first request after the next prompt.
A second message without a saved line may arrive in its own later queued request.
Both must survive the cut and replay exactly once.

The older green `handled/turn-interrupted` evidence on D used mail arriving after Escape, so it is a different premise.
The revised fixture judges the saved starter and pending second message independently.
No revised real-host result is claimed.
