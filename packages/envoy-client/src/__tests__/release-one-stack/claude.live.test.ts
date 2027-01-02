import { afterAll, beforeAll, describe, expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { readFile, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { until } from "@legion/test-fixtures/wait";
import {
  type ClaudeSession,
  listenerGet,
  sessionStartList,
  startClaudeSession,
  timesIn,
} from "../../../test/release-one-stack";
import { createStackHarness, LEGION_TEST_CLAUDE, running, stackEnabled } from "./stack-harness";

const harness = createStackHarness("claude");
describe.skipIf(!stackEnabled)("release 1 Claude sessions on a local stack", () => {
  const { answerOfAttempt, claude, cleanup, directPost, expectTaken, mentionOf, row, stand, turnsOf } =
    harness;
  let { plugin, sessionStack } = harness;
  beforeAll(async () => {
    await harness.start();
    ({ plugin, sessionStack } = harness);
  });
  afterAll(() => harness.stop(), 5_000);

  const recordsOf = (s: ClaudeSession) =>
    path.join(s.root, "claude", `envoy-host-records-${s.sid}.ndjson`);
  const endsOf = async (s: ClaudeSession, ...names: string[]) =>
    (await readFile(recordsOf(s), "utf8"))
      .split("\n")
      .filter(
        (line) => line.includes('"kind":"completion"') && names.some((name) => line.includes(name))
      );
  const inTranscript = async (s: ClaudeSession, text: string) => {
    const root = path.join(s.root, "claude", "projects");
    for await (const file of new Bun.Glob("**/*.jsonl").scan({ cwd: root })) {
      if ((await readFile(path.join(root, file), "utf8")).includes(text)) return true;
    }
    return false;
  };
  const stringsOf = (value: unknown): string[] =>
    typeof value === "string"
      ? [value]
      : value !== null && typeof value === "object"
        ? Object.values(value).flatMap(stringsOf)
        : [];

  async function showCard(s2: ClaudeSession, body: string) {
    const mark = stand().turns.length;
    const post = await mentionOf(`session:${s2.sid}`, body);
    const text = await until("the card in a request", () =>
      turnsOf("S2", mark)
        .flatMap((turn) => stringsOf(turn.request.body["messages"]))
        .find((found) => found.includes(body))
    );
    const card = text.slice(text.lastIndexOf("envoy:\n", text.indexOf(body)));
    const eventId = running(/^ {2}id: "?([^"\n]+)"?$/m.exec(card)?.[1], "the card's event id");
    return { post: post.id, eventId, body };
  }

  async function leave(s2: ClaudeSession, how: "end" | "kill") {
    if (how === "end") await s2.end();
    else await (s2 as unknown as { kill(): Promise<void> }).kill();
    const since = performance.now();
    await until("S2 to leave the listener", async () => {
      const answer = await listenerGet(
        running(sessionStack, "the session stack"),
        `/v1/registry/${encodeURIComponent(s2.sid)}`
      );
      return answer.status === 404 || (how === "kill" && performance.now() - since > 2_000);
    });
  }

  async function resume(s2: ClaudeSession) {
    const mark = stand().turns.length;
    const session = await startClaudeSession(
      running(LEGION_TEST_CLAUDE, "LEGION_TEST_CLAUDE"),
      plugin,
      "S2",
      s2.sid,
      running(sessionStack, "the session stack"),
      cleanup,
      s2
    );
    claude.set("S2", session);
    const list = await until("S2's list after the start", () =>
      turnsOf("S2", mark)
        .map(sessionStartList)
        .find((found) => found !== undefined)
    );
    return { session, list };
  }

  row(
    "scratch-lasting: a mention whose card stands in the transcript with no saved end is in the second list after it",
    async () => {
      const s2 = running(claude.get("S2"), "S2");
      const post = await directPost(s2.sid, { body: `Is the canary green ${randomUUID()}` });
      await answerOfAttempt(post.id, `session:${s2.sid}`);
      await expectTaken(post.id, "S2");
      const card = await showCard(s2, `The canary alert moved ${randomUUID()}`);
      await until("the saved end", async () => (await endsOf(s2, card.post)).length > 0);
      await leave(s2, "end");
      const ends = await endsOf(s2, card.post);
      const saved = await readFile(recordsOf(s2), "utf8");
      await writeFile(
        recordsOf(s2),
        saved
          .split("\n")
          .filter((line) => !ends.includes(line))
          .join("\n")
      );
      const first = await resume(s2);
      const [taken] = await until("the end that the takeover saved", async () => {
        const found = await endsOf(s2, card.eventId);
        return found.length > 0 && found;
      });
      await leave(first.session, "end");
      const second = await resume(first.session);
      console.log(
        `SCRATCH lasting: removed=${ends.length} transcript=${await inTranscript(s2, card.body)} first=${timesIn(first.list, card.body)} second=${timesIn(second.list, card.body)} saved=${taken}`
      );
      expect(timesIn(second.list, card.body), second.list).toBe(1);
    },
    14_000
  );

  row(
    "scratch-race: a mention whose session stops as its card reaches the model is in a later list",
    async () => {
      let s2 = running(claude.get("S2"), "S2");
      const cards: { post: string; eventId: string; body: string; note: string }[] = [];
      for (const how of ["kill", "end", "kill", "end", "kill"] as const) {
        const card = await showCard(s2, `The canary alert came back ${randomUUID()}`);
        const atOnce = (await endsOf(s2, card.post, card.eventId)).length;
        await leave(s2, how);
        const later = (await endsOf(s2, card.post, card.eventId)).length;
        const isInTranscript = await inTranscript(s2, card.body);
        const { session, list } = await resume(s2);
        s2 = session;
        const note = `how=${how} savedAtCard=${atOnce} savedAtEnd=${later} transcript=${isInTranscript} first=${timesIn(list, card.body)}`;
        console.log(`SCRATCH race: ${note}`);
        cards.push({ ...card, note });
      }
      await until("an end for each card", async () => {
        for (const { post, eventId } of cards) {
          if ((await endsOf(s2, post, eventId)).length === 0) return false;
        }
        return true;
      });
      await leave(s2, "end");
      const { list } = await resume(s2);
      const counts = cards.map(({ body, note }) => `${note} last=${timesIn(list, body)}`);
      console.log(`SCRATCH race, all:\n${counts.join("\n")}`);
      expect(
        cards.map(({ body }) => timesIn(list, body)),
        `${counts.join("\n")}\n${list}`
      ).toEqual(cards.map(() => 1));
    },
    24_000
  );
});
