/** @stack real native Chromium input, priority writes and durable document rooms */
import { readFileSync } from "node:fs";

import type { DocumentJSON } from "@legion/proof-editor/document-json";
import {
  createIssue,
  createPriority,
  createProject,
  createProjectDocument,
  editArtifact,
  getArtifactText,
  listPriorities,
} from "./api";
import { blockId, connectedDot, documentEditor, placeCaretIn, selectTextIn } from "./editor";
import {
  accessChrome,
  assertWriters,
  baselineControlScenario,
  bothWriters,
  buildHtmlFlowHost,
  closeUndoCapture,
  compose,
  controlledEmptyCompositionScenario,
  dependencyHistoryScenario,
  editorEvents,
  expectDropRestoration,
  expectFlow,
  expectOriginalDrop,
  FlowEvidence,
  type FlowFixture,
  type FlowSnapshot,
  flowEditorSnapshot,
  flowFixtures,
  heldEditor,
  htmlParagraph,
  interactionScenario,
  mountHtmlFlowHost,
  nativeCycle,
  nativeCycles,
  nativeDeleteToEmptyScenario,
  nativeDrop,
  nativePaste,
  observeEditor,
  occurrences,
  permissionScenarios,
  preparePage,
  priorityScenario,
  produceNativeHistoryState,
  SAVE_WAIT,
  saveScenarios,
  selectHTML,
  sinkFollowingItem,
  sources,
  storedDocument,
  strictVersionRead,
  UNREADABLE,
  withoutBlockIds,
} from "./html-flow-scenarios";
import { pauseClock } from "./page-clock";
import { engineReadBack } from "./read-back";
import {
  type Browser,
  type BrowserContext,
  expect,
  type Locator,
  type Page,
  type TestInfo,
  test,
} from "./test";
import { asUser } from "./users";

const singleLine = readFileSync(
  new URL("../../envoy/internal/dispatch/pmdoc/testdata/corpus/html.md", import.meta.url),
  "utf8"
);
const hardBreak = readFileSync(
  new URL(
    "../../envoy/internal/dispatch/pmdoc/testdata/corpus/hard-break-before-inline-html-then-a-paragraph.md",
    import.meta.url
  ),
  "utf8"
);
const lazyLines = readFileSync(
  new URL(
    "../../envoy/internal/dispatch/pmdoc/testdata/corpus/lazy-lines-holding-only-an-html-tag.md",
    import.meta.url
  ),
  "utf8"
);

// Numbered clipboard targets deliberately repeat a title, so they use the existing duplicate override.
async function openDocument(
  browser: Browser,
  name: string,
  info: TestInfo,
  history: "local" | "shared" = "local",
  repeatedTitle = false
) {
  let path: string;
  let artifact: string;
  if (history === "shared") {
    const created = await createProjectDocument("FLOW", { name });
    path = `/projects/FLOW/documents/${created.artifact.slug}`;
    artifact = created.artifact.id;
  } else {
    const issue = await createIssue({
      project: "FLOW",
      title: name,
      ...(repeatedTitle ? { force: true } : {}),
    });
    path = `/issues/${issue.key}/spec`;
    artifact = issue.primary_artifact_id;
  }
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const evidence = new FlowEvidence(page, info, name.replaceAll(/[^a-zA-Z0-9-]/g, "-"));
    await preparePage(page);
    await page.clock.install();
    await page.goto(path);
    const editor = documentEditor(page);
    await heldEditor(editor);
    await expect(connectedDot(page)).toHaveText("connected");
    await pauseClock(page);
    await observeEditor(editor);
    if (!artifact) throw new Error("the owned document has no artifact");
    return { artifact, context, editor, evidence, path, page };
  } catch (error) {
    await context.close();
    throw error;
  }
}

interface Peer {
  context: BrowserContext;
  editor: Locator;
  page: Page;
}

/** A second client of `path`, in a browser context of its own: a page's clock is its context's,
 *  so a page opened beside one whose clock is paused would load with every timer held and never
 *  draw its editor. */
async function openPeer(browser: Browser, path: string): Promise<Peer> {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await preparePage(page);
    await page.goto(path);
    const editor = documentEditor(page);
    await heldEditor(editor);
    return { context, editor, page };
  } catch (error) {
    await context.close();
    throw error;
  }
}

async function loadFixture(page: Page, editor: Locator, fixture: FlowFixture): Promise<void> {
  if (fixture.key === "six" || fixture.key === "seven")
    await sinkFollowingItem(page, editor, fixture);
  else await nativePaste(page, editor, sources[fixture.key]);
  await expect(editor).toContainText(fixture.html.split("\n")[1] ?? "");
  expect(
    occurrences((await flowEditorSnapshot(editor)).doc).some(
      (one) => one.value === fixture.html && one.only
    )
  ).toBe(true);
}

for (const history of ["local", "shared"] as const)
  for (const fixture of flowFixtures)
    for (const cycle of nativeCycles(fixture)) {
      // SLOW(>=2s): two real clients, native IME across the selected peer timing, native history and actual stored room rendering.
      test(`native composition before a flow HTML block keeps it a block: ${history}-${fixture.key}-${cycle.ending}-${cycle.peerTiming}`, async ({
        browser,
      }, info) => {
        test.setTimeout(60_000);
        await createProject({ key: "FLOW", name: "Flow inputs" });
        const name = `${history}-${fixture.key}-${cycle.ending}-${cycle.peerTiming}`;
        const run = await openDocument(browser, name, info, history);
        let peer: Peer | undefined;
        try {
          await produceNativeHistoryState(run.page, run.editor, fixture);
          peer = await openPeer(browser, run.path);
          await expect(peer.editor).toContainText(fixture.html.split("\n")[1] ?? "");
          await nativeCycle(
            run.page,
            run.editor,
            fixture,
            run.artifact,
            cycle,
            run.evidence,
            true,
            { page: peer.page, editor: peer.editor }
          );
          await assertWriters(run.editor, fixture, run.evidence, "after native history");
          await run.page.clock.runFor(SAVE_WAIT);
          const stored = await storedDocument(
            run.page,
            run.artifact,
            run.evidence,
            "stored native composition"
          );
          const state = await flowEditorSnapshot(run.editor);
          const read = bothWriters({ ...state, markdown: stored.markdown });
          const original = occurrences(state.doc).find((one) => one.value === fixture.html);
          expect(
            occurrences(read.liveReading).find((one) => one.value === fixture.html)?.depth
          ).toBe(original?.depth);
          run.evidence.add("native events", { events: await editorEvents(run.page) });
        } finally {
          await run.evidence.finish();
          await peer?.context.close();
          await run.context.close();
        }
      });
    }

for (const history of ["local", "shared"] as const) {
  // SLOW(>=2s): two real clients, a native IME start, three native Backspaces, the settled update, two stored room reads, native history and a later peer write.
  test(`native marked keyboard deletion to empty leaves no owned preparation: ${history}`, async ({
    browser,
  }, info) => {
    test.setTimeout(60_000);
    await createProject({ key: "FLOW", name: "Flow inputs" });
    const fixture = flowFixtures[1];
    const run = await openDocument(browser, `${history}-six-keyboard-deletion`, info, history);
    let peer: Peer | undefined;
    try {
      await produceNativeHistoryState(run.page, run.editor, fixture);
      peer = await openPeer(browser, run.path);
      await expect(peer.editor).toContainText(fixture.html.split("\n")[1] ?? "");
      await nativeDeleteToEmptyScenario(
        run.page,
        run.editor,
        fixture,
        run.artifact,
        run.evidence,
        true,
        { page: peer.page, editor: peer.editor }
      );
    } finally {
      await run.evidence.finish();
      await peer?.context.close();
      await run.context.close();
    }
  });
}

// SLOW(>=2s): Chromium-native keyboard, clipboard and pointer transfer each pass through a live document room.
test("native keyboard clipboard and pointer words keep both paragraphs before flow HTML", async ({
  browser,
}, info) => {
  test.setTimeout(120_000);
  await createProject({ key: "FLOW", name: "Flow inputs" });
  for (const fixture of flowFixtures)
    for (const input of [
      "keyboard",
      "clipboard-text",
      "clipboard-html",
      "pointer-text",
      "pointer-html",
    ] as const) {
      const run = await openDocument(browser, `${fixture.key}-${input}`, info);
      const droppedInput =
        input === "pointer-text" ? "text" : input === "pointer-html" ? "html" : undefined;
      let dropped: FlowSnapshot | undefined;
      try {
        await loadFixture(run.page, run.editor, fixture);
        await closeUndoCapture(run.page);
        const originalState = await flowEditorSnapshot(run.editor);
        expectDropRestoration(originalState, fixture, run.evidence, `${input}: loaded`);
        const original = occurrences(originalState.doc).find((one) => one.value === fixture.html);
        const originalParagraph = htmlParagraph(originalState.doc, original);
        await selectHTML(run.editor, fixture.html);
        if (input === "keyboard") {
          await run.page.keyboard.press("ControlOrMeta+b");
          await run.page.keyboard.type("Zed");
          await assertWriters(run.editor, fixture, run.evidence, "native keyboard", "Zed");
          expect(JSON.stringify((await flowEditorSnapshot(run.editor)).doc)).toContain(
            '"type":"strong"'
          );
        } else {
          if (input.startsWith("clipboard"))
            await nativePaste(
              run.page,
              run.editor,
              sources.words,
              input.endsWith("html") ? sources.wordsHTML : undefined
            );
          else
            await nativeDrop(
              run.page,
              run.editor,
              sources.words,
              input.endsWith("html") ? sources.wordsHTML : undefined
            );
          if (droppedInput !== undefined)
            dropped = await expectOriginalDrop(
              run.editor,
              fixture,
              run.evidence,
              originalState,
              input,
              droppedInput,
              "drop"
            );
          else
            await assertWriters(
              run.editor,
              fixture,
              run.evidence,
              input,
              input === "pointer-text" ? "*Second words*" : "Second words"
            );
          const state = await flowEditorSnapshot(run.editor);
          if (input !== "pointer-text") {
            expect(JSON.stringify(state.doc)).toContain('"type":"strong"');
            expect(JSON.stringify(state.doc)).toContain('"type":"emphasis"');
          }
          expect(JSON.stringify(state.doc)).toContain("First words");
          expect(occurrences(state.doc).find((one) => one.value === fixture.html)?.holder).toEqual(
            original?.holder
          );
        }
        const afterInput = await flowEditorSnapshot(run.editor);
        expect(
          htmlParagraph(
            afterInput.doc,
            occurrences(afterInput.doc).find((one) => one.value === fixture.html)
          ),
          "native input preserves the whole original HTML paragraph and its block id"
        ).toEqual(originalParagraph);
        const events = (await editorEvents(run.page)) as { kind: string; trusted?: boolean }[];
        if (input !== "keyboard")
          expect(
            events.some(
              (event) =>
                event.kind === (input.startsWith("pointer") ? "drop" : "paste") && event.trusted
            )
          ).toBe(true);
        await run.page.keyboard.press("ControlOrMeta+z");
        const undone = await run.evidence.capture(run.editor, "Undo native words");
        expect(
          undone.doc,
          "native Undo restores the complete pre-input document, ids included"
        ).toEqual(originalState.doc);
        expectDropRestoration(undone, fixture, run.evidence, "Undo native words");
        await run.page.keyboard.press("ControlOrMeta+Shift+z");
        if (droppedInput !== undefined) {
          const redone = await expectOriginalDrop(
            run.editor,
            fixture,
            run.evidence,
            originalState,
            "Redo native words",
            droppedInput,
            "redo"
          );
          expect(
            redone.doc,
            "native Redo restores the complete post-drop document, ids included"
          ).toEqual(dropped?.doc);
        } else await assertWriters(run.editor, fixture, run.evidence, "Redo native words");
      } finally {
        await run.evidence.finish();
        await run.context.close();
      }
    }
});

// SLOW(>=2s): the page clock holds the actual paste/key save until both writers have been inspected, followed by a real save and reload.
test("priority save keeps words before pasted flow HTML", async ({ page }, info) => {
  const made = await createPriority({ owner: "alice", title: "Flow priority save" });
  const evidence = new FlowEvidence(page, info, "priority-save");
  const fixture = flowFixtures[0];
  await preparePage(page);
  await page.clock.install();
  try {
    await page.goto(`/priorities/${made.id}`);
    const editor = page.getByRole("textbox", { name: "Description", exact: true });
    await heldEditor(editor);
    await pauseClock(page);
    await observeEditor(editor);
    await loadFixture(page, editor, fixture);
    await selectHTML(editor, fixture.html);
    await page.keyboard.press("Enter");
    await page.keyboard.type("Zed");
    await assertWriters(editor, fixture, evidence, "before real priority save", "Zed");
    const stored = async () =>
      (await listPriorities({}, { headers: { "Dispatch-Trees": "1" } })).priorities?.find(
        (one) => one.id === made.id
      );
    expect((await stored())?.description).toBe("");
    await page.clock.runFor(SAVE_WAIT);
    await expect.poll(async () => (await stored())?.description).toContain("Zed");
    const saved = await stored();
    evidence.add("listPriorities independent GET", { saved });
    const state = await flowEditorSnapshot(editor);
    const read = bothWriters({ ...state, markdown: saved?.description ?? "" });
    expect(
      occurrences(read.liveReading).filter((one) => one.only && one.value === fixture.html)
    ).toHaveLength(1);
    expect(occurrences(read.liveReading)[0]?.depth).toBe(2);
    expect(saved?.description).not.toContain("Zed<pre>");
    await page.reload();
    await page.clock.resume();
    await heldEditor(editor);
    await expect(editor).toContainText("Zed");
    await expect(editor).toContainText("<pre>");
    await expect(editor).toContainText("code");
    await expect(editor).toContainText("z");
    await expect(editor).toContainText("a");
    expect(saved?.description_tree_exact).toBe(false);
    await expect(page.getByText(UNREADABLE, { exact: false })).toBeVisible();
    await expect(editor).toHaveAttribute("aria-readonly", "true");
    expect((await accessChrome(editor)).readOnly).toBe("true");
    evidence.add("reload access and refusal", {
      chrome: await accessChrome(editor),
      events: await editorEvents(page),
    });
  } finally {
    await evidence.finish();
  }
});

for (const scenario of saveScenarios) {
  // SLOW(>=2s): real priority saves and peer arrivals are ordered around a native composition that remains active beyond the save timer.
  test(`priority compositions survive saves and inexact answers: ${scenario.name}`, async ({
    page,
  }, info) => {
    test.setTimeout(90_000);
    const evidence = new FlowEvidence(page, info, scenario.name);
    try {
      await priorityScenario(page, scenario, evidence, true);
    } finally {
      await evidence.finish();
    }
  });
}

// SLOW(>=2s): a room's actual stored rendering and version, strict refusal, fresh-page reopen and two further real saves per fixture.
test("document save keeps words before flow HTML through Yjs and reopen", async ({
  browser,
}, info) => {
  test.setTimeout(120_000);
  await createProject({ key: "FLOW", name: "Flow documents" });
  for (const fixture of flowFixtures.filter((one) =>
    ["reported", "six", "last"].includes(one.key)
  )) {
    const run = await openDocument(browser, `document-${fixture.key}`, info);
    let reopened: Peer | undefined;
    try {
      await loadFixture(run.page, run.editor, fixture);
      const intact = await storedDocument(
        run.page,
        run.artifact,
        run.evidence,
        "intact base service text"
      );
      await strictVersionRead(
        run.page,
        run.artifact,
        intact.version ?? 0,
        run.evidence,
        "intact block strict read"
      );
      await selectHTML(run.editor, fixture.html);
      if (fixture.key === "reported") await run.page.keyboard.press("Enter");
      await run.page.keyboard.type("Zed");
      await assertWriters(
        run.editor,
        fixture,
        run.evidence,
        "actual ordinary blocks before save",
        "Zed"
      );
      const saved = await storedDocument(
        run.page,
        run.artifact,
        run.evidence,
        "service words and HTML offsets",
        "Zed"
      );
      const actual = await flowEditorSnapshot(run.editor);
      const parsed = bothWriters({ ...actual, markdown: saved.markdown });
      expect(
        occurrences(parsed.liveReading).filter(
          (one) => one.value === fixture.html && one.only && one.depth === fixture.depth
        )
      ).toHaveLength(1);
      const wordsBlock = saved.blocks?.find(
        (block) =>
          saved.markdown.slice(block.from, block.to).includes("Zed") &&
          !saved.markdown.slice(block.from, block.to).includes("<")
      );
      const htmlBlock = saved.blocks?.find(
        (block) =>
          saved.markdown.slice(block.from, block.to).includes(fixture.html.split("\n")[0] ?? "") &&
          !saved.markdown.slice(block.from, block.to).includes("Zed")
      );
      expect(wordsBlock).toBeDefined();
      expect(htmlBlock).toBeDefined();
      expect(wordsBlock?.id).not.toBe(htmlBlock?.id);
      expect(wordsBlock?.to).toBeLessThanOrEqual(htmlBlock?.from ?? -1);
      await strictVersionRead(
        run.page,
        run.artifact,
        saved.version ?? 0,
        run.evidence,
        "repaired block strict read"
      );
      reopened = await openPeer(browser, run.path);
      const editor = reopened.editor;
      await expect(editor).toContainText("Zed");
      expect(
        occurrences((await flowEditorSnapshot(editor)).doc).some(
          (one) => one.only && one.value === fixture.html && one.depth === fixture.depth
        )
      ).toBe(true);
      await placeCaretIn(editor, "after", "Zed");
      await reopened.page.keyboard.type(" again");
      await storedDocument(
        reopened.page,
        run.artifact,
        run.evidence,
        "fresh-page second save",
        "Zed again"
      );
      await selectTextIn(reopened.page, editor, "Zed again");
      await reopened.page.keyboard.press("Backspace");
      const empty = await storedDocument(
        reopened.page,
        run.artifact,
        run.evidence,
        "fresh-page words deleted",
        undefined,
        "Zed"
      );
      const afterDeletion = bothWriters({
        ...(await flowEditorSnapshot(editor)),
        markdown: empty.markdown,
      });
      expect(
        occurrences(afterDeletion.liveReading).some(
          (one) => one.only && one.value === fixture.html && one.depth === fixture.depth
        )
      ).toBe(true);
    } finally {
      await run.evidence.finish();
      await reopened?.context.close();
      await run.context.close();
    }
  }
});

const reportedCases = [
  {
    id: 296349,
    key: "Enter",
    scope: "caret",
    place: "3:line-end",
    sequence: [666, 667, 668],
    depth: 2,
  },
  {
    id: 296356,
    key: "Enter",
    scope: "mid-line",
    place: "3:line-start",
    sequence: [687, 688, 689],
    depth: 2,
  },
  {
    id: 296357,
    key: "Enter",
    scope: "mid-line",
    place: "3:in-marker",
    sequence: [690, 691, 692],
    depth: 2,
  },
  {
    id: 296377,
    key: "Shift+Tab",
    scope: "caret",
    place: "3:line-start",
    sequence: [720, 721, 722],
    depth: 1,
  },
  {
    id: 296378,
    key: "Shift+Tab",
    scope: "caret",
    place: "3:in-marker",
    sequence: [723, 724, 725],
    depth: 1,
  },
  {
    id: 296379,
    key: "Shift+Tab",
    scope: "caret",
    place: "3:words-start",
    sequence: [726, 727, 728],
    depth: 1,
  },
] as const;
const recordedAdapters = ["keys", "insert-text", "paste", "drop", "composition"] as const;
for (const reported of reportedCases)
  for (const adapter of recordedAdapters) {
    // SLOW(>=2s): one original pre-key source, its real editor key and the labelled recorded adapter, then both real writers and history.
    test(`reported flow-prefix transitions keep the block in both writers: ${reported.id} ${adapter}`, async ({
      browser,
    }, info) => {
      await createProject({ key: "FLOW", name: "Flow reported" });
      const run = await openDocument(browser, `reported-${reported.id}-${adapter}`, info);
      try {
        const fixture = { ...flowFixtures[0], depth: reported.depth };
        const assertReportedWriters = async (when: string, words?: string) => {
          if (reported.key !== "Shift+Tab")
            return assertWriters(run.editor, fixture, run.evidence, when, words);
          const state = await run.evidence.capture(run.editor, when);
          const written = bothWriters(state);
          run.evidence.add(`${when}:writers`, written);
          expectFlow(state.doc, fixture, words);
          expectFlow(written.liveReading, fixture, words);
          expectFlow(written.headlessReading, fixture, words);
          const outerItem = state.doc.content?.[0]?.content?.[1];
          if (outerItem?.type !== "list_item")
            throw new Error("the reported outer item is absent at $.content[0].content[1]");
          expect(outerItem.attrs?.spread, "the live outer item remains spread").toBe(true);
          const expected = {
            ...state.doc,
            content: state.doc.content?.map((list, listIndex) =>
              listIndex !== 0
                ? list
                : {
                    ...list,
                    content: list.content?.map((item, itemIndex) =>
                      itemIndex !== 1 ? item : { ...item, attrs: { ...item.attrs, spread: false } }
                    ),
                  }
            ),
          };
          const [liveExpected, liveRead] = engineReadBack(expected, state.markdown);
          const [headlessExpected, headlessRead] = engineReadBack(expected, written.headless);
          run.evidence.add(`${when}:canonical comparison`, {
            liveExpected,
            liveRead,
            headlessExpected,
            headlessRead,
          });
          expect(liveRead, "the complete reported Shift-Tab live-writer comparison").toEqual(
            liveExpected
          );
          expect(
            headlessRead,
            "the complete reported Shift-Tab headless-writer comparison"
          ).toEqual(headlessExpected);
        };
        await loadFixture(run.page, run.editor, flowFixtures[0]);
        await selectHTML(run.editor, fixture.html);
        run.evidence.add("original pre-key case", {
          ...reported,
          adapter,
          caret: (await flowEditorSnapshot(run.editor)).from,
        });
        await run.page.keyboard.press(reported.key);
        const afterKey = await flowEditorSnapshot(run.editor);
        run.evidence.add("state after the reported key, before Zed", afterKey);
        const html = occurrences(afterKey.doc).find((one) => one.value === fixture.html);
        expect(html?.only).toBe(true);
        expect(html?.depth).toBe(reported.depth);
        if (adapter === "keys") await run.page.keyboard.type("Zed");
        else if (adapter === "insert-text" || adapter === "composition")
          await run.editor.evaluate((root) => {
            const handle = window.__dispatchEditorHandles?.get(root);
            if (!handle) throw new Error("missing recorded-adapter editor");
            const { view } = handle;
            const { from, to } = view.state.selection;
            let handled = false;
            view.someProp("handleTextInput", (input) => {
              if (input(view, from, to, "Zed", () => view.state.tr.insertText("Zed", from, to))) {
                handled = true;
                return true;
              }
              return false;
            });
            if (!handled) view.dispatch(view.state.tr.insertText("Zed"));
          });
        else
          await run.editor.evaluate((root) => {
            const data = new DataTransfer();
            data.setData("text/plain", "Zed");
            root.dispatchEvent(
              new ClipboardEvent("paste", { bubbles: true, cancelable: true, clipboardData: data })
            );
          });
        run.evidence.add("recorded adapter identity", {
          adapter,
          mechanism:
            adapter === "keys"
              ? "character-by-character trusted keys"
              : adapter === "insert-text" || adapter === "composition"
                ? "shared handleTextInput adapter, not native composition"
                : "shared clipboard adapter, not native pointer drop",
        });
        await assertReportedWriters("reported after Zed", "Zed");
        await run.page.keyboard.press("ControlOrMeta+z");
        await assertReportedWriters("reported Undo");
        await run.page.keyboard.press("ControlOrMeta+Shift+z");
        await assertReportedWriters("reported Redo", "Zed");
      } finally {
        await run.evidence.finish();
        await run.context.close();
      }
    });
  }

interface ClosingOnlyState {
  holder: DocumentJSON;
  selection: { type: string; anchor: number; head: number };
  parentOffset: number;
  rawStoredMarks: unknown;
  effectiveMarks: unknown;
  browserSelection: {
    anchorNodeType: number | null;
    anchorText: string | null;
    anchorOffset: number | null;
  };
}
interface ClosingOnlyOnMain {
  sourcePath: number[];
  livePath: number[];
  beforeInput: ClosingOnlyState;
  afterInput: ClosingOnlyState;
}
/** Native typing before this excluded closing-only occurrence lands in the preceding paragraph,
 *  so compare main's complete item, caret and marks without changing its flow classification.
 *  Only regenerated block IDs are omitted; the authored blank shifts the source path by one. */
const closingOnlyOnMain: ClosingOnlyOnMain = JSON.parse(
  readFileSync(
    new URL("./fixtures/html-flow-kind-holder-matrix-closing-only-on-main.json", import.meta.url),
    "utf8"
  )
);

async function closingOnlyState(editor: Locator, state: FlowSnapshot): Promise<ClosingOnlyState> {
  const caret = await editor.evaluate((root) => {
    const handle = window.__dispatchEditorHandles?.get(root);
    if (!handle) throw new Error("the real editor has no test handle");
    const { selection } = handle.view.state;
    const domSelection = window.getSelection();
    const anchor = domSelection?.anchorNode ?? null;
    return {
      selection: selection.toJSON(),
      parentOffset: selection.$from.parentOffset,
      browserSelection: {
        anchorNodeType: anchor?.nodeType ?? null,
        anchorText: anchor?.textContent ?? null,
        anchorOffset: domSelection?.anchorOffset ?? null,
      },
    };
  });
  let holder = state.doc;
  for (const index of closingOnlyOnMain.livePath.slice(0, -2)) {
    const child = holder.content?.[index];
    if (!child) throw new Error("the closing-only occurrence lost its semantic holder");
    holder = child;
  }
  return {
    holder: withoutBlockIds(holder),
    selection: caret.selection,
    parentOffset: caret.parentOffset,
    rawStoredMarks: state.marks,
    effectiveMarks: state.effectiveMarks,
    browserSelection: caret.browserSelection,
  };
}

// SLOW(>=2s): equal-valued holders, an authored blank and remote replacements are edited and restored through the live room.
test("flow history correspondence keeps inline controls inline and repairs restored blocks", async ({
  browser,
}, info) => {
  test.setTimeout(120_000);
  // These four paragraph-child source occurrences stay inline despite their atom-only drawing.
  const inlineTaskMatrixPaths: Record<string, true> = {
    "9.1.0.0": true,
    "9.2.0.0": true,
    "9.3.0.0": true,
    "9.4.0.0": true,
  };
  await createProject({ key: "FLOW", name: "Flow history" });
  for (const input of [
    sources.holders,
    sources.inline,
    sources.inlineReaders,
    sources.nonOpening,
    sources.kinds,
    sources.matrix,
    sources.tasks,
    sources.single,
    singleLine,
    hardBreak,
    lazyLines,
  ]) {
    const run = await openDocument(browser, `controls-${Math.abs(input.length)}`, info);
    let peer: Peer | undefined;
    try {
      await nativePaste(run.page, run.editor, input);
      const baseline = await run.evidence.capture(run.editor, "control loaded");
      const all = occurrences(baseline.doc);
      expect(all.length).toBeGreaterThan(0);
      if (input === sources.matrix)
        expect(
          all.map((one) => one.path.join(".")),
          "the matrix still holds the closing-only source occurrence"
        ).toContain(closingOnlyOnMain.sourcePath.join("."));
      await run.editor.evaluate((root) => {
        const handle = window.__dispatchEditorHandles?.get(root);
        if (!handle) throw new Error("missing authored-blank editor");
        const empty = handle.view.state.schema.nodes.paragraph?.createAndFill({
          blockId: crypto.randomUUID(),
        });
        if (!empty) throw new Error("ordinary paragraph cannot be made");
        handle.view.dispatch(handle.view.state.tr.insert(0, empty));
      });
      const authored = await flowEditorSnapshot(run.editor);
      expect(authored.doc.content?.[0]?.type).toBe("paragraph");
      expect(authored.doc.content?.[0]?.content?.length ?? 0).toBe(0);
      const pure = bothWriters(authored);
      expect(withoutBlockIds((await flowEditorSnapshot(run.editor)).doc)).toEqual(
        withoutBlockIds(authored.doc)
      );
      run.evidence.add("authored omitted blank and writer bytes", { authored, pure });
      await closeUndoCapture(run.page);
      const other = await openPeer(browser, run.path);
      peer = other;
      await expect
        .poll(async () => (await flowEditorSnapshot(other.editor)).markdown, {
          message: "the second client never loaded the authored document",
        })
        .toBe(authored.markdown);
      await other.editor.evaluate((root) => {
        const handle = window.__dispatchEditorHandles?.get(root);
        if (!handle) throw new Error("the unrelated peer editor disappeared");
        const { view } = handle;
        const paragraph = view.state.schema.nodes.paragraph?.create(
          { blockId: crypto.randomUUID() },
          view.state.schema.text("peer")
        );
        if (!paragraph) throw new Error("the peer cannot create an ordinary words paragraph");
        view.dispatch(view.state.tr.insert(view.state.doc.content.size, paragraph));
      });
      await expect
        .poll(async () => (await flowEditorSnapshot(run.editor)).doc.content?.length, {
          message: "the second client's new root paragraph never reached this editor",
        })
        .toBe((authored.doc.content?.length ?? 0) + 1);
      // The peer append arrives as one Yjs update, already observed in the root-child count.
      const withPeer = await flowEditorSnapshot(run.editor);
      expect(
        withPeer.doc.content?.slice(0, -1),
        "the peer's new root paragraph leaves the authored blank and every HTML paragraph as it was"
      ).toEqual(authored.doc.content);
      expect(withPeer.doc.content?.at(-1)?.content?.map((part) => part.text)).toEqual(["peer"]);
      for (const [index, occurrence] of all.entries()) {
        const sameValueIndex = all
          .slice(0, index)
          .filter((one) => one.value === occurrence.value).length;
        await selectHTML(run.editor, occurrence.value, sameValueIndex);
        const closingOnly =
          input === sources.matrix &&
          occurrence.path.join(".") === closingOnlyOnMain.sourcePath.join(".");
        if (closingOnly) {
          const selected = await flowEditorSnapshot(run.editor);
          const html = occurrences(selected.doc).filter((one) => one.value === occurrence.value);
          expect(
            html[sameValueIndex]?.path,
            "selectHTML takes the closing-only occurrence below the authored blank"
          ).toEqual(closingOnlyOnMain.livePath);
          expect(
            await closingOnlyState(run.editor, selected),
            "before Zed: main's item, caret and marks"
          ).toEqual(closingOnlyOnMain.beforeInput);
        }
        await run.page.keyboard.type("Zed");
        const edited = await flowEditorSnapshot(run.editor);
        const now = occurrences(edited.doc).filter((one) => one.value === occurrence.value)[
          sameValueIndex
        ];
        const flowValues: Record<string, true> = {
          "<pre>\ncode\n</pre>": true,
          "<script>\nscript words\n</script>": true,
          "<!--\ncomment words\n-->": true,
          "<?flow\nprocessing words\n?>": true,
          "<!DOCTYPE\nhtml>": true,
          "<![CDATA[\ncdata words\n]]>": true,
          "<!--\nequal value\n-->": true,
          "<!--\ncomment\n-->": true,
          "<?flow\nprocessing\n?>": true,
          "<![CDATA[\ncdata\n]]>": true,
          "<div>\nsix\n</div>": true,
          "<custom>\nseven\n</custom>": true,
        };
        const sourceInlineControl =
          input === sources.matrix && inlineTaskMatrixPaths[occurrence.path.join(".")] === true;
        const expectedFlow =
          occurrence.only &&
          flowValues[occurrence.value] === true &&
          !sourceInlineControl &&
          !occurrence.holder.some((holder) => /^(heading|table_cell|table_header):/.test(holder));
        if (closingOnly) {
          expect(now?.path, "Zed leaves the closing-only atom in place").toEqual(
            closingOnlyOnMain.livePath
          );
          expect(
            await closingOnlyState(run.editor, edited),
            "after Zed: main's item, caret and marks"
          ).toEqual(closingOnlyOnMain.afterInput);
          expect(
            JSON.stringify(edited.doc).match(/Zed/g)?.length,
            "the document holds Zed only in the target item"
          ).toBe(1);
        } else {
          expect(now?.only).toBe(expectedFlow);
        }
        await run.page.keyboard.press("ControlOrMeta+z");
        await run.page.keyboard.press("ControlOrMeta+Shift+z");
        await run.page.keyboard.press("ControlOrMeta+z");
      }
      expect((await flowEditorSnapshot(run.editor)).doc.content?.[0]?.type).toBe("paragraph");
      expect((await flowEditorSnapshot(run.editor)).doc.content?.[0]?.content?.length ?? 0).toBe(0);
    } finally {
      await run.evidence.finish();
      await peer?.context.close();
      await run.context.close();
    }
  }
});

// SLOW(>=2s): native joins and an actual mouse drag are undone before typing at the restored flow boundary.
test("native joins and atom drag preserve the immutable-main interaction surface", async ({
  browser,
}, info) => {
  await createProject({ key: "FLOW", name: "Flow parity" });
  const run = await openDocument(browser, "native-join-atom-drag", info);
  try {
    await interactionScenario(run.page, run.editor, run.evidence, true);
  } finally {
    await run.evidence.finish();
    await run.context.close();
  }
});

for (const history of ["local", "shared"] as const) {
  // SLOW(>=2s): F/E/G, an undone H, actual reconfiguration and peer Yjs identity remain live around native cancellation.
  test(`native ${history} history keeps an earlier spread edit and a new peer dependency`, async ({
    browser,
  }, info) => {
    test.setTimeout(90_000);
    await createProject({ key: "FLOW", name: "Flow dependency history" });
    const run = await openDocument(browser, `native-dependent-history-${history}`, info, history);
    let peer: Peer | undefined;
    try {
      peer = await openPeer(browser, run.path);
      await dependencyHistoryScenario(
        run.page,
        run.editor,
        peer.page,
        peer.editor,
        run.evidence,
        true
      );
    } finally {
      await run.evidence.finish();
      await peer?.context.close();
      await run.context.close();
    }
  });
}

for (const source of ["single", "inlineReaders", "unknownHTML", "whitespaceHTML"] as const) {
  // SLOW(>=2s): file-backed controls use the native clipboard, actual strict HTTP reader and native edits before the main-control comparison.
  test(`HTML flow no-regression reader and writer controls: ${source}`, async ({
    browser,
  }, info) => {
    await createProject({ key: "FLOW", name: "Flow controls" });
    const run = await openDocument(browser, `baseline-${source}`, info);
    try {
      await baselineControlScenario(run.page, run.editor, source, run.evidence);
    } finally {
      await run.evidence.finish();
      await run.context.close();
    }
  });
}

for (const history of ["local", "shared"] as const) {
  // SLOW(>=2s): a settled real document receives controlled empty DOM events through production handlers, then both writers and its durable state are read.
  test(`supplementary controlled empty composition activity makes no repair edit: ${history}`, async ({
    browser,
  }, info) => {
    await createProject({ key: "FLOW", name: "Flow controlled empty activity" });
    const run = await openDocument(browser, `controlled-empty-${history}`, info, history);
    try {
      await controlledEmptyCompositionScenario(run.page, run.editor, run.artifact, run.evidence);
    } finally {
      await run.evidence.finish();
      await run.context.close();
    }
  });
}

// SLOW(>=2s): deleting both sides of known inline HTML and receiving a peer replacement must not promote the restored atom.
test("known inline multiline HTML stays inline after its prefix is deleted", async ({
  browser,
}, info) => {
  await createProject({ key: "FLOW", name: "Flow inline locality" });
  const run = await openDocument(browser, "inline-prefix-deletion", info);
  let peer: Peer | undefined;
  try {
    await nativePaste(run.page, run.editor, sources.inline);
    const value = "<!--\ninline value\n-->";
    expect(
      occurrences((await flowEditorSnapshot(run.editor)).doc).find((one) => one.value === value)
        ?.only
    ).toBe(false);
    await selectTextIn(run.page, run.editor, "Inline prefix ");
    await run.page.keyboard.press("Backspace");
    await selectTextIn(run.page, run.editor, " suffix");
    await run.page.keyboard.press("Backspace");
    peer = await openPeer(browser, run.path);
    await placeCaretIn(peer.editor, "after", "After inline.");
    await peer.page.keyboard.type(" peer");
    await expect(run.editor).toContainText("peer");
    await closeUndoCapture(run.page);
    await selectHTML(run.editor, value);
    await run.page.keyboard.press("ControlOrMeta+b");
    await run.page.keyboard.type("Zed");
    expect(
      occurrences((await flowEditorSnapshot(run.editor)).doc).find((one) => one.value === value)
        ?.only
    ).toBe(false);
    await run.page.keyboard.press("ControlOrMeta+z");
    await run.page.keyboard.press("ControlOrMeta+Shift+z");
    expect(
      occurrences((await flowEditorSnapshot(run.editor)).doc).find((one) => one.value === value)
        ?.only
    ).toBe(false);
  } finally {
    await run.evidence.finish();
    await peer?.context.close();
    await run.context.close();
  }
});

// SLOW(>=2s): the existing accepted single-line corpus control is stored, identified, HTTP-edited and independently read through its strict version route.
test("an accepted inline HTML control keeps HTTP edit block identification", async ({
  page,
}, info) => {
  await createProject({ key: "FLOW", name: "Flow accepted reader" });
  const issue = await createIssue({
    project: "FLOW",
    title: "Accepted inline reader witness",
    spec: singleLine,
  });
  const id = issue.primary_artifact_id;
  const before = await getArtifactText(id);
  const paragraph = await blockId(id, before.markdown.trim());
  await editArtifact(id, {
    ops: [{ find: "More details", op: "replace", with: "More kept details" }],
  });
  const saved = await getArtifactText(id);
  expect(saved.markdown).toBe(before.markdown.replace("More details", "More kept details"));
  expect(await blockId(id, saved.markdown.trim())).toBe(paragraph);
  const evidence = new FlowEvidence(page, info, "accepted-inline-http-edit");
  try {
    await preparePage(page);
    await page.goto(`/issues/${issue.key}/spec`);
    await heldEditor(documentEditor(page));
    await expect(documentEditor(page)).toContainText("More kept details");
    const response = await page.request.get(
      `/api/v1/artifacts/${id}/versions/${saved.version}?blocks=true`
    );
    evidence.add("accepted strict HTTP edit witness", {
      caller: "VersionBlocks after HTTP edit",
      policy: "strict",
      status: response.status(),
      body: await response.json(),
      block: paragraph,
    });
    expect(response.status()).toBe(200);
  } finally {
    await evidence.finish();
  }
});

// SLOW(>=2s): actual system copy/cut is pasted repeatedly into fresh editors, with fresh native paste events and independent roles for equal values.
test("native copy cut and repeated fresh clipboard paste preserve occurrence roles", async ({
  browser,
}, info) => {
  test.setTimeout(120_000);
  await createProject({ key: "FLOW", name: "Flow clipboard correspondence" });
  const source = await openDocument(browser, "native-copy-source", info);
  try {
    await nativePaste(source.page, source.editor, sources.holders);
    await closeUndoCapture(source.page);
    const original = await flowEditorSnapshot(source.editor);
    const expected = occurrences(original.doc);
    expect(expected.filter((one) => one.only)).toHaveLength(4);
    expect(expected.filter((one) => !one.only)).toHaveLength(4);
    await source.editor.focus();
    await source.page.keyboard.press("ControlOrMeta+a");
    await source.page.keyboard.press("ControlOrMeta+c");
    for (const attempt of [1, 2, 3, 4]) {
      if (attempt === 4) {
        await source.editor.focus();
        await source.page.keyboard.press("ControlOrMeta+a");
        await source.page.keyboard.press("ControlOrMeta+x");
        await expect(source.editor).toHaveText("");
      }
      const target = await openDocument(
        browser,
        `native-copy-target-${attempt}`,
        info,
        "local",
        true
      );
      try {
        await target.editor.focus();
        await target.page.keyboard.press("ControlOrMeta+v");
        await expect(target.editor).toContainText("equal value");
        await closeUndoCapture(target.page);
        const pasted = await flowEditorSnapshot(target.editor);
        const actual = occurrences(pasted.doc);
        expect(
          actual.map((one) => ({ value: one.value, only: one.only, depth: one.depth }))
        ).toEqual(expected.map((one) => ({ value: one.value, only: one.only, depth: one.depth })));
        for (const [index, occurrence] of expected.entries()) {
          await selectHTML(target.editor, occurrence.value, index);
          await target.page.keyboard.type("Zed");
          expect(occurrences((await flowEditorSnapshot(target.editor)).doc)[index]?.only).toBe(
            occurrence.only
          );
          await target.page.keyboard.press("ControlOrMeta+z");
        }
        const events = (await editorEvents(target.page)) as { kind: string; trusted?: boolean }[];
        expect(events.some((event) => event.kind === "paste" && event.trusted)).toBe(true);
        target.evidence.add("fresh native paste occurrence roles", {
          attempt,
          expected,
          actual,
          events,
        });
      } finally {
        await target.evidence.finish();
        await target.context.close();
      }
    }
    await source.editor.focus();
    await source.page.keyboard.press("ControlOrMeta+z");
    await selectHTML(source.editor, "<!--\nequal value\n-->");
    await source.page.keyboard.type("Zed");
    expect(occurrences((await flowEditorSnapshot(source.editor)).doc)[0]?.only).toBe(true);
  } finally {
    await source.evidence.finish();
    await source.context.close();
  }
});

// SLOW(>=2s): two real signed-in tabs prove actual server session loss and authenticated-subtree unmount during active priority composition; not relabelled as mounted revocation.
test("other-tab sign-out during active priority composition unmounts the page under main's session policy", async ({
  browser,
}, info) => {
  const priority = await createPriority({
    owner: "alice",
    title: "Session loss during composition",
  });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const otherTab = await context.newPage();
  const evidence = new FlowEvidence(page, info, "priority-other-tab-signout");
  otherTab.on("dialog", async (dialog) => {
    evidence.add("actual sign-out confirmation", { message: dialog.message() });
    await dialog.accept();
  });
  try {
    await preparePage(page);
    await page.clock.install();
    await page.goto(`/priorities/${priority.id}`);
    const editor = page.getByRole("textbox", { name: "Description", exact: true });
    await heldEditor(editor);
    await pauseClock(page);
    await observeEditor(editor);
    await sinkFollowingItem(page, editor, flowFixtures[1]);
    await selectHTML(editor, flowFixtures[1].html);
    const cdp = await compose(page, "Composed");
    try {
      await expect.poll(async () => (await flowEditorSnapshot(editor)).composing).toBe(true);
      // The page clock is the context's, and the other tab loads under it: held, it would answer
      // the tab's first read and draw no shell, so time runs again before that tab opens.
      await page.clock.resume();
      await otherTab.goto("/priorities");
      await otherTab.getByRole("button", { name: "Sign out" }).click();
      await expect(otherTab.getByRole("link", { name: /Sign in/ })).toBeVisible();
      await expect(page.getByRole("link", { name: /Sign in/ })).toBeVisible();
      await expect(editor).toHaveCount(0);
      const stored = (await listPriorities({}, { login: "bob" })).priorities?.find(
        (one) => one.id === priority.id
      );
      evidence.add("actual other-tab sign-out unmount and discard truth", {
        stored,
        events: await editorEvents(page),
      });
    } finally {
      await cdp.detach();
    }
  } finally {
    await evidence.finish();
    await context.close();
  }
});

// SLOW(>=2s): supplemental browser-only PriorityDescription public canWrite true->false host built once per run; supplements c-save and does not claim backend revocation.
test("supplemental component host settles native priority composition when public canWrite turns false", async ({
  browser,
}, info) => {
  test.setTimeout(600_000);
  const bundle = buildHtmlFlowHost(info, "supplemental-repair-host");
  for (const scenario of permissionScenarios) {
    await test.step(scenario.name, async () => {
      // Each scenario holds its page's clock, which is its context's, so each has a context.
      const context = await asUser(browser, "alice");
      const page = await context.newPage();
      const evidence = new FlowEvidence(page, info, `supplemental-${scenario.name}`);
      try {
        await priorityScenario(page, scenario, evidence, true, undefined, {
          open: (target, id) => mountHtmlFlowHost(target, bundle, id, evidence),
        });
      } finally {
        await evidence.finish();
        await context.close();
      }
    });
  }
});
