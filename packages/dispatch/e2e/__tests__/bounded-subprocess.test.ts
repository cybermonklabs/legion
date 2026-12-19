import { expect, test } from "bun:test";
import { bounds, eventually, rowLimit, runBounded, whether } from "./bounded-subprocess";

test("a row limit sums sequential waits and counts concurrent waits by their largest bound", () => {
  expect(rowLimit()).toBe(30_000);
  expect(rowLimit("short", { atOnce: ["short", "listing"] }, "short")).toBe(
    30_000 + 2 * bounds.short + bounds.listing
  );
  expect(rowLimit("short", { atOnce: [] })).toBe(30_000 + bounds.short);
});

test(
  "whether retries until the fact holds or the process ends first",
  async () => {
    let reads = 0;
    expect(await whether(async () => ++reads === 2)).toBe(true);
    expect(reads).toBe(2);
    expect(
      await whether(
        () => false,
        () => true
      )
    ).toBe(false);
  },
  rowLimit("short", "short")
);

test(
  "eventually returns once the fact holds",
  async () => {
    let reads = 0;
    await eventually("the second reading", () => ++reads === 2);
    expect(reads).toBe(2);
  },
  rowLimit("short")
);

test(
  "the harness runner returns both pipes and a nonzero exit with a Dispatch-relative label",
  async () => {
    const run = await runBounded({
      argv: ["sh", "-c", "printf out; printf err >&2; exit 7"],
      bound: "short",
      from: import.meta.url,
    });
    expect(run).toMatchObject({
      code: 7,
      named:
        "e2e/__tests__/bounded-subprocess.test.ts | sh -c printf out; printf err >&2; exit 7 | " +
        "this process's environment",
      stderr: "err",
      stdout: "out",
    });
  },
  rowLimit("short")
);
