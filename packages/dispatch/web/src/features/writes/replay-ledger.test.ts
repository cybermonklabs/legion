import { expect, spyOn, test } from "bun:test";
import { committed, settled } from "@legion/proof-editor/indexed-db";

import { KEPT_SEND_RESUME_MS } from "./keyed-write";

import {
  indexedDbReplayLedger,
  REPLAY_LEDGER_KEPT_MS,
  type ReplayTime,
  replayLedgerIdle,
  resetReplayLedger,
} from "./replay-ledger";

const NOW = 1_800_000_000_000;
const TWO_HOURS = 2 * 60 * 60_000;
const CLOSED = "dispatch.write-closed:";

function at(time: number): ReplayTime {
  return { clock: time, wall: time };
}

function taken(key: string, login: string, permit: number, when = permit) {
  return { clock: when, key, login, pressed: permit, stamp: permit, wall: when };
}

async function rows(): Promise<{ taken: unknown[]; fences: unknown[] }> {
  await replayLedgerIdle();
  const opening = indexedDB.open("dispatch-write-replays");
  const database = await settled(opening);
  try {
    const transaction = database.transaction(["taken", "fences"], "readonly");
    const [takenRows, fences] = await Promise.all([
      settled(transaction.objectStore("taken").getAll()),
      settled(transaction.objectStore("fences").getAll()),
    ]);
    return { fences, taken: takenRows };
  } finally {
    database.close();
  }
}

function closedRows(): { key: string; clock: number; wall: number }[] {
  const found: { key: string; clock: number; wall: number }[] = [];
  for (let index = 0; index < localStorage.length; index += 1) {
    const name = localStorage.key(index);
    if (!name?.startsWith(CLOSED)) continue;
    const { clock, wall } = JSON.parse(localStorage.getItem(name) ?? "null") as ReplayTime;
    found.push({ clock, key: name.slice(CLOSED.length), wall });
  }
  return found.sort((a, b) => a.key.localeCompare(b.key));
}

function withLocalStorage(storage: Storage | undefined) {
  const kept = Object.getOwnPropertyDescriptor(globalThis, "localStorage");
  Object.defineProperty(globalThis, "localStorage", { configurable: true, value: storage });
  return {
    mockRestore: () => {
      if (kept !== undefined) Object.defineProperty(globalThis, "localStorage", kept);
    },
  };
}

function refusingStorage(refuses: "reads" | "writes"): Storage {
  const items = new Map<string, string>();
  const refuse = (call: "reads" | "writes") => {
    if (refuses === call) throw new DOMException("refused", "QuotaExceededError");
  };
  return {
    clear: () => items.clear(),
    getItem: (name) => {
      refuse("reads");
      return items.get(name) ?? null;
    },
    key: (index) => [...items.keys()][index] ?? null,
    get length() {
      return items.size;
    },
    removeItem: (name) => {
      items.delete(name);
    },
    setItem: (name, value) => {
      refuse("writes");
      items.set(name, value);
    },
  };
}

test("the ledgers of two copies of a tab grant one take per request key and replay permission", async () => {
  const original = indexedDbReplayLedger();
  const copy = indexedDbReplayLedger();
  const both = await Promise.all([
    original.take("k1", "alice", at(NOW), at(NOW)),
    copy.take("k1", "alice", at(NOW), at(NOW)),
  ]);
  expect(both.filter(Boolean)).toEqual([true]);
  expect(await copy.take("k1", "alice", at(NOW), at(NOW + 1))).toBe(false);
  expect(await copy.take("k1", "alice", at(NOW + 5), at(NOW + 5)), "a Retry's new permission").toBe(
    true
  );
  expect(await original.take("k1", "alice", at(NOW + 5), at(NOW + 6))).toBe(false);
  expect(await original.take("k2", "alice", at(NOW), at(NOW + 6)), "another request").toBe(true);
});

test("a sign-out fences that login's permissions given up to it, and no later ones or another login's", async () => {
  const ledger = indexedDbReplayLedger();
  expect(await ledger.signedOut("alice", at(NOW))).toBe(true);
  expect(await ledger.take("k1", "alice", at(NOW - 1), at(NOW + 1))).toBe(false);
  expect(await ledger.take("k2", "alice", at(NOW), at(NOW + 1))).toBe(false);
  expect(await ledger.take("k3", "alice", at(NOW + 1), at(NOW + 2))).toBe(true);
  expect(await ledger.take("k4", "bob", at(NOW - 1), at(NOW + 2))).toBe(true);
  expect(
    await ledger.signedOut("alice", at(NOW - 10)),
    "an earlier sign-out keeps the later fence"
  ).toBe(true);
  expect(await indexedDbReplayLedger().take("k5", "alice", at(NOW - 1), at(NOW + 3))).toBe(false);
});

test("a sign-out deletes that login's taken rows whose permission it refuses and keeps the rest", async () => {
  const ledger = indexedDbReplayLedger();
  expect(await ledger.take("k1", "alice", at(NOW), at(NOW))).toBe(true);
  expect(await ledger.take("k2", "bob", at(NOW), at(NOW))).toBe(true);
  expect(await ledger.take("k3", "alice", at(NOW + 5), at(NOW + 5))).toBe(true);
  expect(await ledger.signedOut("alice", at(NOW + 1))).toBe(true);
  expect(await rows()).toEqual({
    fences: [{ clock: NOW + 1, login: "alice", wall: NOW + 1 }],
    taken: [taken("k2", "bob", NOW), taken("k3", "alice", NOW + 5)],
  });
});

test("an older sign-out that commits after a later permission was taken leaves that permission taken", async () => {
  const ledger = indexedDbReplayLedger();
  expect(await ledger.take("k1", "alice", at(NOW + 10), at(NOW + 10))).toBe(true);
  expect(await ledger.signedOut("alice", at(NOW + 5))).toBe(true);
  expect(await indexedDbReplayLedger().take("k1", "alice", at(NOW + 10), at(NOW + 11))).toBe(false);
});

test("a sign-out whose fence IndexedDB refuses keeps that login's taken rows, so a taken permission stays taken", async () => {
  const ledger = indexedDbReplayLedger();
  expect(await ledger.take("k1", "alice", at(NOW), at(NOW))).toBe(true);
  const refuse = spyOn(IDBObjectStore.prototype, "put").mockImplementation(() => {
    throw new DOMException("Storage is full", "QuotaExceededError");
  });
  try {
    expect(await ledger.signedOut("alice", at(NOW + 1))).toBe(false);
  } finally {
    refuse.mockRestore();
  }
  expect(await rows()).toEqual({ fences: [], taken: [taken("k1", "alice", NOW)] });
  expect(await indexedDbReplayLedger().take("k1", "alice", at(NOW), at(NOW + 2))).toBe(false);
  expect(await indexedDbReplayLedger().take("k2", "alice", at(NOW), at(NOW + 2))).toBe(true);
});

test("a take and a sign-out stand when the clean-up that follows them fails", async () => {
  const ledger = indexedDbReplayLedger();
  expect(await ledger.take("old", "bob", at(NOW), at(NOW))).toBe(true);
  const later = NOW + REPLAY_LEDGER_KEPT_MS + 1;
  const refuse = spyOn(IDBObjectStore.prototype, "delete").mockImplementation(() => {
    throw new DOMException("refused", "UnknownError");
  });
  try {
    expect(await ledger.take("k1", "alice", at(later), at(later))).toBe(true);
    expect(await ledger.signedOut("carol", at(later))).toBe(true);
    await replayLedgerIdle();
  } finally {
    refuse.mockRestore();
  }
  expect(await ledger.take("k1", "alice", at(later), at(later + 1))).toBe(false);
  expect(await ledger.mayReplay("k2", "carol", at(later))).toBe(false);
});

test("the ledger drops taken rows and fences once both clocks say they are older than the longest automatic resend plus a margin", async () => {
  const ledger = indexedDbReplayLedger();
  expect(await ledger.take("old", "alice", at(NOW), at(NOW))).toBe(true);
  expect(await ledger.signedOut("bob", at(NOW))).toBe(true);
  expect(await ledger.take("edge", "alice", at(NOW + 1), at(NOW + 1))).toBe(true);
  const later = NOW + REPLAY_LEDGER_KEPT_MS + 1;
  expect(await ledger.take("new", "alice", at(NOW + 2), at(later))).toBe(true);
  expect(await rows()).toEqual({
    fences: [],
    taken: [taken("edge", "alice", NOW + 1), taken("new", "alice", NOW + 2, later)],
  });
  expect(await ledger.signedOut("carol", at(later + 1))).toBe(true);
  expect(await rows()).toEqual({
    fences: [{ clock: later + 1, login: "carol", wall: later + 1 }],
    taken: [taken("new", "alice", NOW + 2, later)],
  });
  expect(REPLAY_LEDGER_KEPT_MS).toBeGreaterThan(KEPT_SEND_RESUME_MS);
});

test.each([
  ["a clock ahead", { clock: NOW + REPLAY_LEDGER_KEPT_MS + 1, wall: NOW + 10 }],
  ["a wall clock set forward", { clock: NOW + 10, wall: NOW + REPLAY_LEDGER_KEPT_MS + 1 }],
] as const)(
  "a fence and a close stay when another document with %s writes to the ledger",
  async (_label, written) => {
    const one = indexedDbReplayLedger();
    const other = indexedDbReplayLedger();
    expect(await one.signedOut("alice", at(NOW))).toBe(true);
    expect(one.close("k1", at(NOW))).toBe(true);
    expect(await other.signedOut("bob", written)).toBe(true);
    expect(other.close("k2", written)).toBe(true);
    expect(await one.mayReplay("k3", "alice", at(NOW))).toBe(false);
    expect(await one.mayReplay("k1", "carol", at(NOW))).toBe(false);
    const later = NOW + REPLAY_LEDGER_KEPT_MS + 1;
    expect(await other.signedOut("bob", at(later))).toBe(true);
    expect(other.close("k2", at(later))).toBe(true);
    await replayLedgerIdle();
    expect(await one.mayReplay("k3", "alice", at(NOW)), "both clocks old").toBe(true);
    expect(await one.mayReplay("k1", "carol", at(NOW)), "both clocks old").toBe(true);
  }
);

test("a request key closed in one copy of a tab refuses, in every copy, each replay permission given up to the close, and allows a later Retry's", async () => {
  const original = indexedDbReplayLedger();
  const copy = indexedDbReplayLedger();
  expect(original.close("k1", at(NOW + 10))).toBe(true);
  expect(await copy.mayReplay("k1", "alice", at(NOW))).toBe(false);
  expect(await copy.mayReplay("k1", "alice", at(NOW + 10))).toBe(false);
  expect(await copy.take("k1", "alice", at(NOW + 10), at(NOW + 11))).toBe(false);
  expect(await copy.mayReplay("k2", "alice", at(NOW)), "another request").toBe(true);
  expect(await copy.mayReplay("k1", "alice", at(NOW + 11)), "a Retry's new permission").toBe(true);
  expect(await copy.take("k1", "alice", at(NOW + 11), at(NOW + 12))).toBe(true);
  expect(original.close("k1", at(NOW + 5)), "an earlier close").toBe(true);
  expect(closedRows()).toEqual([{ clock: NOW + 10, key: "k1", wall: NOW + 10 }]);
});

test("a sign-out refuses the automatic replay of that login's writes given up to it, and no later one or another login's", async () => {
  const ledger = indexedDbReplayLedger();
  expect(await ledger.signedOut("alice", at(NOW + 10))).toBe(true);
  expect(await ledger.mayReplay("k1", "alice", at(NOW + 10))).toBe(false);
  expect(await ledger.mayReplay("k1", "alice", at(NOW + 11))).toBe(true);
  expect(await ledger.mayReplay("k1", "bob", at(NOW))).toBe(true);
  expect(closedRows()).toEqual([]);
});

test("the ledger drops closed request keys once both clocks say they are older than the longest automatic resend plus a margin", () => {
  const ledger = indexedDbReplayLedger();
  expect(ledger.close("old", at(NOW))).toBe(true);
  expect(ledger.close("edge", at(NOW + 1))).toBe(true);
  expect(ledger.close("new", at(NOW + REPLAY_LEDGER_KEPT_MS + 1))).toBe(true);
  expect(closedRows()).toEqual([
    { clock: NOW + 1, key: "edge", wall: NOW + 1 },
    { clock: NOW + REPLAY_LEDGER_KEPT_MS + 1, key: "new", wall: NOW + REPLAY_LEDGER_KEPT_MS + 1 },
  ]);
});

test.each([
  ["version 1, before closed request keys", 1, ["taken", "fences"]],
  ["version 2, on one clock", 2, ["taken", "fences", "closed"]],
] as const)(
  "a ledger database from an earlier build of this change, %s, is replaced and its rows are dropped",
  async (_label, version, stores) => {
    const opening = indexedDB.open("dispatch-write-replays", version);
    opening.onupgradeneeded = () => {
      opening.result.createObjectStore("taken", { keyPath: ["key", "stamp"] });
      opening.result.createObjectStore("fences", { keyPath: "login" });
      if (stores.length === 3) opening.result.createObjectStore("closed", { keyPath: "key" });
    };
    const earlier = await settled(opening);
    const writing = earlier.transaction([...stores], "readwrite");
    writing.objectStore("taken").add({ key: "k1", login: "alice", stamp: NOW });
    writing.objectStore("fences").put({ at: NOW, login: "bob" });
    if (stores.length === 3) writing.objectStore("closed").put({ at: NOW, key: "k4" });
    await committed(writing);
    earlier.close();
    const ledger = indexedDbReplayLedger();
    expect(await ledger.take("k1", "alice", at(NOW), at(NOW + 1))).toBe(true);
    expect(await ledger.mayReplay("k2", "bob", at(NOW))).toBe(true);
    expect(await ledger.mayReplay("k4", "alice", at(NOW))).toBe(true);
    const opened = await settled(indexedDB.open("dispatch-write-replays"));
    try {
      expect(Array.from(opened.objectStoreNames).sort()).toEqual(["fences", "taken"]);
    } finally {
      opened.close();
    }
  }
);

test.each([
  ["a sign-out", "fence"],
  ["a landing or Discard", "close"],
] as const)(
  "%s written by a document whose replay clock lags two hours, as after the computer slept, refuses by the wall clock every permission given before it",
  async (_label, row) => {
    const lagging = indexedDbReplayLedger();
    const fresh = indexedDbReplayLedger();
    const written = { clock: NOW + 5 - TWO_HOURS, wall: NOW + 5 };
    expect(
      row === "fence" ? await lagging.signedOut("alice", written) : lagging.close("k1", written)
    ).toBe(true);
    expect(await fresh.mayReplay("k1", "alice", at(NOW))).toBe(false);
    expect(await fresh.mayReplay("k1", "alice", { clock: undefined, wall: NOW })).toBe(false);
    expect(await fresh.take("k1", "alice", at(NOW), at(NOW + 10))).toBe(false);
    expect(await fresh.mayReplay("k1", "alice", at(NOW + 6)), "a later permission").toBe(true);
  }
);

test.each([
  ["a sign-out", "fence"],
  ["a landing or Discard", "close"],
] as const)(
  "%s written after the wall clock was set back an hour refuses by the replay clock every permission given before it",
  async (_label, row) => {
    const ledger = indexedDbReplayLedger();
    const written = { clock: NOW + 5, wall: NOW + 5 - 60 * 60_000 };
    expect(
      row === "fence" ? await ledger.signedOut("alice", written) : ledger.close("k1", written)
    ).toBe(true);
    expect(await ledger.mayReplay("k1", "alice", at(NOW))).toBe(false);
    expect(await ledger.take("k1", "alice", at(NOW), at(NOW + 10))).toBe(false);
    expect(
      await ledger.mayReplay("k1", "alice", { clock: undefined, wall: NOW }),
      "a permission with no replay clock is compared by the wall clock alone"
    ).toBe(true);
  }
);

test("a close that localStorage refuses is reported unkept, and a close entry that cannot be read or parsed refuses the replay", async () => {
  const ledger = indexedDbReplayLedger();
  const writes = withLocalStorage(refusingStorage("writes"));
  try {
    expect(ledger.close("k1", at(NOW))).toBe(false);
  } finally {
    writes.mockRestore();
  }
  expect(await ledger.mayReplay("k1", "alice", at(NOW))).toBe(true);
  localStorage.setItem(`${CLOSED}k2`, "not a time");
  expect(await ledger.mayReplay("k2", "alice", at(NOW))).toBe(false);
  localStorage.setItem(`${CLOSED}k5`, `{"clock":-1e309,"wall":${NOW + 10}}`);
  expect(await ledger.mayReplay("k5", "alice", at(NOW + 20)), "a clock that is not finite").toBe(
    false
  );
  const reads = withLocalStorage(refusingStorage("reads"));
  try {
    expect(await ledger.mayReplay("k3", "alice", at(NOW))).toBe(false);
    expect(await ledger.take("k3", "alice", at(NOW), at(NOW))).toBe(false);
  } finally {
    reads.mockRestore();
  }
  const none = withLocalStorage(undefined);
  try {
    expect(ledger.close("k4", at(NOW))).toBe(false);
    expect(await ledger.mayReplay("k4", "alice", at(NOW))).toBe(false);
  } finally {
    none.mockRestore();
  }
});

test("a close recorded while a take commits refuses that take, and its permission stays taken", async () => {
  const ledger = indexedDbReplayLedger();
  expect(ledger.close("k1", at(NOW + 10))).toBe(true);
  const real = localStorage;
  let reads = 0;
  const racing: Storage = {
    clear: () => real.clear(),
    getItem: (name) => {
      if (name === `${CLOSED}k1`) reads += 1;
      return name === `${CLOSED}k1` && reads === 1 ? null : real.getItem(name);
    },
    key: (index) => real.key(index),
    get length() {
      return real.length;
    },
    removeItem: (name) => real.removeItem(name),
    setItem: (name, value) => real.setItem(name, value),
  };
  const swap = withLocalStorage(racing);
  try {
    expect(await ledger.take("k1", "alice", at(NOW), at(NOW))).toBe(false);
  } finally {
    swap.mockRestore();
  }
  expect(reads).toBe(2);
  expect(await rows()).toEqual({ fences: [], taken: [taken("k1", "alice", NOW)] });
});

function withoutIndexedDb() {
  const kept = Object.getOwnPropertyDescriptor(globalThis, "indexedDB");
  Object.defineProperty(globalThis, "indexedDB", { configurable: true, value: undefined });
  return {
    mockRestore: () => {
      if (kept !== undefined) Object.defineProperty(globalThis, "indexedDB", kept);
    },
  };
}

test.each([
  ["no IndexedDB", withoutIndexedDb],
  [
    "an IndexedDB that cannot open",
    () =>
      spyOn(indexedDB, "open").mockImplementation(() => {
        throw new DOMException("refused", "UnknownError");
      }),
  ],
] as const)(
  "with %s, the ledger refuses every take and automatic replay and reports the sign-out unkept, and still records a close",
  async (_label, refuse) => {
    const refusal = refuse();
    try {
      const ledger = indexedDbReplayLedger();
      expect(await ledger.take("k1", "alice", at(NOW), at(NOW))).toBe(false);
      expect(await ledger.mayReplay("k1", "alice", at(NOW))).toBe(false);
      expect(await ledger.signedOut("alice", at(NOW))).toBe(false);
      expect(ledger.close("k2", at(NOW))).toBe(true);
    } finally {
      refusal.mockRestore();
    }
    expect(await indexedDbReplayLedger().take("k1", "alice", at(NOW), at(NOW))).toBe(true);
    expect(await indexedDbReplayLedger().mayReplay("k2", "alice", at(NOW))).toBe(false);
  }
);

function openThat(fires: "blocked" | "never") {
  return spyOn(indexedDB, "open").mockImplementation(() => {
    const request = new EventTarget() as IDBOpenDBRequest;
    if (fires === "blocked") {
      queueMicrotask(() => request.onblocked?.(new Event("blocked") as IDBVersionChangeEvent));
    }
    return request;
  });
}

test.each(["blocked", "never"] as const)(
  "an open that is %s answered refuses the take and the automatic replay, and the next call goes on",
  async (fires) => {
    const ledger = indexedDbReplayLedger({ answerWithinMs: 1_000 });
    const opening = openThat(fires);
    try {
      expect(await ledger.take("k1", "alice", at(NOW), at(NOW))).toBe(false);
      expect(await ledger.mayReplay("k1", "alice", at(NOW))).toBe(false);
      expect(await ledger.signedOut("alice", at(NOW))).toBe(false);
    } finally {
      opening.mockRestore();
    }
    expect(await ledger.take("k1", "alice", at(NOW + 1), at(NOW + 1))).toBe(true);
  }
);

test("a take and a sign-out answer from their own transaction when the clean-up after them never finishes, and that clean-up's connection does not block a reset", async () => {
  const ledger = indexedDbReplayLedger({ answerWithinMs: 200 });
  const hang = spyOn(IDBObjectStore.prototype, "getAll").mockImplementation(
    () => new EventTarget() as IDBRequest
  );
  try {
    expect(await ledger.take("k1", "alice", at(NOW), at(NOW))).toBe(true);
    expect(await ledger.signedOut("bob", at(NOW))).toBe(true);
    expect(await ledger.take("k2", "alice", at(NOW), at(NOW))).toBe(true);
    expect(await ledger.mayReplay("k3", "bob", at(NOW))).toBe(false);
  } finally {
    hang.mockRestore();
  }
  await resetReplayLedger();
  expect(await ledger.take("k1", "alice", at(NOW), at(NOW)), "the reset deleted the rows").toBe(
    true
  );
});

test("a reset forgets every take, fence and close", async () => {
  const ledger = indexedDbReplayLedger();
  expect(await ledger.take("k1", "alice", at(NOW), at(NOW))).toBe(true);
  expect(await ledger.signedOut("bob", at(NOW))).toBe(true);
  expect(ledger.close("k3", at(NOW))).toBe(true);
  await resetReplayLedger();
  expect(await ledger.take("k1", "alice", at(NOW), at(NOW))).toBe(true);
  expect(await ledger.take("k2", "bob", at(NOW), at(NOW))).toBe(true);
  expect(await ledger.mayReplay("k3", "alice", at(NOW))).toBe(true);
});
