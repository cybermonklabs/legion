
f = "host-records-claude-early-end.ts"
t = g(f)

# 9: the message itself, not its name in a summary
t = one(t, "    return { ...sent, held: typed, request, carries: reads(request, words) };",
           "    return { ...sent, held: typed, request, carries: readsItself(request, words) };")

# 5: a later request of the agent must hold what the compaction took in
t = one(t, """    // This session's window stays full after the Esc, so the next prompt compacts again and takes the message in.
    const isTakenIn = (each: Json): boolean =>
      carrier === "compaction" && isCompaction(each) && holds(each, words);
    const firstRead = (): Json | undefined =>
      model.requests.slice(since).find((each) => readsItself(each, words) || isTakenIn(each));
""", """    // With "compaction" the window stays full after the Esc, so the next prompt compacts again and takes the message in.
    const isIn = carrier === "compaction" ? reads : readsItself;
    const firstRead = (): Json | undefined =>
      model.requests.slice(since).find((each) => isIn(each, words));
""")

# 2: the line that stood there, not one that the return wrote
t = one(t, """      isInTheOldConversation = old.isInTheSameRequest;
""", """      isInTheOldConversation =
        old.isInTheSameRequest &&
        old.inTheConversation === 1 &&
        old.inTheFile === afterTheEnd.inTheFile;
""")

# 1: a loss is red, and only a green that proves nothing is refused
t = one(t, """    if (!carries && carrier !== "compaction" && beforeTheEnd.inTheConversation !== 1)
      throw new Refusal(`The message was not in the turn that ended: ${JSON.stringify(seen)}`);
""", "")
t = one(t, """    const firstDone = doneAt(scenarios, host, words);
    if (
      firstDone !== undefined &&
""", """    // Claude Code keeps a person's message in its own queue while a turn compacts, and the turn's request leaves it there.
    if (!carries && from === "agent" && carrier !== "compaction" && beforeTheEnd.inTheConversation !== 1)
      throw new Refusal(`The message was not in the turn that ended: ${JSON.stringify(seen)}`);
    const firstDone = doneAt(scenarios, host, words);
    if (
      firstDone !== undefined &&
""")

# 3, 4, 6: the Stop row
t = one(t, """    const rowsOf = async (): Promise<string[]> =>
      matching(await host.stored("transcript"), host.id, words).map(({ uuid }) => uuid);
""", """    // Every row that says the words to the agent, also a prompt of the plugin that quotes a note.
    const rowsOf = async (): Promise<string[]> => [
      ...new Set(
        jsonl(await host.stored("transcript"))
          .filter(
            ({ type, uuid, isCompactSummary }) =>
              typeof uuid === "string" &&
              (type === "user" || type === "attachment") &&
              isCompactSummary !== true
          )
          .filter((row) => JSON.stringify(row).replaceAll(REMINDER, "").includes(words))
          .map(({ uuid }) => uuid as string)
      ),
    ];
""")
t = one(t, """    const isLostUntilARestart = read === undefined;
""", """    const isLostUntilARestart = read === undefined;
    const writtenAgain = (await rowsOf()).filter((uuid) => !standing.includes(uuid));
""")
t = one(t, """    const writtenAgain = (await rowsOf()).filter((uuid) => !standing.includes(uuid));
    const seen = {
      from,
      isCard,
""", """    const writtenLater = (await rowsOf()).filter(
      (uuid) => !standing.includes(uuid) && !writtenAgain.includes(uuid)
    );
    const seen = {
      from,
      isCard,
""")
t = one(t, """      writtenAgain,
      isLostUntilARestart,
""", """      writtenAgain,
      writtenLater,
      isLostUntilARestart,
""")
t = one(t, """    if (from === "agent") {
      assert(!isLostUntilARestart, `Another agent's message was lost: ${JSON.stringify(seen)}`);
      assert(
        seen.final.inTheConversation <= MOST_ROWS,
        `The message shows ${seen.final.inTheConversation} times: ${JSON.stringify(seen)}`
      );
      return;
    }
""", """    assert.deepEqual(
      writtenLater,
      [],
      `A restart or a second copy wrote the message again: ${JSON.stringify(seen)}`
    );
    assert(
      writtenAgain.length <= 1,
      `The message was written again ${writtenAgain.length} times: ${JSON.stringify(seen)}`
    );
    if (from === "agent") {
      assert(!isLostUntilARestart, `Another agent's message was lost: ${JSON.stringify(seen)}`);
      return;
    }
""")
t = one(t, """    assert.deepEqual(
      writtenAgain,
      [],
      `The Stop ended the person's message, and it came back by itself: ${JSON.stringify(seen)}`
    );
""", """    if (isTakenBack || isNotKnown)
      assert.deepEqual(
        writtenAgain,
        [],
        `The Stop ended the person's message, and it came back by itself: ${JSON.stringify(seen)}`
      );
""")

# 8: recorded, and not only answered
t = one(t, """    model.release(words);
    // The hook holds a prompt that names its mark.""", """    await scenarios.committed(host, first.delivery);
    model.release(words);
    // The hook holds a prompt that names its mark.""")

# 7: a model that fails, and a kill while it fails
t = one(t, """  from: Sender,
  status: 400 | 529
): Promise<void> {
  const { model } = scenarios;
  const host = scenarios.host(join(dir, `fails-${status}-${from}`), true);
""", """  from: Sender,
  status: 400 | 529,
  dies: boolean
): Promise<void> {
  const { model } = scenarios;
  const host = scenarios.host(join(dir, `fails-${status}-${from}${dies ? "-dies" : ""}`), true);
""")
t = one(t, """    const since = model.requests.length;
    model.refusal = undefined;
    const isRead = (): boolean => model.requests.slice(since).some((each) => reads(each, words));
    const isReadUnasked""", """    if (dies) await host.kill();
    const since = model.requests.length;
    model.refusal = undefined;
    if (dies) await host.start(true);
    const isRead = (): boolean => model.requests.slice(since).some((each) => reads(each, words));
    const isReadUnasked""")
t = one(t, """      rowsInTheFile: matching(raw, host.id, words).length,
      rowsInTheConversation: inConversation(raw, host.id, words).length,
    };
    record(join(host.dir, "request-fails.jsonl"), { at: Date.now(), words, ...seen });
    await host.capture("answers-again");
    if (!isReadUnasked) refuseIfCarried(raw, host, words, typed);
""", """      dies,
      rowsInTheFile: rowsIn(raw),
      rowsInTheConversation: inConversation(raw, host.id, words).length,
    };
    record(join(host.dir, "request-fails.jsonl"), { at: Date.now(), words, ...seen });
    await host.capture("answers-again");
    if (!isReadUnasked) refuseIfCarried(raw, host, words, typed);
    if (wasInComposer && !read)
      throw new Refusal(`The driver emptied a composer that held words: ${JSON.stringify(seen)}`);
""")
t = one(t, """  const failedTurns = async (): Promise<number> =>
""", """  const rowsIn = (raw: string): number =>
    new Set(matching(raw, host.id, words).map(({ uuid }) => uuid)).size;
  const failedTurns = async (): Promise<number> =>
""")
t = one(t, """    assert(
      seen.rowsInTheConversation >= 1 && seen.rowsInTheConversation <= MOST_ROWS,
      `The message shows ${seen.rowsInTheConversation} times: ${JSON.stringify(seen)}`
    );
    await restart(host);
    await scenarios.relay.done(await scenarios.relay.redeliver(delivery));
    await goOn(scenarios, host, "after-the-restart");
    await Bun.sleep(QUIET_MS);
    await host.capture("restarted");
    const rowsAfterTheKill = matching(await host.stored("transcript"), host.id, words).length;
""", """    assert.equal(
      seen.rowsInTheConversation,
      1,
      `The message shows ${seen.rowsInTheConversation} times: ${JSON.stringify(seen)}`
    );
    await restart(host);
    await scenarios.relay.done(await scenarios.relay.redeliver(delivery));
    const again = await goOn(scenarios, host, "after-the-restart");
    await Bun.sleep(QUIET_MS);
    await host.capture("restarted");
    assert(
      model.requests.some((each) => reads(each, again) && reads(each, words)),
      `The agent no longer has the message after a kill: ${JSON.stringify(seen)}`
    );
    const rowsAfterTheKill = rowsIn(await host.stored("transcript"));
""")
t = one(t, """    ([529, 400] as const).flatMap((status) =>
      SENDERS.map((from) => () => requestFails(scenarios, dir, from, status))
    ),
""", """    ([529, 400] as const).flatMap((status) =>
      SENDERS.flatMap((from) =>
        [false, true].map((dies) => () => requestFails(scenarios, dir, from, status, dies))
      )
    ),
""")
n9[LB + f] = t
