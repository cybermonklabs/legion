import { expect, mock, spyOn, test } from "bun:test";
import type { DeliberateDeleteReporter } from "@legion/proof-editor";
import { Y } from "@legion/proof-editor/testing";
import { until } from "@legion/test-fixtures/wait";

import { createEditor, type EditorHandle } from "../features/doc/editor";
import { compiledBlockSchema } from "../features/doc/schema";
import * as reportModule from "./deliberate-delete-report";
import { createDeliberateDeleteReporter, DELIBERATE_DELETE_MARK } from "./deliberate-delete-report";
import * as rum from "./rum";
import { RUM_MARKS } from "./timing-contract";

type Report = Parameters<DeliberateDeleteReporter["report"]>;
const DELETES: readonly Report[] = [["fresh-character"], ["paste"]];
const FALLBACK: Report = ["alignment-fallback", [1_000, 1_000]];
type ContextBuilder = NonNullable<Parameters<typeof createDeliberateDeleteReporter>[0]>;

/** The fallback row's item and the q's the other page appends to it (`cases.ts`): with a K typed
 *  at its start the item is 1,000 characters and the copy 2,001, more than any band within the
 *  alignment's size bound aligns. */
const FALLBACK_ITEM = "a".repeat(999);
const FALLBACK_TYPED = "q".repeat(1_002);
const FALLBACK_WARNING = "structural carry: matched no character of an element of ";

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

for (const report of [...DELETES, FALLBACK]) {
  test(`with tracking off, the reporter of ${report[0]} checks tracking first, builds no context and sends nothing`, () => {
    assertOffPath(createDeliberateDeleteReporter, [report]);
  });
}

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

/** The position of the paragraph of `view` whose text is `text`. */
function paragraphAt(view: EditorHandle["view"], text: string): number {
  let at = -1;
  view.state.doc.descendants((node, pos) => {
    if (at < 0 && node.type.name === "paragraph" && node.textContent === text) at = pos;
    return at < 0;
  });
  if (at < 0) throw new Error(`no paragraph reads ${text}`);
  return at;
}

/** Appends `typed` to the item that reads `text` and nests that item in the item before it, in
 *  one transaction of `view`, as the fallback row's page does (`sinkAndType`,
 *  `e2e/witness/gestures.ts`). */
function appendAndNest(view: EditorHandle["view"], text: string, typed: string): void {
  let listPos = -1;
  let index = -1;
  view.state.doc.descendants((node, pos) => {
    if (listPos >= 0) return false;
    if (node.type.name !== "bullet_list") return true;
    node.forEach((child, _offset, at) => {
      if (index < 0 && child.firstChild?.textContent === text) index = at;
    });
    if (index >= 0) listPos = pos;
    return listPos < 0;
  });
  const { tr } = view.state;
  const list = tr.doc.nodeAt(listPos);
  if (list === null || index < 1) throw new Error(`no item reading ${text} follows another`);
  let itemPos = listPos + 1;
  for (let child = 0; child < index; child += 1) itemPos += list.child(child).nodeSize;
  // Past the item's and its paragraph's opening tokens, to the end of the text.
  tr.insertText(typed, itemPos + 2 + text.length);
  const typedList = tr.doc.nodeAt(listPos);
  if (typedList === null) throw new Error(`no list stands at ${listPos} once the text is typed`);
  const previous = typedList.child(index - 1);
  const item = typedList.child(index);
  const nested = previous.content.addToEnd(typedList.type.create(null, item));
  tr.replaceWith(itemPos - previous.nodeSize, itemPos + item.nodeSize, previous.copy(nested));
  view.dispatch(tr);
}

/**
 * What Bob's page does with a remote transaction whose one element takes the alignment's
 * fallback, through the page's own editor (`createEditor`) with `reporter` as the reporter it
 * makes, while RUM tracking reads `tracking`. Bob types K at the start of the item of 999 a's;
 * Alice, who has not seen it, appends 1,002 q's and nests the item, as Tab does, in one
 * transaction; Bob takes that transaction in one update, as the fallback row's page does on its
 * reconnect. Answers the lines Bob's page warned and the deliberate-delete marks it sent.
 */
async function fallbackOnBobsPage(reporter: DeliberateDeleteReporter, tracking: boolean) {
  const aliceDoc = new Y.Doc();
  const bobDoc = new Y.Doc();
  const opened: { handle: EditorHandle; root: HTMLElement }[] = [];
  const open = async (name: string, ydoc: Y.Doc) => {
    const root = document.body.appendChild(document.createElement("div"));
    const handle = await createEditor(root, {
      awareness: null,
      blockSchema: compiledBlockSchema,
      // No decision block in this row's document.
      onAskBlockHosts: () => {},
      // No picture in this row's document, so nothing ever asks for a latest version.
      watchPicture: () => () => {},
      user: { color: "#f59e0b", name },
      ydoc,
    });
    opened.push({ handle, root });
    return handle;
  };
  try {
    const alice = await open("alice", aliceDoc);
    alice.setMarkdown(`- RFIRST\n- ${FALLBACK_ITEM}\n`);
    Y.applyUpdate(bobDoc, Y.encodeStateAsUpdate(aliceDoc));
    let made = 0;
    const making = spyOn(reportModule, "createDeliberateDeleteReporter").mockImplementation(() => {
      made += 1;
      return reporter;
    });
    const bob = await open("bob", bobDoc).finally(() => making.mockRestore());
    expect(made).toBe(1);
    const item = paragraphAt(bob.view, FALLBACK_ITEM);
    bob.view.dispatch(bob.view.state.tr.insertText("K", item + 1));
    appendAndNest(alice.view, FALLBACK_ITEM, FALLBACK_TYPED);
    const tracked = spyOn(rum, "rumTracking").mockReturnValue(tracking);
    const mark = spyOn(rum, "rumMark").mockImplementation(() => {});
    const warn = spyOn(console, "warn").mockImplementation(() => {});
    try {
      Y.applyUpdate(bobDoc, Y.encodeStateAsUpdate(aliceDoc, Y.encodeStateVector(bobDoc)));
      await until("Bob's page holds the K at the start of the copy, then the a's and the q's", () =>
        bob.view.state.doc.textContent.endsWith(`K${FALLBACK_ITEM}${FALLBACK_TYPED}`)
      );
      return {
        marks: mark.mock.calls.filter(([name]) => name === DELIBERATE_DELETE_MARK),
        warnings: warn.mock.calls
          .map(([line]) => String(line))
          .filter((line) => line.startsWith(FALLBACK_WARNING)),
      };
    } finally {
      warn.mockRestore();
      mark.mockRestore();
      tracked.mockRestore();
    }
  } finally {
    for (const { handle, root } of opened) {
      await handle.destroy();
      root.remove();
    }
  }
}

test("with tracking off, a real fallback on the page's editor asks the reporter once, which builds no context and reports nothing", async () => {
  const context = mock<ContextBuilder>((...[kind]) =>
    kind === "alignment-fallback"
      ? { case: kind, element_length: 0, target_length: 0 }
      : { case: kind }
  );
  const reporter = createDeliberateDeleteReporter(context);
  const enabled = spyOn(reporter, "enabled");
  const report = spyOn(reporter, "report");
  const seen = await fallbackOnBobsPage(reporter, false);
  expect(seen.warnings).toEqual([
    expect.stringContaining("of 1000 characters with its target's 2001:"),
  ]);
  expect(enabled).toHaveBeenCalledTimes(1);
  expect(report).not.toHaveBeenCalled();
  expect(context).not.toHaveBeenCalled();
  expect(seen.marks).toEqual([]);
});

test("with tracking on, a real fallback on the page's editor reports once and sends the case and the two lengths alone", async () => {
  const reporter = createDeliberateDeleteReporter();
  const enabled = spyOn(reporter, "enabled");
  const report = spyOn(reporter, "report");
  const seen = await fallbackOnBobsPage(reporter, true);
  expect(seen.warnings).toEqual([
    expect.stringContaining("of 1000 characters with its target's 2001:"),
  ]);
  expect(enabled).toHaveBeenCalledTimes(1);
  expect(report.mock.calls).toEqual([["alignment-fallback", [1_000, 2_001]]]);
  expect(seen.marks).toStrictEqual([
    [
      DELIBERATE_DELETE_MARK,
      { case: "alignment-fallback", element_length: 1_000, target_length: 2_001 },
    ],
  ]);
});
