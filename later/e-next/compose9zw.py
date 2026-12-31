
def holds_after_the_ask(tree, D8):
    """A side question saves its hand-over before the model gets it, so the holds count from after the ask."""
    p=LB+"host-records-claude-handled.ts"; t=tree[p]
    t=one(t,"""    if (cut.asked > 0 && firstHold !== undefined) {
      await host.control(firstHold, "hold", eventId);
""","""    if (cut.asked > 0 && firstHold !== undefined) {
      from = jsonl(await host.file("events")).length;
      await host.control(firstHold, "hold", eventId);
""")
    tree[p]=t
    p=LB+"host-records-claude-early-end.ts"; x=tree[p]
    x=one(x,""" * A person asks a side question that Claude Code does not answer: before the session's first answer, or while a hook of another
 * plugin still checks a prompt. The person reads that it did not run or got no answer, why, and that they can ask again.
""",""" * A person asks a side question that gets no answer: before the session's first answer, or from a model that stays silent.
 * The person reads once that it did not run or got no answer, and why. A later question is answered.
""")
    x=one(x,"""  why: "too-early" | "behind-a-hook"
): Promise<void> {
  const { model, relay, rig } = scenarios;
  const host = scenarios.host(join(dir, `question-${why}`), true);
  const prompt = tag("a-prompt-that-waits");
""","""  why: "too-early" | "a-silent-model"
): Promise<void> {
  const { model, relay, rig } = scenarios;
  const host = scenarios.host(join(dir, `question-${why}`), true);
  const mark = randomUUID();
""")
    a=x.index("""  if (why === "behind-a-hook") addSecondPlugin(host, model.url);
"""); b=x.index("""    await orRefuse("The session is not registered", async () =>""",a)
    x=x[:a]+"""  await host.start(false, rig.plugin, why === "a-silent-model");
  try {
    if (why === "a-silent-model") {
      await answered(scenarios, host, `before-it-${randomUUID()}`);
      model.hold(side(mark));
    }
"""+x[b:]
    x=one(x,"""    await relay.offers(host.id, "btw");
    const mark = randomUUID();
    const askedAt = Date.now();
""","""    await relay.offers(host.id, "btw");
    const askedAt = Date.now();
""")
    x=one(x,"""    if (why === "behind-a-hook") model.keepsPrompts.delete(prompt);
    else await goOn(""","""    if (why === "a-silent-model") model.release(side(mark));
    else await goOn(""")
    x=one(x,"""    assert(
      why === "too-early" ? askedBefore === 0 :""","""    if (why === "a-silent-model" && askedBefore === 0)
      throw new Refusal(`The question did not reach the model: ${JSON.stringify(seen)}`);
    assert(
      why === "too-early" ? askedBefore === 0 :""")
    i=x.index("/** A step hook of another plugin throws."); h=x[:i]
    h=one(h,"""  } finally {
    model.keepsPrompts.delete(prompt);
  }
}

export async function claudeSideQuestionUnanswered(""","""  } finally {
    model.release(side(mark));
  }
}

export async function claudeSideQuestionUnanswered(""")
    h=one(h,"""(["too-early", "behind-a-hook"] as const)""","""(["too-early", "a-silent-model"] as const)""")
    x=h+x[i:]
    tree[p]=x
