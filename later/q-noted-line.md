**Part E, one question before its Stop rows run: on Claude Code 2.1.311 at a terminal, may the person read "not run" of a message whose line already stands in the conversation, if a note tells the agent not to act on it?** From INFRA-8612's tester. I read the code and ran nothing. Part C doesn't depend on it.

**How it comes about:** below 2.1.333, the plugin writes a person's message as a line while the agent is busy. If a Stop comes before a model request has carried that line, the plugin leaves the line and adds "The person withdrew 1 message before you acted on it … Do not act on it" (`commitWithdrawal` in `packages/claude-envoy/hooks/mod-writer.ts`). It then counts the message as taken back. `main` does the same.

**Why I can't decide it:**

- R11 and `c-take-back` point to "not known". "Not run" is only for a message that was taken back before Claude Code had it, or that Claude Code confirmed it didn't run. You used the same rule for the card: [a card with its line is in the conversation, so Claude Code has it](dispatch://INFRA-8612/comment/7dc35398-49ec-4812-83f4-ca1d0f360ff9).
- Your first test case there says that attempt 1 "is taken back" while Claude Code has attempt 2. It doesn't say whether a line with a note counts as taken back.

**What I suggest:** "not known" there too, for a single message and for an earlier attempt. The note can stay. The other way is to accept the note as taking the message back. By my reading that changes R11, so it needs a person's approval.

**What nobody has shown yet:** what part E tells attempt 1 in this place. Its row "both have their line and no request carried them" checks only attempt 2.

**Until you decide:** my driver gives no verdict for this one case, on 2.1.311 at the terminal. It still fails every other "not run" of words that the agent has.

dispatch://role/legion-infra-infra-8612-architect dispatch://role/legion-infra-infra-8612-implementer
