import { expect, test } from "bun:test";
import type { Receipt } from "../shared/contract";
import { markSurfaceAge } from "./selection";

const receipt = (): Receipt => ({
  scope: { kind: "project", project: "DEMO" },
  window: { from: "2026-12-18T09:00:00.000Z", to: "2026-12-25T09:00:00.000Z" },
  label: "DEMO project",
  generation: "current",
  publishedAt: "2026-12-25T09:05:00.000Z",
  coverage: [{ source: "transcripts", host: null, through: null, state: "complete", detail: null }],
  refreshError: null,
});
const day = (iso: string) => Date.parse(iso);
const failed = {
  generation: "older",
  observedAt: day("2026-12-25T08:24:00.000Z"),
  completeFrom: null,
  failedAt: day("2026-12-25T09:00:00.000Z"),
  reason: "its refresh took longer than 60 s",
};

test("a surface prepared in the receipt's generation, and complete, adds nothing", () => {
  const marked = markSurfaceAge(receipt(), { ...failed, generation: "current", reason: null });
  expect(marked.surfaceData).toBeUndefined();
  expect(markSurfaceAge(receipt(), null).surfaceData).toBeUndefined();
});

test("an older preparation says from when its data is and why", () => {
  expect(markSurfaceAge(receipt(), failed).surfaceData).toEqual({
    dataFrom: "2026-12-25T08:24:00.000Z",
    reason: "its refresh took longer than 60 s",
    completeFrom: null,
  });
});

test("a surface that never kept a write has no data time", () => {
  expect(
    markSurfaceAge(receipt(), {
      ...failed,
      generation: null,
      observedAt: null,
      reason: "its refresh failed: the store did not answer",
    }).surfaceData
  ).toEqual({
    dataFrom: null,
    reason: "its refresh failed: the store did not answer",
    completeFrom: null,
  });
});

test("a fill still loading days inside the window says from which day it is complete", () => {
  const loading = {
    ...failed,
    generation: "current",
    reason: null,
    completeFrom: day("2026-12-23T00:00:00.000Z"),
  };
  expect(markSurfaceAge(receipt(), loading).surfaceData).toEqual({
    dataFrom: null,
    reason: null,
    completeFrom: "2026-12-23T00:00:00.000Z",
  });
  // A window that starts after the complete day needs no line.
  expect(
    markSurfaceAge(receipt(), loading, day("2026-12-24T00:00:00.000Z")).surfaceData
  ).toBeUndefined();
});
