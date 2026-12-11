/** Real input and API producers of the edits in `cases.ts`. A step with several producers tries
 *  them in the table's order on fresh documents and fresh writer contexts, with frames held both
 *  ways. Only its own settled tree can qualify a candidate. The concurrent run then starts from
 *  another fresh copy of the seed; a failed attempt is never its baseline. Each candidate's tree
 *  and reason go into the final witness record, including on an unexercised case. */

import type { DocumentJSON } from "@legion/proof-editor/document-json";
import type { EditorView, ProseMirrorNode } from "@legion/proof-editor/testing";

import { fixture } from "../../web/src/__tests__/pmdoc-fixtures";
import {
  createIssue,
  createIssueArtifact,
  createProject,
  documentBase,
  editArtifact,
  getArtifact,
  getArtifactText,
} from "../api";
import { documentEditor, paste, placeCaret, selectTextIn } from "../editor";
import { dragBlock, outlinerKeys } from "../outliner";
import { settledValue } from "../settled";
import { type Browser, expect, type Locator, type Page, type TestInfo } from "../test";
import { keepDocumentView } from "../unread-caret";
import {
  type ProducerName,
  producers,
  type StepEdit,
  type WitnessCase,
  type WitnessStep,
  witnessCases,
} from "./cases";
import { cellCannotSplit } from "./judge";
import type { ProducerTrial } from "./record";
import {
  type PreparedRun,
  type PreparedStep,
  pageProcessOf,
  type StepPlace,
  type Topology,
  writerLogins,
} from "./run-plan";
import { readStored } from "./shadow";
import {
  apiEditShown,
  blockIdOf,
  editShown,
  itemReading,
  listTypeHolding,
  paragraphReading,
  tableHolding,
  withListMarkers,
} from "./step-edits";
import {
  awaitAdmission,
  cellContentRule,
  type DocumentPage,
  openDocumentPage,
  pageTree,
} from "./surfaces";

/** A producer's input, including the writer's tree before it ran. */
interface Input {
  readonly place: StepPlace;
  readonly step: WitnessStep;
  readonly before: DocumentJSON;
}

type Gesture = (input: Input) => Promise<void>;

function pageOf(place: StepPlace): Page {
  if (place.page === undefined) throw new Error("a page producer has no writer page");
  return place.page;
}

/** Narrows a producer's edit to the kind it implements, refusing a miswired case. */
function editOf<K extends StepEdit["kind"]>(
  step: WitnessStep,
  kind: K
): Extract<StepEdit, { kind: K }> {
  if (step.edit.kind !== kind) {
    throw new Error(`the producer expected ${kind}, not ${step.edit.kind}`);
  }
  return step.edit as Extract<StepEdit, { kind: K }>;
}

/** Ctrl-click the same text repeatedly: the first click selects its paragraph, and a further
 *  click extends that node selection to its enclosing item, then list (`selectClickedNode`). */
async function selectNode(page: Page, text: string, clicks: number): Promise<void> {
  const target = documentEditor(page).getByText(text, { exact: true });
  await expect(target).toHaveCount(1);
  for (let index = 0; index < clicks; index += 1) {
    await target.click({ modifiers: ["Control"] });
  }
}

/** The cell drag used in `header-only-table.e2e.ts`: from each cell's middle, in mouse steps,
 *  through the real table-selection plugin. The selected-cell count proves its target. */
async function dragAcrossCells(page: Page, texts: readonly string[]): Promise<void> {
  if (texts.length < 2) throw new Error("a cell drag needs at least two cells");
  const middle = async (text: string) => {
    const cell = documentEditor(page).locator("th, td").filter({ hasText: text });
    await expect(cell).toHaveCount(1);
    await expect(cell).toBeVisible();
    // The assertion above drew this unique cell; a drawn cell has its layout box now.
    const box = await cell.boundingBox();
    if (box === null) throw new Error(`the cell reading ${text} has no box`);
    return { x: box.x + box.width / 2, y: box.y + box.height / 2 };
  };
  const from = await middle(texts[0]);
  const to = await middle(texts[texts.length - 1]);
  await page.mouse.move(from.x, from.y);
  await page.mouse.down();
  await page.mouse.move(to.x, to.y, { steps: 10 });
  await page.mouse.up();
  await expect(documentEditor(page).locator(".selectedCell")).toHaveCount(texts.length);
}

async function openTableMenu(page: Page, chord: boolean): Promise<Locator> {
  if (chord) {
    await page.keyboard.press("ControlOrMeta+/");
  } else {
    await page.getByRole("button", { exact: true, name: "Edit table" }).click();
  }
  const menu = page.getByRole("menu", { exact: true, name: "Edit table" });
  await expect(menu).toBeVisible();
  return menu;
}

/** Removing the empty paragraph by Backspace at the next textblock can fail to remove its
 *  element; the structural check, not the vanished word, decides whether this producer qualified.
 */
const emptiedParagraphJoin: Gesture = async ({ before, place, step }) => {
  const { text } = editOf(step, "paragraph-removed");
  const page = pageOf(place);
  let passed = false;
  let next: string | undefined;
  const visit = (node: DocumentJSON) => {
    if (next !== undefined) return;
    if (passed && (node.content ?? []).some((child) => child.type === "text")) {
      next = (node.content ?? [])
        .map((child) => child.text ?? "")
        .join("")
        .trim()
        .split(/\s+/u)[0];
    }
    if (node.type === "paragraph" && paragraphReading({ content: [node], type: "doc" }, text)) {
      passed = true;
      return;
    }
    for (const child of node.content ?? []) visit(child);
  };
  visit(before);
  await selectTextIn(page, documentEditor(page), text);
  await page.keyboard.press("Backspace");
  if (next === undefined) return;
  await placeCaret(page, "before", next);
  await page.keyboard.press("Backspace");
};

const deleteRowFromMenu =
  (chord: boolean): Gesture =>
  async ({ place, step }) => {
    const page = pageOf(place);
    const { text } = editOf(step, "row-removed");
    await placeCaret(page, "after", text);
    const menu = await openTableMenu(page, chord);
    if (chord) {
      // At the header, Add row above is absent. Two upward steps from the first choice wrap to
      // Delete row, as document-table-edit.e2e.ts drives the same menu ordering.
      await page.keyboard.press("ArrowUp");
      await page.keyboard.press("ArrowUp");
      await expect(menu.getByRole("menuitem", { exact: true, name: "Delete row" })).toHaveAttribute(
        "data-active",
        ""
      );
      await page.keyboard.press("Enter");
    } else {
      await menu.getByRole("menuitem", { exact: true, name: "Delete row" }).click();
    }
    await expect(menu).toHaveCount(0);
  };

/** A person's drag of the paragraph's selected text onto the target cell, aimed inside that cell's
 *  paragraph. Chromium's drop there puts the text in a new cell before the target, and table
 *  repair pads the other rows: the step of `dragged-to-new-cell` (`cases.ts`), whose tree
 *  `draggedTableShape` (`step-edits.ts`) checks. */
const dragText: Gesture = async ({ place, step }) => {
  const { cell, text } = editOf(step, "dragged-to-new-cell");
  const page = pageOf(place);
  await selectTextIn(page, documentEditor(page), text);
  // selectTextIn just set this DOM selection, so its range's box is present at this read.
  const from = await page.evaluate(() => {
    const selection = window.getSelection();
    if (!selection || selection.rangeCount !== 1) return null;
    const box = selection.getRangeAt(0).getBoundingClientRect();
    return { x: box.x + box.width / 2, y: box.y + box.height / 2 };
  });
  const target = documentEditor(page).locator("th, td").filter({ hasText: cell });
  await expect(target).toHaveCount(1);
  await expect(target).toBeVisible();
  // Drop just before the caret after the cell's text, at a point the view itself maps back into
  // that cell's paragraph, so the drop is aimed inside the cell and no point between cells.
  const to = await page.evaluate((text) => {
    const view = window.__unreadCaretView as unknown as EditorView | undefined;
    if (view === undefined) throw new Error("the writer page holds no document view");
    let end = -1;
    view.state.doc.descendants((node, pos) => {
      if (end >= 0) return false;
      const at = node.isText ? (node.text ?? "").indexOf(text) : -1;
      if (at >= 0) end = pos + at + text.length;
      return end < 0;
    });
    if (end < 0) throw new Error(`no text node reads ${text}`);
    const caret = view.coordsAtPos(end, -1);
    const point = { x: caret.left - 1, y: (caret.top + caret.bottom) / 2 };
    const mapped = view.posAtCoords({ left: point.x, top: point.y });
    const $mapped = mapped === null ? null : view.state.doc.resolve(mapped.pos);
    const cell =
      $mapped === null || $mapped.depth < 1 ? undefined : $mapped.node($mapped.depth - 1);
    if (
      $mapped === null ||
      $mapped.parent.type.name !== "paragraph" ||
      cell === undefined ||
      !["table_cell", "table_header"].includes(cell.type.name) ||
      !cell.textContent.includes(text)
    ) {
      throw new Error(
        `the drop point beside ${text} maps to ${$mapped === null ? "no position" : `${$mapped.parent.type.name} at ${$mapped.pos}`}, not into its cell's paragraph`
      );
    }
    return point;
  }, cell);
  if (from === null) throw new Error("the selected text has no box");
  await page.mouse.move(from.x, from.y);
  await page.mouse.down();
  await page.mouse.move(from.x + 5, from.y + 5, { steps: 3 });
  await page.mouse.move(to.x, to.y, { steps: 10 });
  // A second move over the destination lets Chromium dispatch dragover before mouseup/drop.
  await page.mouse.move(to.x, to.y);
  await page.mouse.up();
};

/** The transaction producers execute against the live view already kept by pageTree, using
 *  that page's own schema and node constructors, never a second editor stack in Node. */
async function transaction(input: Input): Promise<void> {
  const page = pageOf(input.place);
  await page.evaluate((edit) => {
    const view = window.__unreadCaretView as unknown as EditorView | undefined;
    if (view === undefined) throw new Error("the writer page holds no document view");
    const found: { node?: ProseMirrorNode; pos: number } = { pos: -1 };
    view.state.doc.descendants((node, pos) => {
      if (found.node !== undefined) return false;
      const matches =
        edit.kind === "paragraph-removed"
          ? node.type.name === "paragraph" && node.textContent === edit.text
          : edit.kind === "list-retyped" &&
            (node.type.name === "bullet_list" || node.type.name === "ordered_list") &&
            node.textContent.includes(edit.text);
      if (matches) {
        found.node = node;
        found.pos = pos;
      }
      return !matches;
    });
    const { node, pos } = found;
    if (node === undefined) throw new Error(`no node matches ${JSON.stringify(edit)}`);
    const tr = view.state.tr;
    if (edit.kind === "paragraph-removed") {
      tr.delete(pos, pos + node.nodeSize);
    } else if (edit.kind === "list-retyped") {
      tr.setNodeMarkup(pos, view.state.schema.nodes[edit.type], { ...node.attrs, order: 1 });
    } else {
      throw new Error(`no transaction implements ${edit.kind}`);
    }
    view.dispatch(tr);
  }, input.step.edit);
}

/** What a page's list does that Milkdown's list-order plugin (`syncListOrderPlugin`) retypes, as
 *  a programmatic transaction of the page's own view: the first item of the list holding the
 *  edit's text reads `listType: "ordered"`, and every item takes the label the plugin would write.
 *  The plugin's appended transaction then retypes the list, which the edit's check reads. */
async function listOrderTransaction(input: Input): Promise<void> {
  const { text } = editOf(input.step, "list-retyped");
  await pageOf(input.place).evaluate((within) => {
    const view = window.__unreadCaretView as unknown as EditorView | undefined;
    if (view === undefined) throw new Error("the writer page holds no document view");
    const found: { node?: ProseMirrorNode; pos: number } = { pos: -1 };
    view.state.doc.descendants((node, pos) => {
      if (found.node !== undefined) return false;
      const list = node.type.name === "bullet_list" || node.type.name === "ordered_list";
      if (list && node.textContent.includes(within)) {
        found.node = node;
        found.pos = pos;
      }
      return found.node === undefined;
    });
    if (found.node === undefined) throw new Error(`no list holds ${within}`);
    const { tr } = view.state;
    let pos = found.pos + 1;
    found.node.forEach((item, _offset, index) => {
      tr.setNodeMarkup(pos, undefined, {
        ...item.attrs,
        label: `${index + 1}.`,
        listType: index === 0 ? "ordered" : item.attrs.listType,
      });
      pos += item.nodeSize;
    });
    view.dispatch(tr);
  }, text);
}

/** For each type of the edit in turn, the document's text and token read on the API's process,
 *  that text written back with only the list's markers changed (`withListMarkers`) and the token as
 *  the write's precondition, and the stored list read back, which must be of that type. The
 *  page-before-api schedule holds incoming frames through both writes, so neither read sees text
 *  carried after the first write. */
const apiMarkdownMarkers: Gesture = async ({ place, step }) => {
  const { text, types } = editOf(step, "list-retyped-in-turn");
  const options = { as: "agent" as const, process: place.process };
  const artifact = await getArtifact(place.artifactId, options);
  for (const type of types) {
    const read = await getArtifactText(place.artifactId, options);
    if (read.token === undefined) {
      throw new Error(`document ${place.artifactId} answers no document token`);
    }
    await createIssueArtifact(
      place.issueKey,
      {
        content: withListMarkers(read.markdown, text, type),
        name: artifact.name,
        precondition: { document: read.token },
      },
      options
    );
    const stored = await readStored(place.artifactId);
    const now = listTypeHolding(stored.tree, text);
    stored.doc.destroy();
    if (now !== type) {
      throw new Error(`the write that retypes the list holding ${text} left a ${now ?? "no list"}`);
    }
  }
};

/** The API's move of the item reading the edit's text beside its sibling, both named by the block
 *  ids of the stored seed's items. */
const apiMove: Gesture = async ({ before, place, step }) => {
  const { edge, of, text } = editOf(step, "item-moved");
  const block = blockIdOf(itemReading(before, text), text);
  const anchor = `block:${blockIdOf(itemReading(before, of), of)}`;
  await editArtifact(
    place.artifactId,
    {
      ops: [
        edge === "after"
          ? { after: anchor, block, op: "move" }
          : { before: anchor, block, op: "move" },
      ],
    },
    { as: "agent", process: place.process }
  );
};

/** The outliner's move chord, Shift with an arrow and the platform's move key, with the caret in
 *  the item that reads the edit's text. */
const keyboardMove =
  (arrow: "ArrowUp" | "ArrowDown"): Gesture =>
  async ({ place, step }) => {
    const { text } = editOf(step, "item-moved");
    const page = pageOf(place);
    await placeCaret(page, "after", text);
    await page.keyboard.press(`${(await outlinerKeys(page)).move}+${arrow}`);
  };

/** The API addresses the stored seed's node id. Page frames are held, so no page's pending
 *  gesture can become the target of an agent's block lookup. */
const apiBlockDelete: Gesture = async ({ before, place, step }) => {
  const { edit } = step;
  if (
    edit.kind !== "paragraph-removed" &&
    edit.kind !== "item-removed" &&
    edit.kind !== "table-removed"
  ) {
    throw new Error(`a block delete cannot make ${edit.kind}`);
  }
  const node =
    edit.kind === "paragraph-removed"
      ? paragraphReading(before, edit.text)
      : edit.kind === "item-removed"
        ? itemReading(before, edit.text)
        : tableHolding(before, edit.text)?.table;
  await editArtifact(
    place.artifactId,
    { ops: [{ block: blockIdOf(node, edit.text), op: "delete" }] },
    { as: "agent", process: place.process }
  );
};

/** A Ctrl-click on the table's border may select the table node. Do not send Delete when it
 *  selected a cell or paragraph: the fresh API candidate is then tried instead. */
async function tableNodeSelectionDelete({ place }: Input): Promise<void> {
  const page = pageOf(place);
  const table = documentEditor(page).locator("table");
  await expect(table).toHaveCount(1);
  await table.click({ modifiers: ["Control"], position: { x: 1, y: 1 } });
  await keepDocumentView(page);
  const selected = await settledValue("the node the table border click selected", () =>
    page.evaluate(() => {
      const view = window.__unreadCaretView as unknown as EditorView | undefined;
      const selection = view?.state.selection;
      return selection !== undefined && "node" in selection
        ? (selection.node as ProseMirrorNode).type.name
        : null;
    })
  );
  if (selected === "table") await page.keyboard.press("Delete");
}

async function dragAcrossHeaderBackspace({ place, step }: Input): Promise<void> {
  const { from, to } = editOf(step, "cells-cut");
  const page = pageOf(place);
  await dragAcrossCells(page, [from, to]);
  await page.keyboard.press("Backspace");
}

/** Every producer of the case table, exhaustively: a case cannot name an undriven producer. */
const gestures: Readonly<Record<ProducerName, Gesture>> = {
  "api-anchored-insert": async ({ before, place, step }) => {
    const { after } = editOf(step, "paragraph-inserted");
    const id = blockIdOf(paragraphReading(before, after), after);
    await editArtifact(
      place.artifactId,
      { ops: [{ after: `block:${id}`, markdown: step.adds.join(" "), op: "insert" }] },
      { as: "agent", process: place.process }
    );
  },
  "api-block-delete": apiBlockDelete,
  "api-delete-row": async ({ before, place, step }) => {
    const { text } = editOf(step, "row-removed");
    const found = tableHolding(before, text);
    if (found === undefined) throw new Error(`no table holds ${text}`);
    await editArtifact(
      place.artifactId,
      { ops: [{ block: blockIdOf(found.table, "the table"), index: found.row, op: "delete_row" }] },
      { as: "agent", process: place.process }
    );
  },
  "api-markdown-markers": apiMarkdownMarkers,
  "api-markdown-replace": async ({ place, step }) => {
    const edit = editOf(step, "document-replaced");
    const options = { as: "agent" as const, process: place.process };
    const artifact = await getArtifact(place.artifactId, options);
    for (const name of edit.with) {
      await createIssueArtifact(
        place.issueKey,
        {
          content: fixture(name).markdown,
          name: artifact.name,
          precondition: await documentBase(place.artifactId, options),
        },
        options
      );
    }
  },
  "api-move": apiMove,
  "cell-selection-cut": async ({ place, step }) => {
    const { from, to } = editOf(step, "cells-cut");
    const page = pageOf(place);
    await dragAcrossCells(page, [from, to]);
    await page.keyboard.press("ControlOrMeta+x");
  },
  "clipboard-paste": async ({ place, step }) => {
    const { text } = editOf(step, "pasted");
    const page = pageOf(place);
    await placeCaret(page, "after", text);
    await paste(page, {
      html: step.adds.map((word) => `<p>${word}</p>`).join(""),
      text: step.adds.join("\n\n"),
    });
  },
  "drag-across-cells-backspace": dragAcrossHeaderBackspace,
  "emptied-paragraph-join": emptiedParagraphJoin,
  "item-node-selection-delete": async ({ place, step }) => {
    const { text } = editOf(step, "item-removed");
    const page = pageOf(place);
    await selectNode(page, text, 2);
    await page.keyboard.press("Delete");
  },
  "keyboard-cut": async ({ place, step }) => {
    const { text } = editOf(step, "text-cut");
    const page = pageOf(place);
    await selectTextIn(page, documentEditor(page), text);
    await page.keyboard.press("ControlOrMeta+x");
  },
  "keyboard-enter": async ({ place, step }) => {
    const { text } = editOf(step, "enter");
    const page = pageOf(place);
    await placeCaret(page, "after", text);
    await page.keyboard.press("Enter");
  },
  "keyboard-move-down": keyboardMove("ArrowDown"),
  "keyboard-move-up": keyboardMove("ArrowUp"),
  "keyboard-redo": async ({ place }) => {
    await pageOf(place).keyboard.press("ControlOrMeta+Shift+z");
  },
  "keyboard-shift-tab": async ({ place, step }) => {
    const { text } = editOf(step, "item-lifted");
    const page = pageOf(place);
    await placeCaret(page, "before", text);
    await page.keyboard.press("Shift+Tab");
  },
  "keyboard-tab": async ({ place, step }) => {
    const { text } = editOf(step, "item-sunk");
    const page = pageOf(place);
    await placeCaret(page, "before", text);
    await page.keyboard.press("Tab");
  },
  "keyboard-type": async ({ place, step }) => {
    const { edge, quote, text } = editOf(step, "typed");
    const page = pageOf(place);
    await placeCaret(page, edge, quote);
    await page.keyboard.type(text);
  },
  "keyboard-undo": async ({ place }) => {
    await pageOf(place).keyboard.press("ControlOrMeta+z");
  },
  "list-selection-delete": async ({ place, step }) => {
    const { text } = editOf(step, "list-removed");
    const page = pageOf(place);
    await selectNode(page, text, 3);
    await page.keyboard.press("Delete");
  },
  "mod-slash-delete-row": deleteRowFromMenu(true),
  "node-selection-delete": async ({ place, step }) => {
    const { text } = editOf(step, "paragraph-removed");
    const page = pageOf(place);
    await selectNode(page, text, 1);
    await page.keyboard.press("Delete");
  },
  "outliner-drag": async ({ place, step }) => {
    const { edge, of, text } = editOf(step, "item-moved");
    const page = pageOf(place);
    const item = (reading: string) =>
      documentEditor(page).locator("li > p").filter({ hasText: reading });
    await expect(item(text)).toHaveCount(1);
    await expect(item(of)).toHaveCount(1);
    await dragBlock(page, item(text), item(of), edge);
  },
  "programmatic-delete": transaction,
  "programmatic-list-order": listOrderTransaction,
  "programmatic-set-node-markup": transaction,
  "programmatic-two-paragraphs": async ({ place, step }) => {
    editOf(step, "cell-split");
    const rule = await cellContentRule(pageOf(place));
    if (!cellCannotSplit(rule)) {
      throw new Error(
        "the cell schema no longer establishes the two-paragraph step as not producible"
      );
    }
  },
  "table-menu-delete-row": deleteRowFromMenu(false),
  "table-node-selection-delete": tableNodeSelectionDelete,
  "task-toggle": async ({ place, step }) => {
    const { text } = editOf(step, "task-toggled");
    const page = pageOf(place);
    await placeCaret(page, "after", text);
    await page.keyboard.press("ControlOrMeta+Enter");
  },
  "text-drag": dragText,
};

/** A prepared producer captures the writer's baseline anew every time it runs, including when
 *  the concurrent run follows a qualification trial. */
function preparedStep(
  step: WitnessStep,
  producer: ProducerName,
  trials: readonly ProducerTrial[] = []
): PreparedStep {
  let before: DocumentJSON | undefined;
  return {
    fallback: step.producers.indexOf(producer) > 0 || producers[producer].programmatic,
    producer,
    programmatic: producers[producer].programmatic,
    run: async (place) => {
      if (place.page === undefined) {
        const stored = await readStored(place.artifactId);
        before = stored.tree;
        stored.doc.destroy();
      } else {
        before = await pageTree(place.page);
      }
      await gestures[producer]({ before, place, step });
      if (place.page === undefined) {
        const after = await readStored(place.artifactId);
        const why = apiEditShown(step, before, after.tree);
        after.doc.destroy();
        if (why !== undefined) throw new Error(`the API producer did not make its step: ${why}`);
      }
    },
    shows: (tree) =>
      before === undefined
        ? "no writer tree was read before the step"
        : editShown(step, before, tree),
    step,
    trials,
  };
}

/** A step made before the held steps or after the run, with the one producer it names: such a
 *  step is an Undo, a Redo or the deliberate delete before them, each of one gesture, and no trial
 *  chooses among producers for it. */
function sequenceStep(step: WitnessStep): PreparedStep {
  const [producer, ...others] = step.producers;
  if (producer === undefined || others.length > 0) {
    const named = step.producers.length;
    throw new Error(`a step before or after the hold names one producer, not ${named}`);
  }
  return preparedStep(step, producer);
}

/** Selects the producer in the same order for a case and its single-writer controls. An exception
 *  is a run error, not permission to fall through: only a settled tree that lacks the intended
 *  edit admits the next candidate. Every candidate gets its own seed and context. The steps before
 *  and after the held ones each run their one producer. */
export async function prepareSteps(
  { browser, testInfo }: { readonly browser: Browser; readonly testInfo: TestInfo },
  witnessCase: WitnessCase,
  topology: Topology
): Promise<PreparedRun> {
  const out: PreparedStep[] = [];
  let madeProject = false;
  for (const step of witnessCase.steps) {
    const candidates = step.producers;
    if (candidates.length === 0) throw new Error(`no producer for ${step.writer}`);
    if (candidates.length === 1 || step.writer === "api") {
      out.push(preparedStep(step, candidates[0]));
      continue;
    }
    if (!madeProject) {
      await createProject({ key: "TRY", name: "Producer trials" });
      madeProject = true;
    }
    const trials: ProducerTrial[] = [];
    let selected: ProducerName | undefined;
    let fatal: unknown;
    for (const producer of candidates) {
      const process = topology.writers[step.writer];
      if (process === undefined) throw new Error(`the topology places no ${step.writer}`);
      const issue = await createIssue(
        {
          force: true,
          project: "TRY",
          spec: fixture(witnessCase.seed).markdown,
          title: `Producer ${witnessCase.id} ${step.writer} ${producer}`,
        },
        { as: "agent", process }
      );
      let opened: DocumentPage | undefined;
      let before: DocumentJSON | null = null;
      let tree: DocumentJSON | null = null;
      let why: string | null = null;
      try {
        opened = await openDocumentPage(browser, {
          issueKey: issue.key,
          label: `trial-${step.writer}-${producer}`,
          login: writerLogins[step.writer],
          pageFrom: pageProcessOf(topology, step.writer),
          process,
        });
        const admission = await awaitAdmission(opened.wire, 30_000);
        if (admission.scope !== "read-write" || admission.closed !== undefined) {
          throw new Error(`trial writer was not admitted writable: ${JSON.stringify(admission)}`);
        }
        before = await pageTree(opened.page);
        opened.wire.hold("out");
        opened.wire.hold("in");
        const actual =
          producers[producer].by === "api" ? { ...step, writer: "api" as const } : step;
        const candidate = preparedStep(actual, producer);
        await candidate.run({
          artifactId: issue.primary_artifact_id,
          issueKey: issue.key,
          ...(actual.writer === "api" ? {} : { page: opened.page }),
          process,
        });
        if (actual.writer === "api") {
          const stored = await readStored(issue.primary_artifact_id);
          tree = stored.tree;
          stored.doc.destroy();
        } else {
          tree = await pageTree(opened.page);
        }
        why = candidate.shows?.(tree) ?? null;
        if (why === null) selected = producer;
      } catch (error) {
        fatal = error;
        why = error instanceof Error ? error.message : String(error);
        if (opened !== undefined) tree = await pageTree(opened.page).catch(() => null);
      } finally {
        trials.push({
          at: Date.now(),
          before,
          issue: issue.key,
          madeIn: testInfo.title,
          process,
          producer,
          programmatic: producers[producer].programmatic,
          tree,
          why,
        });
        await opened?.context.close();
      }
      if (selected !== undefined || fatal !== undefined) break;
    }
    if (selected !== undefined) {
      const actual = producers[selected].by === "api" ? { ...step, writer: "api" as const } : step;
      out.push(preparedStep(actual, selected, trials));
    } else {
      out.push({
        fallback: false,
        producer: "none",
        programmatic: false,
        run: async () => {
          if (fatal !== undefined) throw fatal;
          const reasons = trials.map((trial) => `${trial.producer}: ${trial.why}`).join("; ");
          throw new Error(`no producer made ${step.writer}'s step: ${reasons}`);
        },
        step,
        trials,
      });
    }
  }
  // A control points at the exact same step object as its case, rather than a copy with a
  // different producer order. This keeps selection tied to the concurrent case it controls.
  if (witnessCase.control?.id.endsWith("-alone")) {
    const original = witnessCases.find((entry) => entry.id === witnessCase.control?.of);
    const sequenced = (entry: WitnessCase | undefined) => [
      ...(entry?.steps ?? []),
      ...(entry?.before ?? []),
      ...(entry?.after ?? []),
    ];
    const shared = sequenced(original);
    const all = sequenced(witnessCase);
    if (original === undefined || all.some((step) => !shared.includes(step))) {
      throw new Error(`the alone control ${witnessCase.id} no longer shares its case's steps`);
    }
  }
  return {
    after: (witnessCase.after ?? []).map(sequenceStep),
    before: (witnessCase.before ?? []).map(sequenceStep),
    steps: out,
  };
}
