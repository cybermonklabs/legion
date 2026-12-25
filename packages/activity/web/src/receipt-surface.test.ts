import { expect, test } from "bun:test";
import { createElement } from "react";
import { type Receipt, receiptSchema } from "../../shared/contract";
import { registerDom } from "../test/dom";

// React DOM checks for a document when it loads, and `bun test` shares modules between files, so
// the coverage notice (which loads React DOM through the design system) loads after the DOM.
const { render } = await registerDom("http://activity.test/timeline");
const { CoverageNotice, surfaceDataText } = await import("./receipt");

const receipt = (surfaceData?: Receipt["surfaceData"]): Receipt =>
  receiptSchema.parse({
    scope: { kind: "project", project: "DEMO" },
    window: { from: "2026-12-18T09:00:00.000Z", to: "2026-12-25T09:00:00.000Z" },
    label: "DEMO project",
    generation: "current",
    publishedAt: "2026-12-25T09:05:00.000Z",
    coverage: [
      { source: "transcripts", host: null, through: null, state: "complete", detail: null },
    ],
    refreshError: null,
    ...(surfaceData && { surfaceData }),
  });
const html = (value: Receipt) => {
  const view = render(createElement(CoverageNotice, { receipt: value }));
  const markup = view.container.innerHTML;
  view.unmount();
  return markup;
};

test("an older surface page says from when its data is and why, in place of the publish time", () => {
  const older = receipt({
    dataFrom: "2026-12-25T08:24:00.000Z",
    reason: "its refresh took longer than 60 s",
    completeFrom: null,
  });
  expect(surfaceDataText(older.surfaceData)).toEqual({
    age: "This page's data is from 25 Dec, 08:24 UTC: its refresh took longer than 60 s.",
    loading: null,
  });
  expect(html(older)).toContain("This page's data is from 25 Dec, 08:24 UTC");
  expect(html(older)).not.toContain("Data published");
  expect(html(receipt())).toContain("Data published");
});

test("a surface that never kept a write says it has no data yet", () => {
  const none = receipt({
    dataFrom: null,
    reason: "its refresh failed: the store did not answer",
    completeFrom: null,
  });
  expect(surfaceDataText(none.surfaceData).age).toBe(
    "This page has no data yet: its refresh failed: the store did not answer."
  );
});

test("a fill that is still loading earlier days says from which day it is complete", () => {
  const loading = receipt({
    dataFrom: null,
    reason: null,
    completeFrom: "2026-12-23T00:00:00.000Z",
  });
  expect(surfaceDataText(loading.surfaceData)).toEqual({
    age: null,
    loading: "Data from 23 Dec; earlier days are loading.",
  });
  expect(html(loading)).toContain("Data from 23 Dec; earlier days are loading.");
  expect(html(loading)).toContain("Data published");
});

test("a partial six-hour fill names its UTC boundary without rounding it to midnight", () => {
  const loading = receipt({
    dataFrom: null,
    reason: null,
    completeFrom: "2026-12-23T06:00:00.000Z",
  });
  const notice = "Data from 23 Dec, 06:00 UTC; earlier hours are loading.";
  expect(surfaceDataText(loading.surfaceData)).toEqual({ age: null, loading: notice });
  expect(html(loading)).toContain(notice);
  expect(html(receipt())).not.toContain("are loading");
});

test("a history fill can show its coverage without the normal-running age limit", () => {
  const value = {
    ...receipt({ dataFrom: null, reason: null, completeFrom: "2026-12-23T22:00:00.000Z" }),
    ageLimitSeconds: 86_940,
  };
  expect(html(value)).toContain("In normal running, at most 1449 min old.");
  const view = render(createElement(CoverageNotice, { receipt: value, showDataAge: false }));
  const markup = view.container.innerHTML;
  view.unmount();
  expect(markup).toContain("Data from 23 Dec, 22:00 UTC; earlier hours are loading.");
  expect(markup).toContain("Data published");
  expect(markup).not.toContain("In normal running");
});

test("stalled history says why while current surface data keeps its published date", () => {
  const stalled = receipt({
    dataFrom: null,
    reason: null,
    completeFrom: "2026-12-23T18:15:00.001Z",
    historyError: "the store did not answer",
  });
  expect(stalled.surfaceData?.completeFrom).toBe("2026-12-23T18:15:00.001Z");
  const markup = html(stalled);
  expect(markup).toContain("Data from 23 Dec, 18:16 UTC");
  expect(markup).toContain("Earlier days could not be loaded: the store did not answer.");
  expect(markup).toContain("Data published");
  expect(markup).not.toContain("earlier days are loading");
  expect(markup).not.toContain("This page's data is from");
});
