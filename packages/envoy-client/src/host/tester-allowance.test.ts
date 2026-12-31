import { expect, test } from "bun:test";
import { FOLLOW_CLOCK_ALLOWANCE_MS } from "./follows";
import { createTopicTurns } from "./removals";

const TOPIC = "notifications.team.tester-allowance";
const FOLLOWED_AT = 1_000_000;

test("a removal counts as older than a follow only beyond the difference that two clocks may have", () => {
  const turns = createTopicTurns(() => FOLLOWED_AT);
  turns.follow([TOPIC]);

  expect({
    within: turns.isFollowedAfter(TOPIC, FOLLOWED_AT - FOLLOW_CLOCK_ALLOWANCE_MS),
    beyond: turns.isFollowedAfter(TOPIC, FOLLOWED_AT - FOLLOW_CLOCK_ALLOWANCE_MS - 1),
  }).toEqual({ within: false, beyond: true });
});

test("a follow that takes a restored topic's other spelling without a time keeps the restored time", () => {
  const turns = createTopicTurns(() => FOLLOWED_AT);
  turns.follow(["notifications.dispatch.issue.CORE-2"], FOLLOWED_AT);
  turns.follow(["notifications.dispatch.issue.CORE.CORE-2"], 0);

  expect(
    turns.isFollowedAfter("notifications.dispatch.issue.CORE-2", FOLLOWED_AT - FOLLOW_CLOCK_ALLOWANCE_MS - 1)
  ).toBe(true);
});
