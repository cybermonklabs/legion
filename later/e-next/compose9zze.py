
def second_repairs(tree, D8):
    p_=LB+"host-records-claude-early-end.ts"; x_=tree[p_]
    a_=x_.index("async function quotedThenCompacted("); b_=x_.index("/** Fails where a message counted before a request carried it, and its text was not saved as owed first. */")
    q_=x_[a_:b_]
    q_=one(q_,"""    const next = await typedOn(scenarios, host, "one-more-turn", words);
""","""    const untilTheNext = model.requests.length;
    const next = await typedOn(scenarios, host, "one-more-turn", words);
""")
    q_=one(q_,"""      requests: inRequests(since, untilTheRestart),
      afterTheRestart: inRequests(untilTheRestart),
""","""      afterTheTyped: inRequests(since, untilTheNext),
      afterTheNext: inRequests(untilTheNext, untilTheRestart),
      afterTheRestart: inRequests(untilTheRestart),
""")
    q_=one(q_,"""    record(join(dir, "quoted-then-compacted.jsonl"), { at: Date.now(), words, ...seen });
""","""    record(join(dir, "quoted-then-compacted.jsonl"), { at: Date.now(), words, ...seen });
    await host.kill();
""")
    c_=q_.index("    if (inTheRequest.lines + inTheRequest.quotes > 0 && !hasEnded)"); d_=q_.index("    assert(\n      doneAt(scenarios, host, words) !== undefined,")
    q_=q_[:c_]+"""    if (inTheRequest.lines + inTheRequest.quotes > 0 && !hasEnded)
      throw new Refusal(`The Esc did not end the silent request: ${JSON.stringify(seen)}`);
    const wasRefused = beforeIt.some((each) => !each.isCompaction && each.quotes === 1);
    if (wasRefused !== (compacts === "after-a-refusal"))
      throw new Refusal(`The compaction came at another moment: ${JSON.stringify(seen)}`);
    if ([typed, next].some((each) => each.didThePromptCarryIt))
      throw new Refusal(`The next prompt held the message's words: ${JSON.stringify(seen)}`);
    const sum = ({ lines, quotes }: { lines: number; quotes: number }): number => lines + quotes;
    const all = [...seen.afterTheTyped, ...seen.afterTheNext, ...seen.afterTheRestart];
    // A card that the Esc took back may come again once. One that a request holds is not quoted or written again.
    let before = inTheRequest;
    for (const each of all) {
      assert(
        each.lines <= 1 && each.quotes <= 1 && (sum(before) === 0 || sum(each) <= sum(before)),
        `The agent has the card again after the Esc: ${JSON.stringify(seen)}`
      );
      before = each;
    }
    const isMissing =
      !seen.afterTheTyped.some((each) => sum(each) > 0) ||
      [...seen.afterTheNext, ...seen.afterTheRestart].some((each) => sum(each) === 0);
    if (isMissing && didCompactAgain)
      throw new Refusal(`A later compaction can have taken the card in: ${JSON.stringify(seen)}`);
    if (isMissing && [typed, next].some((each) => each.wasInComposer))
      throw new Refusal(`The driver emptied a composer with the message: ${JSON.stringify(seen)}`);
    assert(!isMissing, `The agent no longer has the card: ${JSON.stringify(seen)}`);
    if (
      inTheRequest.quotes !== 1 ||
      (compacts === "at-the-start" && beforeIt.some((each) => sum(each) > 0))
    )
      throw new Refusal(`The silent request is not the first that quotes: ${JSON.stringify(seen)}`);
"""+q_[d_:]
    x_=x_[:a_]+q_+x_[b_:]
    tree[p_]=x_

    p_=LB+"host-records-unsubscribe.ts"; x_=tree[p_]
    a_=x_.index("  const reached = async (operation: Save, from: number)")
    x_=x_[:a_]+"""  const reached = async (
    operation: Save,
    from: number,
    ms = CARRIED_OUT_MS
  ): Promise<{ ids: string[]; at: number } | undefined> => {
    for (const end = Date.now() + ms; Date.now() < end; await Bun.sleep(100)) {
      const points = await host.points();
      const at = points.findIndex((point, index) => index >= from && point.operation === operation);
      if (at >= 0) return { ids: (points[at]!.recordIds ?? []) as string[], at };
    }
    return undefined;
  };

  await host.follow(topicOf(ended));
  await host.shown(await comment(ended, "before-the-request"));
  await Bun.sleep(QUIET_MS);
  const from = (await host.points()).length;
  await host.hold("append");
  await askToEnd(host, ended);
  let held = await reached("append", from);
  if (held === undefined) throw new Refusal("The unsubscribe reached no save");
  await host.asks(topicOf(other)).catch((error: unknown) => {
    throw new Refusal(`The agent's turn did not start while the save was held: ${String(error)}`);
  });
  let isRegistered = false;
  for (const end = Date.now() + 30_000; !isRegistered && Date.now() < end; await Bun.sleep(250))
    isRegistered = (await host.interests()).includes(topicOf(other));
  await Bun.sleep(QUIET_MS / 4);

  const saved: { kinds: string[]; follows: string[] }[] = [];
  const isOfTheOther = ({ follows }: { follows: string[] }): boolean =>
    follows.includes(topicOf(other));
  let listAt: number | undefined;
  while (held !== undefined && listAt === undefined && saved.length < MOST_SAVES) {
    await host.hold("after-append");
    const after = await reached("after-append", held.at + 1);
    if (after === undefined) break;
    const records = (await host.records()).filter(({ id }) => after.ids.includes(id));
    saved.push({
      kinds: records.map(({ kind }) => kind),
      follows: records.flatMap(({ payload }) => payload.added?.topics ?? []),
    });
    if (isOfTheOther(saved.at(-1)!)) listAt = after.at;
    else {
      await host.hold("append");
      held = await reached("append", after.at + 1, 30_000);
    }
  }
  await host.leave();
  const savedAfterTheList =
    listAt === undefined
      ? null
      : (await host.points()).slice(listAt + 1).filter(({ operation }) => operation === "append").length;
  const followsAtTheKill = await host.interests();
  await host.comeBack();

  const seen: Json = {
    isRegistered,
    saved,
    savedAfterTheList,
    followsAtTheKill,
    followsAtTheStart: await host.interests(),
  };
  const note = (more: Json): void => {
    Object.assign(seen, more);
    record(join(host.dir, "unsubscribed-while-it-follows.jsonl"), { at: Date.now(), ...seen });
  };
  note({});
  note({
    confirmedAfterMs: await confirmedAfterMs(host, ended),
    followsAtTheReport: await host.interests(),
  });
  const onTheEnded = await comment(ended, "after-the-kill");
  await host.shown(await comment(other, "after-the-kill-beside"));
  await Bun.sleep(QUIET_MS);
  note({
    follows: await host.interests(),
    rows: await host.rows(onTheEnded),
    listed: (await listed(host, ended)) ?? null,
  });
  assert(
    seen.rows === 0 &&
      ![...seen.followsAtTheReport, ...seen.follows].some((topic) => formsOf(ended).includes(topic)),
    `A follow that a person had ended is back after a kill: ${JSON.stringify(seen)}`
  );
  assert(
    seen.confirmedAfterMs !== null && seen.listed === null,
    `The page still lists the session for the ended follow: ${JSON.stringify(seen)}`
  );
  assert(
    formsOf(other).every((topic) => seen.follows.includes(topic)),
    `The follow of the other issue is gone: ${JSON.stringify(seen)}`
  );
  const claimedAt = saved.findIndex(({ kinds }) => kinds.includes("removal"));
  if (
    !isRegistered ||
    listAt === undefined ||
    savedAfterTheList !== 0 ||
    claimedAt < 0 ||
    claimedAt >= saved.findIndex(isOfTheOther)
  )
    throw new Refusal(
      `The list for the other issue did not wait behind the unsubscribe: ${JSON.stringify(seen)}`
    );
}
"""
    x_=one(x_,'import { type Json, record, Refusal, until } from "./host-records-runtime";','import { type Json, record, Refusal } from "./host-records-runtime";')
    tree[p_]=x_
