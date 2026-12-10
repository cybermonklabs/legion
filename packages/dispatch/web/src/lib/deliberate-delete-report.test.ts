import { expect, mock, spyOn, test } from "bun:test";

import {
  createDeliberateDeleteReporter,
  DELIBERATE_DELETE_MARK,
  type DeliberateDeleteCase,
  type DeliberateDeleteReporter,
} from "./deliberate-delete-report";
import * as rum from "./rum";
import { RUM_MARKS } from "./timing-contract";

const cases: readonly DeliberateDeleteCase[] = ["fresh-character", "paste"];
type ContextBuilder = NonNullable<Parameters<typeof createDeliberateDeleteReporter>[0]>;

/** The same off-path assertion tests the real reporter and rejects an eager-context mutant. */
function assertOffPath(makeReporter: (buildContext: ContextBuilder) => DeliberateDeleteReporter) {
  const calls: string[] = [];
  const tracking = spyOn(rum, "rumTracking").mockImplementation(() => {
    calls.push("enabled");
    return false;
  });
  const context = mock((kind: DeliberateDeleteCase) => {
    calls.push("context");
    return { case: kind };
  });
  const mark = spyOn(rum, "rumMark").mockImplementation(() => {
    calls.push("rumMark");
  });
  try {
    const reporter = makeReporter(context);
    expect(calls).toEqual([]);
    for (const kind of cases) reporter.report(kind);
    expect(context).not.toHaveBeenCalled();
    expect(mark).not.toHaveBeenCalled();
    expect(calls).toEqual(["enabled", "enabled"]);
  } finally {
    mark.mockRestore();
    tracking.mockRestore();
  }
}

test("each tracked delete sends the contract mark with the case as its only field", () => {
  const tracking = spyOn(rum, "rumTracking").mockReturnValue(true);
  const mark = spyOn(rum, "rumMark").mockImplementation(() => {});
  try {
    const reporter = createDeliberateDeleteReporter();
    for (const kind of cases) {
      expect(reporter.enabled()).toBeTrue();
      reporter.report(kind);
    }
    expect(mark.mock.calls).toStrictEqual([
      ["dispatch.editor.deliberate-delete", { case: "fresh-character" }],
      ["dispatch.editor.deliberate-delete", { case: "paste" }],
    ]);
  } finally {
    mark.mockRestore();
    tracking.mockRestore();
  }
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
  assertOffPath(createDeliberateDeleteReporter);
});

test("negative control: the off-path assertion rejects building context before checking tracking", () => {
  expect(() =>
    assertOffPath((buildContext) => ({
      enabled: () => rum.rumTracking(),
      report(kind) {
        const context = buildContext(kind);
        if (!rum.rumTracking()) return;
        rum.rumMark(DELIBERATE_DELETE_MARK, context);
      },
    }))
  ).toThrow();
});

test("the delete action stays outside the expert-path timing marks", () => {
  expect<readonly string[]>(RUM_MARKS).not.toContain(DELIBERATE_DELETE_MARK);
});
