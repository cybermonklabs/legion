
def unsubscribed_while_it_follows(tree, D8):
    p=LB+"host-records-unsubscribe.ts"; x=tree[p] if p in tree else G("show",f"{D75}:{p}")
    x=one(x,'import { type Json, record, Refusal } from "./host-records-runtime";','import { type Json, record, Refusal, until } from "./host-records-runtime";')
    i=x.index("export const topicOf = (")
    x=x[:i]+"""type Save = "append" | "after-append";

/** A session of a build that can hold each save of its records, before it or right after it. */
export interface HeldSession extends FollowingSession {
  /** Starts a turn in which the agent follows the topic, and does not wait for its end. */
  asks(topic: string): Promise<unknown>;
  hold(operation: Save): Promise<void>;
  /** Each point that a save has reached, in order. */
  points(): Promise<Json[]>;
  records(): Promise<Json[]>;
}

"""+x[i:]
    x=x.rstrip("\n")+"""

/** The claim of the unsubscribe, the list of follows, and what the relay may save between them. */
const MOST_SAVES = 8;

/**
 * A person ends a follow, and while that is being saved the agent follows another issue. The list of follows for that waits behind
 * the save, and was made before it. The process dies once the list is saved. The ended follow stays ended, and the other one goes on.
 */
export async function unsubscribedWhileItFollows(host: HeldSession): Promise<void> {
  const { relay } = host;
  const ended = await relay.ensureIssue("UNSB", "Ended while the agent follows another one");
  const other = await relay.ensureIssue("UNSB", "Followed during that unsubscribe");
  const comment = async (issue: string, name: string): Promise<string> => {
    const words = `HOST-RECORDS-${name}-${randomUUID()}`;
    await relay.commentIssue(issue, words);
    return words;
  };
  const reached = async (operation: Save, from: number): Promise<{ ids: string[]; at: number }> =>
    until(`a save to reach ${operation}`, async () => {
      const points = await host.points();
      const at = points.findIndex((point, index) => index >= from && point.operation === operation);
      return at < 0 ? undefined : { ids: (points[at]!.recordIds ?? []) as string[], at };
    }, CARRIED_OUT_MS);

  await host.follow(topicOf(ended));
  await host.shown(await comment(ended, "before-the-request"));
  await Bun.sleep(QUIET_MS);
  const from = (await host.points()).length;
  await host.hold("append");
  await askToEnd(host, ended);
  let held = await reached("append", from);
  await host.asks(topicOf(other));
  let isRegistered = false;
  for (const end = Date.now() + 30_000; !isRegistered && Date.now() < end; await Bun.sleep(250))
    isRegistered = (await host.interests()).includes(topicOf(other));
  await Bun.sleep(QUIET_MS / 4);

  const saved: { kinds: string[]; follows: string[] }[] = [];
  const isListSaved = (): boolean =>
    saved.some(({ kinds }) => kinds.includes("removal")) &&
    saved.at(-1)!.kinds.join() === "follow-change";
  for (;;) {
    await host.hold("after-append");
    const { ids, at } = await reached("after-append", held.at + 1);
    const records = (await host.records()).filter(({ id }) => ids.includes(id));
    saved.push({
      kinds: records.map(({ kind }) => kind),
      follows: records.flatMap(({ payload }) => payload.added?.topics ?? []),
    });
    if (isListSaved()) break;
    if (saved.length === MOST_SAVES)
      throw new Refusal(`No list of follows was saved: ${JSON.stringify(saved)}`);
    await host.hold("append");
    held = await reached("append", at + 1);
  }
  await host.leave();
  await host.comeBack();

  const seen: Json = {
    isRegistered,
    saved,
    confirmedAfterMs: await confirmedAfterMs(host, ended),
    followsAtTheReport: await host.interests(),
  };
  const onTheEnded = await comment(ended, "after-the-kill");
  await host.shown(await comment(other, "after-the-kill-beside"));
  await Bun.sleep(QUIET_MS);
  Object.assign(seen, {
    follows: await host.interests(),
    rows: await host.rows(onTheEnded),
    listed: (await listed(host, ended)) ?? null,
  });
  record(join(host.dir, "unsubscribed-while-it-follows.jsonl"), { at: Date.now(), ...seen });
  if (!saved.at(-1)!.follows.includes(topicOf(other)))
    throw new Refusal(`The saved list is not the one for the other issue: ${JSON.stringify(seen)}`);
  assert(
    seen.confirmedAfterMs !== null,
    `Dispatch was never told that the follow ended: ${JSON.stringify(seen)}`
  );
  assert(
    seen.rows === 0 &&
      seen.listed === null &&
      ![...seen.followsAtTheReport, ...seen.follows].some((topic) => formsOf(ended).includes(topic)),
    `A follow that a person had ended is back after a kill: ${JSON.stringify(seen)}`
  );
  assert(
    formsOf(other).every((topic) => seen.follows.includes(topic)),
    `The follow of the other issue is gone: ${JSON.stringify(seen)}`
  );
}
"""
    tree[p]=x
    p=LB+"host-records-scenarios.ts"; s=tree[p]
    s=one(s,'import { unsubscribedByAPerson } from "./host-records-unsubscribe";','import { unsubscribedByAPerson, unsubscribedWhileItFollows } from "./host-records-unsubscribe";')
    i=s.index('        case "unsubscribed-by-a-person":\n'); j=s.index("        case ",i+20)
    s=s[:i]+"""        case "unsubscribed-by-a-person":
        case "unsubscribed-while-it-follows": {
          const session = {
            relay: this.relay,
            session: host.id,
            dir: host.dir,
            follow: (topic: string) => follow(this, host, topic),
            interests: () => interests(this, host),
            shown: (words: string) => this.shown(host, words),
            rows: async (words: string) =>
              matching(await host.stored("transcript"), host.id, words).length,
            leave: async () => {
              await host.kill();
              rmSync(join(host.root, "proof", "control.json"), { force: true });
            },
            comeBack: () => host.start(true),
          };
          if (schedule.name === "unsubscribed-by-a-person") {
            await unsubscribedByAPerson(session);
            break;
          }
          host.requireProofHook();
          await unsubscribedWhileItFollows({
            ...session,
            asks: (topic) => host.promptStarted(`HOST-RECORDS-FOLLOW:${topic}`),
            hold: (operation) => host.control(operation, "hold"),
            points: async () => jsonl(await host.file("events")),
            records: async () => hostRecords(await host.stored("records")),
          });
          break;
        }
"""+s[j:]
    tree[p]=s
    for p,l in ((LB+"host-records-options.ts",'  { case: "follows", name: "unsubscribed-by-a-person", placement: ["local"] },\n'),(LB+"host-records-pi-schedules.ts",'  { case: "follows", name: "unsubscribed-by-a-person", placement: ["local"] },\n')):
        s=tree[p] if p in tree else G("show",f"{D75}:{p}")
        tree[p]=one(s,l,l+l.replace("unsubscribed-by-a-person","unsubscribed-while-it-follows"))
