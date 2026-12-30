import { describe, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { chmodSync, existsSync, mkdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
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
import {
  readSessionAnswers,
  SESSION_ANSWERS_MARKER,
  type SessionAnswersRead,
} from "../session-answers";

const NOW = Date.parse("2026-10-27T12:00:00.000Z");
const hoursAgo = (hours: number) => new Date(NOW - hours * 3_600_000).toISOString();
const SINCE = hoursAgo(72);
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
  {
    kind: "message",
    relation: "sent_you_a_message",
    id: "m-old",
    at: "2026-10-27T09:00:00Z",
    author: { kind: "user", id: "cy@example.com" },
    text: "older words",
    owner: null,
    ref: null,
    href: "/agents/ses/live",
  },
];

const listed = (session: string, items: readonly SessionAnswer[], total = items.length) =>
  json({ session_id: session, since: "2026-10-24T12:00:00Z", total, items });

const answer: SessionAnswer = {
  kind: "answer",
  relation: "answered_your_ask",
  id: "ask-1",
  at: "2026-10-27T11:00:00Z",
  author: { kind: "user", id: "ana@example.com" },
  text: "Use JSON lines, one per item.",
  selected: ["JSON", "Newest first"],
  ask: { id: "ask-1", question: "Which format should the list use?" },
  owner: { issue: { key: "CORE-7", title: "People's answers on every request" } },
  ref: "dispatch://CORE-7/ask/ask-1",
  href: "/issues/CORE-7/asks/ask-1",
};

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

describe("readSessionAnswers omission", () => {
  const CUT = "2026-10-27T09:00:00.000000Z";
  const unworded = { ...answer, ask: { id: "ask-1" } } as unknown as SessionAnswer;
  const atCut = () =>
    new Response(JSON.stringify({ session_id: "ses", since: SINCE, total: 1, items: [unworded] }), {
      status: 200,
      headers: {
        "Content-Type": "application/json",
        [DISPATCH_AS_OF_HEADER]: CUT,
        [DISPATCH_AS_OF_ABSENT_HEADER]: "/items/0/ask/question",
      },
    });

  test("a named omission clears the previous list; a malformed absent header preserves it", async () => {
    const root = stateDir();
    const session = newSession();
    const dispatch = dispatchAt();
    const later = "2026-10-27T11:30:00.000000Z";
    const missing = { session_id: session, since: "2026-10-24T11:30:00Z" };
    let respond = atCut;
    const { calls, fetchImpl } = fakeDispatchFetch({ handler: () => respond() });
    const options = { session, dispatch, env: envAt(root), fetchImpl, now: () => NOW };

    expect((await readSessionAnswers(options)).text).toContain(unworded.text);
    const file = cacheFile(root, session);
    const before = readFileSync(file, "utf8");
    expect(JSON.parse(before).as_of).toBe(CUT);
    const omission = (absent: string) =>
      Response.json(missing, {
        headers: {
          [DISPATCH_AS_OF_HEADER]: later,
          [DISPATCH_AS_OF_ABSENT_HEADER]: absent,
        },
      });
    respond = () => omission("/items/*/ask/question");
    const malformed = await readSessionAnswers(options);
    expect(malformed.source).toBe("cache");
    expect(malformed.reason).toBe("Dispatch answered with something that is not an answers list");

    respond = () => omission("/items,/total");
    expect(await readSessionAnswers(options)).toEqual({
      text: `${SESSION_ANSWERS_MARKER}\n\nThe list was left out at ${later}. Do not use an earlier list as the answer at this cut.`,
      source: "omitted",
    });
    expect(calls).toHaveLength(4);
    expect(calls.at(-1)?.url.searchParams.has("since")).toBe(false);
    expect(readFileSync(file, "utf8")).toBe("{}");
  });

  test("a failed read after an omission cannot reuse the old list", async () => {
    const root = stateDir();
    const session = newSession();
    const dispatch = dispatchAt();
    const later = "2026-10-27T11:30:00.000000Z";
    const missing = { session_id: session, since: "2026-10-24T11:30:00Z" };
    const omissionResponse = () =>
      Response.json(missing, {
        headers: {
          [DISPATCH_AS_OF_HEADER]: later,
          [DISPATCH_AS_OF_ABSENT_HEADER]: "/items,/total",
        },
      });
    const failureResponse = () => json({ code: "INTERNAL", error: "database is down" }, 500);
    let respond: () => Response = () => listed(session, recent);
    const { fetchImpl } = fakeDispatchFetch({ handler: () => respond() });
    const options = { session, dispatch, env: envAt(root), fetchImpl, now: () => NOW };

    const fresh = await readSessionAnswers(options);
    expect(fresh.source).toBe("fresh");
    expect(fresh.text).toContain("newest words");
    expect(fresh.text).toContain("older words");
    const file = cacheFile(root, session);
    const savedCache = readFileSync(file, "utf8");

    respond = omissionResponse;
    const omitted = await readSessionAnswers(options);
    expect(omitted.source).toBe("omitted");
    expect(readFileSync(file, "utf8")).toBe("{}");

    respond = failureResponse;
    const inProcess = await readSessionAnswers(options);
    expect(inProcess.source).toBe("failure");
    expect(inProcess.text).not.toContain("newest words");
    expect(inProcess.text).not.toContain("older words");

    const control = newSession();
    mkdirSync(join(root, "sessions", control), { recursive: true });
    writeFileSync(cacheFile(root, control), savedCache);
    const cached = await readSessionAnswers({ ...options, session: control });
    expect(cached.source).toBe("cache");
    expect(cached.text).toContain("newest words");
  });

  test("an omission preserves a different Dispatch server's saved list", async () => {
    const root = stateDir();
    const session = newSession();
    const dispatchA = dispatchAt();
    const dispatchB = dispatchAt();
    const later = "2026-10-27T11:30:00.000000Z";
    const missing = { session_id: session, since: "2026-10-24T11:30:00Z" };
    let mode: "list" | "omission" | "failure" = "list";
    const { fetchImpl } = fakeDispatchFetch({
      handler: () => {
        if (mode === "failure") return json({ code: "INTERNAL", error: "database is down" }, 500);
        if (mode === "omission")
          return Response.json(missing, {
            headers: {
              [DISPATCH_AS_OF_HEADER]: later,
              [DISPATCH_AS_OF_ABSENT_HEADER]: "/items,/total",
            },
          });
        return listed(session, recent);
      },
    });
    const env = envAt(root);
    const now = () => NOW;

    await readSessionAnswers({ session, dispatch: dispatchA, env, fetchImpl, now });
    await readSessionAnswers({ session, dispatch: dispatchB, env, fetchImpl, now });
    const file = cacheFile(root, session);
    expect(JSON.parse(readFileSync(file, "utf8")).dispatch_url).toBe(dispatchB.url);

    mode = "omission";
    const omitted = await readSessionAnswers({ session, dispatch: dispatchA, env, fetchImpl, now });
    expect(omitted.source).toBe("omitted");
    expect(existsSync(file)).toBe(true);
    expect(JSON.parse(readFileSync(file, "utf8")).dispatch_url).toBe(dispatchB.url);

    mode = "failure";
    const aFailed = await readSessionAnswers({ session, dispatch: dispatchA, env, fetchImpl, now });
    expect(aFailed.source).toBe("failure");
    expect(aFailed.text).not.toContain("newest words");

    const freshSession = newSession();
    mkdirSync(join(root, "sessions", freshSession), { recursive: true });
    writeFileSync(cacheFile(root, freshSession), readFileSync(file, "utf8"));
    const bResult = await readSessionAnswers({
      session: freshSession,
      dispatch: dispatchB,
      env,
      fetchImpl,
      now,
    });
    expect(bResult.source).toBe("cache");
    expect(bResult.text).toContain("newest words");
  });

  test("omission without a prior list has no stale data on a subsequent failure", async () => {
    const root = stateDir();
    const session = newSession();
    const dispatch = dispatchAt();
    const later = "2026-10-27T11:30:00.000000Z";
    const missing = { session_id: session, since: "2026-10-24T11:30:00Z" };
    let respond: () => Response = () =>
      Response.json(missing, {
        headers: {
          [DISPATCH_AS_OF_HEADER]: later,
          [DISPATCH_AS_OF_ABSENT_HEADER]: "/items,/total",
        },
      });
    const { fetchImpl } = fakeDispatchFetch({ handler: () => respond() });
    const options = { session, dispatch, env: envAt(root), fetchImpl, now: () => NOW };

    const omitted = await readSessionAnswers(options);
    expect(omitted.source).toBe("omitted");
    expect(existsSync(cacheFile(root, session))).toBe(false);

    respond = () => json({ code: "INTERNAL", error: "database is down" }, 500);
    const failed = await readSessionAnswers(options);
    expect(failed.source).toBe("failure");
  });

  test("an omission for one session does not affect another session's cache", async () => {
    const root = stateDir();
    const sessionA = newSession();
    const sessionB = newSession();
    const dispatch = dispatchAt();
    const later = "2026-10-27T11:30:00.000000Z";
    let respond: () => Response = () => listed(sessionA, recent);
    const { fetchImpl } = fakeDispatchFetch({ handler: () => respond() });
    const baseOptions = { dispatch, env: envAt(root), fetchImpl, now: () => NOW };

    await readSessionAnswers({ ...baseOptions, session: sessionA });
    respond = () => listed(sessionB, recent);
    await readSessionAnswers({ ...baseOptions, session: sessionB });
    expect(existsSync(cacheFile(root, sessionA))).toBe(true);
    expect(existsSync(cacheFile(root, sessionB))).toBe(true);

    respond = () =>
      Response.json(
        { session_id: sessionA, since: "2026-10-24T11:30:00Z" },
        {
          headers: {
            [DISPATCH_AS_OF_HEADER]: later,
            [DISPATCH_AS_OF_ABSENT_HEADER]: "/items,/total",
          },
        }
      );
    await readSessionAnswers({ ...baseOptions, session: sessionA });

    expect(readFileSync(cacheFile(root, sessionA), "utf8")).toBe("{}");
    expect(existsSync(cacheFile(root, sessionB))).toBe(true);

    respond = () => json({ code: "INTERNAL", error: "database is down" }, 500);
    const bResult = await readSessionAnswers({ ...baseOptions, session: sessionB });
    expect(bResult.source).toBe("cache");
    expect(bResult.text).toContain("newest words");
  });

  test("invalidation succeeds when the directory is read-only but the file is writable", async () => {
    const root = stateDir();
    const session = newSession();
    const dispatch = dispatchAt();
    const later = "2026-10-27T11:30:00.000000Z";
    const missing = { session_id: session, since: "2026-10-24T11:30:00Z" };
    const omissionResponse = () =>
      Response.json(missing, {
        headers: {
          [DISPATCH_AS_OF_HEADER]: later,
          [DISPATCH_AS_OF_ABSENT_HEADER]: "/items,/total",
        },
      });
    const failureResponse = () => json({ code: "INTERNAL", error: "database is down" }, 500);
    let respond: () => Response = () => listed(session, recent);
    const { fetchImpl } = fakeDispatchFetch({ handler: () => respond() });
    const options = { session, dispatch, env: envAt(root), fetchImpl, now: () => NOW };

    await readSessionAnswers(options);
    const file = cacheFile(root, session);
    expect(existsSync(file)).toBe(true);
    const savedCache = readFileSync(file, "utf8");
    expect(JSON.parse(savedCache).dispatch_url).toBe(dispatch.url);

    const sessionDir = join(root, "sessions", session);
    chmodSync(sessionDir, 0o500);
    try {
      respond = omissionResponse;
      const omitted = await readSessionAnswers(options);
      expect(omitted.source).toBe("omitted");
      expect(readFileSync(file, "utf8")).toBe("{}");

      respond = failureResponse;
      const failed = await readSessionAnswers(options);
      expect(failed.source).toBe("failure");
      expect(failed.text).not.toContain("newest words");

      const control = newSession();
      mkdirSync(join(root, "sessions", control), { recursive: true });
      writeFileSync(cacheFile(root, control), readFileSync(file, "utf8"));
      const fromDisk = await readSessionAnswers({ ...options, session: control });
      expect(fromDisk.source).toBe("failure");
    } finally {
      chmodSync(sessionDir, 0o700);
    }
  });

  test("an omission of an unrelated field leaves the list available", async () => {
    const root = stateDir();
    const session = newSession();
    const dispatch = dispatchAt();
    const later = "2026-10-27T11:30:00.000000Z";
    let respond: () => Response = () => listed(session, recent);
    const { fetchImpl } = fakeDispatchFetch({ handler: () => respond() });
    const options = { session, dispatch, env: envAt(root), fetchImpl, now: () => NOW };

    await readSessionAnswers(options);
    const file = cacheFile(root, session);
    expect(existsSync(file)).toBe(true);

    respond = () =>
      Response.json(
        { session_id: session, since: "2026-10-24T11:30:00Z", items: recent, total: recent.length },
        {
          headers: {
            [DISPATCH_AS_OF_HEADER]: later,
            [DISPATCH_AS_OF_ABSENT_HEADER]: "/items/0/ask/question",
          },
        }
      );
    const withField = await readSessionAnswers(options);
    expect(withField.source).toBe("fresh");
    expect(existsSync(file)).toBe(true);

    respond = () => json({ code: "INTERNAL", error: "database is down" }, 500);
    const failed = await readSessionAnswers(options);
    expect(failed.source).toBe("cache");
    expect(failed.text).toContain("newest words");
  });

  test("a fresh omission learns its cut in two requests, and the next read asks at it in one", async () => {
    const root = stateDir();
    const session = newSession();
    const dispatch = dispatchAt();
    const later = "2026-10-27T11:30:00.000000Z";
    const missing = { session_id: session, since: "2026-10-24T11:30:00Z" };
    let respond = () =>
      Response.json(missing, {
        headers: {
          [DISPATCH_AS_OF_HEADER]: later,
          [DISPATCH_AS_OF_ABSENT_HEADER]: "/items,/total",
        },
      });
    const { calls, fetchImpl } = fakeDispatchFetch({ handler: () => respond() });
    const options = { session, dispatch, env: envAt(root), fetchImpl, now: () => NOW };
    const sinces = () => calls.map((call) => call.url.searchParams.get("since"));
    const omitted: SessionAnswersRead = {
      text: `${SESSION_ANSWERS_MARKER}\n\nThe list was left out at ${later}. Do not use an earlier list as the answer at this cut.`,
      source: "omitted",
    };

    expect(await readSessionAnswers(options)).toEqual(omitted);
    expect(sinces()).toEqual([SINCE, null]);

    expect(await readSessionAnswers(options)).toEqual(omitted);
    expect(sinces()).toEqual([SINCE, null, null]);
    expect(existsSync(cacheFile(root, session))).toBe(false);

    respond = () => listed(session, recent);
    expect((await readSessionAnswers(options)).source).toBe("fresh");
    expect(sinces()).toEqual([SINCE, null, null, null, SINCE]);
    await readSessionAnswers(options);
    expect(sinces()).toEqual([SINCE, null, null, null, SINCE, SINCE]);
  });

  test("an answers.json that names no cut still renders, its left-out question as left out by Dispatch", async () => {
    const root = stateDir();
    const session = newSession();
    const dispatch = dispatchAt();
    mkdirSync(join(root, "sessions", session), { recursive: true });
    writeFileSync(
      cacheFile(root, session),
      JSON.stringify({
        dispatch_url: dispatch.url,
        read_at: hoursAgo(0.5),
        total: 1,
        items: [unworded],
      })
    );
    const { fetchImpl } = fakeDispatchFetch({
      handler: () => json({ code: "INTERNAL", error: "database is down" }, 500),
    });
    const read = await readSessionAnswers({
      session,
      dispatch,
      env: envAt(root),
      fetchImpl,
      now: () => NOW,
    });
    expect(read.source).toBe("cache");
    expect(read.text).toContain("Question: left out by Dispatch");
  });
});
