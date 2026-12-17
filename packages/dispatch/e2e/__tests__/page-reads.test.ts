import { expect, test } from "bun:test";

import {
  firstScreenOf,
  judgeReading,
  type PageReading,
  PageReadLedger,
  type PanelPaint,
} from "../page-reads";

function reading(overrides: Partial<PageReading>): PageReading {
  return {
    cls: 0.01,
    firstScreenMs: 900,
    inpMs: null,
    json: 400_000,
    lcpMs: 600,
    reads: 6,
    refetch: 0,
    socket: 2_000,
    total: 402_000,
    trigger: "navigation",
    view: "spec",
    width: 1440,
    ...overrides,
  };
}

test("an empty reading is UNKNOWN, never PASS", () => {
  for (const held of [true, false]) {
    const nothing = judgeReading(reading({ json: 0, reads: 0, socket: 0, total: 0 }), { held });
    expect(nothing.verdict).toBe("UNKNOWN");
    expect(nothing.fails).toBe(held);
    const undrawn = judgeReading(reading({ firstScreenMs: null }), { held });
    expect(undrawn.verdict).toBe("UNKNOWN");
    const unpressed = judgeReading(reading({ inpMs: null, trigger: "press" }), { held });
    expect(unpressed.verdict).toBe("UNKNOWN");
  }
});

test("a held view over its bound fails", () => {
  const over = reading({ json: 2_090_000, socket: 10_000, total: 2_100_000 });
  expect(judgeReading(over, { held: true })).toMatchObject({ fails: true, verdict: "FAIL" });
  // An unheld view prints the same reading and verdict, and fails no row.
  const unheld = judgeReading(over, { held: false });
  expect(unheld).toMatchObject({ fails: false, verdict: "FAIL" });
  expect(unheld.line).toBe(
    "page-reads view=spec trigger=navigation width=1440 total=2100000 json=2090000 socket=10000 refetch=0 reads=6 first_screen_ms=900 lcp_ms=600 inp_ms=none cls=0.010 verdict=FAIL"
  );
  // A time over its bound fails only where times are held: a remote pod prints them as advice.
  const slow = reading({ firstScreenMs: 2_600 });
  expect(judgeReading(slow, { held: true }).verdict).toBe("FAIL");
  expect(judgeReading(slow, { held: true, timesAdvisory: true })).toMatchObject({
    fails: false,
    verdict: "PASS",
  });
});

test("two answers of one path that each fit but together pass 2,000,000 fail", () => {
  const ledger = new PageReadLedger();
  ledger.request("1", "http://127.0.0.1:4100/api/v1/issues/LOAD-1", "GET", 10);
  ledger.data("1", 1_100_000);
  ledger.finished("1", 20);
  ledger.request("2", "http://127.0.0.1:4100/api/v1/issues/LOAD-1", "GET", 30);
  ledger.data("2", 600_000);
  ledger.data("2", 500_000);
  ledger.finished("2", 40);
  // Neither the editor's room sync nor a file outside the API counts.
  ledger.request("3", "http://127.0.0.1:4100/assets/index.js", "GET", 30);
  ledger.data("3", 900_000);
  ledger.finished("3", 50);
  ledger.socket("4", "ws://127.0.0.1:4100/ws/doc?artifact=a");
  ledger.frame("4", 50_000);
  ledger.socket("5", "ws://127.0.0.1:4100/ws/live");
  ledger.frame("5", 700);
  expect(ledger.inFlight()).toBe(0);

  const totals = ledger.totals();
  expect(totals).toMatchObject({
    json: 2_200_000,
    reads: 2,
    refetch: 1_100_000,
    socket: 700,
    total: 2_200_700,
  });
  expect(totals.requests).toEqual([
    { method: "GET", path: "/api/v1/issues/LOAD-1" },
    { method: "GET", path: "/api/v1/issues/LOAD-1" },
  ]);
  const judged = judgeReading(reading({ ...totals, firstScreenMs: 800 }), { held: true });
  expect(judged).toMatchObject({ fails: true, verdict: "FAIL" });
});

const HEADER: PanelPaint = { at: 400, identifier: "issue-page-content", inPanel: false };

test("a panel painted after a larger header is the reading, and lcp_ms is printed apart", () => {
  const panel: PanelPaint = { at: 2_700, identifier: "issue-panel-content", inPanel: true };
  const drawn = firstScreenOf("issue", [HEADER, panel], 0);
  expect(drawn).toBe(2_700);
  const judged = judgeReading(reading({ firstScreenMs: drawn, lcpMs: 400 }), { held: true });
  expect(judged.verdict).toBe("FAIL");
  expect(judged.line).toContain("first_screen_ms=2700 lcp_ms=400");
  // A mark outside the active panel other than the header's is no panel paint.
  expect(
    firstScreenOf(
      "issue",
      [HEADER, { at: 500, identifier: "issue-panel-content", inPanel: false }],
      0
    )
  ).toBeNull();
});

test("a tab opened by a press reads from the press", () => {
  const panel: PanelPaint = { at: 7_600, identifier: "issue-panel-empty", inPanel: true };
  expect(firstScreenOf("issue", [HEADER, panel], 5_000)).toBe(2_600);
  // A panel paint from before the press belongs to the tab it left.
  const old: PanelPaint = { at: 4_000, identifier: "issue-panel-content", inPanel: true };
  expect(firstScreenOf("issue", [HEADER, old], 5_000)).toBeNull();
  expect(firstScreenOf("board", [{ at: 900, identifier: "board-card", inPanel: false }], 0)).toBe(
    900
  );
});
