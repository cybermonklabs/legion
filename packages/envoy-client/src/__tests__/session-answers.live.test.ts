import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { dispatchCliLive, useDispatchCliDirectories } from "../../test/dispatch-cli-live";
import {
  type DispatchStack,
  dispatchStackEnabled,
  startDispatchStack,
} from "../../test/dispatch-stack";

const PERSON = "alice";
const SESSION = "session-answers-live";
const PROJECT = "ANSWERS";
const COMMENTS = 210;
const COMMENTS_AT_CUT = 204;

const directories = useDispatchCliDirectories();

describe.skipIf(!dispatchStackEnabled)(
  "dispatch answers, run by the real CLI against a real Dispatch",
  () => {
    let stack: DispatchStack | undefined;

    const { asPerson, createIssue, runAs } = dispatchCliLive({
      stack: () => stack,
      session: SESSION,
      person: PERSON,
      spec: "# Design\n\nThe design, as it stands.\n",
      directories,
    });

    beforeAll(async () => {
      useRowGuard(600_000);
      stack = await startDispatchStack({
        work: directories.stack,
        env: { DISPATCH_RECIPIENTS_AT_COMMIT: "on" },
      });
      await asPerson("POST", "/api/v2/projects", { key: PROJECT, name: `${PROJECT} project` });
    }, 600_000);
    afterAll(async () => {
      await stack?.stop();
    }, 60_000);

    async function answers(session: string, args: readonly string[] = []) {
      const { code, stdout, stderr } = await runAs(session, "answers", args);
      expect(code, stderr + stdout).toBe(0);
      return {
        head: stdout.split("\n").find((line) => line.includes("wrote to this session")),
        words: [...stdout.matchAll(/Comment number (\d+)\./g)].map(([, index]) => Number(index)),
      };
    }

    const newestFirst = (count: number) =>
      Array.from({ length: count }, (_, index) => count - 1 - index);

    test("prints each item of a list of more than one page once, newest first, now and at a past time", async () => {
      const issue = await createIssue(PROJECT, "Write more than one page to a session");
      await asPerson("PATCH", `/api/v2/issues/${issue.key}`, { route: `session:${SESSION}` });
      const known = await runAs(SESSION, "comment", ["--issue", issue.key, "--body", "I begin."]);
      expect(known.code, known.stderr + known.stdout).toBe(0);
      const written: string[] = [];
      for (let index = 0; index < COMMENTS; index += 1) {
        const { created_at } = await asPerson<{ created_at: string }>(
          "POST",
          `/api/v1/issues/${issue.key}/comments`,
          { body: `Comment number ${index}.` }
        );
        written.push(created_at);
      }

      const present = await answers(SESSION);
      expect(present.head).toStartWith(`${COMMENTS} items people wrote to this session`);
      expect(present.words).toEqual(newestFirst(COMMENTS));

      const past = await answers(SESSION, ["--as-of", written[COMMENTS_AT_CUT - 1] as string]);
      expect(past.head).toStartWith(`${COMMENTS_AT_CUT} items people wrote to this session`);
      expect(past.words).toEqual(newestFirst(COMMENTS_AT_CUT));
    }, 60_000);

    test("prints a comment that a person sent to this session alone, and to no other session", async () => {
      const session = "session-answers-live-direct";
      const issue = await createIssue(PROJECT, "Let a session write once");
      const known = await runAs(session, "comment", ["--issue", issue.key, "--body", "I begin."]);
      expect(known.code, known.stderr + known.stdout).toBe(0);
      const before = await answers(SESSION);
      await asPerson("POST", `/api/v2/agents/${session}/comments`, { body: "Comment number 7." });

      const sent = await answers(session);
      expect(sent.head).toStartWith("1 item people wrote to this session");
      expect(sent.words).toEqual([7]);
      expect(await answers(SESSION)).toEqual(before);
    }, 60_000);

    test("says that no person wrote to a session that got nothing", async () => {
      const none = await answers("session-answers-live-none");
      expect(none).toEqual({
        head: "No person wrote to this session in the last 72 hours.",
        words: [],
      });
    });
  }
);
