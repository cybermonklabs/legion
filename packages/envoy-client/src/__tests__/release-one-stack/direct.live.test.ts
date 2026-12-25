import { afterAll, beforeAll, describe, expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { until } from "@legion/test-fixtures/wait";
import { framesOf, listenerGet, startClaudeSession } from "../../../test/release-one-stack";
import { createStackHarness, LEGION_TEST_CLAUDE, running, stackEnabled } from "./stack-harness";

/** What the first row is owed of the lane's time: Claude Code session U starts inside it. */
const U_START_BUDGET_MS = 12_000;

const harness = createStackHarness("direct");
describe.skipIf(!stackEnabled)("release 1 direct posts on a local stack", () => {
  const { attemptsOf, claude, cleanup, directPost, expectNoMessageRoute, recordedSince, row } =
    harness;
  let { frames, model, plugin, sessionStack } = harness;

  beforeAll(async () => {
    await harness.start();
    ({ frames, model, plugin, sessionStack } = harness);
  });
  afterAll(() => harness.stop(), 5_000);

  row(
    "c-message-acts: a post to an unknown session reaches it on register",
    async () => {
      const mark = recordedSince(0).length;
      const unknown = randomUUID();
      const body = `For a session that has not started ${randomUUID()}`;

      const post = await directPost(unknown, { body });
      const queued = await until("the post's attempt to be queued", async () =>
        (await attemptsOf(post.id)).find((each) => each.state === "queued")
      );
      expect(queued).toMatchObject({ session_id: unknown });

      const u = await startClaudeSession(
        running(LEGION_TEST_CLAUDE, "LEGION_TEST_CLAUDE"),
        plugin,
        "U",
        unknown,
        running(sessionStack, "the session stack"),
        cleanup
      );
      claude.set("U", u);
      await until("a turn of U that holds the queued post", () =>
        running(model, "the stand-in model").turns.some(
          (turn) =>
            turn.label === "U" && JSON.stringify(turn.request.body.messages ?? null).includes(body)
        )
      );
      expectNoMessageRoute(mark, "the post to an unknown session");
    },
    U_START_BUDGET_MS
  );

  row("c-message-acts: a switch to a stopped session fails and is not queued", async () => {
    const mark = recordedSince(0).length;
    let u = claude.get("U");
    if (u === undefined) {
      u = await startClaudeSession(
        running(LEGION_TEST_CLAUDE, "LEGION_TEST_CLAUDE"),
        plugin,
        "U",
        randomUUID(),
        running(sessionStack, "the session stack"),
        cleanup
      );
      claude.set("U", u);
    }
    await u.end();
    const listening = running(sessionStack, "the session stack");
    await until("U to be stopped at the listener", async () => {
      const answer = await listenerGet(listening, `/v1/registry/${encodeURIComponent(u.sid)}`);
      return answer.status === 404;
    });

    const post = await directPost(u.sid, {
      body: "/model standin/standin-model",
      connected_only: true,
    });

    const attempt = await until("the switch's attempt to settle", async () =>
      (await attemptsOf(post.id)).find((each) => each.state !== "pending")
    );
    expect(attempt).toMatchObject({
      state: "failed",
      connected_only: "connected_only",
      envelope_id: null,
    });
    expect(framesOf(running(frames, "the frame capture"), u.sid, post.id)).toEqual([]);
    expectNoMessageRoute(mark, "the switch to a stopped session");
  });
});
