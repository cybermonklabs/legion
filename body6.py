import os
d=os.environ["TMPDIR"]+"/ow/"
t=open(d+"body-out.v5.md",encoding="utf8").read()
def r(a,b):
    global t
    assert t.count(a)==1,(a[:80],t.count(a)); t=t.replace(a,b)
r("The refusal that `dispatch ask` gives for a repeated ask, new since #17374, says \"ask\" too.","The refusal that `dispatch ask` gives for a repeated ask, new since #17374, says \"ask\" too. The API reference and its page of problem types use these words, and name a field, a code or a stored value as it is.")
r("This is new to read since `ef28347cfafe`:\n","""This is new to read since `f43f2ab57415`:

- **The join at `81aa4dd5281e`** (direct conversations became Comments, #11493; #21794 and #15419): `main`'s behaviour and form, with our words. Solved by hand: `dispatch/agents.md`, `dispatch/inbox-and-asks.md` and `legion/concepts.md` of the docs; `dispatch_ask.ts`, `dispatch_comment.ts` and `dispatch_read.ts` of `packages/contracts`; `dispatch-commands/conversation.ts` of the command; `message_delivery.go`, `conversation_nodes.go`, `move_post.go` and four files of `testdata/v1-member-bytes`; and in the web app `send-status.ts`, `use-session-switch.ts`, `CommentDeliveryList.tsx`, `ConversationTab.tsx`, `delivery.ts`, `ComposeDialog.tsx`, `page-words.ts`, `event-description.ts` and `DocumentList.tsx` with their tests. Nothing of the retired message path came back.
- **Four later joins**, at `ed1e51c4ebf4`, `e79a98642b4a`, `6f460253a42b` and `0e4f9c2a9532`: solved by hand in two tests. `worker_wait_stop_test.go` is `main`'s with our sentence "Every issue that yours needed", and `dispatch-v2.test.ts` of `packages/pi-legion` is `main`'s.
- **The join at `50aa0c3a908c`** (#22543, the rules for checks and short specs): nine texts solved by hand, each with `main`'s new rules in our words. They are the role prompts `architect.md`, `common.md`, `planner.md`, `reviewer.md` and `tester.md`, and `SKILL.md`, `approved-specs.md`, `conversation-tree-commands.md` and `conversation-tree.md` of `skills/dispatch-writing-specs`. Two sentences of its `anti-patterns.md` say "statement" too. It brings #22683, which `//:release_paths_test` needed.
- **F1 to F6 of the review:** each finding is answered in its thread with its commit.
- **F7, causes of a role:** Dispatch stores "no session took it" and "no session holds this role", and compares them. They keep their text. A reader gets "no agent …" from `deliveryCauseText` in TypeScript and from `Account.ReaderReason` in Go.
- **F8 to F11, refusals:** the server's messages and the description of each code say agent, ask, statement, accept and "needs". An address, a field, a code and a state name keep their text, in code marks where a sentence needs them.
- **F12 to F16:** the field names of `as-of`, the help of `dispatch read`, the saved list of answers, the two judges of the skill scenarios and the broker's video rig. `session-answers.ts` now finds an older list by drawing the saved items in the older words, and then prints today's. A test holds a deleted item, an old line that a person quotes, and a list at the size limit.
- **The API reference** is written from the server's descriptions, which changed in 60 route files and in the code list. No generated file is edited by hand.
- **The reports of a shell command** that a person sends from Dispatch say "the agent". Six replies keep "session", because the server knows the end of a command by their text.

This was new to read at `f43f2ab57415`, since `ef28347cfafe`:
""")
r("the sentence of a declined ask speaks of the ask,","the sentence of a declined ask says \"chose not to answer this ask\" and keeps \"Do not ask this question again\",")
r("`sessionAnswersList` in `session-answers.ts`","`session-answers.ts`")
r("the empty list of Threads under \"Waiting on you\" says \"No unread reply is waiting on you.\", since it holds unread replies alone.","on the new issue page, the empty list of Threads under \"Waiting on you\" says \"No unread reply is waiting on you.\", since it holds unread replies alone.")
r("`session-answers.ts` compares a saved list with a new one, so it reads the older line of a list that an older release saved as the new one. `session-answers-takes.test.ts` holds it: it fails without the repair.","`session-answers-takes.test.ts` holds that a list that an older release saved is still found.")
r("They take the older first line too, and print today's |","They find the older words too, and print today's |")
r("Checks: `dispatch results --issue INFRA-10508` at f43f2ab57415eb4872f73c0e868519b10805e119","Checks: `dispatch results --issue INFRA-10508` at "+open(d+"headnow").read().strip())
open(d+"body-out.md","w",encoding="utf8").write(t); print(len(t))
