import { expect, test } from "bun:test";
import { Y } from "@legion/proof-editor/sync-wire";
import {
  createEncoder,
  toUint8Array,
  writeVarString,
  writeVarUint,
  writeVarUint8Array,
} from "lib0/encoding";

import { fixture } from "../../web/src/__tests__/pmdoc-fixtures";
import { decodeFrame, type WireFrame } from "../witness/doc-wire";
import { contentUpdates, docOf, pendingIn, treeOf } from "../witness/shadow";

/** A held update frame, encoded as the browser's Hocuspocus provider sends it. */
function held(update: Uint8Array, at = 1): WireFrame {
  const encoder = createEncoder();
  writeVarString(encoder, "the-document");
  writeVarUint(encoder, 0);
  writeVarUint(encoder, 2);
  writeVarUint8Array(encoder, update);
  const bytes = Buffer.from(toUint8Array(encoder));
  return {
    at,
    bytes: bytes.toString("base64"),
    connection: "A#1",
    direction: "out",
    frame: decodeFrame(bytes),
    page: "A",
    phase: "held",
  };
}

/** The update one local transaction emits, including its authored-mark formatting. */
function changed(doc: Y.Doc, change: () => void): Uint8Array {
  const updates: Uint8Array[] = [];
  const remember = (update: Uint8Array) => updates.push(update);
  doc.on("update", remember);
  try {
    doc.transact(change);
    return Y.mergeUpdates(updates);
  } finally {
    doc.off("update", remember);
  }
}

function baseline(name: string): Uint8Array {
  return new Uint8Array(Buffer.from(fixture(name).yjs_update_v1_b64, "base64"));
}

/** Finds a fixture element without rebuilding its ids or its text. */
function element(doc: Y.Doc, name: string): Y.XmlElement {
  const visit = (children: readonly unknown[]): Y.XmlElement | undefined => {
    for (const child of children) {
      if (!(child instanceof Y.XmlElement)) continue;
      if (child.nodeName === name) return child;
      const found = visit(child.toArray());
      if (found !== undefined) return found;
    }
    return undefined;
  };
  const found = visit(doc.getXmlFragment("prosemirror").toArray());
  if (found === undefined) throw new Error(`the fixture holds no ${name}`);
  return found;
}

test("the content barrier keeps a formatted insert despite later empty Yjs cleanup transactions", () => {
  const seed = baseline("witness-L-checked-heading-only");
  const writer = docOf([seed]);
  const replay = docOf([seed]);
  try {
    const text = element(writer, "paragraph").get(0);
    if (!(text instanceof Y.XmlText)) throw new Error("the first paragraph has no text");
    const typed = changed(writer, () => {
      text.insert(text.length, "KEPT", {
        proofAuthored: JSON.stringify({ by: "human:alice", id: null }),
      });
    });
    const sizes: number[] = [];
    replay.on("afterTransaction", (transaction: Y.Transaction) =>
      sizes.push(transaction.changed.size)
    );
    Y.applyUpdate(replay, typed);
    expect(sizes.some((size) => size > 0)).toBe(true);
    expect(sizes.at(-1)).toBe(0);
    expect(contentUpdates(seed, [held(typed)])).toEqual([typed]);
    expect(contentUpdates(seed, [held(seed, 0), held(typed)])).toEqual([typed]);
    expect(treeOf(replay)).toEqual(treeOf(writer));
  } finally {
    writer.destroy();
    replay.destroy();
  }
});

test("empty sync replies, repeated state and derived attributes alone do not open the content barrier", () => {
  const seed = baseline("witness-L-checked-heading-only");
  const writer = docOf([seed]);
  const empty = new Y.Doc();
  try {
    const derived = changed(writer, () => element(writer, "heading").setAttribute("id", "derived"));
    expect(contentUpdates(seed, [])).toEqual([]);
    expect(contentUpdates(seed, [held(Y.encodeStateAsUpdate(empty))])).toEqual([]);
    expect(contentUpdates(seed, [held(seed)])).toEqual([]);
    expect(contentUpdates(seed, [held(derived)])).toEqual([]);
  } finally {
    writer.destroy();
    empty.destroy();
  }
});

test("a deletion-only table update opens the barrier and a repeated frame adds no second update", () => {
  const seed = baseline("witness-T-header-delete-type");
  const writer = docOf([seed]);
  try {
    const removed = changed(writer, () => element(writer, "table").delete(0, 1));
    const frame = held(removed);
    expect(frame.frame).toMatchObject({ kind: "sync", payload: { inserts: [] } });
    expect(contentUpdates(seed, [frame, held(removed, 2)])).toEqual([removed]);
  } finally {
    writer.destroy();
  }
});

test("content keeps the derived update whose client clocks it depends on", () => {
  const seed = baseline("witness-L-checked-heading-only");
  const writer = docOf([seed]);
  let merged: Y.Doc | undefined;
  try {
    const derived = changed(writer, () => element(writer, "heading").setAttribute("id", "derived"));
    const text = element(writer, "paragraph").get(0);
    if (!(text instanceof Y.XmlText)) throw new Error("the first paragraph has no text");
    const typed = changed(writer, () => text.insert(text.length, "KEPT"));
    const updates = contentUpdates(seed, [held(derived), held(typed, 2)]);
    expect(updates).toEqual([derived, typed]);
    merged = docOf([seed, ...updates]);
    expect(pendingIn(merged)).toBe(false);
    expect(treeOf(merged)).toEqual(treeOf(writer));
  } finally {
    merged?.destroy();
    writer.destroy();
  }
});
