
def third_reading(tree, D8):
    # two open terminals
    p=LB+"host-records-claude-two-terminals.ts"; t=tree[p]
    t=one(t,"""  const besideAt = Date.now();
""","""  host.requireProofHook();
  const proof = join(host.root, "proof", "events.jsonl");
  const pidsNow = (): number[] =>
    (existsSync(proof) ? jsonl(readFileSync(proof, "utf8")) : []).map(({ pid }): number => pid);
  const ofTheFirst = new Set(pidsNow());
  const besideAt = Date.now();
""")
    a=t.index("""  await Bun.sleep(QUIET_MS);
  host.requireProofHook();
  const proof = join(host.root, "proof", "events.jsonl");
"""); 
    t=t[:a]+t[a:].replace("""  host.requireProofHook();
  const proof = join(host.root, "proof", "events.jsonl");
""","",1)
    t=one(t,"""      seen.ran === 1 && seen.outcome === "ran" && results.length === 1 && !NOT_KNOWN.test(results[0]!),
""","""      seen.ran === 1 &&
        seen.outcome === "ran" &&
        results.length === 1 &&
        /ran in this session/.test(results[0]!) &&
        (seen.errors as string[]).length === 0,
""")
    t=one(t,"""  if (all.every(({ pids }) => pids.length < 2))
    throw new Refusal(`Only one terminal ever saw a command:""","""  const isOfBoth = ({ pids }: Json): boolean =>
    (pids as number[]).some((pid) => ofTheFirst.has(pid)) &&
    (pids as number[]).some((pid) => !ofTheFirst.has(pid));
  if (!all.every(isOfBoth))
    throw new Refusal(`Only one terminal ever saw a command:""")
    tree[p]=t
    # unanswered side questions
    p=LB+"host-records-claude-early-end.ts"; x=tree[p]
    x=one(x,"      model.hold(side(mark));\n","      model.holdSilently(side(mark));\n")
    a=x.index("async function sideQuestionUnanswered("); b=x.index("/** A step hook of another plugin throws.",a)
    r=x[a:b]
    r=one(r,"""  why: "too-early" | "a-silent-model"
): Promise<void> {""","""  why: "too-early" | "a-silent-model"
): Promise<string> {""")
    r=one(r,"""    const askedBefore = model.asked(mark);
""","""    const askedBefore = model.asked(mark);
    const endedByTheHostMs = model.requests
      .filter((each) => holds(each, side(mark)) && each.abortedAt !== undefined)
      .map(({ abortedAt }): number => abortedAt - askedAt);
""")
    r=one(r,"""      askedBefore,
      asked: model.asked(mark),
""","""      askedBefore,
      endedByTheHostMs,
      asked: model.asked(mark),
""")
    r=one(r,"""    if (why === "a-silent-model" && askedBefore === 0)
      throw new Refusal(`The question did not reach the model: ${JSON.stringify(seen)}`);
""","")
    r=one(r,"""    const plain =
      why === "too-early\"""","""    if (why === "a-silent-model" && askedBefore === 0)
      throw new Refusal(`The question did not reach the model: ${JSON.stringify(seen)}`);
    if (endedByTheHostMs.some((ms) => ms < QUESTION_LIMIT_MS - SAME_MOMENT_MS))
      throw new Refusal(`Claude Code itself gave the question up: ${JSON.stringify(seen)}`);
    const plain =
      why === "too-early\"""")
    r=one(r,"""    assert(isAnsweredLater, `A question asked later got no answer: ${JSON.stringify(seen)}`);
""","""    assert(isAnsweredLater, `A question asked later got no answer: ${JSON.stringify(seen)}`);
    return id;
""")
    r=one(r,"""  await sideBySide(
    (["too-early", "a-silent-model"] as const).map(
      (why) => () => sideQuestionUnanswered(scenarios, dir, why)
    ),
    1
  );
""","""  let early: string | undefined;
  await sideBySide(
    [
      async () => {
        early = await sideQuestionUnanswered(scenarios, dir, "too-early");
      },
      async () => {
        await sideQuestionUnanswered(scenarios, dir, "a-silent-model");
      },
    ],
    1
  );
  const told = await toldOf(scenarios, early!);
  assert.equal(told.length, 1, `The person was told again later: ${JSON.stringify(told)}`);
""")
    x=x[:a]+r+x[b:]
    # the Escape before a switch
    a=x.index("async function escapedBeforeASwitch("); b=x.index("/** Another plugin refuses the line of a message in an idle session",a)
    r=x[a:b]
    r=one(r,"""    await host.capture("resumed");
""","""    await orRefuse("The listener does not list the resumed session", async () =>
      (await fetch(`${scenarios.rig.listener}/v1/registry/${host.id}`)).ok
    );
    await host.capture("resumed");
""")
    r=one(r,"""    await orRefuse("The host handed no message over", async () =>
      (await events("hand-over")).length > 0
    );
""","""    assert(
      await soon(async () => (await events("hand-over")).length > 0, 90_000),
      "The message was not handed over in the resumed session"
    );
""")
    r=one(r,"""    const canSaveAgainAt = Date.now();
    const cameByItself = await soon(isRead, COMES_AGAIN_MS);
    const cameAfterMs = cameByItself ? Date.now() - canSaveAgainAt : null;
""","""    const canSaveAgainAt = Date.now();
    const copies = (): Json[] =>
      scenarios.relay.deliveries.filter(({ data }) => data.includes(words));
    await soon(() => isRead() || copies().length > 1, COMES_AGAIN_MS);
    const wentOnWithTheFirst = isRead() && copies().length < 2;
    const cameByItself = await soon(isRead, COMES_BY_ITSELF_MS);
    const cameAfterMs = cameByItself ? Date.now() - canSaveAgainAt : null;
""")
    r=one(r,"""      copies: scenarios.relay.deliveries.filter(({ data }) => data.includes(words)).length,
""","""      wentOnWithTheFirst,
      copiesAfterMs: copies().map(({ at }) => at - canSaveAgainAt),
""")
    r=one(r,"""    if (seen.copies < 2)
""","""    if (wentOnWithTheFirst)
""")
    x=x[:a]+r+x[b:]
    tree[p]=x
