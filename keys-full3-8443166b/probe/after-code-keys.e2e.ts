/** @stack real */
import type {} from "../web/src/features/doc/editor";
import { writeFileSync } from "node:fs";
import {
  baseUrl, createIssue, createPriority, createProject, getArtifact, getArtifactText,
  getDocumentQuestions, listPriorities,
} from "./api";
import { documentEditor, openSpec } from "./editor";
import { gotoIssue } from "./issue-page";
import { blockNode, expectOpeningLanded, focusRow } from "./issue-page-g";
import { withIssuePage } from "./issue-page-option";
import { selectionInEditor } from "./list-items";
import { provenance, rows, type KeyRow } from "./after-code-inputs";
import { codeOwners, semantics, type ReadNode, type Semantic } from "./after-code-semantics";
import {
  assertStored, type Box, boxes, browserReader, caret, openBox, oracle, parserReady,
  submitBox, textareaState, trees, trustedPress, type Stored,
} from "./after-code-surfaces";
import { resetDatabase } from "./seed";
import { expect, type Locator, type Page, type TestInfo, test } from "./test";
import { seedWritingBoxes } from "./writing-boxes";

async function keep(info: TestInfo, name: string, value: unknown) {
  const path = info.outputPath(`${name}.json`);
  writeFileSync(path, JSON.stringify(value, null, 2));
  await info.attach(name, { path, contentType: "application/json" });
}

/** A cell records an open fix's defect, in its one exact shape, instead of failing on it. */
function knownDefect(info: TestInfo, description: string) {
  info.annotations.push({ type: "known defect", description });
}

const taskEnterFix = "LINUX-2760's open https://github.com/cybermonklabs/legion/pull/8311 (proof-editor task-enter.ts)";
const composerFix = "LINUX-3897 (dispatch://LINUX-3897), which carries the fix first opened as https://github.com/cybermonklabs/legion/pull/9478";

/**
 * The reading a stored text can hold of a live tree. The writers write an empty paragraph
 * anywhere but an item's first line as nothing, so no save keeps it: the writer limit of
 * LINUX-3425's class, not a reading of list items after code. And a task item writes its box only
 * before words (`sublistOnMarkerLineSchema` in proof-editor's empty-list-paragraph.ts), so one
 * whose first paragraph is empty is stored as a plain item.
 */
function storable(tree: Semantic): Semantic {
  const [kind] = tree;
  const content = tree.at(-1);
  if (kind === "p" || kind === "heading" || kind === "code" || kind === "break" || !Array.isArray(content)) return tree;
  const kept = (content as Semantic[])
    .filter((child, index) => !(child[0] === "p" && child[1] === "" && !(kind === "item" && index === 0)))
    .map(storable);
  const emptyTask = kind === "item" && kept[0]?.[0] === "p" && kept[0]?.[1] === "";
  return [...(emptyTask ? [kind, null] : tree.slice(0, -1)), kept];
}

/** Whether `actual` differs from `expected` only where an item of `expected` is an unchecked task
 *  and the same item of `actual` is checked, and somewhere does. */
function checkedOnlyDiffers(actual: Semantic, expected: Semantic): boolean {
  let differs = false;
  const same = (a: unknown, b: unknown): boolean => {
    if (!Array.isArray(a) || !Array.isArray(b)) return a === b;
    if (a.length !== b.length) return false;
    if (a[0] === "item" && b[0] === "item" && a[1] === true && b[1] === false) {
      differs = true;
      return a.slice(2).every((value, index) => same(value, b[index + 2]));
    }
    return a.every((value, index) => same(value, b[index]));
  };
  return same(actual, expected) && differs;
}

async function textareaKey(field: Locator, key: string) {
  const before = await textareaState(field);
  const event = await trustedPress(field, key);
  const after = await textareaState(field);
  // Continue to the real save under the old-rule control, so a lost key also records the
  // independent semantic failure instead of stopping at a focus difference.
  expect.soft(after.focused, `${key}: focus stays in the list's textarea`).toBe(true);
  expect.soft(after.selection, `${key}: the caret keeps its place in the target's words`)
    .toEqual([after.text.length - (before.text.length - before.selection[0]), after.text.length - (before.text.length - before.selection[1])]);
  return { key, event, before, after };
}

/** Why each box whose send trims the body loses a body's opening indented code: an open fix, or,
 *  for the decline note, a recorded rule. */
const trimmingBoxes: Partial<Record<Box, string>> = {
  "ask answer": `a defect that ${composerFix} fixes`,
  message: `a defect that ${composerFix} fixes`,
  "agent live composer": `a defect that ${composerFix} fixes`,
  "decline note": "INFRA-1282's recorded rule: the note is trimmed before it is stored, and the server trims it too",
};
/** Boxes that refuse, by design, a body with no words of its own outside a quote
 *  (web/src/features/conversation/composer-send-reason.ts). */
const ownWordsBoxes: Partial<Record<Box, true>> = { comment: true, reply: true, broadcast: true, message: true };
/** A line of words before the row, so a box above can take it: after a blank line, the row's code
 *  and lists are read as they are at the top. */
const wordsFirst = "Words.\n\n";

interface BoxCell {
  /** Text set before the row's own body, its caret moved by its length. */
  lead: string;
  /** The cell records the trimming box's known loss of the row's opening code. */
  recordsTrim: boolean;
  title: string;
}

function boxCells(row: KeyRow, box: Box): BoxCell[] {
  const opensWithCode = row.indented.startsWith(" ");
  const quotedOnly = row.indented.split("\n").every((line) => line.startsWith(">"));
  const own = { lead: "", recordsTrim: false, title: row.id };
  const led = { lead: wordsFirst, recordsTrim: false, title: `${row.id} (after words)` };
  if (quotedOnly && ownWordsBoxes[box]) return [led];
  if (opensWithCode && trimmingBoxes[box] !== undefined) return [{ ...own, recordsTrim: true }, led];
  return [own];
}

for (const row of rows) {
  for (const box of boxes) {
    for (const cell of boxCells(row, box)) {
      for (const key of ["Tab", "Shift+Tab"] as const) {
        // SLOW(>=2s): Two real surface saves, native Undo, a real browser parser and stored Go/ask-reader read-back.
        test(`after-code textarea ${box}: ${cell.title}: ${key}`, async ({ page }, info) => {
          const readings: unknown[] = [];
          let trimmed = false;
          try {
            for (const variant of ["indented", "fenced"] as const) {
              if (variant === "fenced") await resetDatabase();
              const world = await seedWritingBoxes();
              const { field } = await openBox(page, world, box);
              await parserReady(field);
              const source = cell.lead + (variant === "indented" ? row.indented : row.fenced);
              const at = cell.lead.length + (variant === "indented" ? row.at : row.fenceAt);
              await field.fill(source);
              await caret(field, at);
              await expect(field).toHaveValue(source);
              const steps = [];
              if (key === "Shift+Tab") steps.push(await textareaKey(field, "Tab"));
              const pressed = await textareaKey(field, key);
              steps.push(pressed);
              let undo;
              if (pressed.after.text !== pressed.before.text) {
                const event = await trustedPress(field, "ControlOrMeta+z");
                undo = { event, state: await textareaState(field) };
                await expect(field).toHaveValue(pressed.before.text);
                await expect(field).toBeFocused();
                await caret(field, pressed.before.selection[0]);
                steps.push(await textareaKey(field, key));
              }
              const final = await textareaState(field);
              if (row.id === "K-tab-code") {
                const nested = `${source.slice(0, source.lastIndexOf("\n") + 1)}  - `;
                expect.soft(final.text, "The class's actual empty item must move, then Shift+Tab must return it")
                  .toBe(key === "Tab" ? nested : source);
                expect.soft(final.selection).toEqual([at + (key === "Tab" ? 2 : 0), at + (key === "Tab" ? 2 : 0)]);
              }
              const screenshot = info.outputPath(`${variant}-before-submit.png`);
              await page.screenshot({ path: screenshot });
              await info.attach(`${variant}-before-submit`, { path: screenshot, contentType: "image/png" });
              await keep(info, `${variant}-keys`, { provenance, row, box, cell, key, variant, source, steps, undo, final });
              const stored = await submitBox(page, field, world, box);
              if (cell.recordsTrim && stored.text !== final.text) {
                expect(stored.text, "The trimming box loses nothing but the body's outer whitespace").toBe(final.text.trim());
                knownDefect(info, `${variant}: the ${box} dropped the leading spaces of the body's first line, so its opening code reads as a paragraph (${trimmingBoxes[box]})`);
                await keep(info, `${variant}-trimmed`, stored);
                trimmed = true;
                continue;
              }
              const readerPage = await page.context().newPage();
              try {
                const read = await browserReader(readerPage);
                const reading = await assertStored(stored, final.text, read);
                readings.push({
                  reading,
                  caretFromEnd: final.text.length - final.selection[0],
                  focused: final.focused,
                  code: codeOwners(reading.server),
                });
              } finally {
                await readerPage.close();
              }
            }
            if (!trimmed) {
              expect(readings[0], "Indented code and the same holder's fenced code give the same stored key result")
                .toEqual(readings[1]);
            }
          } finally {
            await keep(info, "pair", { provenance, row: row.id, box, cell, key, readings });
          }
        });
      }
    }
  }
}

function rowContent(tree: ReadNode): ReadNode {
  const find = (node: ReadNode): ReadNode | undefined => {
    if (node.type === "callout" && node.attrs?.blockId === "row-list") return node;
    for (const child of node.content ?? []) {
      const found = find(child);
      if (found) return found;
    }
    return undefined;
  };
  const block = find(tree);
  if (!block) throw new Error("The issue-page editor/read-back lost the actual row-list holder");
  return { type: "doc", content: block.content ?? [] };
}

async function openLive(page: Page, surface: string, source: string) {
  await page.addInitScript(() => { window.__dispatchEditorHandles = new WeakMap(); });
  let editor: Locator;
  let stored: () => Promise<Stored>;
  if (surface === "priority description") {
    const priority = await createPriority({ description: source, owner: "alice", title: "After code keys" });
    await page.goto(`/priorities/${priority.id}`);
    editor = page.getByRole("textbox", { exact: true, name: "Description" });
    stored = async () => {
      const value = (await listPriorities({}, trees)).priorities?.find(({ id }) => id === priority.id);
      if (!value?.description_tree) throw new Error("The priority's stored description has no Go tree");
      return { text: value.description, tree: value.description_tree as ReadNode, route: "GET /priorities" };
    };
  } else {
    await createProject({ key: "CORE", name: "Core" });
    const spec = surface === "document" ? source
      : `:::callout{#summary kind="note"}\nSummary.\n:::\n\n:::callout{#row-list kind="note"}\n${source}\n:::\n`;
    const issue = await createIssue({ project: "CORE", spec, title: "After code keys" });
    if (surface === "document") {
      await openSpec(page, issue.key, "code");
      editor = documentEditor(page);
    } else {
      const { slug } = await getArtifact(issue.primary_artifact_id);
      await withIssuePage(page.context(), "alice");
      await gotoIssue(page, `/issues/${issue.key}/conversation`);
      await expectOpeningLanded(page);
      const row = await focusRow(page, blockNode(slug, "row-list"));
      await row.press("Enter");
      editor = row.getByRole("textbox", { name: "Document editor" });
    }
    stored = async () => {
      const current = await getArtifactText(issue.primary_artifact_id, trees);
      const questions = await getDocumentQuestions(issue.primary_artifact_id);
      expect(questions.questions ?? [], "The server's actual document question map stays empty").toEqual([]);
      if (!current.markdown_tree) throw new Error("The document text has no Go reading");
      if (surface === "document") return {
        text: current.markdown, tree: current.markdown_tree as ReadNode,
        route: `GET /artifacts/${issue.primary_artifact_id}/text`,
      };
      if (current.unsettled || current.version === null || current.version === undefined) {
        throw new Error("The edited issue-page row has not settled to a numbered version yet");
      }
      // A version names each typed block's content range only on `?blocks=true`, which the e2e
      // API helper does not send, so the signed-in page reads it.
      const answer = await page.request.get(
        `${baseUrl}/api/v1/artifacts/${issue.primary_artifact_id}/versions/${current.version}?blocks=true`,
        { headers: trees.headers },
      );
      if (!answer.ok()) throw new Error(`The stored row's numbered version read failed: ${answer.status()} ${await answer.text()}`);
      const version = await answer.json() as {
        markdown: string;
        markdown_tree?: ReadNode;
        blocks?: { id: string; content_from?: number; content_to?: number }[];
      };
      const block = version.blocks?.find(({ id }) => id === "row-list");
      if (block?.content_from === undefined || block.content_to === undefined) {
        throw new Error("The stored row's numbered version omitted its typed content byte range");
      }
      const text = Buffer.from(version.markdown).subarray(block.content_from, block.content_to).toString("utf8");
      return {
        text, tree: rowContent(version.markdown_tree as ReadNode),
        route: `GET /artifacts/${issue.primary_artifact_id}/versions/${current.version}?blocks=true`,
      };
    };
  }
  await expect(editor).toContainText("code");
  await expect.poll(() => editor.evaluate((element) => window.__dispatchEditorHandles?.has(element) === true)).toBe(true);
  return { editor, stored, project: surface === "issue-page row" ? rowContent : (tree: ReadNode) => tree };
}

async function liveTree(editor: Locator): Promise<ReadNode> {
  return editor.evaluate((element) => {
    const handle = window.__dispatchEditorHandles?.get(element);
    if (!handle) throw new Error("The actual live editor has no test handle");
    return handle.view.state.doc.toJSON() as ReadNode;
  });
}

async function liveCaret(editor: Locator, row: KeyRow) {
  await editor.focus();
  await editor.locator("li > p").last().evaluate((paragraph, offset) => {
    const range = document.createRange();
    const walker = document.createTreeWalker(paragraph, NodeFilter.SHOW_TEXT);
    let left = offset;
    let placed = false;
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const length = node.textContent?.length ?? 0;
      if (left <= length) {
        range.setStart(node, left);
        placed = true;
        break;
      }
      left -= length;
    }
    if (!placed) {
      if (offset !== 0) throw new Error("The frozen live caret is outside the target paragraph");
      range.setStart(paragraph, 0);
    }
    range.collapse(true);
    const selection = window.getSelection();
    if (!selection) throw new Error("The browser has no live selection");
    selection.removeAllRanges();
    selection.addRange(range);
    document.dispatchEvent(new Event("selectionchange"));
  }, row.liveOffset);
}

for (const row of rows) {
  for (const surface of ["document", "priority description", "issue-page row"] as const) {
    const keys = row.liveOffset === 0 ? ["Tab", "Shift+Tab", "Enter", "Backspace"] : ["Tab", "Shift+Tab", "Enter"];
    for (const key of keys) {
      // SLOW(>=2s): Two real live-editor saves and native Undo, then stored browser/Go/ask-reader readings.
      test(`after-code live ${surface}: ${row.id}: ${key}`, async ({ page }, info) => {
        const readings: unknown[] = [];
        try {
          for (const variant of ["indented", "fenced"] as const) {
            if (variant === "fenced") await resetDatabase();
            const source = variant === "indented" ? row.indented : row.fenced;
            const fixture = await openLive(page, surface, source);
            const { editor, stored, project } = fixture;
            const before = semantics(project(await liveTree(editor)));
            expect(before, "The real live fixture has the frozen CommonMark code/list ownership").toEqual(oracle([source])[0]);
            await liveCaret(editor, row);
            if (key === "Shift+Tab") await trustedPress(editor, "Tab");
            const beforeKey = semantics(project(await liveTree(editor)));
            const selectionBefore = await selectionInEditor(editor);
            const event = await trustedPress(editor, key);
            await expect(editor).toBeFocused();
            const after = semantics(project(await liveTree(editor)));
            const selection = await selectionInEditor(editor);
            let undo;
            if (JSON.stringify(after) !== JSON.stringify(beforeKey)) {
              const undoEvent = await trustedPress(editor, "ControlOrMeta+z");
              undo = { event: undoEvent, reading: semantics(project(await liveTree(editor))), selection: await selectionInEditor(editor) };
              const emptied = JSON.stringify(undo.reading) === JSON.stringify(["doc", [["p", ""]]]);
              if (surface === "priority description" && (key === "Enter" || key === "Backspace") && emptied) {
                knownDefect(info, `${variant}: one Undo after ${key}, the description's first edit, also undid the description's import (${composerFix})`);
                await trustedPress(editor, "ControlOrMeta+Shift+z");
                expect(semantics(project(await liveTree(editor))), "Redo returns the key's result").toEqual(after);
              } else {
                expect(undo.reading, "One native Undo restores this list key alone").toEqual(beforeKey);
                await expect(editor).toBeFocused();
                await liveCaret(editor, row);
                await trustedPress(editor, key);
                expect(semantics(project(await liveTree(editor))), "The repeated trusted key recreates its result").toEqual(after);
              }
            }
            if (key === "Tab" || key === "Shift+Tab") {
              expect(selection, "A list move keeps the live caret in the same words").toEqual(selectionBefore);
            }
            const expected: Semantic = row.legacyEnter && key === "Enter"
              ? oracle([row.legacyEnter[0]])[0] : after;
            if (row.legacyEnter && key === "Enter") {
              if (checkedOnlyDiffers(after, expected)) {
                knownDefect(info, `${variant}: Enter in a checked task made the new item checked too (${taskEnterFix})`);
              } else {
                expect(after, "The retained acting Enter control keeps the source-owner's semantic outcome").toEqual(expected);
              }
            }
            await keep(info, `${variant}-live-key`, { provenance, row, surface, key, variant, source, before, beforeKey, event, after, selectionBefore, selection, undo });
            await editor.blur();
            let saved: Stored | undefined;
            await expect.poll(async () => {
              try {
                saved = await stored();
                return semantics(saved.tree);
              } catch (error) {
                return { pending: String(error) };
              }
            }, { message: "The actual save must settle to the trusted key's semantic document" }).toEqual(storable(after));
            if (!saved) throw new Error("The save produced no durable read-back");
            const readerPage = await page.context().newPage();
            try {
              const read = await browserReader(readerPage);
              const reading = await assertStored(saved, saved.text, read);
              expect(reading.server, "Stored readers keep the actual live key's kind, holder and words").toEqual(storable(after));
              readings.push({ reading, selection, code: codeOwners(after) });
            } finally {
              await readerPage.close();
            }
          }
          expect(readings[0], "The same live key after indented and fenced code has the same saved meaning and caret").toEqual(readings[1]);
        } finally {
          await keep(info, "pair", { provenance, row: row.id, surface, key, readings });
        }
      });
    }
  }
}
