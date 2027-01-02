import { afterEach, expect, test } from "bun:test";
import { keepFolds, keptFolds, trimKeptFolds } from "./kept-folds";

const ENTRY = "dispatch.folds-test:alice:CORE-1:folds";
const OTHER = "dispatch.folds-test:alice:CORE-1:doc:spec:folds";

afterEach(() => {
  window.localStorage.clear();
});

const stored = (entry = ENTRY): unknown => JSON.parse(window.localStorage.getItem(entry) ?? "null");

test("a fold is kept in its entry as its row id alone, and no other entry reads it", () => {
  keepFolds(ENTRY, ["comment/p1", "comment/p2"], []);
  expect(stored()).toEqual(["comment/p1", "comment/p2"]);
  expect([...keptFolds(ENTRY)]).toEqual(["comment/p1", "comment/p2"]);
  expect([...keptFolds(OTHER)]).toEqual([]);
});

test("a row folded again is kept once, an unfold takes its id out, and the last unfold drops the entry", () => {
  keepFolds(ENTRY, ["comment/p1", "comment/p2"], []);
  keepFolds(ENTRY, ["comment/p1"], []);
  expect(stored()).toEqual(["comment/p1", "comment/p2"]);
  keepFolds(ENTRY, [], ["comment/p1"]);
  expect(stored()).toEqual(["comment/p2"]);
  keepFolds(ENTRY, [], ["comment/p2"]);
  expect(window.localStorage.getItem(ENTRY)).toBeNull();
});

test("a write made after another, as from a second tab, keeps the fold the first one wrote, since each write adds its change to what the entry holds", () => {
  keepFolds(ENTRY, ["comment/p1"], []);
  keepFolds(ENTRY, ["comment/p2"], []);
  expect([...keptFolds(ENTRY)].sort()).toEqual(["comment/p1", "comment/p2"]);
});

test("a trim drops the ids its caller no longer holds from its own entry alone, and an entry left with none is removed", () => {
  keepFolds(ENTRY, ["comment/p1", "comment/gone"], []);
  keepFolds(OTHER, ["block/b1"], []);
  trimKeptFolds(ENTRY, (id) => id === "comment/p1");
  expect(stored()).toEqual(["comment/p1"]);
  trimKeptFolds(ENTRY, () => false);
  expect(window.localStorage.getItem(ENTRY)).toBeNull();
  expect(stored(OTHER)).toEqual(["block/b1"]);
});

test("an entry that is no list of ids reads as no fold", () => {
  for (const held of ["{", '{"rows":["comment/p1"]}', "7"]) {
    window.localStorage.setItem(ENTRY, held);
    expect([...keptFolds(ENTRY)], held).toEqual([]);
  }
  window.localStorage.setItem(ENTRY, JSON.stringify(["comment/p1", 3, null]));
  expect([...keptFolds(ENTRY)]).toEqual(["comment/p1"]);
});

function withStorage(storage: () => Storage, body: () => void): void {
  const own = window.localStorage;
  Object.defineProperty(window, "localStorage", { configurable: true, get: storage });
  try {
    body();
  } finally {
    Object.defineProperty(window, "localStorage", { configurable: true, value: own });
  }
}

test("a full storage throws nothing, and the entry it could not write is removed, so no fold the reader took back comes back", () => {
  keepFolds(ENTRY, ["comment/p1"], []);
  const own = window.localStorage;
  const full: Storage = {
    clear: () => own.clear(),
    getItem: (name) => own.getItem(name),
    key: (index) => own.key(index),
    get length() {
      return own.length;
    },
    removeItem: (name) => own.removeItem(name),
    setItem: () => {
      throw new DOMException("It is full.", "QuotaExceededError");
    },
  };
  withStorage(
    () => full,
    () => {
      expect(() => keepFolds(ENTRY, ["comment/p2"], ["comment/p1"])).not.toThrow();
    }
  );
  expect(window.localStorage.getItem(ENTRY)).toBeNull();
});

test("a storage the browser refuses throws nothing and keeps no fold", () => {
  keepFolds(ENTRY, ["comment/p1"], []);
  withStorage(
    () => {
      throw new DOMException("The operation is insecure.", "SecurityError");
    },
    () => {
      expect(() => keepFolds(ENTRY, ["comment/p2"], [])).not.toThrow();
      expect(() => trimKeptFolds(ENTRY, () => false)).not.toThrow();
      expect([...keptFolds(ENTRY)]).toEqual([]);
    }
  );
});
