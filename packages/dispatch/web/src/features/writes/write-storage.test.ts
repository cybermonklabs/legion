import { expect, test } from "bun:test";
import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts/dispatch-api-constants";

import { keptTab, keyMinted } from "../../__tests__/kept-sends-harness";
import { ApiError, type WriteMethod } from "../../api/client";
import {
  notConfirmedRowNote,
  retriesUnderItsKey,
  SendExpiredError,
  SendInterruptedError,
  SendStoppedError,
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

/** The names of the entries `tab` holds, sorted. */
const namesIn = (tab: { readonly storage: Storage }): string[] =>
  Array.from({ length: tab.storage.length }, (_, index) => tab.storage.key(index) ?? "").sort();

// Every write is kept in one format, one entry per key, versioned and stamped with the login of
// the person who pressed it, and a page takes up only that person's. Of the entries it does not
// take up it drops one whose text does not parse, which no build can read, and one another person
// kept; one it cannot read - another version's, one filed under another key, a method no write
// goes as, a refusal it cannot read - stays byte for byte as it was kept. Every write method a
// page write goes as is one the format accepts, a PUT and a DELETE included (W29).
test("one versioned format, every write method kept, and an entry the page cannot read left byte for byte", () => {
  const tab = keptTab();
  const page = tab.page();
  const entry = (write: KeptWrite, fields: Record<string, unknown> = {}) =>
    JSON.stringify({ ...write, version: 1, ...fields });
  const unreadable = {
    "dispatch.write:get": entry(kept("get"), { request: { method: "GET", path: "/z" } }),
    "dispatch.write:moved": entry(kept("elsewhere")),
    "dispatch.write:newer": entry(kept("newer"), { version: 2 }),
    "dispatch.write:unsaid": entry(kept("unsaid"), { state: { status: "refused" } }),
    "someone-else": "{",
  };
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
    for (const [name, text] of Object.entries(unreadable)) tab.storage.setItem(name, text);
    tab.storage.setItem("dispatch.write:damaged", "{");
    tab.storage.setItem("dispatch.write:bobs", entry(kept("bobs", { login: "bob" })));

    const later = tab.page();
    expect({
      loaded: later.load("alice").map((write) => write.key),
      names: namesIn(tab),
      unreadable: Object.fromEntries(
        Object.keys(unreadable).map((name) => [name, tab.storage.getItem(name)])
      ),
    }).toEqual({
      loaded: ["patch", "put", "delete"],
      names: [
        "dispatch.write:delete",
        "dispatch.write:patch",
        "dispatch.write:put",
        ...Object.keys(unreadable),
      ].sort(),
      unreadable,
    });
  } finally {
    tab.close();
  }
});

// A write kept under a key whose entry the page cannot read - another version's - is not kept for
// a reload: that entry stays byte for byte through the keep, the write's forgetting and a keep of
// nothing, as it does once its write is left as it stands (`leave`). Under a key that holds an
// entry of the page's own format, the same keep writes over it.
test("a write kept under the key of an entry the page cannot read leaves that entry byte for byte", () => {
  const tab = keptTab();
  const page = tab.page();
  const newer = JSON.stringify({ ...kept("taken"), version: 2 });
  const ownFormat = JSON.stringify({ ...kept("left"), version: 1 });
  try {
    tab.storage.setItem("dispatch.write:taken", newer);
    tab.storage.setItem("dispatch.write:left", ownFormat);
    tab.storage.setItem(
      "dispatch.write:own",
      JSON.stringify({ ...kept("own", { label: "before" }), version: 1 })
    );
    page.leave("left");
    const keptThere = {
      left: page.keep(kept("left", { label: "after" })),
      own: page.keep(kept("own")),
      taken: page.keep(kept("taken")),
    };
    const afterKeep = {
      left: tab.storage.getItem("dispatch.write:left"),
      taken: tab.storage.getItem("dispatch.write:taken"),
    };
    for (const key of ["left", "taken"]) {
      page.forget(key);
      page.keepNothing(kept(key));
    }
    expect({
      afterKeep,
      afterRemovals: {
        left: tab.storage.getItem("dispatch.write:left"),
        taken: tab.storage.getItem("dispatch.write:taken"),
      },
      keptThere,
      own: tab.kept("own"),
    }).toEqual({
      afterKeep: { left: ownFormat, taken: newer },
      afterRemovals: { left: ownFormat, taken: newer },
      keptThere: { left: false, own: true, taken: false },
      own: { ...kept("own"), version: 1 },
    });
  } finally {
    tab.close();
  }
});

// A sign-out of Alice lets every kept write of hers go: every entry that names her goes, of the
// page's format or one it cannot read, and every one whose text does not parse; one that names
// nobody stays byte for byte, and so does one that names another person.
test("a sign-out drops every entry that names the person, and leaves one that names nobody or another person", () => {
  const tab = keptTab();
  const page = tab.page();
  const nobodys = JSON.stringify({ format: "a later build's", key: "nobodys" });
  const bobs = JSON.stringify({ ...kept("bobs", { login: "bob" }), version: 2 });
  try {
    page.keep(kept("own"));
    tab.storage.setItem("dispatch.write:newer", JSON.stringify({ ...kept("newer"), version: 2 }));
    tab.storage.setItem("dispatch.write:damaged", "{");
    tab.storage.setItem("dispatch.write:nobodys", nobodys);
    tab.storage.setItem("dispatch.write:bobs", bobs);
    page.dropLogin("alice");
    expect({
      left: [
        tab.storage.getItem("dispatch.write:bobs"),
        tab.storage.getItem("dispatch.write:nobodys"),
      ],
      names: namesIn(tab),
    }).toEqual({
      left: [bobs, nobodys],
      names: ["dispatch.write:bobs", "dispatch.write:nobodys"],
    });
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
  const rebuilt = refusalFrom(keptRefusal(verdict), KEY, KEYED_METHOD, PRESSED_AT);
  expect(rebuilt).toBeInstanceOf(ApiError);
  expect(rebuilt).toMatchObject({ code: "KEY_REUSED", message: "the key is used" });
  expect((rebuilt as ApiError).status).toBe(422);
  expect(
    refusalFrom(keptRefusal(new SendStoppedError()), KEY, KEYED_METHOD, PRESSED_AT)
  ).toBeInstanceOf(SendStoppedError);
  const interrupted = refusalFrom(keptRefusal(new SendInterruptedError()), KEY, null, PRESSED_AT);
  expect(interrupted).toBeInstanceOf(SendInterruptedError);
  expect(interrupted.message).toBe(
    "Not sent: this page was closed before your message went out. Retry sends it again. If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a Retry is a new write, and it can be delivered twice."
  );
  expect(
    refusalFrom(keptRefusal(new Error("no route")), KEY, KEYED_METHOD, PRESSED_AT)
  ).toMatchObject({
    message: "no route",
  });
});

const READ_BACK_AT = PRESSED_AT + KEPT_SEND_RESUME_MS + 1;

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

test("unknown outcome: a write a reload interrupted before anything went out under its key was not sent", () => {
  const refusal = refusalFrom(keptRefusal(new SendInterruptedError()), KEY, null, READ_BACK_AT);
  expect(refusal).toBeInstanceOf(SendInterruptedError);
  expect(
    refusal.message.startsWith("Not sent: this page was closed before your message went out.")
  ).toBe(true);
});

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

test("the storage says it holds an unconfirmed write exactly while leaving would ask", () => {
  const tab = keptTab();
  const page = new WriteStorage(tab.storage, new EventTarget());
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

test("a write the storage refuses removes what was kept under that key", () => {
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
    page.keep(kept("out", { state: { status: "late", stopping: false } }));
    expect(tab.kept("out")).toMatchObject({ state: { status: "late" } });
    page.keep(kept("out", { state: { status: "late", stopping: true } }));
    expect(tab.kept("out")).toBeUndefined();
  } finally {
    tab.close();
  }
});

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
  expect(page.load("alice")).toEqual([]);
  page.forget("out");
  expect(asks()).toBe(false);
});
