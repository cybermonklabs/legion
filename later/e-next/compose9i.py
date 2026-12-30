# The two rows for "a message counts once a request carried it", after an independent reader's findings.
f = "host-records-claude-early-end.ts"
t = g(f)
t = one(t, '''const FAILS_MS = 45_000;
''', '''/** Longer than two of the plugin's longest waits between two tries of a message that it still owes. */
const FAILS_MS = 75_000;
''')
t = one(t, '''/** The turn of the message itself, and one more that the plugin may start for it. */
const MOST_FAILED_TURNS = 2;
''', '''/** The turn of the message itself, and one more that the plugin may start for it. */
const MOST_FAILED_TURNS = 2;
/** Claude Code sends the request of one turn two times after a 529 and four times after a 400. */
const MOST_TRIES = 4;
''')
t = one(t, '''  const host = scenarios.host(join(dir, `thinks-first-${from}`), true);
''', '''  const host = scenarios.host(join(dir, `thinks-first-${from}`), true);
  addSlowHook(host, model.url);
''')
t = one(t, '''  const later = tag("while-the-request-runs");
''', '''  const mark = randomUUID();
  const later = `${tag("while-the-request-runs")}-HOOK-WAIT:${mark}`;
  model.holdShell(mark);
''')
a = t.index("  model.holdSilently(words);\n  try {\n    await send(scenarios, host, from, words);\n    const request = await until")
b = t.index("  } finally {", a)
t = t[:a] + '''  model.holdSilently(words);
  try {
    const first = await send(scenarios, host, from, words);
    const storedAt = Date.parse([first.delivery.headers["Envoy-Stored-At"]].flat()[0]);
    const request = await until("the request with the message", () =>
      model.requests.find((each) => reads(each, words))
    );
    await soon(() => doneAt(scenarios, host, words) !== undefined, RECEIPT_MS);
    const { delivery } = await send(scenarios, host, from, later);
    await Bun.sleep(THINKS_MS);
    await host.capture("while-the-model-thinks");
    const done = doneAt(scenarios, host, words);
    const seen = {
      from,
      doneAfterStorageMs: done === undefined ? null : done - storedAt,
      doneAfterRequestMs: done === undefined ? null : done - request.at,
      wasLaterDoneWhileItThinks: doneAt(scenarios, host, later) !== undefined,
      wasLaterRead: model.requests.some((each) => reads(each, later)),
    };
    record(join(host.dir, "thinks-first.jsonl"), { at: Date.now(), words, later, ...seen });
    if (seen.wasLaterRead)
      throw new Refusal(`The first request did not stand open: ${JSON.stringify(seen)}`);
    assert(
      seen.doneAfterStorageMs !== null && seen.doneAfterStorageMs <= RECEIPT_MS,
      `The model thinks, and the message of the running request does not count within ${RECEIPT_MS} ms: ${JSON.stringify(seen)}`
    );
    assert(
      seen.doneAfterRequestMs! >= -SAME_MOMENT_MS,
      `The message counted before a request carried it: ${JSON.stringify(seen)}`
    );
    assert(
      !seen.wasLaterDoneWhileItThinks,
      `A message that came after the request began counted with that request: ${JSON.stringify(seen)}`
    );
    model.release(words);
    // The hook holds a prompt that names its mark. A card's own words are not in the prompt that points at it.
    const wasInTheHook = await soon(() => model.ran(mark) > 0, QUIET_MS);
    const wasDoneInTheHook = wasInTheHook && doneAt(scenarios, host, later) !== undefined;
    model.release(mark);
    const next = await until("the request with the later message", () =>
      model.requests.find((each) => reads(each, later))
    );
    await relay.done(delivery);
    const laterDoneAfterMs = doneAt(scenarios, host, later)! - next.at;
    record(join(host.dir, "thinks-first.jsonl"), {
      at: Date.now(),
      later,
      laterDoneAfterMs,
      wasInTheHook,
      wasDoneInTheHook,
    });
    assert(!wasDoneInTheHook, `${later} counted at the end of a request that did not hold it`);
    assert(
      laterDoneAfterMs >= -SAME_MOMENT_MS && laterDoneAfterMs <= RECEIPT_MS,
      `The later message counted ${laterDoneAfterMs} ms after the request that carried it`
    );
    await host.capture("answered");
    for (const each of [words, later])
      await until(`${each} to show once in the conversation`, async () =>
        inConversation(await host.stored("transcript"), host.id, each).length === 1
          ? true
          : undefined
      );
''' + t[b:].replace("  } finally {\n    model.release(words);", "  } finally {\n    model.release(mark);\n    model.release(words);", 1)
a = t.index("  model.refusal = status;\n  try {")
b = t.index("  } finally {\n    model.refusal = undefined;", a)
t = t[:a] + '''  model.refusal = status;
  try {
    const { messageId } = await send(scenarios, host, from, words);
    const first = await until("a request with the message, which fails", () =>
      model.requests.find((each) => reads(each, words))
    );
    await Bun.sleep(FAILS_MS);
    await host.capture("while-it-fails");
    const errorRows = await failedTurns();
    if (errorRows === 0) throw new Refusal("No turn ended with the model's refusal");
    const requests = model.requests.filter((each) => reads(each, words)).length;
    const done = doneAt(scenarios, host, words);
    const failing = {
      from,
      status,
      errorRows,
      requests,
      doneAfterRequestMs: done === undefined ? null : done - first.at,
    };
    record(join(host.dir, "request-fails.jsonl"), { at: Date.now(), words, ...failing });
    assert(
      requests <= MOST_FAILED_TURNS * MOST_TRIES && errorRows <= MOST_FAILED_TURNS,
      `The same message started turn after turn while the model failed: ${JSON.stringify(failing)}`
    );
    assert(
      done === undefined || done - first.at >= -SAME_MOMENT_MS,
      `The message counted before a request carried it: ${JSON.stringify(failing)}`
    );
    const since = model.requests.length;
    model.refusal = undefined;
    const isRead = (): boolean => model.requests.slice(since).some((each) => reads(each, words));
    const isReadUnasked = await soon(isRead, QUIET_MS);
    const wasInComposer = await emptyComposer(host);
    const typed = await goOn(scenarios, host, "the-model-answers-again");
    const read = await soon(isRead, 60_000);
    const isDone = await soon(() => doneAt(scenarios, host, words) !== undefined, 30_000);
    const told = messageId === undefined ? [] : await toldOf(scenarios, messageId);
    await Bun.sleep(QUIET_MS);
    const raw = await host.stored("transcript");
    const seen = {
      ...failing,
      isReadUnasked,
      wasInComposer,
      read,
      isDone,
      told,
      rowsInTheFile: matching(raw, host.id, words).length,
      rowsInTheConversation: inConversation(raw, host.id, words).length,
    };
    record(join(host.dir, "request-fails.jsonl"), { at: Date.now(), words, ...seen });
    await host.capture("answers-again");
    if (!isReadUnasked) refuseIfCarried(raw, host, words, typed);
    assert(
      read,
      `The agent never got the message after its request failed: ${JSON.stringify(seen)}`
    );
    assert(isDone, `The message never counts as handled: ${JSON.stringify(seen)}`);
    assert(
      seen.rowsInTheConversation >= 1 && seen.rowsInTheConversation <= MOST_ROWS,
      `The message shows ${seen.rowsInTheConversation} times: ${JSON.stringify(seen)}`
    );
''' + t[b:]
n9[LB + f] = t
