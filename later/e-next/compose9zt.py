
def refused_questions(tree, D8):
    """A side question that Claude Code cannot answer tells its person why, in plain words."""
    p=LB+"host-records-claude-early-end.ts"
    x=tree[p]
    i=x.index("/** A step hook of another plugin throws.")
    x=x[:i]+"""/** The plugin waits ten minutes for the answer of a side question. */
const QUESTION_WAITS_MS = 11 * 60_000;

/**
 * A person asks a side question that Claude Code does not answer: before the session's first answer, or while a hook of another
 * plugin still checks a prompt. The person reads that it did not run or got no answer, why, and that they can ask again.
 */
async function sideQuestionUnanswered(
  scenarios: Scenarios,
  dir: string,
  why: "too-early" | "behind-a-hook"
): Promise<void> {
  const { model, relay, rig } = scenarios;
  const host = scenarios.host(join(dir, `question-${why}`), true);
  const prompt = tag("a-prompt-that-waits");
  const side = (mark: string): string => `HOST-RECORDS-SIDE:${mark}`;
  if (why === "behind-a-hook") addSecondPlugin(host, model.url);
  await host.start(false, rig.plugin, why === "behind-a-hook");
  try {
    if (why === "behind-a-hook") {
      await answered(scenarios, host, `before-it-${randomUUID()}`);
      model.keepsPrompts.add(prompt);
      await orRefuse("The second plugin does not hear which prompt it keeps", () =>
        model.isPluginReady()
      );
      await host.prompt(prompt);
      await orRefuse("The second plugin keeps no prompt", () =>
        model.toldByThePlugin.some((each) => each.kind === "kept" && each.text.includes(prompt))
      );
    }
    await relay.offers(host.id, "btw");
    const mark = randomUUID();
    const askedAt = Date.now();
    const { id } = await relay.person(host.id, side(mark), "btw");
    let told: string[] = [];
    await soon(async () => (told = await toldOf(scenarios, id)).length > 0, QUESTION_WAITS_MS);
    const toldAfterMs = Date.now() - askedAt;
    const askedBefore = model.asked(mark);
    if (why === "behind-a-hook") model.keepsPrompts.delete(prompt);
    else await goOn(scenarios, host, "the-first-prompt");
    await soon(async () => !(await isBusy(host)), 60_000);
    await Bun.sleep(QUIET_MS);
    const again = randomUUID();
    const { id: next } = await relay.person(host.id, side(again), "btw");
    const isAnsweredLater = await soon(
      async () =>
        (await relay.repliesTo(next)).some((reply) =>
          reply.includes(`HOST-RECORDS-SIDE-ANSWER-${again}`)
        ),
      60_000
    );
    const seen = {
      why,
      told,
      toldAfterMs,
      askedBefore,
      asked: model.asked(mark),
      isAnsweredLater,
      toldInTheEnd: await toldOf(scenarios, id),
    };
    record(join(dir, "side-question-unanswered.jsonl"), { at: Date.now(), ...seen });
    await host.capture("asked-again");
    if (askedBefore > 0)
      throw new Refusal(`Claude Code answered the question: ${JSON.stringify(seen)}`);
    const plain =
      why === "too-early"
        ? /did not run: this session has not answered anything/
        : /got no answer within 10 minutes/;
    assert(
      seen.toldInTheEnd.length === 1 && plain.test(seen.toldInTheEnd[0]!),
      `The person did not read once, in plain words, why the question got no answer: ${JSON.stringify(seen)}`
    );
    assert(
      isAnsweredLater && seen.asked === 0,
      `A question asked later got no answer, or the first one ran after all: ${JSON.stringify(seen)}`
    );
  } finally {
    model.keepsPrompts.delete(prompt);
  }
}

export async function claudeSideQuestionUnanswered(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await sideBySide(
    (["too-early", "behind-a-hook"] as const).map(
      (why) => () => sideQuestionUnanswered(scenarios, dir, why)
    ),
    1
  );
}

"""+x[i:]
    tree[p]=x
    o=LB+"host-records-options.ts"; t=tree[o]
    t=one(t,"""  { case: "handled", name: "two-terminals-open", placement: ["local"] },
""","""  { case: "handled", name: "two-terminals-open", placement: ["local"] },
  { case: "handled", name: "side-question-unanswered", placement: ["local"] },
""")
    tree[o]=t
    s=LB+"host-records-scenarios.ts"; t=tree[s]
    t=one(t,"  claudeStepsFail,\n","  claudeSideQuestionUnanswered,\n  claudeStepsFail,\n")
    t=one(t,"""      "two-terminals-open": claudeTwoTerminalsOpen,
""","""      "two-terminals-open": claudeTwoTerminalsOpen,
      "side-question-unanswered": claudeSideQuestionUnanswered,
""")
    tree[s]=t
