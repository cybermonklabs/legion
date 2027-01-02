import { afterEach, beforeEach, expect, jest, spyOn, test } from "bun:test";
import {
  DISPATCH_LOGIN_CHANGED,
  IDEMPOTENCY_KEY_TTL_MS,
} from "@legion/contracts/dispatch-api-constants";
import { DISPATCH_MESSAGE_SOURCE_HEADER } from "@legion/contracts/dispatch-api-limits";
import { QueryClient, QueryObserver } from "@tanstack/react-query";

import { onFakeClock, settle } from "../../__tests__/fake-clock";
import {
  type KeptTab,
  keptTab,
  keyMinted,
  type MemoryFiles,
  MemoryReplayLedger,
  memoryFiles,
  pressedLongAgo,
  UnloadTarget,
} from "../../__tests__/kept-sends-harness";
import { answerSends, type SendAnswers } from "../../__tests__/send-answers";
import {
  ApiError,
  api,
  NetworkError,
  RequestTimeoutError,
  type WriteBounds,
  type WriteRequest,
} from "../../api/client";
import { reachable, routeOf, unreachable } from "../../api/reachability";
import { captureUploadBase, uploadFile } from "../artifacts/ArtifactUpload";
import { unsubscribeWrite } from "../issue/unsubscribe-write";
import { threadMessageWrite } from "../threads/thread-message-write";
import {
  DiscardRefusedError,
  EarlierTryKeptError,
  KEYED_SEND_ATTEMPT_MS,
  notSentRowNote,
  OneRequestPerWriteError,
  refusedByDispatch,
  SEND_DEADLINE_MS,
  SendAnewError,
  SendExpiredError,
  SendInterruptedError,
  SendStoppedError,
  WriteBoundError,
  WriteDiscardedError,
} from "./keyed-write";
import type { WritePick } from "./write-groups";
import "./kinds";
import { indexedDbReplayLedger } from "./replay-ledger";
import { KEPT_SEND_RESUME_MS, type KeptState, type KeptWrite, WriteStorage } from "./write-storage";
import { defineWriteKind, lastMadeOf, plainWrite, type Write, Writes } from "./write-store";

function signedIn(login = "alice"): QueryClient {
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login });
  return client;
}

async function tick(ms: number): Promise<void> {
  for (let left = ms; left > 0; left -= 100) {
    jest.advanceTimersByTime(Math.min(100, left));
    await settle();
  }
}

const dropped = (path = "/api/v1/issues/CORE-1") =>
  new NetworkError(path, new TypeError("Failed to fetch"));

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

const put: WriteRequest = {
  body: { dismissed: [], seq: 2 },
  method: "PUT",
  path: "/api/v1/me/state/CORE-1",
};

const replayClockOrigin = performance.timeOrigin;

function resentToNothing(
  writes: Writes,
  request: WriteRequest,
  code: string,
  kind: typeof plainWrite | typeof unsubscribeWrite.kind = plainWrite
): Promise<unknown> {
  let attempts = 0;
  return writes.run({
    detail: null,
    kind,
    label: "Removed",
    presentation: "indicator",
    request,
    write: attemptOf(request, () => {
      attempts += 1;
      return Promise.reject(
        attempts === 1 ? dropped() : new ApiError(404, { code, error: "not there" })
      );
    }),
  });
}

let sends: SendAnswers;
beforeEach(() => {
  sends = answerSends();
});
afterEach(() => sends.restore());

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

function uploadOf(file: File): WriteRequest {
  const body = new FormData();
  body.set("name", file.name);
  body.set("file", file);
  return { body, method: "POST", path: "/api/v1/issues/CORE-1/artifacts" };
}

function uploadWrite(
  writes: Writes,
  file: File,
  answer: () => Promise<unknown>,
  replacement?: { key: string; takesPlaceOf: number }
): Promise<unknown> {
  return writes.run({
    detail: null,
    file,
    kind: plainWrite,
    label: `Upload of ${file.name}`,
    method: "POST",
    presentation: "indicator",
    ...replacement,
    write: attemptOf(uploadOf(file), answer),
  });
}

function heldFiles(): MemoryFiles & {
  pending: () => string[];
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
const verdict = new ApiError(409, {
  code: "STATUS_REFUSED",
  error: "the status cannot change now",
});

function storeOf(tab = keptTab(), login = "alice", files = memoryFiles()) {
  return {
    client: signedIn(login),
    files,
    tab,
    writes: new Writes(signedIn(login), tab.page(), files),
  };
}

const row = (writes: Writes, index = 0): Write | undefined => writes.rows()[index];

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
      replaySince: replayClockOrigin + performance.now(),
      request,
      sent: true,
      state,
      target: null,
      version: 1,
    })
  );
}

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

const buildRetired: KeptState = {
  status: "refused",
  refusal: { code: "BUILD_RETIRED", kind: "api", message: "Reload this page", status: 410 },
};

test.each([
  { title: "an interrupted legacy Send", state: { status: "sending" } as const },
  { title: "a marked Send that read 410", issueComposer: true as const, state: buildRetired },
])("recovery drops both automatic Search offer shapes and resends $title", async (scenario) => {
  const { issueComposer, state } = scenario;
  const tab = keptTab();
  const kept = tab.page();
  const pressedAt = Date.now();
  const key = keyMinted(pressedAt);
  const deliberateKey = keyMinted(pressedAt - 1);
  const intakeKey = keyMinted(pressedAt - 2);
  const message = {
    body: { body: "Same message", delivery: "aside", target: "session:controller" },
    method: "POST",
    path: "/api/v1/issues/CORE-1/messages",
  } as const;
  const saved: KeptWrite = {
    carried: "POST",
    detail: null,
    issue: "CORE-1",
    key,
    keyed: true,
    kind: "write",
    label: "The first message on CORE-1",
    login: "alice",
    made: "saved",
    presentation: "indicator",
    pressedAt: Date.now(),
    request: message,
    sent: true,
    state: { status: "sending" },
    target: null,
  };
  kept.keep(saved);
  kept.keep({
    ...saved,
    key: intakeKey,
    replaySince: replayClockOrigin + performance.now(),
    request: {
      method: "POST",
      path: "/api/v2/issues/CORE-1/search-intake",
      body: { body: "Same message", session: "controller" },
    },
  });
  kept.keep({
    ...saved,
    detail: { body: "Same message", issueKey: "CORE-1" },
    key: deliberateKey,
    kind: "threads-message",
    label: "New thread",
    replaySince: replayClockOrigin + performance.now(),
    request: issueComposer === true ? { ...message, issueComposer } : message,
    state,
  });
  const sent = recordedKeys(posted);
  try {
    const reloaded = new Writes(signedIn(), tab.page(), memoryFiles());
    reloaded.resume("alice");
    await settle();
    expect(sent.keys).toEqual([deliberateKey]);
    expect(sent.sources).toEqual([issueComposer ? "issue-composer" : null]);
    expect(tab.kept(key)).toBeUndefined();
    expect(tab.kept(intakeKey)).toBeUndefined();
    expect(reloaded.rows()).toEqual([]);
  } finally {
    sent.restore();
    tab.close();
  }
});

test.each([
  { name: "a readable request", readFails: false, legacy: false },
  { name: "an unreadable request with an owned permit", readFails: true, legacy: false },
  { name: "an unreadable request with a timestamp-only permit", readFails: true, legacy: true },
])("another tab's sign-out disarms $name", async ({ readFails, legacy }) => {
  const tab = keptTab();
  const kept = tab.page();
  const row = (login: string, key: string): KeptWrite => ({
    carried: "POST",
    detail: null,
    issue: "CORE-1",
    key,
    keyed: true,
    kind: "write",
    label: "“Exact Search words” to the agent on CORE-1",
    login,
    made: "sent",
    presentation: "indicator",
    pressedAt: Date.now(),
    replaySince: replayClockOrigin + performance.now(),
    request: {
      method: "POST",
      path: "/api/v1/agents/planner/messages",
      body: { body: "CORE-1: Exact Search words", delivery: "aside" },
    },
    sent: true,
    state: { status: "sending" },
    target: null,
  });
  const pressedAt = Date.now();
  const alice = keyMinted(pressedAt);
  const bob = keyMinted(pressedAt - 1);
  const options = { keepRefusedLabel: false, separateReplay: true };
  const sent = recordedKeys(posted);
  try {
    const original = row("alice", alice);
    expect(kept.keep(original, options)).toBe(true);
    if (legacy)
      tab.storage.setItem(`dispatch.write-replay:${alice}`, JSON.stringify(original.replaySince));
    expect(kept.keep(row("bob", bob), options)).toBe(true);
    expect(tab.storage.getItem(`dispatch.write-replay:${alice}`)).not.toBeNull();
    const writes = new Writes(signedIn(), kept, memoryFiles());
    const get = tab.storage.getItem;
    let failed = false;
    const read = spyOn(tab.storage, "getItem").mockImplementation((name) => {
      if (readFails && !failed && name === `dispatch.write:${alice}`) {
        failed = true;
        throw new DOMException("Cannot read the signed-out row", "UnknownError");
      }
      return get(name);
    });
    try {
      writes.dropLogin("alice");
    } finally {
      read.mockRestore();
    }
    expect(failed).toBe(readFails);
    if (!legacy) expect(tab.kept(alice)).toBeUndefined();
    expect(tab.kept(bob)).toMatchObject({ login: "bob" });
    expect(tab.storage.getItem(`dispatch.write-replay:${bob}`)).not.toBeNull();
    const signedOutPermit = tab.storage.getItem(`dispatch.write-replay:${alice}`);
    new Writes(signedIn(), tab.page(), memoryFiles()).resume("alice");
    await settle();
    expect(sent.keys).toEqual([]);
    expect(signedOutPermit).toBeNull();
  } finally {
    sent.restore();
    tab.close();
  }
});

test("a composer Send that reads the retirement refusal stays saved for reload under its own key", async () => {
  const tab = keptTab();
  const key = keyMinted(Date.now());
  let retired = true;
  const sent = recordedKeys(() =>
    retired
      ? Promise.resolve(
          Response.json({ code: "BUILD_RETIRED", error: "Reload this page" }, { status: 410 })
        )
      : posted()
  );
  try {
    const before = new Writes(signedIn(), tab.page(), memoryFiles());
    await expect(
      before.run({
        detail: { body: "Keep my Send", issueKey: "CORE-1" },
        inline: true,
        key,
        kind: threadMessageWrite,
        label: "New thread",
        method: "POST",
        presentation: "indicator",
        write: (bounds) => api.createMessage("CORE-1", { body: "Keep my Send" }, bounds),
      })
    ).rejects.toMatchObject({ code: "BUILD_RETIRED", status: 410 });
    expect(tab.kept(key)).toMatchObject({
      request: { issueComposer: true },
      state: buildRetired,
    });
    retired = false;
    const after = new Writes(signedIn(), tab.page(), memoryFiles());
    after.resume("alice");
    await settle();
    expect(sent.keys).toEqual([key, key]);
    expect(sent.sources).toEqual(["issue-composer", "issue-composer"]);
    expect(tab.kept(key)).toBeUndefined();
  } finally {
    sent.restore();
    tab.close();
  }
});

test("an inline content write keeps the original wire request when it reads a retirement refusal", async () => {
  const { tab, writes } = storeOf();
  const request: WriteRequest = {
    body: { body: "Keep this text through reload" },
    method: "POST",
    path: "/api/v1/agents/session-one/messages",
  };
  const refusal = new ApiError(410, { code: "BUILD_RETIRED", error: "Reload this page" });
  sends.answer(request, () => Promise.reject(refusal));
  try {
    await expect(
      writes.run({
        detail: null,
        inline: true,
        kind: plainWrite,
        label: "Agent message",
        presentation: "indicator",
        request,
      })
    ).rejects.toBe(refusal);
    expect(tab.page().load("alice")).toMatchObject([{ request, state: buildRetired }]);
  } finally {
    tab.close();
  }
});

test.each([false, true])(
  "protected refusal commits only with a durable draft (saved: %s)",
  async (saved) => {
    const { tab, writes } = storeOf();
    const key = keyMinted(Date.now());
    const refusal = new ApiError(422, { code: "MESSAGE_REFUSED", error: "Send refused" });
    const request: WriteRequest = {
      method: "POST",
      path: "/api/v1/agents/session-one/messages",
      body: { body: "The request owns the only copy" },
    };
    const copies: unknown[] = [];
    try {
      await expect(
        writes.run({
          detail: null,
          inline: true,
          key,
          kind: plainWrite,
          label: "Agent message",
          method: "POST",
          presentation: "indicator",
          recovery: {
            onRequestKept: () => copies.push(tab.page().load("alice")[0]?.request),
            keepRefusedDraft: () => saved,
          },
          write: async (bounds) => {
            expect(tab.page().load("alice")[0]?.request).toBeNull();
            expect(copies).toEqual([]);
            bounds.sent?.(request);
            throw refusal;
          },
        })
      ).rejects.toBe(refusal);
      if (saved) {
        expect(tab.kept(key)).toBeUndefined();
      } else {
        expect(tab.kept(key)).toMatchObject({ request, state: { status: "refused" } });
      }
      expect(copies).toEqual([request]);
    } finally {
      tab.close();
    }
  }
);

test("a protected refusal cannot trade an unconfirmed request for a new draft", async () => {
  const { tab, writes } = storeOf();
  const refusal = new SendStoppedError();
  const request: WriteRequest = {
    method: "POST",
    path: "/api/v1/agents/session-one/messages",
    body: { body: "Check the first attempt under the original key" },
  };
  let offered = false;
  sends.answer(request, () => Promise.reject(refusal));
  try {
    await expect(
      writes.run({
        detail: null,
        inline: true,
        kind: plainWrite,
        label: "Agent message",
        presentation: "indicator",
        recovery: {
          keepRefusedDraft: () => {
            offered = true;
            return true;
          },
        },
        request,
      })
    ).rejects.toBe(refusal);
    expect(tab.page().load("alice")).toMatchObject([{ request, state: { status: "refused" } }]);
    expect(offered).toBe(false);
  } finally {
    tab.close();
  }
});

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

test.each([
  ["/api/v1/issues/CORE-1", "CORE-1"],
  ["/api/v2/issues/CORE-1/subscribers/planner", "CORE-1"],
  ["/api/v2/artifacts/artifact-1/subscribers/planner", undefined],
])("a write to %s is a write of the issue %s", async (path, issue) => {
  const { writes } = storeOf();
  const answer = Promise.withResolvers<unknown>();
  const saved = writes.run({
    detail: null,
    kind: plainWrite,
    label: "Planner",
    presentation: "indicator",
    request: { method: "DELETE", path },
    write: () => answer.promise,
  });
  expect(row(writes)?.issue).toBe(issue);
  answer.resolve({});
  await saved;
});

test("a write of an issue tells that issue's listeners as it goes out and settles", async () => {
  await onFakeClock(async () => {
    const { writes } = storeOf();
    const told: string[] = [];
    const stop = writes.onIssueWrite("CORE-1", (phase, write) => {
      told.push(`${write.label}: ${phase}`);
    });
    const elsewhere: string[] = [];
    const stopOther = writes.onIssueWrite("CORE-2", (phase) => elsewhere.push(phase));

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

test("a write survives a reload and resumes once, PUT included, and an old one comes back refused", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const send = spyOn(api, "send").mockResolvedValue({ key: "CORE-1" } as never);
    const put: WriteRequest = {
      body: { restricted: true },
      method: "PUT",
      path: "/api/v2/projects/CORE/access",
    };
    const before = new Writes(signedIn(), tab.page(), memoryFiles());
    try {
      const hang = () => Promise.withResolvers<never>().promise;
      void statusWrite(before, hang).catch(() => {});
      void before
        .run({
          detail: null,
          kind: plainWrite,
          label: "CORE restricted to its members",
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

const reply: WriteRequest = {
  body: { body: "Ship it on Friday" },
  method: "POST",
  path: "/api/v1/asks/ask-1/comments",
};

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

function recordedKeys(answer: () => Promise<Response>): {
  readonly keys: (string | null)[];
  readonly sources: (string | null)[];
  readonly restore: () => void;
} {
  const keys: (string | null)[] = [];
  const sources: (string | null)[] = [];
  const fetched = spyOn(globalThis, "fetch").mockImplementation((async (
    _input: RequestInfo | URL,
    init?: RequestInit
  ) => {
    const headers = new Headers(init?.headers);
    keys.push(headers.get("Idempotency-Key"));
    sources.push(headers.get(DISPATCH_MESSAGE_SOURCE_HEADER));
    return answer();
  }) as typeof fetch);
  return { keys, sources, restore: () => fetched.mockRestore() };
}

const posted = () =>
  Promise.resolve(
    new Response("{}", { headers: { "Content-Type": "application/json" }, status: 201 })
  );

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

const composedHeldWrite = defineWriteKind<null>({
  kept: (value): value is null => value === null,
  name: "test-composed-held",
  resume: () => (bounds) => {
    bounds.sent?.(patch);
    return Promise.withResolvers<never>().promise;
  },
});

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

test.each(["sign-out here", "sign-out elsewhere", "sign-in as someone else"] as const)(
  "%s while a reload still reads a saved upload's file sends nothing, shows nothing and forgets the saved upload and its file",
  async (operation) => {
    await onFakeClock(async () => {
      const tab = keptTab();
      const files = memoryFiles();
      const send = spyOn(api, "send").mockReturnValue(Promise.withResolvers<never>().promise);
      const before = new Writes(signedIn(), tab.page(), files);
      void uploadWrite(before, spec, () => Promise.withResolvers<never>().promise).catch(() => {});
      await settle();
      const key = row(before)?.key ?? "";
      const reload = copyOf(tab);
      try {
        expect(reload.kept(key)).toMatchObject({ request: { method: "POST" } });
        const read = Promise.withResolvers<File | undefined>();
        const writes = new Writes(signedIn(), reload.page(), { ...files, get: () => read.promise });
        writes.resume("alice");
        await settle();
        if (operation === "sign-out here") writes.signedOut("alice");
        else if (operation === "sign-out elsewhere") writes.dropLogin("alice");
        else writes.signedIn("bob");
        const sends = send.mock.calls.length;
        read.resolve(spec);
        await settle();
        expect(send.mock.calls.length, `no POST after ${operation}`).toBe(sends);
        expect(writes.rows(), `no row after ${operation}`).toEqual([]);
        expect(reload.kept(key), "the saved upload is forgotten").toBeUndefined();
        expect(files.rows.has(key), "its file is forgotten").toBe(false);
        writes.clear();
      } finally {
        send.mockRestore();
        before.clear();
        reload.close();
        tab.close();
      }
    });
  }
);

test("a reload whose read of a saved upload's file fails gives up the upload's place, so a newer press on its line goes on", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const files = memoryFiles();
    const sent: unknown[] = [];
    const send = spyOn(api, "send").mockImplementation((request, bounds) => {
      sent.push(request.method);
      bounds.sent?.(request);
      return Promise.withResolvers<never>().promise as never;
    });
    const before = new Writes(signedIn(), tab.page(), files);
    void before
      .run({
        detail: null,
        file: spec,
        kind: plainWrite,
        label: "Upload of spec.md",
        presentation: "indicator",
        request: uploadOf(spec),
        target: "issue:CORE-1",
      })
      .catch(() => {});
    await settle();
    const reload = copyOf(tab);
    try {
      expect(sent).toEqual(["POST"]);
      const writes = new Writes(signedIn(), reload.page(), {
        ...files,
        get: () => Promise.reject(new Error("the file cannot be read")),
      });
      writes.resume("alice");
      void writes
        .run({
          detail: null,
          kind: plainWrite,
          label: "CORE-1 set to done",
          presentation: "indicator",
          request: patch,
          target: "issue:CORE-1",
        })
        .catch(() => {});
      await settle();
      expect(sent, "the newer press goes on").toEqual(["POST", "PATCH"]);
      writes.clear();
    } finally {
      send.mockRestore();
      before.clear();
      reload.close();
      tab.close();
    }
  });
});

test.each([
  "a quiet write the replay ledger refuses",
  "an upload whose saved file is gone",
] as const)(
  "a newer press on an issue waits while a reload decides a saved write, and goes on when the reload drops %s",
  async (dropped) => {
    await onFakeClock(async () => {
      const tab = keptTab();
      const files = memoryFiles();
      const sent: { key: string; method: string }[] = [];
      const send = spyOn(api, "send").mockImplementation((request, bounds) => {
        sent.push({ key: bounds.key, method: request.method });
        bounds.sent?.(request);
        return Promise.withResolvers<never>().promise as never;
      });
      const upload = dropped === "an upload whose saved file is gone";
      const before = new Writes(signedIn(), tab.page(), files);
      void before
        .run(
          upload
            ? {
                detail: null,
                file: spec,
                kind: plainWrite,
                label: "Upload of spec.md",
                presentation: "indicator",
                request: uploadOf(spec),
                target: "issue:CORE-1",
              }
            : {
                detail: null,
                kind: plainWrite,
                label: "CORE-1 set to backlog",
                presentation: "quiet",
                request: { ...patch, body: { status: "backlog" } },
                target: "issue:CORE-1",
              }
        )
        .catch(() => {});
      await settle();
      const reload = copyOf(tab);
      const answers: (() => void)[] = [];
      const held = <T>(answer: T) => {
        const { promise, resolve } = Promise.withResolvers<T>();
        answers.push(() => resolve(answer));
        return promise;
      };
      const mayReplay = reload.ledger.mayReplay;
      if (!upload) reload.ledger.mayReplay = () => held(false);
      try {
        const key = sent[0]?.key ?? "";
        expect(sent.map((request) => request.method)).toEqual([upload ? "POST" : "PATCH"]);
        const writes = new Writes(
          signedIn(),
          reload.page(),
          upload ? { ...files, get: () => held(undefined) } : files
        );
        writes.resume("alice");
        await settle();
        void writes
          .run({
            detail: null,
            kind: plainWrite,
            label: "CORE-1 set to done",
            presentation: "indicator",
            request: patch,
            target: "issue:CORE-1",
          })
          .catch(() => {});
        await settle();
        expect(sent, "the newer press waits").toHaveLength(1);
        expect(answers).toHaveLength(1);
        for (const answer of answers.splice(0)) answer();
        await settle();
        expect(
          sent.map((request) => request.method),
          "the newer press goes on"
        ).toEqual([upload ? "POST" : "PATCH", "PATCH"]);
        expect(reload.kept(key), "the dropped write is forgotten").toBeUndefined();
        writes.clear();
      } finally {
        reload.ledger.mayReplay = mayReplay;
        send.mockRestore();
        before.clear();
        reload.close();
        tab.close();
      }
    });
  }
);

function messageText(body: unknown): string | undefined {
  return typeof body === "object" &&
    body !== null &&
    "body" in body &&
    typeof body.body === "string"
    ? body.body
    : undefined;
}

test.each([
  { during: "another person's sign-in", steps: (writes: Writes) => writes.signedIn("bob") },
  {
    during: "another person's sign-in and a lapse",
    steps: (writes: Writes) => {
      writes.signedIn("bob");
      writes.signedIn(undefined);
    },
  },
  {
    during: "another person's sign-in and the return of its own",
    steps: (writes: Writes) => {
      writes.signedIn("bob");
      writes.signedIn("alice");
    },
  },
  { during: "this page's sign-out", steps: (writes: Writes) => writes.signedOut("alice") },
  { during: "another tab's sign-out", steps: (writes: Writes) => writes.dropLogin("alice") },
  {
    during: "a refusal that says another person is signed in",
    steps: (writes: Writes) =>
      statusWrite(writes, () =>
        Promise.reject(new ApiError(409, { code: DISPATCH_LOGIN_CHANGED, error: "bob is here" }))
      ).catch(() => undefined),
  },
])(
  "a kept upload whose file is read during $during is dropped, and its person's next sign-in does not send it",
  async ({ steps }) => {
    await onFakeClock(async () => {
      const { after, files, key, read, send, tab } = await uploadBeingRead();
      try {
        await steps(after);
        read.resolve(spec);
        await settle();
        expect(after.rows()).toEqual([]);
        expect(tab.kept(key)).toBeUndefined();
        expect(files.rows.has(key)).toBe(false);
        after.signedIn("alice");
        await settle();
        expect(send).not.toHaveBeenCalled();
      } finally {
        send.mockRestore();
        tab.close();
      }
    });
  }
);

test("a kept upload that the browser's store will not remove is not taken up once another person is signed in", async () => {
  await onFakeClock(async () => {
    const { after, files, key, read, send, tab } = await uploadBeingRead();
    try {
      tab.storage.removeItem = () => undefined;
      after.signedIn("bob");
      expect(tab.kept(key)).toBeDefined();
      read.resolve(spec);
      await settle();
      expect(after.rows()).toEqual([]);
      expect(files.rows.has(key)).toBe(false);
      expect(send).not.toHaveBeenCalled();
    } finally {
      send.mockRestore();
      tab.close();
    }
  });
});

test("a kept upload whose file is read during a lapse waits, and its person's next sign-in sends it", async () => {
  await onFakeClock(async () => {
    const { after, key, read, send, tab } = await uploadBeingRead();
    try {
      after.signedIn(undefined);
      read.resolve(spec);
      await settle();
      expect(after.rows().map((write) => [write.login, write.status])).toEqual([
        ["alice", "queued"],
      ]);
      expect(tab.kept(key)).toBeDefined();
      expect(send).not.toHaveBeenCalled();
      after.signedIn("alice");
      await settle();
      expect(send).toHaveBeenCalledTimes(1);
    } finally {
      send.mockRestore();
      tab.close();
    }
  });
});

async function uploadBeingRead() {
  const send = spyOn(api, "send").mockResolvedValue({ artifact: {}, version: {} } as never);
  const tab = keptTab();
  const files = memoryFiles();
  const read = Promise.withResolvers<File | undefined>();
  const before = new Writes(signedIn(), tab.page(), files);
  void uploadWrite(before, spec, () => Promise.withResolvers<never>().promise).catch(() => {});
  await settle();
  const key = row(before)?.key ?? "";
  expect(tab.kept(key)).toBeDefined();
  const after = new Writes(signedIn(), tab.page(), { ...files, get: () => read.promise });
  after.signedIn("alice");
  after.resume("alice");
  return { after, files, key, read, send, tab };
}

function sentDeleteCount(body: unknown): unknown {
  if (body instanceof FormData) return body.get("delete_count");
  return typeof body === "object" && body !== null && "delete_count" in body
    ? body.delete_count
    : undefined;
}

test.each([
  {
    what: "an upload",
    file: spec,
    press: async (bounds: WriteBounds) => {
      const base = await captureUploadBase({ issue: "CORE-1" }, spec);
      return uploadFile({ issue: "CORE-1" }, spec, { readBase: async () => base }, bounds);
    },
    sent: "1",
  },
  {
    what: "a rebuild of supplied markdown",
    file: undefined,
    press: async (bounds: WriteBounds) => {
      const read = await api.ownerArtifactText({ issue: "CORE-1" }, "spec.md");
      return api.rebuildArtifact(
        "artifact-1",
        { deleteCount: read.delete_count, markdown: read.markdown },
        bounds
      );
    },
    sent: 1,
  },
])(
  "a reload makes $what again at the count of deletes it was made at",
  async ({ file, press, sent }) => {
    await onFakeClock(async () => {
      const tab = keptTab();
      const files = memoryFiles();
      const text = spyOn(api, "ownerArtifactText")
        .mockResolvedValueOnce({
          delete_count: 1,
          markdown: "# Spec\n",
          token: "sha256:a",
          unsettled: false,
          version: 1,
        })
        .mockResolvedValue({
          delete_count: 2,
          markdown: "# Spec\n",
          token: "sha256:b",
          unsettled: false,
          version: 2,
        });
      const send = spyOn(api, "send").mockImplementation(((request, bounds) => {
        bounds.sent?.(request);
        return Promise.withResolvers<never>().promise;
      }) as typeof api.send);
      const before = new Writes(signedIn(), tab.page(), files);
      try {
        void before
          .run({
            detail: null,
            file,
            kind: plainWrite,
            label: "Write of spec.md",
            method: "POST",
            presentation: "indicator",
            write: (bounds): Promise<unknown> => press(bounds),
          })
          .catch(() => {});
        await settle();
        expect(send).toHaveBeenCalledTimes(1);
        expect(sentDeleteCount(send.mock.calls[0]?.[0].body)).toBe(sent);
        expect((await api.ownerArtifactText({ issue: "CORE-1" }, "spec.md")).delete_count).toBe(2);

        send.mockResolvedValue({});
        const after = new Writes(signedIn(), tab.page(), files);
        after.resume("alice");
        await settle();
        expect(send).toHaveBeenCalledTimes(2);
        expect(sentDeleteCount(send.mock.calls[1]?.[0].body)).toBe(sent);
      } finally {
        send.mockRestore();
        text.mockRestore();
        tab.close();
      }
    });
  }
);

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

      const next = files.pending()[0] ?? "";
      expect(next).not.toBe(old);
      expect(tab.kept(next)).toBeUndefined();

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

test("a retried upload whose new file is not kept retains its earlier key and file", async () => {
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

      const next = files.pending()[0] ?? "";
      await files.release(next, false);
      await settle();
      expect(row(writes)?.key).toBe(next);
      expect(attempts).toBe(2);
      expect(tab.kept(old)).toMatchObject({ key: old, request: { form: expect.any(Array) } });
      expect(tab.kept(next)).toBeUndefined();
      expect(files.rows.get(old)).toBe(once);
      expect(files.rows.has(next)).toBe(false);
    } finally {
      tab.close();
    }
  });
});

test("a row says whether the tab stores it, which is whether a reload brings it back", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const files = heldFiles();
    const before = new Writes(signedIn(), tab.page(), files);
    const send = spyOn(api, "send").mockImplementation(
      () => Promise.withResolvers<never>().promise
    );
    const setItem = tab.storage.setItem;
    tab.storage.setItem = (name, value) => {
      if (value.includes("Too large to store")) throw new Error("QuotaExceededError");
      setItem(name, value);
    };
    const out = (label: string, stored?: false) =>
      void before
        .run({
          detail: null,
          kind: plainWrite,
          label,
          presentation: "indicator",
          request: { ...patch },
          stored,
        })
        .catch(() => {});
    const stored = () =>
      before
        .rows()
        .filter((write) => write.stored)
        .map((write) => write.label);
    try {
      out("Stored");
      out("Never stored", false);
      out("Too large to store");
      for (const name of ["stored.md", "refused.md"]) {
        const file = new File(["body"], name);
        void uploadWrite(before, file, () => Promise.reject(verdict)).catch(() => {});
      }
      await settle();
      expect(before.rows()).toHaveLength(5);
      expect(stored()).toEqual(["Stored"]);

      const [first = "", second = ""] = files.pending();
      await files.release(first);
      await files.release(second, false);
      await settle();
      expect(before.rows()).toHaveLength(5);
      expect(stored()).toEqual(["Stored", "Upload of stored.md"]);

      const after = new Writes(signedIn(), tab.page(), files);
      after.resume("alice");
      await settle();
      expect(after.rows().map((write) => write.label)).toEqual(stored());
      expect(after.rows().map((write) => write.stored)).toEqual([true, true]);
    } finally {
      send.mockRestore();
      tab.close();
    }
  });
});

test("a same-key upload replacement keeps the original snapshot when the new file cannot be saved", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const files = heldFiles();
    const writes = new Writes(signedIn(), tab.page(), files);
    try {
      void uploadWrite(writes, once, () => Promise.reject(verdict)).catch(() => {});
      await settle();
      const key = row(writes)?.key ?? "";
      await files.release(key);
      await settle();
      const original = tab.kept(key);
      expect(original).toMatchObject({ state: { status: "refused" } });
      const landing = Promise.withResolvers<unknown>();
      void uploadWrite(writes, once, () => landing.promise, {
        key,
        takesPlaceOf: row(writes)?.id ?? 0,
      });
      await files.release(key, false);
      await settle();
      expect(tab.kept(key)).toEqual(original);
      expect(files.rows.get(key)).toBe(once);
      landing.resolve({});
      await settle();
      expect(tab.kept(key)).toBeUndefined();
    } finally {
      tab.close();
    }
  });
});

test("an upload whose file is stored after the session ended does not say that the tab stores it, as a new page cannot send it", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const files = heldFiles();
    const writes = new Writes(signedIn(), tab.page(), files);
    const marks = () => writes.rows().map(({ label, stored }) => ({ label, stored }));
    try {
      const file = new File(["body"], "late.md");
      void uploadWrite(writes, file, () => Promise.withResolvers<never>().promise).catch(() => {});
      await settle();
      writes.signedIn(undefined);
      const [key = ""] = files.pending();
      await files.release(key);
      await settle();
      expect(marks()).toEqual([{ label: "Upload of late.md", stored: false }]);

      const after = new Writes(signedIn(), tab.page(), files);
      after.resume("alice");
      await settle();
      expect(after.rows()).toEqual([]);
    } finally {
      tab.close();
    }
  });
});

test("a change that a later one replaced no longer says that the tab stores it", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const writes = new Writes(signedIn(), tab.page(), heldFiles());
    const numbered = defineWriteKind<number>({
      kept: (value): value is number => typeof value === "number",
      name: "numbered",
      outdates: ({ detail: later }, { detail: earlier }) => earlier < later,
    });
    const change = (detail: number, write: () => Promise<unknown>) =>
      void writes
        .run({
          detail,
          kind: numbered,
          label: `Change ${detail}`,
          request: { ...patch },
          presentation: "indicator",
          write,
        })
        .catch(() => {});
    const marks = () => writes.rows().map(({ label, stored }) => ({ label, stored }));
    try {
      change(1, () => Promise.reject(new SendStoppedError()));
      await settle();
      expect(marks()).toEqual([{ label: "Change 1", stored: true }]);
      const [key = ""] = writes.rows().map((write) => write.key);
      expect(tab.kept(key)).toBeDefined();

      change(2, () => Promise.resolve({}));
      await settle();
      expect(tab.kept(key)).toBeUndefined();
      expect(marks()).toEqual([{ label: "Change 1", stored: false }]);
    } finally {
      tab.close();
    }
  });
});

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

const draftWrite = defineWriteKind<{ readonly draft: string }>({
  kept: (value): value is { readonly draft: string } =>
    typeof value === "object" && value !== null && typeof Reflect.get(value, "draft") === "string",
  name: "test-draft",
});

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

test("two writes answered 401 at once while the sign-in check is out are each refused at their second 401", async () => {
  await onFakeClock(async () => {
    const client = signedIn("alice");
    const whoami = new QueryObserver(client, {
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
    expect(made).toEqual(["first", "second", "third"]);
    expect(writes.rows().map((write) => [write.label, write.status])).toEqual([
      ["first", "queued"],
      ["third", "sending"],
    ]);
  });
});

test("a quiet write is never shown refused and is let go after five minutes", async () => {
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

    const unconfirmed = quiet(() => Promise.reject(dropped()));
    await settle();
    const key = row(writes)?.key ?? "";
    expect(tab.kept(key)).toMatchObject({ presentation: "quiet" });
    await tick(KEPT_SEND_RESUME_MS + 1_000);
    expect(await unconfirmed).toBeInstanceOf(SendStoppedError);
    expect(writes.rows()).toEqual([]);
    expect(tab.kept(key)).toBeUndefined();
  });
});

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
    window.dispatchEvent(new Event("online"));
    await tick(1_000);
    expect(times).toHaveLength(2);
    expect(times[1]).toBeGreaterThanOrEqual(3_000);
    expect(times[1]).toBeLessThan(3_200);
  });
});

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
    expect(gaps.map((gap) => Math.round(gap / 1_000))).toEqual([1, 2, 4, 8, 16, 30, 30]);
  });
});

test.each([
  ["SOURCE_NOT_FOUND", "/api/v2/projects/CORE/architecture-sources/legion/arch"],
  ["ARTIFACT_NOT_FOUND", "/api/v1/artifacts/artifact-1"],
  ["ARTIFACT_NOT_FOUND", "/api/v2/artifacts/artifact-1"],
])(
  "a resent DELETE answered 404 %s lands where its route says so of what is gone",
  async (code, path) => {
    await onFakeClock(async () => {
      const { writes } = storeOf();
      const remove: WriteRequest = { method: "DELETE", path };
      const landed = resentToNothing(writes, remove, code);
      await tick(1_500);
      expect(await landed).toBeNull();
      expect(writes.rows()).toEqual([]);
    });
  }
);

test("a resent unsubscribe is refused by a 404, since its key would answer for a first try that landed", async () => {
  await onFakeClock(async () => {
    const { writes } = storeOf();
    const remove: WriteRequest = {
      method: "DELETE",
      path: "/api/v2/issues/CORE-1/subscribers/planner",
    };
    const refused = resentToNothing(
      writes,
      remove,
      "SUBSCRIBER_NOT_FOUND",
      unsubscribeWrite.kind
    ).catch((error: unknown) => error);
    await tick(1_500);
    const refusal = await refused;
    expect(refusal).toMatchObject({ code: "SUBSCRIBER_NOT_FOUND", status: 404 });
    expect(refusedByDispatch(refusal), "the 404 is no verdict").toBe(true);
    expect(row(writes)).toMatchObject({ status: "refused" });
  });
});

test.each([
  [
    "a person's removal",
    "PROJECT_NOT_FOUND",
    "/api/v2/projects/CORE/access/persons/bob%40example.com",
    true,
    "refused",
  ],
  ["a token's revoke", "AGENT_TOKEN_NOT_FOUND", "/api/v2/me/agent-tokens/token-1", true, "refused"],
  ["a claim's release", "ISSUE_NOT_FOUND", "/api/v1/issues/CORE-1/claim", undefined, "refused"],
  [
    "a document's deletion",
    "ARTIFACT_NOT_FOUND",
    "/api/v1/artifacts/artifact-1",
    undefined,
    "landed",
  ],
  [
    "a document's deletion",
    "ARTIFACT_NOT_FOUND",
    "/api/v2/artifacts/artifact-1",
    undefined,
    "landed",
  ],
  [
    "a source's removal",
    "SOURCE_NOT_FOUND",
    "/api/v2/projects/CORE/architecture-sources/legion/arch",
    undefined,
    "landed",
  ],
  [
    "a source's removal",
    "PROJECT_NOT_FOUND",
    "/api/v2/projects/CORE/architecture-sources/legion/arch",
    undefined,
    "refused",
  ],
])(
  "%s that an earlier page kept is judged by its route when its repeat is answered 404 %s",
  async (_change, code, path, underKey, ending) => {
    await onFakeClock(async () => {
      const notFound = new ApiError(404, { code, error: "not there" });
      const send = spyOn(api, "send").mockImplementation((request, bounds) => {
        bounds.sent?.(request);
        return Promise.reject(notFound);
      });
      const tab = keptTab();
      const key = keyMinted(Date.now());
      try {
        const request = { method: "DELETE", path, underKey } as const;
        keptEntry(tab, key, { status: "sending" }, request);
        const kept = { ...(tab.kept(key) as object), carried: "DELETE", keyed: underKey === true };
        tab.storage.setItem(`dispatch.write:${key}`, JSON.stringify(kept));
        const writes = new Writes(signedIn(), tab.page(), memoryFiles());
        writes.resume("alice");
        await settle();
        expect(send.mock.calls.map(([request]) => request.path)).toEqual([path]);
        expect(writes.rows()).toMatchObject(
          ending === "landed" ? [] : [{ refusal: notFound, status: "refused" }]
        );
      } finally {
        send.mockRestore();
        tab.close();
      }
    });
  }
);

const forbidden = (beforeKey: boolean) =>
  new ApiError(403, { code: "FORBIDDEN", error: "not yours" }, undefined, undefined, beforeKey);

test("a write stays open after a send that got no answer, until a handler refuses it under its key, and after an answer that its key is another write's", async () => {
  await onFakeClock(async () => {
    const slowDown = new ApiError(429, { code: "RATE_LIMITED", error: "slow down" });
    const keyReused = () =>
      new ApiError(422, { code: "KEY_REUSED", error: "the key names another write" });
    const cases = [
      { answers: [dropped(), forbidden(true)], unseen: "under-key" },
      { answers: [dropped(), forbidden(false)], unseen: undefined },
      { answers: [unavailable, forbidden(true)], unseen: "under-key" },
      { answers: [slowDown, forbidden(true)], unseen: undefined },
      { answers: [slowDown, dropped(), forbidden(true)], unseen: "under-key" },
      { answers: [keyReused()], unseen: "elsewhere" },
      { answers: [dropped(), keyReused()], unseen: "elsewhere" },
    ] as const;
    for (const { answers, unseen } of cases) {
      const { writes } = storeOf();
      const left = [...answers];
      const ended = statusWrite(writes, () => Promise.reject(left.shift())).catch(
        (error: unknown) => error
      );
      await tick(10_000);
      expect(left).toEqual([]);
      const refused = refusedByDispatch(await ended);
      expect(refused, JSON.stringify(answers)).toBe(unseen === undefined);
      expect(row(writes)?.unseen).toBe(unseen);
    }
  });
});

test("a write stopped after answers alone ends with the last of them, and one stopped after a lost answer ends open", async () => {
  await onFakeClock(async () => {
    const slowDown = new ApiError(429, { code: "RATE_LIMITED", error: "slow down" });
    for (const [answer, stopped] of [
      [slowDown, slowDown],
      [dropped(), expect.any(SendStoppedError)],
    ] as const) {
      const { writes } = storeOf();
      const ended = statusWrite(writes, () => Promise.reject(answer)).catch(
        (error: unknown) => error
      );
      await tick(SEND_DEADLINE_MS + 1_000);
      writes.stop(row(writes)?.id ?? 0);
      await tick(1_000);
      expect(await ended).toEqual(stopped);
      expect(row(writes)).toMatchObject({ refusal: stopped, status: "refused" });
    }
  });
});

test("a reload while a write waits after an answer leaves nothing open, and one after a lost answer leaves it open", async () => {
  await onFakeClock(async () => {
    const slowDown = new ApiError(429, { code: "RATE_LIMITED", error: "slow down" });
    for (const [answer, open] of [
      [slowDown, false],
      [dropped(), true],
    ] as const) {
      const tab = keptTab();
      const sent = recordedKeys(() =>
        Promise.resolve(
          new Response(JSON.stringify({ code: "FORBIDDEN", error: "not yours" }), {
            headers: { "Content-Type": "application/json" },
            status: 403,
          })
        )
      );
      try {
        const before = new Writes(signedIn(), tab.page(), memoryFiles());
        void statusWrite(before, () => Promise.reject(answer)).catch(() => {});
        await settle();

        const after = new Writes(signedIn(), tab.page(), memoryFiles());
        after.resume("alice");
        await settle();
        expect(sent.keys).toHaveLength(1);
        const resumed = row(after);
        const refusal = resumed?.status === "refused" ? resumed.refusal : undefined;
        expect(refusal).toMatchObject({ status: 403 });
        expect(refusedByDispatch(refusal)).toBe(!open);
      } finally {
        sent.restore();
        tab.close();
      }
    }
  });
});

test("a read that fails before a write sends anything leaves nothing open", async () => {
  await onFakeClock(async () => {
    const { writes } = storeOf();
    const answers = [dropped("/api/v1/me/state"), forbidden(true)];
    const ended = writes
      .run({
        detail: null,
        kind: plainWrite,
        label: "CORE-1 pinned",
        method: "PUT",
        presentation: "indicator",
        write: () => Promise.reject(answers.shift()),
      })
      .catch((error: unknown) => error);
    await tick(5_000);
    expect(refusedByDispatch(await ended)).toBe(true);
    expect(row(writes)?.unseen).toBeUndefined();
  });
});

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

test("a write the reader was stopping waits for Retry after reload", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const send = spyOn(api, "send").mockRejectedValue(unavailable);
    const before = new Writes(signedIn(), tab.page(), memoryFiles());
    try {
      void statusWrite(before, () => Promise.reject(unavailable)).catch(() => {});
      await tick(SEND_DEADLINE_MS + 1_000);
      expect(before.stop(row(before)?.id ?? 0)).toBe(true);
      const key = row(before)?.key ?? "";
      expect(tab.kept(key)).toMatchObject({
        state: { status: "refused", refusal: { kind: "stopped" } },
      });

      const after = new Writes(signedIn(), tab.page(), memoryFiles());
      after.resume("alice");
      await tick(30 * 60_000);
      expect(send).not.toHaveBeenCalled();
      const resumed = row(after);
      expect(resumed?.status).toBe("refused");
      expect(resumed?.status === "refused" && resumed.refusal).toBeInstanceOf(SendStoppedError);
      send.mockResolvedValueOnce({} as never);
      after.retry(resumed?.id ?? 0);
      await settle();
      expect(send).toHaveBeenCalledTimes(1);
      expect(send.mock.calls[0]?.[0]).toEqual(patch);
      expect(send.mock.calls[0]?.[1]?.key).toBe(key);
    } finally {
      send.mockRestore();
      tab.close();
    }
  });
});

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
      before.clear();
      send.mockRestore();
      tab.close();
    }
  });
});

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

test("Discard of a refused write that is not a Search Send reports failure and keeps its row when storage refuses every removal and cancellation of its saved request, and a reload sends nothing on its own", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const { writes } = storeOf(tab);
    let attempts = 0;
    void statusWrite(writes, () => {
      attempts += 1;
      return Promise.reject(forbidden(false));
    }).catch(() => {});
    await settle();
    const refused = row(writes, 0);
    const key = refused?.key ?? "";
    expect(refused).toMatchObject({ status: "refused" });
    expect(tab.kept(key)).toMatchObject({ key, state: { status: "refused" } });
    const name = `dispatch.write:${key}`;
    const remove = tab.storage.removeItem;
    const save = tab.storage.setItem;
    const deletes = spyOn(tab.storage, "removeItem").mockImplementation((item) => {
      if (item === name) throw new DOMException("Cannot delete the saved request", "UnknownError");
      remove(item);
    });
    const saves = spyOn(tab.storage, "setItem").mockImplementation((item, value) => {
      if (item === name) throw new DOMException("Storage is full", "QuotaExceededError");
      save(item, value);
    });
    const after = new Writes(signedIn(), tab.page(), memoryFiles());
    try {
      expect(writes.discard(refused?.id ?? 0)).toBe(false);
      expect(writes.rows()).toMatchObject([{ key, status: "refused" }]);
      expect(tab.kept(key)).toMatchObject({ key, state: { status: "refused" } });
      after.resume("alice");
      await settle();
      expect(attempts).toBe(1);
      expect(after.rows()).toMatchObject([{ key, status: "refused" }]);
    } finally {
      deletes.mockRestore();
      saves.mockRestore();
      writes.clear();
      after.clear();
      tab.close();
    }
  });
});

function refuseEveryWriteOf(tab: KeptTab, name: string) {
  const remove = tab.storage.removeItem;
  const save = tab.storage.setItem;
  const deletes = spyOn(tab.storage, "removeItem").mockImplementation((item) => {
    if (item === name) throw new DOMException("Cannot delete the saved request", "UnknownError");
    remove(item);
  });
  const saves = spyOn(tab.storage, "setItem").mockImplementation((item, value) => {
    if (item === name) throw new DOMException("Storage is full", "QuotaExceededError");
    save(item, value);
  });
  return {
    mockRestore: () => {
      deletes.mockRestore();
      saves.mockRestore();
    },
  };
}

function copyOf(tab: KeptTab): KeptTab {
  const copy = keptTab(tab.ledger);
  for (let index = 0; index < tab.storage.length; index += 1) {
    const name = tab.storage.key(index);
    if (name !== null) copy.storage.setItem(name, tab.storage.getItem(name) ?? "");
  }
  return copy;
}

const messagePress = {
  detail: null,
  kind: plainWrite,
  label: "Message",
  presentation: "indicator",
  request: {
    body: { body: "Sent once, whatever storage does" },
    method: "POST",
    path: "/api/v1/issues/CORE-1/messages",
  },
} as const;

async function messageOut(
  tab: KeptTab,
  answer: Promise<unknown> | ((attempt: number) => Promise<unknown>)
) {
  const writes = new Writes(signedIn(), tab.page(), memoryFiles());
  const keys: string[] = [];
  const answerOf =
    typeof answer === "function"
      ? answer
      : (attempt: number) => (attempt === 1 ? answer : Promise.withResolvers<never>().promise);
  const send = spyOn(api, "send").mockImplementation((request, bounds) => {
    keys.push(bounds.key);
    bounds.sent?.(request);
    return answerOf(keys.length) as never;
  });
  const pressed = writes.run(messagePress).catch(() => {});
  await settle();
  const key = keys[0] ?? "";
  expect(tab.kept(key)).toMatchObject({ key });
  return { key, keys, pressed, send, writes };
}

test.each([
  ["keeps", 1],
  ["refuses", 2],
] as const)(
  "a copy of the tab never resends on its own a write that landed while storage refused every removal and cancellation of its saved request, unless the replay ledger also refuses the close (%s), and then once and only under its key",
  async (ledger, sendsUnderTheKey) => {
    await onFakeClock(async () => {
      const tab = keptTab();
      const landing = Promise.withResolvers<unknown>();
      const { key, keys, pressed, send, writes } = await messageOut(tab, landing.promise);
      const refusal = refuseEveryWriteOf(tab, `dispatch.write:${key}`);
      tab.ledger.refuseCloses = ledger === "refuses";
      try {
        landing.resolve({});
        await pressed;
        await settle();
        expect(writes.rows()).toEqual([]);
        expect(tab.kept(key), "the saved request storage would not remove").toMatchObject({ key });
        refusal.mockRestore();
        const copied = copyOf(tab);
        const resumed = new Writes(signedIn(), copied.page(), memoryFiles());
        resumed.resume("alice");
        await settle();
        expect(keys).toEqual(Array.from({ length: sendsUnderTheKey }, () => key));
        expect(resumed.rows()).toMatchObject([
          { key, status: ledger === "keeps" ? "refused" : "sending" },
        ]);
        resumed.clear();
        copied.close();
      } finally {
        refusal.mockRestore();
        send.mockRestore();
        writes.clear();
        tab.close();
      }
    });
  }
);

test.each([
  ["keeps", 1],
  ["refuses", 2],
] as const)(
  "after sign-out here while storage refuses every removal and cancellation of an in-flight message's saved request, a copy signed in again within 30 seconds never sends it on its own unless the replay ledger also refuses the sign-out (%s), and then once and only under its key",
  async (ledger, sendsUnderTheKey) => {
    await onFakeClock(async () => {
      const tab = keptTab();
      const { key, keys, send, writes } = await messageOut(
        tab,
        Promise.withResolvers<never>().promise
      );
      const refusal = refuseEveryWriteOf(tab, `dispatch.write:${key}`);
      tab.ledger.refuseFences = ledger === "refuses";
      try {
        writes.signedOut("alice");
        await settle();
        expect(tab.kept(key), "the saved request storage would not remove").toMatchObject({ key });
        refusal.mockRestore();
        await tick(SEND_DEADLINE_MS - 1_000);
        const copied = copyOf(tab);
        const resumed = new Writes(signedIn(), copied.page(), memoryFiles());
        resumed.resume("alice");
        await settle();
        expect(keys).toEqual(Array.from({ length: sendsUnderTheKey }, () => key));
        expect(resumed.rows()).toMatchObject([
          { key, status: ledger === "keeps" ? "refused" : "sending" },
        ]);
        resumed.clear();
        copied.close();
      } finally {
        refusal.mockRestore();
        send.mockRestore();
        writes.clear();
        tab.close();
      }
    });
  }
);

test("a failed Discard of a waiting write, when storage refuses every removal and cancellation of its saved request, stops it, and a reload sends nothing of it on its own and keeps it as unsent", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const writes = new Writes(signedIn(), tab.page(), memoryFiles());
    const bodies: unknown[] = [];
    const send = spyOn(api, "send").mockImplementation((request, bounds) => {
      bodies.push(request.body);
      bounds.sent?.(request);
      return Promise.withResolvers<never>().promise as never;
    });
    try {
      for (const status of ["backlog", "done"]) {
        void writes
          .run({
            detail: null,
            kind: plainWrite,
            label: `CORE-1 set to ${status}`,
            presentation: "indicator",
            request: { ...patch, body: { status } },
            target: "issue:CORE-1",
          })
          .catch(() => {});
      }
      await settle();
      const waiting = row(writes, 1);
      const key = waiting?.key ?? "";
      expect(waiting).toMatchObject({ sent: false, status: "queued" });
      expect(tab.kept(key)).toMatchObject({ sent: false, state: { status: "queued" } });
      const refusal = refuseEveryWriteOf(tab, `dispatch.write:${key}`);
      try {
        expect(writes.discard(waiting?.id ?? 0)).toBe(false);
        expect(row(writes, 1)).toMatchObject({ key, status: "refused" });
        expect(tab.kept(key)).toMatchObject({ sent: false, state: { status: "queued" } });
      } finally {
        refusal.mockRestore();
      }
      const copied = copyOf(tab);
      const resumed = new Writes(signedIn(), copied.page(), memoryFiles());
      resumed.resume("alice");
      await settle();
      expect(bodies).toEqual([{ status: "backlog" }, { status: "backlog" }]);
      expect(resumed.rows().find((write) => write.key === key)).toMatchObject({
        status: "refused",
      });
      resumed.clear();
      copied.close();
    } finally {
      send.mockRestore();
      writes.clear();
      tab.close();
    }
  });
});

const TWO_HOURS = 2 * 60 * 60_000;

async function inLaggingDocument(lag: number, body: () => Promise<void> | void): Promise<void> {
  const real = performance.now.bind(performance);
  const now = spyOn(performance, "now").mockImplementation(() => real() - lag);
  try {
    await body();
  } finally {
    now.mockRestore();
  }
}

const clocks = [
  ["the same replay clock", 0],
  ["a replay clock two hours behind, as after the computer slept", TWO_HOURS],
] as const;

test.each(clocks)(
  "a closed tab reopened after a sign-out in another tab with %s sends nothing on its own when the same person signs in again, and keeps one unsent row",
  async (_clock, lag) => {
    await onFakeClock(async () => {
      const tab = keptTab();
      const { key, keys, send, writes } = await messageOut(
        tab,
        Promise.withResolvers<never>().promise
      );
      const reopened = copyOf(tab);
      const other = keptTab(tab.ledger);
      const signingOut = new Writes(signedIn(), other.page(), memoryFiles());
      try {
        await tick(2_000);
        await inLaggingDocument(lag, () => signingOut.signedOut("alice"));
        await settle();
        await tick(5_000);
        const resumed = new Writes(signedIn(), reopened.page(), memoryFiles());
        resumed.resume("alice");
        await settle();
        expect(keys, "no automatic POST after the sign-out").toEqual([key]);
        expect(resumed.rows()).toMatchObject([{ key, status: "refused" }]);
        resumed.clear();
      } finally {
        send.mockRestore();
        writes.clear();
        reopened.close();
        other.close();
        tab.close();
      }
    });
  }
);

test.each(clocks)(
  "a copy of the tab made while a message was in flight sends nothing of it on its own after it lands in the original with %s, and keeps one unsent row",
  async (_clock, lag) => {
    await onFakeClock(async () => {
      const tab = keptTab();
      const landing = Promise.withResolvers<unknown>();
      const { key, keys, pressed, send, writes } = await messageOut(tab, landing.promise);
      const copied = copyOf(tab);
      try {
        await tick(2_000);
        await inLaggingDocument(lag, async () => {
          landing.resolve({});
          await pressed;
          await settle();
        });
        expect(writes.rows()).toEqual([]);
        const resumed = new Writes(signedIn(), copied.page(), memoryFiles());
        resumed.resume("alice");
        await settle();
        expect(keys, "no automatic POST of the text that landed").toEqual([key]);
        expect(resumed.rows()).toMatchObject([{ key, status: "refused" }]);
        resumed.clear();
      } finally {
        send.mockRestore();
        writes.clear();
        copied.close();
        tab.close();
      }
    });
  }
);

async function realTurns(rounds = 25): Promise<void> {
  for (let round = 0; round < rounds; round += 1) {
    const { promise, resolve } = Promise.withResolvers<void>();
    setTimeout(resolve, 2);
    await promise;
  }
}

test.each(["a sign-out in another tab", "the landing"] as const)(
  "with the browser's replay ledger, %s in a document whose replay clock lags two hours stops a copy of the tab made while a message was in flight from sending it on its own",
  async (ending) => {
    const ledger = indexedDbReplayLedger();
    const pages: WriteStorage[] = [];
    const page = (tab: KeptTab) => {
      const made = new WriteStorage(tab.storage, new UnloadTarget(), ledger);
      pages.push(made);
      return made;
    };
    const tab = keptTab();
    const keys: string[] = [];
    const landing = Promise.withResolvers<unknown>();
    const send = spyOn(api, "send").mockImplementation((request, bounds) => {
      keys.push(bounds.key);
      bounds.sent?.(request);
      return (
        keys.length === 1 ? landing.promise : Promise.withResolvers<never>().promise
      ) as never;
    });
    try {
      const writes = new Writes(signedIn(), page(tab), memoryFiles());
      const pressed = writes.run(messagePress).catch(() => {});
      await realTurns();
      const [key] = keys;
      const copied = copyOf(tab);
      await inLaggingDocument(TWO_HOURS, async () => {
        if (ending === "the landing") {
          landing.resolve({});
          await pressed;
        } else {
          new Writes(signedIn(), page(keptTab()), memoryFiles()).signedOut("alice");
        }
        await realTurns();
      });
      const resumed = new Writes(signedIn(), page(copied), memoryFiles());
      resumed.resume("alice");
      await realTurns();
      expect(keys, "no automatic POST from the copy").toEqual([key]);
      expect(resumed.rows()).toMatchObject([{ key, status: "refused" }]);
    } finally {
      send.mockRestore();
      for (const made of pages) made.retire();
    }
  }
);

test("a closed tab reopened after a sign-out in another tab, written after the wall clock was set back an hour, sends nothing on its own when the same person signs in again", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const { key, keys, send, writes } = await messageOut(
      tab,
      Promise.withResolvers<never>().promise
    );
    const reopened = copyOf(tab);
    const other = keptTab(tab.ledger);
    const signingOut = new Writes(signedIn(), other.page(), memoryFiles());
    await tick(2_000);
    const wall = Date.now.bind(Date);
    const setBack = spyOn(Date, "now").mockImplementation(() => wall() - 60 * 60_000);
    try {
      signingOut.signedOut("alice");
      await settle();
      const resumed = new Writes(signedIn(), reopened.page(), memoryFiles());
      resumed.resume("alice");
      await settle();
      expect(keys, "no automatic POST after the sign-out").toEqual([key]);
      expect(resumed.rows()).toMatchObject([{ key, status: "refused" }]);
      resumed.clear();
    } finally {
      setBack.mockRestore();
      send.mockRestore();
      writes.clear();
      reopened.close();
      other.close();
      tab.close();
    }
  });
});

test("a copy of the tab never sends on its own a message that was waiting behind another when the original discarded it, and keeps it as one unsent row", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const writes = new Writes(signedIn(), tab.page(), memoryFiles());
    const posts: { body: unknown; key: string }[] = [];
    const held: (() => void)[] = [];
    const send = spyOn(api, "send").mockImplementation((request, bounds) => {
      posts.push({ body: request.body, key: bounds.key });
      bounds.sent?.(request);
      const { promise, resolve } = Promise.withResolvers<unknown>();
      held.push(() => resolve({}));
      return promise as never;
    });
    const message = (body: string) =>
      void writes
        .run({
          ...messagePress,
          request: { ...messagePress.request, body: { body } },
          target: "issue:CORE-1",
        })
        .catch(() => {});
    let copied: KeptTab | undefined;
    try {
      message("First");
      message("Second, then discarded");
      await settle();
      const waiting = row(writes, 1);
      const key = waiting?.key ?? "";
      expect(waiting).toMatchObject({ sent: false, status: "queued" });
      copied = copyOf(tab);
      const resumed = new Writes(signedIn(), copied.page(), memoryFiles());
      resumed.resume("alice");
      await settle();
      expect(resumed.rows().find((write) => write.key === key)).toMatchObject({ status: "queued" });
      expect(writes.discard(waiting?.id ?? 0)).toBe(true);
      await settle();
      for (const answer of held.splice(0)) answer();
      await settle();
      for (const answer of held.splice(0)) answer();
      await settle();
      expect(
        posts.filter((post) => post.key === key),
        "no POST of the discarded message"
      ).toEqual([]);
      expect(resumed.rows()).toMatchObject([{ key, status: "refused" }]);
      expect(resumed.requestOf(resumed.rows()[0]?.id ?? 0)?.body).toEqual({
        body: "Second, then discarded",
      });
      resumed.clear();
    } finally {
      send.mockRestore();
      writes.clear();
      copied?.close();
      tab.close();
    }
  });
});

test("a copy of the tab that a sign-out elsewhere holds while the ledger answers its turn-start check asks again when the hold ends, so it never sends on its own a message the original discarded meanwhile", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const writes = new Writes(signedIn(), tab.page(), memoryFiles());
    const posts: { body: unknown; key: string }[] = [];
    const held: (() => void)[] = [];
    const send = spyOn(api, "send").mockImplementation((request, bounds) => {
      posts.push({ body: request.body, key: bounds.key });
      bounds.sent?.(request);
      const { promise, resolve } = Promise.withResolvers<unknown>();
      held.push(() => resolve({}));
      return promise as never;
    });
    const message = (body: string) =>
      void writes
        .run({
          ...messagePress,
          request: { ...messagePress.request, body: { body } },
          target: "issue:CORE-1",
        })
        .catch(() => {});
    let copied: KeptTab | undefined;
    try {
      message("First");
      message("Second, then discarded");
      await settle();
      const waiting = row(writes, 1);
      const key = waiting?.key ?? "";
      expect(waiting).toMatchObject({ sent: false, status: "queued" });
      copied = copyOf(tab);
      const answers: (() => void)[] = [];
      const asked: string[] = [];
      const mayReplay = copied.ledger.mayReplay.bind(copied.ledger);
      copied.ledger.mayReplay = (...args) => {
        asked.push(args[0]);
        const answer = mayReplay(...args);
        const { promise, resolve } = Promise.withResolvers<boolean>();
        answers.push(() => resolve(answer));
        return promise;
      };
      const resumed = new Writes(signedIn(), copied.page(), memoryFiles());
      resumed.resume("alice");
      await settle();
      for (const answer of answers.splice(0)) answer();
      await settle();
      expect(held, "the original's first message and the copy's replay of it").toHaveLength(2);
      held.splice(1, 1)[0]?.();
      await settle();
      expect(
        asked.filter((asking) => asking === key),
        "the copy asked at load and again when the turn started"
      ).toHaveLength(2);
      resumed.holdFor("alice");
      for (const answer of answers.splice(0)) answer();
      await settle();
      expect(writes.discard(waiting?.id ?? 0)).toBe(true);
      resumed.release("alice");
      await settle();
      for (const answer of answers.splice(0)) answer();
      await settle();
      for (const answer of held.splice(0)) answer();
      await settle();
      expect(
        posts.filter((post) => post.key === key),
        "no POST of the discarded message"
      ).toEqual([]);
      expect(
        asked.filter((asking) => asking === key),
        "the copy asked again"
      ).toHaveLength(3);
      expect(resumed.rows()).toMatchObject([{ key, status: "refused" }]);
      resumed.clear();
    } finally {
      send.mockRestore();
      writes.clear();
      copied?.close();
      tab.close();
    }
  });
});

test.each(["before", "after"] as const)(
  "a deliberate Retry in a copy of the tab of a waiting message whose Discard failed while its turn-start check waited sends it once when that check answers %s the Retry",
  async (when) => {
    await onFakeClock(async () => {
      const tab = keptTab();
      const writes = new Writes(signedIn(), tab.page(), memoryFiles());
      const posts: string[] = [];
      const held: (() => void)[] = [];
      const send = spyOn(api, "send").mockImplementation((request, bounds) => {
        posts.push(messageText(request.body) ?? "");
        bounds.sent?.(request);
        const { promise, resolve } = Promise.withResolvers<unknown>();
        held.push(() => resolve({}));
        return promise as never;
      });
      const message = (body: string) =>
        void writes
          .run({
            ...messagePress,
            label: body,
            request: { ...messagePress.request, body: { body } },
            target: "issue:CORE-1",
          })
          .catch(() => {});
      let copied: KeptTab | undefined;
      try {
        message("First");
        message("Second");
        await settle();
        expect(posts).toEqual(["First"]);
        copied = copyOf(tab);
        const checks: (() => void)[] = [];
        let asked = 0;
        const mayReplay = copied.ledger.mayReplay.bind(copied.ledger);
        copied.ledger.mayReplay = (...args) => {
          asked += 1;
          if (asked <= 2) return mayReplay(...args);
          const { promise, resolve } = Promise.withResolvers<boolean>();
          checks.push(() => resolve(mayReplay(...args)));
          return promise;
        };
        const resumed = new Writes(signedIn(), copied.page(), memoryFiles());
        resumed.resume("alice");
        await settle();
        expect(posts, "the copy replays First").toEqual(["First", "First"]);
        const second = resumed.rows().find((write) => write.label === "Second");
        expect(second).toMatchObject({ sent: false, status: "queued" });
        held[1]?.();
        await settle();
        expect(checks, "the turn-start check of Second waits").toHaveLength(1);
        copied.ledger.refuseCloses = true;
        expect(resumed.discard(second?.id ?? 0), "Discard fails on the refused close").toBe(false);
        copied.ledger.refuseCloses = false;
        await settle();
        if (when === "before") {
          for (const check of checks.splice(0)) check();
          await settle();
        }
        expect(
          posts.filter((body) => body === "Second"),
          "nothing before the Retry"
        ).toEqual([]);
        resumed.retry(second?.id ?? 0);
        await settle();
        for (const check of checks.splice(0)) check();
        await settle();
        expect(
          posts.filter((body) => body === "Second"),
          "the deliberate Retry sends Second once"
        ).toEqual(["Second"]);
        resumed.clear();
      } finally {
        send.mockRestore();
        writes.clear();
        copied?.close();
        tab.close();
      }
    });
  }
);

test.each(["the replay ledger refuses every replay", "the original tab discarded it"] as const)(
  "a deliberate Retry in a copy of the tab of a waiting message whose Discard failed sends it once when %s, which stops an automatic replay",
  async (reason) => {
    await onFakeClock(async () => {
      const tab = keptTab();
      const writes = new Writes(signedIn(), tab.page(), memoryFiles());
      const posts: string[] = [];
      const held: (() => void)[] = [];
      const send = spyOn(api, "send").mockImplementation((request, bounds) => {
        posts.push(messageText(request.body) ?? "");
        bounds.sent?.(request);
        const { promise, resolve } = Promise.withResolvers<unknown>();
        held.push(() => resolve({}));
        return promise as never;
      });
      const message = (body: string) =>
        void writes
          .run({
            ...messagePress,
            label: body,
            request: { ...messagePress.request, body: { body } },
            target: "issue:CORE-1",
          })
          .catch(() => {});
      let copied: KeptTab | undefined;
      try {
        message("First");
        message("Second");
        await settle();
        copied = copyOf(tab);
        const resumed = new Writes(signedIn(), copied.page(), memoryFiles());
        resumed.resume("alice");
        await settle();
        expect(posts, "the copy replays First").toEqual(["First", "First"]);
        const second = resumed.rows().find((write) => write.label === "Second");
        expect(second).toMatchObject({ sent: false, status: "queued" });
        copied.ledger.refuseCloses = true;
        expect(resumed.discard(second?.id ?? 0), "Discard fails on the refused close").toBe(false);
        copied.ledger.refuseCloses = false;
        if (reason === "the replay ledger refuses every replay") copied.ledger.refuseTakes = true;
        else expect(writes.discard(row(writes, 1)?.id ?? 0), "the original discards it").toBe(true);
        const stamp = { clock: undefined, wall: second?.pressedAt ?? 0 };
        expect(
          await copied.ledger.mayReplay(second?.key ?? "", "alice", stamp),
          "the replay ledger stops an automatic replay of Second"
        ).toBe(false);
        resumed.retry(second?.id ?? 0);
        await settle();
        held[1]?.();
        await settle();
        expect(
          posts.filter((body) => body === "Second"),
          "the deliberate Retry sends Second once"
        ).toEqual(["Second"]);
        held[2]?.();
        await settle();
        expect(resumed.rows(), "Second landed").toEqual([]);
        expect(posts.filter((body) => body === "Second")).toEqual(["Second"]);
        resumed.clear();
      } finally {
        send.mockRestore();
        writes.clear();
        copied?.close();
        tab.close();
      }
    });
  }
);

test.each([false, true])(
  "a new Send in place of a refused message goes on only once the refused message's key is closed, so a copy made while that message was in flight never sends the old text beside the new (close refused=%p)",
  async (refuse) => {
    await onFakeClock(async () => {
      const tab = keptTab();
      const writes = new Writes(signedIn(), tab.page(), memoryFiles());
      const posts: { body: string; key: string }[] = [];
      const first = Promise.withResolvers<never>();
      const send = spyOn(api, "send").mockImplementation((request, bounds) => {
        posts.push({ body: messageText(request.body) ?? "", key: bounds.key });
        bounds.sent?.(request);
        if (posts.length === 1) return first.promise as never;
        if (posts.length === 2) return Promise.resolve({}) as never;
        return Promise.withResolvers<never>().promise as never;
      });
      const message = (body: string) => ({
        ...messagePress,
        request: { ...messagePress.request, body: { body } },
      });
      let copied: KeptTab | undefined;
      try {
        void writes.run(message("Old text")).catch(() => {});
        await settle();
        copied = copyOf(tab);
        first.reject(forbidden(false));
        await settle();
        const old = row(writes);
        expect(old).toMatchObject({ status: "refused" });
        tab.ledger.refuseCloses = refuse;
        const pressed = writes.run({ ...message("New text"), takesPlaceOf: old?.id }).then(
          () => "landed",
          (error: unknown) => error
        );
        await settle();
        tab.ledger.refuseCloses = false;
        await tick(2_000);
        const resumed = new Writes(signedIn(), copied.page(), memoryFiles());
        resumed.resume("alice");
        await settle();
        const bodies = posts.map((post) => post.body);
        if (refuse) {
          expect(await pressed).toBeInstanceOf(EarlierTryKeptError);
          expect(bodies, "no new text").not.toContain("New text");
          expect(new Set(posts.map((post) => post.key)), "one key").toEqual(
            new Set([old?.key ?? ""])
          );
          expect(writes.rows()).toMatchObject([{ key: old?.key, status: "refused" }]);
        } else {
          expect(await pressed).toBe("landed");
          expect(bodies, "the copy sends nothing").toEqual(["Old text", "New text"]);
        }
        resumed.clear();
      } finally {
        send.mockRestore();
        writes.clear();
        copied?.close();
        tab.close();
      }
    });
  }
);

test.each([
  ["in the list of unsent writes", false],
  ["where it was pressed", true],
] as const)(
  "Discard of a waiting message that shows its refusals %s fails, and keeps it as one unsent row that says it was not discarded, when its close cannot be recorded",
  async (_where, inline) => {
    await onFakeClock(async () => {
      const tab = keptTab();
      const writes = new Writes(signedIn(), tab.page(), memoryFiles());
      const send = spyOn(api, "send").mockImplementation((request, bounds) => {
        bounds.sent?.(request);
        return Promise.withResolvers<never>().promise as never;
      });
      try {
        for (const body of ["First", "Second"]) {
          void writes
            .run({
              ...messagePress,
              inline,
              request: { ...messagePress.request, body: { body } },
              target: "issue:CORE-1",
            })
            .catch(() => {});
        }
        await settle();
        const waiting = row(writes, 1);
        const key = waiting?.key ?? "";
        tab.ledger.refuseCloses = true;
        expect(writes.discard(waiting?.id ?? 0)).toBe(false);
        const failed = row(writes, 1);
        expect(failed).toMatchObject({ key, status: "refused" });
        if (failed?.status !== "refused") throw new Error("the waiting message is not refused");
        if (!(failed.refusal instanceof DiscardRefusedError)) throw new Error("the row says so");
        const rowWords = notSentRowNote(
          { keyed: true, label: "Your message", made: "sent" },
          failed.refusal
        );
        expect(failed.refusal.message).toStartWith(
          "Not discarded: this browser could not remove your message, so it is still here. A copy of this page made before the Discard may already have sent it. "
        );
        expect(rowWords).toStartWith(
          "Not discarded: Your message — this browser could not remove it, so it is still here. A copy of this page made before the Discard may already have sent it. "
        );
        expect(`${failed.refusal.message} ${rowWords}`).not.toContain("not sent");
        expect(tab.kept(key), "the saved request stays").toMatchObject({ key });
        tab.ledger.refuseCloses = false;
        expect(writes.discard(row(writes, 1)?.id ?? 0)).toBe(true);
        expect(writes.rows()).toHaveLength(1);
        expect(tab.kept(key)).toBeUndefined();
      } finally {
        send.mockRestore();
        writes.clear();
        tab.close();
      }
    });
  }
);

test("a Discard of a waiting message that storage refuses still says it was not discarded after a reload", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const writes = new Writes(signedIn(), tab.page(), memoryFiles());
    const send = spyOn(api, "send").mockImplementation((request, bounds) => {
      bounds.sent?.(request);
      return Promise.withResolvers<never>().promise as never;
    });
    const after = new Writes(signedIn(), tab.page(), memoryFiles());
    try {
      for (const body of ["First", "Second"]) {
        void writes
          .run({
            ...messagePress,
            request: { ...messagePress.request, body: { body } },
            target: "issue:CORE-1",
          })
          .catch(() => {});
      }
      await settle();
      const key = row(writes, 1)?.key ?? "";
      tab.ledger.refuseCloses = true;
      expect(writes.discard(row(writes, 1)?.id ?? 0)).toBe(false);
      after.resume("alice");
      await settle();
      const reloaded = after.rows().find((each) => each.key === key);
      expect(reloaded).toMatchObject({ key, status: "refused" });
      if (reloaded?.status !== "refused") throw new Error("the waiting message is not refused");
      expect(reloaded.refusal).toBeInstanceOf(DiscardRefusedError);
      expect(reloaded.refusal?.message).toStartWith(
        "Not discarded: this browser could not remove your message, so it is still here. A copy of this page made before the Discard may already have sent it."
      );
    } finally {
      send.mockRestore();
      after.clear();
      writes.clear();
      tab.close();
    }
  });
});

test.each([
  ["in the list of unsent writes", false],
  ["where it was pressed", true],
] as const)(
  "a reload sends nothing of a waiting message that shows its refusals %s, when its Discard failed while storage refused its close and the save of its refused state",
  async (_where, inline) => {
    await onFakeClock(async () => {
      const items = new Map<string, string>();
      let refuseSaves = false;
      const storage: Storage = {
        clear: () => items.clear(),
        getItem: (name) => items.get(name) ?? null,
        key: (index) => [...items.keys()][index] ?? null,
        get length() {
          return items.size;
        },
        removeItem: (name) => {
          items.delete(name);
        },
        setItem: (name, value) => {
          if (refuseSaves) throw new DOMException("Storage is full", "QuotaExceededError");
          items.set(name, value);
        },
      };
      const ledger = new MemoryReplayLedger();
      const writes = new Writes(
        signedIn(),
        new WriteStorage(storage, new UnloadTarget(), ledger),
        memoryFiles()
      );
      const after = new Writes(
        signedIn(),
        new WriteStorage(storage, new UnloadTarget(), ledger),
        memoryFiles()
      );
      let reloaded = false;
      const keys: string[] = [];
      const send = spyOn(api, "send").mockImplementation((request, bounds) => {
        keys.push(bounds.key);
        bounds.sent?.(request);
        return (
          reloaded ? Promise.resolve({ key: "CORE-1" }) : Promise.withResolvers<never>().promise
        ) as never;
      });
      try {
        for (const body of ["First", "Second"]) {
          void writes
            .run({
              ...messagePress,
              inline,
              request: { ...messagePress.request, body: { body } },
              target: "issue:CORE-1",
            })
            .catch(() => {});
        }
        await settle();
        const key = row(writes, 1)?.key ?? "";
        expect(keys).toEqual([row(writes, 0)?.key ?? ""]);
        ledger.refuseCloses = true;
        refuseSaves = true;
        expect(writes.discard(row(writes, 1)?.id ?? 0)).toBe(false);
        expect(row(writes, 1)).toMatchObject({ key, status: "refused" });
        ledger.refuseCloses = false;
        refuseSaves = false;
        reloaded = true;
        after.resume("alice");
        await settle();
        jest.advanceTimersByTime(SEND_DEADLINE_MS);
        await settle();
        expect(keys.length, "the reload sends the first message again").toBeGreaterThan(1);
        expect(keys, "the reload sends nothing under the discarded message's key").not.toContain(
          key
        );
      } finally {
        send.mockRestore();
        after.clear();
        writes.clear();
      }
    });
  }
);

test.each(["lands", "is in flight", "is refused and discarded"] as const)(
  "a copy of the tab made while a message was in flight never resends its first key on its own after a Retry under a new key in the original %s, and keeps one unsent row",
  async (retry) => {
    await onFakeClock(async () => {
      const tab = keptTab();
      const first = Promise.withResolvers<never>();
      const { key, keys, send, writes } = await messageOut(tab, (attempt) => {
        if (attempt === 1) return first.promise;
        if (retry === "lands") return Promise.resolve({});
        if (retry === "is refused and discarded") return Promise.reject(forbidden(false));
        return Promise.withResolvers<never>().promise;
      });
      const copied = copyOf(tab);
      try {
        first.reject(forbidden(false));
        await settle();
        const refused = row(writes);
        expect(refused).toMatchObject({ key, status: "refused" });
        writes.retry(refused?.id ?? 0);
        await settle();
        expect(keys).toHaveLength(2);
        expect(keys[1]).not.toBe(key);
        if (retry === "is refused and discarded") {
          expect(writes.discard(row(writes)?.id ?? 0)).toBe(true);
        }
        await tick(2_000);
        const resumed = new Writes(signedIn(), copied.page(), memoryFiles());
        resumed.resume("alice");
        await settle();
        expect(keys, "no automatic POST of the first key").toEqual([key, keys[1]]);
        expect(resumed.rows()).toMatchObject([{ key, status: "refused" }]);
        resumed.clear();
      } finally {
        send.mockRestore();
        writes.clear();
        copied.close();
        tab.close();
      }
    });
  }
);

test("a Retry under a new key sends nothing and keeps the row while the close of the earlier key cannot be recorded", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const first = Promise.withResolvers<never>();
    const { key, keys, send, writes } = await messageOut(tab, (attempt) =>
      attempt === 1 ? first.promise : Promise.resolve({})
    );
    try {
      first.reject(forbidden(false));
      await settle();
      tab.ledger.refuseCloses = true;
      writes.retry(row(writes)?.id ?? 0);
      await settle();
      expect(keys).toEqual([key]);
      expect(writes.rows()).toMatchObject([{ key, status: "refused" }]);
      tab.ledger.refuseCloses = false;
      writes.retry(row(writes)?.id ?? 0);
      await settle();
      expect(keys).toHaveLength(2);
      expect(writes.rows()).toEqual([]);
    } finally {
      send.mockRestore();
      writes.clear();
      tab.close();
    }
  });
});

const never = (_name: string) => false;

async function refusedSearch(permitStays = false) {
  const items = new Map<string, string>();
  const refuse = { read: never, removal: never, save: never };
  if (permitStays) refuse.removal = (name) => name.startsWith("dispatch.write-replay:");
  const storage: Storage = {
    clear: () => items.clear(),
    getItem: (name) => {
      if (refuse.read(name)) throw new DOMException("Cannot read storage", "UnknownError");
      return items.get(name) ?? null;
    },
    key: (index) => [...items.keys()][index] ?? null,
    get length() {
      return items.size;
    },
    removeItem: (name) => {
      if (refuse.removal(name))
        throw new DOMException("Cannot delete from storage", "UnknownError");
      items.delete(name);
    },
    setItem: (name, value) => {
      if (refuse.save(name)) throw new DOMException("Storage is full", "QuotaExceededError");
      items.set(name, value);
    },
  };
  const writes = new Writes(
    signedIn(),
    new WriteStorage(storage, new UnloadTarget(), new MemoryReplayLedger()),
    memoryFiles()
  );
  const keys: string[] = [];
  const send = spyOn(api, "send").mockImplementation((request, bounds) => {
    keys.push(bounds.key);
    bounds.sent?.(request);
    return (keys.length === 1 ? Promise.reject(verdict) : Promise.resolve({})) as never;
  });
  void writes
    .run({
      detail: null,
      issue: "CORE-1",
      kind: plainWrite,
      label: "“find the flaky test” to the agent on CORE-1",
      presentation: "indicator",
      request: {
        body: { body: "find the flaky test" },
        method: "POST",
        path: "/api/v1/issues/CORE-1/messages",
      },
    })
    .catch(() => {});
  await settle();
  const old = keys[0] ?? "";
  const recover = () => {
    refuse.read = never;
    refuse.removal = never;
    refuse.save = never;
  };
  const end = () => {
    send.mockRestore();
    writes.clear();
  };
  return { end, items, keys, old, recover, refuse, writes };
}

test.each([
  ["its copy for the next reload cannot be saved", "stage"],
  ["the earlier try's saved request cannot be removed", "removal"],
  ["the earlier try's replay permission cannot be removed", "permit"],
] as const)(
  "a Search Retry under a new key that cannot retire the earlier try because %s says so and sends nothing, and goes once that try is retired",
  async (_why, fault) => {
    await onFakeClock(async () => {
      const { end, items, keys, old, recover, refuse, writes } = await refusedSearch(
        fault === "permit"
      );
      try {
        expect(writes.rows()).toMatchObject([{ key: old, status: "refused" }]);
        const permit = `dispatch.write-replay:${old}`;
        if (fault === "stage") refuse.save = (name) => name.startsWith("dispatch.write-retry:");
        else if (fault === "removal") refuse.removal = (name) => name === `dispatch.write:${old}`;
        else
          expect(items.has(permit), "the earlier try still holds its replay permission").toBe(true);
        const retried = writes.retry(row(writes)?.id ?? 0);
        await settle();
        expect({
          keys,
          retried,
          rows: writes.rows().map(({ key, status }) => ({ key, status })),
          saved: items.has(`dispatch.write:${old}`),
          staged: JSON.parse(items.get(`dispatch.write-retry:${old}`) ?? "null"),
        }).toEqual({
          keys: [old],
          retried: false,
          rows: [{ key: old, status: "refused" }],
          saved: true,
          staged: null,
        });
        recover();
        expect(writes.retry(row(writes)?.id ?? 0)).toBe(true);
        await settle();
        expect(keys).toHaveLength(2);
        expect(keys[1]).not.toBe(old);
        expect(writes.rows()).toEqual([]);
      } finally {
        end();
      }
    });
  }
);

test.each([
  ["the earlier try's saved request cannot be read", "read"],
  ["the staged copy cannot take the earlier try's place", "promotion"],
] as const)(
  "a Search Retry staged while %s says the send was interrupted, then says so on each Retry until the earlier try is retired, and sends once after",
  async (_why, fault) => {
    await onFakeClock(async () => {
      const { end, keys, old, recover, refuse, writes } = await refusedSearch();
      const saved = `dispatch.write:${old}`;
      try {
        if (fault === "read") {
          refuse.read = (name) => name === saved;
          refuse.removal = (name) => name === saved;
        } else refuse.save = (name) => name.startsWith("dispatch.write:") && name !== saved;
        const staged = writes.retry(row(writes)?.id ?? 0);
        await settle();
        const interrupted = row(writes);
        expect({
          keys,
          refusal: interrupted?.status === "refused" ? interrupted.refusal : undefined,
          staged,
          status: interrupted?.status,
        }).toEqual({
          keys: [old],
          refusal: expect.any(SendInterruptedError),
          staged: true,
          status: "refused",
        });
        const again = writes.retry(interrupted?.id ?? 0);
        await settle();
        expect({ again, keys, rows: writes.rows().length }).toEqual({
          again: false,
          keys: [old],
          rows: 1,
        });
        recover();
        expect(writes.retry(interrupted?.id ?? 0)).toBe(true);
        await settle();
        expect(keys).toEqual([old, interrupted?.key ?? "no key"]);
        expect(keys[1]).not.toBe(old);
        expect(writes.rows()).toEqual([]);
      } finally {
        end();
      }
    });
  }
);

test("a copy of the tab made while a message was in flight never resends it on its own after a new Send in the original takes its place under a new key", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const first = Promise.withResolvers<never>();
    const { key, keys, send, writes } = await messageOut(tab, (attempt) =>
      attempt === 1 ? first.promise : Promise.resolve({})
    );
    const copied = copyOf(tab);
    try {
      first.reject(forbidden(false));
      await settle();
      const refused = row(writes);
      expect(refused).toMatchObject({ key, status: "refused" });
      await writes.run({ ...messagePress, takesPlaceOf: refused?.id ?? 0 });
      expect(keys).toHaveLength(2);
      expect(keys[1]).not.toBe(key);
      await tick(2_000);
      const resumed = new Writes(signedIn(), copied.page(), memoryFiles());
      resumed.resume("alice");
      await settle();
      expect(keys, "no automatic POST of the first key").toEqual([key, keys[1]]);
      expect(resumed.rows()).toMatchObject([{ key, status: "refused" }]);
      resumed.clear();
    } finally {
      send.mockRestore();
      writes.clear();
      copied.close();
      tab.close();
    }
  });
});

test.each(["sign-out here", "sign-out elsewhere", "sign-in as someone else"] as const)(
  "%s while a reload waits for the replay ledger's answer about an in-flight message sends nothing and shows nothing once the ledger allows it, and forgets it",
  async (operation) => {
    await onFakeClock(async () => {
      const tab = keptTab();
      const {
        key,
        keys,
        send,
        writes: before,
      } = await messageOut(tab, Promise.withResolvers<never>().promise);
      const reload = copyOf(tab);
      try {
        const answers: (() => void)[] = [];
        const mayReplay = reload.ledger.mayReplay.bind(reload.ledger);
        reload.ledger.mayReplay = (...args) => {
          const answer = mayReplay(...args);
          const { promise, resolve } = Promise.withResolvers<boolean>();
          answers.push(() => resolve(answer));
          return promise;
        };
        const writes = new Writes(signedIn(), reload.page(), memoryFiles());
        writes.resume("alice");
        await settle();
        expect(answers.length, "the reload asked the ledger").toBe(1);
        if (operation === "sign-out here") writes.signedOut("alice");
        else if (operation === "sign-out elsewhere") writes.dropLogin("alice");
        else writes.signedIn("bob");
        for (const answer of answers.splice(0)) answer();
        await settle();
        expect(keys, `no POST after ${operation}`).toEqual([key]);
        expect(writes.rows(), `no row after ${operation}`).toEqual([]);
        expect(
          reload.kept(key),
          `the saved request is forgotten after ${operation}`
        ).toBeUndefined();
        writes.clear();
      } finally {
        send.mockRestore();
        before.clear();
        reload.close();
        tab.close();
      }
    });
  }
);

test("a message that lands after a sign-in as someone else took it is closed, so a copy of the tab made while it was in flight does not send it again on its own", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const landing = Promise.withResolvers<unknown>();
    const { key, keys, send, writes } = await messageOut(tab, landing.promise);
    const copied = copyOf(tab);
    try {
      writes.signedIn("bob");
      landing.resolve({});
      await settle();
      const resumed = new Writes(signedIn(), copied.page(), memoryFiles());
      resumed.resume("alice");
      await settle();
      expect(keys, "no automatic POST from the copy").toEqual([key]);
      expect(resumed.rows()).toMatchObject([{ key, status: "refused" }]);
      resumed.clear();
    } finally {
      send.mockRestore();
      writes.clear();
      copied.close();
      tab.close();
    }
  });
});

test("a reload whose replay ledger answers after the five minutes a write may resume on its own keeps it as one unsent row", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const removal: WriteRequest = { method: "DELETE", path: "/api/v1/issues/CORE-1/pins/p1" };
    const keys: string[] = [];
    const send = spyOn(api, "send").mockImplementation((request, bounds) => {
      keys.push(bounds.key);
      bounds.sent?.(request);
      return Promise.withResolvers<never>().promise as never;
    });
    const before = new Writes(signedIn(), tab.page(), memoryFiles());
    void before
      .run({
        detail: null,
        kind: plainWrite,
        label: "Unpin",
        presentation: "indicator",
        request: removal,
      })
      .catch(() => {});
    await settle();
    const [key] = keys;
    const reload = copyOf(tab);
    try {
      const answers: (() => void)[] = [];
      const mayReplay = reload.ledger.mayReplay.bind(reload.ledger);
      reload.ledger.mayReplay = (...args) => {
        const answer = mayReplay(...args);
        const { promise, resolve } = Promise.withResolvers<boolean>();
        answers.push(() => resolve(answer));
        return promise;
      };
      const writes = new Writes(signedIn(), reload.page(), memoryFiles());
      writes.resume("alice");
      await settle();
      expect(answers).toHaveLength(1);
      await tick(KEPT_SEND_RESUME_MS + 1_000);
      for (const answer of answers.splice(0)) answer();
      await settle();
      expect(keys, "no automatic DELETE after the five minutes").toEqual([key]);
      expect(writes.rows()).toMatchObject([{ key, status: "refused" }]);
      writes.clear();
    } finally {
      send.mockRestore();
      before.clear();
      reload.close();
      tab.close();
    }
  });
});

test("a saved status change resumed by a reload keeps its place before a newer press on the same issue while the reload waits for the replay ledger", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const sent: unknown[] = [];
    const send = spyOn(api, "send").mockImplementation((request, bounds) => {
      sent.push(request.body);
      bounds.sent?.(request);
      return Promise.withResolvers<never>().promise as never;
    });
    const status = (value: string) => ({
      detail: null,
      kind: plainWrite,
      label: `CORE-1 set to ${value}`,
      presentation: "indicator" as const,
      request: { ...patch, body: { status: value } },
      target: "issue:CORE-1",
    });
    const reload = copyOf(tab);
    try {
      const before = new Writes(signedIn(), tab.page(), memoryFiles());
      void before.run(status("backlog")).catch(() => {});
      await settle();
      const reloaded = copyOf(tab);
      const answers: (() => void)[] = [];
      const mayReplay = reloaded.ledger.mayReplay.bind(reloaded.ledger);
      reloaded.ledger.mayReplay = (...args) => {
        const { promise, resolve } = Promise.withResolvers<boolean>();
        answers.push(() => resolve(mayReplay(...args)));
        return promise;
      };
      const writes = new Writes(signedIn(), reloaded.page(), memoryFiles());
      writes.resume("alice");
      await settle();
      void writes.run(status("done")).catch(() => {});
      await settle();
      expect(answers.length, "the reload asked the ledger").toBe(1);
      expect(sent, "nothing goes ahead of the saved write").toEqual([{ status: "backlog" }]);
      for (const answer of answers.splice(0)) answer();
      await settle();
      expect(sent.slice(1), "the reload's sends, in order").toEqual([{ status: "backlog" }]);
      const statusOf = (value: string) =>
        writes.rows().find((write) => write.label === `CORE-1 set to ${value}`)?.status;
      expect([statusOf("backlog"), statusOf("done")]).toEqual(["sending", "queued"]);
      writes.signedOut("alice");
      before.clear();
      reloaded.close();
    } finally {
      send.mockRestore();
      reload.close();
      tab.close();
    }
  });
});

test("a newer press on an issue waits for a saved write the reload is still deciding, and goes on when the ledger refuses that write or a sign-in as someone else withdraws it", async () => {
  await onFakeClock(async () => {
    for (const ending of ["refused", "withdrawn"] as const) {
      const tab = keptTab();
      const sent: unknown[] = [];
      const send = spyOn(api, "send").mockImplementation((request, bounds) => {
        sent.push(request.body);
        bounds.sent?.(request);
        return Promise.withResolvers<never>().promise as never;
      });
      const status = (value: string) => ({
        detail: null,
        kind: plainWrite,
        label: `CORE-1 set to ${value}`,
        presentation: "indicator" as const,
        request: { ...patch, body: { status: value } },
        target: "issue:CORE-1",
      });
      try {
        const before = new Writes(signedIn(), tab.page(), memoryFiles());
        void before.run(status("backlog")).catch(() => {});
        await settle();
        const reloaded = copyOf(tab);
        const answers: ((allowed: boolean) => void)[] = [];
        reloaded.ledger.mayReplay = () => {
          const { promise, resolve } = Promise.withResolvers<boolean>();
          answers.push(resolve);
          return promise;
        };
        const writes = new Writes(signedIn(), reloaded.page(), memoryFiles());
        writes.resume("alice");
        await settle();
        if (ending === "withdrawn") writes.signedIn("bob");
        void writes.run(status("done")).catch(() => {});
        await settle();
        if (ending === "refused") {
          expect(sent, `${ending}: the newer press waits`).toEqual([{ status: "backlog" }]);
          for (const answer of answers.splice(0)) answer(false);
          await settle();
        }
        expect(sent, `${ending}: the newer press goes on`).toEqual([
          { status: "backlog" },
          { status: "done" },
        ]);
        for (const answer of answers.splice(0)) answer(true);
        await settle();
        expect(sent, `${ending}: nothing more`).toHaveLength(2);
        if (ending === "withdrawn") {
          expect(
            reloaded.kept(before.rows()[0]?.key ?? ""),
            "the withdrawn write is forgotten"
          ).toBeUndefined();
        }
        writes.clear();
        before.clear();
        reloaded.close();
      } finally {
        send.mockRestore();
        tab.close();
      }
    }
  });
});

test("Discard of a Retry under a new key that storage could not save reports failure while storage refuses to remove or cancel the earlier key's saved request", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const { writes } = storeOf(tab);
    const keys: string[] = [];
    const send = spyOn(api, "send").mockImplementation((_request, bounds) => {
      keys.push(bounds.key);
      return Promise.reject(keys.length === 1 ? verdict : forbidden(false)) as never;
    });
    try {
      void writes
        .run({
          detail: null,
          kind: plainWrite,
          label: "Message",
          presentation: "indicator",
          request: {
            body: { body: "Discard me" },
            method: "POST",
            path: "/api/v1/issues/CORE-1/messages",
          },
        })
        .catch(() => {});
      await settle();
      const old = keys[0] ?? "";
      expect(row(writes)).toMatchObject({ key: old, status: "refused" });
      expect(tab.kept(old)).toMatchObject({ state: { status: "refused" } });
      const oldName = `dispatch.write:${old}`;
      const remove = tab.storage.removeItem;
      const deletes = spyOn(tab.storage, "removeItem").mockImplementation((item) => {
        if (item === oldName)
          throw new DOMException("Cannot delete the saved request", "UnknownError");
        remove(item);
      });
      const saves = spyOn(tab.storage, "setItem").mockImplementation(() => {
        throw new DOMException("Storage is full", "QuotaExceededError");
      });
      try {
        writes.retry(row(writes)?.id ?? 0);
        await settle();
        const retried = row(writes);
        expect(keys).toHaveLength(2);
        expect(retried).toMatchObject({ key: keys[1], status: "refused" });
        expect(writes.discard(retried?.id ?? 0)).toBe(false);
        expect(row(writes)).toMatchObject({ key: keys[1], status: "refused" });
      } finally {
        deletes.mockRestore();
        saves.mockRestore();
      }
      expect(tab.kept(old)).toMatchObject({ state: { status: "refused" } });
    } finally {
      send.mockRestore();
      writes.clear();
      tab.close();
    }
  });
});

test("Discard of a Retry under a new key that storage could not save reports failure, and keeps the row, when only the close of the earlier key cannot be recorded", async () => {
  await onFakeClock(async () => {
    const items = new Map<string, string>();
    let refuseSaves = false;
    const storage: Storage = {
      clear: () => items.clear(),
      getItem: (name) => items.get(name) ?? null,
      key: (index) => [...items.keys()][index] ?? null,
      get length() {
        return items.size;
      },
      removeItem: (name) => {
        items.delete(name);
      },
      setItem: (name, value) => {
        if (refuseSaves) throw new DOMException("Storage is full", "QuotaExceededError");
        items.set(name, value);
      },
    };
    const ledger = new MemoryReplayLedger();
    const writes = new Writes(
      signedIn(),
      new WriteStorage(storage, new UnloadTarget(), ledger),
      memoryFiles()
    );
    const keys: string[] = [];
    const send = spyOn(api, "send").mockImplementation((_request, bounds) => {
      keys.push(bounds.key);
      return Promise.reject(keys.length === 1 ? verdict : forbidden(false)) as never;
    });
    const close = ledger.close.bind(ledger);
    try {
      void writes.run(messagePress).catch(() => {});
      await settle();
      refuseSaves = true;
      writes.retry(row(writes)?.id ?? 0);
      await settle();
      const [old, retried] = keys;
      expect(retried).not.toBe(old);
      expect(row(writes)).toMatchObject({ key: retried, status: "refused" });
      expect(items.has(`dispatch.write:${old}`), "the earlier key's request is still saved").toBe(
        true
      );
      ledger.close = (key, time) => key !== old && close(key, time);
      expect(writes.discard(row(writes)?.id ?? 0)).toBe(false);
      expect(writes.rows()).toMatchObject([{ key: retried, status: "refused" }]);
      ledger.close = close;
      expect(writes.discard(row(writes)?.id ?? 0), "the same Discard with the close kept").toBe(
        true
      );
      expect(writes.rows()).toEqual([]);
    } finally {
      ledger.close = close;
      send.mockRestore();
      writes.clear();
    }
  });
});

function storageThatRefusesSaves() {
  const items = new Map<string, string>();
  const refuses = { saves: false };
  const storage: Storage = {
    clear: () => items.clear(),
    getItem: (name) => items.get(name) ?? null,
    key: (index) => [...items.keys()][index] ?? null,
    get length() {
      return items.size;
    },
    removeItem: (name) => {
      items.delete(name);
    },
    setItem: (name, value) => {
      if (refuses.saves) throw new DOMException("Storage is full", "QuotaExceededError");
      items.set(name, value);
    },
  };
  return { items, refuses, storage };
}

test("a new Send in place of a Retry under a new key that storage could not save sends nothing, and keeps the row, while the close of the key that Retry replaced cannot be recorded", async () => {
  await onFakeClock(async () => {
    const { items, refuses, storage } = storageThatRefusesSaves();
    const ledger = new MemoryReplayLedger();
    const writes = new Writes(
      signedIn(),
      new WriteStorage(storage, new UnloadTarget(), ledger),
      memoryFiles()
    );
    const posts: { body: string; key: string }[] = [];
    const send = spyOn(api, "send").mockImplementation((request, bounds) => {
      posts.push({ body: messageText(request.body) ?? "", key: bounds.key });
      if (posts.length === 1) return Promise.reject(verdict) as never;
      if (posts.length === 2) return Promise.reject(forbidden(false)) as never;
      return Promise.resolve({}) as never;
    });
    const newText = {
      ...messagePress,
      request: { ...messagePress.request, body: { body: "New text" } },
    };
    const close = ledger.close.bind(ledger);
    try {
      void writes.run(messagePress).catch(() => {});
      await settle();
      refuses.saves = true;
      writes.retry(row(writes)?.id ?? 0);
      await settle();
      refuses.saves = false;
      const [old, retried] = posts.map((post) => post.key);
      expect(retried).not.toBe(old);
      expect(row(writes)).toMatchObject({ key: retried, status: "refused", stored: false });
      expect(items.has(`dispatch.write:${old}`), "the earlier key's request is still saved").toBe(
        true
      );
      ledger.close = (key, time) => key !== old && close(key, time);
      const pressed = writes.run({ ...newText, takesPlaceOf: row(writes)?.id }).then(
        () => "landed",
        (error: unknown) => error
      );
      await settle();
      expect(await pressed).toBeInstanceOf(EarlierTryKeptError);
      expect(
        posts.map((post) => post.body),
        "no new text"
      ).not.toContain("New text");
      expect(writes.rows()).toMatchObject([{ key: retried, status: "refused" }]);
      ledger.close = close;
      await writes.run({ ...newText, takesPlaceOf: row(writes)?.id });
      expect(
        posts.map((post) => post.body),
        "the same Send with the close kept"
      ).toEqual([
        "Sent once, whatever storage does",
        "Sent once, whatever storage does",
        "New text",
      ]);
      expect(writes.rows()).toEqual([]);
    } finally {
      ledger.close = close;
      send.mockRestore();
      writes.clear();
    }
  });
});

test("a copy of the tab made while a message was in flight never resends it on its own after a new Send takes the place of a Retry under a new key that storage could not save, even when the replay ledger lost the close that Retry recorded", async () => {
  await onFakeClock(async () => {
    const { items, refuses, storage } = storageThatRefusesSaves();
    const ledger = new MemoryReplayLedger();
    const writes = new Writes(
      signedIn(),
      new WriteStorage(storage, new UnloadTarget(), ledger),
      memoryFiles()
    );
    const keys: string[] = [];
    const first = Promise.withResolvers<never>();
    const send = spyOn(api, "send").mockImplementation((request, bounds) => {
      keys.push(bounds.key);
      bounds.sent?.(request);
      if (keys.length === 1) return first.promise as never;
      if (keys.length === 2) return Promise.reject(forbidden(false)) as never;
      if (keys.length === 3) return Promise.resolve({}) as never;
      return Promise.withResolvers<never>().promise as never;
    });
    const copied = keptTab(ledger);
    try {
      void writes.run(messagePress).catch(() => {});
      await settle();
      for (const [name, value] of items) copied.storage.setItem(name, value);
      first.reject(forbidden(false));
      await settle();
      refuses.saves = true;
      writes.retry(row(writes)?.id ?? 0);
      await settle();
      refuses.saves = false;
      const [old, retried] = keys;
      expect(retried).not.toBe(old);
      expect(row(writes)).toMatchObject({ key: retried, status: "refused", stored: false });
      ledger.evict();
      await writes.run({ ...messagePress, takesPlaceOf: row(writes)?.id });
      expect(keys).toHaveLength(3);
      await tick(2_000);
      const resumed = new Writes(signedIn(), copied.page(), memoryFiles());
      resumed.resume("alice");
      await settle();
      expect(
        keys.filter((key) => key === old),
        "no automatic POST of the first key"
      ).toEqual([old]);
      expect(keys).toHaveLength(3);
      expect(resumed.rows()).toMatchObject([{ key: old, status: "refused" }]);
      resumed.clear();
    } finally {
      send.mockRestore();
      writes.clear();
      copied.close();
    }
  });
});

test("a write answered 503 because the server is busy waits out its Retry-After, any other 503 backs off", async () => {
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
    expect(await gapsAfter("REQUEST_BODIES_BUSY", 21_500)).toEqual([7, 7, 7]);
    expect(await gapsAfter("UNAVAILABLE", 7_500)).toEqual([1, 2, 4]);
  });
});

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
        projectsUp = !projectsUp;
        void api.listProjects().catch(() => {});
        await tick(500);
      }
      const gaps = times.slice(1).map((at, index) => at - (times[index] ?? 0));
      expect(gaps.map((gap) => Math.round(gap / 1_000))).toEqual([1, 2, 4, 8, 16, 30, 30]);

      const capped = times.length;
      void api.getIssue("CORE-1").catch(() => {});
      await tick(2_200);
      expect(times.length).toBe(capped);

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
      replaySince: replayClockOrigin + performance.now() - (Date.now() - pressedAt),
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

test("a held write whose key is spent is refused rather than put back in its line", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const send = spyOn(api, "send").mockResolvedValue({ key: "CORE-1" } as never);
    try {
      const spent = keyMinted(Date.now() - IDEMPOTENCY_KEY_TTL_MS);
      const writes = resuming(tab, spent, { status: "sending" });
      await settle();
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

test("Retry keeps the earlier body when storage refuses the replacement key", async () => {
  await onFakeClock(async () => {
    const { tab, writes } = storeOf();
    const request: WriteRequest = {
      body: { body: "Keep the text if the retry cannot be stored" },
      method: "POST",
      path: "/api/v1/issues/CORE-1/messages",
    };
    const landing = Promise.withResolvers<unknown>();
    const refusal = new ApiError(403, { code: "FORBIDDEN", error: "Send refused" });
    try {
      sends.answer(request, () => Promise.reject(refusal));
      await expect(
        writes.run({
          detail: null,
          kind: plainWrite,
          label: "Message",
          presentation: "indicator",
          request,
        })
      ).rejects.toBe(refusal);
      const previous = row(writes);
      const keep = spyOn(tab.storage, "setItem").mockImplementation(() => {
        throw new DOMException("Storage is full", "QuotaExceededError");
      });
      try {
        sends.answer(request, () => landing.promise);
        writes.retry(previous?.id ?? 0);
        await settle();
        expect(tab.page().load("alice")).toMatchObject([{ key: previous?.key, request }]);
        expect(row(writes)?.key).not.toBe(previous?.key);
        landing.resolve({ id: "message" });
        await settle();
        expect(tab.page().load("alice")).toEqual([]);
      } finally {
        keep.mockRestore();
      }
    } finally {
      tab.close();
    }
  });
});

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

const surface = { claims: false, undone: 0 };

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

const changed = new ApiError(409, {
  code: "PRIORITY_CHANGED",
  error: "the title was written meanwhile",
});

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
      expect(writes.claim(id)).toBe(false);

      writes.unclaim(id);
      expect(row(writes)).toMatchObject({ claimed: false, status: "refused" });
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

const keptConflict: KeptState = {
  refusal: { code: "PRIORITY_CHANGED", kind: "api", message: changed.message, status: 409 },
  status: "refused",
};

const keptClaimed = { detail: { text: "Mine" }, kind: claimedWrite.name };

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

test("after a Retry of the older of two writes and a reload, the newer one is still the last made, and the older one the last sent", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    try {
      const before = new Writes(signedIn(), tab.page(), memoryFiles());
      const refused = () =>
        Promise.reject(new ApiError(403, { code: "FORBIDDEN", error: "not yours" }));
      for (const label of ["older", "newer"]) {
        statusWrite(before, refused, { label }).catch(() => {});
        await tick(1_000);
      }
      const lastSent = (writes: Writes) =>
        [...writes.rows()].sort((a, b) => a.joined - b.joined).at(-1)?.label;
      expect(lastMadeOf(before.rows())?.label).toBe("newer");
      expect(lastSent(before)).toBe("newer");
      for (const reload of ["the first reload", "the second reload"]) {
        const writes = new Writes(signedIn(), tab.page(), memoryFiles());
        writes.resume("alice");
        await settle();
        expect(writes.rows(), reload).toHaveLength(2);
        expect(lastMadeOf(writes.rows())?.label, reload).toBe("newer");
        expect(lastSent(writes), reload).toBe(reload === "the first reload" ? "newer" : "older");
        if (reload === "the second reload") return;
        spyOn(api, "send").mockImplementation(refused);
        writes.retry(writes.rows().find(({ label }) => label === "older")?.id ?? 0);
        await tick(1_000);
        expect(lastMadeOf(writes.rows())?.label).toBe("newer");
        expect(lastSent(writes)).toBe("older");
      }
    } finally {
      tab.close();
    }
  });
});

const unreadable = () =>
  new ApiError(400, { code: "INVALID_JSON", error: "the body is not the JSON it should be" });

const overList: WriteRequest = {
  body: { expected: { title: ["Old", "Mine"] }, title: "Mine, more" },
  method: "PATCH",
  path: "/api/v2/priorities/p1",
};
const overOne: WriteRequest = {
  ...overList,
  body: { expected: { title: "Old" }, title: "Mine, more" },
};

const listWrite = defineWriteKind<{ readonly list: boolean }>({
  fallback: (detail, refusal) =>
    detail.list && refusal instanceof ApiError && refusal.code === "INVALID_JSON"
      ? { detail: { list: false }, request: overOne }
      : undefined,
  kept: (value): value is { readonly list: boolean } =>
    typeof value === "object" && value !== null && typeof Reflect.get(value, "list") === "boolean",
  name: "test-list",
});

const listPress = (writes: Writes) =>
  writes.run({
    detail: { list: true },
    kind: listWrite,
    label: "Rename the priority",
    presentation: "indicator",
    request: overList,
    target: "priority:p1",
  });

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

test("a copy of the tab made while a write was in flight never resends it on its own after its kind made another in its place under a new key", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const writes = new Writes(signedIn(), tab.page(), memoryFiles());
    const keys: string[] = [];
    const refused = Promise.withResolvers<never>();
    const send = spyOn(api, "send").mockImplementation((request, bounds) => {
      keys.push(bounds.key);
      bounds.sent?.(request);
      return (
        keys.length === 1 ? refused.promise : Promise.resolve({ title: "Mine, more" })
      ) as never;
    });
    let copied: KeptTab | undefined;
    try {
      const pressed = listPress(writes);
      await settle();
      const [old] = keys;
      copied = copyOf(tab);
      refused.reject(unreadable());
      expect(await pressed).toEqual({ title: "Mine, more" });
      expect(keys).toHaveLength(2);
      await tick(2_000);
      const resumed = new Writes(signedIn(), copied.page(), memoryFiles());
      resumed.resume("alice");
      await settle();
      expect(keys, "no automatic PATCH of the first key").toEqual([old, keys[1]]);
      expect(resumed.rows()).toMatchObject([{ key: old, status: "refused" }]);
      resumed.clear();
    } finally {
      send.mockRestore();
      writes.clear();
      copied?.close();
      tab.close();
    }
  });
});

test("a write whose kind would make another in its place under a new key ends refused instead while the close of its key cannot be recorded", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const writes = new Writes(signedIn(), tab.page(), memoryFiles());
    const keys: string[] = [];
    const send = spyOn(api, "send").mockImplementation((request, bounds) => {
      keys.push(bounds.key);
      bounds.sent?.(request);
      return Promise.reject(unreadable()) as never;
    });
    try {
      tab.ledger.refuseCloses = true;
      await listPress(writes).catch(() => {});
      await settle();
      expect(keys).toHaveLength(1);
      expect(writes.rows()).toMatchObject([
        { detail: { list: true }, key: keys[0], status: "refused" },
      ]);
    } finally {
      send.mockRestore();
      writes.clear();
      tab.close();
    }
  });
});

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

const earlierUnsubscribe: WriteRequest = {
  method: "DELETE",
  path: "/api/v1/issues/CORE-1/subscribers/planner",
};

const unsubscribeRequest: WriteRequest = {
  method: "DELETE",
  path: "/api/v2/issues/CORE-1/subscribers/planner",
};

const access: WriteRequest = {
  body: { visibility: "public" },
  method: "PUT",
  path: "/api/v2/projects/CORE/access",
};

test("a write learns from its request whether it goes under its key, and one told it does not stays so", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const writes = new Writes(signedIn(), tab.page(), memoryFiles());
    const hang = () => Promise.withResolvers<never>().promise;
    const press = (label: string, request: WriteRequest) =>
      void writes
        .run({
          detail: null,
          kind: plainWrite,
          label,
          method: request.method,
          presentation: "indicator",
          write: attemptOf(request, hang),
        })
        .catch(() => {});
    try {
      press("access", access);
      press("delivery", { ...access, path: "/api/v2/settings/delivery" });
      press("state", put);
      void writes
        .run({
          detail: null,
          keyed: false,
          kind: plainWrite,
          label: "sign out",
          method: "POST",
          presentation: "indicator",
          write: hang,
        })
        .catch(() => {});
      await settle();
      const keyedOf = (write: Write) => ({
        kept: (tab.kept(write.key) as { keyed: boolean }).keyed,
        shown: write.keyed,
      });
      expect(
        Object.fromEntries(writes.rows().map((write) => [write.label, keyedOf(write)]))
      ).toEqual({
        access: { kept: true, shown: true },
        delivery: { kept: false, shown: false },
        "sign out": { kept: false, shown: false },
        state: { kept: false, shown: false },
      });
    } finally {
      tab.close();
    }
  });
});

test("a change to /api/v2 that an earlier page sent without a key goes on under its key and promises no single write", async () => {
  await onFakeClock(async () => {
    const send = spyOn(api, "send").mockImplementation((request, bounds) => {
      bounds.sent?.(request);
      return Promise.withResolvers<never>().promise;
    });
    const tab = keptTab();
    const [recent, old] = [keyMinted(Date.now()), keyMinted(Date.now() - 1)];
    try {
      for (const key of [recent, old]) {
        keptEntry(tab, key, { status: "sending" }, access);
        tab.storage.setItem(
          `dispatch.write:${key}`,
          JSON.stringify({ ...(tab.kept(key) as object), carried: "PUT", keyed: false })
        );
      }
      pressedLongAgo(tab, old);
      const writes = new Writes(signedIn(), tab.page(), memoryFiles());
      writes.resume("alice");
      await settle();
      const rowOf = (key: string) => writes.rows().find((write) => write.key === key);
      expect(send.mock.calls.map(([, bounds]) => bounds.key)).toEqual([recent]);
      expect(rowOf(recent)).toMatchObject({ keyed: true, status: "sending", unseen: "elsewhere" });
      expect(rowOf(old)).toMatchObject({ keyed: false, status: "refused", unseen: "elsewhere" });
      expect(rowOf(old)).toHaveProperty("refusal", expect.any(SendAnewError));
    } finally {
      send.mockRestore();
      tab.close();
    }
  });
});

function keptUnsubscribe(tab: KeptTab, key: string, fields: Partial<KeptWrite> = {}): void {
  keptEntry(tab, key, { status: "sending" }, earlierUnsubscribe);
  const label = "Planner unsubscribed from CORE-1";
  tab.storage.setItem(
    `dispatch.write:${key}`,
    JSON.stringify({ ...(tab.kept(key) as object), keyed: false, label, ...fields })
  );
}

test("an unsubscribe that an earlier build kept is sent as this build's own, under its key", async () => {
  await onFakeClock(async () => {
    const send = spyOn(api, "send").mockReturnValue(Promise.withResolvers<never>().promise);
    const tab = keptTab();
    const key = keyMinted(Date.now());
    try {
      keptUnsubscribe(tab, key);
      const writes = new Writes(signedIn(), tab.page(), memoryFiles());
      writes.resume("alice");
      await settle();
      const own = {
        key,
        keyed: true,
        kind: "unsubscribe",
        label: "Unsubscribe requested for Planner from CORE-1",
      };
      expect(writes.rows()).toMatchObject([{ ...own, issue: "CORE-1", status: "sending" }]);
      expect(tab.kept(key)).toMatchObject({ ...own, request: unsubscribeRequest });
      expect(send.mock.calls.map(([request, bounds]) => [request, bounds.key])).toEqual([
        [unsubscribeRequest, key],
      ]);
    } finally {
      send.mockRestore();
      tab.close();
    }
  });
});

test("an unsubscribe that an earlier build kept long ago is kept as this build's own, may have been saved, and its Retry is a new write", async () => {
  await onFakeClock(async () => {
    const send = spyOn(api, "send").mockReturnValue(Promise.withResolvers<never>().promise);
    const tab = keptTab();
    const key = keyMinted(Date.now());
    const takenUp = (): Writes => {
      const writes = new Writes(signedIn(), tab.page(), memoryFiles());
      writes.resume("alice");
      return writes;
    };
    try {
      keptUnsubscribe(tab, key);
      pressedLongAgo(tab, key);
      for (const writes of [takenUp(), takenUp()]) {
        expect(row(writes)).toMatchObject({ key, kind: "unsubscribe", status: "refused" });
        expect(row(writes)).toHaveProperty("refusal", expect.any(SendAnewError));
        expect(tab.kept(key)).toMatchObject({ kind: "unsubscribe", request: unsubscribeRequest });
      }
      const writes = takenUp();
      writes.retry(row(writes)?.id ?? 0);
      await settle();
      const anew = row(writes)?.key ?? "";
      expect(anew).not.toBe(key);
      expect(send.mock.calls.map(([request, bounds]) => [request, bounds.key])).toEqual([
        [unsubscribeRequest, anew],
      ]);
      expect(tab.kept(anew)).toMatchObject({ kind: "unsubscribe", request: unsubscribeRequest });
      expect(tab.kept(key)).toBeUndefined();
    } finally {
      send.mockRestore();
      tab.close();
    }
  });
});

test("an unsubscribe that an earlier build kept long ago and never sent says that it was not sent", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    try {
      keptUnsubscribe(tab, "never-out", {
        carried: null,
        sent: false,
        state: { status: "queued" },
      });
      pressedLongAgo(tab, "never-out");
      const writes = new Writes(signedIn(), tab.page(), memoryFiles());
      writes.resume("alice");
      expect(row(writes)).toMatchObject({ kind: "unsubscribe", status: "refused" });
      expect(row(writes)).toHaveProperty("refusal", expect.any(SendInterruptedError));
    } finally {
      tab.close();
    }
  });
});

const movedRequest: WriteRequest = {
  body: { words: "Keep it short." },
  method: "POST",
  path: "/api/v2/moved-writes",
};

defineWriteKind<string>({
  adopts: (kept) =>
    kept.request?.path === "/api/v1/moved-writes"
      ? {
          ...kept,
          detail: "Keep it short.",
          kind: "test-moved",
          request: movedRequest,
          unseen: "elsewhere",
        }
      : undefined,
  draft: ({ detail }) => detail,
  kept: (value): value is string => typeof value === "string",
  name: "test-moved",
});

test("a reload sends a body that a kind takes up from its earlier address under its key, and keeps for Retry one this build saved after a try under another key", async () => {
  await onFakeClock(async () => {
    const send = spyOn(api, "send").mockReturnValue(Promise.withResolvers<never>().promise);
    const tab = keptTab();
    const [moved, tried] = [keyMinted(Date.now()), keyMinted(Date.now() - 1)];
    const saved = (key: string, request: WriteRequest, fields: Partial<KeptWrite>) => {
      keptEntry(tab, key, { status: "sending" }, request);
      tab.storage.setItem(
        `dispatch.write:${key}`,
        JSON.stringify({ ...(tab.kept(key) as object), keyed: true, ...fields })
      );
    };
    try {
      saved(moved, { ...movedRequest, path: "/api/v1/moved-writes" }, {});
      saved(tried, patch, { unseen: "elsewhere" });
      const writes = new Writes(signedIn(), tab.page(), memoryFiles());
      writes.resume("alice");
      await settle();
      const rowOf = (key: string) => writes.rows().find((write) => write.key === key);
      expect(send.mock.calls.map(([request, bounds]) => [request.path, bounds.key])).toEqual([
        [movedRequest.path, moved],
      ]);
      expect(rowOf(moved)).toMatchObject({
        kind: "test-moved",
        status: "sending",
        unseen: "elsewhere",
      });
      expect(rowOf(tried)).toMatchObject({ kind: "write", status: "refused", unseen: "elsewhere" });
    } finally {
      send.mockRestore();
      tab.close();
    }
  });
});

test("a reader of one subject is told of the changes of its subject's writes alone, and reads them in press order", async () => {
  const writes = new Writes(signedIn(), keptTab().page(), memoryFiles());
  const refusers = new Map<string, (refusal: Error) => void>();
  const press = (label: string, subject: string): Promise<unknown> => {
    const answer = Promise.withResolvers<unknown>();
    refusers.set(label, answer.reject);
    return writes
      .run({
        detail: null,
        kind: plainWrite,
        label,
        method: "PATCH",
        presentation: "indicator",
        subject,
        write: attemptOf(patch, () => answer.promise),
      })
      .catch((refusal: unknown) => refusal);
  };
  let toldOfA = 0;
  let toldOfEvery = 0;
  const stopA = writes.subscribe(() => {
    toldOfA += 1;
  }, [{ subject: "a" }]);
  const stopEvery = writes.subscribe(() => {
    toldOfEvery += 1;
  });
  try {
    const pressedB = press("B", "b");
    expect(toldOfA).toBe(0);
    expect(toldOfEvery).toBeGreaterThan(0);
    expect(writes.picked({ subject: "a" })).toEqual([]);
    void press("A1", "a");
    void press("A2", "a");
    const ofA = writes.picked({ subject: "a" });
    expect(ofA.map(({ label }) => label)).toEqual(["A1", "A2"]);
    const toldBefore = toldOfA;
    expect(toldBefore).toBeGreaterThan(0);

    refusers.get("B")?.(verdict);
    expect(await pressedB).toBe(verdict);
    expect(writes.picked({ subject: "b" })).toMatchObject([{ label: "B", status: "refused" }]);
    expect(toldOfA).toBe(toldBefore);
    expect(writes.picked({ subject: "a" })).toBe(ofA);

    refusers.get("A1")?.(verdict);
    await settle();
    expect(toldOfA).toBeGreaterThan(toldBefore);
    expect(writes.picked({ subject: "a" }).map(({ label, status }) => [label, status])).toEqual([
      ["A1", "refused"],
      ["A2", "sending"],
    ]);
  } finally {
    stopA();
    stopEvery();
    writes.clear();
  }
});

const namedWrite = defineWriteKind<{ readonly name: readonly string[] }>({
  kept: (value): value is { readonly name: readonly string[] } =>
    typeof value === "object" && value !== null && "name" in value,
  name: "test-named",
  named: ({ name }) => name,
});

test("a reader of a name's prefix reads each write named under it, and hears of one that moves in or out", async () => {
  const writes = new Writes(signedIn(), keptTab().page(), memoryFiles());
  const refused = [["x", "1"], ["x", "2"], ["y"]].map((name) =>
    writes
      .run({
        detail: { name },
        kind: namedWrite,
        label: name.join("/"),
        method: "PATCH",
        presentation: "indicator",
        write: attemptOf(patch, () => Promise.reject(verdict)),
      })
      .catch((refusal: unknown) => refusal)
  );
  expect(await Promise.all(refused)).toEqual([verdict, verdict, verdict]);
  const labels = (pick: WritePick) => writes.picked(pick).map(({ label }) => label);
  expect({
    any: labels({ under: [] }),
    named: labels({ named: ["x", "1"] }),
    x: labels({ under: ["x"] }),
    y: labels({ under: ["y"] }),
  }).toEqual({ any: ["x/1", "x/2", "y"], named: ["x/1"], x: ["x/1", "x/2"], y: ["y"] });
  const told = { x: 0, y: 0 };
  const stopX = writes.subscribe(() => {
    told.x += 1;
  }, [{ under: ["x"] }]);
  const stopY = writes.subscribe(() => {
    told.y += 1;
  }, [{ under: ["y"] }]);
  try {
    const [moved] = writes.picked({ named: ["x", "1"] });
    writes.amend(moved?.id ?? 0, namedWrite, () => ({ name: ["y", "1"] }));
    expect({ told, x: labels({ under: ["x"] }), y: labels({ under: ["y"] }) }).toEqual({
      told: { x: 1, y: 1 },
      x: ["x/2"],
      y: ["x/1", "y"],
    });
  } finally {
    stopX();
    stopY();
    writes.clear();
  }
});

test("what a page does once for a write is done once over a reload, and once more for a new refusal", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const refusal = { code: "FORBIDDEN", kind: "api", message: "not now", status: 403 } as const;
    const sent = recordedKeys(() =>
      Promise.resolve(
        new Response(JSON.stringify({ code: "FORBIDDEN", error: "still not" }), {
          headers: { "Content-Type": "application/json" },
          status: 403,
        })
      )
    );
    try {
      const before = resuming(tab, "a-key", { refusal, status: "refused" });
      const id = row(before)?.id ?? 0;
      expect(before.once(id, "for its refusal")).toBe(true);
      expect(before.once(id, "for its refusal")).toBe(false);
      expect(before.once(id, "for its body")).toBe(true);
      await settle();

      const after = new Writes(signedIn(), tab.page(), memoryFiles());
      after.resume("alice");
      const again = row(after)?.id ?? 0;
      expect(after.once(again, "for its refusal")).toBe(false);

      after.retry(again);
      await settle();
      expect(sent.keys).toHaveLength(1);
      expect(row(after)).toMatchObject({ refusal: { message: "still not" }, status: "refused" });
      expect(after.once(again, "for its body")).toBe(false);
      expect(after.once(again, "for its refusal")).toBe(true);
    } finally {
      sent.restore();
      tab.close();
    }
  });
});
