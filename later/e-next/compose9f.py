# Right after a resume Claude Code can run no side question. The row keeps what the person is told, and goes on without one.
f = "host-records-claude-early-end.ts"
t = g(f)
t = one(t, '''    const ask = async (): Promise<string> => {
      const { id } = await relay.person(own.id, question, "btw");
      await until("the side question to reach the model", () =>
        model.requests.some(isAsked) ? true : undefined
      );
      return id;
    };
''', '''    const ask = async (): Promise<{ readonly id: string; readonly told: readonly string[] }> => {
      const { id } = await relay.person(own.id, question, "btw");
      const told = await until(
        "the side question to reach the model, or the person to be told that it did not",
        async () => {
          if (model.requests.some(isAsked)) return [];
          const { message } = await relay.messageThread(id);
          const words = [
            ...(message.deliveries as Json[]).flatMap(({ error }) => (error == null ? [] : [String(error)])),
            ...(await relay.repliesTo(id)),
          ];
          return words.length > 0 && !model.requests.some(isAsked) ? words : undefined;
        }
      );
      return { id, told };
    };
''')
t = one(t, '''    const questionId = askedInTheTurn ?? (await ask());
''', '''    const { id: questionId, told } = askedInTheTurn ?? (await ask());
    const runs = told.length === 0;
    if (!runs && !isAtItsStart)
      throw new Refusal(`The side question did not run, and the person was told: ${JSON.stringify(told)}`);
''')
t = one(t, '''    const isAnswered = (await relay.repliesTo(questionId)).length > 0;
''', '''    const isAnswered = runs && (await relay.repliesTo(questionId)).length > 0;
''')
t = one(t, '''      waiting,
      isAnswered,
    });
''', '''      waiting,
      isAnswered,
      told,
    });
''')
t = one(t, '''    if (answers === 0)
      throw new Refusal(
''', '''    if (runs && answers === 0)
      throw new Refusal(
''')
t = one(t, ''' * from its request, and the person presses Esc, so the cards wait for the person's next input.
 */
''', ''' * from its request, and the person presses Esc, so the cards wait for the person's next input. Where Claude Code can run no
 * side question before the conversation's first request, the row keeps what the person was told and goes on without one.
 */
''')
n9[LB + f] = t
