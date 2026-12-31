
def other_spelling(tree, D8):
    p_=LB+"host-records-unsubscribe.ts"; x_=tree[p_].rstrip("\n")+"""

/** The topic of an issue in the spelling that names its project too. */
const longTopicOf = (issue: string): string =>
  `notifications.dispatch.issue.${issue.slice(0, issue.lastIndexOf("-"))}.${issue}.>`;
const withBare = (topic: string): string[] => [topic, topic.slice(0, -2)];

/**
 * The session follows an issue in one spelling of its topic, and the person's request names the other one, since that is what the
 * listener has for the session. The driver writes it there while the session is away, for both spellings. The follow ends in each
 * case, also after another restart, and a follow that the agent makes after that stays.
 */
export async function unsubscribedInTheOtherSpelling(host: FollowingSession): Promise<void> {
  const { relay, session } = host;
  const kept = await relay.ensureIssue("UNSB", "Never ended");
  const pairs = [
    {
      issue: await relay.ensureIssue("UNSB", "Followed with the project"),
      followed: longTopicOf,
      named: topicOf,
    },
    {
      issue: await relay.ensureIssue("UNSB", "Followed without the project"),
      followed: topicOf,
      named: longTopicOf,
    },
  ];
  const comment = async (issue: string, name: string): Promise<string> => {
    const words = `HOST-RECORDS-${name}-${randomUUID()}`;
    await relay.commentIssue(issue, words);
    return words;
  };
  const comes = async (issue: string, name: string): Promise<void> => {
    await host.shown(await comment(issue, name));
  };
  const seen: Json = {};
  const note = (more: Json): void => {
    Object.assign(seen, more);
    record(join(host.dir, "unsubscribed-in-the-other-spelling.jsonl"), { at: Date.now(), ...more });
  };
  for (const [issue, topic] of [
    ...pairs.map(({ issue, followed }) => [issue, followed(issue)] as const),
    [kept, topicOf(kept)] as const,
  ]) {
    await host.follow(topic);
    await comes(issue, "before-the-request");
  }
  await Bun.sleep(QUIET_MS);
  note({ followsBefore: await host.interests() });

  await host.leave();
  const named: Json[] = [];
  for (const { issue, followed, named: other } of pairs) {
    const at = relay.rig.listener;
    await relay.post(at, "/v1/interests/subscribe", {
      session_id: session,
      topics: withBare(other(issue)),
    });
    await relay.post(at, "/v1/interests/unsubscribe", {
      session_id: session,
      topics: withBare(followed(issue)),
    });
    const follower = await listed(host, issue);
    named.push({ issue, topics: follower?.topics ?? null });
    const isOther = (topic: string): boolean => withBare(other(issue)).includes(topic);
    if (follower === undefined || !(follower.topics as string[]).map(inFull).every(isOther))
      throw new Refusal(`The page does not name the other spelling: ${JSON.stringify(named)}`);
    await askToEnd(host, issue);
  }
  note({ named });
  await host.comeBack();
  const confirmed = [];
  for (const { issue } of pairs) confirmed.push(await confirmedAfterMs(host, issue));
  note({ confirmed, followsAtTheReport: await host.interests() });

  const words: string[] = [];
  const look = async (name: string): Promise<Json> => {
    for (const { issue } of pairs) words.push(await comment(issue, name));
    await comes(kept, `${name}-beside`);
    await Bun.sleep(QUIET_MS);
    const rows = [];
    for (const each of words) rows.push(await host.rows(each));
    const onThePage = [];
    for (const { issue } of pairs) onThePage.push((await listed(host, issue)) !== undefined);
    return { rows, follows: await host.interests(), onThePage };
  };
  note({ afterTheReport: await look("after-the-report") });
  await host.leave();
  await host.comeBack();
  note({ afterARestart: await look("after-a-restart") });
  const looks = [seen.afterTheReport, seen.afterARestart] as Json[];
  const spellings = pairs.flatMap(({ issue }) =>
    [topicOf, longTopicOf].flatMap((spelled) => withBare(spelled(issue)))
  );
  assert(
    looks.every(
      ({ rows, follows, onThePage }) =>
        rows.every((count: number) => count === 0) &&
        !follows.some((topic: string) => spellings.includes(topic)) &&
        !onThePage.includes(true)
    ),
    `A follow that a person had ended goes on in the other spelling: ${JSON.stringify(seen)}`
  );
  assert(
    !confirmed.includes(null),
    `Dispatch was never told that a follow ended: ${JSON.stringify(seen)}`
  );
  assert(
    looks.every(({ follows }) => withBare(topicOf(kept)).every((topic) => follows.includes(topic))),
    `The follow that nobody ended is gone: ${JSON.stringify(seen)}`
  );
  for (const { issue, followed } of pairs) {
    await host.follow(followed(issue));
    await comes(issue, "followed-again");
  }
  await host.leave();
  await host.comeBack();
  await Bun.sleep(QUIET_MS);
  note({ followsAtTheEnd: await host.interests() });
  for (const { issue } of pairs) await comes(issue, "after-the-last-restart");
}

/** The page shows an issue's topic without the part that every topic shares. */
const inFull = (topic: string): string =>
  topic.startsWith("notifications.") ? topic : `notifications.dispatch.issue.${topic}`;
"""
    tree[p_]=x_+"\n"
    p_=LB+"host-records-scenarios.ts"; s_=tree[p_]
    s_=one(s_,'import { unsubscribedByAPerson, unsubscribedWhileItFollows } from "./host-records-unsubscribe";','import {\n  unsubscribedByAPerson,\n  unsubscribedInTheOtherSpelling,\n  unsubscribedWhileItFollows,\n} from "./host-records-unsubscribe";')
    s_=one(s_,'        case "unsubscribed-by-a-person":\n        case "unsubscribed-while-it-follows": {','        case "unsubscribed-by-a-person":\n        case "unsubscribed-in-the-other-spelling":\n        case "unsubscribed-while-it-follows": {')
    s_=one(s_,"          host.requireProofHook();\n          await unsubscribedWhileItFollows({","""          if (schedule.name === "unsubscribed-in-the-other-spelling") {
            await unsubscribedInTheOtherSpelling(session);
            break;
          }
          host.requireProofHook();
          await unsubscribedWhileItFollows({""")
    tree[p_]=s_
    for p_,l_ in ((LB+"host-records-options.ts",'  { case: "follows", name: "unsubscribed-by-a-person", placement: ["local"] },\n'),(LB+"host-records-pi-schedules.ts",'  { case: "follows", name: "unsubscribed-by-a-person", placement: ["local"] },\n'),(LB+"host-records-codex-schedules.ts",'  { host: "codex", case: "follows", name: "unsubscribed-by-a-person", placement: ["local"] },\n')):
        s_=tree[p_] if p_ in tree else G("show",f"{D78}:{p_}")
        tree[p_]=one(s_,l_,l_+l_.replace("unsubscribed-by-a-person","unsubscribed-in-the-other-spelling"))
    p_=LB+"host-records-codex-scenarios.ts"; s_=tree[p_] if p_ in tree else G("show",f"{D78}:{p_}")
    s_=one(s_,'import { unsubscribedByAPerson } from "./host-records-unsubscribe";','import { unsubscribedByAPerson, unsubscribedInTheOtherSpelling } from "./host-records-unsubscribe";')
    a_=s_.index('        case "follows/unsubscribed-by-a-person": {'); b_=s_.index("        case ",a_+20)
    c_=s_[a_:b_]
    c_=one(c_,'        case "follows/unsubscribed-by-a-person": {','        case "follows/unsubscribed-by-a-person":\n        case "follows/unsubscribed-in-the-other-spelling": {')
    c_=one(c_,"          await unsubscribedByAPerson({","          const unsubscribed = schedule.name === \"unsubscribed-by-a-person\"\n            ? unsubscribedByAPerson\n            : unsubscribedInTheOtherSpelling;\n          await unsubscribed({")
    tree[p_]=s_[:a_]+c_+s_[b_:]
