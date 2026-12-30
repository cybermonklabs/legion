# The Escape row after an independent reader's findings, and the stand-in notes when a request is given up.
f = "host-records-model.ts"
t = g(f)
t = one(t, '''          const seen = { at, input };
''', '''          const seen: Json = { at, input };
          request.signal.addEventListener("abort", () => {
            seen.abortedAt = Date.now();
          });
''')
n9[LB + f] = t

f = "host-records-claude-early-end.ts"
t = g(f)
a = t.index("/** Where the newest prompt stands by Claude Code's own `last-prompt` row")
b = t.index("/** The menu line that Claude Code marks as chosen.")
t = t[:a] + '''/** What the transcript says of the message: whether it stands in the conversation, by the newest row and by Claude Code's own `last-prompt` row. */
function standingOf(raw: string, host: Host, words: string): Json {
  const rows = jsonl(raw);
  const byId = new Map(rows.map((row) => [row.uuid as string, row]));
  const last = rows.findLast(({ type }) => type === "last-prompt");
  const above: Json[] = [];
  let row = byId.get(last?.leafUuid);
  while (row !== undefined && !above.includes(row)) {
    above.push(row);
    row = byId.get(row.parentUuid);
  }
  const lastRowOfIt = rows.findLastIndex((each) => JSON.stringify(each).includes(words));
  return {
    inTheFile: matching(raw, host.id, words).length,
    inTheConversation: inConversation(raw, host.id, words).length,
    aboveTheLastPrompt: matching(above.map((each) => JSON.stringify(each)).join("\\n"), host.id, words)
      .length,
    isLastPromptNewer: last !== undefined && rows.lastIndexOf(last) > lastRowOfIt,
    lastPromptLeaf: last?.leafUuid ?? null,
    newestRow: rows.findLast(({ type }) => type === "user" || type === "assistant")?.uuid ?? null,
    lastRows: rows.slice(-6).map(({ type, subtype, uuid }) => ({ type, subtype, uuid })),
  };
}

/** Types on, and waits until the prompt stands in the transcript. */
async function typedOn(
  scenarios: Scenarios,
  host: Host,
  name: string,
  words: string
): Promise<Json> {
  const wasInComposer = unspaced(await host.file("output"))
    .split("\\u276f")
    .at(-1)!
    .includes(unspaced(words));
  await emptyComposer(host);
  const typed = await goOn(scenarios, host, name);
  await until(`${name} to stand in the transcript`, async () =>
    matching(await host.stored("transcript"), host.id, typed).length > 0 ? true : undefined
  );
  const raw = await host.stored("transcript");
  const request = scenarios.model.requests.find((each) => reads(each, typed));
  return {
    wasInComposer,
    didThePromptCarryIt: matching(raw, host.id, typed).some((row) =>
      JSON.stringify(row).includes(words)
    ),
    isInTheSameRequest: request !== undefined && reads(request, words),
    ...standingOf(raw, host, words),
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
  const { model, relay } = scenarios;
  const host = scenarios.host(join(dir, `${next}-${from}`), true);
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const words = tag(`of-${from === "agent" ? "another-agent" : "a-person"}`);
  const standing = async (): Promise<Json> =>
    standingOf(await host.stored("transcript"), host, words);
  model.holdSilently(words);
  try {
    const { messageId, delivery } = await send(scenarios, host, from, words);
    const request = await until("the request with the message", () =>
      model.requests.find((each) => reads(each, words))
    );
    await Bun.sleep(SETTLE_MS);
    await host.capture("the-model-is-silent");
    const beforeTheEsc = await standing();
    let since = model.requests.length;
    const firstRead = (): Json | undefined =>
      model.requests.slice(since).find((each) => reads(each, words));
    const isRead = (): boolean => firstRead() !== undefined;
    const escAt = Date.now();
    await host.press("Escape");
    const didTheEscEndIt = await soon(() => request.abortedAt !== undefined, SETTLE_MS);
    await Bun.sleep(SETTLE_MS);
    model.release(words);
    await host.capture("after-the-esc");
    const afterTheEsc = await standing();

    let read: string | undefined;
    let readAt: number | undefined;
    const readIs = (when: string): void => {
      if (read !== undefined || !isRead()) return;
      read = when;
      readAt = firstRead()?.at;
    };
    let typed: Json | undefined;
    let isLostUntilARestart = false;
    if (next === "types-on") {
      await Bun.sleep(QUIET_MS);
      readIs("by itself after the Esc");
      typed = await typedOn(scenarios, host, "the-session-goes-on", words);
      await soon(isRead, 120_000);
      readIs("in or after the next turn");
      await host.capture("went-on");
      isLostUntilARestart = read === undefined;
      await restart(host);
    } else {
      await host.kill();
      since = model.requests.length;
      await host.start(true, scenarios.rig.plugin, false);
      await Bun.sleep(COMES_BY_ITSELF_MS);
      readIs("by itself after the resume");
      await host.capture("resumed");
    }
    const afterTheResume = await standing();
    const after = await typedOn(scenarios, host, "after-the-restart", words);
    await soon(isRead, 120_000);
    readIs("in a turn after the resume");
    const told = messageId === undefined ? [] : await toldOf(scenarios, messageId);
    if (read !== undefined) await relay.done(await relay.redeliver(delivery));
    await Bun.sleep(QUIET_MS);
    await host.capture("restarted");
    const done = doneAt(scenarios, host, words);
    const seen = {
      from,
      next,
      didTheEscEndIt,
      doneAfterRequestMs: done === undefined ? null : done - request.at,
      doneAfterTheEscMs: done === undefined ? null : done - escAt,
      read: read ?? "never",
      readAfterTheEscMs: readAt === undefined ? null : readAt - escAt,
      isLostUntilARestart,
      told,
      isInAnyLaterRequest: model.requests
        .slice(since)
        .some((each) => isTurn(each) && JSON.stringify(each.input.messages).includes(words)),
      beforeTheEsc,
      afterTheEsc,
      typed,
      afterTheResume,
      after,
      final: await standing(),
    };
    record(join(host.dir, "ended-before-any-answer.jsonl"), { at: Date.now(), words, ...seen });
    if (!didTheEscEndIt)
      throw new Refusal(`The Esc ended no request of a silent model: ${JSON.stringify(seen)}`);
    if ((typed ?? after).didThePromptCarryIt && !read?.startsWith("by itself"))
      throw new Refusal(
        `The next prompt held the message's words, so it says nothing of the message: ${JSON.stringify(seen)}`
      );
    assert(
      (read !== undefined && !isLostUntilARestart) || told.length > 0,
      `A message was lost and nobody was told: ${JSON.stringify(seen)}`
    );
    assert(
      seen.final.inTheConversation <= MOST_ROWS,
      `The message shows ${seen.final.inTheConversation} times: ${JSON.stringify(seen)}`
    );
  } finally {
    model.release(words);
  }
}

''' + t[b:]
n9[LB + f] = t
