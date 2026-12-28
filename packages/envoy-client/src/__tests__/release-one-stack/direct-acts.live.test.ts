import { afterAll, beforeAll, describe, expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { until } from "@legion/test-fixtures/wait";
import { framesOf, newInputText, shellStep } from "../../../test/release-one-stack";
import { createStackHarness, running, stackEnabled } from "./stack-harness";

const harness = createStackHarness("direct-acts");
describe.skipIf(!stackEnabled)("release 1 direct posts on a local stack", () => {
  const {
    answerOfAttempt,
    expectNotInjected,
    expectTaken,
    attemptsOf,
    directPost,
    directPosts,
    expectNoMessageRoute,
    live,
    recordedSince,
    repliesTo,
    row,
    session,
    stand,
    wrote,
  } = harness;
  let { frames, proxy, stack } = harness;

  beforeAll(async () => {
    await harness.start();
    ({ frames, proxy, stack } = harness);
  });
  afterAll(() => harness.stop(), 5_000);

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
    "c-direct-post: a broadcast to S whose text names T wakes S alone, and T has only what the person sent it",
    async () => {
      const mark = recordedSince(0).length;
      const turnMark = stand().turns.length;
      const s = session("S");
      const t = session("T");
      const before = await directPosts(t.sid);
      const body = `Ask [@T](dispatch://agent/${t.sid}) about the freeze ${randomUUID()}`;

      const broadcast = await live.asPerson<{
        recipients: { session_id: string; message: { id: string } }[] | null;
      }>("POST", "/api/v1/broadcasts", { body, delivery: "steer", session_ids: [s.sid] });

      expect(broadcast.recipients?.map((recipient) => recipient.session_id)).toEqual([s.sid]);
      const copy = running(broadcast.recipients?.[0], "the broadcast's copy to S").message.id;
      await answerOfAttempt(copy, `session:${s.sid}`);
      expect((await attemptsOf(copy)).map((each) => each.target)).toEqual([`session:${s.sid}`]);
      // T's answer to a later post of its own shows that T has read everything sent it before.
      const later = await directPost(t.sid, { body: `Is the freeze on ${randomUUID()}` });
      const answer = await answerOfAttempt(later.id, `session:${t.sid}`);
      expect((await directPosts(t.sid)).filter((id) => !before.includes(id))).toEqual([
        later.id,
        answer.id,
      ]);
      expect(
        running(frames, "the frame capture").frames.filter(
          (frame) => frame.session === t.sid && frame.event?.payload.body === body
        ),
        "the frames on T's subject that carry the broadcast"
      ).toEqual([]);
      expectNotInjected("T", turnMark, body, "the broadcast that names T");
      expectNoMessageRoute(mark, "the broadcast that names T");
    }
  );

  row(
    "c-direct-post: S answers a direct post and then writes a follow-up, which joins the conversation and leaves the attempt its first answer",
    async () => {
      const mark = recordedSince(0).length;
      const s = session("S");
      const post = await directPost(s.sid, { body: `How did the deploy go ${randomUUID()}` });
      const answer = await answerOfAttempt(post.id, `session:${s.sid}`);
      const said = `The deploy has ended ${randomUUID()}`;
      const asked = `Tell them how it ended ${randomUUID()}.`;
      stand().answer((turn) =>
        turn.label === "S" && !turn.afterTool && newInputText(turn).includes(asked)
          ? [shellStep("omp", `dispatch comment --reply-to ${post.id} --body '${said}'`)]
          : undefined
      );

      await s.settled();
      s.send({ type: "prompt", message: asked });

      const followUp = await until("S's follow-up", async () =>
        (await repliesTo(post.id)).find((reply) => reply.body === said)
      );
      expect(followUp).toMatchObject({
        author: { kind: "session", id: s.sid },
        direct_session_id: s.sid,
      });
      expect((await repliesTo(post.id)).map(({ id }) => id)).toEqual([answer.id, followUp.id]);
      expect((await attemptsOf(post.id)).map((each) => each.reply_id)).toEqual([answer.id]);
      await running(proxy, "the recording proxy").settled();
      expect(wrote(mark, `/api/v1/comments/${post.id}/direct-replies`)).toHaveLength(2);
      expectNoMessageRoute(mark, "S's answer and its follow-up");
    }
  );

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
