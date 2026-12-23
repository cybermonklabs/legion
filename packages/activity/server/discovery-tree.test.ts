import { expect, test } from "bun:test";
import { openDiscovery } from "./discovery-store";
import { reportedRunnerWait } from "./discovery-tree";

test("the current tree only shows candidates with a recorded matching issue", () => {
  const db = openDiscovery(":memory:");
  try {
    const episode = {
      title: "Lead",
      reason: "One record",
      occurredAt: "2026-01-01T00:00:00Z",
      evidence: [{ label: "Issue", url: "https://dispatch.example/issues/VLX-2" }],
    };
    db.record([
      { ...episode, key: "fleet" },
      { ...episode, key: "child", issueKey: "VLX-2" },
      { ...episode, key: "outside", issueKey: "OTHER-3" },
    ]);
    expect(db.list().length).toBe(3);
    const [match] = db.list(["VLX-1", "VLX-2"]);
    expect(db.list(["VLX-1", "VLX-2"]).map(({ issueKey }) => issueKey)).toEqual(["VLX-2"]);
    expect(db.list([])).toEqual([]);
    expect(db.resolve(match?.id ?? 0, "dismissed")).toBe(true);
    expect(db.list(["VLX-2"])[0]?.status).toBe("dismissed");
  } finally {
    db.close();
  }
});

test("scoped and fleet run receipts do not overwrite each other", () => {
  const db = openDiscovery(":memory:");
  try {
    const run = { from: "2026-01-01T00:00:00Z", to: "2026-01-02T00:00:00Z", added: 2, checks: [] };
    db.recordRun(run);
    db.recordRun({ ...run, added: 1 }, "tree");
    expect(db.lastRun()?.added).toBe(2);
    expect(db.lastRun("tree")?.added).toBe(1);
  } finally {
    db.close();
  }
});

test("only extracts a long reported queue in runner context", () => {
  expect(
    reportedRunnerWait(
      "Started after 34 minutes in the queue. The run waited for a shared Arm runner."
    )
  ).toBe(34);
  expect(
    reportedRunnerWait("Started after 34 minutes in the queue for the team meeting.")
  ).toBeUndefined();
  expect(reportedRunnerWait("Shared runner spent 12 minutes in the queue.")).toBeUndefined();
});
