import { afterAll, beforeAll, describe, expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { until } from "@legion/test-fixtures/wait";
import { bringsAsOwnTurn, newInputText } from "../../../test/release-one-stack";
import { createStackHarness, type Post, running, stackEnabled } from "./stack-harness";

/** What each row is owed of the lane's time: it waits on two cards and on a side question. */
const OLDER_ROW_BUDGET_MS = 6_000;

const harness = createStackHarness("older-plugins");
describe.skipIf(!stackEnabled)("release 1 and the older plugins on a local stack", () => {
  const {
    answerOfAttempt,
    attemptsOf,
    claude,
    directPost,
    expectNoMessageRoute,
    recordedSince,
    row,
    session,
    stand,
    takingTurn,
    turnsOf,
    wrote,
  } = harness;

  beforeAll(() => harness.start());
  afterAll(() => harness.stop(), 5_000);

  /** Asserts that session `label`, on the older plugin, shows a Send and an Aside of release 1 as
   *  cards, runs a side question, whose answer Dispatch stores on it, and refuses none of them. */
  async function takesWhatItCanRead(label: string, sid: string): Promise<void> {
    const mark = recordedSince(0).length;
    const turnMark = stand().turns.length;
    const question = `Which flag gates the canary ${randomUUID()}`;
    const said = `The side answer of ${label} ${randomUUID()}`;
    stand().answer((turn) =>
      turn.label === label && newInputText(turn).includes(question)
        ? [{ type: "text", text: said }]
        : undefined
    );

    const cards: Post[] = [];
    for (const delivery of ["steer", "aside"]) {
      const post = await directPost(sid, {
        body: `Check the canary, sent as ${delivery} ${randomUUID()}`,
        delivery,
      });
      await takingTurn(label, turnMark, post.body);
      cards.push(post);
    }
    const asked = await directPost(sid, { body: question, delivery: "btw" });
    const answer = await answerOfAttempt(asked.id, `session:${sid}`);

    for (const { id, body } of cards) {
      expect(
        turnsOf(label, turnMark).filter((turn) => bringsAsOwnTurn(turn, id, body)).length,
        `${label}'s requests that bring "${body}" as the person's own words`
      ).toBe(0);
    }
    expect(answer).toMatchObject({
      body: said,
      author: { kind: "session", id: sid },
      direct_session_id: sid,
      reply_to: asked.id,
    });
    expect(wrote(mark, `/api/v1/comments/${asked.id}/reply`)).toHaveLength(1);

    const posts = [...cards, asked];
    for (const { id } of posts) {
      await until(`the attempt of ${id} to settle`, async () =>
        (await attemptsOf(id)).every((each) => each.state !== "pending") ? true : undefined
      );
      expect(await attemptsOf(id), `the attempts of ${id}`).toMatchObject([
        { attempt: 1, session_id: sid, state: "sent", error: null, accepted_at: null },
      ]);
    }
    expect(
      recordedSince(mark)
        .filter(
          (request) =>
            request.status >= 400 && posts.some(({ id }) => request.path.includes(`/${id}`))
        )
        .map((request) => `${request.status} ${request.method} ${request.path}`),
      `the requests of ${label} on the three posts that Dispatch refused`
    ).toEqual([]);
    expectNoMessageRoute(mark, `${label} on the older plugin`);
  }

  row(
    "c-one-frame-family: O (Oh My Pi on the older plugin) shows a steer and an aside of a direct post as cards, refuses none, and its answer to a side question is stored on the post",
    () => takesWhatItCanRead("O", session("O").sid),
    OLDER_ROW_BUDGET_MS
  );

  row(
    "c-one-frame-family: K (Claude Code on the older plugin) shows a steer and an aside of a direct post as cards, refuses none, and its answer to a side question is stored on the post",
    () => takesWhatItCanRead("K", running(claude.get("K"), "Claude Code session K").sid),
    OLDER_ROW_BUDGET_MS
  );
});
