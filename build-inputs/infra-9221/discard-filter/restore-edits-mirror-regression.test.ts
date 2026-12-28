import { afterEach, beforeEach, expect, test } from "bun:test";
import { copiesFor, hasLostCopy, startTab, takeCopy } from "./restart-copies";
import { type KeptWrite, WriteStorage } from "./write-storage";

const login = "alice";
const kept: KeptWrite = {
  key: "reopened-comment",
  kind: "comment",
  login,
  label: "Comment",
  presentation: "indicator",
  target: null,
  pressedAt: 0,
  state: { status: "queued" },
  request: { method: "POST", path: "/api/v1/issues/RST-1/comments", body: { body: "kept text" } },
  sent: false,
  carried: null,
  keyed: true,
  made: "Comment",
  detail: {},
};

let originalLocks: PropertyDescriptor | undefined;

beforeEach(() => {
  sessionStorage.clear();
  localStorage.clear();
  originalLocks = Object.getOwnPropertyDescriptor(navigator, "locks");
  Object.defineProperty(navigator, "locks", {
    configurable: true,
    value: {
      request: async (name: string, _: unknown, use: (lock: { name: string }) => unknown) => use({ name }),
      query: async () => ({ held: [] }),
    },
  });
});

afterEach(() => {
  window.dispatchEvent(new Event("pagehide"));
  sessionStorage.clear();
  localStorage.clear();
  if (originalLocks) Object.defineProperty(navigator, "locks", originalLocks);
  else Reflect.deleteProperty(navigator, "locks");
});

function snapshot(): [string, string][] {
  return Array.from({ length: sessionStorage.length }, (_, index) => {
    const name = sessionStorage.key(index)!;
    return [name, sessionStorage.getItem(name)!];
  });
}

function restore(saved: [string, string][]) {
  sessionStorage.clear();
  for (const [name, value] of saved) sessionStorage.setItem(name, value);
}

function storage() {
  return new WriteStorage(sessionStorage, window);
}

test("restart copy: reopening a discarded writer cannot load the old queued request", async () => {
  await startTab();
  expect(storage().keep(kept)).toBe(true);
  const saved = snapshot();
  expect(storage().load(login)).toEqual([kept]);
  window.dispatchEvent(new Event("pagehide"));
  sessionStorage.clear();
  await startTab();
  const offered = await copiesFor(login, "dispatch.write:");
  expect(offered).toHaveLength(1);
  expect(offered[0]?.value).toMatchObject({ key: kept.key, login });
  await takeCopy(offered[0]!, () => true);
  expect(await copiesFor(login, "dispatch.write:")).toEqual([]);
  window.dispatchEvent(new Event("pagehide"));
  restore(saved);
  await startTab();
  expect(storage().load(login), "discarded request is unavailable to the automatic resume loop").toEqual([]);
});

test("restart copy: the owning tab can still load a request it kept before a reload", async () => {
  await startTab();
  expect(storage().keep(kept)).toBe(true);
  const saved = snapshot();
  window.dispatchEvent(new Event("pagehide"));
  restore(saved);
  await startTab();
  expect(storage().load(login)).toEqual([kept]);
});

test("restart copy: a legacy session-only request can still load in its owning tab", async () => {
  sessionStorage.setItem(`dispatch.write:${kept.key}`, JSON.stringify({ ...kept, version: 1 }));
  await startTab();
  expect(storage().load(login)).toEqual([kept]);
});

test("restart copy: a refused mirror leaves the current session write intact on reload", async () => {
  await startTab();
  expect(storage().keep(kept)).toBe(true);
  const revised = { ...kept, label: "Still waiting" };
  const previous = Object.getOwnPropertyDescriptor(globalThis, "localStorage")!;
  const disk = localStorage;
  const refused = new Proxy(disk, {
    get(target, key) {
      if (key === "setItem") {
        return () => { throw new DOMException("Storage is full", "QuotaExceededError"); };
      }
      const value = Reflect.get(target, key, target);
      return typeof value === "function" ? value.bind(target) : value;
    },
  });
  Object.defineProperty(globalThis, "localStorage", { configurable: true, value: refused });
  try {
    expect(storage().keep(revised)).toBe(true);
    expect(hasLostCopy()).toBe(true);
  } finally {
    Object.defineProperty(globalThis, "localStorage", previous);
  }
  const saved = snapshot();
  window.dispatchEvent(new Event("pagehide"));
  restore(saved);
  await startTab();
  expect(storage().load(login)).toEqual([revised]);
  storage().forget(kept.key);
  expect(hasLostCopy()).toBe(false);
});
