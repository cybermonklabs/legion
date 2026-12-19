import { expect, test } from "bun:test";
import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts/dispatch-api-constants";

import { keptTab, keyMinted, UnloadTarget } from "../../__tests__/kept-sends-harness";
import { ApiError, WRITE_METHODS, type WriteMethod, type WriteRequest } from "../../api/client";
import {
  notConfirmedRowNote,
  retriesUnderItsKey,
  SendExpiredError,
  SendInterruptedError,
  SendStoppedError,
} from "./keyed-write";
import { entryNames, type Shape, shape } from "./tab-storage";
import {
  KEPT_SEND_RESUME_MS,
  type KeptField,
  type KeptRefusal,
  type KeptRequest,
  type KeptState,
  type KeptWrite,
  keptRefusal,
  keptRequest,
  refusalFrom,
  requestFrom,
  resumesOnItsOwn,
  WriteStorage,
} from "./write-storage";
import {
  DEFAULT_MADE,
  DEFAULT_WRITE_WHAT,
  storageRefusedNote,
  UNREADABLE_KEEP_LABEL,
} from "./write-words";

/** `PRESSED_AT` is when this file's writes were pressed, and `KEY` the key of one pressed then. */
const PRESSED_AT = 1_700_000_000_000;
const KEY = keyMinted(PRESSED_AT);

/** What a kept write's key carried, where it carried anything: a `PATCH` goes under the write's
 *  key, and a `PUT` or a `DELETE` sends none. */
const KEYED_METHOD: WriteMethod = "PATCH";

/** One write as the store keeps it, with every field an entry carries. */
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

const SLOT = "dispatch.write:";
const keptJson = (key: string, fields: Record<string, unknown> = {}): string =>
  JSON.stringify({ ...kept(key), version: 1, ...fields });

test("one versioned format, every write method kept and read in press order", () => {
  const tab = keptTab();
  const page = tab.page();
  try {
    page.keep(kept("patch", { pressedAt: 1, state: { status: "late", stopping: false } }));
    page.keep(
      kept("put", {
        carried: "PUT",
        pressedAt: 3,
        request: { body: { until: null }, method: "PUT", path: "/x" },
      })
    );
    page.keep(
      kept("delete", { carried: "DELETE", pressedAt: 2, request: { method: "DELETE", path: "/y" } })
    );
    expect(tab.kept("patch")).toEqual({
      ...kept("patch", { pressedAt: 1, state: { status: "late", stopping: false } }),
      version: 1,
    });
    tab.storage.setItem(`${SLOT}bobs`, keptJson("bobs", { login: "bob" }));
    tab.storage.setItem("someone-else", "{");

    const later = tab.page();
    expect(later.load("alice").writes.map((write) => write.key)).toEqual([
      "patch",
      "delete",
      "put",
    ]);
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

test("an entry of another format version stays in storage as unreadable", () => {
  const tab = keptTab();
  const storageKey = `${SLOT}newer`;
  const raw = keptJson("newer", { version: 2 });
  tab.storage.setItem(storageKey, raw);
  try {
    const page = tab.page();
    const { unreadable, writes: loaded } = page.load("alice");
    expect(tab.storage.getItem(storageKey)).toBe(raw);
    expect(loaded).toEqual([]);
    expect(unreadable).toEqual([{ key: "newer", label: "CORE-1 set to done", login: "alice" }]);
  } finally {
    tab.close();
  }
});

test("an entry that does not parse or fails shape stays in storage and Discard removes that slot alone", () => {
  const tab = keptTab();
  const page = tab.page();
  const bad = {
    "bad-form": keptJson("bad-form", { request: { form: null, method: "POST", path: "/z" } }),
    "bad-field": keptJson("bad-field", {
      request: { form: [{ name: "file", file: false }], method: "POST", path: "/z" },
    }),
    damaged: "{",
    get: keptJson("get", { request: { method: "GET", path: "/z" } }),
    moved: keptJson("good"),
    "moved-again": keptJson("good", { label: "  " }),
    primitive: "42",
    array: "[]",
    unsaid: keptJson("unsaid", { state: { status: "refused" } }),
  };
  try {
    const good = kept("good");
    page.keep(good);
    for (const [key, raw] of Object.entries(bad)) tab.storage.setItem(`${SLOT}${key}`, raw);

    const { unreadable, writes: loaded } = page.load("alice");
    for (const [key, raw] of Object.entries(bad)) {
      expect(tab.storage.getItem(`${SLOT}${key}`)).toBe(raw);
    }
    expect(loaded).toEqual([good]);
    expect(
      entryNames(tab.storage, "dispatch.write:")
        .map((name) => name.slice("dispatch.write:".length))
        .sort()
    ).toEqual([...Object.keys(bad), "good"].sort());
    expect(unreadable.map(({ key }) => key).sort()).toEqual(Object.keys(bad).sort());
    expect(unreadable.find(({ key }) => key === "moved")).toEqual({
      key: "moved",
      label: good.label,
      login: "alice",
    });
    expect(unreadable.find(({ key }) => key === "moved-again")?.label).toBeUndefined();
    page.forget("moved");
    expect(tab.storage.getItem(`${SLOT}moved`)).toBeNull();
    expect(tab.storage.getItem(`${SLOT}moved-again`)).toBe(bad["moved-again"]);
    expect(page.load("alice").writes).toEqual([good]);
  } finally {
    tab.close();
  }
});

test("an entry with no login hides its label and content", () => {
  const tab = keptTab();
  const ownerless = [undefined, "", " \t", 42].map((login, index) => {
    const key = `ownerless-${index}`;
    return {
      key,
      raw: keptJson("private-embedded-key", { label: "private-label-7698", login }),
      storageKey: `${SLOT}${key}`,
    };
  });
  try {
    const page = tab.page();
    for (const { storageKey, raw } of ownerless) tab.storage.setItem(storageKey, raw);
    const { unreadable, writes: loaded } = page.load("alice");
    for (const { storageKey, raw } of ownerless) expect(tab.storage.getItem(storageKey)).toBe(raw);
    expect(loaded).toEqual([]);
    expect(unreadable).toEqual(
      ownerless.map(({ key }) => ({ key, label: undefined, login: undefined }))
    );
    expect(unreadable.map(({ label }) => label ?? UNREADABLE_KEEP_LABEL)).toEqual(
      ownerless.map(() => "A change kept by another version of Dispatch")
    );
  } finally {
    tab.close();
  }
});

test("an entry of another login is dropped even when unreadable (cannot read)", () => {
  const tab = keptTab();
  const newer = keptJson("mine", { version: 2 });
  const other = keptJson("theirs", { login: "bob", version: 2 });
  tab.storage.setItem(`${SLOT}mine`, newer);
  tab.storage.setItem(`${SLOT}theirs`, other);
  try {
    const page = tab.page();
    page.load("alice");
    expect(tab.storage.getItem(`${SLOT}mine`)).toBe(newer);
    expect(tab.storage.getItem(`${SLOT}theirs`)).toBeNull();

    tab.storage.setItem(`${SLOT}theirs`, other);
    tab.storage.setItem(`${SLOT}ownerless`, "{");
    page.keep(kept("bob-readable", { login: "bob" }));
    page.dropOtherLogins("alice");
    expect(
      entryNames(tab.storage, "dispatch.write:")
        .map((name) => name.slice("dispatch.write:".length))
        .sort()
    ).toEqual(["mine", "ownerless"]);

    page.keep(kept("alice-readable"));
    tab.storage.setItem(`${SLOT}theirs`, other);
    expect(page.dropLogin("alice").sort()).toEqual(["alice-readable", "mine", "ownerless"]);
    expect(tab.storage.getItem(`${SLOT}theirs`)).toBe(other);
  } finally {
    tab.close();
  }
});

// What a key has carried is written with every write this release keeps, as a method or as the
// `null` of a key nothing went out under, and the entries the release before this one wrote hold
// no such field. `load` is the one place those two shapes meet: a missing record is read as that
// release read it - the kept request where `sent` says one went out under the key, nothing
// otherwise - and a record that is there is read as written, so nothing after `load` has to tell
// a key that carried nothing from an entry written before the field existed.
test("a missing carried is read as what the entry sent, and one that is written is read as written", () => {
  const tab = keptTab();
  const entry = (key: string, fields: Record<string, unknown>) =>
    tab.storage.setItem(
      `dispatch.write:${key}`,
      JSON.stringify({ ...kept(key), version: 1, carried: undefined, ...fields })
    );
  try {
    // Two of the older shape, `carried` left out: one that sent its PATCH under its key, one
    // still waiting its turn, which holds only the request it would go out as.
    entry("older-sent", { sent: true });
    entry("older-unsent", { sent: false, state: { status: "queued" } });
    // Two this release wrote. The first is the write re-pressed under the key of the one it
    // replaces: nothing sent and no request of its own, while its key carried that earlier
    // press. The second is a key nothing has gone out under, kept beside a `sent` that says
    // otherwise - what is written is the record, and the reading above is never reached for it.
    entry("kept-carried", { carried: "POST", request: null, sent: false });
    entry("kept-nothing", { carried: null, sent: true });

    const loaded = tab.page().load("alice").writes;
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

// Whether a write goes under its key is kept with it (`KeptWrite.keyed`); an entry of an older
// shape holds no such field, and `load` reads one from what the entry holds: the method of its
// kept request, else what its key carried. One with neither - a write its kind makes from its
// own record, kept before anything went out - is read as the release that kept it read every
// write, as one whose Retry asks again under its key. A field that is there is read as written.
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

    const loaded = tab.page().load("alice").writes;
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

// What a write does once it lands is kept with it (`KeptWrite.made`), for the words a row says of
// it once its outcome is unknown; an entry of an older shape holds no such field, and `load` reads
// it as `saved`, the word every write said before writes named their own.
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

    const loaded = tab.page().load("alice").writes;
    expect(Object.fromEntries(loaded.map((write) => [write.key, write.made]))).toEqual({
      older: "saved",
      posted: "posted",
      recorded: "recorded",
    });
  } finally {
    tab.close();
  }
});

// An upload's form is kept by its fields, its file's place among them, and made whole again with
// the file a reload found - or not at all without one.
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

// A refusal comes back as the error it was: the reader's stop, a reload that interrupted the write
// too long ago before anything of it went out, Dispatch's verdict with its status and code, or
// another error by its message.
test("a kept refusal is rebuilt as the error it was", () => {
  const verdict = new ApiError(422, { code: "KEY_REUSED", error: "the key is used" });
  const rebuilt = refusalFrom(keptRefusal(verdict), KEY, KEYED_METHOD, PRESSED_AT);
  expect(rebuilt).toBeInstanceOf(ApiError);
  expect(rebuilt).toMatchObject({ code: "KEY_REUSED", message: "the key is used" });
  expect((rebuilt as ApiError).status).toBe(422);
  expect(
    refusalFrom(keptRefusal(new SendStoppedError()), KEY, KEYED_METHOD, PRESSED_AT)
  ).toBeInstanceOf(SendStoppedError);
  const interrupted = refusalFrom(keptRefusal(new SendInterruptedError()), KEY, null, PRESSED_AT);
  expect(interrupted).toBeInstanceOf(SendInterruptedError);
  // A Retry under the same key is made once only while Dispatch still knows the key: one later
  // than its 24 hours is a new write, and the text says so.
  expect(interrupted.message).toBe(
    "Not sent: this page was closed before your message went out. Retry sends it again. If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a Retry is a new write, and it can be delivered twice."
  );
  expect(
    refusalFrom(keptRefusal(new Error("no route")), KEY, KEYED_METHOD, PRESSED_AT)
  ).toMatchObject({
    message: "no route",
  });
});

/** A time a page reads a write back that a reload interrupted: past the five minutes in which it
 *  is made again on its own, within the key's lifetime. */
const READ_BACK_AT = PRESSED_AT + KEPT_SEND_RESUME_MS + 1;

// A write a reload interrupted after its request went out under its key may have landed: it is
// not "not sent". It comes back as one the reader stopped, whose row says Dispatch has not
// confirmed it and that it may have been made, and whose Retry asks again under the same key.
test("unknown outcome: a write a reload interrupted after its keyed request went out may have been made", () => {
  const refusal = refusalFrom(keptRefusal(new SendInterruptedError()), KEY, "POST", READ_BACK_AT);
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

// A write a reload interrupted before any request of it went out under its key never reached
// Dispatch: it alone says it was not sent, in the message's words of that.
test("unknown outcome: a write a reload interrupted before anything went out under its key was not sent", () => {
  const refusal = refusalFrom(keptRefusal(new SendInterruptedError()), KEY, null, READ_BACK_AT);
  expect(refusal).toBeInstanceOf(SendInterruptedError);
  expect(
    refusal.message.startsWith("Not sent: this page was closed before your message went out.")
  ).toBe(true);
});

// A `PUT` sends no key, so a reload that interrupted it after it went out leaves it as unknown as
// a keyed write: it may have been made. Its Retry sends the same change again, and its row
// promises no Retry under a key.
test("unknown outcome: a write a reload interrupted after its PUT went out may have been made, and promises no same-key Retry", () => {
  const refusal = refusalFrom(keptRefusal(new SendInterruptedError()), KEY, "PUT", READ_BACK_AT);
  expect(refusal).toBeInstanceOf(SendStoppedError);
  expect(refusal).not.toBeInstanceOf(SendInterruptedError);
  expect(refusal).not.toBeInstanceOf(SendExpiredError);
  expect(refusal.message).toBe(
    "Dispatch has not confirmed this change: it may have been made. A Retry sends the same change again, which is the same however often it is made."
  );
  const words = notConfirmedRowNote(
    { keyed: false, label: "Ask handed to bob", made: "made" },
    refusal as SendStoppedError
  );
  expect(words).toBe(
    "Not confirmed: Ask handed to bob — it may have been made. A Retry sends the same change again, which is the same however often it is made."
  );
});

// A write a reload interrupted after its request went out, read back once Dispatch has forgotten
// its key, keeps today's words: a Retry of it is a new write.
test("unknown outcome: a write a reload interrupted after its request went out comes back expired once its key is spent", () => {
  const spent = PRESSED_AT + IDEMPOTENCY_KEY_TTL_MS;
  const refusal = refusalFrom(keptRefusal(new SendInterruptedError()), KEY, "POST", spent);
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

// The key's lifetime runs while a refusal is kept: a write the reader stopped at hour 1, or one a
// reload interrupted then, and a page loads at hour 25 comes back expired, since Dispatch has
// forgotten its key meanwhile and a Retry of it is a new write. Nothing of that is in the entry -
// the kind kept is still `stopped` or `interrupted`, so an older release reads every entry this
// one writes - it is read from the key.
test("a write kept without a verdict comes back expired once its key has run out", () => {
  for (const kept of [
    keptRefusal(new SendStoppedError()),
    keptRefusal(new SendInterruptedError()),
  ]) {
    const spent = refusalFrom(kept, KEY, KEYED_METHOD, PRESSED_AT + IDEMPOTENCY_KEY_TTL_MS);
    expect(spent).toBeInstanceOf(SendExpiredError);
    expect(spent.message).toBe(
      "Dispatch has not confirmed your message: it may have been delivered. The first try is 24 hours old or more, so a Retry is a new write. It can be delivered a second time if the first try was."
    );
    expect(
      refusalFrom(kept, KEY, KEYED_METHOD, PRESSED_AT + IDEMPOTENCY_KEY_TTL_MS - 1)
    ).not.toBeInstanceOf(SendExpiredError);
  }
});

// A `PUT` or a `DELETE` sends no key, so Dispatch keeps nothing under one for it and making it
// again is the same change: its kept refusal comes back as it ended, however old the key is - one
// a reload interrupted after it went out as one the reader stopped, since it may have been made.
// So does one whose key carried nothing at all - a write pressed and never sent, or one re-pressed
// under a key of its own - since nothing of it ever reached Dispatch under that key: it was not
// sent.
test("a kept refusal of a write that sends no key never comes back expired", () => {
  const spent = PRESSED_AT + IDEMPOTENCY_KEY_TTL_MS;
  const unkeyed: (WriteMethod | null)[] = ["PUT", "DELETE", null];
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

// W7. A write kept for longer than five minutes is not made again on its own: the reader who made
// it may no longer mean it, and the page asks them instead.
test("a write resumes on its own only within five minutes of its press", () => {
  const now = Date.parse("2026-10-25T12:00:00Z");
  expect(resumesOnItsOwn(now, now)).toBe(true);
  expect(resumesOnItsOwn(now - KEPT_SEND_RESUME_MS, now)).toBe(true);
  expect(resumesOnItsOwn(now - KEPT_SEND_RESUME_MS - 1, now)).toBe(false);
  expect(KEPT_SEND_RESUME_MS).toBe(5 * 60_000);
});

// Signing out ends the kept writes with the session that made them: nothing of the person who has
// gone is left for the next one to resume, and the page stops asking to confirm leaving.
test("clearing drops every kept write and the leave prompt with it", () => {
  const tab = keptTab();
  const unload = new EventTarget();
  const page = new WriteStorage(tab.storage, unload);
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

// W33. A write the reader never sees - a read mark - is kept across a reload as any write is, but
// never has the browser ask before the tab is closed: nothing on screen would be lost with it.
test("a quiet write is kept and never raises the leave prompt", () => {
  const tab = keptTab();
  const unload = new EventTarget();
  const page = new WriteStorage(tab.storage, unload);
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

// A stopped write remains unconfirmed; a kept refusal from Dispatch or an interruption does not.
test("the storage says it holds an unconfirmed write exactly while leaving would ask", () => {
  const tab = keptTab();
  const unload = new UnloadTarget();
  const page = tab.page(unload);
  try {
    page.keep(kept("mark", { presentation: "quiet" }));
    expect([page.holdsUnconfirmed(), unload.asks(), unload.listeners]).toEqual([false, false, 0]);
    for (const state of [
      { status: "sending" },
      { status: "refused", refusal: { kind: "stopped" } },
    ] as const) {
      page.keep(kept("status", { state }));
      expect([page.holdsUnconfirmed(), unload.asks(), unload.listeners]).toEqual([true, true, 1]);
    }
    const refusal = keptRefusal(new ApiError(400, { error: "invalid" }));
    for (const reason of [refusal, keptRefusal(new SendInterruptedError())]) {
      page.keep(kept("status", { state: { status: "refused", refusal: reason } }));
      expect([page.holdsUnconfirmed(), unload.asks(), unload.listeners]).toEqual([false, false, 0]);
    }
  } finally {
    tab.close();
  }
});

test("a write the storage refuses leaves the record kept under that key, so a reload keeps the write", () => {
  const tab = keptTab();
  const refusing: Storage = {
    clear: () => tab.storage.clear(),
    getItem: (name) => tab.storage.getItem(name),
    key: (index) => tab.storage.key(index),
    get length() {
      return tab.storage.length;
    },
    removeItem: (name) => tab.storage.removeItem(name),
    setItem: (name, value) => {
      if (value.includes('"stopping":true')) throw new Error("QuotaExceededError");
      tab.storage.setItem(name, value);
    },
  };
  const page = new WriteStorage(refusing, new EventTarget());
  try {
    const earlier = kept("out", { state: { status: "late", stopping: false } });
    const written = page.keep(earlier);
    const storageKey = `${SLOT}out`;
    const raw = tab.storage.getItem(storageKey);
    expect(raw).not.toBeNull();
    const refused = page.keep(kept("out", { state: { status: "late", stopping: true } }));
    expect(tab.storage.getItem(storageKey)).toBe(raw);
    expect(written).toBe(true);
    expect(refused).toBe(false);
    expect(tab.page().load("alice").writes).toEqual([earlier]);
    expect(page.holds("out", () => false)).toBe(true);
  } finally {
    tab.close();
  }
});

// After a keep the browser refused, the store lets go of a record under that key that a reload
// would take the write up from and read another `carried` from: a record of the press, kept
// before anything went out under its key, would come back as a write never sent, and be made
// again under its key however long ago Dispatch forgot that key. A record a reload does not take
// up - no request, of a kind that cannot remake it - says nothing of what went out, and stays for
// its row's Discard, as does one that says what went out as the refused keep does.
test("forgetMisread lets go of a record a reload would take up and read another carried from, and of no other", () => {
  const tab = keptTab();
  const page = new WriteStorage(tab.storage, new EventTarget());
  try {
    const pressed = { carried: null, sent: false, state: { status: "queued" } } as const;
    const records = [
      kept("pressed", pressed),
      kept("bare", { ...pressed, request: null }),
      kept("remade", { ...pressed, kind: "remade", request: null }),
      kept("same"),
    ];
    for (const record of records) expect(page.keep(record)).toBe(true);
    for (const { key } of records) {
      page.forgetMisread(key, KEYED_METHOD, (kind) => kind === "remade");
    }
    expect(records.map(({ key }) => tab.storage.getItem(`${SLOT}${key}`) !== null)).toEqual([
      false,
      true,
      false,
      true,
    ]);
  } finally {
    tab.close();
  }
});

// A page with no storage at all - a browser that refuses the tab one - keeps nothing and still
// asks to confirm leaving while a write is unconfirmed: the write itself is unaffected.
test("a page with no storage keeps nothing and still asks before the tab is closed", () => {
  const unload = new EventTarget();
  const page = new WriteStorage(undefined, unload);
  const asks = () => {
    const leaving = new Event("beforeunload", { cancelable: true });
    unload.dispatchEvent(leaving);
    return leaving.defaultPrevented;
  };
  page.keep(kept("out"));
  expect(asks()).toBe(true);
  expect(page.load("alice").writes).toEqual([]);
  page.forget("out");
  expect(asks()).toBe(false);
});

test("a write whose setItem throws will not survive a reload and asks before unload even when refused", () => {
  const tab = keptTab();
  const setItem = tab.storage.setItem;
  const unload = new UnloadTarget();
  const page = tab.page(unload);
  tab.storage.setItem = () => {
    throw new Error("QuotaExceededError");
  };
  try {
    const write = kept("refused");
    const out = page.keep(write);
    page.markUnkept(write.key, !out);
    expect(unload.asks()).toBe(true);
    const refused = {
      ...write,
      state: { refusal: keptRefusal(new ApiError(400, { error: "invalid" })), status: "refused" },
    } as const;
    const stored = page.keep(refused);
    page.markUnkept(write.key, !stored);
    expect(unload.asks()).toBe(true);
    expect([out, stored, page.holdsUnconfirmed(), unload.listeners]).toEqual([
      false,
      false,
      true,
      1,
    ]);
    expect(tab.page().load("alice").writes).toEqual([]);

    tab.storage.setItem = setItem;
    expect(page.keep(refused)).toBe(true);
    expect(unload.asks()).toBe(true);
    page.markUnkept(write.key, false);
    expect([page.holdsUnconfirmed(), unload.asks(), unload.listeners]).toEqual([false, false, 0]);
    expect(tab.page().load("alice").writes).toEqual([refused]);
  } finally {
    tab.close();
  }
});

test("a page with no storage will not survive a reload and asks before unload even when refused and on letLeave", () => {
  const unload = new UnloadTarget();
  const page = new WriteStorage(undefined, unload);
  const write = kept("mark", { presentation: "quiet" });
  const written = page.keep(write);
  page.markUnkept(write.key, !written);
  expect(unload.asks()).toBe(true);
  const refused = page.keep({
    ...write,
    state: { refusal: keptRefusal(new ApiError(400, { error: "invalid" })), status: "refused" },
  });
  page.markUnkept(write.key, !refused);
  page.letLeave();
  expect(unload.asks()).toBe(true);
  expect([written, refused, page.holdsUnconfirmed(), unload.listeners]).toEqual([
    false,
    false,
    true,
    1,
  ]);
  expect(page.load("alice").writes).toEqual([]);
  page.forget(write.key);
  expect([page.holdsUnconfirmed(), unload.asks(), unload.listeners]).toEqual([false, false, 0]);
});

test("beforeunload asks for confirmation while any storage-refused write is out or refused and stops after the last lands or is discarded (will not survive a reload)", () => {
  const tab = keptTab();
  const unload = new UnloadTarget();
  const page = tab.page(unload);
  const out = kept("out");
  const refused = kept("refused", {
    state: { refusal: keptRefusal(new ApiError(400, { error: "invalid" })), status: "refused" },
  });
  try {
    tab.storage.setItem = () => {
      throw new Error("QuotaExceededError");
    };
    page.markUnkept(out.key, !page.keep(out));
    page.markUnkept(refused.key, !page.keep(refused));
    expect(tab.storage.getItem(`${SLOT}out`)).toBeNull();
    expect(tab.storage.getItem(`${SLOT}refused`)).toBeNull();
    page.forget(out.key);
    expect([page.holdsUnconfirmed(), unload.asks(), unload.listeners]).toEqual([true, true, 1]);
    page.forget("refused");
    expect([page.holdsUnconfirmed(), unload.asks(), unload.listeners]).toEqual([false, false, 0]);

    expect(storageRefusedNote("the upload", true)).toBe(
      "This browser refused to keep the upload, so a reload loses it. It is still being sent."
    );
    expect(storageRefusedNote("the upload", false)).toBe(
      "This browser refused to keep the upload, so a reload loses it."
    );
  } finally {
    tab.close();
  }
});

test("a stopped write stays kept and the sign-in link of a lapse still asks before leaving", () => {
  const tab = keptTab();
  const unload = new UnloadTarget();
  const page = tab.page(unload);
  try {
    const write = kept("stopped");
    page.keep(write);
    page.letLeave();
    expect(unload.asks()).toBe(false);

    const stopped = {
      ...write,
      state: { status: "refused", refusal: keptRefusal(new SendExpiredError()) },
    } as const;
    page.keep(stopped);
    expect(tab.kept(write.key)).toEqual({ ...stopped, version: 1 });
    expect(unload.asks()).toBe(true);
    page.keep(write);
    expect(unload.asks()).toBe(false);
    unload.dispatchEvent(new Event("pageshow"));
    expect(unload.asks()).toBe(true);
  } finally {
    tab.close();
  }
});

test("a record holds a write for reload only with a request or a kind that can resume it", () => {
  const tab = keptTab();
  const page = tab.page();
  const resumes = (kind: string) => kind === "composer-send";
  try {
    page.keep(kept("request"));
    page.keep(kept("no-request", { request: null }));
    page.keep(kept("resumable", { kind: "composer-send", request: null }));
    tab.storage.setItem(`${SLOT}other-key`, keptJson("request"));
    tab.storage.setItem(`${SLOT}unknown`, keptJson("unknown", { version: 2 }));
    expect(
      ["request", "no-request", "resumable", "other-key", "unknown", "missing"].map((key) =>
        page.holds(key, resumes)
      )
    ).toEqual([true, false, true, false, false, false]);
  } finally {
    tab.close();
  }
});

test("an unkept upload asks to leave until the store clears its warning; a settled sign-out does not", () => {
  const tab = keptTab();
  const unload = new UnloadTarget();
  const page = tab.page(unload);
  try {
    const stopped = kept("upload", {
      state: { status: "refused", refusal: keptRefusal(new SendStoppedError()) },
    });
    page.keep(stopped);
    page.keepNothing(stopped);
    page.markUnkept(stopped.key, true);
    expect(tab.kept(stopped.key)).toBeUndefined();
    page.letLeave();
    expect(unload.asks()).toBe(true);

    const quiet = kept("mark", { presentation: "quiet" });
    page.markUnkept(quiet.key, true);
    page.keepNothing(stopped, { settled: true });
    page.markUnkept(stopped.key, false);
    expect(unload.asks()).toBe(true);
    page.markUnkept(quiet.key, false);
    expect([page.holdsUnconfirmed(), unload.asks(), unload.listeners]).toEqual([false, false, 0]);

    page.keep(stopped);
    page.markUnkept(quiet.key, true);
    page.clear();
    expect([page.holdsUnconfirmed(), unload.asks(), unload.listeners]).toEqual([false, false, 0]);
    page.keep(stopped);
    page.markUnkept(quiet.key, true);
    page.retire();
    expect([page.holdsUnconfirmed(), unload.asks(), unload.listeners]).toEqual([false, false, 0]);
    expect(page.keep(stopped)).toBe(false);
  } finally {
    tab.close();
  }
});

// The v1 reader from 669056757adbf3021f6be5efacac29497f17d707. Keep its shapes and
// request reconstruction independent of the current parser to test rollback.
const rollbackRefusalShape = shape.either(
  shape.record({ kind: shape.oneOf("interrupted", "stopped") }),
  shape.record({
    code: shape.nullable(shape.string),
    kind: shape.oneOf("api"),
    message: shape.string,
    status: shape.number,
  }),
  shape.record({ kind: shape.oneOf("error"), message: shape.string })
) satisfies Shape<KeptRefusal>;

const rollbackStateShape = shape.either(
  shape.record({ status: shape.oneOf("queued", "sending") }),
  shape.record({ status: shape.oneOf("late"), stopping: shape.boolean }),
  shape.record({ refusal: rollbackRefusalShape, status: shape.oneOf("refused") })
) satisfies Shape<KeptState>;

const rollbackFieldShape = shape.either(
  shape.record({ name: shape.string, value: shape.string }),
  shape.record({ file: shape.oneOf(true), name: shape.string })
) satisfies Shape<KeptField>;

const rollbackRequestShape = shape.either(
  shape.record({
    form: shape.array(rollbackFieldShape),
    method: shape.oneOf(...WRITE_METHODS),
    path: shape.string,
  }),
  shape.record({ body: shape.unknown, method: shape.oneOf(...WRITE_METHODS), path: shape.string })
) satisfies Shape<KeptRequest>;

const rollbackEntryShape = shape.record({
  carried: shape.optional(shape.nullable(shape.oneOf(...WRITE_METHODS))),
  detail: shape.unknown,
  issue: shape.optional(shape.nullable(shape.string)),
  key: shape.string,
  keyed: shape.optional(shape.boolean),
  kind: shape.string,
  label: shape.string,
  login: shape.string,
  presentation: shape.oneOf("composer", "indicator", "quiet"),
  pressedAt: shape.number,
  request: shape.nullable(rollbackRequestShape),
  sent: shape.boolean,
  state: rollbackStateShape,
  target: shape.nullable(shape.string),
  version: shape.oneOf(1),
});

function rollbackRequestFrom(kept: KeptRequest, file?: File): WriteRequest | undefined {
  if (!("form" in kept)) return kept;
  const body = new FormData();
  for (const field of kept.form) {
    if ("value" in field) body.append(field.name, field.value);
    else if (file === undefined) return undefined;
    else body.append(field.name, file);
  }
  return { body, method: kept.method, path: kept.path };
}

/*
 * Captured from 6fe28d84, whose parser matches the deployed 27e1d7d4. From packages/dispatch:
 *
 * bun -e 'import { WriteStorage } from "./web/src/features/writes/write-storage"; const m = new Map<string, string>(); const s: Storage = { clear: () => m.clear(), getItem: (k) => m.get(k) ?? null, key: (i) => [...m.keys()][i] ?? null, get length() { return m.size; }, removeItem: (k) => { m.delete(k); }, setItem: (k, v) => { m.set(k, String(v)); } }; const ws = new WriteStorage(s, new EventTarget()); ws.keep({ carried: "PATCH", detail: null, issue: "CORE-1", key: "01939000-0000-7abc-9def-0123456789ab", keyed: true, kind: "write", label: "CORE-1 set to done", login: "alice", presentation: "indicator", pressedAt: 1700000000000, request: { body: { status: "done" }, method: "PATCH", path: "/api/v1/issues/CORE-1" }, sent: true, state: { status: "sending" }, target: null }); console.log([...m.entries()][0]);'
 *
 * bun capture-kept.ts (in a scratch copy, in packages/dispatch):
 * import { WriteStorage } from "./web/src/features/writes/write-storage";
 * const m = new Map<string, string>(); const s: Storage = { clear: () => m.clear(), getItem: (k) => m.get(k) ?? null, key: (i) => [...m.keys()][i] ?? null, get length() { return m.size; }, removeItem: (k) => { m.delete(k); }, setItem: (k, v) => { m.set(k, String(v)); } }; const ws = new WriteStorage(s, new EventTarget()); const base = { carried: null, detail: null, issue: null, keyed: true, login: "alice", presentation: "indicator", pressedAt: 1700000000000, sent: false, target: null } as const; ws.keep({ ...base, carried: "POST", key: "01939000-0000-7abc-9def-0123456789a1", kind: "upload", label: "Upload of spec.md", request: { form: [{ name: "summary", value: "first" }, { file: true, name: "file" }], method: "POST", path: "/api/v1/issues/CORE-1/artifacts" }, sent: true, state: { status: "sending" } } as never); ws.keep({ ...base, carried: "POST", key: "01939000-0000-7abc-9def-0123456789a2", kind: "upload", label: "Upload of spec.md", request: { form: [{ name: "summary", value: "first" }, { file: true, name: "file" }], method: "POST", path: "/api/v1/issues/CORE-1/artifacts" }, sent: true, state: { refusal: { kind: "stopped" }, status: "refused" } } as never); ws.keep({ ...base, carried: "PATCH", key: "01939000-0000-7abc-9def-0123456789a3", kind: "write", label: "CORE-1 set to done", request: { body: { status: "done" }, method: "PATCH", path: "/api/v1/issues/CORE-1" }, sent: true, state: { refusal: { kind: "stopped" }, status: "refused" } } as never); ws.keep({ ...base, key: "01939000-0000-7abc-9def-0123456789a4", kind: "composer-send", label: "Message", presentation: "composer", request: null, detail: { mutationKey: "x" }, state: { status: "queued" } } as never); for (const [k, v] of m) console.log(k + "\t" + v);
 *
 * bun capture-kept-2.ts:
 * import { WriteStorage } from "./web/src/features/writes/write-storage";
 * const m = new Map<string, string>(); const s: Storage = { clear: () => m.clear(), getItem: (k) => m.get(k) ?? null, key: (i) => [...m.keys()][i] ?? null, get length() { return m.size; }, removeItem: (k) => { m.delete(k); }, setItem: (k, v) => { m.set(k, String(v)); } }; const ws = new WriteStorage(s, new EventTarget()); const w = (n: string, state: unknown, sent = true) => ({ carried: sent ? "PATCH" : null, detail: null, issue: null, keyed: true, login: "alice", presentation: "indicator", pressedAt: 1700000000000, sent, target: null, key: "01939000-0000-7abc-9def-01234567890" + n, kind: "write", label: "CORE-1 set to done", request: { body: { status: "done" }, method: "PATCH", path: "/api/v1/issues/CORE-1" }, state }) as never; ws.keep(w("b", { status: "queued" }, false)); ws.keep(w("c", { status: "late", stopping: false })); ws.keep(w("d", { status: "late", stopping: true })); ws.keep(w("e", { refusal: { kind: "interrupted" }, status: "refused" })); ws.keep(w("f", { refusal: { code: "INVALID_STATE", kind: "api", message: "status is invalid", status: 400 }, status: "refused" })); ws.keep(w("0", { refusal: { kind: "error", message: "Failed to fetch" }, status: "refused" })); for (const [k, v] of m) console.log(k + "\t" + v);
 *
 * bun capture-kept-3.ts:
 * import { WriteStorage } from "./web/src/features/writes/write-storage";
 * const m = new Map<string, string>(); const s: Storage = { clear: () => m.clear(), getItem: (k) => m.get(k) ?? null, key: (i) => [...m.keys()][i] ?? null, get length() { return m.size; }, removeItem: (k) => { m.delete(k); }, setItem: (k, v) => { m.set(k, String(v)); } }; const ws = new WriteStorage(s, new EventTarget()); ws.keep({ carried: "DELETE", detail: null, issue: null, keyed: false, login: "alice", presentation: "indicator", pressedAt: 1700000000000, sent: true, target: null, key: "01939000-0000-7abc-9def-0123456789b1", kind: "write", label: "Ask brought back now", request: { method: "DELETE", path: "/api/v1/me/asks/ask-1/snooze" }, state: { status: "sending" } } as never); for (const [k, v] of m) console.log(k + "\t" + v);
 */
const ROLLBACK_BYTES = [
  '{"carried":"PATCH","detail":null,"issue":"CORE-1","key":"01939000-0000-7abc-9def-0123456789ab","keyed":true,"kind":"write","label":"CORE-1 set to done","login":"alice","presentation":"indicator","pressedAt":1700000000000,"request":{"body":{"status":"done"},"method":"PATCH","path":"/api/v1/issues/CORE-1"},"sent":true,"state":{"status":"sending"},"target":null,"version":1}',
  '{"carried":"POST","detail":null,"issue":null,"keyed":true,"login":"alice","presentation":"indicator","pressedAt":1700000000000,"sent":true,"target":null,"key":"01939000-0000-7abc-9def-0123456789a1","kind":"upload","label":"Upload of spec.md","request":{"form":[{"name":"summary","value":"first"},{"file":true,"name":"file"}],"method":"POST","path":"/api/v1/issues/CORE-1/artifacts"},"state":{"status":"sending"},"version":1}',
  '{"carried":"POST","detail":null,"issue":null,"keyed":true,"login":"alice","presentation":"indicator","pressedAt":1700000000000,"sent":true,"target":null,"key":"01939000-0000-7abc-9def-0123456789a2","kind":"upload","label":"Upload of spec.md","request":{"form":[{"name":"summary","value":"first"},{"file":true,"name":"file"}],"method":"POST","path":"/api/v1/issues/CORE-1/artifacts"},"state":{"refusal":{"kind":"stopped"},"status":"refused"},"version":1}',
  '{"carried":"PATCH","detail":null,"issue":null,"keyed":true,"login":"alice","presentation":"indicator","pressedAt":1700000000000,"sent":true,"target":null,"key":"01939000-0000-7abc-9def-0123456789a3","kind":"write","label":"CORE-1 set to done","request":{"body":{"status":"done"},"method":"PATCH","path":"/api/v1/issues/CORE-1"},"state":{"refusal":{"kind":"stopped"},"status":"refused"},"version":1}',
  '{"carried":null,"detail":{"mutationKey":"x"},"issue":null,"keyed":true,"login":"alice","presentation":"composer","pressedAt":1700000000000,"sent":false,"target":null,"key":"01939000-0000-7abc-9def-0123456789a4","kind":"composer-send","label":"Message","request":null,"state":{"status":"queued"},"version":1}',
  '{"carried":null,"detail":null,"issue":null,"keyed":true,"login":"alice","presentation":"indicator","pressedAt":1700000000000,"sent":false,"target":null,"key":"01939000-0000-7abc-9def-01234567890b","kind":"write","label":"CORE-1 set to done","request":{"body":{"status":"done"},"method":"PATCH","path":"/api/v1/issues/CORE-1"},"state":{"status":"queued"},"version":1}',
  '{"carried":"PATCH","detail":null,"issue":null,"keyed":true,"login":"alice","presentation":"indicator","pressedAt":1700000000000,"sent":true,"target":null,"key":"01939000-0000-7abc-9def-01234567890c","kind":"write","label":"CORE-1 set to done","request":{"body":{"status":"done"},"method":"PATCH","path":"/api/v1/issues/CORE-1"},"state":{"status":"late","stopping":false},"version":1}',
  '{"carried":"PATCH","detail":null,"issue":null,"keyed":true,"login":"alice","presentation":"indicator","pressedAt":1700000000000,"sent":true,"target":null,"key":"01939000-0000-7abc-9def-01234567890d","kind":"write","label":"CORE-1 set to done","request":{"body":{"status":"done"},"method":"PATCH","path":"/api/v1/issues/CORE-1"},"state":{"status":"late","stopping":true},"version":1}',
  '{"carried":"PATCH","detail":null,"issue":null,"keyed":true,"login":"alice","presentation":"indicator","pressedAt":1700000000000,"sent":true,"target":null,"key":"01939000-0000-7abc-9def-01234567890e","kind":"write","label":"CORE-1 set to done","request":{"body":{"status":"done"},"method":"PATCH","path":"/api/v1/issues/CORE-1"},"state":{"refusal":{"kind":"interrupted"},"status":"refused"},"version":1}',
  '{"carried":"PATCH","detail":null,"issue":null,"keyed":true,"login":"alice","presentation":"indicator","pressedAt":1700000000000,"sent":true,"target":null,"key":"01939000-0000-7abc-9def-01234567890f","kind":"write","label":"CORE-1 set to done","request":{"body":{"status":"done"},"method":"PATCH","path":"/api/v1/issues/CORE-1"},"state":{"refusal":{"code":"INVALID_STATE","kind":"api","message":"status is invalid","status":400},"status":"refused"},"version":1}',
  '{"carried":"PATCH","detail":null,"issue":null,"keyed":true,"login":"alice","presentation":"indicator","pressedAt":1700000000000,"sent":true,"target":null,"key":"01939000-0000-7abc-9def-012345678900","kind":"write","label":"CORE-1 set to done","request":{"body":{"status":"done"},"method":"PATCH","path":"/api/v1/issues/CORE-1"},"state":{"refusal":{"kind":"error","message":"Failed to fetch"},"status":"refused"},"version":1}',
  '{"carried":"DELETE","detail":null,"issue":null,"keyed":false,"login":"alice","presentation":"indicator","pressedAt":1700000000000,"sent":true,"target":null,"key":"01939000-0000-7abc-9def-0123456789b1","kind":"write","label":"Ask brought back now","request":{"method":"DELETE","path":"/api/v1/me/asks/ask-1/snooze"},"state":{"status":"sending"},"version":1}',
];

test("stored format stays version 1 with optional what readable by rollback and head (cannot read)", async () => {
  const tab = keptTab();
  const page = tab.page();
  const future = keptJson("version-2", { version: 2 });
  const fixtures = ROLLBACK_BYTES.map((raw) => {
    const entry: unknown = JSON.parse(raw);
    if (!rollbackEntryShape(entry)) throw new Error(`Not a captured v1 write: ${raw}`);
    return { entry, raw, storageKey: `${SLOT}${entry.key}` };
  });
  try {
    for (const { raw, storageKey } of fixtures) tab.storage.setItem(storageKey, raw);
    tab.storage.setItem(`${SLOT}version-2`, future);
    const loaded = page.load("alice").writes;
    // Unlike the v1 records, a newer entry cannot be read, but its bytes still belong to this tab.
    expect(tab.storage.getItem(`${SLOT}version-2`)).toBe(future);
    expect(loaded).toHaveLength(fixtures.length);

    const what = "the change to CORE-1";
    const upload = new File(["file bytes"], "spec.md");
    for (const { entry, raw, storageKey } of fixtures) {
      expect(tab.storage.getItem(storageKey)).toBe(raw);
      const write = loaded.find(({ key }) => key === entry.key);
      if (write === undefined) throw new Error(`Did not load ${storageKey}`);
      const { carried, keyed, version, ...fields } = entry;
      if (carried === undefined || keyed === undefined)
        throw new Error(`Missing captured key metadata for ${storageKey}`);
      // An entry with no `made` reads as `saved` (`WriteStorage.load`) and is kept with it.
      const saved = { ...fields, carried, keyed, made: DEFAULT_MADE };
      expect(write).toEqual(saved);
      expect(write.what).toBeUndefined();
      expect(write.what ?? DEFAULT_WRITE_WHAT).toBe("this change");

      expect(page.keep({ ...write, what })).toBe(true);
      const rewritten = tab.storage.getItem(storageKey);
      if (rewritten === null) throw new Error(`Did not write ${storageKey}`);
      const rollback: unknown = JSON.parse(rewritten);
      if (!rollbackEntryShape(rollback)) throw new Error(`Rollback did not read ${rewritten}`);
      const expectedRollback = { ...saved, version, what };
      expect(rollback).toEqual(expectedRollback);
      if (entry.request === null || rollback.request === null || write.request === null) {
        expect(entry.request).toBeNull();
        expect(rollback.request).toBeNull();
        expect(write.request).toBeNull();
        continue;
      }
      const old = rollbackRequestFrom(rollback.request, upload);
      const current = requestFrom(write.request, upload);
      if ("form" in rollback.request) {
        for (const request of [old, current]) {
          expect(request).toMatchObject({
            method: "POST",
            path: "/api/v1/issues/CORE-1/artifacts",
          });
          const body = request?.body;
          if (!(body instanceof FormData))
            throw new Error(`Did not restore form for ${storageKey}`);
          expect([...body.keys()]).toEqual(["summary", "file"]);
          expect(body.get("summary")).toBe("first");
          const file = body.get("file");
          if (!(file instanceof File)) throw new Error(`Did not restore file for ${storageKey}`);
          expect(file.name).toBe("spec.md");
          expect(await file.text()).toBe("file bytes");
        }
      } else {
        expect(old).toEqual(entry.request);
        expect(current).toEqual(entry.request);
      }
    }
    expect(tab.page().load("alice").writes).toEqual(loaded.map((write) => ({ ...write, what })));
  } finally {
    tab.close();
  }
});

// A write's optional `subject` is kept when set and read back as `undefined` when missing.
test("subject is kept when set and read back as undefined when missing", () => {
  const tab = keptTab();
  const page = tab.page();
  try {
    page.keep(kept("with-subject", { subject: "answer:ask-1" }));
    page.keep(kept("without-subject"));
    const loaded = tab.page().load("alice").writes;
    const byKey = Object.fromEntries(loaded.map((write) => [write.key, write.subject]));
    expect(byKey).toEqual({
      "with-subject": "answer:ask-1",
      "without-subject": undefined,
    });
  } finally {
    tab.close();
  }
});
