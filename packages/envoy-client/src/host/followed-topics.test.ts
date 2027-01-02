import { expect, setSystemTime, test } from "bun:test";
import { expandSubscriptionTopics } from "../transport";
import { FollowedTopics } from "./followed-topics";

const TOPIC = "notifications.team.deploys";
const WIDE = `${TOPIC}.>`;
const OTHER = "notifications.team.reviews";

function following(named: readonly string[]): FollowedTopics {
  const followed = new FollowedTopics();
  for (const topic of expandSubscriptionTopics(named)) followed.add(topic);
  followed.ask(named);
  return followed;
}

test.each([
  ["the wide form, asked for alone, ends both", [WIDE], [WIDE], [TOPIC, WIDE]],
  ["the wide form ends alone where the topic was asked for too", [TOPIC, WIDE], [WIDE], [WIDE]],
  ["the topic ends alone where both were asked for", [TOPIC, WIDE], [TOPIC], [TOPIC]],
  ["both end where both are named", [TOPIC, WIDE], [WIDE, TOPIC], [TOPIC, WIDE]],
  ["a short name counts as the full one", ["team.deploys", WIDE], ["team.deploys.>"], [WIDE]],
] as const)("a removal of %s", (_, asked, named, ended) => {
  expect([...following(asked).endedBy(named)].sort()).toEqual([...ended]);
});

test("a name in one spelling keeps the topic in the other one", () => {
  const issue = "notifications.dispatch.issue.CORE-2";
  const twin = "notifications.dispatch.issue.CORE.CORE-2";
  const followed = following([twin, `${issue}.>`]);
  expect(followed.endedBy([`${issue}.>`])).toEqual([`${issue}.>`, `${twin}.>`]);
  expect(followed.endedBy([issue])).toEqual([issue, twin]);
});

test("a topic whose name is known elsewhere stays when its wide form is removed", () => {
  const names = new Set([TOPIC]);
  const followed = new FollowedTopics([TOPIC, WIDE], (topic) => names.has(topic));
  expect(followed.endedBy([WIDE])).toEqual([WIDE]);
  expect(followed.endedBy([TOPIC])).toEqual([TOPIC]);
  names.clear();
  expect(followed.endedBy([WIDE])).toEqual([TOPIC, WIDE]);
});

test("a topic that was left keeps no name, so it goes with the wide form once that alone is asked for", () => {
  const followed = following([TOPIC, WIDE]);
  expect(followed.delete(TOPIC)).toBe(true);
  followed.add(TOPIC);
  expect(followed.asked()).toEqual([WIDE]);
  expect(followed.endedBy([WIDE])).toEqual([TOPIC, WIDE]);
  followed.clear();
  followed.add(WIDE);
  expect(followed.asked()).toEqual([]);
});

test("a topic that was left keeps the time of that, also where it is named again", () => {
  const followed = following([TOPIC]);
  try {
    for (const at of [1_000, 2_000]) {
      setSystemTime(at);
      for (const topic of [TOPIC, OTHER]) followed.delete(topic);
    }
  } finally {
    setSystemTime();
  }
  expect(followed.leaves()).toEqual(new Map([[TOPIC, 1_000]]));
});

test("only a followed topic takes a name, and only a new name is a change", () => {
  const followed = following([WIDE]);
  expect(followed.ask([OTHER])).toBe(false);
  expect(followed.ask([TOPIC])).toBe(true);
  expect(followed.ask([TOPIC, WIDE])).toBe(false);
  expect(followed.asked()).toEqual([WIDE, TOPIC]);
});

test("an unfollow takes back only a name from before it, and a name keeps the turn of its last ask", () => {
  const followed = following([TOPIC]);
  followed.ask([TOPIC], 3);
  followed.ask([TOPIC], 2);
  expect([followed.unask(TOPIC, 3), followed.asked()]).toEqual([false, [TOPIC]]);
  expect([followed.unask(TOPIC, 4), followed.asked()]).toEqual([true, []]);
  expect([followed.unask(TOPIC, 4), followed.unask(TOPIC)]).toEqual([false, false]);
});
