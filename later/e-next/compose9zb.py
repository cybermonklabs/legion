
f = "host-records-claude-early-end.ts"
t = g(f)
# --- the 45 s compaction
t = one(t, """    assert(
      seen.mostInOneRequest <= 1,
      `One request holds the message more than once: ${JSON.stringify(seen)}`
    );
    if (firstDone < firstCarriedAt - SAME_MOMENT_MS) await assertOwedFirst(scenarios, host, silent);
""", """    assert(
      seen.mostInOneRequest === 1,
      `No request holds the message itself exactly once: ${JSON.stringify(seen)}`
    );
    assert(
      doneInTheCompaction === undefined && firstDone >= firstCarriedAt - SAME_MOMENT_MS,
      `The message counted before a request carried it: ${JSON.stringify(seen)}`
    );
""")
t = one(t, "const carried = (): Json | undefined => model.requests.find((each) => reads(each, words));\n    await Bun.sleep(LONG_COMPACTION_MS);",
 "const carried = (): Json | undefined =>\n      model.requests.find((each) => readsItself(each, words));\n    await Bun.sleep(LONG_COMPACTION_MS);")
t = one(t, """/** The host waits this long for the mod's word on a message, and a real compaction often takes longer. */
const LONG""", """/** The host waits 30 s for the mod's word on a message, and a real compaction often takes longer. */
const LONG""")
# --- the /clear after the Esc
t = one(t, """      await emptyComposer(host);
      since = model.requests.length;
      at = await sessionAfterClear(scenarios, host);
""", """      readIs("by itself after the Esc");
      wasInComposerBeforeTheClear = await composerHolds(host, words);
      await emptyComposer(host);
      since = model.requests.length;
      at = await sessionAfterClear(scenarios, host);
""")
t = one(t, """    let copyWasDone: boolean | undefined;
""", """    let copyWasDone: boolean | undefined;
    let wasInComposerBeforeTheClear = false;
""")
t = one(t, """      copyWasDone,
      beforeTheEnd,
""", """      copyWasDone,
      wasInComposerBeforeTheClear,
      beforeTheEnd,
""")
t = one(t, """    if ((typed ?? after).wasInComposer && read === undefined)
""", """    if ((wasInComposerBeforeTheClear || (typed ?? after).wasInComposer) && read === undefined)
""")
# --- the server that comes back
t = one(t, """  await soon(() => doneAt(scenarios, host, meanwhile) !== undefined, 120_000);
  await host.capture("server-is-back");
""", """  await soon(() => doneAt(scenarios, host, meanwhile) !== undefined, 120_000);
  const doneMeanwhile = doneAt(scenarios, host, meanwhile);
  await host.capture("server-is-back");
""")
t = one(t, """  const raw = await host.stored("transcript");
  const doneMeanwhile = doneAt(scenarios, host, meanwhile);
  const all = [meanwhile, ...afterwards.map(({ words }) => words)];
""", """  const raw = await host.stored("transcript");
  const all = [meanwhile, ...afterwards.map(({ words }) => words)];
  const receipts = all.map((words) => {
    const carriedAt: number | undefined = model.requests.find((each) => readsItself(each, words))?.at;
    const firstDone = doneAt(scenarios, host, words);
    return {
      mostInOneRequest: mostInOneRequest(model.requests, words),
      doneAfterItsRequestMs:
        carriedAt === undefined || firstDone === undefined ? null : firstDone - carriedAt,
    };
  });
  const ofThePerson = afterwards.find(({ from }) => from === "person")!.words;
""")
t = one(t, """    inARequest: all.map((words) => model.requests.some((each) => reads(each, words))),
    standing: all""", """    receipts,
    isInThePersonsOwnWords: matching(raw, host.id, ofThePerson).every(
      (row) => !rowText(row).startsWith("envoy:\\n")
    ),
    standing: all""")
t = one(t, """    seen.inARequest.every(Boolean) && seen.standing.every((times) => times === 1),
    `Not each message shows once""", """    receipts.every(({ mostInOneRequest: times }) => times === 1) &&
      seen.standing.every((times) => times === 1),
    `Not each message shows once""")
t = one(t, """    doneMeanwhile !== undefined && afterwards.every(({ doneAfterMs }) => doneAfterMs !== null),
    `A message never counted after the server came back: ${JSON.stringify(seen)}`
  );
""", """    doneMeanwhile !== undefined && afterwards.every(({ doneAfterMs }) => doneAfterMs !== null),
    `A message never counted after the server came back: ${JSON.stringify(seen)}`
  );
  assert(
    receipts.every(
      ({ doneAfterItsRequestMs: after }) => after !== null && after >= -SAME_MOMENT_MS
    ),
    `A message counted before a request carried it: ${JSON.stringify(seen)}`
  );
  assert(
    seen.isInThePersonsOwnWords,
    `The person's message came as a card, so the mod did not find the new server: ${JSON.stringify(seen)}`
  );
""")
n9[LB + f] = t
