import { afterAll, beforeAll, describe, expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { until } from "@legion/test-fixtures/wait";
import type { Cleanup } from "../../../../pi-shared/test/omp-harness";
import {
  listenerGet,
  recordedReceived,
  sessionStartList,
  startClaudeSession,
  startRecordingProxy,
  timesIn,
} from "../../../test/release-one-stack";
import {
  ANSWERS_ROUTE,
  answerOf,
  createStackHarness,
  LEGION_TEST_CLAUDE,
  longBody,
  type Post,
  running,
  stackEnabled,
} from "./stack-harness";

/** What each row is owed of the lane's time: each waits on several of S2's turns, and the last
 *  two start S2 again. */
const CLAUDE_ROW_BUDGET_MS = 6_000;

const harness = createStackHarness("claude");
describe.skipIf(!stackEnabled)("release 1 Claude sessions on a local stack", () => {
  const {
    answerOfAttempt,
    answersOf,
    baseBinary,
    bodyReads,
    expectTaken,
    attemptsOf,
    claude,
    cleanup,
    directPost,
    expectNoMessageRoute,
    heldFrames,
    live,
    mentionOf,
    phase,
    recordedSince,
    row,
    sessionStackAt,
    signedInAt,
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
      }>("POST", "/api/v1/broadcasts", {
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
      await mentionOf(`session:${s2.sid}`, cardBody);
      await until("S2's card of the issue post", () =>
        turnsOf("S2", cardMark).some((turn) =>
          JSON.stringify(turn.request.body.messages ?? null).includes(cardBody)
        )
      );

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

  row(
    "c-rollout: S2's session-start list, read on a base process, holds a post whose delivery S2 received and shows one S2 has not received as a mention",
    async () => {
      const s2 = running(claude.get("S2"), "Claude Code session S2");
      const dispatch = running(harness.stack, "the Dispatch stack");
      const listening = running(sessionStack, "the session stack");
      const local: Cleanup = [];
      const marker = randomUUID();
      try {
        const serving = await phase("a base Dispatch process beside release 1", () =>
          dispatch.startProcess({ binary: baseBinary() })
        );
        local.push(() => serving.stop());
        const atBase = signedInAt(serving.url);

        // S2's read of a long post's whole body waits at the proxy, so a short post that S2
        // receives after it waits behind it unshown. S2 ends before its plugin gives that read up
        // (`WHOLE_BODY_TIMEOUT_MS`), so it never shows the short post. The listener's relay frames
        // of a third post do not reach S2 past its NATS proxy, so the listener takes the post's
        // send, the base lists it, and S2 has not received it, also once S2 starts again. Held
        // before the listener, the send would leave the post's attempt unsent, which the base does
        // not list; and a paused consumer would not keep the post from S2, since the listener
        // makes the consumer of a session that comes back with frames unacknowledged again at its
        // floor.
        const receivedBody = `The canary alert cleared ${randomUUID()}`;
        const unreceivedBody = `The canary alert fired again ${marker}`;
        bodyReads.arm();
        try {
          const held = await mentionOf(
            `session:${s2.sid}`,
            longBody(`A long note on the canary ${randomUUID()}`)
          );
          await until("S2's read of the long post's whole body", () =>
            bodyReads.held.some((read) => read.endsWith(held.id))
          );
          const received = await mentionOf(`session:${s2.sid}`, receivedBody);
          await until("S2's own record of the short post's delivery", () =>
            recordedReceived(s2, received.id)
          );
          heldFrames.add(marker);
          const unreceived = await mentionOf(`session:${s2.sid}`, unreceivedBody);
          await until(
            "the base's listing of the post S2 received and of the post S2 has not",
            async () => {
              const listed = (
                await answersOf(atBase, s2.sid, "command_outcomes=true&targeted_comments=true")
              ).map((item) => item.id);
              return listed.includes(received.id) && listed.includes(unreceived.id);
            }
          );
          await s2.end();
        } finally {
          bodyReads.release();
        }
        await until("S2 to leave the listener", async () => {
          const answer = await listenerGet(listening, `/v1/registry/${encodeURIComponent(s2.sid)}`);
          return answer.status === 404;
        });

        const reads = await phase("S2's recording proxy, its answers reads to the base", () =>
          startRecordingProxy(({ method, path: route }) =>
            method === "GET" && ANSWERS_ROUTE.test(route)
              ? serving.url
              : running(harness.proxy, "the recording proxy").url
          )
        );
        local.push(() => reads.stop());
        const startMark = stand().turns.length;
        claude.set(
          "S2",
          await startClaudeSession(
            running(LEGION_TEST_CLAUDE, "LEGION_TEST_CLAUDE"),
            plugin,
            "S2",
            s2.sid,
            sessionStackAt(reads.url, dispatch.token),
            cleanup,
            s2
          )
        );
        const list = await until(
          "S2's session-start list in its first request after the start",
          () =>
            turnsOf("S2", startMark)
              .map(sessionStartList)
              .find((found) => found !== undefined)
        );
        expect(
          reads.requests.filter(
            (request) =>
              request.method === "GET" && ANSWERS_ROUTE.test(request.path) && request.status === 200
          ).length,
          "S2's answers reads the base process answered"
        ).toBeGreaterThan(0);
        expect(
          timesIn(list, receivedBody),
          `the post whose delivery S2 received and has not taken, in its session-start list:\n${list}`
        ).toBe(0);
        expect(
          list
            .split("\n\n")
            .filter((block) => block.includes(unreceivedBody))
            .map((block) => block.includes("mentioned you")),
          `the post whose delivery S2 has not received, shown as a mention in its session-start list:\n${list}`
        ).toEqual([true]);
      } finally {
        heldFrames.delete(marker);
        for (const step of local.splice(0).reverse()) await step();
      }
    },
    CLAUDE_ROW_BUDGET_MS
  );
});
