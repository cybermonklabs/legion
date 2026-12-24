import { afterAll, beforeAll, describe, expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { until } from "@legion/test-fixtures/wait";
import { framesOf } from "../../../test/release-one-stack";
import {
  type Attempt,
  createStackHarness,
  type Post,
  running,
  stackEnabled,
} from "./stack-harness";

const harness = createStackHarness("message-acts");
describe.skipIf(!stackEnabled)("release 1 direct posts on a local stack", () => {
  const {
    answerOfAttempt,
    expectTaken,
    attemptsOf,
    directPost,
    expectNoMessageRoute,
    live,
    postOf,
    recordedSince,
    row,
    session,
    wrote,
  } = harness;
  let { frames, issue } = harness;

  beforeAll(async () => {
    await harness.start();
    ({ frames, issue } = harness);
  }, 45_000);
  afterAll(() => harness.stop(), 10_000);

  row("c-message-acts: a direct post carries its urgency", async () => {
    const mark = recordedSince(0).length;
    const t = session("T");

    const post = await directPost(t.sid, {
      body: `Urgent: the deploy is stuck ${randomUUID()}`,
      urgency: "high",
    });

    const [attempt] = await attemptsOf(post.id);
    expect(attempt).toMatchObject({ urgency: "high" });
    const [frame] = await until("the urgent post's frame on T's subject", () => {
      const found = framesOf(running(frames, "the frame capture"), t.sid, post.id);
      return found.length > 0 ? found : undefined;
    });
    expect(frame?.event?.payload.deliveries).toMatchObject([{ urgency: "high" }]);
    expectNoMessageRoute(mark, "the urgent post");
  });

  row("c-message-acts: a command post records its outcome", async () => {
    const mark = recordedSince(0).length;
    const t = session("T");
    const marker = randomUUID();

    const post = await directPost(t.sid, { body: `!echo ran-${marker}` });

    const answer = await answerOfAttempt(post.id, `session:${t.sid}`);
    expect(answer.body).toContain(`ran-${marker}`);
    const [attempt] = await attemptsOf(post.id);
    expect(attempt).toMatchObject({ command_outcome: "ran" });
    expect(wrote(mark, `/api/v1/comments/${post.id}/direct-replies`)).toHaveLength(1);
    expectNoMessageRoute(mark, "the command post");
  });

  row("c-message-acts: a retry in another mode opens a new attempt", async () => {
    const mark = recordedSince(0).length;
    const t = session("T");
    const post = await directPost(t.sid, { body: `Check the queue depth ${randomUUID()}` });
    await answerOfAttempt(post.id, `session:${t.sid}`);

    const retried = await live.asPerson<Attempt>("POST", `/api/v1/comments/${post.id}/deliveries`, {
      target: `session:${t.sid}`,
      delivery: "btw",
    });

    expect(retried).toMatchObject({ attempt: 2, delivery: "btw" });
    await answerOfAttempt(post.id, `session:${t.sid}`, 2);
    expect((await attemptsOf(post.id)).map((each) => [each.attempt, each.delivery])).toEqual([
      [1, "steer"],
      [2, "btw"],
    ]);
    expect(
      framesOf(running(frames, "the frame capture"), t.sid, post.id).map(
        (frame) => frame.delivery?.mode
      )
    ).toEqual(["steer", "btw"]);
    expectNoMessageRoute(mark, "the retry in another mode");
  });

  row("c-message-acts: an edit and a delete of a taken post are refused", async () => {
    const mark = recordedSince(0).length;
    const t = session("T");
    const body = `Roll back the canary ${randomUUID()}`;
    const post = await directPost(t.sid, { body });
    await answerOfAttempt(post.id, `session:${t.sid}`);
    await expectTaken(post.id, "T");
    expect((await attemptsOf(post.id))[0]?.accepted_at).not.toBeNull();

    await expect(
      live.asPerson("PATCH", `/api/v1/comments/${post.id}`, { body: "Something else." })
    ).rejects.toThrow(/: 4\d\d /);
    await expect(live.asPerson("DELETE", `/api/v1/comments/${post.id}`)).rejects.toThrow(
      /: 4\d\d /
    );

    expect(await postOf(post.id)).toMatchObject({ body, deleted_at: null });
    expectNoMessageRoute(mark, "the edit and delete of a taken post");
  });

  row(
    "c-message-acts: an issue comment's edit and delete by its author change the post and its history",
    async () => {
      const mark = recordedSince(0).length;
      const comment = await live.asPerson<Post>("POST", `/api/v1/issues/${issue}/comments`, {
        body: `A note on the plan ${randomUUID()}`,
      });

      await live.asPerson("PATCH", `/api/v1/comments/${comment.id}`, { body: "The note, edited." });
      expect(await postOf(comment.id)).toMatchObject({ body: "The note, edited." });
      await live.asPerson("DELETE", `/api/v1/comments/${comment.id}`);

      expect((await postOf(comment.id))?.deleted_at).not.toBeNull();
      const history = await live.asPerson<{ deleted_at: string | null; entries: unknown[] | null }>(
        "GET",
        `/api/v1/comments/${comment.id}/history`
      );
      expect(history.deleted_at).not.toBeNull();
      expect(history.entries?.length).toBeGreaterThanOrEqual(1);
      expectNoMessageRoute(mark, "the issue comment's edit and delete");
    }
  );
});
