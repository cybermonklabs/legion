import { describe, expect, test } from "bun:test";
import { existsSync } from "node:fs";
import path from "node:path";
import {
  AGENT_STREAM_PROTOCOL,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  agentStreamControlSubject,
  agentStreamFramesSubject,
} from "@legion/contracts";
import { until } from "@legion/test-fixtures/wait";
import { replayAnswer } from "../test/agent-stream-harness";
import type { EnvoyModule } from "../test/envoy-module";
import { createPi, sessionContext, settle, useExtensionHarness } from "../test/extension-harness";
import { natsState, responseWithRegistration } from "../test/listener-stand-in";
import type { SessionContext } from "../test/stand-in-host";

useExtensionHarness();

const decoder = new TextDecoder();

const said = (role: "user" | "assistant", text: string, at: number) => ({
  content: [{ text, type: "text" }],
  role,
  timestamp: at,
});

const storedChild = (childFile: string, parentSession?: string) =>
  new Map([
    [
      childFile,
      [
        {
          cwd: "/work",
          id: "child",
          parentSession,
          timestamp: "2026-12-28T20:00:00.000Z",
          type: "session",
        },
        { id: "c1", message: said("user", "Read the relay", 10), parentId: null, type: "message" },
        { id: "c2", message: said("assistant", "It relays.", 20), parentId: "c1", type: "message" },
      ]
        .map((entry) => `${JSON.stringify(entry)}\n`)
        .join(""),
    ],
  ]);

function storedContext(session: string, stored: ReadonlyMap<string, string>): SessionContext {
  const base = sessionContext(session);
  return {
    ...base,
    sessionManager: {
      ...base.sessionManager,
      getBranch: () => [],
      getEntries: () => [],
      getEntry: () => undefined,
      getHeader: () => ({ id: session, type: "session" }),
      getLeafId: () => null,
      getSessionFile: () => `/stored-sessions/2026-12-28T20-00-00-000Z_${session}.jsonl`,
      getStorage: () => ({
        readText: async (key: string) => {
          const text = stored.get(key);
          if (text === undefined) {
            throw Object.assign(new Error(`ENOENT: ${key}`), { code: "ENOENT" });
          }
          return text;
        },
      }),
    },
  };
}

const ask = (session: string, before: string, inbox: string) =>
  natsState.controls
    .get(agentStreamControlSubject(session))
    ?.push(JSON.stringify({ before, type: "history", v: AGENT_STREAM_PROTOCOL }), inbox);

const answerOn = (inbox: string) => natsState.published.find(({ subject }) => subject === inbox);

function newestCursor(session: string): string {
  const rows = natsState.published
    .filter(({ subject }) => subject === agentStreamFramesSubject(session))
    .map(({ data }) => JSON.parse(decoder.decode(data)) as AgentStreamFrame)
    .findLast((frame) => frame.kind === "subagents");
  const cursor = rows?.kind === "subagents" ? rows.subagents[0]?.transcriptCursor : undefined;
  if (cursor === undefined) throw new Error("Expected the subagent's transcript cursor");
  return cursor;
}

describe("envoy OMP extension", () => {
  test("a subagent's row carries a cursor whose history request reads the subagent's own record through the session's store, also after the session's files move, and a path reads nothing", async () => {
    globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
    const { default: envoyExtension }: EnvoyModule = await import(
      "./envoy.ts?agent-stream-children"
    );
    const session = "ses_children";
    const parentFile = `/stored-sessions/2026-12-28T20-00-00-000Z_${session}.jsonl`;
    const childFile = path.join(parentFile.replace(/\.jsonl$/u, ""), "Scout.jsonl");
    expect(existsSync(childFile)).toBe(false);
    const stored = storedChild(childFile, parentFile);
    const context = storedContext(session, stored);
    const fixture = createPi();
    await envoyExtension(fixture.pi);
    await fixture.handlers.get("session_start")?.({}, context);
    try {
      await replayAnswer(session, "inbox-children-watch");
      fixture.pi.events.emit("task:subagent:lifecycle", {
        agent: "task",
        description: "Read the relay",
        id: "Scout",
        sessionFile: childFile,
        status: "started",
      });
      const cursor = newestCursor(session);

      ask(session, cursor, "inbox-children-page");
      const answered = await until("the subagent's newest page", () =>
        answerOn("inbox-children-page")
      );
      const page = JSON.parse(decoder.decode(answered.data)) as AgentStreamHistoryPage;
      expect(page).toMatchObject({
        kind: "history",
        session_id: session,
        transcriptSources: { kind: "none" },
        v: 1,
      });
      expect(
        page.frames.flatMap((frame) =>
          frame.kind === "message" ? [[frame.message.role, frame.message.parts]] : []
        )
      ).toEqual([
        ["user", [{ text: "Read the relay", type: "text" }]],
        ["assistant", [{ text: "It relays.", type: "text" }]],
      ]);

      ask(session, childFile, "inbox-children-path");
      ask(session, `child.${childFile}`, "inbox-children-made-up");
      await settle();
      expect(answerOn("inbox-children-path")).toBeUndefined();
      expect(answerOn("inbox-children-made-up")).toBeUndefined();

      const movedFile = `/stored-sessions/elsewhere/${path.basename(parentFile)}`;
      Object.assign(context.sessionManager, { getSessionFile: () => movedFile });
      stored.set(
        path.join(movedFile.replace(/\.jsonl$/u, ""), "Scout.jsonl"),
        stored.get(childFile) ?? ""
      );
      stored.delete(childFile);
      ask(session, cursor, "inbox-children-moved");
      const moved = await until("the page after the session's files moved", () =>
        answerOn("inbox-children-moved")
      );
      expect(JSON.parse(decoder.decode(moved.data))).toMatchObject({ frames: page.frames });
    } finally {
      await fixture.handlers.get("session_shutdown")?.({}, context);
    }
  });

  for (const reason of ["fork", "new"] as const) {
    test(`a subagent's cursor ${reason === "fork" ? "still reads its record after a fork" : "reads nothing after a move to a new session"}`, async () => {
      globalThis.fetch = async (input, init) => responseWithRegistration(input, init, []);
      const { default: envoyExtension }: EnvoyModule = await import(
        `./envoy.ts?agent-stream-children-${reason}`
      );
      const session = `ses_children_${reason}`;
      const moved = `ses_children_${reason}_next`;
      const childFile = `/stored-sessions/2026-12-28T20-00-00-000Z_${session}/Scout.jsonl`;
      const stored = storedChild(childFile);
      const context = storedContext(session, stored);
      const next = storedContext(moved, stored);
      const fixture = createPi();
      await envoyExtension(fixture.pi);
      await fixture.handlers.get("session_start")?.({}, context);
      try {
        await replayAnswer(session, `inbox-${reason}-watch`);
        fixture.pi.events.emit("task:subagent:lifecycle", {
          agent: "task",
          description: "Read the relay",
          id: "Scout",
          sessionFile: childFile,
          status: "started",
        });
        const cursor = newestCursor(session);

        await fixture.handlers.get("session_before_switch")?.({ reason }, context);
        await fixture.handlers.get("session_switch")?.({ reason }, next);
        await replayAnswer(moved, `inbox-${reason}-moved-watch`);
        ask(moved, cursor, `inbox-${reason}-page`);
        if (reason === "fork") {
          const answered = await until("the subagent's page after the fork", () =>
            answerOn(`inbox-${reason}-page`)
          );
          expect(JSON.parse(decoder.decode(answered.data))).toMatchObject({
            kind: "history",
            session_id: moved,
          });
        } else {
          await settle();
          expect(answerOn(`inbox-${reason}-page`)).toBeUndefined();
        }
      } finally {
        await fixture.handlers.get("session_shutdown")?.({}, next);
      }
    });
  }
});
