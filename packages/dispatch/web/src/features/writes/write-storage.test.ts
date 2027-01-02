import { expect, spyOn, test } from "bun:test";
import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts/dispatch-api-constants";

import { keptTab, keyMinted, MemoryReplayLedger } from "../../__tests__/kept-sends-harness";
import { refusedBeforeKey } from "../../__tests__/refused-before-key";
import { ApiError, type SentRequest, type WriteMethod } from "../../api/client";
import {
  endedWithoutVerdict,
  endingOf,
  notConfirmedRowNote,
  retriesUnderItsKey,
  retryCanHelp,
  retryNote,
  SendAnewError,
  SendExpiredError,
  SendInterruptedError,
  SendStoppedError,
  stoppedWriteNote,
  type Unseen,
  unseenUnderANewKey,
  writeUnderKey,
} from "./keyed-write";
import {
  KEPT_SEND_RESUME_MS,
  type KeptWrite,
  keptRefusal,
  keptRequest,
  refusalFrom,
  requestFrom,
  resumesOnItsOwn,
  WriteStorage,
} from "./write-storage";

const PRESSED_AT = 1_700_000_000_000;
const KEY = keyMinted(PRESSED_AT);

const KEYED_METHOD: WriteMethod = "PATCH";
const KEYED: SentRequest = { method: KEYED_METHOD, path: "/api/v1/issues/CORE-1" };

const kept = (key: string, fields: Partial<KeptWrite> = {}): KeptWrite => ({
  carried: KEYED_METHOD,
  detail: null,
  key,
  keyed: true,
  kind: "write",
  label: "CORE-1 set to done",
  login: "alice",
  made: "saved",
  presentation: "indicator",
  pressedAt: 1_700_000_000_000,
  request: { body: { status: "done" }, method: "PATCH", path: "/api/v1/issues/CORE-1" },
  state: { status: "sending" },
  sent: true,
  target: null,
  ...fields,
});

test("a refused row still warns on leaving if storage cannot keep it", () => {
  const tab = keptTab();
  const page = tab.page();
  const write = kept(KEY, {
    state: { status: "refused", refusal: { kind: "stopped" } },
  });
  const lackOfSpace = spyOn(tab.storage, "setItem").mockImplementation(() => {
    throw new DOMException("Storage is full", "QuotaExceededError");
  });
  try {
    expect(page.keep(write)).toBe(false);
    expect(page.load("alice")).toEqual([]);
    expect(page.holdsUnconfirmed()).toBe(true);
    lackOfSpace.mockRestore();
    expect(page.keep(write)).toBe(true);
    expect(page.holdsUnconfirmed()).toBe(false);
  } finally {
    lackOfSpace.mockRestore();
    tab.close();
  }
});

test("Discard removes the refused request even when storage cannot remove its canceled replacement", () => {
  const tab = keptTab();
  const page = tab.page();
  const canceled = `dispatch.write-retry:${KEY}`;
  const remove = tab.storage.removeItem;
  const deletes = spyOn(tab.storage, "removeItem").mockImplementation((name) => {
    if (name === canceled)
      throw new DOMException("Cannot delete the canceled retry", "UnknownError");
    remove(name);
  });
  try {
    expect(
      page.keep(kept(KEY, { state: { status: "refused", refusal: { kind: "stopped" } } }))
    ).toBe(true);
    tab.storage.setItem(canceled, "null");
    page.forget(KEY);
    expect(tab.page().load("alice")).toEqual([]);
  } finally {
    deletes.mockRestore();
    tab.close();
  }
});

test("forgetting a settled write retries a refused removal of its saved request, so nothing is left to replay while every save is refused", () => {
  const tab = keptTab();
  const page = tab.page();
  const name = `dispatch.write:${KEY}`;
  const remove = tab.storage.removeItem;
  let refused = 0;
  const deletes = spyOn(tab.storage, "removeItem").mockImplementation((item) => {
    if (item === name && refused === 0) {
      refused += 1;
      throw new DOMException("Cannot delete the saved request", "UnknownError");
    }
    remove(item);
  });
  try {
    expect(page.keep(kept(KEY))).toBe(true);
    const saves = spyOn(tab.storage, "setItem").mockImplementation(() => {
      throw new DOMException("Storage is full", "QuotaExceededError");
    });
    page.forget(KEY);
    saves.mockRestore();
    expect(refused).toBe(1);
    expect(tab.storage.getItem(name)).toBeNull();
    expect(tab.page().load("alice")).toEqual([]);
  } finally {
    deletes.mockRestore();
    tab.close();
  }
});

test("one versioned format, every write method kept, and an entry that does not parse dropped", () => {
  const tab = keptTab();
  const page = tab.page();
  const entry = (write: KeptWrite, fields: Record<string, unknown> = {}) =>
    JSON.stringify({ ...write, version: 1, ...fields });
  try {
    page.keep(kept("patch", { state: { status: "late", stopping: false } }));
    page.keep(
      kept("put", { carried: "PUT", request: { body: { until: null }, method: "PUT", path: "/x" } })
    );
    page.keep(kept("delete", { carried: "DELETE", request: { method: "DELETE", path: "/y" } }));
    expect(tab.kept("patch")).toEqual({
      ...kept("patch", { state: { status: "late", stopping: false } }),
      version: 1,
    });
    tab.storage.setItem("dispatch.write:newer", entry(kept("newer"), { version: 2 }));
    tab.storage.setItem("dispatch.write:damaged", "{");
    tab.storage.setItem("dispatch.write:moved", entry(kept("elsewhere")));
    tab.storage.setItem("dispatch.write:bobs", entry(kept("bobs", { login: "bob" })));
    tab.storage.setItem(
      "dispatch.write:get",
      entry(kept("get"), { request: { method: "GET", path: "/z" } })
    );
    tab.storage.setItem(
      "dispatch.write:unsaid",
      entry(kept("unsaid"), { state: { status: "refused" } })
    );
    tab.storage.setItem("someone-else", "{");

    const later = tab.page();
    expect(later.load("alice").map((write) => write.key)).toEqual(["patch", "put", "delete"]);
    expect(
      Array.from({ length: tab.storage.length }, (_, index) => tab.storage.key(index)).sort()
    ).toEqual([
      "dispatch.write:delete",
      "dispatch.write:patch",
      "dispatch.write:put",
      "someone-else",
    ]);
  } finally {
    tab.close();
  }
});

test("forgetting another person's writes removes the entry that was read, not the one whose key it names", () => {
  const tab = keptTab();
  try {
    const page = tab.page();
    page.keep(kept("own"));
    tab.storage.setItem(
      "dispatch.write:moved",
      JSON.stringify({ ...kept("own", { login: "bob" }), version: 1 })
    );
    page.forgetWritesOf((login) => login !== "alice");
    expect(tab.kept("moved")).toBeUndefined();
    expect(tab.kept("own")).toMatchObject({ key: "own", login: "alice" });
  } finally {
    tab.close();
  }
});

test("a missing carried is read as what the entry sent, and one that is written is read as written", () => {
  const tab = keptTab();
  const entry = (key: string, fields: Record<string, unknown>) =>
    tab.storage.setItem(
      `dispatch.write:${key}`,
      JSON.stringify({ ...kept(key), version: 1, carried: undefined, ...fields })
    );
  try {
    entry("older-sent", { sent: true });
    entry("older-unsent", { sent: false, state: { status: "queued" } });
    entry("kept-carried", { carried: "POST", request: null, sent: false });
    entry("kept-nothing", { carried: null, sent: true });

    const loaded = tab.page().load("alice");
    const carriedOf = Object.fromEntries(loaded.map((write) => [write.key, write.carried]));
    expect(carriedOf).toEqual({
      "kept-carried": "POST",
      "kept-nothing": null,
      "older-sent": "PATCH",
      "older-unsent": null,
    });
  } finally {
    tab.close();
  }
});

test("a missing keyed is read from the entry's request or carried method, and one written as written", () => {
  const tab = keptTab();
  const entry = (key: string, fields: Record<string, unknown>) =>
    tab.storage.setItem(
      `dispatch.write:${key}`,
      JSON.stringify({ ...kept(key), version: 1, keyed: undefined, ...fields })
    );
  try {
    entry("older-put", {
      request: { body: { pinned: true }, method: "PUT", path: "/api/v1/me/issues/CORE-1/state" },
    });
    entry("older-patch", {});
    entry("older-carried-delete", { carried: "DELETE", request: null, sent: false });
    entry("older-nothing", { carried: null, request: null, sent: false });
    entry("kept-unkeyed", { keyed: false, request: null, sent: false });

    const loaded = tab.page().load("alice");
    expect(Object.fromEntries(loaded.map((write) => [write.key, write.keyed]))).toEqual({
      "kept-unkeyed": false,
      "older-carried-delete": false,
      "older-nothing": true,
      "older-patch": true,
      "older-put": false,
    });
  } finally {
    tab.close();
  }
});

test("a change to /api/v2 that an earlier page sent without a key comes back as sent elsewhere, and one it sent under its key as it was", () => {
  const tab = keptTab();
  const access = {
    body: { visibility: "public" },
    method: "PUT",
    path: "/api/v2/projects/CORE/access",
  };
  const entry = (key: string, fields: Record<string, unknown>) =>
    tab.storage.setItem(
      `dispatch.write:${key}`,
      JSON.stringify({
        ...kept(key),
        carried: "PUT",
        keyed: false,
        request: access,
        version: 1,
        ...fields,
      })
    );
  try {
    entry("out", {});
    entry("stopped", { state: { refusal: { kind: "stopped" }, status: "refused" } });
    entry("refused", {
      state: {
        refusal: { code: "FORBIDDEN", kind: "api", message: "not yours", status: 403 },
        status: "refused",
      },
    });
    entry("never-out", { carried: null, sent: false, state: { status: "queued" } });
    entry("under-its-key", {
      carried: "DELETE",
      keyed: true,
      request: { method: "DELETE", path: "/api/v2/me/agent-tokens/token-1", underKey: true },
    });
    entry("reads-no-key", { request: { ...access, path: "/api/v2/settings/delivery" } });
    entry("v1", { request: { ...access, path: "/api/v1/me/state/CORE-1" } });

    const loaded = tab.page().load("alice");
    expect(
      Object.fromEntries(
        loaded.map(({ carried, key, keyed, unseen }) => [key, { carried, keyed, unseen }])
      )
    ).toEqual({
      "never-out": { carried: null, keyed: false, unseen: undefined },
      out: { carried: null, keyed: false, unseen: "elsewhere" },
      "reads-no-key": { carried: "PUT", keyed: false, unseen: undefined },
      refused: { carried: null, keyed: false, unseen: undefined },
      stopped: { carried: null, keyed: false, unseen: "elsewhere" },
      "under-its-key": { carried: "DELETE", keyed: true, unseen: undefined },
      v1: { carried: "PUT", keyed: false, unseen: undefined },
    });
  } finally {
    tab.close();
  }
});

test("unknown outcome: what a write does once it lands is read back, and a missing one as saved", () => {
  const tab = keptTab();
  const entry = (key: string, fields: Record<string, unknown>) =>
    tab.storage.setItem(
      `dispatch.write:${key}`,
      JSON.stringify({ ...kept(key), version: 1, made: undefined, ...fields })
    );
  try {
    entry("older", {});
    entry("posted", { made: "posted" });
    entry("recorded", { made: "recorded" });

    const loaded = tab.page().load("alice");
    expect(Object.fromEntries(loaded.map((write) => [write.key, write.made]))).toEqual({
      older: "saved",
      posted: "posted",
      recorded: "recorded",
    });
  } finally {
    tab.close();
  }
});

test("an upload's request is kept by its fields and made whole with its file", () => {
  const file = new File(["spec"], "spec.md");
  const body = new FormData();
  body.set("name", "spec.md");
  body.set("file", file);
  const request = keptRequest({ body, method: "POST", path: "/api/v1/issues/CORE-1/artifacts" });
  expect(request).toEqual({
    form: [
      { name: "name", value: "spec.md" },
      { file: true, name: "file" },
    ],
    method: "POST",
    path: "/api/v1/issues/CORE-1/artifacts",
  });
  expect(requestFrom(request)).toBeUndefined();
  const whole = requestFrom(request, file)?.body as FormData;
  expect(whole.get("name")).toBe("spec.md");
  expect((whole.get("file") as File).name).toBe("spec.md");
});

test("a kept refusal is rebuilt as the error it was", () => {
  const verdict = new ApiError(422, { code: "KEY_REUSED", error: "the key is used" });
  const rebuilt = refusalFrom(keptRefusal(verdict), KEY, KEYED, PRESSED_AT);
  expect(rebuilt).toBeInstanceOf(ApiError);
  expect(rebuilt).toMatchObject({ code: "KEY_REUSED", message: "the key is used" });
  expect((rebuilt as ApiError).status).toBe(422);
  expect(refusalFrom(keptRefusal(new SendStoppedError()), KEY, KEYED, PRESSED_AT)).toBeInstanceOf(
    SendStoppedError
  );
  const interrupted = refusalFrom(keptRefusal(new SendInterruptedError()), KEY, null, PRESSED_AT);
  expect(interrupted).toBeInstanceOf(SendInterruptedError);
  expect(interrupted.message).toBe(
    "Not sent: this page was closed before your message went out. Retry sends it again. If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a Retry is a new write, and it can be delivered twice."
  );
  expect(refusalFrom(keptRefusal(new Error("no route")), KEY, KEYED, PRESSED_AT)).toMatchObject({
    message: "no route",
  });
});

const READ_BACK_AT = PRESSED_AT + KEPT_SEND_RESUME_MS + 1;

test("unknown outcome: a write a reload interrupted after its keyed request went out may have been made", () => {
  const refusal = refusalFrom(
    keptRefusal(new SendInterruptedError()),
    KEY,
    { method: "POST", path: "/api/v1/asks/ask-1/answer" },
    READ_BACK_AT
  );
  expect(refusal).toBeInstanceOf(SendStoppedError);
  expect(refusal).not.toBeInstanceOf(SendInterruptedError);
  expect(refusal).not.toBeInstanceOf(SendExpiredError);
  expect(retriesUnderItsKey(refusal)).toBe(true);
  expect(
    notConfirmedRowNote(
      { keyed: true, label: "Answer to “Ship it?”", made: "saved" },
      refusal as SendStoppedError
    )
  ).toBe(
    "Not confirmed: Answer to “Ship it?” — it may have been saved. Retry sends it again. If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a Retry is a new write, and it can be saved twice."
  );
});

test("unknown outcome: a write a reload interrupted before anything went out under its key was not sent", () => {
  const refusal = refusalFrom(keptRefusal(new SendInterruptedError()), KEY, null, READ_BACK_AT);
  expect(refusal).toBeInstanceOf(SendInterruptedError);
  expect(
    refusal.message.startsWith("Not sent: this page was closed before your message went out.")
  ).toBe(true);
});

test("unknown outcome: a write a reload interrupted after its PUT went out may have been made, and promises no same-key Retry", () => {
  const refusal = refusalFrom(
    keptRefusal(new SendInterruptedError()),
    KEY,
    { method: "PUT", path: "/api/v1/asks/ask-1/hand-on" },
    READ_BACK_AT
  );
  expect(refusal).toBeInstanceOf(SendStoppedError);
  expect(refusal).not.toBeInstanceOf(SendInterruptedError);
  expect(refusal).not.toBeInstanceOf(SendExpiredError);
  expect(refusal.message).toBe(
    "Dispatch has not confirmed this change: it may have been made. A Retry sends the same change again, which is the same however often it is made."
  );
  const row = { keyed: false, label: "CORE-2 pinned", made: "saved" };
  const unsure = "Not confirmed: CORE-2 pinned — it may have been saved.";
  expect(notConfirmedRowNote(row, refusal)).toBe(
    `${unsure} A Retry sends the same change again, which is the same however often it is made.`
  );
  expect(notConfirmedRowNote({ ...row, repeatActsAgain: true }, refusal)).toBe(unsure);
});

test("unknown outcome: a write a reload interrupted after its request went out comes back expired once its key is spent", () => {
  const spent = PRESSED_AT + IDEMPOTENCY_KEY_TTL_MS;
  const refusal = refusalFrom(
    keptRefusal(new SendInterruptedError()),
    KEY,
    { method: "POST", path: "/api/v1/asks/ask-1/comments" },
    spent
  );
  expect(refusal).toBeInstanceOf(SendExpiredError);
  expect(retriesUnderItsKey(refusal)).toBe(false);
  expect(
    notConfirmedRowNote(
      { keyed: true, label: "Reply on “Ship it?”", made: "posted" },
      refusal as SendExpiredError
    )
  ).toBe(
    "Not confirmed: Reply on “Ship it?” — it may have been posted. The first try is 24 hours old or more, so a Retry is a new write. It can be posted a second time if the first try was."
  );
});

test("a write kept without a verdict comes back expired once its key has run out", () => {
  for (const kept of [
    keptRefusal(new SendStoppedError()),
    keptRefusal(new SendInterruptedError()),
  ]) {
    const spent = refusalFrom(kept, KEY, KEYED, PRESSED_AT + IDEMPOTENCY_KEY_TTL_MS);
    expect(spent).toBeInstanceOf(SendExpiredError);
    expect(spent.message).toBe(
      "Dispatch has not confirmed your message: it may have been delivered. The first try is 24 hours old or more, so a Retry is a new write. It can be delivered a second time if the first try was."
    );
    expect(
      refusalFrom(kept, KEY, KEYED, PRESSED_AT + IDEMPOTENCY_KEY_TTL_MS - 1)
    ).not.toBeInstanceOf(SendExpiredError);
  }
});

test("a kept refusal of a write that sends no key never comes back expired", () => {
  const spent = PRESSED_AT + IDEMPOTENCY_KEY_TTL_MS;
  const unkeyed: (SentRequest | null)[] = [
    { method: "PUT", path: "/api/v1/me/state/CORE-1" },
    { method: "DELETE", path: "/api/v1/me/asks/ask-1/snooze" },
    { method: "PUT", path: "/api/v2/settings/delivery" },
    null,
  ];
  for (const carried of unkeyed) {
    const stopped = refusalFrom(keptRefusal(new SendStoppedError()), KEY, carried, spent);
    expect(stopped.name).toBe("SendStoppedError");
    const interrupted = refusalFrom(keptRefusal(new SendInterruptedError()), KEY, carried, spent);
    expect(interrupted.name).toBe(carried === null ? "SendInterruptedError" : "SendStoppedError");
    if (carried !== null) {
      expect(stopped.message).toBe(
        "Dispatch has not confirmed this change: it may have been made. A Retry sends the same change again, which is the same however often it is made."
      );
      expect(interrupted.message).toBe(stopped.message);
    }
  }
});

test("a kept DELETE that went under its key promises one change until the key is spent", () => {
  const carried: SentRequest = { method: "DELETE", path: "/api/v2/me/agent-tokens/token-1" };
  const spentAt = PRESSED_AT + IDEMPOTENCY_KEY_TTL_MS;
  const kept = keptRefusal(new SendStoppedError());
  const spent = refusalFrom(kept, KEY, carried, spentAt);
  const live = refusalFrom(kept, KEY, carried, spentAt - 1);
  const elsewhere = refusalFrom(kept, KEY, carried, spentAt - 1, "elsewhere");
  const untold = refusalFrom(kept, KEY, null, spentAt - 1, undefined, carried);
  const interrupted = keptRefusal(new SendInterruptedError());
  const neverOut = refusalFrom(interrupted, KEY, null, spentAt - 1, undefined, carried);
  expect(spent).toBeInstanceOf(SendExpiredError);
  expect(retriesUnderItsKey(live)).toBe(true);
  expect(untold.message).toBe(
    "Dispatch has not confirmed this change: it may have been made. Retry sends it again. If you retry within 24 hours of the first try, Dispatch makes this change only once. After 24 hours, a Retry is a new write, so check first that nobody has made a newer change."
  );
  const noteOf = (stopped: Error) => ({
    row: notConfirmedRowNote(
      { change: true, keyed: true, label: "Agent token token-1 revoked", made: "saved" },
      stopped
    ),
    surface: stoppedWriteNote("the revoke", "made", { method: "DELETE", stopped }),
  });
  const once =
    "Retry sends it again. If you retry within 24 hours of the first try, Dispatch makes this change only once. After 24 hours, a Retry is a new write, so check first that nobody has made a newer change.";
  const anew =
    "The first try is 24 hours old or more, so a Retry is a new write. Check first that nobody has made a newer change.";
  const twice =
    "A Retry can make this change a second time, so check first that nobody has made a newer change.";
  expect({
    elsewhere: noteOf(elsewhere),
    live: noteOf(live),
    "never out": stoppedWriteNote("the revoke", "made", { method: "DELETE", stopped: neverOut }),
    spent: noteOf(spent),
    untold: noteOf(untold),
  }).toEqual({
    elsewhere: {
      row: `Not confirmed: Agent token token-1 revoked — it may have been saved. ${twice}`,
      surface: `Dispatch has not confirmed the revoke: it may have been made. ${twice}`,
    },
    live: {
      row: `Not confirmed: Agent token token-1 revoked — it may have been saved. ${once}`,
      surface: `Dispatch has not confirmed the revoke: it may have been made. ${once}`,
    },
    "never out": `Not sent: this page was closed before the revoke went out. ${once}`,
    spent: {
      row: `Not confirmed: Agent token token-1 revoked — it may have been saved. ${anew}`,
      surface: `Dispatch has not confirmed the revoke: it may have been made. ${anew}`,
    },
    untold: {
      row: `Not confirmed: Agent token token-1 revoked — it may have been saved. ${once}`,
      surface: `Dispatch has not confirmed the revoke: it may have been made. ${once}`,
    },
  });
});

const SAME_KEY =
  "Retry sends it again. If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a Retry is a new write, and it can be saved twice.";
const EXPIRED =
  "The first try is 24 hours old or more, so a Retry is a new write. It can be saved a second time if the first try was.";
const TWICE = "With a Retry, it can be saved twice.";
const OWN_WORDS = { anew: "It makes a new one.", perhaps: "It can make a new one." };

const refused =
  (status: number, code: string, beforeKey = false) =>
  () =>
    new ApiError(status, { code, error: "refused" }, undefined, undefined, beforeKey);
const ENDINGS = {
  "a 403 before the key was looked up": refused(403, "SESSION_SCOPE", true),
  "a 404 before the key was looked up": refused(404, "ISSUE_NOT_FOUND", true),
  "a 404 of the handler": refused(404, "SUBSCRIBER_NOT_FOUND"),
  "a 409 with a cut body": () => new ApiError(409, {}),
  "a 422 for a key of another write": refused(422, "KEY_REUSED"),
  "a 422 of the handler": refused(422, "COMMENT_INVALID"),
  "a stop": () => new SendStoppedError(),
  "an expired key": () => new SendExpiredError(),
};
const NOT_SAVED = { note: undefined, own: undefined };
const ANEW = { note: TWICE, own: OWN_WORDS.anew };

const LEFT_OPEN: Record<
  "nothing" | Unseen,
  Record<keyof typeof ENDINGS, { note: string | undefined; own: string | undefined }>
> = {
  elsewhere: {
    "a 403 before the key was looked up": ANEW,
    "a 404 before the key was looked up": ANEW,
    "a 404 of the handler": ANEW,
    "a 409 with a cut body": ANEW,
    "a 422 for a key of another write": ANEW,
    "a 422 of the handler": ANEW,
    "a stop": { note: TWICE, own: OWN_WORDS.perhaps },
    "an expired key": ANEW,
  },
  nothing: {
    "a 403 before the key was looked up": NOT_SAVED,
    "a 404 before the key was looked up": NOT_SAVED,
    "a 404 of the handler": NOT_SAVED,
    "a 409 with a cut body": NOT_SAVED,
    "a 422 for a key of another write": ANEW,
    "a 422 of the handler": NOT_SAVED,
    "a stop": { note: SAME_KEY, own: SAME_KEY },
    "an expired key": { note: EXPIRED, own: OWN_WORDS.anew },
  },
  "under-key": {
    "a 403 before the key was looked up": ANEW,
    "a 404 before the key was looked up": ANEW,
    "a 404 of the handler": NOT_SAVED,
    "a 409 with a cut body": ANEW,
    "a 422 for a key of another write": ANEW,
    "a 422 of the handler": NOT_SAVED,
    "a stop": { note: SAME_KEY, own: SAME_KEY },
    "an expired key": { note: EXPIRED, own: OWN_WORDS.anew },
  },
};

test.each(
  Object.entries(LEFT_OPEN).flatMap(([unseen, endings]) =>
    Object.entries(endings).map(([ending, said]) => ({ ending, said, unseen }))
  )
)(
  "with $unseen unseen, a write that ended with $ending says the same before and after a reload",
  async ({ ending, said, unseen }) => {
    let left = unseen === "nothing" ? undefined : (unseen as Unseen);
    const before = await writeUnderKey(
      () => Promise.reject(ENDINGS[ending as keyof typeof ENDINGS]()),
      KEY,
      {
        carried: null,
        leftOpen: (open) => {
          left = open;
        },
        unseen: left,
      }
    ).then(
      () => new Error("the write landed"),
      (ended: Error) => ended
    );
    const now = PRESSED_AT + (ending === "an expired key" ? IDEMPOTENCY_KEY_TTL_MS : 0);
    const stored = endedWithoutVerdict(before) ? left : undefined;
    const after = refusalFrom(keptRefusal(before), KEY, KEYED, now, stored);
    expect(retryCanHelp(after)).toBe(retryCanHelp(before));
    for (const refusal of [before, after]) {
      const open = endedWithoutVerdict(refusal);
      expect({
        note: open ? retryNote(true, refusal, "saved") : undefined,
        own: open ? retryNote(true, refusal, "saved", OWN_WORDS) : undefined,
      }).toEqual(said);
    }
  }
);

test("a refusal kept by a build that stored no place of it comes back as one a Retry can help after a doubt", () => {
  const { beforeKey, ...older } = keptRefusal(refusedBeforeKey()) as Extract<
    ReturnType<typeof keptRefusal>,
    { kind: "api" }
  >;
  expect(beforeKey).toBe(true);
  const doubted = refusalFrom(older, KEY, KEYED, PRESSED_AT, "under-key");
  expect(retryCanHelp(doubted)).toBe(true);
});

test("a change under a key says it can be made twice where a send of it stands outside that key", () => {
  const unlooked = refused(403, "SESSION_SCOPE", true);
  const twice =
    "A Retry can make this change a second time, so check first that nobody has made a newer change.";
  expect({
    "a refusal before the key was looked up": retryNote(
      true,
      endingOf(unlooked(), "under-key", KEYED),
      "saved",
      undefined,
      true
    ),
    "a stop after a send without a key": retryNote(
      true,
      endingOf(new SendStoppedError(), "elsewhere", KEYED),
      "saved",
      undefined,
      true
    ),
  }).toEqual({
    "a refusal before the key was looked up": twice,
    "a stop after a send without a key": twice,
  });
});

test("a kept 422 for a key of another write says that the write may have been made, whatever was kept with it", () => {
  const kept = keptRefusal(new ApiError(422, { code: "KEY_REUSED", error: "the key is used" }));
  for (const unseen of [undefined, "elsewhere", "under-key"] as const) {
    const refusal = refusalFrom(kept, KEY, KEYED, PRESSED_AT, unseen);
    expect(unseenUnderANewKey(refusal)).toBe("elsewhere");
    expect(retryNote(true, refusal, "saved")).toBe(TWICE);
  }
});

test("a press sent elsewhere and never under this key comes back as one whose Retry is a new write", () => {
  for (const ended of [new SendInterruptedError(), new SendStoppedError()]) {
    const refusal = refusalFrom(keptRefusal(ended), KEY, null, PRESSED_AT, "elsewhere");
    expect(refusal).toBeInstanceOf(SendAnewError);
    expect(refusal).not.toBeInstanceOf(SendExpiredError);
    expect(retryNote(true, refusal, "saved", OWN_WORDS)).toBe(OWN_WORDS.anew);
  }
});

test("a write resumes on its own only within five minutes of its press", () => {
  const now = Date.parse("2026-10-25T12:00:00Z");
  expect(resumesOnItsOwn(now, now)).toBe(true);
  expect(resumesOnItsOwn(now - KEPT_SEND_RESUME_MS, now)).toBe(true);
  expect(resumesOnItsOwn(now - KEPT_SEND_RESUME_MS - 1, now)).toBe(false);
  expect(KEPT_SEND_RESUME_MS).toBe(5 * 60_000);
});

test("clearing drops every kept write and the leave prompt with it", () => {
  const tab = keptTab();
  const unload = new EventTarget();
  const page = new WriteStorage(tab.storage, unload, tab.ledger);
  const asks = () => {
    const leaving = new Event("beforeunload", { cancelable: true });
    unload.dispatchEvent(leaving);
    return leaving.defaultPrevented;
  };
  try {
    page.keep(kept("out"));
    expect(asks()).toBe(true);
    page.clear();
    expect(tab.storage.length).toBe(0);
    expect(asks()).toBe(false);
  } finally {
    tab.close();
  }
});

test("a quiet write is kept and never raises the leave prompt", () => {
  const tab = keptTab();
  const unload = new EventTarget();
  const page = new WriteStorage(tab.storage, unload, tab.ledger);
  const asks = () => {
    const leaving = new Event("beforeunload", { cancelable: true });
    unload.dispatchEvent(leaving);
    return leaving.defaultPrevented;
  };
  try {
    page.keep(kept("mark", { presentation: "quiet" }));
    page.keep(kept("mark", { presentation: "quiet", state: { status: "late", stopping: false } }));
    expect(tab.kept("mark")).toMatchObject({ presentation: "quiet" });
    expect(asks()).toBe(false);
    page.keep(kept("status"));
    expect(asks()).toBe(true);
    page.forget("status");
    expect(asks()).toBe(false);
  } finally {
    tab.close();
  }
});

test("the storage says it holds an unconfirmed write exactly while leaving would ask", () => {
  const tab = keptTab();
  const page = new WriteStorage(tab.storage, new EventTarget(), tab.ledger);
  try {
    page.keep(kept("mark", { presentation: "quiet" }));
    const quiet = page.holdsUnconfirmed();
    page.keep(kept("status"));
    const out = page.holdsUnconfirmed();
    page.keep(kept("status", { state: { status: "refused", refusal: { kind: "stopped" } } }));
    const refused = page.holdsUnconfirmed();
    page.keep(kept("title"));
    page.forget("title");
    expect({ quiet, out, refused, landed: page.holdsUnconfirmed() }).toEqual({
      quiet: false,
      out: true,
      refused: false,
      landed: false,
    });
  } finally {
    tab.close();
  }
});

test("a failed Stop update keeps the body in a state that needs an explicit retry", () => {
  const tab = keptTab();
  let rejectNext = false;
  const refusing: Storage = {
    clear: () => tab.storage.clear(),
    getItem: (name) => tab.storage.getItem(name),
    key: (index) => tab.storage.key(index),
    get length() {
      return tab.storage.length;
    },
    removeItem: (name) => tab.storage.removeItem(name),
    setItem: (name, value) => {
      if (rejectNext) {
        rejectNext = false;
        throw new DOMException("Storage is full", "QuotaExceededError");
      }
      tab.storage.setItem(name, value);
    },
  };
  const page = new WriteStorage(refusing, new EventTarget(), tab.ledger);
  try {
    page.keep(kept("out", { state: { status: "late", stopping: false } }));
    expect(tab.kept("out")).toMatchObject({ state: { status: "late" } });
    rejectNext = true;
    expect(page.keep(kept("out", { state: { status: "late", stopping: true } }))).toBe(true);
    expect(tab.page().load("alice")).toMatchObject([
      {
        key: "out",
        state: { status: "refused", refusal: { kind: "stopped" } },
        request: kept("out").request,
      },
    ]);
  } finally {
    tab.close();
  }
});

test("a failed pending update keeps the prior request and its text", () => {
  const tab = keptTab();
  const page = tab.page();
  const request = {
    method: "POST" as const,
    path: "/api/v1/issues/CORE-1/messages",
    body: { body: "Keep these words" },
  };
  page.keep(kept("out", { request }));
  const refuse = spyOn(tab.storage, "setItem").mockImplementation(() => {
    throw new DOMException("Storage is full", "QuotaExceededError");
  });
  try {
    expect(page.keep(kept("out", { request, state: { status: "late", stopping: false } }))).toBe(
      false
    );
    expect(tab.page().load("alice")).toMatchObject([{ key: "out", request }]);
  } finally {
    refuse.mockRestore();
    tab.close();
  }
});

test("a page with no storage keeps nothing and still asks before the tab is closed", () => {
  const unload = new EventTarget();
  const page = new WriteStorage(undefined, unload, new MemoryReplayLedger());
  const asks = () => {
    const leaving = new Event("beforeunload", { cancelable: true });
    unload.dispatchEvent(leaving);
    return leaving.defaultPrevented;
  };
  page.keep(kept("out"));
  expect(asks()).toBe(true);
  expect(page.load("alice")).toEqual([]);
  page.forget("out");
  expect(asks()).toBe(false);
});

test("a page with no storage reports a close as kept, since no copy can hold what it never saved, and a retired page reports it unkept", () => {
  const ledger = new MemoryReplayLedger();
  ledger.refuseCloses = true;
  expect(new WriteStorage(undefined, new EventTarget(), ledger).closeReplays("k1")).toBe(true);
  const tab = keptTab();
  const page = tab.page();
  expect(page.closeReplays("k1")).toBe(true);
  tab.close();
  expect(page.closeReplays("k2")).toBe(false);
});

test("two copies of a tab's storage, as Duplicate Tab makes, take one replay permission once between them", async () => {
  const permit = PRESSED_AT + 0.5;
  const original = keptTab();
  const copy = keptTab(original.ledger);
  try {
    for (const tab of [original, copy]) {
      tab.storage.setItem(
        `dispatch.write-replay:${KEY}`,
        JSON.stringify({ at: permit, login: "alice" })
      );
    }
    const taken = [
      await original.page().takeReplayPermit(KEY, "alice", permit, PRESSED_AT),
      await copy.page().takeReplayPermit(KEY, "alice", permit, PRESSED_AT),
    ];
    expect(taken).toEqual([true, false]);
    expect(copy.storage.getItem(`dispatch.write-replay:${KEY}`)).toBeNull();
  } finally {
    original.close();
    copy.close();
  }
});

test("what a write was about and what was done for it are kept, and an entry without them loads", () => {
  const tab = keptTab();
  try {
    const page = tab.page();
    page.keep(kept("whole", { about: "artifact-1@3", done: ["for its body"] }));
    page.keep(kept("older"));
    expect(tab.page().load("alice")).toMatchObject([
      { about: "artifact-1@3", done: ["for its body"], key: "whole" },
      { key: "older" },
    ]);
    expect(tab.kept("older")).not.toHaveProperty("about");
    expect(tab.kept("older")).not.toHaveProperty("done");
  } finally {
    tab.close();
  }
});
