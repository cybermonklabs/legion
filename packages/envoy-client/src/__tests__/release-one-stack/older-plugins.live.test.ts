import { afterAll, beforeAll, describe, expect } from "bun:test";
import { randomUUID } from "node:crypto";
import path from "node:path";
import { until } from "@legion/test-fixtures/wait";
import { bringsAsOwnTurn, newInputText, shellStep } from "../../../test/release-one-stack";
import { createStackHarness, type Post, running, stackEnabled } from "./stack-harness";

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

  row(
    "an edit-message that O runs from a plugin of the message commands is refused, and O reads the route that took its place",
    async () => {
      const mark = recordedSince(0).length;
      const post = randomUUID();
      const manifest = path.join(
        running(process.env["TEST_SRCDIR"], "TEST_SRCDIR"),
        running(
          process.env["BUN_RUNNER_RUNFILE_ONLY_RELEASE_ONE_MESSAGE_COMMANDS_MANIFEST"],
          "BUN_RUNNER_RUNFILE_ONLY_RELEASE_ONE_MESSAGE_COMMANDS_MANIFEST"
        )
      );
      const command = path.join(path.dirname(manifest), "bin", "dispatch");
      const asked = `Correct the note ${randomUUID()}.`;
      stand().answer((turn) =>
        turn.label === "O" && !turn.afterTool && newInputText(turn).includes(asked)
          ? [shellStep("omp", `'${command}' edit-message --message ${post} --body 'Corrected.'`)]
          : undefined
      );

      await session("O").prompt(asked);

      await until("O's turn that reads the refusal", () =>
        stand().turns.find(
          (turn) =>
            turn.label === "O" &&
            turn.afterTool &&
            newInputText(turn).includes(
              `API_ROUTE_ENDED: Dispatch no longer serves PATCH /api/v2/messages/${post}. Use PATCH /api/v2/comments/{id} in its place.`
            )
        )
      );
      expect(
        recordedSince(mark)
          .filter((request) => request.path.includes(post))
          .map((request) => `${request.status} ${request.method} ${request.path}`)
      ).toEqual([`410 PATCH /api/v2/messages/${post}`]);
    },
    OLDER_ROW_BUDGET_MS
  );
});
