import { afterAll, beforeAll, describe, expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { framesOf } from "../../../test/release-one-stack";
import { createStackHarness, running, stackEnabled } from "./stack-harness";

const harness = createStackHarness("direct-acts");
describe.skipIf(!stackEnabled)("release 1 direct posts on a local stack", () => {
  const {
    answerOfAttempt,
    expectTaken,
    attemptsOf,
    directPost,
    expectNoMessageRoute,
    recordedSince,
    repliesTo,
    row,
    session,
  } = harness;
  let { frames, stack } = harness;

  beforeAll(async () => {
    await harness.start();
    ({ frames, stack } = harness);
  }, 45_000);
  afterAll(() => harness.stop(), 10_000);

  row("c-direct-post: a post to S that names T reaches only S, and S's take succeeds", async () => {
    const mark = recordedSince(0).length;
    const s = session("S");
    const t = session("T");

    const post = await directPost(s.sid, { body: `Ask session:${t.sid} about the deploy too.` });

    await answerOfAttempt(post.id, `session:${s.sid}`);
    await expectTaken(post.id, "S");
    const attempts = await attemptsOf(post.id);
    expect(attempts.map((each) => each.target)).toEqual([`session:${s.sid}`]);
    expect(attempts[0]?.accepted_at).not.toBeNull();
    expect(framesOf(running(frames, "the frame capture"), t.sid, post.id)).toEqual([]);
    expectNoMessageRoute(mark, "the post that names T");
  });

  row(
    "c-direct-post: T's answers to S's post are refused at every answer route and store nothing",
    async () => {
      const s = session("S");
      const t = session("T");
      const dispatch = running(stack, "the Dispatch stack");
      const post = await directPost(s.sid, { body: `Which build is live ${randomUUID()}` });
      const answer = await answerOfAttempt(post.id, `session:${s.sid}`);
      const before = await repliesTo(post.id);
      const actor = { kind: "session", id: t.sid };

      for (const [route, input] of [
        [`/api/v1/comments/${post.id}/direct-replies`, { attempt: 1, body: "Mine." }],
        [
          `/api/v1/comments/${post.id}/direct-replies`,
          { attempt: 1, body: "Ran it.", command_outcome: "ran" },
        ],
        [`/api/v1/comments/${post.id}/reply`, { attempt: 1, body: "Mine." }],
        [`/api/v2/comments/${post.id}/replies`, { attempt: 1, body: "Mine." }],
        [`/api/v1/messages/${post.id}/reply`, { attempt: 1, body: "Mine." }],
        [`/api/v2/messages/${post.id}/replies`, { attempt: 1, body: "Mine." }],
      ] as const) {
        const refused = await fetch(`${dispatch.url}${route}`, {
          method: "POST",
          headers: {
            "Content-Type": "application/json",
            Authorization: `Bearer ${dispatch.token}`,
          },
          body: JSON.stringify({ ...input, actor }),
        });
        const text = await refused.text();
        expect(refused.status, `${route} ${JSON.stringify(input)}: ${text}`).toBe(403);
        expect(text, route).toContain("REPLY_FORBIDDEN");
      }

      expect(await repliesTo(post.id)).toEqual(before);
      const [attempt] = await attemptsOf(post.id);
      expect(attempt?.reply_id).toBe(answer.id);
    }
  );
});
