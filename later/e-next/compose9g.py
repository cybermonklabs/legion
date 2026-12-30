# Two rows for the rule "a message counts once a request carried it": a model that thinks before its first piece, and a request that fails.
f = "host-records-model.ts"
t = g(f)
t = one(t, '''  namesInItsSummary = false;
''', '''  namesInItsSummary = false;
  /** The status that each request gets in place of an answer, as from an overloaded provider. */
  refusal: number | undefined;
''')
t = one(t, '''        const messages: Json[] = input.messages ?? [];
        const isToolResult =''', '''        if (this.refusal !== undefined) {
          const type = this.refusal === 529 ? "overloaded_error" : "invalid_request_error";
          return Response.json(
            { type: "error", error: { type, message: "The stand-in refuses this request" } },
            { status: this.refusal }
          );
        }
        const messages: Json[] = input.messages ?? [];
        const isToolResult =''')
n9[LB + f] = t

f = "host-records-claude-early-end.ts"
t = g(f)
t = one(t, '''const MOST_ROWS = 2;
''', '''const MOST_ROWS = 2;
/** A model that thinks first: its request stands open this long without one piece of an answer. */
const THINKS_MS = 10_000;
/** The spec's limit from the storage of a message to its receipt. */
const RECEIPT_MS = 2_000;
const FAILS_MS = 45_000;
/** The turn of the message itself, and one more that the plugin may start for it. */
const MOST_FAILED_TURNS = 2;
''')
t = one(t, '''/** The composer still held the message, so the person's own prompt carried it. */
''', '''/** When the relay first got `done` for a copy of the message. */
function doneAt({ relay }: Scenarios, host: Host, words: string): number | undefined {
  return relay.deliveries
    .filter(({ session, data }) => session === host.id && data.includes(words))
    .flatMap((copy) => relay.answers(copy))
    .filter(({ data }) => data === "done")
    .map(({ at }): number => at)
    .sort((a, b) => a - b)[0];
}

/** The composer still held the message, so the person's own prompt carried it. */
''')
t = one(t, '''function onlyInATerminal(isTerminal: boolean): void {
''', '''/**
 * The request with a message went out, and the model says nothing for ten seconds. The message counts within the spec's limit.
 * Another message comes while that request runs, so the request does not hold it. It counts only with the next one.
 */
async function thinksFirst(scenarios: Scenarios, dir: string, from: Sender): Promise<void> {
  const { model, relay } = scenarios;
  const host = scenarios.host(join(dir, `thinks-first-${from}`), true);
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const words = tag(`of-${from === "agent" ? "another-agent" : "a-person"}`);
  const later = tag("while-the-request-runs");
  model.holdSilently(words);
  try {
    await send(scenarios, host, from, words);
    const request = await until("the request with the message", () =>
      model.requests.find((each) => reads(each, words))
    );
    const { delivery } = await send(scenarios, host, "agent", later);
    await Bun.sleep(THINKS_MS);
    await host.capture("while-the-model-thinks");
    const doneWhileItThinks = doneAt(scenarios, host, words);
    const laterDoneTooEarly = doneAt(scenarios, host, later);
    if (model.requests.some((each) => reads(each, later)))
      throw new Refusal("A request held the later message while the first one still ran");
    model.release(words);
    const next = await until("the request with the later message", () =>
      model.requests.find((each) => reads(each, later))
    );
    await relay.done(delivery);
    const seen = {
      from,
      requestAt: request.at,
      doneAfterMs: doneWhileItThinks === undefined ? null : doneWhileItThinks - request.at,
      laterDoneTooEarly: laterDoneTooEarly === undefined ? null : laterDoneTooEarly - next.at,
      laterDoneAfterMs: doneAt(scenarios, host, later)! - next.at,
    };
    record(join(host.dir, "thinks-first.jsonl"), { at: Date.now(), words, later, ...seen });
    await host.capture("answered");
    const raw = await host.stored("transcript");
    for (const each of [words, later])
      assert.equal(
        inConversation(raw, host.id, each).length,
        1,
        `${each} does not show once: ${JSON.stringify(seen)}`
      );
    assert(
      seen.doneAfterMs !== null && seen.doneAfterMs <= RECEIPT_MS,
      `The model thinks, and the message of the running request does not count within ${RECEIPT_MS} ms: ${JSON.stringify(seen)}`
    );
    assert(
      seen.doneAfterMs >= -SAME_MOMENT_MS,
      `The message counted before a request carried it: ${JSON.stringify(seen)}`
    );
    assert(
      seen.laterDoneTooEarly === null && seen.laterDoneAfterMs >= -SAME_MOMENT_MS,
      `A message that came after the request began counted with that request: ${JSON.stringify(seen)}`
    );
  } finally {
    model.release(words);
  }
}

/**
 * Each request to the model fails for a while, as with an overloaded provider or a request that it refuses for good.
 * The message must not start turn after turn meanwhile, and the agent gets it once the model answers again.
 */
async function requestFails(
  scenarios: Scenarios,
  dir: string,
  from: Sender,
  status: 400 | 529
): Promise<void> {
  const { model } = scenarios;
  const host = scenarios.host(join(dir, `fails-${status}-${from}`), true);
  host.environment = { ...host.environment, CLAUDE_CODE_MAX_RETRIES: "1" };
  await host.start();
  await answered(scenarios, host, `before-it-${randomUUID()}`);
  const words = tag(`of-${from === "agent" ? "another-agent" : "a-person"}`);
  const failedTurns = async (): Promise<number> =>
    jsonl(await host.stored("transcript")).filter(({ isApiErrorMessage: is }) => is === true).length;
  model.refusal = status;
  try {
    const { messageId } = await send(scenarios, host, from, words);
    await orRefuse("No request with the message failed", () =>
      model.requests.some((each) => reads(each, words))
    );
    await Bun.sleep(FAILS_MS);
    await host.capture("while-it-fails");
    const turns = await failedTurns();
    const requests = model.requests.filter((each) => reads(each, words)).length;
    const wasDone = doneAt(scenarios, host, words) !== undefined;
    const since = model.requests.length;
    model.refusal = undefined;
    const isRead = (): boolean => model.requests.slice(since).some((each) => reads(each, words));
    const wasInComposer = await emptyComposer(host);
    const typed = await goOn(scenarios, host, "the-model-answers-again");
    const read = await soon(isRead, 60_000);
    refuseIfCarried(await host.stored("transcript"), host, words, typed);
    const isDone = await soon(() => doneAt(scenarios, host, words) !== undefined, 30_000);
    const told = messageId === undefined ? [] : await toldOf(scenarios, messageId);
    const seen = {
      from,
      status,
      turns,
      requests,
      wasDone,
      wasInComposer,
      read,
      isDone,
      told,
      rowsInTheConversation: inConversation(await host.stored("transcript"), host.id, words).length,
    };
    record(join(host.dir, "request-fails.jsonl"), { at: Date.now(), words, ...seen });
    await host.capture("answers-again");
    if (turns === 0)
      throw new Refusal(`No turn ended with the model's refusal: ${JSON.stringify(seen)}`);
    assert(
      turns <= MOST_FAILED_TURNS,
      `The same message started turn after turn while the model failed: ${JSON.stringify(seen)}`
    );
    assert(
      read || told.length > 0,
      `The message was lost with the failed request, and nobody was told: ${JSON.stringify(seen)}`
    );
    assert(isDone, `The message never counts as handled: ${JSON.stringify(seen)}`);
    assert(
      seen.rowsInTheConversation <= MOST_ROWS,
      `The message shows ${seen.rowsInTheConversation} times: ${JSON.stringify(seen)}`
    );
  } finally {
    model.refusal = undefined;
  }
}

function onlyInATerminal(isTerminal: boolean): void {
''')
t = t.rstrip("\n") + '''

export async function claudeThinksFirst(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await sideBySide(
    SENDERS.map((from) => () => thinksFirst(scenarios, dir, from)),
    1
  );
}

export async function claudeRequestFails(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  onlyInATerminal(isTerminal);
  await sideBySide(
    ([529, 400] as const).flatMap((status) =>
      SENDERS.map((from) => () => requestFails(scenarios, dir, from, status))
    ),
    1
  );
}
'''
n9[LB + f] = t

f = "host-records-options.ts"
t = g(f)
t = one(t, '''  { case: "handled", name: "ended-in-a-compaction", placement: ["local"] },
''', '''  { case: "handled", name: "ended-in-a-compaction", placement: ["local"] },
  { case: "handled", name: "model-thinks-first", placement: ["local"] },
  { case: "handled", name: "request-fails", placement: ["local"] },
''')
n9[LB + f] = t

f = "host-records-scenarios.ts"
t = g(f)
t = one(t, '''      "ended-in-a-compaction": claudeEndedInTheCompaction,
''', '''      "ended-in-a-compaction": claudeEndedInTheCompaction,
      "model-thinks-first": claudeThinksFirst,
      "request-fails": claudeRequestFails,
''')
t = one(t, '''  claudeLeftByTheConversation,
} from "./host-records-claude-early-end";
''', '''  claudeLeftByTheConversation,
  claudeRequestFails,
  claudeThinksFirst,
} from "./host-records-claude-early-end";
''')
n9[LB + f] = t
