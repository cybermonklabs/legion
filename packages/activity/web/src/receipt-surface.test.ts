import { expect, test } from "bun:test";
import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { markSurfaceAge } from "../../server/selection";
import { type Receipt, receiptSchema } from "../../shared/contract";
import { CoverageNotice, surfaceDataText } from "./receipt";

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

test("an older preparation says from when its data is and why, in place of the publish time", () => {
  const marked = receiptSchema.parse(markSurfaceAge(receipt(), failed));
  expect(surfaceDataText(marked.surfaceData)).toEqual({
    age: "This page's data is from 25 Dec, 08:24 UTC: its refresh took longer than 60 s.",
    loading: null,
  });
  const html = renderToStaticMarkup(createElement(CoverageNotice, { receipt: marked }));
  expect(html).toContain("This page&#x27;s data is from 25 Dec, 08:24 UTC");
  expect(html).not.toContain("Data published");
});

test("a surface that never kept a write says it has no data yet", () => {
  const marked = markSurfaceAge(receipt(), {
    ...failed,
    generation: null,
    observedAt: null,
    reason: "its refresh failed: the store did not answer",
  });
  expect(surfaceDataText(marked.surfaceData).age).toBe(
    "This page has no data yet: its refresh failed: the store did not answer."
  );
});

test("a fill that is still loading earlier days in the window says from which day it is complete", () => {
  const loading = { ...failed, generation: "current", reason: null };
  const partial = markSurfaceAge(receipt(), {
    ...loading,
    completeFrom: day("2026-12-23T00:00:00.000Z"),
  });
  expect(surfaceDataText(partial.surfaceData)).toEqual({
    age: null,
    loading: "Data from 23 Dec; earlier days are loading.",
  });
  const html = renderToStaticMarkup(createElement(CoverageNotice, { receipt: partial }));
  expect(html).toContain("Data from 23 Dec; earlier days are loading.");
  expect(html).toContain("Data published");
  // A window that starts after the complete day needs no line.
  const inside = markSurfaceAge(
    receipt(),
    { ...loading, completeFrom: day("2026-12-23T00:00:00.000Z") },
    day("2026-12-24T00:00:00.000Z")
  );
  expect(inside.surfaceData).toBeUndefined();
});
