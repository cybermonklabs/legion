import { afterEach, describe, expect, setSystemTime, test } from "bun:test";
import { resolve } from "node:path";
import { uuidV4, uuidV7, uuidV7Time } from "./ids";

const V4 = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;
const V7 = /^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;

test("10,000 UUIDs of each version have the right shape and all differ", () => {
  const ids = new Set<string>();
  for (const [mint, shape] of [
    [uuidV4, V4],
    [uuidV7, V7],
  ] as const) {
    for (let i = 0; i < 10_000; i += 1) {
      const id = mint();
      expect(id).toHaveLength(36);
      expect(id).toMatch(shape);
      ids.add(id);
    }
  }
  expect(ids.size).toBe(20_000);
});

describe("v7 mint time", () => {
  afterEach(() => setSystemTime());

  test("keys minted 2 ms apart sort in mint order and carry the actual clock time", () => {
    const firstClock = Date.UTC(2026, 10, 14, 15, 30, 12, 345);
    const secondClock = firstClock + 2;
    setSystemTime(firstClock);
    const first = uuidV7();
    setSystemTime(secondClock);
    const second = uuidV7();
    expect([second, first].sort()).toEqual([first, second]);
    expect(uuidV7Time(first)).toBe(firstClock);
    expect(uuidV7Time(second)).toBe(secondClock);

    setSystemTime(firstClock);
    expect(uuidV7Time(uuidV7())).toBe(firstClock);
  });
});

test("v4 and non-UUID strings carry no v7 mint time", () => {
  expect(uuidV7Time("00000000-0000-4000-8000-000000000000")).toBeUndefined();
  expect(uuidV7Time("not a UUID")).toBeUndefined();
});

const randomBytes = [
  [0x00, "00000000-0000-4000-8000-000000000000"],
  [0xff, "ffffffff-ffff-4fff-bfff-ffffffffffff"],
] as const;

test.each(randomBytes)("v4 sets version and variant bits (byte %i)", (byte, expected) => {
  const original = Object.getOwnPropertyDescriptor(crypto, "getRandomValues");
  Object.defineProperty(crypto, "getRandomValues", {
    configurable: true,
    value: (bytes: Uint8Array) => bytes.fill(byte),
  });
  try {
    expect(uuidV4()).toBe(expected);
  } finally {
    if (original) Object.defineProperty(crypto, "getRandomValues", original);
    else Reflect.deleteProperty(crypto, "getRandomValues");
  }
});

test("a fresh process mints v7 and v4 UUIDs without crypto.randomUUID", () => {
  const idsPath = resolve(import.meta.dir, "ids.ts");
  // Static imports would load the UUID module before the child hides randomUUID.
  const script = `
    Object.defineProperty(globalThis.crypto, "randomUUID", {
      configurable: true, value: undefined, writable: true,
    });
    console.log(typeof crypto.randomUUID);
    const { uuidV7, uuidV4 } = await import(${JSON.stringify(idsPath)});
    console.log(uuidV7());
    console.log(uuidV4());
  `;
  const { exitCode, stdout, stderr } = Bun.spawnSync([process.execPath, "-e", script], {
    cwd: resolve(import.meta.dir, ".."),
  });
  expect(exitCode, stderr.toString()).toBe(0);
  const lines = stdout.toString().trimEnd().split("\n");
  expect(lines).toHaveLength(3);
  expect(lines[0]).toBe("undefined");
  expect(lines[1]).toMatch(V7);
  expect(lines[2]).toMatch(V4);
});
