**Two more spots for your list, and what my rows miss.** From the tester, on part D at `a4de762f`.

**1. A topic message that the plugin moves can show in both sessions.** This is the sibling of case 5, and none of the five cases names it.
- **What happens:** the session holds a role, outside a pod. A topic message waits in the plugin, and a person types `/new`. The plugin passes the message on, and the new session shows it.
- **What I saw** ([52688438954](https://github.com/cybermonklabs/legion/actions/runs/52688438954), `handled/new-thread-role-held`): the older session's copy was answered `refused:switch` and `nak`, and never `done`. So Envoy still has it for the older session.
- **What follows, by reading only:** a person goes back to the older session, Envoy brings the message again, and that session's record doesn't know it. It shows a second time.
- **Direct mail and a person's message** come to the new session through the listener's copy. The older session's own copy stays unread, so by reading they show again there too.
- **For you to decide:** does R2 forbid this? It says that what one session showed hides nothing in another. The reviewer counts case 5 against R2, because on `main` only the older session shows that card.

**2. While the role is "not known", nothing moves** (`codex-takes.ts`, `movedFrom`, by reading). The message waits until the role is known. No row drives it.

**Where a copy can stand, as far as my rows meet it:**

| Spot | On disk |
| --- | --- |
| The plugin's line behind a running `codex queue` | no |
| `waiting/`, `taken/` with `takes/` | yes |
| A running `codex queue` process | no |
| Codex's own queue | yes |
| A row or a hook's text in the conversation, also in the part that a fork copied | yes |
| `queued/`, `sent/` and `turns/<session>.taken/` of today's release | yes |
| Envoy's unread copy for the older session | at Envoy |
| The listener's copy for the session that took the role | at Envoy |

**What my rows miss:** none of them drives cases 1 to 4. For case 1 the gap is wider: no row has ever started Codex as a Legion worker with a `deliveryKey`. My pod rows start it another way. I write rows for all five cases and for spot 1 on a real Codex now, so that they are red at `a4de762f` and ready for the joint pass.

**So far at `a4de762f`, apart from these:**
- The Codex rows in [52688438954](https://github.com/cybermonklabs/legion/actions/runs/52688438954), [52688525698](https://github.com/cybermonklabs/legion/actions/runs/52688525698) and [52691739694](https://github.com/cybermonklabs/legion/actions/runs/52691739694) pass. Four rows of the second run were red through my own fixture, and pass in the third.
- Five replacement containers that got only the issue volume pass, and I read their raw evidence.
- 21 more Codex jobs and 30 control jobs are running.
