import { expect, mock, spyOn, test } from "bun:test";
import type { DeliberateDeleteReporter } from "@legion/proof-editor";

import { createDeliberateDeleteReporter, DELIBERATE_DELETE_MARK } from "./deliberate-delete-report";
import * as rum from "./rum";
import { RUM_MARKS } from "./timing-contract";

type Report = Parameters<DeliberateDeleteReporter["report"]>;
const DELETES: readonly Report[] = [["fresh-character"], ["paste"]];
const FALLBACK: Report = ["alignment-fallback", [1_000, 1_000]];
type ContextBuilder = NonNullable<Parameters<typeof createDeliberateDeleteReporter>[0]>;

/**
 * The same off-path assertion tests the real reporter and rejects an eager-context mutant: with
 * tracking off, each of `reports` asks tracking once and builds and sends nothing.
 */
function assertOffPath(
  makeReporter: (buildContext: ContextBuilder) => DeliberateDeleteReporter,
  reports: readonly Report[]
) {
  const calls: string[] = [];
  const tracking = spyOn(rum, "rumTracking").mockImplementation(() => {
    calls.push("enabled");
    return false;
  });
  const context = mock<ContextBuilder>((...[kind]) => {
    calls.push("context");
    return kind === "alignment-fallback"
      ? { case: kind, element_length: 0, target_length: 0 }
      : { case: kind };
  });
  const mark = spyOn(rum, "rumMark").mockImplementation(() => {
    calls.push("rumMark");
  });
  try {
    const reporter = makeReporter(context);
    expect(calls).toEqual([]);
    for (const report of reports) reporter.report(...report);
    expect(context).not.toHaveBeenCalled();
    expect(mark).not.toHaveBeenCalled();
    expect(calls).toEqual(reports.map(() => "enabled"));
  } finally {
    mark.mockRestore();
    tracking.mockRestore();
  }
}

/** The marks the reporter sends for `reports` while tracking is on. */
function trackedMarks(reports: readonly Report[]) {
  const tracking = spyOn(rum, "rumTracking").mockReturnValue(true);
  const mark = spyOn(rum, "rumMark").mockImplementation(() => {});
  try {
    const reporter = createDeliberateDeleteReporter();
    for (const report of reports) {
      expect(reporter.enabled()).toBeTrue();
      reporter.report(...report);
    }
    return mark.mock.calls;
  } finally {
    mark.mockRestore();
    tracking.mockRestore();
  }
}

test("each tracked delete sends the contract mark with the case as its only field", () => {
  expect(trackedMarks(DELETES)).toStrictEqual([
    ["dispatch.editor.deliberate-delete", { case: "fresh-character" }],
    ["dispatch.editor.deliberate-delete", { case: "paste" }],
  ]);
});

test("a tracked alignment fallback sends one contract mark with the case and the two lengths alone", () => {
  expect(trackedMarks([["alignment-fallback", [100, 9_900]]])).toStrictEqual([
    [
      "dispatch.editor.deliberate-delete",
      { case: "alignment-fallback", element_length: 100, target_length: 9_900 },
    ],
  ]);
});

test("enabled reads the current tracking state rather than the state at construction", () => {
  const tracking = spyOn(rum, "rumTracking").mockReturnValue(false);
  try {
    const reporter = createDeliberateDeleteReporter();
    expect(reporter.enabled()).toBeFalse();
    tracking.mockReturnValue(true);
    expect(reporter.enabled()).toBeTrue();
    tracking.mockReturnValue(false);
    expect(reporter.enabled()).toBeFalse();
  } finally {
    tracking.mockRestore();
  }
});

test("with tracking off, the reporter checks tracking first, builds no context and sends nothing", () => {
  assertOffPath(createDeliberateDeleteReporter, [...DELETES, FALLBACK]);
});

test("negative control: the off-path assertion rejects building context before checking tracking, for a delete and for a fallback", () => {
  const eager = (buildContext: ContextBuilder): DeliberateDeleteReporter => ({
    enabled: () => rum.rumTracking(),
    report(...report) {
      const context = buildContext(...report);
      if (!rum.rumTracking()) return;
      rum.rumMark(DELIBERATE_DELETE_MARK, context);
    },
  });
  for (const report of [...DELETES, FALLBACK]) {
    expect(() => assertOffPath(eager, [report])).toThrow();
  }
});

test("the delete action stays outside the expert-path timing marks", () => {
  expect<readonly string[]>(RUM_MARKS).not.toContain(DELIBERATE_DELETE_MARK);
});
