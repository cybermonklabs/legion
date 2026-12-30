import { expect, test } from "bun:test";
import { followRefusal, RefusedFollows } from "./follow-answers";

test("a session that stops with its messages off names the stop, and no other tool is refused", () => {
  const both = { stopping: true, off: "no server" };
  expect(followRefusal("envoy_subscribe", both)).toBe(
    "this session is stopping, so it subscribes to nothing"
  );
  expect(followRefusal("envoy_list", both)).toBeUndefined();
});

test("each call that waits learns a refusal once, and one that ended or began later does not", async () => {
  const follows = new RefusedFollows();
  const waiting = Promise.withResolvers<void>();
  const failed = follows
    .during(async (refused) => {
      await Promise.reject(new Error("the call failed"));
      return refused;
    })
    .catch(() => undefined);
  await failed;
  const calls = ["first", "second"].map(() =>
    follows.during(async (refused) => {
      await waiting.promise;
      return [...refused];
    })
  );
  follows.refuse(["notifications.team.deploys"], "topic_not_in_project");
  const later = follows.during(async (refused) => [...refused]);
  waiting.resolve();
  const refusal = [["notifications.team.deploys", "topic_not_in_project"]];
  expect(await Promise.all([...calls, later])).toEqual([refusal, refusal, []] as never);
});
