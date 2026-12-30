# The Escape after the request went out, while the model has not said anything.
f = "host-records-claude-early-end.ts"
t = g(f)
t = one(t, '''/** The menu line that Claude Code marks as chosen.''', '''/** Where the newest prompt stands by Claude Code's own `last-prompt` row, beside the newest row of the conversation. */
function endsOf(raw: string): Json {
  const rows = jsonl(raw);
  return {
    lastPromptLeaf: rows.findLast(({ type }) => type === "last-prompt")?.leafUuid ?? null,
    newestRow: rows.findLast(({ type }) => type === "user" || type === "assistant")?.uuid ?? null,
  };
}

/**
 * A message starts a turn, its request goes to the model, and the person presses Esc before the model has said anything.
 * Then the person types on, or the process dies and the session comes back with no new prompt.
 */
async function endedBeforeAnyAnswer(
  scenarios: Scenarios,
  dir: string,
  from: Sender,
  next: "types-on" | "dies"
): Promise<void> {
  const { model } = scenarios;
  const host = scenarios.host(join(dir, `${next}-${from}`), true);
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const words = tag(`of-${from === "agent" ? "another-agent" : "a-person"}`);
  const stands = async (): Promise<number> =>
    inConversation(await host.stored("transcript"), host.id, words).length;
  model.holdSilently(words);
  try {
    const { messageId } = await send(scenarios, host, from, words);
    const request = await until("the request with the message", () =>
      model.requests.find((each) => reads(each, words))
    );
    await Bun.sleep(SETTLE_MS);
    const wasBusy = await isBusy(host);
    const doneBeforeTheEsc = doneAt(scenarios, host, words);
    await host.capture("the-model-is-silent");
    const since = model.requests.length;
    const isRead = (): boolean => model.requests.slice(since).some((each) => reads(each, words));
    const isQuoted = (): boolean =>
      model.requests
        .slice(since)
        .some((each) => isTurn(each) && JSON.stringify(each.input.messages).includes(words));
    await host.press("Escape");
    const didTheEscEndIt = await soon(async () => !(await isBusy(host)), SETTLE_MS);
    await Bun.sleep(SETTLE_MS);
    model.release(words);
    await host.capture("after-the-esc");
    const afterTheEsc = { stands: await stands(), ...endsOf(await host.stored("transcript")) };

    let read: string | undefined;
    let wasInComposer: boolean | undefined;
    let afterTheResume: Json | undefined;
    if (next === "types-on") {
      await Bun.sleep(QUIET_MS);
      if (isRead()) read = "by itself after the Esc";
      wasInComposer = await emptyComposer(host);
      const typed = await goOn(scenarios, host, "the-session-goes-on");
      if (read === undefined && (await soon(isRead, 30_000))) read = "in the next turn";
      await host.capture("went-on");
      refuseIfCarried(await host.stored("transcript"), host, words, typed);
      await restart(host);
    } else {
      await restart(host);
      await Bun.sleep(COMES_BY_ITSELF_MS);
      await host.capture("resumed");
      if (isRead()) read = "by itself after the resume";
      afterTheResume = { stands: await stands(), ...endsOf(await host.stored("transcript")) };
    }
    await goOn(scenarios, host, "after-the-restart");
    if (read === undefined && (await soon(isRead, 60_000))) read = "in a turn after the resume";
    await host.capture("restarted");
    const told = messageId === undefined ? [] : await toldOf(scenarios, messageId);
    const raw = await host.stored("transcript");
    const seen = {
      from,
      next,
      wasBusy,
      didTheEscEndIt,
      doneAfterMs: doneBeforeTheEsc === undefined ? null : doneBeforeTheEsc - request.at,
      afterTheEsc,
      wasInComposer,
      afterTheResume,
      read: read ?? "never",
      isQuoted: isQuoted(),
      told,
      rowsInTheFile: matching(raw, host.id, words).length,
      rowsInTheConversation: inConversation(raw, host.id, words).length,
    };
    record(join(host.dir, "ended-before-any-answer.jsonl"), { at: Date.now(), words, ...seen });
    if (!wasBusy || !didTheEscEndIt)
      throw new Refusal(
        `The Esc ended no turn whose model was silent: ${JSON.stringify(seen)}`
      );
    assert(
      read !== undefined || told.length > 0,
      `A message was lost and nobody was told: ${JSON.stringify(seen)}`
    );
    assert(
      seen.rowsInTheConversation <= MOST_ROWS,
      `The message shows ${seen.rowsInTheConversation} times: ${JSON.stringify(seen)}`
    );
  } finally {
    model.release(words);
  }
}

/** The menu line that Claude Code marks as chosen.''')
t = one(t, '''const FAILS_MS = 45_000;
''', '''const FAILS_MS = 45_000;
/** How long a resumed session without a prompt gets to bring a message by itself. */
const COMES_BY_ITSELF_MS = 30_000;
''')
t = t.rstrip("\n") + '''

export async function claudeEndedBeforeAnyAnswer(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await sideBySide(
    (["types-on", "dies"] as const).flatMap((next) =>
      SENDERS.map((from) => () => endedBeforeAnyAnswer(scenarios, dir, from, next))
    ),
    2
  );
}
'''
n9[LB + f] = t

f = "host-records-options.ts"
t = g(f)
t = one(t, '''  { case: "handled", name: "model-thinks-first", placement: ["local"] },
''', '''  { case: "handled", name: "model-thinks-first", placement: ["local"] },
  { case: "handled", name: "ended-before-any-answer", placement: ["local"] },
''')
n9[LB + f] = t

f = "host-records-scenarios.ts"
t = g(f)
t = one(t, '''      "model-thinks-first": claudeThinksFirst,
''', '''      "model-thinks-first": claudeThinksFirst,
      "ended-before-any-answer": claudeEndedBeforeAnyAnswer,
''')
t = one(t, '''  claudeCardsBesideASideQuestion,
  claudeEndedInTheCompaction,
''', '''  claudeCardsBesideASideQuestion,
  claudeEndedBeforeAnyAnswer,
  claudeEndedInTheCompaction,
''')
n9[LB + f] = t
