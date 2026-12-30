
f = "host-records-claude-early-end.ts"
t = g(f)
t = one(t, 'type Carrier = "own-turn" | "typed-prompt" | "compaction";', 'type Carrier = "own-turn" | "typed-prompt" | "typed-and-compacts" | "compaction";')
t = one(t, """/** What carries the message when the turn ends: a turn that it started, a prompt that a person typed, or nothing yet. */""",
"""/**
 * What carries the message when the turn ends: a turn that it started, a prompt that a person typed, a typed prompt that
 * compacts first while the message comes, or nothing yet.
 */""")
t = one(t, """  /** The words by which the stand-in holds that request. */
  readonly held: string;
""", """  /** The words by which the stand-in holds that request. */
  readonly held: string;
  /** Whether the model gets the message in that request. */
  readonly carries: boolean;
""")
t = one(t, """    return { ...sent, held: words, request: await until("the message's request", carried) };
""", """    const request = await until("the message's request", carried);
    return { ...sent, held: words, request, carries: true };
""")
t = one(t, """    return { ...sent, held: COMPACTING, request: compaction()! };
  }
""", """    return { ...sent, held: COMPACTING, request: compaction()!, carries: false };
  }
  if (carrier === "typed-and-compacts") {
    const typed = tag("typed-second");
    const asked = model.requests.length;
    model.holdSilently(COMPACTING);
    await host.prompt(typed);
    await orRefuse("The typed prompt did not start with a compaction", () =>
      model.requests.slice(asked).some(isCompaction)
    );
    model.fillsTheWindow.delete(before);
    const sent = await send(scenarios, host, from, words);
    await Bun.sleep(SETTLE_MS);
    await host.capture("in-the-compaction");
    if (carried() !== undefined)
      throw new Refusal("The message was in a request before the compaction was over");
    model.holdSilently(typed);
    model.holdSilently(words);
    model.release(COMPACTING);
    const next = (): Json | undefined =>
      model.requests.slice(asked).find((each) => reads(each, typed) || reads(each, words));
    await orRefuse("No request followed the compaction", () => next() !== undefined);
    const request = next()!;
    if (!reads(request, typed))
      throw new Refusal("The request after the compaction does not hold the typed prompt");
    return { ...sent, held: typed, request, carries: reads(request, words) };
  }
""")
t = one(t, """  return { ...sent, held: second, request };
}
""", """  return { ...sent, held: second, request, carries: true };
}
""")
t = one(t, """  model.namesInItsSummary = carrier === "compaction";
  if (carrier === "compaction") model.fillsTheWindow.add(before);
  await answered(scenarios, host, before);
  let held: string | undefined;
  try {
    const silent = await whileTheModelIsSilent(scenarios, host, from, carrier, before);
    const { words, delivery, messageId, request } = silent;
    held = silent.held;
""", """  const compacts = carrier === "compaction" || carrier === "typed-and-compacts";
  model.namesInItsSummary = compacts;
  if (compacts) model.fillsTheWindow.add(before);
  await answered(scenarios, host, before);
  const marks: string[] = [];
  try {
    const silent = await whileTheModelIsSilent(scenarios, host, from, carrier, before);
    const { words, delivery, messageId, request, held, carries } = silent;
    marks.push(held, words);
    const answer = (): void => {
      for (const mark of marks) model.release(mark);
    };
""")
t = one(t, """      await host.kill();
      model.release(held);
    } else {
      await host.press("Escape");
      await Bun.sleep(2 * SETTLE_MS);
      model.release(held);
      await host.capture("after-the-esc");
""", """      await host.kill();
      answer();
    } else {
      await host.press("Escape");
      await Bun.sleep(2 * SETTLE_MS);
      answer();
      await host.capture("after-the-esc");
""")
t = one(t, """      hasEnded,
      wasTakenBack,
      doneBeforeTheEnd: doneThen""", """      hasEnded,
      carries,
      wasTakenBack,
      doneBeforeTheEnd: doneThen""")
t = one(t, """    if (held !== undefined) model.release(held);
    model.release(COMPACTING);
""", """    for (const mark of [...marks, COMPACTING]) model.release(mark);
""")
t = one(t, """export const claudeEndedInTheCompaction =""", """/** The card can stand below a typed prompt that compacts first, so what takes that prompt back could take the card too. */
export const claudeTakenBackAfterACompaction = endsEarly(
  "typed-and-compacts",
  ["types-on", "dies"],
  1
);

export const claudeEndedInTheCompaction =""")
n9[LB + f] = t

f = "host-records-options.ts"
t = g(f)
t = one(t, """  { case: "handled", name: "taken-back-with-a-prompt", placement: ["local"] },
""", """  { case: "handled", name: "taken-back-with-a-prompt", placement: ["local"] },
  { case: "handled", name: "taken-back-after-a-compaction", placement: ["local"] },
""")
n9[LB + f] = t

f = "host-records-scenarios.ts"
t = g(f)
t = one(t, """      "taken-back-with-a-prompt": claudeTakenBackWithAPrompt,
""", """      "taken-back-with-a-prompt": claudeTakenBackWithAPrompt,
      "taken-back-after-a-compaction": claudeTakenBackAfterACompaction,
""")
t = one(t, """  claudeTakenBackWithAPrompt,
""", """  claudeTakenBackAfterACompaction,
  claudeTakenBackWithAPrompt,
""")
n9[LB + f] = t
