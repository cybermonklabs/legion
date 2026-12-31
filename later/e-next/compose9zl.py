
f = "host-records-claude-early-end.ts"
t = one(g(f), """      typed: busy,
      more: () => ({
        lines: [...told("kept-line", ahead), ...told("line", ahead), ...told("line", words)].map(
          ({ at, kind, text }) => ({
            afterTheStopMs: at - stoppedAt,
            kind,
            of: text.includes(words) ? "the person" : "the other agent",
          })
        ),
      }),
      missed: () => undefined,
    });
""", """      typed: busy,
      more: () => ({
        lines: [...told("kept-line", ahead), ...told("line", ahead), ...told("line", words)].map(
          ({ at, kind, text }) => ({
            afterTheStopMs: at - stoppedAt,
            kind,
            of: text.includes(words) ? "the person" : "the other agent",
          })
        ),
        questionsAfterTheStopMs: questions.map(({ at }) => at - stoppedAt),
      }),
      missed: () =>
        questions.length === 0
          ? "Claude Code never came to write the card, so it did not wait behind the other line"
          : undefined,
    });
    assert.equal(
      told("line", words).length,
      0,
      "The line of the person's message was written after the Stop"
    );
""")
t = one(t, """    await Bun.sleep(QUIET_MS);
    await host.capture("the-first-line-is-through");
""", """    await Bun.sleep(QUIET_MS);
    await host.capture("the-first-line-is-through");
    const questions = jsonl(await host.file("events"))
      .slice(from)
      .filter(
        (event) =>
          event.operation === "before-write" && event.dispatchMessageId === sent.messageId
      );
""")
t = one(t, """ * The person's card is not written any more. The build tells when the host hands the card over.
""", """ * The person's card is not written any more. The build tells when the host hands the card over, and when Claude Code comes to
 * write it and asks whether it may.
""")
n9[LB + f] = t
