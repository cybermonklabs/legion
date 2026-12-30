import { describe, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { chmodSync, existsSync, readFileSync, statSync } from "node:fs";
import { join } from "node:path";
import {
  DISPATCH_AS_OF_ABSENT_HEADER,
  DISPATCH_AS_OF_HEADER,
  type SessionAnswer,
} from "@legion/contracts";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { fakeDispatchFetch } from "../../test/fake-dispatch";
import { bearerCredential } from "../bearer";
import type { ActiveDispatchConfig } from "../dispatch-config";
import { readSessionAnswers } from "../session-answers";

const NOW = Date.parse("2026-10-27T12:00:00.000Z");
const stateDir = temporaryDirectories("session-answers-omission");
const TOKEN = fixtureSecret("dsp");

const newSession = () => `ses-omission-${randomUUID()}`;
function dispatchAt(): ActiveDispatchConfig {
  return {
    enabled: true,
    url: `http://answers-${randomUUID()}.test`,
    credential: bearerCredential(TOKEN),
  };
}
const envAt = (root: string) => ({ DISPATCH_STATE_DIR: root });
const cacheFile = (root: string, session: string) =>
  join(root, "sessions", session, "answers.json");
const omittedFile = (root: string, session: string) =>
  join(root, "sessions", session, "answers.omitted");

function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

const recent: SessionAnswer[] = [
  {
    kind: "message",
    relation: "sent_you_a_message",
    id: "m-recent",
    at: "2026-10-27T10:00:00Z",
    author: { kind: "user", id: "cy@example.com" },
    text: "newest words",
    owner: null,
    ref: null,
    href: "/agents/ses/live",
  },
];

const listed = (session: string, items: readonly SessionAnswer[], total = items.length) =>
  json({ session_id: session, since: "2026-10-24T12:00:00Z", total, items });

const STATE_KEY = Symbol.for("legion.pi-envoy.session-answers.v4");
const clearSessionState = (session: string) => {
  (globalThis as Record<symbol, { sessions: Map<string, unknown> }>)[STATE_KEY]?.sessions?.delete(
    session
  );
};

describe("readSessionAnswers omission with a read-only cache file", () => {
  const later = "2026-10-27T11:30:00.000000Z";
  const omissionFor = (session: string) => () =>
    Response.json(
      { session_id: session, since: "2026-10-24T11:30:00Z" },
      {
        headers: {
          [DISPATCH_AS_OF_HEADER]: later,
          [DISPATCH_AS_OF_ABSENT_HEADER]: "/items,/total",
        },
      }
    );
  const failure = () => json({ code: "INTERNAL", error: "database is down" }, 500);

  test("a writable directory records the omission when the file is read-only", async () => {
    const root = stateDir();
    const session = newSession();
    const dispatch = dispatchAt();
    let respond: () => Response = () => listed(session, recent);
    const { fetchImpl } = fakeDispatchFetch({ handler: () => respond() });
    const options = { session, dispatch, env: envAt(root), fetchImpl, now: () => NOW };

    await readSessionAnswers(options);
    const file = cacheFile(root, session);
    expect(existsSync(file)).toBe(true);

    chmodSync(file, 0o400);
    try {
      respond = omissionFor(session);
      const omitted = await readSessionAnswers(options);
      expect(omitted.source).toBe("omitted");

      expect(JSON.parse(readFileSync(file, "utf8")).items).toBeDefined();
      const record = omittedFile(root, session);
      expect(existsSync(record)).toBe(true);
      const recordData = JSON.parse(readFileSync(record, "utf8"));
      const fileData = JSON.parse(readFileSync(file, "utf8"));
      const fileStat = statSync(file);
      expect(recordData.ino).toBe(String(fileStat.ino));
      expect(recordData.size).toBe(fileStat.size);
      expect(typeof recordData.gen).toBe("string");
      expect(recordData.gen).toBe(fileData._gen);

      respond = failure;
      const inProcess = await readSessionAnswers(options);
      expect(inProcess.source).toBe("failure");
      expect(inProcess.text).not.toContain("newest words");

      clearSessionState(session);
      const afterRestart = await readSessionAnswers(options);
      expect(afterRestart.source).toBe("failure");
      expect(afterRestart.text).not.toContain("newest words");

      const disabled = await readSessionAnswers({
        session,
        dispatch: { enabled: false, notice: null, error: "disabled" },
        dispatchUrl: dispatch.url,
        env: envAt(root),
        fetchImpl,
        now: () => NOW,
      });
      expect(disabled.source).toBe("failure");
    } finally {
      chmodSync(file, 0o600);
    }
  });

  test("an old record does not suppress a new list", async () => {
    const root = stateDir();
    const session = newSession();
    const dispatch = dispatchAt();
    let respond: () => Response = () => listed(session, recent);
    const { fetchImpl } = fakeDispatchFetch({ handler: () => respond() });
    const options = { session, dispatch, env: envAt(root), fetchImpl, now: () => NOW };

    await readSessionAnswers(options);
    const file = cacheFile(root, session);
    chmodSync(file, 0o400);
    try {
      respond = omissionFor(session);
      await readSessionAnswers(options);
      expect(existsSync(omittedFile(root, session))).toBe(true);
    } finally {
      chmodSync(file, 0o600);
    }

    respond = () => listed(session, recent);
    clearSessionState(session);
    await readSessionAnswers(options);

    clearSessionState(session);
    respond = failure;
    const cached = await readSessionAnswers(options);
    expect(cached.source).toBe("cache");
    expect(cached.text).toContain("newest words");
  });

  test("an unrelated omission does not write a record for another server's file", async () => {
    const root = stateDir();
    const session = newSession();
    const dispatchA = dispatchAt();
    const dispatchB = dispatchAt();
    let mode: "list" | "omission" | "failure" = "list";
    const { fetchImpl } = fakeDispatchFetch({
      handler: () => {
        if (mode === "failure") return failure();
        if (mode === "omission") return omissionFor(session)();
        return listed(session, recent);
      },
    });
    const env = envAt(root);

    await readSessionAnswers({ session, dispatch: dispatchA, env, fetchImpl, now: () => NOW });
    await readSessionAnswers({ session, dispatch: dispatchB, env, fetchImpl, now: () => NOW });
    const file = cacheFile(root, session);
    expect(JSON.parse(readFileSync(file, "utf8")).dispatch_url).toBe(dispatchB.url);

    chmodSync(file, 0o400);
    try {
      mode = "omission";
      await readSessionAnswers({ session, dispatch: dispatchA, env, fetchImpl, now: () => NOW });
      expect(existsSync(omittedFile(root, session))).toBe(false);
    } finally {
      chmodSync(file, 0o600);
    }

    clearSessionState(session);
    mode = "failure";
    const fromB = await readSessionAnswers({
      session,
      dispatch: dispatchB,
      env,
      fetchImpl,
      now: () => NOW,
    });
    expect(fromB.source).toBe("cache");
    expect(fromB.text).toContain("newest words");
  });

  test("equal-length replacements are not suppressed by an older record", async () => {
    const root = stateDir();
    const session = newSession();
    const dispatch = dispatchAt();
    const wordA: SessionAnswer = {
      kind: "message",
      relation: "sent_you_a_message",
      id: "m-recent",
      at: "2026-10-27T10:00:00Z",
      author: { kind: "user", id: "cy@example.com" },
      text: "alpha answer",
      owner: null,
      ref: null,
      href: "/agents/ses/live",
    };
    const wordB: SessionAnswer = { ...wordA, text: "bravo answer" };

    let respond: () => Response = () => listed(session, [wordA]);
    const { fetchImpl } = fakeDispatchFetch({ handler: () => respond() });
    const options = { session, dispatch, env: envAt(root), fetchImpl, now: () => NOW };

    await readSessionAnswers(options);
    const file = cacheFile(root, session);
    chmodSync(file, 0o400);
    try {
      respond = omissionFor(session);
      await readSessionAnswers(options);
    } finally {
      chmodSync(file, 0o600);
    }

    for (const item of [wordB, wordA, wordB, wordA, wordB]) {
      respond = () => listed(session, [item]);
      clearSessionState(session);
      await readSessionAnswers(options);

      clearSessionState(session);
      respond = failure;
      const cached = await readSessionAnswers(options);
      expect(cached.source).toBe("cache");
      expect(cached.text).toContain(item.text);
    }
  });
});
