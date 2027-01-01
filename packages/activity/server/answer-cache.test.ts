import { Database } from "bun:sqlite";
import { expect, spyOn, test } from "bun:test";
import { mkdtempSync } from "node:fs";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { type AnswerLimits, openAnswerCache, resetAnswerCache } from "./answer-cache";

// Each row makes its folders in one folder of the file, which is removed once after the last
// row: a removal starts a process, and one after each row took much of this file's time.
const directoriesRoot = temporaryDirectory("activity-answers", {
  root: memoryRoot({ need: 1024 * 1024 }),
});
const directories = (suffix?: string) => mkdtempSync(join(directoriesRoot, `${suffix ?? "row"}-`));
const roomy: AnswerLimits = { answers: 100, bytes: 1_000_000, wanted: 100, wantedMs: 1_000_000 };
const cacheFile = async () => join(await directories(), "model.sqlite.answers");

test("an answer is served only for its own request and stamp, and a keep at another stamp removes the older stamp's answers", async () => {
  using cache = disposable(openAnswerCache(await cacheFile(), "rev-1", { limits: roomy }));
  cache.keep("north", "g1/0", "[1]", "[]");
  cache.keep("south", "g1/0", "[2]", "[]");
  expect(cache.get("north", "g1/0")).toEqual({ body: "[1]", proof: "[]" });
  expect(cache.get("north", "g1/1")).toBeUndefined();
  expect(cache.get("east", "g1/0")).toBeUndefined();
  cache.keep("north", "g1/1", "[3]", "[]");
  expect([cache.has("north", "g1/1"), cache.has("south", "g1/0")]).toEqual([true, false]);
  cache.drop();
  expect(cache.has("north", "g1/1")).toBe(false);
});

test("the least recently used answers leave until the count and the bytes are within the limits", async () => {
  using cache = disposable(
    openAnswerCache(await cacheFile(), "rev-1", {
      limits: { ...roomy, answers: 3, bytes: 25 },
    })
  );
  for (const request of ["a", "b", "c"]) cache.keep(request, "g/0", "x".repeat(8), "[]");
  // A read makes "a" the most recently used, so "b" is the oldest when "d" comes.
  expect(cache.get("a", "g/0")).toBeDefined();
  cache.keep("d", "g/0", "x".repeat(8), "[]");
  expect(["a", "b", "c", "d"].map((request) => cache.has(request, "g/0"))).toEqual([
    true,
    false,
    true,
    true,
  ]);
  // 24 bytes are kept; 10 more pass 25, so the two least recently used leave.
  cache.keep("e", "g/0", "y".repeat(10), "[]");
  expect(["a", "c", "d", "e"].map((request) => cache.has(request, "g/0"))).toEqual([
    false,
    false,
    true,
    true,
  ]);
  // An answer larger than the byte limit alone is never kept, and evicts none.
  cache.keep("f", "g/0", "z".repeat(26), "[]");
  expect(["d", "e", "f"].map((request) => cache.has(request, "g/0"))).toEqual([true, true, false]);
});

test("rows of another revision or layout are refused, a keep removes them, and a reset empties the file", async () => {
  const path = await cacheFile();
  using older = disposable(openAnswerCache(path, "rev-1", { limits: roomy }));
  older.keep("north", "g/0", "[1]", "[]");
  using newer = disposable(openAnswerCache(path, "rev-2", { limits: roomy }));
  expect(newer.get("north", "g/0")).toBeUndefined();
  using raw = disposable(new Database(path));
  raw.run("INSERT INTO answers VALUES ('south', 'g/0', '[2]', '[]', 3, 99, 0, 'rev-2')");
  expect(newer.get("south", "g/0")).toBeUndefined();
  newer.keep("east", "g/0", "[3]", "[]");
  expect(raw.query("SELECT request FROM answers ORDER BY request").values()).toEqual([["east"]]);
  newer.want("east", "/east");
  newer.close();
  resetAnswerCache(path);
  using reopened = disposable(openAnswerCache(path, "rev-2", { limits: roomy }));
  expect([reopened.has("east", "g/0"), reopened.wanted()]).toEqual([false, []]);
});

test("the wanted queries are the most recently asked, within their age, newest first", async () => {
  let now = 1_000;
  using cache = disposable(
    openAnswerCache(await cacheFile(), "rev-1", {
      limits: { ...roomy, wanted: 2, wantedMs: 500 },
      now: () => now,
    })
  );
  cache.want("a", "/a");
  now = 1_100;
  cache.want("b", "/b");
  now = 1_200;
  cache.want("c", "/c?first");
  expect(cache.wanted()).toEqual([
    { request: "c", url: "/c?first" },
    { request: "b", url: "/b" },
  ]);
  now = 1_300;
  cache.want("b", "/b");
  now = 1_650;
  // "c" was asked 450 ms ago and "b" 350 ms ago; at 1,750 "c" is past its 500 ms.
  expect(cache.wanted().map(({ request }) => request)).toEqual(["b", "c"]);
  now = 1_750;
  expect(cache.wanted().map(({ request }) => request)).toEqual(["b"]);
});

test("a cache whose file cannot open serves nothing and keeps nothing, without failing", async () => {
  const missing = join(await directories(), "absent", "model.sqlite.answers");
  using errors = spyOn(console, "error").mockImplementation(() => undefined);
  using cache = disposable(openAnswerCache(missing, "rev-1", { limits: roomy }));
  cache.keep("north", "g/0", "[1]", "[]");
  cache.want("north", "/north");
  expect([cache.get("north", "g/0"), cache.has("north", "g/0"), cache.wanted()]).toEqual([
    undefined,
    false,
    [],
  ]);
  // One line for the process, not one per request.
  expect(errors).toHaveBeenCalledTimes(1);
});

function disposable<T extends { close(): void }>(value: T): T & Disposable {
  return Object.assign(value, { [Symbol.dispose]: () => value.close() });
}
