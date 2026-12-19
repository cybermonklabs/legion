import { afterEach, beforeEach, expect, jest, spyOn, test } from "bun:test";
import { File as PlatformFile } from "node:buffer";
import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts/dispatch-api-constants";
import { until } from "@legion/test-fixtures/wait";
import { QueryClient, QueryObserver } from "@tanstack/react-query";
import { act } from "@testing-library/react";

import { onFakeClock, settle } from "../../__tests__/fake-clock";
import {
  type KeptTab,
  keptTab,
  keptWrites,
  keyMinted,
  type MemoryFiles,
  memoryFiles,
  pressedLongAgo,
  UnloadTarget,
} from "../../__tests__/kept-sends-harness";
import { renderOnQueue } from "../../__tests__/query-provider";
import { answerSends, type SendAnswers } from "../../__tests__/send-answers";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import {
  ApiError,
  api,
  NetworkError,
  RequestTimeoutError,
  type WriteBounds,
  type WriteRequest,
} from "../../api/client";
import { reachable, routeOf, unreachable } from "../../api/reachability";
import { useAskSnoozeMany } from "../inbox/useAskSnooze";
import { useIssueAssignee } from "../issue/useIssueAssignee";
import { press as pressOffer } from "../search/offer";
import { indexedDbFiles, type KeptFiles } from "./kept-files";
import {
  KEYED_SEND_ATTEMPT_MS,
  OneRequestPerWriteError,
  SEND_DEADLINE_MS,
  SendExpiredError,
  SendInterruptedError,
  SendStoppedError,
  WriteBoundError,
  WriteDiscardedError,
} from "./keyed-write";
import { useKeyedWrite } from "./useKeyedWrite";
import { KEPT_SEND_RESUME_MS, type KeptState, type KeptWrite, WriteStorage } from "./write-storage";
import { defineWriteKind, plainWrite, type Write, Writes, writesOf } from "./write-store";

/** A page's query client, signed in: the store stamps every write with this login at its press
 *  and resumes only this login's, as the app's does. */
function signedIn(login = "alice"): QueryClient {
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login });
  return client;
}

/** Moves the clock `ms` on, letting each timer's continuation run as it fires. */
async function tick(ms: number): Promise<void> {
  for (let left = ms; left > 0; left -= 100) {
    jest.advanceTimersByTime(Math.min(100, left));
    await settle();
  }
}

/** A fetch that failed: what the client makes of a browser's `TypeError`. */
const dropped = (path = "/api/v1/issues/CORE-1") =>
  new NetworkError(path, new TypeError("Failed to fetch"));

/** One attempt that tells `sent` the request as `api.send` does on the real path, then answers
 *  with `answer()`. */
function attemptOf(
  request: WriteRequest,
  answer: () => Promise<unknown>
): (bounds: WriteBounds) => Promise<unknown> {
  return (bounds) => {
    bounds.sent?.(request);
    return answer();
  };
}

const patch: WriteRequest = {
  body: { status: "done" },
  method: "PATCH",
  path: "/api/v1/issues/CORE-1",
};

/** A pin of CORE-1: a `PUT` sends no `Idempotency-Key`, since making it again is the same
 *  change. */
const put: WriteRequest = {
  body: { dismissed: [], seq: 2 },
  method: "PUT",
  path: "/api/v1/me/state/CORE-1",
};

/** The answers of this file's writes made from their request alone: a test's own spy on
 *  `api.send` takes over from it for that test. */
let sends: SendAnswers;
beforeEach(() => {
  sends = answerSends();
});
afterEach(() => sends.restore());

/** A status pick on CORE-1, as the indicator shows it, its attempts answered by `answer`. One on a
 *  line is made from its request alone, as every plain write on a line is. */
function statusWrite(
  writes: Writes,
  answer: () => Promise<unknown>,
  fields: { target?: string; label?: string } = {}
): Promise<unknown> {
  const press = {
    detail: null,
    kind: plainWrite,
    label: fields.label ?? "CORE-1 set to done",
    presentation: "indicator",
  } as const;
  return fields.target === undefined
    ? writes.run({ ...press, method: "PATCH", write: attemptOf(patch, answer) })
    : writes.run({ ...press, request: sends.answer({ ...patch }, answer), target: fields.target });
}

/** An upload of `file` to CORE-1, as the Artifacts tab presses one. */
function uploadOf(file: File): WriteRequest {
  const body = new FormData();
  body.set("name", file.name);
  body.set("file", file);
  return { body, method: "POST", path: "/api/v1/issues/CORE-1/artifacts" };
}

/** Presses an upload of `file` in `writes`, its attempts answered by `answer`. */
function uploadWrite(
  writes: Writes,
  file: File,
  answer: () => Promise<unknown>,
  retry?: { key?: string; replaces: number }
): Promise<unknown> {
  return writes.run({
    detail: null,
    file,
    kind: plainWrite,
    label: `Upload of ${file.name}`,
    method: "POST",
    presentation: "indicator",
    ...retry,
    write: attemptOf(uploadOf(file), answer),
  });
}

/** A browser's kept files whose `put` answers only when the test releases it, with the answer
 *  the test chooses: the window in which the page holds a file it has not kept yet. */
function heldFiles(): MemoryFiles & {
  /** The keys whose put is still unanswered. */
  pending: () => string[];
  /** Answers the put under `key`: `kept` false is a browser that kept nothing of it. */
  release: (key: string, kept?: boolean) => Promise<void>;
} {
  const files = memoryFiles();
  const held = new Map<string, { file: File; login: string; answer: (kept: boolean) => void }>();
  return {
    ...files,
    pending: () => [...held.keys()],
    put: (key, login, file) => {
      const { promise, resolve } = Promise.withResolvers<boolean>();
      held.set(key, { answer: resolve, file, login });
      return promise;
    },
    release: async (key, kept = true) => {
      const pending = held.get(key);
      if (pending === undefined) return;
      held.delete(key);
      if (kept) await files.put(key, pending.login, pending.file);
      pending.answer(kept);
    },
  };
}

const spec = new File(["spec body"], "spec.md", { type: "text/markdown" });
const once = new File(["spec body"], "once.bin", { type: "application/octet-stream" });

const unavailable = new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" });
const verdict = new ApiError(422, { code: "KEY_REUSED", error: "the key names another write" });

/** A store of a page of `tab`, signed in as `login`. */
function storeOf(tab = keptTab(), login = "alice", files = memoryFiles()) {
  return {
    client: signedIn(login),
    files,
    tab,
    writes: new Writes(signedIn(login), tab.page(), files),
  };
}

/** The write `writes` holds now, at `index` in press order. */
const row = (writes: Writes, index = 0): Write | undefined => writes.rows()[index];

const slot = (key: string) => `dispatch.write:${key}`;
/** The row id of the kept write `writes` cannot take up under `key`, for its Discard. */
const unreadId = (writes: Writes, key: string): number =>
  writes.unreadable().find((row) => row.key === key)?.id ?? -1;
const stopped = { refusal: { kind: "stopped" }, status: "refused" } as const;

function revise(tab: KeptTab, key: string, change: object): void {
  tab.storage.setItem(slot(key), JSON.stringify({ ...(tab.kept(key) as object), ...change }));
}

function keptUpload(tab: KeptTab, key: string, state: KeptState = { status: "sending" }): void {
  keptEntry(tab, key, state);
  revise(tab, key, {
    label: "Upload of once.bin",
    request: { form: [{ file: true, name: "file" }], method: "POST", path: uploadOf(once).path },
  });
}

const refuseKeep = () => {
  throw new DOMException("Storage refused the write", "QuotaExceededError");
};

const noAnswer = new Promise<never>(() => {});

interface StopOptions {
  readonly inline?: boolean | (() => boolean | "claim");
  readonly file?: File;
  readonly key?: string;
  readonly endsWithSession?: boolean;
  /** Awaited once the press is made, before the clock moves: a file keep a test releases. */
  readonly ready?: () => Promise<void>;
}

/** Presses a write in `writes` that is out past its deadline, stops it as Stop trying does, and
 *  answers the write as it stood when stopped. A press of `file` is an upload. Needs the fake clock. */
async function stopInline(writes: Writes, options: StopOptions = {}): Promise<Write> {
  const answer = Promise.withResolvers<never>();
  const request = options.file === undefined ? patch : uploadOf(options.file);
  const write = writes.run({
    detail: null,
    endsWithSession: options.endsWithSession,
    file: options.file,
    inline: options.inline ?? true,
    key: options.key,
    keyed: options.endsWithSession ? false : undefined,
    kind: plainWrite,
    label: "Change",
    method: options.file === undefined ? "PATCH" : "POST",
    presentation: "indicator",
    write: attemptOf(request, () => answer.promise),
  });
  const outcome = write.then(
    () => undefined,
    (error: unknown) => error
  );
  await settle();
  await options.ready?.();
  await settle();
  await tick(SEND_DEADLINE_MS);
  const held = writes.rows()[0];
  if (held === undefined) throw new Error("No write to stop");
  expect(writes.stop(held.id)).toBe(true);
  answer.reject(dropped());
  expect(await outcome).toBeInstanceOf(SendStoppedError);
  return held;
}

/** One write on CORE-1 kept in `tab` under `key` as it stood (`state`) when the page that pressed
 *  it went away, as the request it last went out as: a status pick unless a row names another, a
 *  plain write unless it names another kind (`of`). It is kept as the release before the issue
 *  was kept wrote it, with no `issue`. */
function keptEntry(
  tab: KeptTab,
  key: string,
  state: KeptState,
  request: WriteRequest = patch,
  of: { readonly kind: string; readonly detail: unknown } = { detail: null, kind: "write" }
): void {
  tab.storage.setItem(
    `dispatch.write:${key}`,
    JSON.stringify({
      ...of,
      key,
      label: "CORE-1 set to done",
      login: "alice",
      presentation: "indicator",
      pressedAt: Date.now(),
      request,
      sent: true,
      state,
      target: null,
      version: 1,
    })
  );
}

/** A page that has just resumed the one write kept in `tab` under `key` (`keptEntry`). */
function resuming(
  tab: KeptTab,
  key: string,
  state: KeptState,
  request: WriteRequest = patch,
  of: { readonly kind: string; readonly detail: unknown } = { detail: null, kind: "write" }
): Writes {
  keptEntry(tab, key, state, request, of);
  const writes = new Writes(signedIn(), tab.page(), memoryFiles());
  writes.resume("alice");
  return writes;
}

// One press is one key, and every attempt of that press carries it, so however many attempts
// reach Dispatch it is one write there. Only an attempt that ended short of Dispatch's verdict is
// made again: a connection that failed, an attempt gone silent, a 5xx, a 408, a 429, and the 409
// that says Dispatch is still running the first request under this key.
test("one key per press, reused by every attempt the store makes", async () => {
  await onFakeClock(async () => {
    const { writes } = storeOf();
    const answers: (() => Promise<unknown>)[] = [
      () => Promise.reject(dropped()),
      () => Promise.reject(new RequestTimeoutError(patch.path, KEYED_SEND_ATTEMPT_MS)),
      () => Promise.reject(unavailable),
      () => Promise.reject(new ApiError(408, { error: "request timeout" })),
      () => Promise.reject(new ApiError(429, { code: "RATE_LIMITED", error: "slow down" })),
      () => Promise.reject(new ApiError(409, { code: "KEY_IN_FLIGHT", error: "still running" })),
      async () => ({ key: "CORE-1" }),
    ];
    const keys: string[] = [];
    const saved = writes.run({
      detail: null,
      kind: plainWrite,
      label: "CORE-1 set to done",
      method: "PATCH",
      presentation: "indicator",
      write: (bounds) => {
        keys.push(bounds.key);
        bounds.sent?.(patch);
        return (answers.shift() ?? answers[0])?.() ?? Promise.resolve();
      },
    });
    await tick(40_000);
    expect(await saved).toEqual({ key: "CORE-1" });
    expect(keys).toHaveLength(7);
    expect(new Set(keys).size).toBe(1);
    expect(writes.rows()).toEqual([]);
  });
});

// A write of an issue tells that issue's listeners where it stands, from going out to settling.
// Its issue is its press's, or the issue of its request's path: at its press for a write made
// from its request, at its first attempt for one made by an attempt. A write naming no issue, or
// another, tells this one nothing.
test("a write of an issue tells that issue's listeners as it goes out and settles", async () => {
  await onFakeClock(async () => {
    const { writes } = storeOf();
    const told: string[] = [];
    const stop = writes.onIssueWrite("CORE-1", (phase, write) => {
      told.push(`${write.label}: ${phase}`);
    });
    const elsewhere: string[] = [];
    const stopOther = writes.onIssueWrite("CORE-2", (phase) => elsewhere.push(phase));

    // Named by its press: out at once, before its attempt starts.
    const answer = Promise.withResolvers<unknown>();
    const keep = writes.run({
      detail: null,
      issue: "CORE-1",
      kind: plainWrite,
      label: "Keep",
      method: "POST",
      presentation: "indicator",
      write: () => answer.promise,
    });
    expect(told).toEqual(["Keep: out"]);
    expect(writes.writesOutOf("CORE-1").map((write) => write.label)).toEqual(["Keep"]);
    answer.resolve({ kept: true });
    expect(await keep).toEqual({ kept: true });
    expect(told).toEqual(["Keep: out", "Keep: landed"]);
    expect(writes.writesOutOf("CORE-1")).toEqual([]);

    // Named by its first attempt's request, refused, and out again on its Retry.
    told.length = 0;
    let refuse = true;
    const refused = statusWrite(writes, () =>
      refuse ? Promise.reject(verdict) : Promise.resolve({ key: "CORE-1" })
    ).catch((error: unknown) => error);
    expect(await refused).toBe(verdict);
    expect(told).toEqual(["CORE-1 set to done: out", "CORE-1 set to done: refused"]);
    expect(row(writes)?.issue).toBe("CORE-1");
    refuse = false;
    writes.retry(row(writes)?.id ?? 0);
    await tick(1_000);
    expect(told.slice(2)).toEqual(["CORE-1 set to done: out", "CORE-1 set to done: landed"]);

    // Made from its request on a line: named at its press. One waiting its turn behind it,
    // discarded before it was sent, settles as discarded.
    told.length = 0;
    const first = Promise.withResolvers<unknown>();
    const ahead = statusWrite(writes, () => first.promise, { label: "Ahead", target: "issue" });
    const behind = statusWrite(writes, async () => null, {
      label: "Behind",
      target: "issue",
    }).catch((error: unknown) => error);
    expect(told).toEqual(["Ahead: out", "Behind: out"]);
    const waiting = writes.rows().find((write) => write.label === "Behind");
    expect(writes.discard(waiting?.id ?? 0)).toBe(true);
    expect(told).toEqual(["Ahead: out", "Behind: out", "Behind: discarded"]);
    first.resolve({ key: "CORE-1" });
    await ahead;
    await behind;
    expect(told.at(-1)).toBe("Ahead: landed");

    // A pin's request names no issue in its path; a write of another issue tells that one.
    told.length = 0;
    await writes.run({
      detail: null,
      kind: plainWrite,
      label: "Pin",
      method: "PUT",
      presentation: "indicator",
      write: attemptOf(put, async () => ({ seq: 3 })),
    });
    await writes.run({
      detail: null,
      issue: "CORE-2",
      kind: plainWrite,
      label: "Other",
      method: "POST",
      presentation: "indicator",
      write: async () => ({ key: "CORE-2" }),
    });
    expect(told).toEqual([]);
    expect(elsewhere).toEqual(["out", "landed"]);
    stop();
    stopOther();
  });
});

// A listener's removal takes away that listener alone, however often it is called: called again
// once another listener of its issue has come, it leaves that one hearing each write of the issue.
test("a listener's removal, called again, takes no other listener of its issue away", async () => {
  await onFakeClock(async () => {
    const { writes } = storeOf();
    const stopFirst = writes.onIssueWrite("CORE-1", () => undefined);
    stopFirst();
    const told: string[] = [];
    const stopSecond = writes.onIssueWrite("CORE-1", (phase, write) => {
      told.push(`${write.label}: ${phase}`);
    });
    stopFirst();
    await writes.run({
      detail: null,
      issue: "CORE-1",
      kind: plainWrite,
      label: "Keep",
      method: "POST",
      presentation: "indicator",
      write: async () => ({ kept: true }),
    });
    expect(told, "the listener that stayed heard nothing").toEqual(["Keep: out", "Keep: landed"]);
    stopSecond();
  });
});

// Dispatch's verdict ends the write: a 4xx it answered is not made again, and the write stays for
// the reader with that refusal until Discard drops it. An error of the page's own - a bug - is
// refused at once too, never retried for good.
test("a 4xx, or an error of the page's own, refuses at once and waits for the reader", async () => {
  await onFakeClock(async () => {
    const { writes } = storeOf();
    let attempts = 0;
    const refused = statusWrite(writes, () => {
      attempts += 1;
      return Promise.reject(verdict);
    }).catch((error: unknown) => error);
    await settle();
    expect(await refused).toBe(verdict);
    const write = row(writes);
    expect(write).toMatchObject({
      label: "CORE-1 set to done",
      refusal: verdict,
      status: "refused",
    });
    await tick(60_000);
    expect(attempts).toBe(1);
    expect(writes.discard(write?.id ?? 0)).toBe(true);
    expect(writes.rows()).toEqual([]);

    const bug = new Error("bug");
    let buggy = 0;
    const failed = statusWrite(writes, () => {
      buggy += 1;
      return Promise.reject(bug);
    }).catch((error: unknown) => error);
    await tick(60_000);
    expect(await failed).toBe(bug);
    expect(buggy).toBe(1);
  });
});

// Past its deadline a write is late and the reader may stop it: no attempt follows the one in
// flight, it ends with `SendStoppedError`, and Retry asks again under the same key. A Retry after
// Dispatch's own refusal goes under a new key, since Dispatch replays the refusal it stored.
test("Stop trying ends a late write, and Retry keeps its key until Dispatch has refused", async () => {
  await onFakeClock(async () => {
    const { writes } = storeOf();
    const keys: string[] = [];
    let answer: () => Promise<unknown> = () => Promise.reject(unavailable);
    const stopped = writes
      .run({
        detail: null,
        kind: plainWrite,
        label: "CORE-1 set to done",
        method: "PATCH",
        presentation: "indicator",
        write: (bounds) => {
          keys.push(bounds.key);
          bounds.sent?.(patch);
          return answer();
        },
      })
      .catch((error: unknown) => error);
    await tick(SEND_DEADLINE_MS + 1_000);
    const late = row(writes);
    expect(late?.status).toBe("late");
    const before = keys.length;
    expect(writes.stop(late?.id ?? 0)).toBe(true);
    await tick(30 * 60_000);
    expect(await stopped).toBeInstanceOf(SendStoppedError);
    expect(keys).toHaveLength(before);
    expect(row(writes)?.status).toBe("refused");

    answer = () => Promise.reject(verdict);
    writes.retry(row(writes)?.id ?? 0);
    await settle();
    expect(keys.at(-1)).toBe(keys[0]);

    answer = async () => ({ key: "CORE-1" });
    writes.retry(row(writes)?.id ?? 0);
    await settle();
    expect(keys.at(-1)).not.toBe(keys[0]);
    expect(writes.rows()).toEqual([]);
  });
});

// A write is kept from its press, so a reload takes it up again under its key - which Dispatch
// answers with what the first did - and makes it once. One pressed longer ago than five minutes is
// not made again on its own: it comes back refused, for Retry under its key or Discard - as one the
// reader stopped where its request went out, since it may have landed. A PUT and a DELETE are kept
// and resumed like any write (W29).
test("a write survives a reload and resumes once, PUT included, and an old one comes back refused", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const send = spyOn(api, "send").mockResolvedValue({ key: "CORE-1" } as never);
    const put: WriteRequest = {
      body: { until: "2026-11-01T00:00:00Z" },
      method: "PUT",
      path: "/api/v1/asks/ask-1/snooze",
    };
    const before = new Writes(signedIn(), tab.page(), memoryFiles());
    try {
      const hang = () => Promise.withResolvers<never>().promise;
      void statusWrite(before, hang).catch(() => {});
      void before
        .run({
          detail: null,
          kind: plainWrite,
          label: "Ask snoozed",
          method: "PUT",
          presentation: "indicator",
          write: attemptOf(put, hang),
        })
        .catch(() => {});
      await settle();
      const [patchKey, putKey] = before.rows().map((write) => write.key);
      expect(tab.kept(patchKey ?? "")).toMatchObject({
        kind: "write",
        login: "alice",
        state: { status: "sending" },
      });

      const after = new Writes(signedIn(), tab.page(), memoryFiles());
      after.resume("alice");
      await settle();
      const resent: unknown[] = send.mock.calls.map((call) => [
        call[0],
        (call[1] as WriteBounds).key,
      ]);
      expect(resent).toEqual([
        [patch, patchKey],
        [put, putKey],
      ]);
      expect(after.rows()).toEqual([]);
      expect(tab.kept(patchKey ?? "")).toBeUndefined();

      const old = new Writes(signedIn(), tab.page(), memoryFiles());
      void statusWrite(old, hang).catch(() => {});
      await settle();
      const oldKey = row(old)?.key ?? "";
      pressedLongAgo(tab, oldKey);
      const later = new Writes(signedIn(), tab.page(), memoryFiles());
      later.resume("alice");
      await settle();
      expect(send).toHaveBeenCalledTimes(2);
      const resumed = row(later);
      expect(resumed).toMatchObject({ label: "CORE-1 set to done", status: "refused" });
      const refusal = resumed?.status === "refused" ? resumed.refusal : undefined;
      expect(refusal).toBeInstanceOf(SendStoppedError);
      expect(refusal).not.toBeInstanceOf(SendInterruptedError);
    } finally {
      send.mockRestore();
      tab.close();
    }
  });
});

/** A reply to an ask, as the reply composer posts it: a `POST`, which goes under its key. */
const reply: WriteRequest = {
  body: { body: "Ship it on Friday" },
  method: "POST",
  path: "/api/v1/asks/ask-1/comments",
};

/** Presses `reply` in `writes`, labelled `label`, which does `made` once it lands: its request
 *  goes out under its key and is never answered, as the page a reload ends leaves it. Answers its
 *  key. */
async function sentUnanswered(writes: Writes, label: string, made: string): Promise<string> {
  void writes
    .run({
      detail: null,
      kind: plainWrite,
      label,
      made,
      method: "POST",
      presentation: "indicator",
      write: attemptOf(reply, () => Promise.withResolvers<never>().promise),
    })
    .catch(() => {});
  await settle();
  return row(writes)?.key ?? "";
}

/** Records the `Idempotency-Key` of each request the page sends, as Dispatch receives it, and
 *  answers each with `answer`. */
function recordedKeys(answer: () => Promise<Response>): {
  readonly keys: (string | null)[];
  readonly restore: () => void;
} {
  const keys: (string | null)[] = [];
  const fetched = spyOn(globalThis, "fetch").mockImplementation((async (
    _input: RequestInfo | URL,
    init?: RequestInit
  ) => {
    keys.push(new Headers(init?.headers).get("Idempotency-Key"));
    return answer();
  }) as typeof fetch);
  return { keys, restore: () => fetched.mockRestore() };
}

/** Dispatch's answer to a reply it made. */
const posted = () =>
  Promise.resolve(
    new Response("{}", { headers: { "Content-Type": "application/json" }, status: 201 })
  );

// A write a reload interrupted after its request went out may have landed. Pressed longer ago than
// a page makes one again on its own, it comes back as one the reader stopped - never as one that
// was not sent - with its own word for what it may have been, and its Retry asks Dispatch again
// under its own key, which Dispatch answers with what the first request did.
test("unknown outcome: a write a reload interrupted after its request went out, pressed long ago, retries under its own key", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const sent = recordedKeys(posted);
    try {
      const before = new Writes(signedIn(), tab.page(), memoryFiles());
      const key = await sentUnanswered(before, "Reply on “Ship it?”", "posted");
      expect(tab.kept(key)).toMatchObject({ carried: "POST", made: "posted" });
      pressedLongAgo(tab, key);

      const after = new Writes(signedIn(), tab.page(), memoryFiles());
      after.resume("alice");
      await settle();
      const resumed = row(after);
      expect(resumed).toMatchObject({ key, made: "posted", status: "refused" });
      const refusal = resumed?.status === "refused" ? resumed.refusal : undefined;
      expect(refusal).toBeInstanceOf(SendStoppedError);
      expect(refusal).not.toBeInstanceOf(SendInterruptedError);
      expect(sent.keys).toEqual([]);

      after.retry(resumed?.id ?? 0);
      await settle();
      expect(sent.keys).toEqual([key]);
      expect(after.rows()).toEqual([]);
    } finally {
      sent.restore();
      tab.close();
    }
  });
});

// The same write, pressed less than five minutes before the reload, is shown as no refusal at all:
// the page makes it again on its own under its key, as the write it was, its own word for what it
// may have been included, and Dispatch answers it with what the first request did.
test("unknown outcome: a write a reload interrupted after its request went out, pressed lately, is sent again on its own under its key", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const answer = Promise.withResolvers<Response>();
    const sent = recordedKeys(() => answer.promise);
    try {
      const before = new Writes(signedIn(), tab.page(), memoryFiles());
      const key = await sentUnanswered(before, "Approval of spec.md", "recorded");

      const after = new Writes(signedIn(), tab.page(), memoryFiles());
      after.resume("alice");
      await settle();
      expect(sent.keys).toEqual([key]);
      expect(row(after)).toMatchObject({ key, made: "recorded", status: "sending" });

      answer.resolve(await posted());
      await settle();
      expect(after.rows()).toEqual([]);
      expect(tab.kept(key)).toBeUndefined();
    } finally {
      sent.restore();
      tab.close();
    }
  });
});

// A write keeps the issue its caller named, so one resumed after a reload is a write of that
// issue again, though its request's path - a Keep's, under the document - names none. An entry
// kept before the issue was kept holds none, and resumes naming the issue of its request's path.
test("a resumed write names the issue it was kept with, or else its request's path", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const send = spyOn(api, "send").mockResolvedValue({ kept: true } as never);
    const keep: WriteRequest = {
      body: { text_sha256: "sha" },
      method: "POST",
      path: "/api/v1/artifacts/artifact-1/blocks/block-1/keep",
    };
    const before = new Writes(signedIn(), tab.page(), memoryFiles());
    try {
      void before
        .run({
          detail: null,
          issue: "CORE-1",
          kind: plainWrite,
          label: "Keep",
          method: "POST",
          presentation: "indicator",
          write: attemptOf(keep, () => Promise.withResolvers<never>().promise),
        })
        .catch(() => {});
      await settle();
      const key = row(before)?.key ?? "";
      expect(tab.kept(key)).toMatchObject({ issue: "CORE-1" });

      const after = new Writes(signedIn(), tab.page(), memoryFiles());
      const told: string[] = [];
      const stop = after.onIssueWrite("CORE-1", (phase, write) =>
        told.push(`${write.label}: ${phase}`)
      );
      after.resume("alice");
      await settle();
      stop();
      expect(told).toEqual(["Keep: out", "Keep: landed"]);

      keptEntry(tab, "unnamed", { status: "sending" });
      const older = new Writes(signedIn(), tab.page(), memoryFiles());
      const toldOlder: string[] = [];
      const stopOlder = older.onIssueWrite("CORE-1", (phase, write) =>
        toldOlder.push(`${write.label}: ${phase}`)
      );
      older.resume("alice");
      await settle();
      stopOlder();
      expect(toldOlder).toEqual(["CORE-1 set to done: out", "CORE-1 set to done: landed"]);
    } finally {
      send.mockRestore();
      tab.close();
    }
  });
});

/** A write that builds its request at each attempt, as a composer's send does, and whose attempt
 *  stays out once that request has gone. */
const composedHeldWrite = defineWriteKind<null>({
  kept: (value): value is null => value === null,
  name: "test-composed-held",
  resume: () => (bounds) => {
    bounds.sent?.(patch);
    return Promise.withResolvers<never>().promise;
  },
});

// A resumed write that went out before, kept with no issue and no request, learns its issue from
// the request its attempt sends. Its row names that issue from then on, as `writesOutOf` and the
// issue's listeners do: the store shows the write it tells of.
test("a resumed write that learns its issue from its attempt names it in its row at once", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const key = keyMinted(Date.now());
    tab.storage.setItem(
      `dispatch.write:${key}`,
      JSON.stringify({
        detail: null,
        key,
        kind: composedHeldWrite.name,
        label: "A message",
        login: "alice",
        presentation: "composer",
        pressedAt: Date.now(),
        request: null,
        sent: true,
        state: { status: "sending" },
        target: null,
        version: 1,
      })
    );
    const writes = new Writes(signedIn(), tab.page(), memoryFiles());
    const told: string[] = [];
    const stop = writes.onIssueWrite("CORE-1", (phase) => told.push(phase));
    try {
      writes.resume("alice");
      await settle();
      expect(told).toEqual(["out"]);
      expect(row(writes)?.issue, "the row of the write CORE-1's listeners were told of").toBe(
        "CORE-1"
      );
      expect(writes.writesOutOf("CORE-1")).toEqual(writes.rows());
    } finally {
      stop();
      tab.close();
    }
  });
});

// A write pressed in this page before the app takes up what a reload kept is kept in the tab from
// its press, so the take-up finds it there too: it is this page's write, already in its line, and
// is not taken up a second time beside itself. The app's resume runs in the shell's effect, which
// React runs after every effect of the shell's children, so a child's write on mount comes first.
test("a write pressed before the take-up of a reload's writes is not taken up beside itself", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const writes = new Writes(signedIn(), tab.page(), memoryFiles());
    try {
      const hang = () => Promise.withResolvers<never>().promise;
      void statusWrite(writes, hang).catch(() => {});
      await settle();
      const key = row(writes)?.key ?? "";
      expect(tab.kept(key)).toMatchObject({ login: "alice", state: { status: "sending" } });

      writes.resume("alice");
      await settle();
      expect(writes.rows().map((write) => write.key)).toEqual([key]);
      expect(tab.kept(key)).toMatchObject({ login: "alice" });
    } finally {
      tab.close();
    }
  });
});

// W24. An upload's file is kept apart from its request, under the write's key, so a reload makes
// the upload again with the same file; it goes once the upload lands.
test("an upload's file survives a reload and the upload resumes with it", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const files = memoryFiles();
    const send = spyOn(api, "send").mockResolvedValue({ artifact: {}, version: {} } as never);
    const before = new Writes(signedIn(), tab.page(), files);
    try {
      void uploadWrite(before, spec, () => Promise.withResolvers<never>().promise).catch(() => {});
      await settle();
      const key = row(before)?.key ?? "";
      expect(files.rows.get(key)).toBe(spec);
      expect(tab.kept(key)).toMatchObject({
        request: {
          form: [
            { name: "name", value: "spec.md" },
            { file: true, name: "file" },
          ],
          method: "POST",
        },
      });

      const after = new Writes(signedIn(), tab.page(), files);
      after.resume("alice");
      await settle();
      expect(send).toHaveBeenCalledTimes(1);
      const [resent, bounds] = send.mock.calls[0] ?? [];
      expect(bounds?.key).toBe(key);
      const body = resent?.body as FormData;
      expect(body.get("name")).toBe("spec.md");
      expect((body.get("file") as File).name).toBe("spec.md");
      expect(after.rows()).toEqual([]);
      expect(files.rows.has(key)).toBe(false);
    } finally {
      send.mockRestore();
      tab.close();
    }
  });
});

// W24. A Retry Dispatch's refusal sends under a new key takes the upload's file with it: the file
// is kept under the key its attempt carries, so one row is left, under the new key, and a reload
// makes the upload again from it.
test("a retried upload's file moves to its new key, and a reload resumes it there", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const files = memoryFiles();
    const send = spyOn(api, "send").mockResolvedValue({ artifact: {}, version: {} } as never);
    const before = new Writes(signedIn(), tab.page(), files);
    try {
      let answer: () => Promise<unknown> = () => Promise.reject(verdict);
      void uploadWrite(before, spec, () => answer()).catch(() => {});
      await settle();
      const refused = row(before);
      expect(refused?.status).toBe("refused");

      answer = () => Promise.withResolvers<never>().promise;
      before.retry(refused?.id ?? 0);
      await settle();
      const key = row(before)?.key ?? "";
      expect(key).not.toBe(refused?.key);
      expect([...files.rows.keys()]).toEqual([key]);

      // With no file under the new key the resumed upload has no request to make (`requestFrom`)
      // and no attempt: that this one goes out under that key is the file found there.
      const after = new Writes(signedIn(), tab.page(), files);
      after.resume("alice");
      await settle();
      expect(send).toHaveBeenCalledTimes(1);
      expect((send.mock.calls[0]?.[1] as WriteBounds | undefined)?.key).toBe(key);
      expect(after.rows()).toEqual([]);
    } finally {
      send.mockRestore();
      tab.close();
    }
  });
});

// W25. The page never keeps, and never sends, anything that points at an upload's file before
// that file is kept: a record naming a key IndexedDB holds no file under is a write a reload
// drops with nothing shown and nothing sent. The press still joins at once - the indicator
// reads `Saving 1 change…` from it, and a sign-out still reaches it - and its deadline starts
// with its attempt, so a slow keep never makes it late before it has been sent.
test("an upload is neither kept nor sent until its file is kept", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const files = heldFiles();
    const writes = new Writes(signedIn(), tab.page(), files);
    try {
      let attempts = 0;
      void uploadWrite(writes, once, () => {
        attempts += 1;
        return Promise.withResolvers<never>().promise;
      }).catch(() => {});
      await settle();
      const key = row(writes)?.key ?? "";
      expect(row(writes)?.status).toBe("sending");
      await tick(SEND_DEADLINE_MS + 1_000);
      expect(attempts).toBe(0);
      expect(row(writes)?.status).toBe("sending");
      expect(tab.kept(key)).toBeUndefined();

      await files.release(key);
      await settle();
      expect(attempts).toBe(1);
      expect(files.rows.get(key)).toBe(once);
      expect(tab.kept(key)).toMatchObject({ key, sent: true, state: { status: "sending" } });
    } finally {
      tab.close();
    }
  });
});

// W25. A Retry Dispatch's verdict sends under a new key waits the same way: the file is put
// under the new key first, and until it is there the write stands refused under its old key
// with its old file, so a reload inside that window brings it back for the reader to retry
// again. Nothing names the new key before the file is under it, and the old row goes only
// once it does.
test("a retried upload keeps its old key and file until the new key's file is kept", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const files = heldFiles();
    const writes = new Writes(signedIn(), tab.page(), files);
    try {
      let attempts = 0;
      void uploadWrite(writes, once, () => {
        attempts += 1;
        return Promise.reject(verdict);
      }).catch(() => {});
      await settle();
      const old = row(writes)?.key ?? "";
      await files.release(old);
      await settle();
      const refused = row(writes);
      expect(refused?.status).toBe("refused");
      expect(attempts).toBe(1);

      writes.retry(refused?.id ?? 0);
      await settle();
      expect(row(writes)?.status).toBe("refused");
      expect(row(writes)?.key).toBe(old);
      expect(tab.kept(old)).toMatchObject({ state: { status: "refused" } });
      expect([...files.rows.keys()]).toEqual([old]);
      expect(attempts).toBe(1);

      // Nothing but the put itself knows the new key while the write stands under its old one.
      const next = files.pending()[0] ?? "";
      expect(next).not.toBe(old);
      expect(tab.kept(next)).toBeUndefined();

      // The key moves, the old record and the old file go, and the attempt follows, all in the
      // tick the put answers in.
      await files.release(next);
      await settle();
      expect(row(writes)?.key).toBe(next);
      expect(attempts).toBe(2);
      expect(tab.kept(old)).toBeUndefined();
      expect(tab.kept(next)).toMatchObject({ key: next });
      expect([...files.rows.keys()]).toEqual([next]);
    } finally {
      tab.close();
    }
  });
});

// W25. A reload inside that window loses nothing: the page the reader comes back to reads the
// refused write under its old key, with its file, and offers Retry again. Before this ordering
// the record named the new key while no file was under it yet, so the page after the reload had
// nothing to make the upload from and dropped it with nothing shown and nothing sent.
test("a reload inside a Retry's keep brings the refused upload back with its file", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const files = heldFiles();
    const before = new Writes(signedIn(), tab.page(), files);
    try {
      void uploadWrite(before, once, () => Promise.reject(verdict)).catch(() => {});
      await settle();
      const old = row(before)?.key ?? "";
      await files.release(old);
      await settle();
      before.retry(row(before)?.id ?? 0);
      await settle();

      const after = new Writes(signedIn(), tab.page(), files);
      after.resume("alice");
      await settle();
      const back = row(after);
      expect(back?.status).toBe("refused");
      expect(back?.key).toBe(old);
      expect(files.rows.get(old)).toBe(once);
    } finally {
      tab.close();
    }
  });
});

// W25. A browser that keeps nothing - one with no IndexedDB, or one that refuses to open it for
// a quota or a storage policy - says so, and the page then keeps no record of the upload at all
// rather than one naming a file that is not there: the upload goes out and lands as it always
// did, leaving is still confirmed while it is out, and a reload finds nothing to resume. That
// last is the one loss this leaves, and it is the loss a browser with no IndexedDB always had.
test("an upload whose file is not kept is sent, kept nowhere, and still confirmed on leaving", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const files = heldFiles();
    const unload = new UnloadTarget();
    const writes = new Writes(signedIn(), tab.page(unload), files);
    try {
      let attempts = 0;
      void uploadWrite(writes, once, () => {
        attempts += 1;
        return Promise.withResolvers<never>().promise;
      }).catch(() => {});
      await settle();
      const key = row(writes)?.key ?? "";

      await files.release(key, false);
      await settle();
      expect(attempts).toBe(1);
      expect(row(writes)?.status).toBe("sending");
      expect(tab.kept(key)).toBeUndefined();
      expect(files.rows.has(key)).toBe(false);
      expect(unload.asks()).toBe(true);

      const after = new Writes(signedIn(), tab.page(), files);
      after.resume("alice");
      await settle();
      expect(after.rows()).toEqual([]);
    } finally {
      tab.close();
    }
  });
});

// A new-key Retry whose file was not kept leaves the earlier record and file until its request
// goes out under the new key: from then a reload would take that refusal up for a Retry under a
// third key while the request under the second may land, so they go, and the row says a reload
// loses the write.
test("a retried upload whose file is not kept moves its key, and lets go of its earlier record and file once its request goes out", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const files = heldFiles();
    const writes = new Writes(signedIn(), tab.page(), files);
    try {
      let attempts = 0;
      void uploadWrite(writes, once, () => {
        attempts += 1;
        return Promise.reject(verdict);
      }).catch(() => {});
      await settle();
      const old = row(writes)?.key ?? "";
      await files.release(old);
      await settle();
      writes.retry(row(writes)?.id ?? 0);
      await settle();
      expect(tab.kept(old)).toMatchObject({ key: old, state: { status: "refused" } });
      expect(files.rows.get(old)).toBe(once);

      const next = files.pending()[0] ?? "";
      await files.release(next, false);
      await settle();
      expect(row(writes)).toMatchObject({ key: next, status: "refused", storageRefused: true });
      expect(attempts).toBe(2);
      expect(tab.kept(old)).toBeUndefined();
      expect(tab.kept(next)).toBeUndefined();
      expect(files.rows.has(old)).toBe(false);
      expect(files.rows.has(next)).toBe(false);
    } finally {
      tab.close();
    }
  });
});

// A Retry under a new key of a write Dispatch refused, whose record storage refuses: once its
// request goes out, the refused record it moved from goes too, so a reload cannot take that
// refusal up for a Retry under a third key while the request under the second may land. The row
// says a reload loses the write, and a reload finds nothing. Where storage keeps the new record,
// a reload makes the write again under the second key alone.
for (const refused of [true, false]) {
  test(`a Retry under a new key whose record storage ${refused ? "refuses lets go of the refused record once its request goes out, and a reload finds nothing" : "keeps is made again by a reload under that key alone"}`, async () => {
    await onFakeClock(async () => {
      const tab = keptTab();
      const writes = new Writes(signedIn(), tab.page(), memoryFiles());
      try {
        const keys: string[] = [];
        let answer: () => Promise<unknown> = () => Promise.reject(verdict);
        void writes
          .run({
            detail: null,
            kind: plainWrite,
            label: "CORE-1 set to done",
            method: "PATCH",
            presentation: "indicator",
            write: (bounds) => {
              keys.push(bounds.key);
              bounds.sent?.(patch);
              return answer();
            },
          })
          .catch(() => {});
        await settle();
        expect(row(writes)?.status).toBe("refused");
        const old = keys[0] ?? "";
        // Dispatch makes the change the Retry asks for, but its answer never reaches the page.
        answer = () => noAnswer;
        const save = refused
          ? spyOn(tab.storage, "setItem").mockImplementation(refuseKeep)
          : undefined;
        writes.retry(row(writes)?.id ?? 0);
        await settle();
        save?.mockRestore();
        const next = keys[1] ?? "";
        expect(next).not.toBe(old);
        expect(row(writes)).toMatchObject({
          key: next,
          status: "sending",
          storageRefused: refused,
        });
        expect(tab.kept(old)).toBeUndefined();

        const send = spyOn(api, "send").mockResolvedValue({} as never);
        const reloaded = new Writes(signedIn(), tab.page(), memoryFiles());
        reloaded.resume("alice");
        await settle();
        if (refused) expect(reloaded.rows()).toEqual([]);
        expect(send.mock.calls.map(([, bounds]) => bounds.key)).toEqual(refused ? [] : [next]);
      } finally {
        tab.close();
      }
    });
  });
}

// W26. A write belongs to the person who pressed it: another login's kept write is dropped unmade
// on load, and once someone else is signed in, every write of another login stops and goes - in
// memory and in storage - and its press is refused.
test("a write of another login is dropped, kept or in flight", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const send = spyOn(api, "send").mockResolvedValue({} as never);
    const alice = new Writes(signedIn("alice"), tab.page(), memoryFiles());
    try {
      let attempts = 0;
      const pressed = statusWrite(alice, () => {
        attempts += 1;
        return Promise.reject(dropped());
      }).catch((error: unknown) => error);
      await settle();
      const key = row(alice)?.key ?? "";
      expect(row(alice)?.login).toBe("alice");

      const bob = new Writes(signedIn("bob"), tab.page(), memoryFiles());
      bob.resume("bob");
      await settle();
      expect(send).not.toHaveBeenCalled();
      expect(tab.kept(key)).toBeUndefined();

      alice.signedIn("bob");
      expect(await pressed).toBeInstanceOf(SendStoppedError);
      expect(alice.rows()).toEqual([]);
      const after = attempts;
      await tick(60_000);
      expect(attempts).toBe(after);
      expect(tab.kept(key)).toBeUndefined();
    } finally {
      send.mockRestore();
      tab.close();
    }
  });
});

/** A composer's refused send, as far as the store is concerned: a write whose record is the
 *  reader's draft, kept with it. */
const draftWrite = defineWriteKind<{ readonly draft: string }>({
  kept: (value): value is { readonly draft: string } =>
    typeof value === "object" && value !== null && typeof Reflect.get(value, "draft") === "string",
  name: "test-draft",
});

/** Alice's writes when her session lapses: one being tried (an upload, its file kept), and one
 *  Dispatch refused, holding her draft. */
async function lapsedWrites() {
  const tab = keptTab();
  const files = memoryFiles();
  const writes = new Writes(signedIn("alice"), tab.page(), files);
  const file = new File(["spec body"], "spec.md", { type: "text/markdown" });
  let up = false;
  let attempts = 0;
  const out = writes
    .run({
      detail: null,
      file,
      kind: plainWrite,
      label: "Upload of spec.md",
      method: "PATCH",
      presentation: "indicator",
      write: attemptOf(patch, () => {
        attempts += 1;
        return up ? Promise.resolve({ ok: true }) : Promise.reject(dropped());
      }),
    })
    .catch((error: unknown) => error);
  void writes
    .run({
      detail: { draft: "My only copy of this" },
      kind: draftWrite,
      label: "Message",
      method: "PATCH",
      presentation: "composer",
      write: attemptOf(patch, () => Promise.reject(verdict)),
    })
    .catch(() => {});
  await settle();
  const [upload, draft] = writes.rows();
  writes.signedIn(undefined);
  await settle();
  return {
    attempts: () => attempts,
    draftKey: draft?.key ?? "",
    files,
    out,
    tab,
    up: () => {
      up = true;
    },
    uploadKey: upload?.key ?? "",
    writes,
  };
}

// W32. A session that lapses - whoami answers 401 - keeps the person's own writes: every one out
// stops trying and nothing more is sent, but each stays, in memory and in storage, a refused
// one's draft and an upload's file with it. Once the same person signs in again they go on: the
// one out is made again under its key, and the refusal is still there for Retry or Discard.
test("a lapsed session keeps its writes, and the same login's sign-in resumes them", async () => {
  await onFakeClock(async () => {
    const lapsed = await lapsedWrites();
    const { files, tab, writes } = lapsed;
    try {
      expect(writes.rows().map((write) => write.status)).toEqual(["queued", "refused"]);
      expect(tab.kept(lapsed.uploadKey)).toBeDefined();
      expect(tab.kept(lapsed.draftKey)).toMatchObject({
        detail: { draft: "My only copy of this" },
      });
      expect(files.rows.has(lapsed.uploadKey)).toBe(true);
      const stopped = lapsed.attempts();
      await tick(60_000);
      expect(lapsed.attempts()).toBe(stopped);

      lapsed.up();
      writes.signedIn("alice");
      await settle();
      expect(await lapsed.out).toEqual({ ok: true });
      expect(lapsed.attempts()).toBe(stopped + 1);
      expect(writes.rows()).toMatchObject([
        { detail: { draft: "My only copy of this" }, status: "refused" },
      ]);
      expect(tab.kept(lapsed.draftKey)).toMatchObject({
        detail: { draft: "My only copy of this" },
      });
      expect(files.rows.has(lapsed.uploadKey)).toBe(false);
    } finally {
      tab.close();
    }
  });
});

// W32. Only someone else's sign-in after the lapse drops them: then they go, in memory and in
// storage, files included, and the press is refused.
test("a lapsed session's writes go once another login signs in", async () => {
  await onFakeClock(async () => {
    const lapsed = await lapsedWrites();
    const { files, tab, writes } = lapsed;
    try {
      writes.signedIn("bob");
      await settle();
      expect(await lapsed.out).toBeInstanceOf(SendStoppedError);
      expect(writes.rows()).toEqual([]);
      expect(tab.kept(lapsed.uploadKey)).toBeUndefined();
      expect(tab.kept(lapsed.draftKey)).toBeUndefined();
      expect(files.rows.has(lapsed.uploadKey)).toBe(false);
    } finally {
      tab.close();
    }
  });
});

// W32. Dispatch answers a write whose session lapsed `401`, and nothing ran (the key is untouched):
// the write is not refused - it is asked again under its key - and the page reads who is signed in
// again, so a lapse it learns of this way holds every write until the sign-in that follows.
test("a write answered 401 is asked again under its key, and whoami is read again", async () => {
  await onFakeClock(async () => {
    const client = signedIn("alice");
    const invalidate = spyOn(client, "invalidateQueries");
    const writes = new Writes(client, keptTab().page(), memoryFiles());
    let answers = 0;
    const keys: string[] = [];
    const landed = writes.run({
      detail: null,
      kind: plainWrite,
      label: "CORE-1 set to done",
      method: "PATCH",
      presentation: "indicator",
      write: (bounds) => {
        keys.push(bounds.key);
        answers += 1;
        return answers === 1
          ? Promise.reject(new ApiError(401, { error: "unauthorized" }))
          : Promise.resolve({ key: "CORE-1" });
      },
    });
    await settle();
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ["whoami"] });
    expect(row(writes)?.status).toBe("sending");
    await tick(1_000);
    expect(await landed).toEqual({ key: "CORE-1" });
    expect(new Set(keys).size).toBe(1);
  });
});

// A write Dispatch keeps answering 401 while the page's sign-in check, read again each time, still
// names the person who pressed it is no lapse: it is Dispatch's refusal, and the surface is told
// it, rather than waiting on a sign-in that already holds. A 401 is asked again once after the
// check says the person is signed in (a session that rotated between the two), and the second is
// the verdict.
test("a write answered 401 again while its person is still signed in is refused", async () => {
  await onFakeClock(async () => {
    const client = signedIn("alice");
    const whoami = new QueryObserver(client, {
      queryFn: async () => ({ event_head: "0", kind: "user" as const, login: "alice" }),
      queryKey: ["whoami"],
    });
    const stop = whoami.subscribe(() => {});
    const writes = new Writes(client, keptTab().page(), memoryFiles());
    try {
      let attempts = 0;
      const refused = statusWrite(writes, () => {
        attempts += 1;
        return Promise.reject(
          new ApiError(401, { code: "UNAUTHENTICATED", error: "sign in again" })
        );
      }).catch((error: unknown) => error);
      await tick(5_000);
      expect(await refused).toMatchObject({ status: 401 });
      expect(attempts).toBe(2);
      expect(row(writes)).toMatchObject({ status: "refused" });
      await tick(30_000);
      expect(attempts).toBe(2);
    } finally {
      stop();
    }
  });
});

// Two writes answered 401 at once, while the sign-in check the first one asked for is still out:
// the second's ask cancels that check and starts its own (`askSignInAgain`). The first waits for
// that newer check's answer rather than reading the cancelled check as no answer, so each write is
// Dispatch's refusal at its second 401, as a write alone is.
test("two writes answered 401 at once while the sign-in check is out are each refused at their second 401", async () => {
  await onFakeClock(async () => {
    const client = signedIn("alice");
    const whoami = new QueryObserver(client, {
      // The check answers a while after it is asked, on the held clock, so the second write's ask
      // comes while the first write's check is still out.
      queryFn: () => {
        const check = Promise.withResolvers<{ event_head: string; kind: "user"; login: string }>();
        setTimeout(() => check.resolve({ event_head: "0", kind: "user", login: "alice" }), 200);
        return check.promise;
      },
      queryKey: ["whoami"],
      staleTime: Number.POSITIVE_INFINITY,
    });
    const stop = whoami.subscribe(() => {});
    const writes = new Writes(client, keptTab().page(), memoryFiles());
    try {
      const attempts = { first: 0, second: 0 };
      const refusedWrite = (which: "first" | "second") =>
        statusWrite(
          writes,
          () => {
            attempts[which] += 1;
            return Promise.reject(
              new ApiError(401, { code: "UNAUTHENTICATED", error: "sign in again" })
            );
          },
          { label: `The ${which} write` }
        ).catch((error: unknown) => error);
      const first = refusedWrite("first");
      const second = refusedWrite("second");
      await tick(10_000);
      expect(attempts).toEqual({ first: 2, second: 2 });
      expect(await first).toMatchObject({ status: 401 });
      expect(await second).toMatchObject({ status: 401 });
    } finally {
      stop();
    }
  });
});

// W32, W50. A sign-out still out when the session lapses has done what it was for: it lands, with
// no answer, rather than waiting to sign the person out again the moment they sign back in, or
// being refused and leaving its surface to keep what the person chose to discard.
test("a sign-out still out lands when the session lapses", async () => {
  await onFakeClock(async () => {
    const { writes } = storeOf();
    let attempts = 0;
    const signOut = writes
      .run({
        detail: null,
        endsWithSession: true,
        inline: true,
        kind: plainWrite,
        label: "Sign out",
        method: "POST",
        presentation: "indicator",
        write: () => {
          attempts += 1;
          return Promise.reject(dropped("/auth/logout"));
        },
      })
      .catch((error: unknown) => error);
    await settle();
    writes.signedIn(undefined);
    expect(await signOut).toBeNull();
    expect(writes.rows()).toEqual([]);
    writes.signedIn("alice");
    await tick(5_000);
    expect(attempts).toBe(1);
  });
});

// Dispatch refuses a write whose caller is not the person who pressed it (`Dispatch-Login`): the
// store drops every write of that login, and has the page read who is signed in again.
test("LOGIN_CHANGED drops every write of its login and reads whoami again", async () => {
  await onFakeClock(async () => {
    const client = signedIn("alice");
    const invalidate = spyOn(client, "invalidateQueries");
    const writes = new Writes(client, keptTab().page(), memoryFiles());
    let sentLogin: string | undefined;
    void statusWrite(writes, () => Promise.withResolvers<never>().promise, {
      target: "issue:CORE-2",
    }).catch(() => {});
    const refused = writes
      .run({
        detail: null,
        kind: plainWrite,
        label: "CORE-1 set to done",
        method: "PATCH",
        presentation: "indicator",
        write: (bounds) => {
          sentLogin = bounds.login;
          return Promise.reject(
            new ApiError(409, { code: "LOGIN_CHANGED", error: "signed in as bob" })
          );
        },
      })
      .catch((error: unknown) => error);
    await settle();
    expect(sentLogin).toBe("alice");
    expect(await refused).toBeInstanceOf(ApiError);
    expect(writes.rows()).toEqual([]);
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ["whoami"] });
  });
});

// W42. Dropping writes never starts another: a sign-out (`clear`), a sign-out in another tab
// (`dropLogin`), someone else's sign-in (`signedIn`) and Dispatch's `409 LOGIN_CHANGED` each take
// every write they drop out of the store before any line moves on. So a write waiting its turn
// behind one of them - behind one out, or one a lapse holds - goes with it and is never sent.
test("dropping a line of writes starts none of the writes it drops", async () => {
  await onFakeClock(async () => {
    const loginChanged = new ApiError(409, { code: "LOGIN_CHANGED", error: "signed in as bob" });
    const paths: Record<string, (writes: Writes, refuse: (error: Error) => void) => void> = {
      clear: (writes) => writes.clear(),
      dropLogin: (writes) => writes.dropLogin("alice"),
      loginChanged: (_writes, refuse) => refuse(loginChanged),
      signedIn: (writes) => writes.signedIn("bob"),
    };
    const started: string[] = [];
    for (const held of [false, true]) {
      for (const [name, path] of Object.entries(paths)) {
        const { writes } = storeOf();
        const first = Promise.withResolvers<never>();
        void statusWrite(writes, () => first.promise, { target: "issue:CORE-1" }).catch(() => {});
        const second = statusWrite(
          writes,
          async () => {
            started.push(`${name}${held ? " (held)" : ""}`);
            return {};
          },
          { label: "second", target: "issue:CORE-1" }
        ).catch((error: unknown) => error);
        await settle();
        expect(writes.rows().map((write) => write.status)).toEqual(["sending", "queued"]);
        if (held) writes.signedIn(undefined);
        path(writes, first.reject);
        await tick(60_000);
        expect(await second).toBeInstanceOf(SendStoppedError);
        expect(writes.rows()).toEqual([]);
      }
    }
    expect(started).toEqual([]);
  });
});

/** A kind that remembers something of the person signed in, and what the store tells it while a
 *  row listens (`told`), in order: each store made, each write it is to undo, each moment it is
 *  to let go. */
let told: unknown[][] | undefined;
const rememberingWrite = defineWriteKind<null>({
  kept: (value): value is null => value === null,
  name: "test-remembering",
  opened: (client, writes) => {
    told?.push(["opened", client, writes]);
  },
  reset: () => {
    told?.push(["reset"]);
  },
  undone: () => {
    told?.push(["undone"]);
  },
});

// What a kind keeps of a client for the client's whole life begins with the client's store, not
// with the first write of the kind: every kind is told once of each store as it is made.
test("a store tells each kind of itself and its client once, as it is made", () => {
  const tab = keptTab();
  told = [];
  try {
    const client = signedIn();
    const writes = new Writes(client, tab.page(), memoryFiles());
    expect(told).toHaveLength(1);
    const [what, of, store] = told[0] ?? [];
    expect(what).toBe("opened");
    expect(of).toBe(client);
    expect(store).toBe(writes);
  } finally {
    told = undefined;
    tab.close();
  }
});

// A kind undoes a dropped write from what it remembers of its person's answers, so the store
// drops the writes a change of who is signed in takes with it before it has the kinds let go of
// that: another person's sign-in, and a lapse that is the person's sign-out in another tab
// landing (`dropLogin`).
test("a change of who is signed in undoes the writes it drops before the kinds let go of what they remembered", async () => {
  await onFakeClock(async () => {
    const changes: Record<string, (writes: Writes) => void> = {
      "another person's sign-in": (writes) => writes.signedIn("bob"),
      "a lapse that lands a sign-out in another tab": (writes) => {
        writes.holdFor("alice");
        writes.signedIn(undefined);
      },
    };
    try {
      for (const [name, change] of Object.entries(changes)) {
        const { writes } = storeOf();
        writes.signedIn("alice");
        void writes
          .run({
            detail: null,
            kind: rememberingWrite,
            label: "CORE-1 remembered",
            presentation: "indicator",
            method: "POST",
            write: () => Promise.withResolvers<never>().promise,
          })
          .catch(() => {});
        await settle();
        told = [];
        change(writes);
        expect([name, ...told.flat()]).toEqual([name, "undone", "reset"]);
        expect(writes.rows()).toEqual([]);
      }
    } finally {
      told = undefined;
    }
  });
});

// A sign-out that lands is told, with the person it signed out, once their writes are gone,
// whichever way it lands: this page's (`signedOut`), another tab's (`dropLogin`), and a lapse that
// is another tab's sign-out landing - one still holding the writes, or one whose tab went just
// before it (`releaseUnsettled`). The page forgets the drafts the person typed on that word
// (`app.tsx`). A plain lapse, another person's sign-in and the preload's `clear` land none, and
// tell no one.
test("a landed sign-out tells whom it signed out, and a lapse or another person's sign-in tells no one", async () => {
  await onFakeClock(async () => {
    const ways: Record<string, (writes: Writes) => void> = {
      "this page's sign-out": (writes) => writes.signedOut("alice"),
      "another tab's sign-out": (writes) => writes.dropLogin("alice"),
      "a lapse under another tab's sign-out": (writes) => {
        writes.holdFor("alice");
        writes.signedIn(undefined);
      },
      "a lapse just after a gone tab's sign-out": (writes) => {
        writes.holdFor("alice");
        writes.releaseUnsettled("alice");
        writes.signedIn(undefined);
      },
      "a lapse": (writes) => writes.signedIn(undefined),
      "another person's sign-in": (writes) => writes.signedIn("bob"),
      "the preload's clear": (writes) => writes.clear(),
    };
    const heard: string[] = [];
    for (const [name, way] of Object.entries(ways)) {
      const { writes } = storeOf();
      writes.signedIn("alice");
      void statusWrite(writes, () => Promise.withResolvers<never>().promise).catch(() => {});
      await settle();
      const stop = writes.onSignedOut((login) => {
        heard.push(`${name}: ${login}, ${writes.rows().length} writes left`);
      });
      way(writes);
      stop();
    }
    expect(heard).toEqual([
      "this page's sign-out: alice, 0 writes left",
      "another tab's sign-out: alice, 0 writes left",
      "a lapse under another tab's sign-out: alice, 0 writes left",
      "a lapse just after a gone tab's sign-out: alice, 0 writes left",
    ]);
  });
});

// W48. A sign-out discards nothing until Dispatch answers it, and sends nothing of its person's
// meanwhile: while it is out every other write of theirs stops trying after the attempt in flight
// and none starts. Refused, it lets them go on, each where it stood; landed, they stay held until
// the page lets them go (`clear`). Another tab's sign-out holds them the same way (`holdFor`) until
// that tab says how it ended: the person still signed in (`release`), or signed out (`dropLogin`).
test("a sign-out out holds its person's writes until Dispatch answers it", async () => {
  await onFakeClock(async () => {
    const { writes } = storeOf();
    let attempts = 0;
    const failing = () => {
      attempts += 1;
      return Promise.reject(dropped());
    };
    void statusWrite(writes, failing).catch(() => {});
    await settle();
    const signOut = (answer: Promise<unknown>) =>
      writes
        .run({
          detail: null,
          endsWithSession: true,
          inline: true,
          kind: plainWrite,
          label: "Sign out",
          method: "POST",
          presentation: "indicator",
          write: () => answer,
        })
        .catch((error: unknown) => error);

    const refused = Promise.withResolvers<unknown>();
    const first = signOut(refused.promise);
    await settle();
    const held = attempts;
    await tick(10_000);
    expect(attempts).toBe(held);
    expect(writes.rows().map((write) => write.label)).toEqual(["CORE-1 set to done", "Sign out"]);
    refused.reject(new ApiError(403, { code: "FORBIDDEN", error: "not now" }));
    expect(await first).toBeInstanceOf(ApiError);
    await tick(2_000);
    expect(attempts).toBeGreaterThan(held);

    writes.holdFor("alice");
    await tick(1_000);
    const elsewhere = attempts;
    await tick(10_000);
    expect(attempts).toBe(elsewhere);
    writes.release("alice");
    await tick(2_000);
    expect(attempts).toBeGreaterThan(elsewhere);

    const landed = Promise.withResolvers<unknown>();
    const last = signOut(landed.promise);
    await tick(1_000);
    const signedOut = attempts;
    landed.resolve({ ok: true });
    expect(await last).toEqual({ ok: true });
    await tick(10_000);
    expect(attempts).toBe(signedOut);
    expect(writes.rows().map((write) => write.label)).toEqual(["CORE-1 set to done"]);
    writes.clear();
    expect(writes.rows()).toEqual([]);
  });
});

// A sign-out that waits its turn and is discarded signed no one out, so every write of its
// person it held goes on, as after a refused one. The app's sign-out never waits so: it has no
// line, and a take-up of what a reload kept does not hold it back either, since it joins its
// line at once (`Writes.run`). So this one is pressed on the line of alice's status change, which
// keeps failing at the connection: the sign-out waits behind it and holds it, and alice discards
// the sign-out.
test("a sign-out discarded while it waits its turn lets the writes it held go on", async () => {
  await onFakeClock(async () => {
    const { writes } = storeOf();
    let attempts = 0;
    const failing = () => {
      attempts += 1;
      return Promise.reject(dropped());
    };
    void statusWrite(writes, failing, { target: "issue:CORE-1" }).catch(() => {});
    await settle();
    const signOut = writes
      .run({
        detail: null,
        endsWithSession: true,
        kind: plainWrite,
        label: "Sign out",
        presentation: "indicator",
        request: sends.answer({ method: "POST", path: "/auth/logout" }, async () => ({ ok: true })),
        target: "issue:CORE-1",
      })
      .catch((error: unknown) => error);
    await settle();
    const held = attempts;
    await tick(10_000);
    expect(attempts, "the sign-out did not hold the status change").toBe(held);
    const waiting = writes.rows().find((write) => write.label === "Sign out");
    expect([waiting?.status, waiting?.sent]).toEqual(["queued", false]);

    expect(writes.discard(waiting?.id ?? 0)).toBe(true);
    expect(await signOut).toBeInstanceOf(WriteDiscardedError);
    await tick(2_000);
    expect(
      attempts,
      "the status change stayed held after its person's sign-out was discarded"
    ).toBeGreaterThan(held);
    expect(writes.rows().map((write) => write.label)).toEqual(["CORE-1 set to done"]);
  });
});

// A hold let go because its tab went, while Dispatch still named the person
// (`releaseUnsettled`), is not the end of that sign-out: the gone tab's own request may still
// reach Dispatch after this page's read did. A lapse within `KEYED_SEND_ATTEMPT_MS` of that
// release is that sign-out landing late, and the writes it would discard go; a lapse after it is
// a lapse, and keeps them, as does one after a hold its tab said the end of (`release`).
test("a lapse just after a gone tab's hold was let go discards; a later one keeps", async () => {
  await onFakeClock(async () => {
    const labels = (writes: Writes) => writes.rows().map((write) => write.label);
    const held = async (letGo: (writes: Writes) => void, wait: number) => {
      const { writes } = storeOf();
      writes.signedIn("alice");
      void statusWrite(writes, () => Promise.reject(dropped())).catch(() => {});
      await settle();
      writes.holdFor("alice");
      letGo(writes);
      await tick(wait);
      writes.signedIn(undefined);
      await settle();
      return labels(writes);
    };

    expect(await held((writes) => writes.releaseUnsettled("alice"), 1_000)).toEqual([]);
    expect(
      await held((writes) => writes.releaseUnsettled("alice"), KEYED_SEND_ATTEMPT_MS + 1_000)
    ).toEqual(["CORE-1 set to done"]);
    expect(await held((writes) => writes.release("alice"), 1_000)).toEqual(["CORE-1 set to done"]);
  });
});

// W25. Writes to one target go out in press order: a later one waits while an earlier one is still
// being tried, a refused one no longer holds the line, and its Retry joins at the back.
test("writes to one target go in press order, and a refused one does not hold the line", async () => {
  await onFakeClock(async () => {
    const { writes } = storeOf();
    const made: string[] = [];
    const first = Promise.withResolvers<unknown>();
    const press = (label: string, answer: () => Promise<unknown>) =>
      statusWrite(
        writes,
        () => {
          made.push(label);
          return answer();
        },
        { label, target: "session:planner" }
      ).catch(() => {});
    void press("first", () => first.promise);
    void press("second", async () => ({}));
    await settle();
    expect(made).toEqual(["first"]);
    expect(writes.rows().map((write) => write.status)).toEqual(["sending", "queued"]);

    first.reject(verdict);
    await settle();
    expect(made).toEqual(["first", "second"]);
    expect(writes.rows().map((write) => [write.label, write.status])).toEqual([
      ["first", "refused"],
    ]);

    void press("third", () => Promise.withResolvers<never>().promise);
    await settle();
    writes.retry(row(writes)?.id ?? 0);
    await settle();
    // The retry joined behind the third, still out.
    expect(made).toEqual(["first", "second", "third"]);
    expect(writes.rows().map((write) => [write.label, write.status])).toEqual([
      ["first", "queued"],
      ["third", "sending"],
    ]);
  });
});

test("an old quiet write in the page stays out and kept past KEPT_SEND_RESUME_MS and lands once Dispatch answers", async () => {
  await onFakeClock(async () => {
    const { tab, writes } = storeOf();
    const quiet = (answer: () => Promise<unknown>) =>
      writes
        .run({
          detail: null,
          kind: plainWrite,
          label: "Read mark",
          method: "PATCH",
          presentation: "quiet",
          write: attemptOf(patch, answer),
        })
        .catch((error: unknown) => error);
    const refused = quiet(() => Promise.reject(verdict));
    await settle();
    expect(await refused).toBe(verdict);
    expect(writes.rows()).toEqual([]);

    const answer = Promise.withResolvers<unknown>();
    const unconfirmed = quiet(() => answer.promise);
    await settle();
    const key = row(writes)?.key ?? "";
    expect(tab.kept(key)).toMatchObject({ presentation: "quiet" });
    await tick(KEPT_SEND_RESUME_MS + 1_000);
    expect(row(writes)).toMatchObject({ key, status: "late" });
    expect(tab.kept(key)).toMatchObject({ presentation: "quiet" });
    answer.resolve({ read: true });
    expect(await unconfirmed).toEqual({ read: true });
    expect(writes.rows()).toEqual([]);
    expect(tab.kept(key)).toBeUndefined();
  });
});

// A quiet write whose press sets a bound (`endsAfterMs`) ends there, counted from the press, with
// the bound's own error: the store holds and keeps nothing of it, the answer to an attempt still
// out at the bound is not read, and no attempt starts after it. A quiet write pressed beside it
// with no bound is still out past that bound, as the case above has it.
test("a quiet write with a bound ends at it, reads no late answer and makes no attempt after it", async () => {
  await onFakeClock(async () => {
    const { tab, writes } = storeOf();
    const outcomes: string[] = [];
    writes.onOutcome((outcome) => outcomes.push(`${outcome.write.label}: ${outcome.kind}`));
    const quiet = (label: string, answer: () => Promise<unknown>, endsAfterMs?: number) =>
      writes
        .run({
          detail: null,
          endsAfterMs,
          kind: plainWrite,
          label,
          method: "PATCH",
          presentation: "quiet",
          write: attemptOf(patch, answer),
        })
        .catch((error: unknown) => error);
    const held = Promise.withResolvers<unknown>();
    const answeredLate = quiet("answered late", () => held.promise, 20_000);
    let attempts = 0;
    const unanswered = quiet(
      "unanswered",
      () => {
        attempts += 1;
        return Promise.reject(dropped());
      },
      20_000
    );
    const unbounded = Promise.withResolvers<unknown>();
    const withoutBound = quiet("unbounded", () => unbounded.promise);
    await settle();
    const [lateKey = "", unansweredKey = ""] = writes.rows().map((write) => write.key);
    expect(tab.kept(lateKey)).toMatchObject({ presentation: "quiet" });

    await tick(19_999);
    const labels = () => writes.rows().map((write) => write.label);
    expect(labels()).toEqual(["answered late", "unanswered", "unbounded"]);
    await tick(1);
    const ended = await answeredLate;
    expect(ended).toBeInstanceOf(WriteBoundError);
    expect((ended as WriteBoundError).boundMs).toBe(20_000);
    expect(await unanswered).toBeInstanceOf(WriteBoundError);
    expect(labels()).toEqual(["unbounded"]);
    expect(tab.kept(lateKey)).toBeUndefined();
    expect(tab.kept(unansweredKey)).toBeUndefined();

    const tried = attempts;
    expect(tried).toBeGreaterThan(1);
    held.resolve({ key: "CORE-1" });
    await tick(60_000);
    expect(attempts).toBe(tried);
    expect(outcomes).toEqual([]);
    expect(labels()).toEqual(["unbounded"]);
    unbounded.resolve({ key: "CORE-1" });
    await withoutBound;
  });
});

test("a quiet write's bound includes time waiting for a lapsed session", async () => {
  await onFakeClock(async () => {
    const { writes } = storeOf();
    writes.signedIn(undefined);
    let attempts = 0;
    const ended = writes
      .run({
        detail: null,
        endsAfterMs: 20_000,
        kind: plainWrite,
        label: "Read mark",
        method: "PATCH",
        presentation: "quiet",
        write: () => {
          attempts += 1;
          return Promise.resolve({});
        },
      })
      .catch((error: unknown) => error);
    expect(row(writes)?.status).toBe("queued");
    await tick(20_000);
    expect(await ended).toBeInstanceOf(WriteBoundError);
    expect(writes.rows()).toEqual([]);
    writes.signedIn("alice");
    await tick(1_000);
    expect(attempts).toBe(0);
  });
});

// W31. A write waiting out its backoff is asked again as soon as the network comes back: after a
// 40 s outage it lands within 2 s of the browser's `online`, rather than after the rest of a 30 s
// pause. A `409 KEY_IN_FLIGHT` waits the `Retry-After` Dispatch named.
test("a write lands within 2 s of the network returning, and KEY_IN_FLIGHT honours Retry-After", async () => {
  await onFakeClock(async () => {
    const { writes } = storeOf();
    let up = false;
    const landed = statusWrite(writes, () =>
      up ? Promise.resolve({ key: "CORE-1" }) : Promise.reject(dropped())
    );
    let done = false;
    void landed.then(() => {
      done = true;
    });
    await tick(40_000);
    expect(done).toBe(false);
    up = true;
    window.dispatchEvent(new Event("online"));
    await tick(2_000);
    expect(done).toBe(true);

    const times: number[] = [];
    const start = Date.now();
    let answers = 0;
    void statusWrite(writes, () => {
      times.push(Date.now() - start);
      answers += 1;
      return answers === 1
        ? Promise.reject(new ApiError(409, { code: "KEY_IN_FLIGHT", error: "running" }, 3_000))
        : Promise.resolve({});
    });
    await tick(2_500);
    // An answer elsewhere does not cut Dispatch's own Retry-After short.
    window.dispatchEvent(new Event("online"));
    await tick(1_000);
    expect(times).toHaveLength(2);
    expect(times[1]).toBeGreaterThanOrEqual(3_000);
    expect(times[1]).toBeLessThan(3_200);
  });
});

// A write Dispatch never answers is asked again after 1 s, 2 s, 4 s, 8 s and 16 s, and never more
// than 30 s apart after that, however long the outage lasts. Failures that leave the visible
// retry state unchanged leave its snapshot alone too.
test("the backoff doubles from 1 s and is capped at 30 s", async () => {
  await onFakeClock(async () => {
    const { writes } = storeOf();
    const times: number[] = [];
    const start = Date.now();
    void statusWrite(writes, () => {
      times.push(Date.now() - start);
      return Promise.reject(dropped());
    }).catch(() => {});
    await tick(0);
    const retrying = row(writes);
    expect(retrying?.retried).toBe(true);
    await tick(1_000);
    expect(times).toHaveLength(2);
    expect(row(writes)).toBe(retrying);
    await tick(2_000 + 4_000 + 8_000 + 16_000 + 30_000 + 30_000 + 500);
    const gaps = times.slice(1).map((at, index) => at - (times[index] ?? 0));
    // Each gap is read at the 100 ms the clock moves by.
    expect(gaps.map((gap) => Math.round(gap / 1_000))).toEqual([1, 2, 4, 8, 16, 30, 30]);
  });
});

// A DELETE whose answer was lost and that Dispatch answers 404 on the next attempt was made: the
// thing it removes is gone either way, so it lands rather than being refused.
test("a resent DELETE answered 404 lands", async () => {
  await onFakeClock(async () => {
    const { writes } = storeOf();
    const remove: WriteRequest = {
      method: "DELETE",
      path: "/api/v1/projects/CORE/architecture-sources/legion/arch",
    };
    let attempts = 0;
    const landed = writes.run({
      detail: null,
      kind: plainWrite,
      label: "Source removed",
      method: "DELETE",
      presentation: "indicator",
      write: attemptOf(remove, () => {
        attempts += 1;
        return Promise.reject(
          attempts === 1 ? dropped() : new ApiError(404, { code: "SOURCE_NOT_FOUND" })
        );
      }),
    });
    await tick(1_500);
    expect(await landed).toBeNull();
    expect(writes.rows()).toEqual([]);
  });
});

// The write landed and its answer was lost: a repeat under the key is `409 KEY_COMMITTED`. That is
// a landing with no answer: the press resolves `null`, nothing stays or is kept, and every read is
// refreshed.
test("409 KEY_COMMITTED is a landing: null, nothing kept, and every read refreshed", async () => {
  await onFakeClock(async () => {
    const { tab } = storeOf();
    const client = signedIn();
    const invalidate = spyOn(client, "invalidateQueries");
    const writes = new Writes(client, tab.page(), memoryFiles());
    let attempts = 0;
    const landed = statusWrite(writes, () => {
      attempts += 1;
      return Promise.reject(
        attempts === 1 ? unavailable : new ApiError(409, { code: "KEY_COMMITTED", error: "made" })
      );
    });
    await settle();
    const key = row(writes)?.key ?? "";
    await tick(1_000);
    expect(await landed).toBeNull();
    expect(writes.rows()).toEqual([]);
    expect(tab.kept(key)).toBeUndefined();
    expect(invalidate).toHaveBeenCalledWith();
    await tick(60_000);
    expect(attempts).toBe(2);
  });
});

// A landing is told before the store reads anything again: a listener that orders what Dispatch
// answered by when each read went out (`issue-field-writes.ts`) counts every read the landing
// starts as sent after it.
test("a landing with no answer tells its outcome before it reads every query again", async () => {
  await onFakeClock(async () => {
    const { tab } = storeOf();
    const client = signedIn();
    const order: string[] = [];
    spyOn(client, "invalidateQueries").mockImplementation(async () => {
      order.push("read again");
    });
    const writes = new Writes(client, tab.page(), memoryFiles());
    writes.onOutcome(({ kind }) => order.push(kind));
    const landed = statusWrite(writes, () =>
      Promise.reject(new ApiError(409, { code: "KEY_COMMITTED", error: "made" }))
    );
    await settle();
    expect(await landed).toBeNull();
    expect(order).toEqual(["landed", "read again"]);
  });
});

test("a stopped write stays kept as stopped when the page reloads while its record is late with stopping, with Retry and Discard and no request", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const send = spyOn(api, "send").mockRejectedValue(unavailable);
    const before = new Writes(signedIn(), tab.page(), memoryFiles());
    try {
      void statusWrite(before, () => Promise.reject(unavailable)).catch(() => {});
      await tick(SEND_DEADLINE_MS + 1_000);
      expect(before.stop(row(before)?.id ?? 0)).toBe(true);
      const key = row(before)?.key ?? "";
      expect(tab.kept(key)).toMatchObject({ state: { status: "late", stopping: true } });

      const after = new Writes(signedIn(), tab.page(), memoryFiles());
      after.resume("alice");
      await settle();
      expect(send).not.toHaveBeenCalled();
      const resumed = row(after);
      expect(resumed?.status).toBe("refused");
      expect(resumed?.status === "refused" && resumed.refusal).toBeInstanceOf(SendStoppedError);
    } finally {
      send.mockRestore();
      tab.close();
    }
  });
});

// (a) Every write is kept from its press, one waiting its turn behind another on its line too: it
// is kept with the request its press names and its place in the line, so a reload during an outage
// makes both again, each once, in press order.
test("two writes on one line survive a reload and land once each, in press order", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const before = new Writes(signedIn(), tab.page(), memoryFiles());
    const landed: unknown[] = [];
    const failing = new WeakSet<WriteRequest>();
    const send = spyOn(api, "send").mockImplementation(async (request) => {
      if (failing.has(request)) throw dropped();
      landed.push(request.body);
      return {} as never;
    });
    try {
      for (const status of ["backlog", "done"]) {
        const request: WriteRequest = { ...patch, body: { status } };
        failing.add(request);
        void before
          .run({
            detail: null,
            kind: plainWrite,
            label: `CORE-1 set to ${status}`,
            presentation: "indicator",
            request,
            target: "issue:CORE-1",
          })
          .catch(() => {});
      }
      await settle();
      expect(before.rows().map((write) => write.status)).toEqual(["sending", "queued"]);
      expect(tab.kept(row(before, 1)?.key ?? "")).toMatchObject({
        request: { body: { status: "done" }, method: "PATCH" },
        sent: false,
        state: { status: "queued" },
      });

      const after = new Writes(signedIn(), tab.page(), memoryFiles());
      after.resume("alice");
      await settle();
      expect(landed).toEqual([{ status: "backlog" }, { status: "done" }]);
      expect(after.rows()).toEqual([]);
    } finally {
      // The page the reload replaced is gone with it: its writes stop rather than go on trying
      // through the real client once this test's answers are taken back.
      before.clear();
      send.mockRestore();
      tab.close();
    }
  });
});

// W37. A write waiting its turn that was never sent is the reader's to discard - its press is
// refused, and nothing of it goes out - while one that is out is not.
test("a write waiting its turn and never sent can be discarded; one out cannot", async () => {
  await onFakeClock(async () => {
    const { writes } = storeOf();
    let secondMade = 0;
    void statusWrite(writes, () => Promise.withResolvers<never>().promise, {
      target: "issue:CORE-1",
    }).catch(() => {});
    const waiting = statusWrite(
      writes,
      async () => {
        secondMade += 1;
        return {};
      },
      { label: "second", target: "issue:CORE-1" }
    ).catch((error: unknown) => error);
    await settle();
    expect(row(writes, 1)).toMatchObject({ sent: false, status: "queued" });
    expect(writes.discard(row(writes, 0)?.id ?? 0)).toBe(false);
    expect(writes.discard(row(writes, 1)?.id ?? 0)).toBe(true);
    expect(await waiting).toBeInstanceOf(WriteDiscardedError);
    expect(writes.rows().map((write) => write.status)).toEqual(["sending"]);
    expect(secondMade).toBe(0);
  });
});

// INFRA-592. Dispatch answers `503 DATABASE_BUSY` and `503 REQUEST_TIMEOUT` with a `Retry-After`
// it means, as it does a `429`: a write so answered is made again under its key once that wait
// is out, and its backoff stays where it was. Any other `503` names no wait the page can trust,
// so it keeps the 1 s, 2 s, 4 s backoff whatever `Retry-After` it carries.
test("a write answered 503 DATABASE_BUSY or REQUEST_TIMEOUT waits out its Retry-After, any other 503 backs off", async () => {
  await onFakeClock(async () => {
    const gapsAfter = async (code: string, ms: number) => {
      const { writes } = storeOf();
      const times: number[] = [];
      const start = Date.now();
      void statusWrite(writes, () => {
        times.push(Date.now() - start);
        return Promise.reject(new ApiError(503, { code, error: "not now" }, 7_000));
      }).catch(() => {});
      await tick(ms);
      writes.clear();
      await settle();
      return times.slice(1).map((at, index) => Math.round((at - (times[index] ?? 0)) / 1_000));
    };
    expect(await gapsAfter("DATABASE_BUSY", 21_500)).toEqual([7, 7, 7]);
    expect(await gapsAfter("REQUEST_TIMEOUT", 21_500)).toEqual([7, 7, 7]);
    expect(await gapsAfter("UNAVAILABLE", 7_500)).toEqual([1, 2, 4]);
  });
});

// W39. Only Dispatch becoming reachable again resets a failing write's backoff. A route that keeps
// answering 503 while every other request the page makes succeeds backs off 1 s, 2 s, 4 s … to its
// 30 s cap; once a request on its route has failed to reach Dispatch, the next answer there starts
// it over.
test("a route that keeps answering 503 backs off to its cap while other requests succeed", async () => {
  await onFakeClock(async () => {
    const { writes } = storeOf();
    const times: number[] = [];
    const start = Date.now();
    void statusWrite(writes, () => {
      times.push(Date.now() - start);
      return Promise.reject(unavailable);
    }).catch(() => {});
    for (let elapsed = 0; elapsed < 91_500; elapsed += 500) {
      // Another route's 2xx, while Dispatch was reachable all along.
      reachable("answer", routeOf("GET", "/api/v1/projects"));
      await tick(500);
    }
    const gaps = times.slice(1).map((at, index) => at - (times[index] ?? 0));
    expect(gaps.map((gap) => Math.round(gap / 1_000))).toEqual([1, 2, 4, 8, 16, 30, 30]);

    unreachable(routeOf(patch.method, patch.path));
    reachable("answer", routeOf(patch.method, patch.path));
    const made = times.length;
    await tick(2_200);
    expect(times.length).toBe(made + 2);
  });
});

// W47. A failing write's backoff starts over only once the browser is online again, the live
// socket reopens, or Dispatch answers on the write's own route. A route whose requests keep failing
// at the connection - a proxy dropping one request shape - backs off 1 s, 2 s, 4 s … to its 30 s
// cap however often the page's other routes answer meanwhile, even a route that came back after
// failing too; an answer on its own route, after it failed there, starts it over. W52: a route is
// its method and its path, so a read of the issue the write changes - which the page makes on
// every live event - says nothing of the write's own route.
test("a route that keeps failing at the connection backs off to its cap while other routes answer", async () => {
  await onFakeClock(async () => {
    const { writes } = storeOf();
    const times: number[] = [];
    const start = Date.now();
    let projectsUp = false;
    const fetched = spyOn(globalThis, "fetch").mockImplementation((async (
      input: RequestInfo | URL,
      init?: RequestInit
    ) => {
      const path = String(input);
      const key = new Headers(init?.headers).get("Idempotency-Key");
      if (path === patch.path && init?.method === "PATCH" && key !== "another press") {
        times.push(Date.now() - start);
        throw new TypeError("Failed to fetch");
      }
      if (path === "/api/v1/projects" && !projectsUp) throw new TypeError("Failed to fetch");
      return new Response("{}", { headers: { "Content-Type": "application/json" }, status: 200 });
    }) as typeof fetch);
    try {
      void writes
        .run({
          detail: null,
          kind: plainWrite,
          label: "CORE-1 set to done",
          method: "PATCH",
          presentation: "indicator",
          write: (bounds) => api.send(patch, bounds),
        })
        .catch(() => {});
      for (let elapsed = 0; elapsed < 91_500; elapsed += 500) {
        // Another route, failing at the connection and answering by turns, after the write's own
        // attempt failed at the connection.
        projectsUp = !projectsUp;
        void api.listProjects().catch(() => {});
        await tick(500);
      }
      const gaps = times.slice(1).map((at, index) => at - (times[index] ?? 0));
      expect(gaps.map((gap) => Math.round(gap / 1_000))).toEqual([1, 2, 4, 8, 16, 30, 30]);

      // A read of the issue answering, on the write's own path, starts nothing over: it is
      // another route.
      const capped = times.length;
      void api.getIssue("CORE-1").catch(() => {});
      await tick(2_200);
      expect(times.length).toBe(capped);

      // Its own route answering - another press's PATCH of the issue, after another route
      // answered last - starts it over.
      projectsUp = false;
      void api.listProjects().catch(() => {});
      await settle();
      projectsUp = true;
      void api.listProjects().catch(() => {});
      await settle();
      const made = times.length;
      void api
        .send(patch, { deadlineMs: KEYED_SEND_ATTEMPT_MS, key: "another press" })
        .catch(() => {});
      await tick(2_200);
      expect(times.length).toBe(made + 2);

      // So does the live socket reopening after it was lost, once the backoff has grown again.
      await tick(20_000);
      const grown = times.length;
      unreachable();
      reachable("socket");
      await tick(2_200);
      expect(times.length).toBe(grown + 2);
    } finally {
      fetched.mockRestore();
    }
  });
});

// W49, W54. A plain write on a line is made from the request its press names and from nothing
// else: every attempt of it is `api.send` of that very request, which is what it is kept as while
// it waits its turn, so the request a reload makes again and the one that goes out cannot differ,
// and nothing of it runs before its turn. A plain write on a line that names no request, only an
// attempt, is a page bug, refused at once with nothing of it run.
test("a plain write on a line goes out as the very request it is kept as", async () => {
  await onFakeClock(async () => {
    const { tab, writes } = storeOf();
    const first = Promise.withResolvers<unknown>();
    void statusWrite(writes, () => first.promise, { target: "issue:CORE-1" }).catch(() => {});
    const request: WriteRequest = { ...patch, body: { status: "backlog" } };
    const second = writes.run({
      detail: null,
      kind: plainWrite,
      label: "CORE-1 set to backlog",
      presentation: "indicator",
      request: sends.answer(request, async () => ({ status: "backlog" })),
      target: "issue:CORE-1",
    });
    await settle();
    expect(row(writes, 1)).toMatchObject({ sent: false, status: "queued" });
    expect(tab.kept(row(writes, 1)?.key ?? "")).toMatchObject({
      request: { body: { status: "backlog" }, method: "PATCH", path: patch.path },
      state: { status: "queued" },
    });
    expect(sends.calls).toHaveLength(1);
    const effects: string[] = [];
    const unplanned = await writes
      .run({
        detail: null,
        kind: plainWrite,
        label: "CORE-1 set to todo",
        method: "PATCH",
        presentation: "indicator",
        target: "issue:CORE-1",
        write: async () => {
          effects.push("unplanned");
          return {};
        },
      })
      .catch((error: unknown) => error);
    expect(unplanned).toBeInstanceOf(TypeError);
    expect(writes.rows()).toHaveLength(2);

    first.resolve({});
    expect(await second).toEqual({ status: "backlog" });
    expect(sends.calls[1]).toBe(request);
    expect(sends.calls[1]).toEqual({
      body: { status: "backlog" },
      method: "PATCH",
      path: patch.path,
    });
    expect(effects).toEqual([]);

    // A write made by an attempt of its own makes one request on every attempt: one that makes
    // another is a page bug, refused at once rather than kept as a request a reload would make.
    let attempts = 0;
    const other = writes.run({
      detail: null,
      kind: plainWrite,
      label: "CORE-2 set to done",
      method: "PATCH",
      presentation: "indicator",
      write: (bounds) => {
        attempts += 1;
        if (attempts === 1) return attemptOf(patch, () => Promise.reject(dropped()))(bounds);
        return attemptOf({ ...patch, path: "/api/v1/issues/CORE-2" }, async () => ({}))(bounds);
      },
    });
    await tick(1_500);
    expect(await other.catch((error: unknown) => error)).toBeInstanceOf(OneRequestPerWriteError);
  });
});

// A tab that slept longer than Dispatch keeps a key wakes holding a write under a key Dispatch
// has forgotten: making it again would write the person's comment, message or upload a second
// time, so nothing goes out and it comes back for the reader to Retry as a new write.
test("a resumed write whose key Dispatch has forgotten makes no attempt", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const send = spyOn(api, "send").mockResolvedValue({ key: "CORE-1" } as never);
    try {
      const spent = keyMinted(Date.now() - IDEMPOTENCY_KEY_TTL_MS);
      const writes = resuming(tab, spent, { status: "sending" });
      await tick(60_000);
      expect(send).not.toHaveBeenCalled();
      const resumed = row(writes);
      expect(resumed?.status === "refused" && resumed.refusal).toBeInstanceOf(SendExpiredError);
    } finally {
      send.mockRestore();
      tab.close();
    }
  });
});

/** A tab holding one write of alice's that never left the page: it is kept with the request it
 *  was planned as, as every write waiting its turn is, and `sent` says nothing has gone out
 *  under its key. */
function neverSent(tab: KeptTab, key: string, pressedAt: number): Writes {
  tab.storage.setItem(
    `dispatch.write:${key}`,
    JSON.stringify({
      detail: null,
      key,
      kind: "write",
      label: "CORE-1 set to done",
      login: "alice",
      presentation: "indicator",
      pressedAt,
      request: patch,
      sent: false,
      state: { status: "queued" },
      target: null,
      version: 1,
    })
  );
  const writes = new Writes(signedIn(), tab.page(), memoryFiles());
  writes.resume("alice");
  return writes;
}

// What a key has carried is what `sent` says, not what the kept request says: a write kept while
// it waited its turn holds the request it would go out as, and nothing of it has left the page.
// So a tab that slept past the key's lifetime holding one makes it, under that same key, as the
// same write in a page that never reloaded would be made.
test("a resumed write that never left the page goes out under a key older than the lifetime", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const send = spyOn(api, "send").mockResolvedValue({ key: "CORE-1" } as never);
    try {
      const spent = keyMinted(Date.now() - IDEMPOTENCY_KEY_TTL_MS);
      const writes = neverSent(tab, spent, Date.now());
      await tick(60_000);
      expect(send).toHaveBeenCalledTimes(1);
      expect((send.mock.calls[0]?.[1] as WriteBounds | undefined)?.key).toBe(spent);
      expect(writes.rows()).toEqual([]);
    } finally {
      send.mockRestore();
      tab.close();
    }
  });
});

// The same write, pressed longer ago than a page makes one again on its own: it comes back
// interrupted rather than expired, and its Retry goes out under that same key, since the key has
// carried nothing for its age to spend.
test("a resumed write that never left the page comes back interrupted, not expired", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const send = spyOn(api, "send").mockResolvedValue({ key: "CORE-1" } as never);
    try {
      const spent = keyMinted(Date.now() - IDEMPOTENCY_KEY_TTL_MS);
      const writes = neverSent(tab, spent, Date.now() - KEPT_SEND_RESUME_MS - 1);
      await settle();
      const resumed = row(writes);
      expect(resumed?.status === "refused" && resumed.refusal).toBeInstanceOf(SendInterruptedError);
      expect(send).not.toHaveBeenCalled();

      writes.retry(resumed?.id ?? 0);
      await settle();
      expect(send).toHaveBeenCalledTimes(1);
      expect((send.mock.calls[0]?.[1] as WriteBounds | undefined)?.key).toBe(spent);
    } finally {
      send.mockRestore();
      tab.close();
    }
  });
});

/** A write that builds its own request at each attempt, as a composer's send does: a reload
 *  takes it up whether or not a request ever went out under its key. */
let composedAttempts = 0;
const composedWrite = defineWriteKind<null>({
  kept: (value): value is null => value === null,
  name: "test-composed",
  resume: () => (bounds) => {
    composedAttempts += 1;
    bounds.sent?.(patch);
    return Promise.resolve({ key: "CORE-1" });
  },
});

// The key stops only a write something has already gone out under. One kept with no request sent
// nothing - a write's request is kept as its first attempt goes out - so Dispatch has never seen
// its key, however old the key is. Pressed longer ago than a page makes a write again on its own,
// it comes back interrupted, and its first Retry makes the attempt, under that same key: it is
// not refused as expired first, for the reader to press Retry a second time under a new key.
test("a resumed write that sent nothing makes its attempt on the first Retry", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    try {
      const spent = keyMinted(Date.now() - IDEMPOTENCY_KEY_TTL_MS);
      composedAttempts = 0;
      tab.storage.setItem(
        `dispatch.write:${spent}`,
        JSON.stringify({
          detail: null,
          key: spent,
          kind: composedWrite.name,
          label: "A message",
          login: "alice",
          presentation: "composer",
          pressedAt: Date.now() - KEPT_SEND_RESUME_MS - 1,
          request: null,
          sent: false,
          state: { status: "sending" },
          target: null,
          version: 1,
        })
      );
      const writes = new Writes(signedIn(), tab.page(), memoryFiles());
      writes.resume("alice");
      await settle();
      const resumed = row(writes);
      expect(resumed?.status === "refused" && resumed.refusal).toBeInstanceOf(SendInterruptedError);
      expect(composedAttempts).toBe(0);

      writes.retry(resumed?.id ?? 0);
      await settle();
      expect(composedAttempts).toBe(1);
      expect(row(writes)).toBeUndefined();
    } finally {
      tab.close();
    }
  });
});

// A `PUT` sends no key: Dispatch keeps nothing under one for it, and making it again is the same
// change. So a tab that slept past the key's lifetime makes that write again rather than ending
// it and telling the reader a Retry may save it a second time.
test("a resumed write that sends no key goes out under a key older than the lifetime", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const send = spyOn(api, "send").mockResolvedValue({ seq: 2 } as never);
    try {
      const spent = keyMinted(Date.now() - IDEMPOTENCY_KEY_TTL_MS);
      const writes = resuming(tab, spent, { status: "sending" }, put);
      await tick(60_000);
      expect(send).toHaveBeenCalledTimes(1);
      expect(send.mock.calls[0]?.[0]).toEqual(put);
      expect((send.mock.calls[0]?.[1] as WriteBounds | undefined)?.key).toBe(spent);
      expect(writes.rows()).toEqual([]);
    } finally {
      send.mockRestore();
      tab.close();
    }
  });
});

// A lapsed sign-in puts a write that was out back in its line, to go again under its key once its
// person signs in. One whose key Dispatch has forgotten has nothing to go back for: it is refused
// there and then, rather than waiting in the line under a key no attempt may use.
test("a held write whose key is spent is refused rather than put back in its line", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const send = spyOn(api, "send").mockResolvedValue({ key: "CORE-1" } as never);
    try {
      const spent = keyMinted(Date.now() - IDEMPOTENCY_KEY_TTL_MS);
      const writes = resuming(tab, spent, { status: "sending" });
      // The session lapses while the resumed write is out, which holds it.
      writes.signedIn(undefined);
      await tick(60_000);
      const held = row(writes);
      expect(held?.status === "refused" && held.refusal).toBeInstanceOf(SendExpiredError);
      expect(send).not.toHaveBeenCalled();
    } finally {
      send.mockRestore();
      tab.close();
    }
  });
});

// Retry of a write whose key is spent is a new write: it goes out under a new key, which Dispatch
// knows, and the page stops keeping the write under the old one.
test("a Retry of a write whose key is spent goes out under a new key", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const send = spyOn(api, "send").mockResolvedValue({ key: "CORE-1" } as never);
    try {
      const spent = keyMinted(Date.now() - IDEMPOTENCY_KEY_TTL_MS);
      const writes = resuming(tab, spent, { status: "sending" });
      await settle();
      writes.retry(row(writes)?.id ?? 0);
      await settle();
      expect(send).toHaveBeenCalledTimes(1);
      const bounds = send.mock.calls[0]?.[1] as WriteBounds | undefined;
      expect(bounds).toBeDefined();
      expect(bounds?.key).not.toBe(spent);
      expect(writes.rows()).toEqual([]);
      expect(tab.kept(spent)).toBeUndefined();
    } finally {
      send.mockRestore();
      tab.close();
    }
  });
});

// The deadline a write stops at is its key's own, so a Retry under that key is not another day of
// trying: one retried two seconds before Dispatch forgets its key is tried for those two seconds,
// under that same key, and then ends expired.
test("a Retry under the write's own key stops when that key runs out", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const send = spyOn(api, "send").mockRejectedValue(unavailable);
    try {
      const nearlySpent = keyMinted(Date.now() - IDEMPOTENCY_KEY_TTL_MS + 2_000);
      const writes = resuming(tab, nearlySpent, {
        refusal: { kind: "stopped" },
        status: "refused",
      });
      await settle();
      writes.retry(row(writes)?.id ?? 0);
      await tick(10_000);
      const ended = row(writes);
      expect(ended?.key).toBe(nearlySpent);
      expect(ended?.status === "refused" && ended.refusal).toBeInstanceOf(SendExpiredError);
      expect(send).toHaveBeenCalledTimes(2);
    } finally {
      send.mockRestore();
      tab.close();
    }
  });
});

// The release before this one kept no record of what a key had carried (`KeptWrite.carried`), so
// an entry it wrote holds none. The format's version stands and the field is the only one left
// out, so that entry still loads - none of the person's unresumed writes is dropped - and it is
// read as the release that wrote it read it: `sent` says whether a request went out under the
// key, and the request it holds says what that was. A day-old key a `PATCH` went out under comes
// back expired, and the entry this page keeps in its place holds the record from now on.
test("an entry kept with no carried loads, and reads as what it sent", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const send = spyOn(api, "send").mockResolvedValue({ key: "CORE-1" } as never);
    try {
      const spent = keyMinted(Date.now() - IDEMPOTENCY_KEY_TTL_MS);
      // `resuming` writes the entry as that release wrote it, `carried` and all its kin absent.
      const writes = resuming(tab, spent, { refusal: { kind: "stopped" }, status: "refused" });
      await settle();
      const resumed = row(writes);
      expect(resumed?.status === "refused" && resumed.refusal).toBeInstanceOf(SendExpiredError);
      expect(send).not.toHaveBeenCalled();
      expect(tab.kept(spent)).toMatchObject({ carried: "PATCH", sent: true, version: 1 });
    } finally {
      send.mockRestore();
      tab.close();
    }
  });
});

/** Whether the surface of `claimedWrite` takes a conflict to settle with the reader now, and how
 *  often its kind undid a write. */
const surface = { claims: false, undone: 0 };

/** A write whose surface may take a conflict that refused it (`WriteKind.claims`): a priority's
 *  title, as far as the store is concerned, its record the reader's text. A refused one that went
 *  out takes the place of an unsent claim of the same text (`WriteKind.supersedes`). */
const claimedWrite = defineWriteKind<{ readonly text: string }>({
  claims: () => surface.claims,
  draft: (write) => write.detail.text,
  kept: (value): value is { readonly text: string } =>
    typeof value === "object" && value !== null && typeof Reflect.get(value, "text") === "string",
  name: "test-claimed",
  supersedes: (refused, unsent) => refused.detail.text === unsent.detail.text,
  undone: () => {
    surface.undone += 1;
  },
});

// The surface of the press may hold an ordinary refusal; it need not be a conflict.
test.each(["unclaims it", "settles it", "reloads"] as const)(
  "the store keeps a held refusal until the surface %s",
  async (action) => {
    await onFakeClock(async () => {
      const { tab, writes } = storeOf();
      const send = spyOn(api, "send").mockRejectedValue(verdict);
      try {
        const outcome = writes.run({
          detail: null,
          inline: () => "claim",
          kind: plainWrite,
          label: "CORE-1 set to done",
          presentation: "indicator",
          request: patch,
        });
        expect(await outcome.catch((error: unknown) => error)).toBe(verdict);
        const refused = row(writes);
        expect(refused).toMatchObject({ claimed: true, refusal: verdict, status: "refused" });
        if (refused === undefined) throw new Error("The store did not keep the held refusal.");
        const { id, key, label } = refused;
        expect(tab.kept(key)).toMatchObject({ state: { status: "refused" } });

        if (action === "unclaims it") {
          writes.unclaim(id);
          expect(row(writes)).toMatchObject({ claimed: false, id, label, status: "refused" });
          writes.retry(id);
          await settle();
          expect(send).toHaveBeenCalledTimes(2);
          expect(row(writes)).toMatchObject({
            claimed: false,
            id,
            refusal: verdict,
            status: "refused",
          });
        } else if (action === "settles it") {
          expect(writes.settle(id)).toBe(true);
          expect(writes.rows()).toEqual([]);
          expect(tab.kept(key)).toBeUndefined();
        } else {
          const after = new Writes(signedIn(), tab.page(), memoryFiles());
          after.resume("alice");
          expect(row(after)).toMatchObject({
            claimed: false,
            key,
            label,
            refusal: { message: verdict.message },
            status: "refused",
          });
          expect(send).toHaveBeenCalledTimes(1);
        }
      } finally {
        send.mockRestore();
        tab.close();
      }
    });
  }
);

/** Dispatch's refusal of a write over a text another person has since replaced: the same body is
 *  refused the same way every time it is sent. */
const changed = new ApiError(409, {
  code: "PRIORITY_CHANGED",
  error: "the title was written meanwhile",
});

/** Presses a write of `claimedWrite` in `writes`, each attempt answered by `answer`; `keys` hears
 *  each attempt's key. */
function claimedPress(writes: Writes, answer: () => Promise<unknown>, keys: string[] = []) {
  return writes
    .run({
      detail: { text: "Mine" },
      kind: claimedWrite,
      label: "Rename the priority",
      method: "PATCH",
      presentation: "indicator",
      write: (bounds) => {
        keys.push(bounds.key);
        bounds.sent?.(patch);
        return answer();
      },
    })
    .catch((error: unknown) => error);
}

// A conflict only the reader can settle that a surface takes stays in the store, kept for a
// reload as any refusal is, and claimed: the shell's line leaves it to that surface. Its kind
// still undoes it, and what became of it is still told, for the surface that pressed it. The
// surface going hands it back (`unclaim`); the reader settling it there lets it go (`settle`),
// with nothing kept of it and no outcome told.
test("a conflict a surface claims stays in the store and kept, claimed, until the reader settles it", async () => {
  await onFakeClock(async () => {
    const { tab, writes } = storeOf();
    surface.claims = true;
    surface.undone = 0;
    const outcomes: string[] = [];
    const stop = writes.onOutcome((outcome) => outcomes.push(outcome.kind));
    try {
      const keys: string[] = [];
      const refused = claimedPress(writes, () => Promise.reject(changed), keys);
      await settle();
      expect(await refused).toBe(changed);
      const claimed = row(writes);
      expect(claimed).toMatchObject({ claimed: true, refusal: changed, status: "refused" });
      expect(tab.kept(keys[0] ?? "")).toMatchObject({
        detail: { text: "Mine" },
        state: { refusal: { code: "PRIORITY_CHANGED" }, status: "refused" },
      });
      expect(outcomes).toEqual(["refused"]);
      expect(surface.undone).toBe(1);
      const id = claimed?.id ?? 0;
      // Claimed already: no second surface takes it.
      expect(writes.claim(id)).toBe(false);

      writes.unclaim(id);
      expect(row(writes)).toMatchObject({ claimed: false, status: "refused" });
      // Only a surface that holds it settles it.
      expect(writes.settle(id)).toBe(false);
      expect(writes.claim(id)).toBe(true);
      expect(writes.settle(id)).toBe(true);
      expect(writes.rows()).toEqual([]);
      expect(tab.kept(keys[0] ?? "")).toBeUndefined();
      expect(outcomes).toEqual(["refused"]);
    } finally {
      stop();
      surface.claims = false;
      tab.close();
    }
  });
});

// One no surface takes stays refused for the reader to discard, and no Retry sends its body
// again: Dispatch would refuse it the same way.
test("a conflict no surface claims stays refused, and its Retry sends nothing", async () => {
  await onFakeClock(async () => {
    const { tab, writes } = storeOf();
    try {
      const keys: string[] = [];
      void claimedPress(writes, () => Promise.reject(changed), keys);
      await settle();
      const refused = row(writes);
      expect(refused).toMatchObject({ refusal: changed, status: "refused" });
      writes.retry(refused?.id ?? 0);
      await tick(60_000);
      expect(keys).toHaveLength(1);
      expect(row(writes)).toMatchObject({ refusal: changed, status: "refused" });
      expect(writes.discard(refused?.id ?? 0)).toBe(true);
      expect(writes.rows()).toEqual([]);
    } finally {
      tab.close();
    }
  });
});

// Any other refusal of the same kind is none of the surface's: it stays on the line, and its
// Retry sends it again.
test("a refusal that is no conflict stays refused, and its Retry sends it again", async () => {
  await onFakeClock(async () => {
    const { tab, writes } = storeOf();
    surface.claims = true;
    try {
      const keys: string[] = [];
      let answer: () => Promise<unknown> = () => Promise.reject(verdict);
      void claimedPress(writes, () => answer(), keys);
      await settle();
      expect(row(writes)).toMatchObject({ refusal: verdict, status: "refused" });
      answer = async () => ({ key: "CORE-1" });
      writes.retry(row(writes)?.id ?? 0);
      await settle();
      expect(keys).toHaveLength(2);
      expect(writes.rows()).toEqual([]);
    } finally {
      surface.claims = false;
      tab.close();
    }
  });
});

/** How a reload keeps a write Dispatch refused as `changed`. */
const keptConflict: KeptState = {
  refusal: { code: "PRIORITY_CHANGED", kind: "api", message: changed.message, status: 409 },
  status: "refused",
};

/** The record `claimedWrite` keeps, as a reload reads it. */
const keptClaimed = { detail: { text: "Mine" }, kind: claimedWrite.name };

// A reload's kept conflict comes back as it stood. One a surface takes comes back claimed, and
// so is one a surface drawn later takes after the fact (`claim`); each stays kept until the
// reader settles it. Until a surface takes it, it stands refused, and no Retry of it sends its
// body again.
test("a resumed conflict a surface claims comes back claimed, and one claimed later stays kept until settled", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const send = spyOn(api, "send").mockResolvedValue({ key: "CORE-1" } as never);
    try {
      surface.claims = true;
      const claimed = resuming(tab, "claimed-key", keptConflict, patch, keptClaimed);
      await settle();
      const taken = row(claimed);
      expect(taken).toMatchObject({ claimed: true, kind: claimedWrite.name, status: "refused" });
      expect(tab.kept("claimed-key")).toMatchObject({ state: { status: "refused" } });
      expect(claimed.settle(taken?.id ?? 0)).toBe(true);
      expect(tab.kept("claimed-key")).toBeUndefined();

      surface.claims = false;
      const shown = resuming(tab, "shown-key", keptConflict, patch, keptClaimed);
      await settle();
      const refused = row(shown);
      expect(refused).toMatchObject({ claimed: false, kind: claimedWrite.name, status: "refused" });
      expect(refused?.status === "refused" && refused.refusal).toMatchObject({
        code: "PRIORITY_CHANGED",
        status: 409,
      });
      shown.retry(refused?.id ?? 0);
      await settle();
      expect(send).not.toHaveBeenCalled();
      expect(shown.claim(refused?.id ?? 0)).toBe(true);
      expect(row(shown)).toMatchObject({ claimed: true, status: "refused" });
      expect(tab.kept("shown-key")).toMatchObject({ state: { status: "refused" } });
      expect(shown.settle(refused?.id ?? 0)).toBe(true);
      expect(shown.rows()).toEqual([]);
      expect(tab.kept("shown-key")).toBeUndefined();
      expect(send).not.toHaveBeenCalled();
    } finally {
      surface.claims = false;
      send.mockRestore();
      tab.close();
    }
  });
});

// A text of the reader's a surface kept on its own, with no write of it refused, is claimed as a
// conflict that surface holds: kept for a reload as any refusal is, never sent, no Retry of it
// sends anything, and no outcome is told, since nothing was pressed. From there it is any
// claimed conflict: handed back to the line, taken up refused by a reload, taken again, and let
// go once the reader settles it. A refusal that is no conflict is no such claim at all.
test("a text a surface claims unsent is a claimed conflict nothing sends, kept for a reload until the reader settles it", async () => {
  await onFakeClock(async () => {
    const { tab, writes } = storeOf();
    const send = spyOn(api, "send").mockResolvedValue({ key: "CORE-1" } as never);
    const outcomes: string[] = [];
    const stop = writes.onOutcome((outcome) => outcomes.push(outcome.kind));
    const spec = {
      detail: { text: "Mine" },
      kind: claimedWrite,
      label: "Rename the priority",
      refusal: changed,
      request: patch,
    };
    try {
      expect(() => writes.claimUnsent({ ...spec, refusal: verdict })).toThrow(TypeError);
      expect(writes.rows()).toEqual([]);

      const id = writes.claimUnsent(spec);
      expect(row(writes)).toMatchObject({
        claimed: true,
        id,
        refusal: changed,
        sent: false,
        status: "refused",
      });
      const key = row(writes)?.key ?? "";
      expect(tab.kept(key)).toMatchObject({
        detail: { text: "Mine" },
        sent: false,
        state: keptConflict,
      });
      writes.retry(id);
      await tick(60_000);
      expect(row(writes)).toMatchObject({ claimed: true, status: "refused" });
      writes.unclaim(id);
      expect(row(writes)).toMatchObject({ claimed: false, status: "refused" });

      const after = new Writes(signedIn(), tab.page(), memoryFiles());
      after.resume("alice");
      await settle();
      const resumed = row(after);
      expect(resumed).toMatchObject({ claimed: false, kind: claimedWrite.name, status: "refused" });
      expect(resumed?.status === "refused" && resumed.refusal).toMatchObject({
        code: "PRIORITY_CHANGED",
        status: 409,
      });
      after.retry(resumed?.id ?? 0);
      await settle();
      expect(after.claim(resumed?.id ?? 0)).toBe(true);
      expect(after.settle(resumed?.id ?? 0)).toBe(true);
      expect(after.rows()).toEqual([]);
      expect(tab.kept(key)).toBeUndefined();
      expect(send).not.toHaveBeenCalled();
      expect(outcomes).toEqual([]);
    } finally {
      stop();
      send.mockRestore();
      tab.close();
    }
  });
});

// A write that went out and that a conflict refused, carrying the text of an unsent claim, takes
// its place whether a surface holds that claim or the line does: the claim goes, from the store
// and from what the tab keeps, so the line names the text once. A claim of another text stays.
// One a surface claims after the refusal stays that surface's while it holds it, and goes once it
// is handed back to the line. A reload that takes up both of one text keeps the refused write
// alone, in whichever order the two come back.
test("a refused write that went out takes the place of the unsent claim of the same text", async () => {
  await onFakeClock(async () => {
    const { tab, writes } = storeOf();
    const claimUnsent = (text: string) =>
      writes.claimUnsent({
        detail: { text },
        kind: claimedWrite,
        label: "Rename the priority",
        refusal: changed,
        request: patch,
      });
    try {
      claimUnsent("Mine");
      writes.unclaim(claimUnsent("Mine"));
      claimUnsent("Other");
      const claimKeys = writes.rows().map((one) => one.key);
      const pressed: string[] = [];
      void claimedPress(writes, () => Promise.reject(changed), pressed);
      await settle();
      expect(writes.rows()).toMatchObject([
        { detail: { text: "Other" }, sent: false, status: "refused" },
        { detail: { text: "Mine" }, sent: true, status: "refused" },
      ]);
      expect(claimKeys.map((key) => tab.kept(key) !== undefined)).toEqual([false, false, true]);
      expect(tab.kept(pressed[0] ?? "")).toMatchObject({ sent: true, state: keptConflict });

      const later = claimUnsent("Mine");
      expect(writes.rows().map((one) => one.id)).toContain(later);
      writes.unclaim(later);
      expect(writes.rows()).toMatchObject([
        { detail: { text: "Other" }, sent: false, status: "refused" },
        { detail: { text: "Mine" }, sent: true, status: "refused" },
      ]);
    } finally {
      tab.close();
    }

    for (const sentFirst of [true, false]) {
      const reload = keptTab();
      try {
        for (const [index, sent] of [sentFirst, !sentFirst].entries()) {
          reload.storage.setItem(
            `dispatch.write:key-${index}`,
            JSON.stringify({
              ...keptClaimed,
              key: `key-${index}`,
              label: "Rename the priority",
              login: "alice",
              presentation: "indicator",
              pressedAt: Date.now() + index,
              request: patch,
              sent,
              state: keptConflict,
              target: null,
              version: 1,
            })
          );
        }
        const after = new Writes(signedIn(), reload.page(), memoryFiles());
        after.resume("alice");
        await settle();
        expect(after.rows()).toMatchObject([
          { detail: { text: "Mine" }, sent: true, status: "refused" },
        ]);
        expect(reload.kept(sentFirst ? "key-1" : "key-0")).toBeUndefined();
      } finally {
        reload.close();
      }
    }
  });
});

// Whether a write goes under its key is its press's to say (`WriteSpec.method`), and a reload
// reads it back from what was kept (`KeptWrite.keyed`), not from a request: a write its kind
// makes again from its own record, kept before any attempt of it went out, holds none. So the
// indicator says of a `PUT` that came back interrupted that its Retry sends the same change
// again, and of a `POST` that it asks again under the same key.
test("a reload reads back whether each write goes under its key, with no request to read it from", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    try {
      const before = new Writes(signedIn(), tab.page(), memoryFiles());
      const hang = () => Promise.withResolvers<never>().promise;
      for (const method of ["PUT", "POST"] as const) {
        void before
          .run({
            detail: null,
            kind: composedWrite,
            label: method,
            method,
            presentation: "indicator",
            write: hang,
          })
          .catch(() => {});
      }
      await settle();
      for (const write of before.rows()) {
        const entry = tab.kept(write.key) as { pressedAt: number; request: unknown };
        expect(entry.request).toBeNull();
        tab.storage.setItem(
          `dispatch.write:${write.key}`,
          JSON.stringify({ ...entry, pressedAt: Date.now() - KEPT_SEND_RESUME_MS - 1 })
        );
      }
      const after = new Writes(signedIn(), tab.page(), memoryFiles());
      after.resume("alice");
      await settle();
      expect(Object.fromEntries(after.rows().map((write) => [write.label, write.keyed]))).toEqual({
        POST: true,
        PUT: false,
      });
    } finally {
      tab.close();
    }
  });
});

/** A body a build of Dispatch cannot read, as an older build answers a newer form of a write:
 *  `400 INVALID_JSON`. A refusal of its own for each write, since the write path marks one that
 *  follows an attempt that went unanswered. */
const unreadable = () =>
  new ApiError(400, { code: "INVALID_JSON", error: "the body is not the JSON it should be" });

/** A priority's title over a list of texts, as far as the store is concerned, and the same title
 *  over one text, the form an older build reads. */
const overList: WriteRequest = {
  body: { expected: { title: ["Old", "Mine"] }, title: "Mine, more" },
  method: "PATCH",
  path: "/api/v1/priorities/p1",
};
const overOne: WriteRequest = {
  ...overList,
  body: { expected: { title: "Old" }, title: "Mine, more" },
};

/** A write whose record says whether its request names a list (`overList`): one Dispatch refuses
 *  as `unreadable` its kind makes again over one text (`overOne`, `WriteKind.fallback`), and that
 *  one it makes nothing of again. */
const listWrite = defineWriteKind<{ readonly list: boolean }>({
  fallback: (detail, refusal) =>
    detail.list && refusal instanceof ApiError && refusal.code === "INVALID_JSON"
      ? { detail: { list: false }, request: overOne }
      : undefined,
  kept: (value): value is { readonly list: boolean } =>
    typeof value === "object" && value !== null && typeof Reflect.get(value, "list") === "boolean",
  name: "test-list",
});

/** Presses a write of `listWrite` over a list in `writes`, on priority p1's line. */
const listPress = (writes: Writes) =>
  writes.run({
    detail: { list: true },
    kind: listWrite,
    label: "Rename the priority",
    presentation: "indicator",
    request: overList,
    target: "priority:p1",
  });

// A write whose kind makes another in its place once Dispatch refuses it goes on as that write,
// in the same turn: in its place in its line, so the write behind it waits for it, and under a new
// key, since Dispatch answers the old one with the refusal it kept. The tab keeps that write in
// the old one's place, and the press is answered as it lands.
test("a write its kind makes in place of a refused one goes on in its place in its line, under a new key", async () => {
  await onFakeClock(async () => {
    const { tab, writes } = storeOf();
    try {
      const keys: string[] = [];
      const landing = Promise.withResolvers<unknown>();
      sends.answer(overList, async (bounds) => {
        keys.push(bounds.key);
        throw unreadable();
      });
      sends.answer(overOne, (bounds) => {
        keys.push(bounds.key);
        return landing.promise;
      });
      const owner: WriteRequest = { ...overList, body: { owner: "bob" } };
      sends.answer(owner, async () => ({ owner: "bob" }));
      const pressed = listPress(writes);
      const behind = writes.run({
        detail: null,
        kind: plainWrite,
        label: "Owner of the priority",
        presentation: "indicator",
        request: owner,
        target: "priority:p1",
      });
      await settle();
      expect(sends.calls).toEqual([overList, overOne]);
      const [old, fallen] = keys;
      expect(fallen).not.toBe(old);
      const [made, waiting] = writes.rows();
      expect(made).toMatchObject({ detail: { list: false }, key: fallen, status: "sending" });
      expect(waiting).toMatchObject({ status: "queued" });
      expect(writes.requestOf(made?.id ?? 0)).toBe(overOne);
      expect(tab.kept(old ?? "")).toBeUndefined();
      expect(tab.kept(fallen ?? "")).toMatchObject({
        detail: { list: false },
        request: { body: overOne.body },
        state: { status: "sending" },
      });
      landing.resolve({ title: "Mine, more" });
      expect(await pressed).toEqual({ title: "Mine, more" });
      expect(await behind).toEqual({ owner: "bob" });
      expect(sends.calls).toEqual([overList, overOne, owner]);
      expect(writes.rows()).toEqual([]);
    } finally {
      tab.close();
    }
  });
});

// The same where the person's session lapsed while the refused attempt was out: the write made
// in its place goes back in its line under its new key, nothing sent under it, kept there, and
// goes once the person signs in again.
test("a write its kind makes in place of one refused while a lapse held it waits in its line for the sign-in", async () => {
  await onFakeClock(async () => {
    const { tab, writes } = storeOf();
    try {
      const refused = Promise.withResolvers<never>();
      sends.answer(overList, () => refused.promise);
      sends.answer(overOne, async () => ({ title: "Mine, more" }));
      const pressed = listPress(writes);
      await settle();
      writes.signedIn(undefined);
      refused.reject(unreadable());
      await settle();
      expect(sends.calls).toEqual([overList]);
      const [held] = writes.rows();
      expect(held).toMatchObject({ detail: { list: false }, sent: false, status: "queued" });
      expect(tab.kept(held?.key ?? "")).toMatchObject({
        request: { body: overOne.body },
        state: { status: "queued" },
      });
      writes.signedIn("alice");
      expect(await pressed).toEqual({ title: "Mine, more" });
      expect(sends.calls).toEqual([overList, overOne]);
      expect(writes.rows()).toEqual([]);
    } finally {
      tab.close();
    }
  });
});

test("a kept write of a kind this build cannot read stays in storage until Discard", () => {
  const { tab, writes } = storeOf();
  const key = keyMinted(Date.now());
  keptEntry(tab, key, { status: "sending" }, patch, { detail: null, kind: "removed-kind" });
  const raw = tab.storage.getItem(slot(key));
  const send = spyOn(api, "send");
  try {
    writes.resume("alice");
    expect(tab.storage.getItem(slot(key))).toBe(raw);
    expect(writes.rows()).toEqual([]);
    const unread = writes.unreadable();
    expect(writes.unreadable()).toBe(unread);
    expect(unread).toMatchObject([{ key, label: "CORE-1 set to done", reloadable: true }]);
    const changed = jest.fn();
    const unsubscribe = writes.subscribe(changed);
    try {
      expect(writes.discardUnreadable(unreadId(writes, key))).toBe(true);
      expect(tab.storage.getItem(slot(key))).toBeNull();
      expect(writes.unreadable()).toEqual([]);
      expect(changed).toHaveBeenCalledTimes(1);
    } finally {
      unsubscribe();
    }
    expect(send).not.toHaveBeenCalled();
  } finally {
    send.mockRestore();
  }
});

test("resume announces unreadable entries together without replacing the write rows", async () => {
  await onFakeClock(async () => {
    const { tab, writes } = storeOf();
    const { key } = await stopInline(writes);
    const rows = writes.rows();
    expect(rows).toMatchObject([{ key, status: "refused" }]);
    const unknownKind = keyMinted(Date.now() - 2);
    const wrongVersion = keyMinted(Date.now() - 1);
    keptEntry(tab, unknownKind, { status: "sending" }, patch, {
      detail: null,
      kind: "removed-kind",
    });
    keptEntry(tab, wrongVersion, { status: "sending" });
    revise(tab, wrongVersion, { version: 42 });
    const snapshots: (readonly string[])[] = [];
    const unsubscribe = writes.subscribe(() => {
      snapshots.push(writes.unreadable().map((row) => row.key));
    });
    try {
      writes.resume("alice");
      expect(writes.rows()).toBe(rows);
      expect(snapshots).toEqual([[wrongVersion, unknownKind]]);
      expect(writes.discardUnreadable(unreadId(writes, unknownKind))).toBe(true);
      expect(writes.rows()).toBe(rows);
      expect(snapshots).toEqual([[wrongVersion, unknownKind], [wrongVersion]]);
    } finally {
      unsubscribe();
      tab.close();
    }
  });
});

test("a kept write whose record its kind rejects stays in storage and runs no kind callbacks", async () => {
  const restore = jest.fn(() => null);
  const resume = jest.fn(() => undefined);
  const started = jest.fn();
  const undone = jest.fn();
  const draft = jest.fn();
  const kind = defineWriteKind<null>({
    draft,
    kept: (value): value is null => value === null,
    name: "rejects-kept",
    restore,
    resume,
    started,
    undone,
  });
  const { tab, writes } = storeOf();
  const key = keyMinted(Date.now() - 1);
  keptEntry(tab, key, { status: "sending" }, patch, { detail: "invalid", kind: kind.name });
  const sibling = keyMinted(Date.now());
  keptEntry(tab, sibling, { status: "sending" }, put);
  const send = spyOn(api, "send").mockResolvedValue({} as never);
  const raw = tab.storage.getItem(slot(key));
  writes.resume("alice");
  expect(tab.storage.getItem(slot(key))).toBe(raw);
  expect(send.mock.calls.map(([, bounds]) => bounds.key)).toEqual([sibling]);
  expect(writes.rows().every((write) => write.key !== key)).toBe(true);
  expect(writes.unreadable()).toMatchObject([{ key, reloadable: true }]);
  expect(writes.discardUnreadable(unreadId(writes, key))).toBe(true);
  for (const callback of [restore, resume, started, undone, draft]) {
    expect(callback).not.toHaveBeenCalled();
  }
  await settle();
});

test("a kept write of another format version stays shown with Reload and Discard", () => {
  const { tab, writes } = storeOf();
  const key = keyMinted(Date.now());
  keptEntry(tab, key, { status: "sending" });
  revise(tab, key, { version: 42 });
  const raw = tab.storage.getItem(slot(key));
  const send = spyOn(api, "send");
  try {
    writes.resume("alice");
    expect(tab.storage.getItem(slot(key))).toBe(raw);
    expect(writes.unreadable()).toMatchObject([{ key, reloadable: true }]);
    expect(writes.discardUnreadable(unreadId(writes, key))).toBe(true);
    expect(tab.storage.getItem(slot(key))).toBeNull();
    expect(send).not.toHaveBeenCalled();
  } finally {
    send.mockRestore();
  }
});

test("an entry with no login stays across another login sign-in and leaves on dropLogin and clear", () => {
  const tab = keptTab();
  const key = keyMinted(Date.now());
  keptEntry(tab, key, { status: "sending" });
  revise(tab, key, { label: "private-label-7698", login: undefined });
  const raw = tab.storage.getItem(slot(key));
  const send = spyOn(api, "send");
  try {
    const alice = storeOf(tab).writes;
    alice.resume("alice");
    alice.signedIn("bob");
    expect(tab.storage.getItem(slot(key))).toBe(raw);
    const bob = storeOf(tab, "bob").writes;
    bob.resume("bob");
    expect(tab.storage.getItem(slot(key))).toBe(raw);
    expect(bob.unreadable()).toMatchObject([{ key, label: undefined, login: undefined }]);
    bob.dropLogin("alice");
    expect(tab.storage.getItem(slot(key))).toBeNull();
    expect(bob.unreadable()).toEqual([]);
    tab.storage.setItem(slot(key), raw ?? "");
    const after = storeOf(tab).writes;
    after.resume("alice");
    after.clear();
    expect(tab.storage.getItem(slot(key))).toBeNull();
    expect(after.unreadable()).toEqual([]);
    expect(send).not.toHaveBeenCalled();
  } finally {
    send.mockRestore();
  }
});

test("a kept write of another login is dropped on resume and signedIn (cannot read)", () => {
  const { tab, writes } = storeOf();
  const key = keyMinted(Date.now());
  keptEntry(tab, key, { status: "sending" });
  revise(tab, key, { login: "bob", version: 42 });
  const send = spyOn(api, "send");
  try {
    writes.resume("alice");
    expect(tab.storage.getItem(slot(key))).toBeNull();
    keptEntry(tab, key, stopped);
    revise(tab, key, { version: 42 });
    const sameLogin = storeOf(tab).writes;
    sameLogin.resume("alice");
    expect(tab.storage.getItem(slot(key))).not.toBeNull();
    sameLogin.signedIn("bob");
    expect(tab.storage.getItem(slot(key))).toBeNull();
    expect(sameLogin.unreadable()).toEqual([]);
    expect(send).not.toHaveBeenCalled();
  } finally {
    send.mockRestore();
  }
});

test("a kept upload whose file this build cannot read stays shown with Discard and sends nothing", async () => {
  const resume = jest.fn(() => undefined);
  defineWriteKind<null>({
    kept: (value): value is null => value === null,
    name: "missing-file",
    resume,
  });
  const { tab, writes } = storeOf();
  const key = keyMinted(Date.now());
  keptUpload(tab, key);
  revise(tab, key, { kind: "missing-file" });
  const raw = tab.storage.getItem(slot(key));
  const send = spyOn(api, "send");
  try {
    writes.resume("alice");
    await settle();
    expect(tab.storage.getItem(slot(key))).toBe(raw);
    expect(resume).not.toHaveBeenCalled();
    expect(writes.unreadable()).toMatchObject([{ key, reloadable: false }]);
    expect(writes.discardUnreadable(unreadId(writes, key))).toBe(true);
    expect(tab.storage.getItem(slot(key))).toBeNull();
    expect(send).not.toHaveBeenCalled();
  } finally {
    send.mockRestore();
  }
});

function delayedUpload() {
  const tab = keptTab();
  const key = keyMinted(Date.now());
  const lookup = Promise.withResolvers<File | undefined>();
  const files = { ...memoryFiles(), get: () => lookup.promise };
  const client = signedIn();
  const writes = new Writes(client, tab.page(), files);
  keptUpload(tab, key);
  writes.resume("alice");
  return { client, files, key, lookup, tab, writes };
}

test("a delayed kept-file lookup across sign-out or login change never resurrects or sends (cannot read)", async () => {
  for (const leave of [
    (writes: Writes) => writes.clear(),
    (writes: Writes) => writes.dropLogin("alice"),
    (writes: Writes) => writes.signedIn("bob"),
  ]) {
    const send = spyOn(api, "send");
    try {
      const { files, key, lookup, tab, writes } = delayedUpload();
      leave(writes);
      lookup.resolve(once);
      await settle();
      expect(writes.rows()).toEqual([]);
      expect(tab.storage.getItem(slot(key))).toBeNull();
      expect(send).not.toHaveBeenCalled();
      const fresh = new Writes(signedIn(), tab.page(), files);
      fresh.resume("alice");
      await settle();
      expect(fresh.rows()).toEqual([]);
      expect(send).not.toHaveBeenCalled();
    } finally {
      send.mockRestore();
    }
  }
});

test("a delayed kept-file lookup sends nothing after a 409 LOGIN_CHANGED for its login, before whoami answers (cannot read)", async () => {
  const send = spyOn(api, "send");
  try {
    const { client, key, lookup, tab, writes } = delayedUpload();
    const whoami = spyOn(client, "invalidateQueries").mockReturnValue(noAnswer);
    try {
      const refused = new ApiError(409, { code: "LOGIN_CHANGED" });
      await expect(statusWrite(writes, () => Promise.reject(refused))).rejects.toBe(refused);
      expect(whoami).toHaveBeenCalled();
      lookup.resolve(once);
      await settle();
      expect(writes.rows()).toEqual([]);
      expect(tab.storage.getItem(slot(key))).toBeNull();
      expect(send).not.toHaveBeenCalled();
    } finally {
      whoami.mockRestore();
    }
  } finally {
    send.mockRestore();
  }
});

test("a delayed kept-file lookup survives another login's sign-out notice and keeps the upload reachable (cannot read)", async () => {
  const { key, lookup, writes } = delayedUpload();
  const send = spyOn(api, "send").mockReturnValue(noAnswer);
  writes.dropLogin("bob");
  lookup.resolve(once);
  await settle();
  expect(send.mock.calls.map(([, bounds]) => bounds?.key)).toEqual([key]);
  expect(row(writes)).toMatchObject({ key, status: "sending" });
});

test("a delayed kept-file lookup across a lapse and the same login's return keeps the upload reachable (cannot read)", async () => {
  const send = spyOn(api, "send").mockReturnValue(noAnswer);
  for (const file of [once, undefined]) {
    send.mockClear();
    const { key, lookup, tab, writes } = delayedUpload();
    writes.signedIn(undefined);
    lookup.resolve(file);
    await settle();
    expect(send).not.toHaveBeenCalled();
    writes.signedIn("alice");
    expect(tab.storage.getItem(slot(key))).not.toBeNull();
    expect(send.mock.calls.map(([, bounds]) => bounds?.key)).toEqual(
      file === undefined ? [] : [key]
    );
    if (file === undefined) expect(writes.unreadable()).toMatchObject([{ key, reloadable: false }]);
  }
});

test("a delayed kept-file lookup holds later writes to its target in press order", async () => {
  const tab = keptTab();
  const first = keyMinted(Date.now() - 1);
  const second = keyMinted(Date.now());
  const lookup = Promise.withResolvers<File | undefined>();
  const send = spyOn(api, "send").mockResolvedValue({} as never);
  const writes = new Writes(signedIn(), tab.page(), {
    ...memoryFiles(),
    get: () => lookup.promise,
  });
  keptUpload(tab, first);
  revise(tab, first, { pressedAt: Date.now() - 1, target: "issue:CORE-1" });
  keptEntry(tab, second, { status: "queued" });
  revise(tab, second, { target: "issue:CORE-1" });
  writes.resume("alice");
  expect(send).not.toHaveBeenCalled();
  lookup.resolve(once);
  await settle();
  expect(send.mock.calls.map(([, bounds]) => bounds?.key)).toEqual([first, second]);
});

test("a write whose storage or file put fails sets storageRefused at once and will not survive a reload", async () => {
  for (const mode of ["setItem", "no storage", "file put"] as const) {
    const tab = keptTab();
    const unload = new UnloadTarget();
    const page = mode === "no storage" ? new WriteStorage(undefined, unload) : tab.page(unload);
    const files = heldFiles();
    if (mode === "setItem") spyOn(tab.storage, "setItem").mockImplementation(refuseKeep);
    const writes = new Writes(signedIn(), page, files);
    const attempt = Promise.withResolvers<never>();
    const pressed = (
      mode === "file put"
        ? uploadWrite(writes, once, () => attempt.promise)
        : statusWrite(writes, () => attempt.promise)
    ).catch((error: unknown) => error);
    if (mode === "file put") {
      expect(unload.asks()).toBe(true);
      expect(row(writes)?.storageRefused).toBe(false);
      await files.release(row(writes)?.key ?? "", false);
    }
    await settle();
    attempt.reject(verdict);
    expect(await pressed).toBe(verdict);
    expect(unload.asks()).toBe(true);
    expect(page.holdsUnconfirmed()).toBe(true);
    expect(row(writes)).toMatchObject({ status: "refused", storageRefused: true });
  }
});

test("an inline write whose storage refused ends at Dispatch refusal and stops asking on leave (will not survive a reload)", async () => {
  const unload = new UnloadTarget();
  const page = new WriteStorage(undefined, unload);
  const writes = new Writes(signedIn(), page, memoryFiles());
  const answer = Promise.withResolvers<never>();
  const pressed = writes
    .run({
      detail: null,
      inline: true,
      kind: plainWrite,
      label: "Change",
      method: "PATCH",
      presentation: "indicator",
      write: attemptOf(patch, () => answer.promise),
    })
    .catch((error: unknown) => error);
  expect(unload.asks()).toBe(true);
  expect(row(writes)?.storageRefused).toBe(true);
  answer.reject(verdict);
  expect(await pressed).toBe(verdict);
  expect(writes.rows()).toEqual([]);
  expect(unload.asks()).toBe(false);
});

test("a write whose first keep fails and a later keep succeeds stops saying it will not survive a reload", async () => {
  await onFakeClock(async () => {
    const { tab, writes } = storeOf();
    const keep = spyOn(tab.storage, "setItem").mockImplementation(refuseKeep);
    void statusWrite(writes, () => noAnswer).catch(() => {});
    const key = row(writes)?.key ?? "";
    expect(tab.storage.getItem(slot(key))).toBeNull();
    expect(row(writes)?.storageRefused).toBe(true);
    keep.mockRestore();
    await tick(SEND_DEADLINE_MS);
    expect(tab.kept(key)).toMatchObject({ state: { status: "late" } });
    expect(row(writes)?.storageRefused).toBe(false);
  });
});

test("a write whose later keep fails keeps its earlier record, shows no storage warning, and a reload recovers it", async () => {
  await onFakeClock(async () => {
    const { tab, writes } = storeOf();
    void statusWrite(writes, () => noAnswer).catch(() => {});
    const key = row(writes)?.key ?? "";
    const raw = tab.storage.getItem(slot(key));
    spyOn(tab.storage, "setItem").mockImplementation(refuseKeep);
    await tick(SEND_DEADLINE_MS);
    expect(tab.storage.getItem(slot(key))).toBe(raw);
    expect(row(writes)?.storageRefused).toBe(false);
    const send = spyOn(api, "send").mockReturnValue(noAnswer);
    storeOf(tab).writes.resume("alice");
    expect(send.mock.calls.map(([, bounds]) => bounds?.key)).toEqual([key]);
  });
});

test("a stopped write stays kept in the page and leaving asks", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const unload = new UnloadTarget();
    const writes = new Writes(signedIn(), tab.page(unload), memoryFiles());
    const inline = jest.fn(() => "claim" as const);
    const { key } = await stopInline(writes, { inline });
    expect(tab.kept(key)).toMatchObject({ state: stopped });
    expect(unload.asks()).toBe(true);
    expect(row(writes)).toMatchObject({ claimed: false, key, status: "refused" });
    expect(inline).not.toHaveBeenCalled();
  });
});

test("an inline write retried from Pending changes stays kept when Dispatch refuses it", async () => {
  await onFakeClock(async () => {
    const { tab, writes } = storeOf();
    const answer = Promise.withResolvers<never>();
    const attempt = jest.fn(() => answer.promise);
    const press = writes
      .run({
        detail: null,
        inline: true,
        kind: plainWrite,
        label: "Change",
        presentation: "indicator",
        request: sends.answer({ ...patch }, attempt),
      })
      .catch((error: unknown) => error);
    await settle();
    await tick(SEND_DEADLINE_MS + 1);
    const late = row(writes);
    if (late?.status !== "late") throw new Error("No late write to stop");
    const { id, key } = late;
    expect(writes.stop(id)).toBe(true);
    answer.reject(dropped());
    expect(await press).toBeInstanceOf(SendStoppedError);
    expect(tab.kept(key)).toMatchObject({ state: stopped });

    attempt.mockRejectedValue(verdict);
    writes.retry(id);
    await settle();

    expect(attempt).toHaveBeenCalledTimes(2);
    expect(writes.rows()).toMatchObject([{ claimed: false, id, key, status: "refused" }]);
    const [refused] = writes.rows();
    expect(refused?.status === "refused" && refused.refusal).toBe(verdict);
    expect(tab.kept(key)).toMatchObject({
      state: { refusal: { kind: "api", status: 422 }, status: "refused" },
    });
  });
});

test("a stopped write stays kept for every inline caller and shows in Pending changes from the stop on", async () => {
  await onFakeClock(async () => {
    const send = spyOn(api, "send").mockImplementation((request, bounds) => {
      bounds?.sent?.(request);
      return Promise.reject(dropped(request.path));
    });
    const callers = [
      "useKeyedWrite with inline true",
      "useKeyedWrite with an inline function",
      "useIssueFieldWrite",
      "useAskSnoozeMany",
      "search offer",
    ] as const;
    for (const caller of callers) {
      const { client, hook } = renderOnQueue(() => {
        const keyed = useKeyedWrite({
          inline: caller === "useKeyedWrite with inline true" ? true : () => true,
          label: () => "Update status",
          request: () => patch,
          target: () => "issue:CORE-1",
        });
        const assignee = useIssueAssignee("CORE-1", null);
        const snooze = useAskSnoozeMany();
        return { assignee, keyed, snooze };
      });
      const writes = writesOf(client);
      try {
        act(() => {
          const { assignee, keyed, snooze } = hook.result.current;
          switch (caller) {
            case "useKeyedWrite with inline true":
            case "useKeyedWrite with an inline function":
              keyed.mutate();
              break;
            case "useIssueFieldWrite":
              assignee.submit("alice");
              break;
            case "useAskSnoozeMany":
              void snooze.submit(["ask-1"], "2026-12-05T09:00:00Z");
              break;
            case "search offer":
              void pressOffer(writes, "Search offer", "this change", "PATCH", (bounds) =>
                api.send(patch, bounds)
              ).catch(() => {});
              break;
          }
        });
        await stopTheLateWrite(client);
        const [stopped] = writes.rows();
        expect(writes.rows(), caller).toEqual([
          expect.objectContaining({
            claimed: false,
            presentation: "indicator",
            refusal: expect.any(SendStoppedError),
            status: "refused",
          }),
        ]);
        const key = stopped?.key ?? "";
        const storageKey = `dispatch.write:${key}`;
        expect(keptWrites(), caller).toEqual([storageKey]);
        expect(JSON.parse(sessionStorage.getItem(storageKey) ?? "null"), caller).toMatchObject({
          state: { refusal: { kind: "stopped" }, status: "refused" },
        });
        const before = new Event("beforeunload", { cancelable: true });
        window.dispatchEvent(before);
        expect(before.defaultPrevented, caller).toBe(true);

        const attempts = send.mock.calls.length;
        await act(async () => writes.retry(stopped?.id ?? 0));
        expect(send.mock.calls[attempts]?.[1]?.key, caller).toBe(key);
        await stopTheLateWrite(client);
        const [retried] = writes.rows();
        expect(retried?.status, caller).toBe("refused");
        act(() => expect(writes.discard(retried?.id ?? 0), caller).toBe(true));
        expect(keptWrites(), caller).toEqual([]);
        const after = new Event("beforeunload", { cancelable: true });
        window.dispatchEvent(after);
        expect(after.defaultPrevented, caller).toBe(false);
      } finally {
        hook.unmount();
      }
    }
  });
});

test("a stopped write stays kept across a reload with Retry and Discard", async () => {
  await onFakeClock(async () => {
    const { tab, writes } = storeOf();
    const { key } = await stopInline(writes);
    expect(tab.kept(key)).toMatchObject({ state: stopped });
    const reloaded = storeOf(tab).writes;
    const send = spyOn(api, "send");
    try {
      reloaded.resume("alice");
      expect(row(reloaded)).toMatchObject({
        claimed: false,
        key,
        refusal: new SendStoppedError(),
        status: "refused",
      });
      expect(send).not.toHaveBeenCalled();
    } finally {
      send.mockRestore();
    }
  });
});

test("a stopped write stays kept and its Retry after a reload goes under its key", async () => {
  await onFakeClock(async () => {
    const { tab, writes } = storeOf();
    const { key } = await stopInline(writes);
    expect(tab.kept(key)).toMatchObject({ state: stopped });
    const send = spyOn(api, "send").mockResolvedValue({} as never);
    const reloaded = storeOf(tab).writes;
    reloaded.resume("alice");
    reloaded.retry(row(reloaded)?.id ?? 0);
    await settle();
    expect(send.mock.calls.map(([, bounds]) => bounds?.key)).toEqual([key]);
    expect(tab.storage.getItem(slot(key))).toBeNull();
  });
});

test("a stopped write stays kept until Discard after a reload", async () => {
  await onFakeClock(async () => {
    const { tab, writes } = storeOf();
    const { key } = await stopInline(writes);
    expect(tab.kept(key)).toMatchObject({ state: stopped });
    const unload = new UnloadTarget();
    const reloaded = new Writes(signedIn(), tab.page(unload), memoryFiles());
    reloaded.resume("alice");
    expect(unload.asks()).toBe(true);
    expect(reloaded.discard(row(reloaded)?.id ?? 0)).toBe(true);
    expect(tab.storage.getItem(slot(key))).toBeNull();
    expect(unload.asks()).toBe(false);
  });
});

test("a stopped write stays kept and says at once it will not survive a reload when storage refused it", async () => {
  await onFakeClock(async () => {
    const unload = new UnloadTarget();
    const writes = new Writes(signedIn(), new WriteStorage(undefined, unload), memoryFiles());
    await stopInline(writes);
    expect(unload.asks()).toBe(true);
    expect(row(writes)).toMatchObject({ claimed: false, status: "refused", storageRefused: true });
  });
});

test("a stopped write stays kept when its Retry from Pending changes fails to keep, and a reload before the answer brings it back under its key", async () => {
  await onFakeClock(async () => {
    const send = spyOn(api, "send").mockReturnValue(noAnswer);
    for (const file of [undefined, once]) {
      const { files, tab, writes } = storeOf();
      const { key } = await stopInline(writes, { file });
      expect(tab.kept(key)).toMatchObject({ state: stopped });
      const page = new Writes(signedIn(), tab.page(), files);
      page.resume("alice");
      await settle();
      spyOn(tab.storage, "setItem").mockImplementation(refuseKeep);
      page.retry(row(page)?.id ?? 0);
      expect(send.mock.lastCall?.[1]?.key).toBe(key);
      expect(tab.kept(key)).toMatchObject({ state: stopped });
      expect(row(page)?.storageRefused).toBe(false);
      const reloaded = new Writes(signedIn(), tab.page(), files);
      reloaded.resume("alice");
      await settle();
      expect(row(reloaded)).toMatchObject({ key, status: "refused" });
      if (file !== undefined) expect(files.rows.get(key)).toBe(file);
    }
  });
});

/** The file of the upload that the first call of `send` made. */
function uploadedBy(send: { readonly mock: { readonly calls: readonly unknown[][] } }): File {
  const [request] = send.mock.calls[0] ?? [];
  return ((request as WriteRequest).body as FormData).get("file") as File;
}

test("a stopped write stays kept when storage refuses both saves of the stop, and a reload within KEPT_SEND_RESUME_MS sends exactly one request under the original key", async () => {
  await onFakeClock(async () => {
    const { tab, writes } = storeOf();
    const save = tab.storage.setItem.bind(tab.storage);
    spyOn(tab.storage, "setItem").mockImplementation((key, value) => {
      const { state } = JSON.parse(value) as KeptWrite;
      if (state.status === "refused" || (state.status === "late" && state.stopping)) refuseKeep();
      save(key, value);
    });
    const { key } = await stopInline(writes);
    expect(tab.kept(key)).toMatchObject({ state: { status: "late", stopping: false } });
    const send = spyOn(api, "send").mockResolvedValue({} as never);
    storeOf(tab).writes.resume("alice");
    await settle();
    expect(send.mock.calls.map(([, bounds]) => bounds?.key)).toEqual([key]);
  });
});

test("a stopped write stays kept and the sign-in link of a lapse still asks before leaving", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const unload = new UnloadTarget();
    const writes = new Writes(signedIn(), tab.page(unload), memoryFiles());
    const { key } = await stopInline(writes);
    expect(tab.kept(key)).toMatchObject({ state: stopped });
    writes.signedIn(undefined);
    writes.leavingToSignIn();
    expect(unload.asks()).toBe(true);
  });
});

test("a sign-out is never kept, and leaving does not ask for it once stopped", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const unload = new UnloadTarget();
    const writes = new Writes(signedIn(), tab.page(unload), memoryFiles());
    const { key } = await stopInline(writes, { endsWithSession: true });
    expect(tab.storage.getItem(slot(key))).toBeNull();
    expect(writes.rows()).toEqual([]);
    expect(unload.asks()).toBe(false);
  });
});

/** `files` that count every key put to them. */
function countingFiles(
  files: MemoryFiles = memoryFiles()
): MemoryFiles & { readonly puts: string[] } {
  const puts: string[] = [];
  return {
    ...files,
    put: (key, login, file) => {
      puts.push(key);
      return files.put(key, login, file);
    },
    puts,
  };
}

/** A page whose upload of `once` the reader stopped: its kept entry and its file stand. */
async function stoppedUpload(files: MemoryFiles = memoryFiles(), options: StopOptions = {}) {
  const tab = keptTab();
  const writes = new Writes(signedIn(), tab.page(), files);
  const held = await stopInline(writes, { file: once, ...options });
  return { held, tab, writes };
}

/** A surface's Retry of the stopped upload `held`, which takes its place: under its key where one
 *  is named, else under a new one. */
function retryUpload(
  writes: Writes,
  held: Write,
  key?: string,
  answer: () => Promise<unknown> = () => noAnswer
) {
  return uploadWrite(writes, once, answer, { key, replaces: held.id }).catch(() => {});
}

test("a stopped write stays kept as an upload across a reload during its surface Retry under the same key", async () => {
  await onFakeClock(async () => {
    const files = countingFiles();
    const { held, tab, writes } = await stoppedUpload(files);
    const puts = files.puts.length;
    void retryUpload(writes, held, held.key);
    await settle();
    expect(files.puts).toHaveLength(puts);
    expect(writes.rows()).toMatchObject([{ key: held.key, status: "sending" }]);
    expect(tab.kept(held.key)).toMatchObject({ state: { status: "sending" } });

    const send = spyOn(api, "send").mockReturnValue(noAnswer);
    new Writes(signedIn(), tab.page(), files).resume("alice");
    await settle();
    expect(send).toHaveBeenCalledTimes(1);
    expect(send.mock.calls[0]?.[1].key).toBe(held.key);
    expect(uploadedBy(send)).toMatchObject({ name: once.name });
  });
});

test("a stopped write stays kept as an upload across a reload during its surface Retry under a new key", async () => {
  await onFakeClock(async () => {
    const files = heldFiles();
    const { held, tab, writes } = await stoppedUpload(files, {
      ready: () => files.release(files.pending()[0] ?? ""),
    });
    void retryUpload(writes, held);
    await settle();
    const next = files.pending()[0] ?? "";
    expect(next).not.toBe(held.key);

    const send = spyOn(api, "send").mockReturnValue(noAnswer);
    const reloaded = new Writes(signedIn(), tab.page(), files);
    reloaded.resume("alice");
    await settle();
    expect(send).not.toHaveBeenCalled();
    expect(tab.kept(next)).toBeUndefined();
    expect(reloaded.rows()).toMatchObject([{ key: held.key, status: "refused" }]);
    expect(files.rows.get(held.key)).toBe(once);
  });
});

test("a stopped write stays kept as an upload until its new-key Retry's request goes out: with the replacement's file put failed, the row then says a reload loses it, and once the replacement lands a reload finds neither record nor file", async () => {
  await onFakeClock(async () => {
    const files = heldFiles();
    const { held, tab, writes } = await stoppedUpload(files, {
      ready: () => files.release(files.pending()[0] ?? ""),
    });
    const answer = Promise.withResolvers<unknown>();
    void retryUpload(writes, held, undefined, () => answer.promise);
    await settle();
    expect(tab.kept(held.key)).toMatchObject({ state: stopped });
    await files.release(files.pending()[0] ?? "", false);
    await settle();
    expect(writes.rows()).toMatchObject([{ sent: true, status: "sending", storageRefused: true }]);
    expect(tab.kept(held.key)).toBeUndefined();
    expect(files.rows.has(held.key)).toBe(false);

    answer.resolve({});
    await settle();
    expect(writes.rows()).toEqual([]);
    const reloaded = new Writes(signedIn(), tab.page(), files);
    reloaded.resume("alice");
    await settle();
    expect([reloaded.rows(), reloaded.unreadable()]).toEqual([[], []]);
  });
});

test("a stopped write stays kept as an upload whose same-key Retry has recorded no request yet when storage refuses the save of its request: after a reload the old record comes back and its Retry sends the original file's bytes under the original key", async () => {
  await onFakeClock(async () => {
    const files = memoryFiles();
    const { held, tab, writes } = await stoppedUpload(files);
    const before = tab.storage.getItem(slot(held.key));
    const save = tab.storage.setItem.bind(tab.storage);
    spyOn(tab.storage, "setItem").mockImplementation((name, value) => {
      if ((JSON.parse(value) as KeptWrite).request !== null) refuseKeep();
      save(name, value);
    });
    void retryUpload(writes, held, held.key);
    await settle();
    expect(writes.rows()).toMatchObject([
      { key: held.key, status: "sending", storageRefused: false },
    ]);
    expect(tab.storage.getItem(slot(held.key))).toBe(before);

    const send = spyOn(api, "send").mockResolvedValue({} as never);
    const reloaded = new Writes(signedIn(), tab.page(), files);
    reloaded.resume("alice");
    await settle();
    expect(send).not.toHaveBeenCalled();
    reloaded.retry(row(reloaded)?.id ?? 0);
    await settle();
    expect(send.mock.calls[0]?.[1].key).toBe(held.key);
    expect(await uploadedBy(send).text()).toBe(await once.text());
  });
});

test("a stopped write stays kept as an upload when its same-key Retry's keep fails, and a reload before the Retry lands brings it back under its key with its file", async () => {
  await onFakeClock(async () => {
    const files = memoryFiles();
    const { held, tab, writes } = await stoppedUpload(files);
    const before = tab.storage.getItem(slot(held.key));
    spyOn(tab.storage, "setItem").mockImplementation(refuseKeep);
    void retryUpload(writes, held, held.key);
    await settle();
    expect(writes.rows()).toMatchObject([
      { key: held.key, status: "sending", storageRefused: false },
    ]);
    expect(tab.storage.getItem(slot(held.key))).toBe(before);
    expect(files.rows.get(held.key)).toBe(once);

    const send = spyOn(api, "send").mockReturnValue(noAnswer);
    const reloaded = new Writes(signedIn(), tab.page(), files);
    reloaded.resume("alice");
    await settle();
    expect(send).not.toHaveBeenCalled();
    expect(reloaded.rows()).toMatchObject([{ key: held.key, status: "refused" }]);
  });
});

test("a stopped write stays kept as an upload until its new-key Retry goes out: where that request could not be saved, the old record and file go as it goes out, the row says at once a reload loses it, and a reload before the answer finds no row to make again", async () => {
  await onFakeClock(async () => {
    const files = memoryFiles();
    const key = keyMinted(Date.now() - IDEMPOTENCY_KEY_TTL_MS + 3 * SEND_DEADLINE_MS);
    const { held, tab, writes } = await stoppedUpload(files, { key });
    await tick(3 * SEND_DEADLINE_MS);
    spyOn(tab.storage, "setItem").mockImplementation(refuseKeep);
    void retryUpload(writes, held);
    await settle();
    expect(writes.rows()).toMatchObject([{ status: "sending", storageRefused: true }]);
    expect(tab.kept(key)).toBeUndefined();
    expect(files.rows.has(key)).toBe(false);

    const send = spyOn(api, "send").mockReturnValue(noAnswer);
    const reloaded = new Writes(signedIn(), tab.page(), files);
    reloaded.resume("alice");
    await settle();
    expect(send).not.toHaveBeenCalled();
    expect([reloaded.rows(), reloaded.unreadable()]).toEqual([[], []]);
  });
});

// A write that holds its request from its press, as every write on a line does, is kept first as
// one nothing has gone out under. Where storage refuses the keep made as that request goes out,
// that record goes: a reload past `KEPT_SEND_RESUME_MS` would read it as never sent, and its Retry
// would go out under a key Dispatch may have forgotten while the request may have landed. The row
// says a reload loses the write. Where storage keeps it, a reload past the key's life says the
// write can be made twice, and its Retry takes a new key.
for (const refused of [true, false]) {
  test(`a write on a line whose keep as its request goes out is ${refused ? "refused leaves no record saying it was not sent" : "kept comes back past its key's life as one that can be made twice, retried under a new key"}`, async () => {
    const tab = keptTab();
    const writes = new Writes(signedIn(), tab.page(), memoryFiles());
    // A key Dispatch has forgotten by the time of the reload.
    const key = keyMinted(Date.now() - IDEMPOTENCY_KEY_TTL_MS - 1_000);
    const save = tab.storage.setItem.bind(tab.storage);
    let refusing = false;
    spyOn(tab.storage, "setItem").mockImplementation((name, value) => {
      if (refusing) refuseKeep();
      save(name, value);
    });
    const send = spyOn(api, "send").mockImplementation((request, bounds) => {
      refusing = refused;
      (bounds as WriteBounds).sent?.(request as WriteRequest);
      // Dispatch makes the comment; its answer never reaches the page.
      return noAnswer as never;
    });
    try {
      void writes
        .run({
          detail: null,
          key,
          kind: plainWrite,
          label: "Reply to ask-1",
          made: "posted",
          presentation: "indicator",
          request: reply,
          target: "ask:ask-1",
        })
        .catch(() => {});
      await settle();
      expect(row(writes)).toMatchObject({ key, sent: true, storageRefused: refused });
      expect(tab.kept(key)).toEqual(
        refused ? undefined : expect.objectContaining({ carried: "POST", sent: true })
      );

      refusing = false;
      send.mockClear();
      send.mockImplementation(() => Promise.resolve({}) as never);
      if (!refused) pressedLongAgo(tab, key);
      const reloaded = new Writes(signedIn(), tab.page(), memoryFiles());
      reloaded.resume("alice");
      await settle();
      if (refused) {
        expect([reloaded.rows(), reloaded.unreadable()]).toEqual([[], []]);
      } else {
        const back = row(reloaded);
        expect(back).toMatchObject({ key, status: "refused" });
        expect(back?.status === "refused" && back.refusal).toBeInstanceOf(SendExpiredError);
        reloaded.retry(back?.id ?? 0);
        await settle();
        expect(send).toHaveBeenCalledTimes(1);
      }
      expect(send.mock.calls.some(([, bounds]) => bounds.key === key)).toBe(false);
    } finally {
      send.mockRestore();
      tab.close();
    }
  });
}

test("a stopped write stays kept and a surface Retry under its key leaves one row", async () => {
  await onFakeClock(async () => {
    const { tab, writes } = storeOf();
    const held = await stopInline(writes);
    void writes
      .run({
        detail: null,
        key: held.key,
        kind: plainWrite,
        label: "Change",
        method: "PATCH",
        presentation: "indicator",
        write: attemptOf(patch, () => noAnswer),
      })
      .catch(() => {});
    await settle();
    expect(writes.rows()).toMatchObject([{ key: held.key, sent: true, status: "sending" }]);
    expect(tab.kept(held.key)).toMatchObject({ state: { status: "sending" } });
  });
});

test("a stopped write stays kept and shows in Pending changes with Retry and Discard when its surface unmounts before the stop settles", async () => {
  await onFakeClock(async () => {
    const { tab, writes } = storeOf();
    const answer = Promise.withResolvers<never>();
    // The surface that pressed it is gone: nothing awaits the press.
    void writes
      .run({
        detail: null,
        inline: true,
        kind: plainWrite,
        label: "Change",
        method: "PATCH",
        presentation: "indicator",
        write: attemptOf(patch, () => answer.promise),
      })
      .catch(() => {});
    await settle();
    await tick(SEND_DEADLINE_MS);
    const [late] = writes.rows();
    expect(writes.stop(late?.id ?? 0)).toBe(true);
    answer.reject(dropped());
    await settle();
    const key = late?.key ?? "";
    expect(writes.rows()).toMatchObject([{ claimed: false, key, status: "refused" }]);
    expect(tab.kept(key)).toMatchObject({ state: stopped });
    expect(writes.discard(late?.id ?? 0)).toBe(true);
    expect(tab.kept(key)).toBeUndefined();
  });
});

test("an upload shows no storage-refused warning until its file put answers false (will not survive a reload)", async () => {
  const tab = keptTab();
  const unload = new UnloadTarget();
  const files = heldFiles();
  const writes = new Writes(signedIn(), tab.page(unload), files);
  void uploadWrite(writes, once, () => noAnswer).catch(() => {});
  await settle();
  expect(row(writes)).toMatchObject({ status: "sending", storageRefused: false });
  expect(unload.asks()).toBe(true);
  await files.release(row(writes)?.key ?? "", false);
  await settle();
  expect(row(writes)).toMatchObject({ storageRefused: true });
  expect(unload.asks()).toBe(true);
});

test("an upload whose first save holds no request and whose request cannot be saved says at once it will not survive a reload, and after a reload it shows with Discard and sends nothing", async () => {
  const { files, tab, writes } = storeOf();
  const save = tab.storage.setItem.bind(tab.storage);
  spyOn(tab.storage, "setItem").mockImplementation((name, value) => {
    if ((JSON.parse(value) as KeptWrite).request !== null) refuseKeep();
    save(name, value);
  });
  void uploadWrite(writes, once, () => noAnswer).catch(() => {});
  await settle();
  const key = row(writes)?.key ?? "";
  expect(tab.kept(key)).toMatchObject({ request: null });
  expect(row(writes)).toMatchObject({ storageRefused: true });

  const send = spyOn(api, "send").mockReturnValue(noAnswer);
  const reloaded = new Writes(signedIn(), tab.page(), files);
  reloaded.resume("alice");
  await settle();
  expect(send).not.toHaveBeenCalled();
  expect(reloaded.rows()).toEqual([]);
  expect(reloaded.unreadable()).toMatchObject([{ key }]);
});

test("beforeunload asks for confirmation while any storage-refused write is out or refused and stops after the last lands or is discarded (will not survive a reload)", async () => {
  const unload = new UnloadTarget();
  const writes = new Writes(signedIn(), new WriteStorage(undefined, unload), memoryFiles());
  const first = Promise.withResolvers<unknown>();
  const second = Promise.withResolvers<unknown>();
  void statusWrite(writes, () => first.promise).catch(() => {});
  const landed = statusWrite(writes, () => second.promise);
  await settle();
  expect(unload.asks()).toBe(true);
  first.reject(verdict);
  await settle();
  expect(row(writes)).toMatchObject({ status: "refused", storageRefused: true });
  expect(unload.asks()).toBe(true);
  expect(writes.discard(row(writes)?.id ?? 0)).toBe(true);
  expect(unload.asks()).toBe(true);
  second.resolve({});
  await landed;
  expect(unload.asks()).toBe(false);
});

test("an inline write that Dispatch refuses after its surface unmounted ends with no row and no leave prompt", async () => {
  const tab = keptTab();
  const unload = new UnloadTarget();
  const writes = new Writes(signedIn(), tab.page(unload), memoryFiles());
  const refused = writes
    .run({
      detail: null,
      inline: true,
      kind: plainWrite,
      label: "Change",
      method: "PATCH",
      presentation: "indicator",
      write: attemptOf(patch, () => Promise.reject(verdict)),
    })
    .catch((error: unknown) => error);
  await settle();
  expect(await refused).toBe(verdict);
  expect(writes.rows()).toEqual([]);
  expect(unload.asks()).toBe(false);
});

const fieldWrite = defineWriteKind<{ readonly field: string }>({
  kept: (value): value is { readonly field: string } =>
    typeof value === "object" && value !== null && typeof Reflect.get(value, "field") === "string",
  name: "test-field",
  outdates: (carrier, earlier) => carrier.detail.field === earlier.detail.field,
});

test("a newer landed write of the same field carries an earlier stopped write out of storage, and leaving stops asking for it", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const unload = new UnloadTarget();
    const writes = new Writes(signedIn(), tab.page(unload), memoryFiles());
    const press = (answer: () => Promise<unknown>) =>
      writes.run({
        detail: { field: "title" },
        inline: true,
        kind: fieldWrite,
        label: "Title",
        method: "PATCH",
        presentation: "indicator",
        write: attemptOf(patch, answer),
      });
    const answer = Promise.withResolvers<never>();
    const first = press(() => answer.promise).catch(() => {});
    await settle();
    await tick(SEND_DEADLINE_MS);
    const [late] = writes.rows();
    expect(writes.stop(late?.id ?? 0)).toBe(true);
    answer.reject(dropped());
    await first;
    const key = late?.key ?? "";
    expect(tab.kept(key)).toMatchObject({ state: stopped });
    expect(unload.asks()).toBe(true);

    await press(async () => ({}));
    expect(tab.kept(key)).toBeUndefined();
    expect(unload.asks()).toBe(false);
    const reloaded = new Writes(signedIn(), tab.page(), memoryFiles());
    reloaded.resume("alice");
    await settle();
    expect([reloaded.rows(), reloaded.unreadable()]).toEqual([[], []]);
    writes.retry(row(writes)?.id ?? 0);
    expect(writes.rows()).toEqual([]);
  });
});

test("an entry that does not parse stays in storage and shows with Discard", () => {
  const { tab, writes } = storeOf();
  const key = keyMinted(Date.now());
  tab.storage.setItem(slot(key), "{ not json");
  const send = spyOn(api, "send");
  try {
    writes.resume("alice");
    expect(tab.storage.getItem(slot(key))).toBe("{ not json");
    expect(writes.unreadable()).toMatchObject([{ key, label: undefined, login: undefined }]);
    expect(writes.discardUnreadable(unreadId(writes, key))).toBe(true);
    expect(tab.storage.getItem(slot(key))).toBeNull();
    expect(send).not.toHaveBeenCalled();
  } finally {
    send.mockRestore();
  }
});

/** Puts an upload of `old.bin` under `key` into `files` as a page did more than
 *  `IDEMPOTENCY_KEY_TTL_MS` ago, old enough for earlier builds to sweep. */
async function keepAged(files: KeptFiles, key: string): Promise<void> {
  const clock = spyOn(Date, "now").mockReturnValue(Date.now() - IDEMPOTENCY_KEY_TTL_MS - 1_000);
  try {
    const file = new PlatformFile([Uint8Array.of(0x6b, 0x00, 0xff)], "old.bin", {
      type: "application/octet-stream",
    });
    expect(await files.put(key, "alice", file as unknown as File)).toBe(true);
  } finally {
    clock.mockRestore();
  }
}

test("an unregistered upload with an old file keeps both until Discard (old file)", async () => {
  const files = indexedDbFiles();
  const tab = keptTab();
  const key = keyMinted(Date.now());
  try {
    await keepAged(files, key);
    keptUpload(tab, key);
    revise(tab, key, { kind: "retired-kind" });
    const writes = new Writes(signedIn(), tab.page(), files);
    writes.resume("alice");
    await files.keepOnly("alice");
    expect(tab.storage.getItem(slot(key))).not.toBeNull();
    expect((await files.get(key))?.name).toBe("old.bin");
    expect(writes.unreadable()).toMatchObject([{ key, reloadable: true }]);

    expect(writes.discardUnreadable(unreadId(writes, key))).toBe(true);
    await until(
      "the discarded upload's file to go",
      async () => (await files.get(key)) === undefined
    );
    expect(tab.storage.getItem(slot(key))).toBeNull();
  } finally {
    await files.keepOnly(undefined);
  }
});

test("a readable upload with an old file keeps its file across keepOnly and sends its bytes on Retry (old file)", async () => {
  const files = indexedDbFiles();
  const tab = keptTab();
  const key = keyMinted(Date.now());
  try {
    await keepAged(files, key);
    keptUpload(tab, key);
    revise(tab, key, { pressedAt: Date.now() - KEPT_SEND_RESUME_MS - 1_000 });
    const send = spyOn(api, "send").mockResolvedValue({} as never);
    const writes = new Writes(signedIn(), tab.page(), files);
    writes.resume("alice");
    await until("the upload to be taken up", () => writes.rows().length === 1);
    await files.keepOnly("alice");
    expect(await files.get(key)).toBeDefined();
    expect(send).not.toHaveBeenCalled();

    writes.retry(row(writes)?.id ?? 0);
    await until("the Retry to be sent", () => send.mock.calls.length === 1);
    expect(send.mock.calls[0]?.[1].key).toBe(key);
    expect([...new Uint8Array(await uploadedBy(send).arrayBuffer())]).toEqual([0x6b, 0x00, 0xff]);
  } finally {
    await files.keepOnly(undefined);
  }
});

test("a second tab of the same login sweeps no old file that the first tab's kept write names (old file)", async () => {
  const files = indexedDbFiles();
  const first = keptTab();
  const key = keyMinted(Date.now());
  try {
    await keepAged(files, key);
    keptUpload(first, key);
    revise(first, key, { pressedAt: Date.now() - KEPT_SEND_RESUME_MS - 1_000 });
    const second = new Writes(signedIn(), keptTab().page(), files);
    second.resume("alice");
    await files.keepOnly("alice");
    expect(await files.get(key)).toBeDefined();

    const writes = new Writes(signedIn(), first.page(), files);
    writes.resume("alice");
    await until("the first tab's upload to be taken up", () => writes.rows().length === 1);
    expect(writes.rows()).toMatchObject([{ key, status: "refused" }]);
  } finally {
    await files.keepOnly(undefined);
  }
});

/** A quiet read mark pressed in `writes` whose attempts go through `attempt`, under `key` where
 *  one is named. */
function quietMark(
  writes: Writes,
  attempt: (bounds: WriteBounds) => Promise<unknown>,
  key?: string
) {
  return writes.run({
    detail: null,
    key,
    kind: plainWrite,
    label: "Read mark",
    method: "PATCH",
    presentation: "quiet",
    write: (bounds) => {
      bounds.sent?.(patch);
      return attempt(bounds);
    },
  });
}

test("an old quiet write resumes and sends once under its key", async () => {
  const tab = keptTab();
  const key = keyMinted(Date.now());
  keptEntry(tab, key, { status: "sending" });
  revise(tab, key, {
    presentation: "quiet",
    pressedAt: Date.now() - KEPT_SEND_RESUME_MS - 60_000,
  });
  const send = spyOn(api, "send").mockResolvedValue({} as never);
  const writes = new Writes(signedIn(), tab.page(), memoryFiles());
  writes.resume("alice");
  await settle();
  expect(send).toHaveBeenCalledTimes(1);
  expect(send.mock.calls[0]?.[1].key).toBe(key);
  expect(writes.rows()).toEqual([]);
  expect(tab.kept(key)).toBeUndefined();
});

test("an old quiet write in the page past IDEMPOTENCY_KEY_TTL_MS goes on under a new key and lands once", async () => {
  await onFakeClock(async () => {
    const { tab, writes } = storeOf();
    // A key that Dispatch forgets five seconds after the press.
    const old = keyMinted(Date.now() - IDEMPOTENCY_KEY_TTL_MS + 5_000);
    const keys: string[] = [];
    const second = Promise.withResolvers<unknown>();
    const landed = quietMark(
      writes,
      (bounds) => {
        keys.push(bounds.key);
        return bounds.key === old ? Promise.reject(dropped()) : second.promise;
      },
      old
    );
    await settle();
    expect(tab.kept(old)).toMatchObject({ presentation: "quiet" });

    await tick(10_000);
    const next = keys.at(-1) ?? "";
    expect(next).not.toBe(old);
    expect(tab.kept(old)).toBeUndefined();
    expect(tab.kept(next)).toMatchObject({ presentation: "quiet" });
    expect(writes.rows()).toMatchObject([{ key: next }]);

    second.resolve({ read: true });
    expect(await landed).toEqual({ read: true });
    expect(writes.rows()).toEqual([]);
    expect(tab.kept(next)).toBeUndefined();
    const send = spyOn(api, "send").mockResolvedValue({} as never);
    storeOf(tab).writes.resume("alice");
    await settle();
    expect(send).not.toHaveBeenCalled();
  });
});

test("an old quiet write whose move to a new key cannot be saved keeps its old record, and a reload before the answer takes it up", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const unload = new UnloadTarget();
    const writes = new Writes(signedIn(), tab.page(unload), memoryFiles());
    const old = keyMinted(Date.now() - IDEMPOTENCY_KEY_TTL_MS + 5_000);
    const keys: string[] = [];
    void quietMark(
      writes,
      (bounds) => {
        keys.push(bounds.key);
        return bounds.key === old ? Promise.reject(dropped()) : noAnswer;
      },
      old
    ).catch(() => {});
    await settle();
    const before = tab.storage.getItem(slot(old));
    spyOn(tab.storage, "setItem").mockImplementation(refuseKeep);
    await tick(10_000);
    expect(keys.at(-1)).not.toBe(old);
    expect(tab.storage.getItem(slot(old))).toBe(before);
    expect(row(writes)).toMatchObject({ storageRefused: false });
    expect(unload.asks()).toBe(false);

    const send = spyOn(api, "send").mockReturnValue(noAnswer);
    new Writes(signedIn(), tab.page(), memoryFiles()).resume("alice");
    await settle();
    expect(send).toHaveBeenCalledTimes(1);
    expect(send.mock.calls[0]?.[1].key).not.toBe(old);
  });
});

test("an old quiet write resumed after IDEMPOTENCY_KEY_TTL_MS goes on under a new key and lands once", async () => {
  const tab = keptTab();
  const old = keyMinted(Date.now() - IDEMPOTENCY_KEY_TTL_MS - 1_000);
  keptEntry(tab, old, { status: "sending" });
  revise(tab, old, { carried: "PATCH", presentation: "quiet" });
  const send = spyOn(api, "send").mockResolvedValue({} as never);
  const writes = new Writes(signedIn(), tab.page(), memoryFiles());
  writes.resume("alice");
  await settle();
  expect(send).toHaveBeenCalledTimes(1);
  expect(send.mock.calls[0]?.[1].key).not.toBe(old);
  expect(writes.rows()).toEqual([]);
  expect(tab.kept(old)).toBeUndefined();
});

// A write with a subject keeps it across a reload, and no surface claims a refused write that
// ended without Dispatch's verdict (stopped or interrupted): claim takes only a conflict, so the
// shell's line shows a stopped write while the surface drawn for its subject shows it too.
test("a write with a subject keeps it across a reload, and claim refuses a stopped write", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const before = new Writes(signedIn(), tab.page(), memoryFiles());
    const answerRequest: WriteRequest = {
      body: { expected_edited_at: null, selected: ["Ship"] },
      method: "POST",
      path: "/api/v1/asks/ask-1/answer",
    };
    try {
      const hang = Promise.withResolvers<never>();
      sends.answer(answerRequest, () => hang.promise);
      void before
        .run({
          detail: null,
          kind: plainWrite,
          label: "Answer to “Ship?”",
          made: "saved",
          presentation: "indicator",
          request: answerRequest,
          subject: "answer:ask-1",
        })
        .catch(() => {});
      await settle();
      const key = before.rows()[0]?.key ?? "";
      expect(before.rows()[0]?.subject).toBe("answer:ask-1");
      expect(tab.kept(key)).toMatchObject({ subject: "answer:ask-1" });
      pressedLongAgo(tab, key);

      const after = new Writes(signedIn(), tab.page(), memoryFiles());
      after.resume("alice");
      const resumed = after.rows()[0];
      expect(resumed).toMatchObject({
        claimed: false,
        status: "refused",
        subject: "answer:ask-1",
      });
      expect(resumed?.status === "refused" && resumed.refusal).toBeInstanceOf(SendStoppedError);

      const id = resumed?.id ?? 0;
      expect(after.claim(id)).toBe(false);
      expect(after.rows()[0]).toMatchObject({ claimed: false, status: "refused" });

      // Nor is a refusal of Dispatch's that is no conflict.
      const badRequest: WriteRequest = {
        body: { status: "done" },
        method: "PATCH",
        path: "/api/v1/issues/CORE-2",
      };
      sends.answer(badRequest, () => Promise.reject(new ApiError(400, { error: "bad status" })));
      await after
        .run({
          detail: null,
          kind: plainWrite,
          label: "CORE-2 set to done",
          presentation: "indicator",
          request: badRequest,
        })
        .catch(() => {});
      const verdictRow = after.rows().find((each) => each.label === "CORE-2 set to done");
      expect(after.claim(verdictRow?.id ?? 0)).toBe(false);
    } finally {
      tab.close();
    }
  });
});

/** A write a composer shows, kept as one Pending changes shows where its record says the build
 *  before this one takes it up in no composer of its own (`keptInIndicator`), and whose kept
 *  refusal `400 NO_HEADER` its kind reads, for such a record, as one that answered only a request
 *  that build made of it (`refusalOfAnotherBuild`). */
const olderBuildWrite = defineWriteKind<{ readonly olderBuildShowsIt: boolean }>({
  kept: (value): value is { readonly olderBuildShowsIt: boolean } =>
    typeof value === "object" &&
    value !== null &&
    "olderBuildShowsIt" in value &&
    typeof value.olderBuildShowsIt === "boolean",
  keptInIndicator: ({ olderBuildShowsIt }) => olderBuildShowsIt,
  name: "test-older-build",
  refusalOfAnotherBuild: ({ olderBuildShowsIt }, refusal) =>
    olderBuildShowsIt && refusal.kind === "api" && refusal.code === "NO_HEADER",
});

// A composer's write whose record its kind keeps for the Pending changes of a build before this
// one (`keptInIndicator`) is kept as a write Pending changes shows, while here it shows in its
// composer, at its press and once a take-up has given it back to its composer by the same test of
// its record. A write its kind does not keep so is kept where it shows, and a record kept as one
// Pending changes shows that its kind does not keep so is taken up where it was kept.
test("a composer's write its kind keeps for an older build's Pending changes is kept so, and a take-up gives it back to its composer", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const send = spyOn(api, "send").mockReturnValue(Promise.withResolvers<never>().promise);
    try {
      const before = new Writes(signedIn(), tab.page(), memoryFiles());
      for (const olderBuildShowsIt of [true, false]) {
        void before
          .run({
            detail: { olderBuildShowsIt },
            kind: olderBuildWrite,
            label: olderBuildShowsIt ? "kept for the older build" : "kept where it shows",
            presentation: "composer",
            request: put,
          })
          .catch(() => {});
      }
      await settle();
      const pressed = before.rows();
      const kept = pressed.map((write) => tab.kept(write.key));
      keptEntry(tab, "kept-in-the-indicator", { status: "sending" }, put, {
        detail: { olderBuildShowsIt: false },
        kind: olderBuildWrite.name,
      });
      const after = new Writes(signedIn(), tab.page(), memoryFiles());
      after.resume("alice");
      await settle();
      expect({
        kept,
        pressed: pressed.map((write) => write.presentation),
        takenUp: Object.fromEntries(after.rows().map((write) => [write.label, write.presentation])),
      }).toEqual({
        kept: [
          expect.objectContaining({ presentation: "indicator" }),
          expect.objectContaining({ presentation: "composer" }),
        ],
        pressed: ["composer", "composer"],
        takenUp: {
          // `keptEntry` labels its write so.
          "CORE-1 set to done": "indicator",
          "kept for the older build": "composer",
          "kept where it shows": "composer",
        },
      });
    } finally {
      send.mockRestore();
      tab.close();
    }
  });
});

// A kept refusal its kind reads as one that answered only a request a build before this one made
// of the write (`refusalOfAnotherBuild`) is no verdict on it: a take-up makes the write again on
// its own while its last press is within `KEPT_SEND_RESUME_MS`, as it makes one still out, and
// past that brings it back as any write a reload interrupted after its request went out - not
// confirmed, for a Retry that makes it again - never as that refusal. The same refusal kept for a
// record its kind does not read so stands as it was kept.
test("a kept refusal its kind reads as one only of an older build's request is taken up as still out, and as interrupted past the window", async () => {
  await onFakeClock(async () => {
    const send = spyOn(api, "send").mockReturnValue(Promise.withResolvers<never>().promise);
    const refused: KeptState = {
      refusal: { code: "NO_HEADER", kind: "api", message: "a header is required", status: 400 },
      status: "refused",
    };
    const tabs: KeptTab[] = [];
    try {
      const taken: Record<string, unknown> = {};
      for (const [key, olderBuildShowsIt, longAgo] of [
        ["within-the-window", true, false],
        ["past-the-window", true, true],
        ["not-read-so", false, false],
      ] as const) {
        const tab = keptTab();
        tabs.push(tab);
        keptEntry(tab, key, refused, put, {
          detail: { olderBuildShowsIt },
          kind: olderBuildWrite.name,
        });
        if (longAgo) pressedLongAgo(tab, key);
        const atTakeUp = send.mock.calls.length;
        const writes = new Writes(signedIn(), tab.page(), memoryFiles());
        writes.resume("alice");
        await settle();
        const write = row(writes);
        const refusal = write?.status === "refused" ? write.refusal : undefined;
        const sent = send.mock.calls.slice(atTakeUp).map(([made]) => made);
        if (refusal !== undefined && write !== undefined) {
          writes.retry(write.id);
          await settle();
        }
        taken[key] = {
          refusal:
            refusal instanceof ApiError
              ? refusal.code
              : refusal instanceof SendStoppedError
                ? "not confirmed"
                : refusal,
          retried: send.mock.calls.slice(atTakeUp + sent.length).map(([made]) => made),
          sent,
          status: write?.status,
        };
      }
      expect(taken).toEqual({
        "not-read-so": { refusal: "NO_HEADER", retried: [put], sent: [], status: "refused" },
        "past-the-window": {
          refusal: "not confirmed",
          retried: [put],
          sent: [],
          status: "refused",
        },
        "within-the-window": { refusal: undefined, retried: [], sent: [put], status: "sending" },
      });
    } finally {
      send.mockRestore();
      for (const tab of tabs) tab.close();
    }
  });
});
