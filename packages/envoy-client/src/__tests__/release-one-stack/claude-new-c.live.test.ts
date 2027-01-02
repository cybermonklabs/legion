import { afterAll, beforeAll, describe, expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { readFile, rm, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { until } from "@legion/test-fixtures/wait";
import type { Cleanup } from "../../../../pi-shared/test/omp-harness";
import {
  type ClaudeSession,
  listenerGet,
  sessionStartList,
  startClaudeSession,
  startRecordingProxy,
  timesIn,
} from "../../../test/release-one-stack";
import { projectRecords } from "../../host/records";
import {
  ANSWERS_ROUTE,
  answerOf,
  createStackHarness,
  LEGION_TEST_CLAUDE,
  type Post,
  running,
  stackEnabled,
} from "./stack-harness";

const CLAUDE_ROW_BUDGET_MS = 9_000;

const newestText = (turn: { request: { body: Record<string, unknown> } }): string =>
  JSON.stringify((turn.request.body["messages"] as unknown[] | undefined)?.at(-1) ?? null);

async function hasSavedCard({ root, sid }: ClaudeSession, post: string): Promise<boolean> {
  const file = path.join(root, "claude", `envoy-host-records-${sid}.ndjson`);
  const saved = (await readFile(file, "utf8")).split("\n").slice(0, -1).filter(Boolean);
  const view = projectRecords({ sessionId: sid, journalId: sid }, saved);
  return (
    view.kind === "found" &&
    view.value.completions.some(
      ({ identity, shown }) => shown === true && identity.person?.id === post
    )
  );
}

const harness = createStackHarness("claude");
describe.skipIf(!stackEnabled)("release 1 Claude sessions on a local stack", () => {
  const {
    answerOfAttempt,
    answersOf,
    baseBinary,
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
      const hold = path.join(s2.root, "claude", "hold-takes");
      await writeFile(hold, "");
      const card = await mentionOf(`session:${s2.sid}`, cardBody);
      await until("S2's card of the issue post", () =>
        turnsOf("S2", cardMark).some((turn) =>
          JSON.stringify(turn.request.body["messages"] ?? null).includes(cardBody)
        )
      );
      const savedWhileHeld = await hasSavedCard(s2, card.id);
      setTimeout(() => void rm(hold), 400);
      await until("S2's record that it showed the card", () => hasSavedCard(s2, card.id));

      await s2.end();
      const savedAtEnd = await hasSavedCard(s2, card.id);
      await rm(hold, { force: true });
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
      const savedAtList = await hasSavedCard(s2, card.id);
      await Bun.sleep(2_500);
      const asked = turnsOf("S2", startMark).map((turn) => {
        const messages = JSON.stringify(turn.request.body["messages"] ?? null);
        return { inConversation: timesIn(messages, cardBody), newest: timesIn(newestText(turn), cardBody) };
      });
      console.log(
        `REPORT ${JSON.stringify({ savedWhileHeld, savedAtEnd, savedAtList, savedLater: await hasSavedCard(s2, card.id), inList: timesIn(list, cardBody), asked, attempts: await attemptsOf(card.id) })}`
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
    "c-rollout: S2's session-start list, read on a base process, shows a post whose delivery S2 has not received as a mention",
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

        const unreceivedBody = `The canary alert fired again ${marker}`;
        heldFrames.add(marker);
        const unreceived = await mentionOf(`session:${s2.sid}`, unreceivedBody);
        await until("the base's listing of the post S2 has not received", async () =>
          (await answersOf(atBase, s2.sid, "command_outcomes=true&targeted_comments=true")).some(
            (item) => item.id === unreceived.id
          )
        );
        await s2.end();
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
