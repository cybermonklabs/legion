import { afterAll, beforeAll, describe, expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { until } from "@legion/test-fixtures/wait";
import {
  listenerGet,
  sessionStartList,
  startClaudeSession,
  timesIn,
} from "../../../test/release-one-stack";
import {
  answerOf,
  createStackHarness,
  LEGION_TEST_CLAUDE,
  type Post,
  running,
  stackEnabled,
} from "./stack-harness";

const CLAUDE_ROW_BUDGET_MS = 6_000;

const harness = createStackHarness("claude");
describe.skipIf(!stackEnabled)("release 1 Claude sessions on a local stack", () => {
  const {
    answerOfAttempt,
    expectTaken,
    attemptsOf,
    claude,
    cleanup,
    directPost,
    expectNoMessageRoute,
    live,
    mentionOf,
    recordedSince,
    row,
    stand,
    turnsOf,
    wrote,
  } = harness;
  let { issue, plugin, sessionStack } = harness;

  beforeAll(async () => {
    await harness.start();
    ({ issue, plugin, sessionStack } = harness);
  });
  afterAll(() => harness.stop(), 5_000);

  row(
    "c-direct-post: S2 (Claude Code) takes a direct post as its turn and answers it, a broadcast copy and an issue mention at their routes",
    async () => {
      const mark = recordedSince(0).length;
      const s2 = running(claude.get("S2"), "Claude Code session S2");

      const post = await directPost(s2.sid, { body: `Is the canary healthy ${randomUUID()}` });
      const postAnswer = await answerOfAttempt(post.id, `session:${s2.sid}`);
      await expectTaken(post.id, "S2");
      expect(postAnswer).toMatchObject({
        body: answerOf("S2"),
        author: { kind: "session", id: s2.sid },
      });
      expect((await attemptsOf(post.id))[0]?.accepted_at).not.toBeNull();

      const broadcast = await live.asPerson<{
        recipients: { session_id: string; message: { id: string } }[] | null;
      }>("POST", "/api/v2/broadcasts", {
        body: `Freeze merges for the release ${randomUUID()}`,
        delivery: "steer",
        session_ids: [s2.sid],
      });
      const copy = running(
        broadcast.recipients?.find((recipient) => recipient.session_id === s2.sid)?.message.id,
        "the broadcast's copy to S2"
      );
      s2.turn("Answer what you were sent.");
      const copyAnswer = await answerOfAttempt(copy, `session:${s2.sid}`);
      expect(copyAnswer.author).toMatchObject({ kind: "session", id: s2.sid });

      const mention = await live.asPerson<Post>("POST", `/api/v1/issues/${issue}/comments`, {
        body: `Which flag gates it ${randomUUID()}`,
        mentions: [{ target: `session:${s2.sid}` }],
        delivery: "btw",
      });
      const mentionAnswer = await answerOfAttempt(mention.id, `session:${s2.sid}`);
      expect(mentionAnswer.author).toMatchObject({ kind: "session", id: s2.sid });

      expect(wrote(mark, `/api/v1/comments/${post.id}/direct-replies`)).toHaveLength(1);
      expect(wrote(mark, `/api/v1/comments/${copy}/direct-replies`)).toHaveLength(1);
      expect(wrote(mark, `/api/v1/comments/${mention.id}/reply`)).toHaveLength(1);
      expectNoMessageRoute(mark, "S2's answers");
    },
    CLAUDE_ROW_BUDGET_MS
  );

  row(
    "c-direct-post: S2's (Claude Code) session-start list holds the direct post S2 took and the issue post S2 showed as a card, each once",
    async () => {
      const mark = recordedSince(0).length;
      const s2 = running(claude.get("S2"), "Claude Code session S2");
      const turnBody = `Is the canary still green ${randomUUID()}`;
      const post = await directPost(s2.sid, { body: turnBody });
      await answerOfAttempt(post.id, `session:${s2.sid}`);
      await expectTaken(post.id, "S2");
      expect((await attemptsOf(post.id))[0]?.accepted_at).not.toBeNull();
      const cardMark = stand().turns.length;
      const cardBody = `The canary alert moved ${randomUUID()}`;
      const card = await mentionOf(`session:${s2.sid}`, cardBody);
      await until("S2's card of the issue post", () =>
        turnsOf("S2", cardMark).some((turn) =>
          JSON.stringify(turn.request.body["messages"] ?? null).includes(cardBody)
        )
      );
      await until("S2's saved end of the card", () => s2.hasSavedCard(card.id));

      await s2.end();
      const listening = running(sessionStack, "the session stack");
      await until("S2 to leave the listener", async () => {
        const answer = await listenerGet(listening, `/v1/registry/${encodeURIComponent(s2.sid)}`);
        return answer.status === 404;
      });
      const startMark = stand().turns.length;
      const resumed = await startClaudeSession(
        running(LEGION_TEST_CLAUDE, "LEGION_TEST_CLAUDE"),
        plugin,
        "S2",
        s2.sid,
        running(sessionStack, "the session stack"),
        cleanup,
        s2
      );
      claude.set("S2", resumed);

      const list = await until("S2's session-start list in its first request after the start", () =>
        turnsOf("S2", startMark)
          .map(sessionStartList)
          .find((found) => found !== undefined)
      );
      expect(
        timesIn(list, turnBody),
        `the direct post S2 took, in its session-start list:\n${list}`
      ).toBe(1);
      expect(
        timesIn(list, cardBody),
        `the issue post S2 showed as a card, in its session-start list:\n${list}`
      ).toBe(1);
      expectNoMessageRoute(mark, "S2's takes");
    },
    CLAUDE_ROW_BUDGET_MS
  );
});
