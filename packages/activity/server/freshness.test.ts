import { expect, test } from "bun:test";
import type { Selection } from "../shared/contract";
import { ageLimitSeconds, defaultRefreshSeconds } from "./freshness";
import { openModel } from "./model";
import { withSelection } from "./selection";

test("the data may get as old as the wait between refreshes plus the last refresh's time", () => {
  const generation = { observedAt: 1_000, publishedAt: 91_500 };
  expect(ageLimitSeconds(generation, { ACTIVITY_REFRESH_SECONDS: "600" })).toBe(691);
  expect(ageLimitSeconds(generation, {})).toBe(defaultRefreshSeconds + 91);
  // A clock step backwards never shortens the limit below the wait.
  expect(ageLimitSeconds({ observedAt: 5_000, publishedAt: 1_000 }, {})).toBe(
    defaultRefreshSeconds
  );
});

test("each receipt states the age limit of its generation", () => {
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
    expect(receipt.ageLimitSeconds).toBe(
      ageLimitSeconds({ observedAt: 100, publishedAt: 120_100 })
    );
    expect(receipt.ageLimitSeconds).toBe(defaultRefreshSeconds + 120);
  } finally {
    model.close();
  }
});
