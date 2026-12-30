
f = "host-records-claude-early-end.ts"
t = g(f)
# 1: only rows that say the words to the agent; a note that Claude Code still holds back has no words yet
t = one(t, """          .filter(
            ({ type, uuid, isCompactSummary }) =>
              typeof uuid === "string" &&
              (type === "user" || type === "attachment") &&
              isCompactSummary !== true
          )
          .filter((row) => JSON.stringify(row).replaceAll(REMINDER, "").includes(words))
          .map(({ uuid }) => uuid as string)
""", """          .filter(
            (row) =>
              rowText(row).includes(words) &&
              (eligible(row, host.id) || (from === "person" && quotesNotes(rowText(row))))
          )
          .map(({ uuid }) => uuid as string)
""")
t = one(t, """    // Every row that says the words to the agent, also a prompt of the plugin that quotes a note.
""", """    // Every row that says the words to the agent. For a person's message, also a prompt of the plugin that quotes it.
""")
# 2 and 3: no request holds the message two times
t = one(t, """/** Fails unless the message's text was saved as still owed""", """/** How many times the fullest of the requests holds the message itself, without the prompt that quotes an unread note. */
const mostInOneRequest = (requests: readonly Json[], words: string): number =>
  Math.max(
    0,
    ...requests.filter(isTurn).map(
      ({ input }) =>
        (input.messages as Json[])
          .flatMap(({ content }) =>
            typeof content === "string" ? [content] : content.map((part: Json) => text([part]))
          )
          .map((each) => each.replaceAll(REMINDER, "").replaceAll(ANSWERS, ""))
          .filter((each) => each.includes(words) && !quotesNotes(each)).length
    )
  );

/** Fails unless the message's text was saved as still owed""")
t = one(t, """      isInTheOldConversation,
      final,
    };
""", """      isInTheOldConversation,
      inTheOldConversation,
      mostInOneRequest: mostInOneRequest(model.requests, words),
      final,
    };
""")
t = one(t, """    let isInTheOldConversation = false;
""", """    let isInTheOldConversation = false;
    let inTheOldConversation: number | null = null;
""")
t = one(t, """      isInTheOldConversation =
        old.isInTheSameRequest &&""", """      inTheOldConversation = old.inTheConversation;
      isInTheOldConversation =
        old.isInTheSameRequest &&""")
t = one(t, """      `The message shows ${final.inTheConversation} times, and not once: ${JSON.stringify(seen)}`
    );
""", """      `The message shows ${final.inTheConversation} times, and not once: ${JSON.stringify(seen)}`
    );
    assert(
      seen.mostInOneRequest <= 1 && (inTheOldConversation ?? 0) <= 1,
      `One conversation shows the message more than once: ${JSON.stringify(seen)}`
    );
""")
# 5
t = one(t, """    if (!carries && from === "agent" && carrier !== "compaction" && beforeTheEnd.inTheConversation !== 1)
""", """    if (!carries && from === "agent" && carrier !== "compaction" && beforeTheEnd.inTheFile === 0)
""")
t = one(t, """      writtenLater,
      isLostUntilARestart,
""", """      writtenLater,
      mostInOneRequest: mostInOneRequest(model.requests, words),
      isLostUntilARestart,
""")
t = one(t, """    assert(
      writtenAgain.length <= 1,
      `The message was written again ${writtenAgain.length} times: ${JSON.stringify(seen)}`
    );
""", """    assert(
      writtenAgain.length <= 1 && seen.mostInOneRequest <= 1,
      `The message was written again where it still stood: ${JSON.stringify(seen)}`
    );
""")
t = one(t, """import {
  hostRecords,
""", """import {
  eligible,
  hostRecords,
""")
t = one(t, """  matching,
  Refusal,
  record,
  sideBySide,
""", """  matching,
  quotesNotes,
  Refusal,
  record,
  rowText,
  sideBySide,
""")
n9[LB + f] = t
