
def reader_five(tree, D8):
    """The second reading of the new rows, and the plugin's data directory of a session that is cleared."""
    p=LB+"host-records-claude-early-end.ts"
    x=tree[p]
    x=one(x,"""  const own = join(dir, `escaped-${from}`);
  const host = scenarios.host(own, true);
""","""  const own = join(dir, `escaped-${from}`);
  const host = scenarios.host(own, true);
  host.pluginData = PLUGIN_DIR_DATA;
""")
    # failing steps
    x=one(x,"""      if (isRead()) throw new Refusal("The turn did not compact before its request");
      assert.fail(`The message of ${from} started no turn`);
""","""      if (later().some((each) => holds(each, words)))
        throw new Refusal("A request held the message, and no turn failed");
      assert.fail(`The message of ${from} started no turn`);
""")
    x=one(x,"""    const failed = await failures();
    const wentOn =""","""    const failed = await failures();
    const compactions = later().filter(isCompaction);
    const isOwnTurnFirst = compactions[0] !== undefined && !holds(compactions[0], words);
    const failedTurns = failed.length - (isOwnTurnFirst ? 1 : 0);
    const wentOn =""")
    x=one(x,"""      failedTurns: failed.length,
""","""      failedTurns,
      isOwnTurnFirst,
""")
    x=one(x,"""      compactions: later().filter(isCompaction).length,
      readMs:""","""      compactions: compactions.length,
      readsItself: later().filter((each) => readsItself(each, words)).length,
      readMs:""")
    x=one(x,"""      failed.length <= MOST_FAILED_TURNS,
      `The same message started turn after turn while each turn failed""","""      failedTurns <= MOST_FAILED_TURNS &&
        compactions.length <= (MOST_FAILED_TURNS + 1) * TRIES_OF_A_TURN,
      `The same message started turn after turn while each turn failed""")
    x=one(x,"""    if (typed?.didThePromptCarryIt)
      throw new Refusal(`The next prompt held the message's words: ${JSON.stringify(seen)}`);
    assert(
      when !== "once" || cameByItself,""","""    if (typed?.didThePromptCarryIt || typed?.wasInComposer)
      throw new Refusal(`The composer held the message's words: ${JSON.stringify(seen)}`);
    assert(
      when !== "once" || cameByItself,""")
    # the hook that throws
    a=x.index("async function stepHookThrows("); b=x.index("/** The plugin waits ten minutes",a) if x.find("/** The plugin waits ten minutes",a)>0 else x.index("/**\n * Each request to the model fails",a)
    s=x[a:b]
    s=one(s,"""    await orRefuse("The hook did not throw", () => thrown() > 0);
""","""    if (!(await soon(() => thrown() > 0, 60_000))) {
      if (isRead()) throw new Refusal("The hook did not throw");
      assert.fail(`The message of ${from} started no turn`);
    }
""")
    s=one(s,"""    const seen = { from, thrown: thrown(), cameByItself, isDone, rows: await rows() };
""","""    const readers = model.requests.slice(asked).filter((each) => reads(each, words));
    const seen = {
      from,
      thrown: thrown(),
      cameByItself,
      isDone,
      rows: await rows(),
      requests: readers.length,
      doneAfterReadMs: (doneAt(scenarios, host, words) ?? Number.NaN) - (readers[0]?.at ?? Number.NaN),
    };
""")
    s=one(s,"""      cameByItself && isDone && seen.rows.length === 1,
""","""      cameByItself &&
        isDone &&
        seen.rows.length === 1 &&
        seen.requests === 1 &&
        seen.doneAfterReadMs >= -SAME_MOMENT_MS,
""")
    x=x[:a]+s+x[b:]
    # side questions without an answer
    x=one(x,"""    await relay.offers(host.id, "btw");
    const mark = randomUUID();
""","""    await orRefuse("The session is not registered", async () =>
      (await fetch(`${rig.listener}/v1/registry/${host.id}`)).ok
    );
    await relay.offers(host.id, "btw");
    const mark = randomUUID();
""")
    x=one(x,"""    if (askedBefore > 0)
      throw new Refusal(`Claude Code answered the question: ${JSON.stringify(seen)}`);
""","""    if (told.some((each) => each.includes(`HOST-RECORDS-SIDE-ANSWER-${mark}`)))
      throw new Refusal(`Claude Code answered the question: ${JSON.stringify(seen)}`);
""")
    x=one(x,"""    assert(
      isAnsweredLater && seen.asked === 0,
      `A question asked later got no answer, or the first one ran after all: ${JSON.stringify(seen)}`
    );
""","""    assert(
      why === "too-early" ? askedBefore === 0 : toldAfterMs >= QUESTION_LIMIT_MS - SAME_MOMENT_MS,
      `The person was told something else than what happened: ${JSON.stringify(seen)}`
    );
    assert(isAnsweredLater, `A question asked later got no answer: ${JSON.stringify(seen)}`);
""")
    x=one(x,"""/** The plugin waits ten minutes for the answer of a side question. */
const QUESTION_WAITS_MS = 11 * 60_000;
""","""/** The plugin waits ten minutes for the answer of a side question. */
const QUESTION_LIMIT_MS = 10 * 60_000;
const QUESTION_WAITS_MS = QUESTION_LIMIT_MS + 60_000;
""")
    tree[p]=x
    # two terminals
    p=LB+"host-records-claude-two-terminals.ts"; t=tree[p]
    t=one(t,"""  await beside.start(true, rig.plugin, false);
  await Bun.sleep(QUIET_MS);
""","""  await beside.start(true, rig.plugin, false);
  await Bun.sleep(QUIET_MS);
  host.requireProofHook();
  const proof = join(host.root, "proof", "events.jsonl");
  const pidsOf = (eventId: unknown): number[] => [
    ...new Set(
      (existsSync(proof) ? jsonl(readFileSync(proof, "utf8")) : [])
        .filter((event) => event.identity?.eventId === eventId)
        .map(({ pid }): number => pid)
    ),
  ];
""")
    a=t.index("    try {\n      await orRefuse(`The command of ${runsForMs} ms did not start`"); b=t.index("  record(join(dir, \"two-terminals-open.jsonl\")",a)
    t=t[:a]+"""    for (const end = Date.now() + COMES_MS; Date.now() < end; await Bun.sleep(100))
      if (model.ran(mark) > 0) break;
    await Bun.sleep(runsForMs);
    model.release(mark);
    const outcomeOf = async (): Promise<unknown> => {
      const [attempt] = await host.dispatchSql(
        `select row_to_json(t) from (select command_outcome from public.message_deliveries where message_id = '${id}' order by attempt desc limit 1) t`
      );
      return attempt?.command_outcome ?? null;
    };
    for (const end = Date.now() + COMES_MS; Date.now() < end; await Bun.sleep(500))
      if ((await outcomeOf()) !== null) break;
    all.push({ runsForMs, id, mark, copies, outcomeOf });
  }
  await Bun.sleep(START_LIMIT_MS);
  for (const each of all) {
    const { message } = await relay.messageThread(each.id);
    const first = relay.deliveries.find(({ data }) => data.includes(`hr-open-${each.mark}`));
    Object.assign(each, {
      ran: model.ran(each.mark),
      copies: each.copies(),
      outcome: await each.outcomeOf(),
      replies: await relay.repliesTo(each.id),
      errors: (message.deliveries as Json[]).flatMap(({ error }) => error ?? []),
      pids: first === undefined ? [] : pidsOf(JSON.parse(first.data).event_id),
    });
  }
"""+t[b:]
    t=one(t,"""  for (const seen of all) {
    const results =""","""  for (const seen of all) {
    const told = [...(seen.replies as string[]), ...(seen.errors as string[])];
    assert(
      !told.some((each) => NOT_KNOWN.test(each)),
      `The person read that a result is not known: ${JSON.stringify(all)}`
    );
    const results =""")
    i=t.rindex("}\n")
    t=t[:i]+"""  if (all.every(({ pids }) => pids.length < 2))
    throw new Refusal(`Only one terminal ever saw a command: ${JSON.stringify(all)}`);
}
"""
    tree[p]=t
    # killed side questions
    p=LB+"host-records-claude-handled.ts"; t=tree[p]
    t=one(t,"  await relay.done(await relay.delivery(host.id, away));\n","  await relay.settled(host.id, away);\n")
    t=one(t,"        handedOver || cut.asked > 0,\n","        cut.asked > 0,\n")
    tree[p]=t
