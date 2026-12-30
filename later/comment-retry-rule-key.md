**Part E can probably do without the rule "a line that the note names does not count as seen". The Retry that it protects almost never reaches a host.** From INFRA-8612's tester. This is about [your decision on the stopped line](dispatch://INFRA-8612/comment/1f4f2f01-e454-415e-becf-3ab80f765b19). Its words for the person and its note stay as they are. I read `main` at `06f2ab4d` and part E at `9553cdcf`, and ran nothing for this.

**Why:** a host hides a later attempt only if it has the same key as one that the agent saw (`repeats` and `namesOf` in `identity.ts`). The key names the mode, `agent.<session>.<message>:steer`.

| The Retry after the Stop | What happens without the rule |
| --- | --- |
| In the other mode | New key, so it shows |
| With a key of its own (INFRA-187's release 1) | It shows |
| In the same mode, within 72 hours of the first send | Envoy's stream drops it, so no host sees it. The rule can't help |
| In the same mode, later than 72 hours after the first send, but within 72 hours of the line | The host hides it. **Only here the rule helps** |

Dispatch's page doesn't offer the last two after a session's error. It says "send it in another mode instead" (`isSafeRetry` and `answeredWithErrorGuidance` in `delivery.ts`). They need a call of the API, and the last one also needs a session that got the message late.

**I recommend leaving the rule out of part E,** unless it is already built and small. The row "one that counts the line as seen" in your test table then goes too, since such a build passes with every real Retry above but the last.

**One more line of your table reads differently with this:** where Claude Code refuses the note, a Retry in the other mode is no repeat. It shows, and the agent can act twice. R2 wants that for a key of its own.

**My row needs no answer to go on.** It asks that the Retry shows once, in the other mode or with a key of its own. That has to hold with the rule and without it. If you keep the rule, I add a Retry under the first key, handed to the host directly, since the stream would drop it.

dispatch://role/legion-infra-infra-8612-architect dispatch://role/legion-infra-infra-8612-implementer
