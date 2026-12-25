import { expect, setSystemTime, test } from "bun:test";
import { receiptSchema, type Selection } from "../shared/contract";
import {
  ageLimitSeconds,
  defaultRefreshSeconds,
  maxRefreshSeconds,
  refreshSeconds,
} from "./freshness";
import { start } from "./index";
import { openModel } from "./model";
import { withSelection } from "./selection";
import type { Sources } from "./sources/types";

test("the wait between refreshes fits a timer, and a longer one is refused", () => {
  // Bun and Node run a longer timer delay at once.
  expect(maxRefreshSeconds * 1_000).toBeLessThanOrEqual(2 ** 31 - 1);
  expect((maxRefreshSeconds + 1) * 1_000).toBeGreaterThan(2 ** 31 - 1);
  expect(refreshSeconds({ ACTIVITY_REFRESH_SECONDS: String(maxRefreshSeconds) })).toBe(
    maxRefreshSeconds
  );
  expect(refreshSeconds({})).toBe(defaultRefreshSeconds);
  for (const value of [String(maxRefreshSeconds + 1), "0", "1.5", "soon"])
    expect(() => refreshSeconds({ ACTIVITY_REFRESH_SECONDS: value })).toThrow();
  // The receipt's limit at the longest wait is still a valid receipt field.
  const limit = ageLimitSeconds(1_000, { ACTIVITY_REFRESH_SECONDS: String(maxRefreshSeconds) });
  expect(receiptSchema.shape.ageLimitSeconds.safeParse(limit).success).toBe(true);
});

test("the service refuses to start with a wait longer than a timer holds", async () => {
  await expect(
    start({ ACTIVITY_DB_PATH: "/nonexistent/model.sqlite", ACTIVITY_REFRESH_SECONDS: "2147484" })
  ).rejects.toThrow("ACTIVITY_REFRESH_SECONDS");
});

// Fails if the limit counts one refresh: the data ends at its refresh's cut, so it ages through
// that refresh, the wait, and the refresh that replaces it.
test("the data may get as old as the wait plus two usual refreshes after its cut", () => {
  expect(ageLimitSeconds(90_500, { ACTIVITY_REFRESH_SECONDS: "600" })).toBe(781);
  expect(ageLimitSeconds(90_500, {})).toBe(defaultRefreshSeconds + 181);
  expect(ageLimitSeconds(0, {})).toBe(defaultRefreshSeconds);
});

const sources: Sources = {
  async *issues() {},
  async *memberships() {},
  async *activity() {},
  async *intervals() {},
  async *markers() {},
  async coverage() {
    return [];
  },
  async transcript() {
    return [];
  },
};

test("the age limit comes from the usual time of recent refreshes, not the last one", async () => {
  const model = openModel(":memory:");
  const signal = new AbortController().signal;
  const selection: Selection = { scope: { kind: "all" }, window: { hours: 24 } };
  let publishedAt = 0;
  // Each refresh's cut is `took` ms before its publication, which the frozen clock fixes.
  const refresh = async (took: number) => {
    publishedAt += 10_000_000;
    setSystemTime(new Date(publishedAt));
    const to = publishedAt - took;
    await model.refresh(sources, { from: to - 3_600_000, to, observedAt: to }, signal);
  };
  const limit = () => withSelection(model, selection, (read) => read.receipt).ageLimitSeconds;
  try {
    for (const took of [91_000, 95_000, 400_000]) await refresh(took);
    expect(model.usualRefreshMs()).toBe(95_000);
    expect(limit()).toBe(defaultRefreshSeconds + 190);
    // The data's time is the generation's cut, not its publication.
    const receipt = withSelection(model, selection, (read) => read.receipt);
    expect(receipt.dataThrough).toBe(new Date(publishedAt - 400_000).toISOString());
    // Only the 9 most recent refreshes count: once 9 newer ones end, older ones no longer do.
    for (const _ of Array(6)) await refresh(1_000_000);
    expect(model.usualRefreshMs()).toBe(1_000_000);
    for (const _ of Array(9)) await refresh(50_000);
    expect(model.usualRefreshMs()).toBe(50_000);
    expect(limit()).toBe(defaultRefreshSeconds + 100);
  } finally {
    setSystemTime();
    model.close();
  }
});

test("an even count of recent refreshes takes the mean of the middle two", async () => {
  const model = openModel(":memory:");
  const signal = new AbortController().signal;
  try {
    expect(model.usualRefreshMs()).toBeNull();
    for (const [index, took] of [900_000, 91_000, 95_000, 110_000].entries()) {
      const publishedAt = (index + 1) * 10_000_000;
      setSystemTime(new Date(publishedAt));
      const to = publishedAt - took;
      await model.refresh(sources, { from: to - 3_600_000, to, observedAt: to }, signal);
    }
    expect(model.usualRefreshMs()).toBe(102_500);
  } finally {
    setSystemTime();
    model.close();
  }
});

test("a read model without recorded refresh times uses its generation's own", () => {
  const model = openModel(":memory:");
  try {
    model.db.exec(`
      UPDATE generation SET id = 'first', start_at = 0, end_at = 100, observed_at = 100,
        published_at = 120100;
    `);
    const selection: Selection = {
      scope: { kind: "roots", roots: ["DEMO-1"] },
      window: { from: "1970-01-01T00:00:00.010Z", to: "1970-01-01T00:00:00.090Z" },
    };
    const receipt = withSelection(model, selection, (read) => read.receipt);
    expect(receipt.ageLimitSeconds).toBe(defaultRefreshSeconds + 240);
    expect(receipt.dataThrough).toBe("1970-01-01T00:00:00.100Z");
  } finally {
    model.close();
  }
});
