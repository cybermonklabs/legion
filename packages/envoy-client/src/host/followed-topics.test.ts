import { expect, test } from "bun:test";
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

const PULL_REQUEST = "notifications.github.acme.widgets.pr.7";
const CHECKS = `${PULL_REQUEST}.checks`;
const COMMENTS = `${PULL_REQUEST}.comment`;
const EVERY = `${PULL_REQUEST}.>`;

test("a follow of a pull request's topic adds the pull request, and only that is new", () => {
  const followed = new FollowedTopics();
  const inbox = "notifications.agent.ses_a";
  expect(followed.follow([CHECKS], inbox).fresh).toEqual([PULL_REQUEST, CHECKS]);
  expect(followed.follow([EVERY], inbox)).toEqual({
    requested: [PULL_REQUEST, EVERY],
    followedBefore: new Set([PULL_REQUEST]),
    fresh: [EVERY],
  });
});

test.each([
  ["its one topic ends it too", [CHECKS], [CHECKS], [PULL_REQUEST, CHECKS]],
  ["a topic ends alone while another topic of it stays", [CHECKS, COMMENTS], [CHECKS], [CHECKS]],
  ["a topic ends alone while its wide form stays", [CHECKS, EVERY], [CHECKS], [CHECKS]],
  ["the wide form ends alone while a topic stays", [CHECKS, EVERY], [EVERY], [EVERY]],
  [
    "it ends with the last of its topics",
    [CHECKS, COMMENTS],
    [CHECKS, COMMENTS],
    [PULL_REQUEST, COMMENTS, CHECKS],
  ],
  ["its own name keeps it", [PULL_REQUEST, CHECKS], [CHECKS], [CHECKS]],
  [
    "a topic of another pull request leaves it",
    [CHECKS, `${PULL_REQUEST}0.checks`],
    [CHECKS],
    [PULL_REQUEST, CHECKS],
  ],
] as const)("the pull request of a removed topic: %s", (_, asked, named, ended) => {
  expect([...following(asked).endedBy(named)].sort()).toEqual([...ended].sort());
});

test("an old restored wildcard request leaves its base off until a new part is requested", () => {
  const followed = new FollowedTopics([EVERY]);
  followed.blockRemovedPullRequestBases([PULL_REQUEST], [PULL_REQUEST], 20);
  followed.ask([EVERY], 10);
  expect(followed.blockedPullRequestBases.has(PULL_REQUEST)).toBe(true);
  expect([...followed]).toEqual([EVERY]);
  const added = followed.follow([CHECKS], "notifications.agent.ses_a", 30);
  followed.ask([CHECKS], 30, 30);
  expect(added.fresh).toEqual([PULL_REQUEST, CHECKS]);
  expect(followed.blockedPullRequestBases.has(PULL_REQUEST)).toBe(false);
});

test("a Dispatch wildcard removal is distinct from a base opt-out", () => {
  const followed = following([EVERY]);
  followed.blockRemovedPullRequestBases([EVERY], [EVERY, PULL_REQUEST], 20);
  expect(followed.blockedPullRequestBases.size).toBe(0);
});
