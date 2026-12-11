import { expect, test } from "bun:test";
import { Y } from "@legion/proof-editor/sync-wire";

import { ISSUE_PATH } from "../../web/src/app-route-paths";
import { DELIBERATE_DELETE_MARK } from "../../web/src/lib/timing-contract";
import {
  type ActionsWanted,
  actionFailures,
  covers,
  deletesItem,
  insertedElements,
  insertedTexts,
  type RumRead,
  structRanges,
} from "../witness/report-evidence";

const build = "/assets/index-tested.js";
const wanted: ActionsWanted = {
  context: { case: "fresh-character", web_build: build },
  count: 1,
  forbidden: ["azb", "deleted-block-id"],
  login: "bob",
};
const action: RumRead = {
  action: { target: { name: DELIBERATE_DELETE_MARK }, type: "custom" },
  context: { web_build: build, case: "fresh-character" },
  date: 123,
  type: "action",
  usr: { id: "bob" },
  view: { name: ISSUE_PATH },
};
const contextOnly = [expect.stringContaining("holds the context")];

test("report evidence compares the whole context independently of field order, including the page build", () => {
  expect(actionFailures([action], wanted)).toEqual([]);
  const extra = { ...action, context: { ...wanted.context, extra: "azb" } };
  expect(actionFailures([extra], wanted)).toEqual([
    expect.stringContaining("holds the context"),
    expect.stringContaining("holds the document's azb"),
  ]);
  const otherBuild = { ...action, context: { ...wanted.context, web_build: "wrong" } };
  expect(actionFailures([otherBuild], wanted)).toEqual(contextOnly);
  const leakedUser = { ...action, usr: { id: "deleted-block-id" } };
  expect(actionFailures([leakedUser], wanted)).toEqual([
    expect.stringContaining("names the user"),
    expect.stringContaining("holds the document's deleted-block-id"),
  ]);
});

test("report evidence counts only deliberate-delete actions, and rejects missing, repeated and off-consent actions", () => {
  const none = [expect.stringContaining("0 dispatch.editor")];
  const one = [expect.stringContaining("1 dispatch.editor")];
  const two = [expect.stringContaining("2 dispatch.editor")];
  expect(actionFailures([], wanted)).toEqual(none);
  expect(actionFailures([action, action], wanted)).toEqual(two);
  expect(actionFailures([action], { ...wanted, count: 0 })).toEqual(one);
  const others: RumRead[] = [
    { type: "view" },
    { action: { target: { name: "click" } }, type: "action" },
  ];
  expect(actionFailures([action, ...others], wanted)).toEqual([]);
  const click = { ...action, action: { ...action.action, type: "click" } };
  expect(actionFailures([click], wanted)).toEqual([expect.stringContaining("not a custom one")]);
});

test("fallback evidence requires the whole element and target lengths, not a delete context or an extra field", () => {
  const context = {
    case: "alignment-fallback",
    element_length: 1_000,
    target_length: 2_001,
    web_build: build,
  };
  const fallback = { ...wanted, context };
  expect(actionFailures([{ ...action, context }], fallback)).toEqual([]);
  expect(actionFailures([action], fallback)).toEqual(contextOnly);
  const shorter = { ...action, context: { ...context, target_length: 1_000 } };
  expect(actionFailures([shorter], fallback)).toEqual(contextOnly);
});

test("wire evidence reads a pasted element's fresh Yjs identity, kept logical id and later deletion", () => {
  const doc = new Y.Doc({ gc: false });
  try {
    const fragment = doc.getXmlFragment("prosemirror");
    const original = new Y.XmlElement("list_item");
    fragment.insert(0, [original]);
    original.setAttribute("blockId", "logical-item");
    const originalId = original._item?.id;
    if (originalId === undefined) throw new Error("the original element has no Yjs id");
    fragment.delete(0, 1);
    const before = Y.encodeStateVector(doc);
    const paste = new Y.XmlElement("list_item");
    fragment.insert(0, [paste]);
    paste.setAttribute("blockId", "logical-item");
    const pasteId = paste._item?.id;
    if (pasteId === undefined) throw new Error("the paste has no Yjs id");
    const pasted = Y.encodeStateAsUpdate(doc, before);
    const element = { blockId: "logical-item", client: pasteId.client, clock: pasteId.clock };
    expect(insertedElements(pasted)).toEqual([{ ...element, nodeName: "list_item" }]);
    expect(pasteId.clock).not.toBe(originalId.clock);
    expect(covers(structRanges(pasted), pasteId)).toBe(true);
    expect(covers(structRanges(pasted), originalId)).toBe(false);
    expect(deletesItem(pasted, pasteId)).toBe(false);
    const beforeDelete = Y.encodeStateVector(doc);
    fragment.delete(0, 1);
    const deletion = Y.encodeStateAsUpdate(doc, beforeDelete);
    const elsewhere = { client: pasteId.client + 1, clock: pasteId.clock };
    expect(insertedElements(deletion)).toEqual([]);
    expect(deletesItem(deletion, pasteId)).toBe(true);
    expect(deletesItem(deletion, elsewhere)).toBe(false);
  } finally {
    doc.destroy();
  }
});

test("wire evidence distinguishes a merged catch-up holding copy and fresh z from their separate frames", () => {
  const doc = new Y.Doc({ gc: false });
  try {
    const fragment = doc.getXmlFragment("prosemirror");
    const item = new Y.XmlElement("list_item");
    const text = new Y.XmlText();
    const frames: Uint8Array[] = [];
    doc.on("update", (update: Uint8Array) => {
      frames.push(update);
    });
    doc.transact(() => {
      fragment.insert(0, [item]);
      item.setAttribute("blockId", "copied-item");
      item.insert(0, [text]);
      text.insert(0, "ab");
    });
    text.insert(1, "z");
    const [copy, typed] = frames;
    if (copy === undefined || typed === undefined) throw new Error("no two updates");
    const [fresh] = insertedTexts(typed);
    const [element] = insertedElements(copy);
    if (fresh === undefined || element === undefined) throw new Error("no copy or fresh z");
    expect(fresh.text).toBe("z");
    expect(element.blockId).toBe("copied-item");
    expect(covers(structRanges(copy), fresh)).toBe(false);
    expect(covers(structRanges(typed), element)).toBe(false);
    const merged = Y.mergeUpdates([copy, typed]);
    expect(covers(structRanges(merged), fresh)).toBe(true);
    expect(covers(structRanges(merged), element)).toBe(true);
    expect(deletesItem(merged, fresh)).toBe(false);
    text.delete(1, 1);
    const deletion = frames.at(-1);
    if (deletion === undefined) throw new Error("the delete left no update");
    expect(deletesItem(deletion, fresh)).toBe(true);
  } finally {
    doc.destroy();
  }
});
