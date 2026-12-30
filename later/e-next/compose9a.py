def one(text, a, b):
    assert text.count(a) == 1, (text.count(a), a[:160])
    return text.replace(a, b)


n9 = {}


def g(f):
    return n9.get(LB + f) or show(D8, LB + f)


# A
f = "host-records-claude-cut-off.ts"
t = g(f)
t = one(t, 'import type { Host } from "./host-records-host";', 'import { storesNotesLate } from "./host-records-claude-version";\nimport type { Host } from "./host-records-host";')
t = one(t, 'const WITHDRAWAL_NOTE = "The person withdrew ";', 'const WITHDRAWAL_NOTE = "The person withdrew ";\nconst GIVEN_MS = 5_000;')
t = one(t, '''    await until("Claude Code to hold both messages for its running turn", async () => {
      const seen = unspaced(`${await host.file("output")}${await host.file("transcript")}`);
      return [own, other].every((words) => seen.includes(unspaced(words))) ? true : undefined;
    });
''', '''    const visible = async (): Promise<string[]> => {
      const seen = unspaced(`${await host.file("output")}${await host.file("transcript")}`);
      return [own, other].filter((words) => seen.includes(unspaced(words)));
    };
    if (storesNotesLate(scenarios.rig.claudeVersion)) {
      await Bun.sleep(GIVEN_MS);
      for (const delivery of deliveries) relay.assertHeld(delivery);
      record(join(host.dir, "cut-off.jsonl"), { at: Date.now(), end, visible: await visible() });
    } else
      await until("Claude Code to hold both messages for its running turn", async () =>
        (await visible()).length === 2 ? true : undefined
      );
''')
n9[LB + f] = t

# B
f = "host-records-relay-wire.ts"
t = g(f)
t = one(t, '''  delivery(session: string, marker: string, since = 0): Promise<Json> {
    return until(`the actual relay frame for ${marker}`, () => {
      if (this.failure) throw this.failure;
      return this.deliveries
        .slice(since)
        .find((row) => row.session === session && row.data.includes(marker));
    });
  }''', '''  delivery(session: string, marker: string, since = 0, ms?: number): Promise<Json> {
    return until(
      `the actual relay frame for ${marker}`,
      () => {
        if (this.failure) throw this.failure;
        return this.deliveries
          .slice(since)
          .find((row) => row.session === session && row.data.includes(marker));
      },
      ms
    );
  }''')
n9[LB + f] = t
f = "host-records-later-copies.ts"
t = g(f)
t = one(t, 'const LATER_MAIL_MS = 45_000;', '''const LATER_MAIL_MS = 45_000;
/** Up to four messages stand before the later one, and each waits 20 s for a Dispatch that does not answer. */
const BEHIND_LATE_MAIL_MS = 110_000;
/** Longer than the five minutes after which Dispatch sends what its first try missed. */
const COMMENT_MS = 330_000;''')
t = one(t, '''    async () => ((await session.rows(after)).length === 1 ? true : undefined),
    LATER_MAIL_MS
  );''', '''    async () => ((await session.rows(after)).length === 1 ? true : undefined),
    BEHIND_LATE_MAIL_MS
  );''')
t = one(t, '''  const first = await relay.delivery(target, old, floor);
  await relay.done(first);
  assert.equal((await session.rows(old)).length, 1, "The person's comment did not show once");''', '''  const first = await relay.delivery(target, old, floor, COMMENT_MS);
  await relay.done(first);
  assert.equal((await session.rows(old)).length, 1, "The person's comment did not show once");''')
t = one(t, '  if (duplicate !== true) return relay.delivery(target, comment.corrected, floor);', '  if (duplicate !== true)\n    return relay.delivery(target, comment.corrected, floor, COMMENT_MS);')
t = one(t, '''  const { relay, id: target } = session;
  const floor = relay.deliveries.length;
  const { attempt, duplicate } = await relay.retryPerson(message, mode);''', '''  const { relay, id: target } = session;
  await relay.offers(target, mode);
  const floor = relay.deliveries.length;
  const { attempt, duplicate } = await relay.retryPerson(message, mode);''')
# A command right after a Stop does not run until the person has written something else.
t = one(t, '''  const taken = session.works === undefined ? undefined : await takenBack(session, session.works, words);
''', '''  const taken = session.works === undefined ? undefined : await takenBack(session, session.works, words);
  if (taken !== undefined) {
    const between = tag("after-the-stop");
    const next = await send(session, between, "steer");
    await relay.done(next.delivery);
    await until(
      "the released build to show a message after the Stop",
      async () => ((await session.rows(between)).length === 1 ? true : undefined),
      120_000
    );
  }
''')
n9[LB + f] = t

# The Claude pin, as main reads it.
p9 = "scripts/e2e/host-records-pod-kind.sh"
main_line = [x for x in show(head, p9).splitlines() if ".claude-code-pin" in x][0]
old_line = [x for x in show(D8, p9).splitlines() if "does not pin Claude Code" in x][0]
n9[p9] = one(show(D8, p9), old_line, main_line)

# The released build keeps no record of a message.
f = "host-records-claude-later-copies.ts"
t = g(f)
t = one(t, '''      await handled(scenarios, host, `after-try-${count}`);
''', '''      const between = tag(`after-try-${count}`);
      const mark = relay.deliveries.length;
      await relay.publish(host.id, between);
      await relay.done(await relay.delivery(host.id, between, mark));
      await scenarios.shown(host, between);
      await Bun.sleep(HANDED_OVER_MS);
''')
print("still used:", [line.strip() for line in t.splitlines() if "handled" in line][:12])
n9[LB + f] = t

# C
f = "host-records-claude-handled.ts"
t = g(f)
t = one(t, '''      name: "before-question",
      hold: "findRow",''', '''      name: "before-question",
      holds: ["findRow"],''')
t = one(t, '''      name: "before-answer",
      hold: undefined,''', '''      name: "before-answer",
      holds: [],''')
t = one(t, '''      name: "answered-unrecorded",
      hold: "append",''', '''      name: "answered-unrecorded",
      holds: ["append"],''')
t = one(t, '''    {
      name: "recorded-unsettled",
      hold: "after-append",''', '''    {
      name: "answered-and-owed",
      holds: ["after-append", "append"],
      asked: 1,
      answers: 1,
      recorded: 0,
      end: "answered-side-question",
    },
    {
      name: "recorded-unsettled",
      holds: ["after-append", "append", "after-append"],''')
t = one(t, '''    const from = jsonl(await host.file("events")).length;
    if (cut.hold === "findRow") await host.control(cut.hold);
    else model.hold(words);''', '''    let from = jsonl(await host.file("events")).length;
    const [firstHold] = cut.holds;
    if (cut.asked === 0 && firstHold !== undefined) await host.control(firstHold);
    else model.hold(words);''')
t = one(t, '''    if (cut.asked > 0 && cut.hold) {
      await host.control(cut.hold, "hold", eventId);
      model.release(words);
    }
    if (cut.hold) await scenarios.boundary(host, cut.hold, from, eventId);
''', '''    if (cut.asked > 0 && firstHold !== undefined) {
      await host.control(firstHold, "hold", eventId);
      model.release(words);
    }
    for (const [index, operation] of cut.holds.entries()) {
      if (index > 0) {
        from = jsonl(await host.file("events")).length;
        await host.control(operation, "hold", eventId);
      }
      await scenarios.boundary(host, operation, from, eventId);
    }
    await until("the answer that the plugin sends before the cut", async () =>
      (await answers(id)) >= cut.answers ? true : undefined
    );
''')
assert "cut.hold " not in t and "cut.hold)" not in t and "cut.hold," not in t
n9[LB + f] = t

# D
f = "host-records-line-stops-nothing.ts"
t = g(f)
t = one(t, '''  /** Where the agent reads a notice only at a tool call. */''', '''  /** Where the host stores a line that comes during a turn only with the request that carries it. */
  readonly storesLate?: true;
  /** Where the agent reads a notice only at a tool call. */''')
t = one(t, '''  assert(
    after.length <= forAMessage,
    `The end of the outage brought ${after.length} requests, and the message alone brings ${forAMessage}`
  );''', '''  const most = forAMessage + (session.isCard === true ? 1 : 0);
  assert(
    after.length <= most,
    `The end of the outage brought ${after.length} requests, and the message with a card brings ${most}`
  );''')
t = one(t, '''  await lineComes(session, past.began);
  await Bun.sleep(STAYS_MS);
  const meanwhile''', '''  if (session.storesLate === true)
    await Bun.sleep(Math.max(0, outage.askedAt + TOLD_AFTER_MS + LATE_MS - Date.now()));
  else await lineComes(session, past.began);
  await Bun.sleep(STAYS_MS);
  const meanwhile''')
t = one(t, 'const STAYS_MS = 20_000;', 'const STAYS_MS = 20_000;\nconst LATE_MS = 30_000;')
n9[LB + f] = t
f = "host-records-scenarios.ts"
t = g(f)
t = one(t, '''      ...(isTerminal ? {} : { isCard: true }),
    };
  }''', '''      ...(isTerminal ? {} : { isCard: true }),
      ...(isTerminal && storesNotesLate(this.rig.claudeVersion) ? { storesLate: true } : {}),
    };
  }''')
n9[LB + f] = t

# E
f = "host-records-terminal.ts"
t = g(f)
t = one(t, '''  const events = jsonl(await host.file("events")).slice(from);
  const before = events.find(''', '''  const read = async (): Promise<Json[]> => jsonl(await host.file("events")).slice(from);
  const isAfter = (event: Json): boolean =>
    event.operation === "mod-after-next" && event.uuid === uuid;
  for (const end = Date.now() + 10_000; Date.now() < end && !(await read()).some(isAfter); )
    await Bun.sleep(100);
  const events = await read();
  const before = events.find(''')
t = one(t, '''  const after = events.find((event) => event.operation === "mod-after-next" && event.uuid === uuid);''', '''  const after = events.find(isAfter);''')
n9[LB + f] = t
print("terminal.ts imports:", t.split('} from "./host-records-runtime"')[0].split("import {")[-1].split())

# F
f = "host-records-claude-retry-stop.ts"
t = g(f)
t = one(t, '''  readonly attempt?: number;
  readonly times: number;
}
interface SeenRow''', '''  readonly attempt?: number;
  readonly times: number;
  /** Whether it stands in the plugin's prompt that quotes what the agent has not read. */
  readonly isQuoted?: true;
}
interface SeenRow''')
t = one(t, '''function sentAs({ data }: Json)''', '''/** The texts of a request. A card that was pasted into a pane lies in several blocks, and each later one starts with two spaces. */
function requestTexts(messages: readonly Json[]): string[] {
  return messages.flatMap(({ content }) => {
    if (!Array.isArray(content)) return strings(content);
    const texts: string[] = [];
    let isAfterText = false;
    for (const block of content as Json[]) {
      const isText = block.type === "text";
      if (isText && isAfterText && block.text.startsWith("  "))
        texts.push(`${texts.pop()}\\n${block.text}`);
      else texts.push(...(isText ? [block.text as string] : strings(block)));
      isAfterText = isText;
    }
    return texts;
  });
}

function sentAs({ data }: Json)''')
t = one(t, '''): readonly Piece[] {
  return withoutNotices(value)''', '''): readonly Piece[] {
  const quote = quotesNotes(value) ? { isQuoted: true as const } : {};
  return withoutNotices(value)''')
t = one(t, '''      if (quoted?.[1] === id) return { form: "own-words", attempt: Number(quoted[2] ?? 1), times };''', '''      if (quoted?.[1] === id)
        return { form: "own-words", attempt: Number(quoted[2] ?? 1), times, ...quote };''')
t = one(t, '''        ? { form: "card", attempt: named ?? Number(CARD_ATTEMPT.exec(part)?.[1] ?? 1), times }
        : { form: "own-words", times };''', '''        ? {
            form: "card",
            attempt: named ?? Number(CARD_ATTEMPT.exec(part)?.[1] ?? 1),
            times,
            ...quote,
          }
        : { form: "own-words", times, ...quote };''')
t = one(t, 'const all = strings(input.messages);', 'const all = requestTexts(input.messages);')
t = one(t, '''/** How often one model request holds the words, of one attempt or of all. Each request repeats the conversation. */
function timesRead(seen: Observation, attempt?: number): number {
  return Math.max(
    0,
    ...seen.requests.map(({ pieces, mixed }) =>
      [...pieces, ...mixed]
        .filter((piece) => attempt === undefined || piece.attempt === attempt)''', '''/**
 * How often one model request holds the words, of one attempt or of all. Each request repeats the conversation.
 * The plugin's prompt can quote a card that Claude Code puts into the same request, and that quote is no second showing.
 */
function timesRead(seen: Observation, attempt?: number): number {
  return Math.max(
    0,
    ...seen.requests.map(({ pieces, mixed }) =>
      [...pieces, ...mixed]
        .filter(
          (piece, _, all) =>
            piece.isQuoted !== true ||
            !all.some((each) => each.isQuoted !== true && each.attempt === piece.attempt)
        )
        .filter((piece) => attempt === undefined || piece.attempt === attempt)''')
t = one(t, '  Refusal,\n  record,', '  quotesNotes,\n  Refusal,\n  record,')
n9[LB + f] = t
print(sorted(k.split("/")[-1] for k in n9))
