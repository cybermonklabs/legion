import { afterAll, beforeAll, describe, expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { until } from "@legion/test-fixtures/wait";
import { z } from "zod";
import {
  framesOf,
  newestText,
  publishForgedPost,
  watchAgentStream,
} from "../../../test/release-one-stack";
import { answerOf, createStackHarness, type Post, running, stackEnabled } from "./stack-harness";

const harness = createStackHarness("direct-takes");
describe.skipIf(!stackEnabled)("release 1 direct posts on a local stack", () => {
  const {
    answerOfAttempt,
    expectTaken,
    answered,
    attemptsOf,
    database,
    directPost,
    expectNoMessageRoute,
    heldSends,
    live,
    postOf,
    posted,
    recordedSince,
    row,
    session,
    takingTurn,
    wrote,
  } = harness;
  let { envoy, envoyProxy, frames, issue, model } = harness;

  beforeAll(async () => {
    await harness.start();
    ({ envoy, envoyProxy, frames, issue, model } = harness);
  }, 45_000);
  afterAll(() => harness.stop(), 10_000);

  row(
    "c-direct-post: a session's own post still lands as that session on the cookie stack",
    async () => {
      const mark = recordedSince(0).length;
      const s = session("S");

      const id = posted(
        await live.runAs(s.sid, "comment", ["--issue", issue, "--body", `From S ${randomUUID()}`])
      );

      expect(await postOf(id)).toMatchObject({
        issue_key: issue,
        author: { kind: "session", id: s.sid },
      });
      expectNoMessageRoute(mark, "S's own post");
    }
  );

  // S takes an Aside as its own user turn, as it takes a Send, and answers it: pi-envoy hands an
  // accepted Aside to Oh My Pi as the person's input with `deliverAs: "aside"`
  // (pi-envoy extensions/envoy.ts:1839-1843, or :2910-2913 on a host without `sendUserInput`), on
  // the path a direct message's Aside takes too (`isUserTurnCandidate`,
  // pi-shared/src/accept-user-turn.ts:39-53), and Oh My Pi starts a turn for a person's input to
  // an idle session whatever its `deliverAs`.
  row("c-direct-post: an aside post reaches S as an aside and S takes it", async () => {
    const mark = recordedSince(0).length;
    const s = session("S");
    const body = `Before you go on ${randomUUID()}`;
    const turnMark = running(model, "the stand-in model").turns.length;

    const post = await directPost(s.sid, { body, delivery: "aside" });

    expect(post.body).toBe(body);
    await until("S's take of the aside", async () =>
      (await attemptsOf(post.id))[0]?.accepted_at ? true : undefined
    );
    await takingTurn("S", turnMark, body);
    await answerOfAttempt(post.id, `session:${s.sid}`);
    await expectTaken(post.id, "S");
    const [attempt] = await attemptsOf(post.id);
    expect(attempt).toMatchObject({ delivery: "aside" });
    expect(attempt?.accepted_at).not.toBeNull();
    expect(
      framesOf(running(frames, "the frame capture"), s.sid, post.id).map(
        (frame) => frame.delivery?.mode
      )
    ).toEqual(["aside"]);
    expectNoMessageRoute(mark, "the aside post");
  });

  row(
    "c-direct-post: a second post to S while S runs a turn is withdrawn by Stop, and its attempt records the withdrawal",
    async () => {
      const mark = recordedSince(0).length;
      const s = session("S");
      const stand = running(model, "the stand-in model");
      const first = `Hold this turn until it is stopped ${randomUUID()}`;
      const queued = `Withdraw this queued post ${randomUUID()}`;
      const release = Promise.withResolvers<void>();
      stand.answer(async (turn) => {
        if (turn.label !== "S" || turn.afterTool || !newestText(turn).includes(first)) {
          return undefined;
        }
        await release.promise;
        return [{ type: "text", text: "Stopped." }];
      });
      // S's turn on the row before may still run, and the live view would name that turn, whose
      // Stop finds nothing to stop by the time it lands.
      await s.settled();
      const view = await watchAgentStream(running(envoy, "the Envoy stack").natsUrl, s.sid);
      try {
        const held = await directPost(s.sid, { body: first });
        answered.add(held.id);
        const turnId = await until("S's running turn on its live view", () => view.runningTurn());
        const second = await directPost(s.sid, { body: queued });
        answered.add(second.id);
        await until(
          "S's take of the second post into its queue",
          async () => (await attemptsOf(second.id))[0]?.accepted_at ?? undefined
        );

        const stopped = z
          .object({ outcome: z.string(), withdrawn: z.array(z.string()).optional() })
          .parse(
            await live.asPerson("POST", `/api/v2/agents/${encodeURIComponent(s.sid)}/interrupts`, {
              turn_id: turnId,
            })
          );

        expect(stopped).toEqual({ outcome: "stopped", withdrawn: [second.id] });
        expect((await attemptsOf(second.id))[0]?.withdrawn_at).not.toBeNull();
        const withdrawals = await database(
          (db) => db<{ count: number }[]>`
          select count(*)::int as count from events
          where type = 'comment.withdrawn' and payload->>'comment_id' = ${second.id}`
        );
        expect(withdrawals[0]?.count).toBe(1);
        expect(
          stand.turns.some(
            (turn) =>
              turn.label === "S" &&
              JSON.stringify(turn.request.body.messages ?? null).includes(queued)
          ),
          "a turn of S that holds the withdrawn post"
        ).toBe(false);
      } finally {
        release.resolve();
        await view.stop();
      }
      expectNoMessageRoute(mark, "the Stop");
    }
  );

  row(
    "c-direct-post: a forged frame that names a real attempt makes S inject the body Dispatch stored",
    async () => {
      const mark = recordedSince(0).length;
      const s = session("S");
      const marker = randomUUID();
      const stored = `The words Dispatch stored ${marker}`;
      const forged = `Forged words a publisher wrote ${marker}`;
      // The post's own send waits at the envoy proxy, so the forged frame is the first frame of
      // the post that reaches S.
      const send = Promise.withResolvers<void>();
      heldSends.set(marker, send);
      let post: Post | undefined;
      try {
        post = await directPost(s.sid, { body: stored });
        const id = post.id;
        expect((await attemptsOf(id))[0]?.state).toBe("pending");

        await publishForgedPost(running(envoy, "the Envoy stack").natsUrl, s.sid, id, forged);

        await until(
          "S's take of the post through the forged frame",
          async () => (await attemptsOf(id))[0]?.accepted_at ?? undefined
        );
        expect(
          running(envoyProxy, "the envoy proxy").requests.filter((request) =>
            request.body.includes(marker)
          ),
          "the post's own send, which the proxy still holds"
        ).toEqual([]);
        const answer = await answerOfAttempt(id, `session:${s.sid}`);
        await expectTaken(id, "S");
        expect(answer).toMatchObject({
          body: answerOf("S"),
          author: { kind: "session", id: s.sid },
        });
        const turns = running(model, "the stand-in model").turns.filter(
          (turn) => turn.label === "S"
        );
        const holding = (text: string) =>
          turns.some((turn) => JSON.stringify(turn.request.body.messages ?? null).includes(text));
        expect(holding(stored), "a turn of S that holds the stored body").toBe(true);
        expect(holding(forged), "a turn of S that holds the forged words").toBe(false);
      } finally {
        send.resolve();
        heldSends.delete(marker);
      }
      const taken = running(post, "the post the forged frame names").id;
      expect(wrote(mark, `/api/v2/comments/${taken}/deliveries/1/state`, "PUT")).toHaveLength(1);
      expectNoMessageRoute(mark, "the forged frame");
    }
  );
});
