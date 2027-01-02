import { afterAll, beforeAll, describe, expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { until } from "@legion/test-fixtures/wait";
import { z } from "zod";
import { commentCards, framesOf } from "../../../test/release-one-stack";
import {
  ASK_OPTIONS,
  ASK_QUESTION,
  type Attempt,
  createStackHarness,
  DEFINED_WORD,
  type Post,
  running,
  stackEnabled,
} from "./stack-harness";

const harness = createStackHarness("mentions-frames");
describe.skipIf(!stackEnabled)("release 1 mentions on a local stack", () => {
  const {
    answerOfAttempt,
    database,
    directPost,
    expectNoMessageRoute,
    live,
    recordedSince,
    row,
    session,
    stand,
    turnsOf,
    wrote,
  } = harness;
  let { frames, issue, role } = harness;

  beforeAll(async () => {
    await harness.start();
    ({ frames, issue, role } = harness);
  });
  afterAll(() => harness.stop(), 5_000);

  row(
    "c-one-frame-family: each kind of targeted delivery reaches its session as a comment frame and is answered at its route",
    async () => {
      const mark = recordedSince(0).length;
      const capture = running(frames, "the frame capture");
      const framesBefore = capture.frames.length;
      const t = session("T");
      const c = session("C");

      const mention = await live.asPerson<Post>("POST", `/api/v1/issues/${issue}/comments`, {
        body: `A mention for T ${randomUUID()}`,
        mentions: [{ target: `session:${t.sid}` }],
        delivery: "btw",
      });
      const roleMention = await live.asPerson<Post>("POST", `/api/v1/issues/${issue}/comments`, {
        body: `A mention for the reviewer ${randomUUID()}`,
        mentions: [{ target: `role:${role}` }],
        delivery: "btw",
      });
      const post = await directPost(t.sid, {
        body: `A side question for T ${randomUUID()}`,
        delivery: "btw",
      });
      const broadcast = await live.asPerson<{
        recipients: { session_id: string; message: { id: string } }[] | null;
      }>("POST", "/api/v2/broadcasts", {
        body: `A broadcast for T ${randomUUID()}`,
        delivery: "btw",
        session_ids: [t.sid],
      });
      const copy = running(
        broadcast.recipients?.find((recipient) => recipient.session_id === t.sid)?.message.id,
        "the broadcast's copy to T"
      );

      for (const [id, sid, target, route] of [
        [mention.id, t.sid, `session:${t.sid}`, `/api/v2/comments/${mention.id}/replies`],
        [roleMention.id, c.sid, `role:${role}`, `/api/v2/comments/${roleMention.id}/replies`],
        [post.id, t.sid, `session:${t.sid}`, `/api/v1/comments/${post.id}/direct-replies`],
        [copy, t.sid, `session:${t.sid}`, `/api/v1/comments/${copy}/direct-replies`],
      ] as const) {
        const answer = await answerOfAttempt(id, target);
        expect(answer.author, id).toMatchObject({ kind: "session", id: sid });
        expect(wrote(mark, route), route).toHaveLength(1);
        expect(
          framesOf(capture, sid, id).map((frame) => frame.event?.type),
          `the frames of ${id} on ${sid}'s subject`
        ).toEqual(["comment.created"]);
      }
      expect(
        capture.frames
          .slice(framesBefore)
          .filter((frame) => frame.event !== undefined && !frame.event.type.startsWith("comment."))
          .map((frame) => [frame.subject, frame.event?.type])
      ).toEqual([]);
      expectNoMessageRoute(mark, "the targeted deliveries");
    }
  );

  row(
    "c-agent-mention: a Retry of T's mention in the same mode and in another mode reaches T again each time",
    async () => {
      const mark = recordedSince(0).length;
      const turnMark = stand().turns.length;
      const t = session("T");
      const target = `session:${t.sid}`;
      const { id } = await live.asPerson<Post>("POST", `/api/v1/issues/${issue}/comments`, {
        body: `Look at the canary ${randomUUID()}`,
        mentions: [{ target }],
        delivery: "steer",
      });

      for (const [attempt, delivery] of [
        [1, "steer"],
        [2, "steer"],
        [3, "aside"],
      ] as const) {
        if (attempt > 1) {
          expect(
            await live.asPerson<Attempt>("POST", `/api/v1/comments/${id}/deliveries`, {
              target,
              delivery,
            })
          ).toMatchObject({ attempt, delivery });
        }
        await until(`T's card of attempt ${attempt}`, () =>
          turnsOf("T", turnMark).some((turn) =>
            commentCards(turn, id).some((card) => card.attempt === attempt)
          )
        );
      }

      expect(
        framesOf(running(frames, "the frame capture"), t.sid, id).map((frame) => [
          frame.delivery?.["attempt"],
          frame.delivery?.["mode"],
        ])
      ).toEqual([
        [1, "steer"],
        [2, "steer"],
        [3, "aside"],
      ]);
      expectNoMessageRoute(mark, "the Retries of T's mention");
    }
  );

  row(
    "c-one-frame-family: an Ask Rewrite side question and a Define side question reach the asking session as comment frames and are answered at direct-replies",
    async () => {
      const mark = recordedSince(0).length;
      const capture = running(frames, "the frame capture");
      const t = session("T");
      const sideQuestions = async (): Promise<string[]> =>
        (
          await database(
            (db) => db<{ id: string }[]>`
            select id::text from comments
            where direct_session_id = ${t.sid} and author->>'kind' = 'system'`
          )
        ).map(({ id }) => id);
      const Created = z.object({ id: z.string() });
      const ask = Created.parse(
        await live.asMachine("POST", `/api/v1/issues/${issue}/asks`, {
          question: ASK_QUESTION,
          options: ASK_OPTIONS,
          actor: { kind: "session", id: t.sid },
        })
      );
      const before = new Set(await sideQuestions());

      await live.asPerson("POST", `/api/v2/asks/${ask.id}/rewrites`);

      const question = await until("the Rewrite's side question to T", async () =>
        (await sideQuestions()).find((id) => !before.has(id))
      );
      const answer = await answerOfAttempt(question, `session:${t.sid}`);
      expect(answer.author).toMatchObject({ kind: "session", id: t.sid });
      expect(framesOf(capture, t.sid, question).map((frame) => frame.event?.type)).toEqual([
        "comment.created",
      ]);
      expect(wrote(mark, `/api/v1/comments/${question}/direct-replies`)).toHaveLength(1);

      const definition = Created.parse(
        await live.asPerson("POST", "/api/v2/definitions", {
          ask_id: ask.id,
          words: [DEFINED_WORD],
        })
      );

      await until("T's answer to the Define side question at direct-replies", () =>
        wrote(mark, `/api/v1/comments/${definition.id}/direct-replies`).length > 0
          ? true
          : undefined
      );
      expect(
        framesOf(capture, t.sid, definition.id).map((frame) => [
          frame.event?.type,
          frame.delivery?.["comment_id"],
        ])
      ).toEqual([["comment.created", definition.id]]);
      const left = await database(
        (db) => db<{ comments: number; events: number }[]>`
        select
          (select count(*)::int from comments where id::text = ${definition.id}) as comments,
          (select count(*)::int from events
           where payload->>'id' = ${definition.id} or payload->>'comment_id' = ${definition.id})
            as events`
      );
      expect(left[0], "the rows the Define side question and its answer left").toEqual({
        comments: 0,
        events: 0,
      });
      const Read = z.object({ agent: z.object({ state: z.string() }) });
      await until("the answer kept with the definition", async () =>
        Read.parse(await live.asPerson("GET", `/api/v2/definitions/${definition.id}`)).agent
          .state === "answered"
          ? true
          : undefined
      );
      expectNoMessageRoute(mark, "the Rewrite and Define side questions");
    }
  );
});
