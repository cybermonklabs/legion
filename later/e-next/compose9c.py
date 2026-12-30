# The independent reader's repairs of the early-end rows and of the count of one request.
f = "host-records-claude-early-end.ts"
t = g(f)
t = one(t, '''const holds = (request: Json, words: string): boolean =>
  isTurn(request) && JSON.stringify(request.input.messages).includes(words);
''', '''/** A person's handled messages, which the plugin quotes after a resume and a compaction. The agent may not act on them. */
const REMINDER = /\\[Dispatch: what people wrote to this session.*?<\\/system-reminder>/gs;
const holds = (request: Json, words: string): boolean =>
  isTurn(request) &&
  JSON.stringify(request.input.messages).replaceAll(REMINDER, "").includes(words);
''')
t = one(t, '''const SETTLE_MS = 3_000;
''', '''const SETTLE_MS = 3_000;
/** The request reaches the stand-in in one process, and the answer reaches the relay from another. */
const SAME_MOMENT_MS = 1_000;
''')
t = one(t, '''    await host.press("Escape");
    await Bun.sleep(SETTLE_MS);
    const didTheEscEndIt = !(await isBusy(host));
    model.release(held);
''', '''    await host.press("Escape");
    const didTheEscEndIt = await soon(async () => !(await isBusy(host)), SETTLE_MS);
    await Bun.sleep(SETTLE_MS);
    model.release(held);
''')
t = one(t, '''    const raw = await host.stored("transcript");
    const seen = {
      from,
      window,
''', '''    const raw = await host.stored("transcript");
    const readAt: number | undefined = model.requests.find((each) => reads(each, words))?.at;
    const doneAt: number | undefined = relay.deliveries
      .filter(({ session, data }) => session === host.id && data.includes(words))
      .flatMap((copy) => relay.answers(copy))
      .filter(({ data }) => data === "done")
      .map(({ at }): number => at)
      .sort((a, b) => a - b)[0];
    const seen = {
      from,
      window,
      readAt,
      doneAt,
''')
t = one(t, '''      !wasDone && (told.length > 0 || !wasDoneAfter || read === "before the next prompt"),
''', '''      !wasDone &&
        (told.length > 0 ||
          doneAt === undefined ||
          (readAt !== undefined && readAt <= doneAt + SAME_MOMENT_MS)),
''')
t = one(t, '''  await host.capture("rewind-chosen");
  if (!isFound) throw new Refusal("Claude Code offers no way back to before this message");
''', '''  if (!isFound) {
    // The list can leave the message out. The newest prompt in it then stands before the message, or is the message.
    await host.capture("rewind-not-named");
    await host.press("Escape");
    await Bun.sleep(SETTLE_MS);
    await host.prompt("/rewind");
    await orRefuse("Claude Code opened no second list of prompts to go back to", async () =>
      (await host.file("output")).includes("(current)")
    );
    await host.press("Up");
    await Bun.sleep(500);
  }
  await host.capture("rewind-chosen");
''')
t = one(t, '''      `Cards did not come back in their own conversation: ${JSON.stringify(seen)}`
    );
''', '''      `Cards did not come back in their own conversation: ${JSON.stringify(seen)}`
    );
    if (answers === 0)
      throw new Refusal(
        "The side question got no answer after the switch, so it did not keep the first conversation's records open"
      );
''')
n9[LB + f] = t

f = "host-records-claude-retry-stop.ts"
t = g(f)
t = one(t, '''            !all.some((each) => each.isQuoted !== true && each.attempt === piece.attempt)
''', '''            !all.some(
              (each) =>
                each.isQuoted !== true &&
                (each.attempt === piece.attempt ||
                  (each.attempt === undefined && each.form === piece.form))
            )
''')
n9[LB + f] = t
