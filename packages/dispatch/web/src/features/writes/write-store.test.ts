import { afterEach, beforeEach, expect, jest, spyOn, test } from "bun:test";
import {
  DISPATCH_LOGIN_CHANGED,
  IDEMPOTENCY_KEY_TTL_MS,
} from "@legion/contracts/dispatch-api-constants";
import { QueryClient, QueryObserver } from "@tanstack/react-query";

import { onFakeClock, settle } from "../../__tests__/fake-clock";
import {
  type KeptTab,
  keptTab,
  keyMinted,
  type MemoryFiles,
  memoryFiles,
  pressedLongAgo,
  UnloadTarget,
} from "../../__tests__/kept-sends-harness";
import { requestPath } from "../../__tests__/request-path";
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
import { DELETE_CHANGE_NOT_SAVED } from "../artifacts/document-delete-write";
import { unsubscribeWrite } from "../issue/unsubscribe-write";
import {
  KEYED_SEND_ATTEMPT_MS,
  OneRequestPerWriteError,
  refusedByDispatch,
  SEND_DEADLINE_MS,
  SendAnewError,
  SendExpiredError,
  SendInterruptedError,
  SendStoppedError,
  WriteBoundError,
  WriteConfirmationRequiredError,
  WriteDiscardedError,
} from "./keyed-write";
import type { WritePick } from "./write-groups";
import "./kinds";
import { KEPT_SEND_RESUME_MS, type KeptState, type KeptWrite } from "./write-storage";
<<<<<<< branch
import { canRetryWrite, defineWriteKind, plainWrite, type Write, Writes } from "./write-store";
||||||| below both
import { defineWriteKind, plainWrite, type Write, Writes } from "./write-store";
=======
import { defineWriteKind, lastMadeOf, plainWrite, type Write, Writes } from "./write-store";
>>>>>>> main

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

function resentToNothing(
  writes: Writes,
  request: WriteRequest,
  code: string,
  kind: typeof plainWrite | typeof unsubscribeWrite.kind = plainWrite
) {
  let attempts = 0;
  const result = writes.run({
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
  return { attempts: () => attempts, result };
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

function uploadWrite(writes: Writes, file: File, answer: () => Promise<unknown>): Promise<unknown> {
  return writes.run({
    detail: null,
    file,
    kind: plainWrite,
    label: `Upload of ${file.name}`,
    method: "POST",
    presentation: "indicator",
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

test("a retried upload whose file is not kept moves its key and is kept nowhere", async () => {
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
      expect(tab.kept(old)).toBeUndefined();
      expect(tab.kept(next)).toBeUndefined();
      expect(files.rows.has(old)).toBe(false);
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

const legacyDeletes = [
  { kind: "write", detail: null },
  { kind: "document-delete", detail: { id: "notes", recoverable: false, deleteCount: 0 } },
].flatMap((fixture) =>
  (["permanent", "recoverable", "stopped"] as const).map((comparison) => ({
    ...fixture,
    comparison,
  }))
);

test.each(legacyDeletes)(
  "a sent legacy $kind Delete keeps unknown count through $comparison recovery",
  async ({ kind, detail, comparison }) => {
    const { tab, writes } = storeOf();
    const key = "legacy-delete";
    tab.storage.setItem(
      `dispatch.write:${key}`,
      JSON.stringify({
        version: 1,
        key,
        kind,
        detail,
        login: "alice",
        label: "Delete Notes",
        presentation: "indicator",
        target: null,
        pressedAt: Date.now(),
        sent: true,
        carried: "DELETE",
        request: { method: "DELETE", path: "/api/v1/artifacts/notes" },
        state: { status: "late", stopping: comparison === "stopped" },
      })
    );
    const startup = Promise.withResolvers<Response>();
    const live = Promise.withResolvers<Response>();
    const readText = {
      method: "GET",
      path: "/api/v1/artifacts/notes/text",
      cache: "no-store",
    } as const;
    const requests: { method: string; path: string; cache: RequestCache | undefined }[] = [];
    const wires: { headers: Headers; saved: unknown }[] = [];
    const receive = async (input: RequestInfo | URL, init?: RequestInit) => {
      const method = init?.method ?? "GET";
      const path = requestPath(input, method);
      requests.push({ method, path, cache: init?.cache });
      if (method === "GET" && path === readText.path)
        return requests.length === 1 ? startup.promise : live.promise;
      if (method === "DELETE" && path === "/api/v1/artifacts/notes") {
        wires.push({ headers: new Headers(init?.headers), saved: tab.kept(key) });
        return new Response(null, { status: 204 });
      }
      throw new Error(`Unexpected ${method} ${path}`);
    };
    const fetch = spyOn(globalThis, "fetch").mockImplementation(
      Object.assign(receive, { preconnect: globalThis.fetch.preconnect })
    );
    try {
      writes.resume("alice");
      await settle();
      const notice = row(writes);
      if (notice === undefined) throw new Error("The saved Delete did not leave a notice.");
      expect(notice).toMatchObject({ key, resumed: true, status: "refused" });
      const approval = { recoverable: false, deleteCount: null };
      if (comparison === "stopped") {
        expect(requests).toEqual([]);
        expect(tab.kept(key)).toMatchObject({ phase: "X", revoked: "stop", approval });
      } else {
        expect(requests).toEqual([readText]);
        expect(tab.kept(key)).toMatchObject({
          version: 2,
          phase: "U",
          approval,
          priorPossible: true,
        });
      }

      startup.resolve(Response.json({ document_delete: false, delete_count: 41 }));
      await settle();
      expect(row(writes)).toMatchObject({ id: notice.id, key, status: "refused" });
      const afterStartup = tab.storage.getItem(`dispatch.write:${key}`);
      expect(afterStartup).not.toBeNull();
      writes.holdFor("alice");
      expect(writes.stop(notice.id)).toBe(false);
      writes.release("alice");
      writes.resolveManagedHold("alice", writes.managedHold("alice"), "alice");
      await settle();
      const startupRequests = comparison === "stopped" ? [] : [readText];
      expect(requests).toEqual(startupRequests);
      expect(tab.storage.getItem(`dispatch.write:${key}`)).toBe(afterStartup);

      writes.retry(notice.id);
      await settle();
      if (comparison === "stopped") {
        expect(requests).toEqual([]);
        expect(tab.storage.getItem(`dispatch.write:${key}`)).toBe(afterStartup);
        return;
      }
      expect(requests).toEqual([readText, readText]);
      expect(wires).toEqual([]);
      expect(tab.kept(key)).toMatchObject({ key, approval });

      live.resolve(
        Response.json({ document_delete: comparison === "recoverable", delete_count: 97 })
      );
      await settle();
      if (comparison === "recoverable") {
        expect(requests).toEqual([readText, readText]);
        expect(wires).toEqual([]);
        const changed = row(writes);
        expect(changed).toMatchObject({ id: notice.id, key, status: "refused" });
        if (changed?.status !== "refused")
          throw new Error("The mode change did not leave a refusal.");
        expect(changed.refusal.message).toMatch(/confirm Delete again/i);
        expect(canRetryWrite(changed.refusal)).toBe(false);
        expect(tab.kept(key)).toMatchObject({
          key,
          approval,
          outcome: { kind: "changed", observed: { recoverable: true, deleteCount: 97 } },
        });
      } else {
        expect(requests).toMatchObject([
          readText,
          readText,
          { method: "DELETE", path: "/api/v1/artifacts/notes" },
        ]);
        expect(wires).toHaveLength(1);
        expect(wires[0]?.headers.get("Dispatch-Login")).toBe("alice");
        expect(wires[0]?.headers.get("Dispatch-Web-Capabilities")?.split(",")).toContain(
          "document-delete"
        );
        expect(wires[0]?.headers.get("Idempotency-Key")).toBeNull();
        expect(wires[0]?.saved).toMatchObject({ key, phase: "S", approval });
        expect(row(writes)).toBeUndefined();
        expect(tab.kept(key)).toBeUndefined();
      }
    } finally {
      writes.clear();
      startup.resolve(Response.json({ document_delete: false, delete_count: 41 }));
      live.resolve(Response.json({ document_delete: false, delete_count: 97 }));
      await settle();
      fetch.mockRestore();
      tab.close();
    }
  }
);

test.each(["alice", "bob", null])(
  "an outdated identity result (%j) cannot alter a new Delete hold",
  async (identity) => {
    const { tab, writes } = storeOf();
    const requests: string[] = [];
    const receive = async (path: RequestInfo | URL, init?: RequestInit) => {
      requests.push(`${init?.method ?? "GET"} ${requestPath(path, init?.method)}`);
      return init?.method === "DELETE"
        ? new Response(null, { status: 204 })
        : Response.json({ document_delete: true, delete_count: 7 });
    };
    const fetch = spyOn(globalThis, "fetch").mockImplementation(
      Object.assign(receive, { preconnect: globalThis.fetch.preconnect })
    );
    try {
      writes.holdFor("alice");
      const old = writes.managedHold("alice");
      const press = writes.confirmDocumentDelete({
        id: "notes",
        label: "Delete Notes",
        approval: { recoverable: true, deleteCount: 7 },
      });
      const key = row(writes)?.key ?? "";
      const raw = tab.storage.getItem(`dispatch.write:${key}`);
      expect(JSON.parse(raw ?? "null")).toMatchObject({ phase: "N", turn: 1 });
      writes.holdFor("alice");
      const current = writes.managedHold("alice");
      expect(current).not.toBe(old);
      writes.release("alice");
      writes.resolveManagedHold("alice", old, identity);
      writes.resolveManagedHold("alice", current, undefined);
      await settle();
      expect(tab.storage.getItem(`dispatch.write:${key}`)).toBe(raw);
      expect(requests).toEqual([]);
      writes.resolveManagedHold("alice", current, "alice");
      await press.settled;
      expect(requests).toEqual([
        "GET /api/v1/artifacts/notes/text",
        "DELETE /api/v1/artifacts/notes",
      ]);
    } finally {
      writes.clear();
      fetch.mockRestore();
      tab.close();
    }
  }
);

test("closing after a Delete went on the wire restores uncertainty without sending again", async () => {
  const { tab, writes } = storeOf();
  const cold = storeOf();
  const reply = Promise.withResolvers<Response>();
  const requests: string[] = [];
  const receive = async (path: RequestInfo | URL, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    requests.push(`${method} ${requestPath(path, method)}`);
    return method === "DELETE"
      ? reply.promise
      : Response.json({ document_delete: true, delete_count: 7 });
  };
  const fetch = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(receive, { preconnect: globalThis.fetch.preconnect })
  );
  try {
    const press = writes.confirmDocumentDelete({
      id: "notes",
      label: "Delete Notes",
      owner: { kind: "issue", key: "CORE-1" },
      approval: { recoverable: true, deleteCount: 7 },
    });
    void press.settled.catch(() => {});
    await settle();
    const expected = ["GET /api/v1/artifacts/notes/text", "DELETE /api/v1/artifacts/notes"];
    expect(requests).toEqual(expected);
    writes.closeDocumentDelete(press.id);
    const name = `dispatch.write:${row(writes)?.key}`;
    const raw = tab.storage.getItem(name);
    if (raw === null) throw new Error("The closed sending record is missing.");
    expect(JSON.parse(raw)).toMatchObject({ phase: "S", wireRevision: 1, revoked: "cancel" });
    cold.tab.storage.setItem(name, raw);
    cold.writes.resume("alice");
    await settle();
    expect(JSON.parse(cold.tab.storage.getItem(name) ?? "null")).toMatchObject({
      phase: "U",
      wireRevision: 1,
      priorPossible: true,
      revoked: "cancel",
    });
    expect(row(cold.writes)).toMatchObject({ status: "refused", sent: true, claimed: false });
    expect(requests).toEqual(expected);
  } finally {
    reply.resolve(new Response(null, { status: 204 }));
    await settle();
    writes.clear();
    cold.writes.clear();
    fetch.mockRestore();
    tab.close();
    cold.tab.close();
  }
});

test("a Delete's row stays kept when the tab cannot save its next step, and a new page resumes its last saved step", async () => {
  const { tab, writes } = storeOf();
  const cold = storeOf();
  const reply = Promise.withResolvers<Response>();
  const receive = async (_path: RequestInfo | URL, init?: RequestInit) =>
    (init?.method ?? "GET") === "DELETE"
      ? reply.promise
      : Response.json({ document_delete: true, delete_count: 7 });
  const fetch = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(receive, { preconnect: globalThis.fetch.preconnect })
  );
  try {
    const press = writes.confirmDocumentDelete({
      id: "notes",
      label: "Delete Notes",
      owner: { kind: "issue", key: "CORE-1" },
      approval: { recoverable: true, deleteCount: 7 },
    });
    void press.settled.catch(() => {});
    await settle();
    expect(row(writes)).toMatchObject({ status: "sending", stored: true });
    const name = `dispatch.write:${row(writes)?.key}`;
    const denied = spyOn(tab.storage, "setItem").mockImplementation(() => {
      throw new DOMException("Storage full.", "QuotaExceededError");
    });
    try {
      writes.closeDocumentDelete(press.id);
      await settle();
    } finally {
      denied.mockRestore();
    }
    expect(row(writes)).toMatchObject({ status: "refused", stored: true });
    await expect(press.settled).rejects.toThrow(DELETE_CHANGE_NOT_SAVED);
    const raw = tab.storage.getItem(name);
    if (raw === null) throw new Error("The Delete's last saved step is missing.");
    const saved: unknown = JSON.parse(raw);
    expect(saved).toMatchObject({ phase: "S" });
    expect(saved).not.toHaveProperty("revoked");
    cold.tab.storage.setItem(name, raw);
    cold.writes.resume("alice");
    await settle();
    expect(row(cold.writes)).toMatchObject({ key: row(writes)?.key, stored: true });
  } finally {
    reply.resolve(new Response(null, { status: 204 }));
    await settle();
    writes.clear();
    cold.writes.clear();
    fetch.mockRestore();
    tab.close();
    cold.tab.close();
  }
});

test("a canceled first Delete that cannot be pruned does not offer Retry", async () => {
  const { writes, tab } = storeOf();
  const denied = spyOn(tab.storage, "removeItem").mockImplementation(() => {
    throw new DOMException("Storage denied.", "SecurityError");
  });
  try {
    writes.holdFor("alice");
    const press = writes.confirmDocumentDelete({
      id: "notes",
      label: "Delete Notes",
      approval: { recoverable: true, deleteCount: 7 },
    });
    void press.settled.catch(() => {});
    const queued = row(writes);
    expect(queued).toMatchObject({ id: press.id, status: "queued", sent: false });
    writes.closeDocumentDelete(press.id);
    await settle();
    expect(tab.kept(queued?.key ?? "")).toMatchObject({
      phase: "A",
      revoked: "cancel",
      attempts: 0,
    });
    expect(denied).toHaveBeenCalledTimes(1);
    const notice = row(writes);
    if (notice?.status !== "refused") throw new Error("The kept cancellation notice is missing.");
    expect(canRetryWrite(notice.refusal)).toBe(false);
    expect(notice.refusal.message).toMatch(/confirm delete again/iu);
  } finally {
    denied.mockRestore();
    writes.clear();
    tab.close();
  }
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

test.each([["SOURCE_NOT_FOUND", "/api/v2/projects/CORE/architecture-sources/legion/arch"]])(
  "a resent DELETE answered 404 %s lands where its route says so of what is gone",
  async (code, path) => {
    await onFakeClock(async () => {
      const { writes } = storeOf();
      const remove: WriteRequest = { method: "DELETE", path };
      const { attempts, result } = resentToNothing(writes, remove, code);
      await tick(1_500);
      expect(await result).toBeNull();
      expect(attempts()).toBe(2);
      expect(writes.rows()).toEqual([]);
    });
  }
);

test("a resent document DELETE is refused before any send, since only the document's own Delete removes it", async () => {
  await onFakeClock(async () => {
    const { writes } = storeOf();
    const remove: WriteRequest = { method: "DELETE", path: "/api/v1/artifacts/artifact-1" };
    const { attempts, result } = resentToNothing(writes, remove, "ARTIFACT_NOT_FOUND");
    expect(await result.catch((error: unknown) => error)).toBeInstanceOf(
      WriteConfirmationRequiredError
    );
    expect(attempts()).toBe(0);
    expect(writes.rows()).toEqual([]);
  });
});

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
    ).result.catch((error: unknown) => error);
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

test("a write the reader was stopping resumes with exactly one attempt", async () => {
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
      await tick(30 * 60_000);
      expect(send).toHaveBeenCalledTimes(1);
      expect(send.mock.calls[0]?.[1]?.key).toBe(key);
      const resumed = row(after);
      expect(resumed?.status).toBe("refused");
      expect(resumed?.status === "refused" && resumed.refusal).toBeInstanceOf(SendStoppedError);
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

test.each(["refused", "made"] as const)(
  "Stop trying during sign-out keeps a %s write's answer without falling back",
  async (outcome) => {
    await onFakeClock(async () => {
      const { tab, writes } = storeOf();
      try {
        const reply = Promise.withResolvers<unknown>();
        const refusal = unreadable();
        const answer = { title: "Mine, more" };
        sends.answer(overList, () => reply.promise);
        sends.answer(overOne, async () => answer);
        const result = listPress(writes).catch((error: unknown) => error);
        await tick(SEND_DEADLINE_MS);
        const late = row(writes);
        if (late === undefined) throw new Error("The write did not start.");
        expect(late).toMatchObject({ sent: true, status: "late", stopping: false });

        writes.holdFor("alice");
        expect(writes.stop(late.id)).toBe(true);
        writes.release("alice");
        if (outcome === "refused") reply.reject(refusal);
        else reply.resolve(answer);
        await settle();

        expect(sends.calls).toEqual([overList]);
        expect(await result).toBe(outcome === "refused" ? refusal : answer);
        if (outcome === "refused") {
          expect(row(writes)).toMatchObject({
            key: late.key,
            refusal,
            sent: true,
            status: "refused",
          });
        } else {
          expect(writes.rows()).toEqual([]);
        }
      } finally {
        writes.clear();
        tab.close();
      }
    });
  }
);

test("a stopping write held for sign-out reports Dispatch's refusal without sending again", async () => {
  await onFakeClock(async () => {
    const { tab, writes } = storeOf();
    try {
      const reply = Promise.withResolvers<never>();
      const result = statusWrite(writes, () => reply.promise, { target: "CORE-1" }).catch(
        (error: unknown) => error
      );
      await tick(SEND_DEADLINE_MS);
      const late = row(writes);
      if (late === undefined) throw new Error("The write did not start.");
      expect(late).toMatchObject({ sent: true, status: "late", stopping: false });

      writes.holdFor("alice");
      expect(writes.stop(late.id)).toBe(true);
      expect(row(writes)).toMatchObject({
        signingOutElsewhere: true,
        status: "late",
        stopping: true,
      });
      reply.reject(new ApiError(429, { code: "RATE_LIMITED", error: "slow down" }));
      await settle();

      writes.release("alice");
      await tick(1_000);
      const refusal = await result;
      expect(refusal).toMatchObject({ name: "ApiError", status: 429, code: "RATE_LIMITED" });
      expect(row(writes)).toMatchObject({ key: late.key, refusal, status: "refused" });
      expect(sends.calls).toHaveLength(1);
    } finally {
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
