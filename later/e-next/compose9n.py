
f = "host-records-claude-early-end.ts"
t = g(f)

# --- the carriers
t = one(t, 'type Carrier = "own-turn" | "typed-prompt" | "typed-and-compacts" | "compaction";',
 'type Carrier =\n  | "own-turn"\n  | "typed-prompt"\n  | "typed-and-compacts"\n  | "typed-and-overflows"\n  | "compaction";')
t = one(t, """ * What carries the message when the turn ends: a turn that it started, a prompt that a person typed, a typed prompt that
 * compacts first while the message comes, or nothing yet.
""", """ * What carries the message when the turn ends: a turn that it started, a prompt that a person typed, or nothing yet.
 * Or a typed prompt whose turn compacts while the message comes: at its start, or once the model refused it as too long.
""")
t = one(t, """  if (carrier === "typed-and-compacts") {
    const typed = tag("typed-second");
    const asked = model.requests.length;
    model.holdSilently(COMPACTING);
    await host.prompt(typed);
""", """  if (carrier === "typed-and-compacts" || carrier === "typed-and-overflows") {
    const typed = tag("typed-second");
    const asked = model.requests.length;
    model.holdSilently(COMPACTING);
    if (carrier === "typed-and-overflows") model.overflows.add(typed);
    await host.prompt(typed);
""")
t = one(t, """    model.fillsTheWindow.delete(before);
    const sent = await send(scenarios, host, from, words);
    await Bun.sleep(SETTLE_MS);
    await host.capture("in-the-compaction");
""", """    model.fillsTheWindow.delete(before);
    model.overflows.delete(typed);
    const wasRefused = model.requests.slice(asked).some((each) => reads(each, typed));
    if (wasRefused !== (carrier === "typed-and-overflows"))
      throw new Refusal("The compaction came at another moment of the typed prompt's turn");
    const since = model.requests.length;
    const sent = await send(scenarios, host, from, words);
    await Bun.sleep(SETTLE_MS);
    await host.capture("in-the-compaction");
""")
t = one(t, """      model.requests.slice(asked).find((each) => reads(each, typed) || reads(each, words));
    await orRefuse("No request followed the compaction", () => next() !== undefined);
    const request = next()!;
    if (!reads(request, typed))
      throw new Refusal("The request after the compaction does not hold the typed prompt");
""", """      model.requests.slice(since).find((each) => reads(each, typed) || reads(each, words));
    await orRefuse("No request followed the compaction", () => next() !== undefined);
    const request = next()!;
    if (!readsItself(request, typed))
      throw new Refusal("The request after the compaction does not hold the typed prompt");
""")
t = one(t, """    for (const mark of [...marks, COMPACTING]) model.release(mark);
    model.fillsTheWindow.delete(before);
""", """    for (const mark of [...marks, COMPACTING]) model.release(mark);
    model.overflows.clear();
    model.fillsTheWindow.delete(before);
""")
t = one(t, """  const compacts = carrier === "compaction" || carrier === "typed-and-compacts";
  model.namesInItsSummary = compacts;
  if (compacts) model.fillsTheWindow.add(before);
""", """  model.namesInItsSummary = carrier !== "own-turn" && carrier !== "typed-prompt";
  if (carrier === "compaction" || carrier === "typed-and-compacts") model.fillsTheWindow.add(before);
""")
t = one(t, """    if (carrier === "typed-prompt" && wasTakenBack !== true)
      throw new Refusal(`Claude Code did not take the typed prompt back: ${JSON.stringify(seen)}`);
""", """    if (carrier === "typed-prompt" && wasTakenBack !== true)
      throw new Refusal(`Claude Code did not take the typed prompt back: ${JSON.stringify(seen)}`);
    if (!carries && carrier !== "compaction" && beforeTheEnd.inTheConversation !== 1)
      throw new Refusal(`The message was not in the turn that ended: ${JSON.stringify(seen)}`);
""")
t = one(t, """/** The card can stand below a typed prompt that compacts first, so what takes that prompt back could take the card too. */
export const claudeTakenBackAfterACompaction = endsEarly(
  "typed-and-compacts",
  ["types-on", "dies"],
  1
);
""", """/** The card can stand below a typed prompt whose turn compacts, so what takes that prompt back could take the card too. */
export const claudeTakenBackAfterACompaction = endsEarly(
  "typed-and-compacts",
  ["types-on", "dies"],
  1
);

export const claudeTakenBackAfterAnOverflow = endsEarly(
  "typed-and-overflows",
  ["types-on", "dies"],
  1
);
""")

# --- the Stop row
t = one(t, """    if (model.requests.some((each) => readsItself(each, words)))
      throw new Refusal("The turn's request went to the model before the Stop");
""", """    if (model.requests.some((each) => readsItself(each, words)))
      throw new Refusal("The turn's request went to the model before the Stop");
    const rowsOf = async (): Promise<string[]> =>
      matching(await host.stored("transcript"), host.id, words).map(({ uuid }) => uuid);
    const standing = await rowsOf();
    if (standing.length === 0) throw new Refusal("The message had no row before the Stop");
""")
t = one(t, """    const isRead = (): boolean => model.requests.slice(since).some((each) => readsItself(each, words));
    await Bun.sleep(QUIET_MS);
    await host.capture("after-the-stop");
""", """    const isRead = (): boolean =>
      model.requests
        .slice(since)
        .some((each) => readsItself(each, words) || (isCompaction(each) && holds(each, words)));
    await Bun.sleep(QUIET_MS);
    await host.capture("after-the-stop");
    const doneAfterTheStopMs = (doneAt(scenarios, host, words) ?? Number.NaN) - stoppedAt;
""")
t = one(t, """    const stopped = await relay.interrupt(host.id, turn.frame.turnId);
    await Bun.sleep(SETTLE_MS);
    model.release(COMPACTING);
""", """    const stoppedAt = Date.now();
    const stopped = await relay.interrupt(host.id, turn.frame.turnId);
    await Bun.sleep(SETTLE_MS);
    model.release(COMPACTING);
""")
t = one(t, """    readIs("in or after the next turn");
    const toldBeforeTheRestart = messageId""", """    readIs("in or after the next turn");
    const isLostUntilARestart = read === undefined;
    const toldBeforeTheRestart = messageId""")
t = one(t, """    const isNotKnown = told.length > 0;
    const seen = {
      from,
      isCard,
      wasDone,
      stopped,
""", """    const isNotKnown = toldBeforeTheRestart.length > 0;
    const writtenAgain = (await rowsOf()).filter((uuid) => !standing.includes(uuid));
    const seen = {
      from,
      isCard,
      wasDone,
      doneAfterTheStopMs,
      stopped,
      standing,
      writtenAgain,
      isLostUntilARestart,
""")
t = one(t, """    if (next.didThePromptCarryIt)
      throw new Refusal(`The next prompt held the message's words: ${JSON.stringify(seen)}`);
    assert.equal(stopped.outcome""", """    if (next.didThePromptCarryIt || next.wasInComposer)
      throw new Refusal(`The composer or the next prompt held the message: ${JSON.stringify(seen)}`);
    assert.equal(stopped.outcome""")
t = one(t, """      assert(read !== undefined, `Another agent's message was lost: ${JSON.stringify(seen)}`);
""", """      assert(!isLostUntilARestart, `Another agent's message was lost: ${JSON.stringify(seen)}`);
""")
t = one(t, """    if (isTakenBack || isNotKnown)
      assert(
        read === undefined,
        `The Stop ended the person's message, and it came back by itself: ${JSON.stringify(seen)}`
      );
    else
      assert(
        read !== undefined,
        `The person's message was lost and the person was not told: ${JSON.stringify(seen)}`
      );
""", """    assert(
      isTakenBack || isNotKnown || !isLostUntilARestart,
      `The person's message was lost and the person was not told: ${JSON.stringify(seen)}`
    );
    assert(
      !isTakenBack || read === undefined,
      `The Stop took the person's message back, and the agent got it: ${JSON.stringify(seen)}`
    );
    // The row that stood at the Stop may stay in the conversation. "Not known" allows that, and no second row.
    assert.deepEqual(
      writtenAgain,
      [],
      `The Stop ended the person's message, and it came back by itself: ${JSON.stringify(seen)}`
    );
""")

# --- a model that thinks first, and one that fails: also after a kill
t = one(t, """    await host.capture("answered");
    for (const each of [words, later])
      await until(`${each} to show once in the conversation`, async () =>
        inConversation(await host.stored("transcript"), host.id, each).length === 1
          ? true
          : undefined
      );
  } finally {
    model.release(mark);
    model.release(words);
  }
""", """    await host.capture("answered");
    const rowsOf = async (each: string): Promise<number> =>
      inConversation(await host.stored("transcript"), host.id, each).length;
    for (const each of [words, later])
      await until(`${each} to show in the conversation`, async () =>
        (await rowsOf(each)) > 0 ? true : undefined
      );
    await restart(host);
    for (const copy of [first.delivery, delivery]) await relay.done(await relay.redeliver(copy));
    await goOn(scenarios, host, "after-the-restart");
    await Bun.sleep(QUIET_MS);
    await host.capture("restarted");
    for (const each of [words, later])
      assert.equal(await rowsOf(each), 1, `${each} shows not once after a kill and a second copy`);
  } finally {
    model.release(mark);
    model.release(words);
  }
""")
t = one(t, """    const { messageId } = await send(scenarios, host, from, words);
    const first = await until("a request with the message, which fails", () =>
""", """    const { messageId, delivery } = await send(scenarios, host, from, words);
    const first = await until("a request with the message, which fails", () =>
""")
t = one(t, """    assert(
      seen.rowsInTheConversation >= 1 && seen.rowsInTheConversation <= MOST_ROWS,
      `The message shows ${seen.rowsInTheConversation} times: ${JSON.stringify(seen)}`
    );
  } finally {
    model.refusal = undefined;
  }
""", """    assert(
      seen.rowsInTheConversation >= 1 && seen.rowsInTheConversation <= MOST_ROWS,
      `The message shows ${seen.rowsInTheConversation} times: ${JSON.stringify(seen)}`
    );
    await restart(host);
    await scenarios.relay.done(await scenarios.relay.redeliver(delivery));
    await goOn(scenarios, host, "after-the-restart");
    await Bun.sleep(QUIET_MS);
    await host.capture("restarted");
    const rowsAfterTheKill = matching(await host.stored("transcript"), host.id, words).length;
    assert.equal(
      rowsAfterTheKill,
      seen.rowsInTheFile,
      `The message was written again after a kill and a second copy: ${JSON.stringify(seen)}`
    );
  } finally {
    model.refusal = undefined;
  }
""")
n9[LB + f] = t

f = "host-records-model.ts"
t = g(f)
t = one(t, """  /** The status that each request gets in place of an answer, as from an overloaded provider. */
""", """  /** A prompt that names one of these is refused as longer than the context window. A compaction of it is not. */
  readonly overflows = new Set<string>();
  /** The status that each request gets in place of an answer, as from an overloaded provider. */
""")
t = one(t, """        const asked = text(prompt?.content);
        const [marker = "", hold] =""", """        const asked = text(prompt?.content);
        if (!words.includes(COMPACTING) && [...this.overflows].some((each) => words.includes(each)))
          return Response.json(
            {
              type: "error",
              error: {
                type: "invalid_request_error",
                message: "prompt is too long: 210000 tokens > 200000 maximum",
              },
            },
            { status: 400 }
          );
        const [marker = "", hold] =""")
n9[LB + f] = t

f = "host-records-options.ts"
t = g(f)
t = one(t, """  { case: "handled", name: "taken-back-after-a-compaction", placement: ["local"] },
""", """  { case: "handled", name: "taken-back-after-a-compaction", placement: ["local"] },
  { case: "handled", name: "taken-back-after-an-overflow", placement: ["local"] },
""")
n9[LB + f] = t
f = "host-records-scenarios.ts"
t = g(f)
t = one(t, """      "taken-back-after-a-compaction": claudeTakenBackAfterACompaction,
""", """      "taken-back-after-a-compaction": claudeTakenBackAfterACompaction,
      "taken-back-after-an-overflow": claudeTakenBackAfterAnOverflow,
""")
t = one(t, """  claudeTakenBackAfterACompaction,
""", """  claudeTakenBackAfterACompaction,
  claudeTakenBackAfterAnOverflow,
""")
n9[LB + f] = t
