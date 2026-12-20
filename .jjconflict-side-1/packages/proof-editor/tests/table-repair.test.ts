import { expect, test } from "bun:test";
import type { Node } from "@milkdown/kit/prose/model";
import type { EditorView } from "@milkdown/kit/prose/view";
import { yDocToProsemirrorJSON } from "y-prosemirror";
import { blockIdOf, createHeadlessProof } from "../src/lib-headless";
import { runTableAction, type TableItem } from "../src/table-commands";
import { documentTable, MARKED_CELL, placeInCell, tableContext } from "./table-actions";
import { type Room, withTwoEditors } from "./two-editors";

const TWO_BODY_ROWS = `Peer\n\n| H1 | H2 |\n| --- | :---: |\n| ${MARKED_CELL} | A2 |\n| B1 | B2 |`;

function pick(view: EditorView, row: number, col: number, item: TableItem): void {
  placeInCell(view, row, col);
  expect(runTableAction(view, tableContext(view), item)).toBe(true);
}

function observe(room: Room) {
  const { observer, observerDoc } = room;
  if (!observer || !observerDoc) throw new Error("expected a third editor in the room");
  expect(observer.view.editable).toBe(false);
  const sent: Uint8Array[] = [];
  observerDoc.on("update", (update, _origin, _doc, transaction) => {
    if (transaction.local) sent.push(update);
  });
  return { view: observer.view, sent, doc: observerDoc };
}

async function expectReplicas(room: Room, tableId: string | null): Promise<Node> {
  const { schema } = await createHeadlessProof();
  const observer = room.observer;
  const observerDoc = room.observerDoc;
  if (!observer || !observerDoc) throw new Error("expected a third editor in the room");
  const server = schema.nodeFromJSON(yDocToProsemirrorJSON(room.server));
  server.check();
  const expected = server.toJSON();
  for (const view of [room.alice, room.bob, observer.view]) {
    expect(view.state.doc.toJSON()).toEqual(expected);
  }
  for (const doc of [room.aliceDoc, room.bobDoc, observerDoc, room.server]) {
    const contents = yDocToProsemirrorJSON(doc);
    expect(contents).toEqual(yDocToProsemirrorJSON(room.server));
    const table = contents.content.find((child: { type: string }) => child.type === "table");
    if (tableId === null) expect(table).toBeUndefined();
    else expect(table?.attrs?.blockId).toBe(tableId);
  }
  return server;
}

async function settle({ sync }: Room): Promise<void> {
  sync();
  await Promise.resolve();
  sync();
}

for (const [row, observerAccess] of [
  ["T1", "comment"],
  ["T2", "read"],
] as const) {
  test(`${row}: concurrent deletes of the last two body rows keep the table with ${observerAccess} access in the room`, async () => {
    await withTwoEditors(
      TWO_BODY_ROWS,
      async (room) => {
        const reader = observe(room);
        const original = documentTable(room.alice.state.doc);
        const tableId = blockIdOf(original);
        expect(tableId).not.toBeNull();
        pick(room.alice, 1, 0, "delete-row");
        pick(room.bob, 2, 0, "delete-row");
        await settle(room);
        const repaired = documentTable(await expectReplicas(room, tableId));
        expect(
          repaired.firstChild?.eq(repaired.type.schema.nodeFromJSON(original.child(0).toJSON()))
        ).toBe(true);
        expect(repaired.childCount).toBeGreaterThan(1);
        for (const body of repaired.children.slice(1)) {
          expect(body.type.name).toBe("table_row");
          expect(body.children.map((cell) => [cell.textContent, cell.attrs.alignment])).toEqual(
            original.child(0).children.map((cell) => ["", cell.attrs.alignment])
          );
        }
        expect(reader.sent).toHaveLength(0);
      },
      { observerAccess }
    );
  });
}

test("T3: concurrent deletes of the last two columns remove the table", async () => {
  await withTwoEditors(
    TWO_BODY_ROWS,
    async (room) => {
      const reader = observe(room);
      pick(room.alice, 1, 0, "delete-column");
      pick(room.bob, 1, 1, "delete-column");
      await settle(room);
      const server = await expectReplicas(room, null);
      expect(server.children.map((child) => child.textContent)).toEqual(["Peer"]);
      expect(reader.sent).toHaveLength(0);
    },
    { observerAccess: "read" }
  );
});

test("T4: a comment-only reader does not repair a header-only table or write to Yjs", async () => {
  await withTwoEditors(
    TWO_BODY_ROWS,
    async (room) => {
      const reader = observe(room);
      const tableId = blockIdOf(documentTable(room.alice.state.doc));
      expect(tableId).not.toBeNull();
      pick(room.alice, 1, 0, "delete-row");
      pick(room.bob, 2, 0, "delete-row");
      room.sync();
      // The editable views have appended their local repairs, but the queued Yjs writes haven't run.
      expect(documentTable(room.alice.state.doc).childCount).toBeGreaterThan(1);
      expect(documentTable(reader.view.state.doc).childCount).toBe(1);
      expect(yDocToProsemirrorJSON(reader.doc).content[1].type).toBe("table");
      expect(reader.sent).toHaveLength(0);
      await Promise.resolve();
      room.sync();
      await expectReplicas(room, tableId);
      expect(reader.sent).toHaveLength(0);
    },
    { observerAccess: "comment" }
  );
});

test("T5: a header delete concurrent with a body row delete saves a valid table", async () => {
  await withTwoEditors(
    TWO_BODY_ROWS,
    async (room) => {
      const reader = observe(room);
      const tableId = blockIdOf(documentTable(room.alice.state.doc));
      expect(tableId).not.toBeNull();
      pick(room.alice, 0, 0, "delete-row");
      pick(room.bob, 2, 0, "delete-row");
      await settle(room);
      const repaired = documentTable(await expectReplicas(room, tableId));
      expect(repaired.firstChild?.children.map((cell) => cell.textContent)).toEqual([
        "A1 Q1",
        "A2",
      ]);
      expect(repaired.childCount).toBeGreaterThan(1);
      expect(reader.sent).toHaveLength(0);
    },
    { observerAccess: "read" }
  );
});

test("T6: header promotion keeps both marks and the concurrent edit in the second body row", async () => {
  await withTwoEditors(
    TWO_BODY_ROWS,
    async (room) => {
      const reader = observe(room);
      const original = documentTable(room.alice.state.doc);
      const tableId = blockIdOf(original);
      expect(tableId).not.toBeNull();
      pick(room.alice, 0, 0, "delete-row");
      let at = -1;
      room.bob.state.doc.descendants((node, pos) => {
        if (node.isTextblock && node.textContent === "B1") at = pos + 3;
      });
      expect(at).toBeGreaterThan(0);
      room.bob.dispatch(room.bob.state.tr.insertText(" kept", at));
      await settle(room);
      const repaired = documentTable(await expectReplicas(room, tableId));
      const header = repaired.child(0);
      expect(header.type.name).toBe("table_header_row");
      expect(header.children.map((cell) => cell.content.toJSON())).toEqual(
        original.child(1).children.map((cell) => cell.content.toJSON())
      );
      expect(
        header
          .child(0)
          .child(0)
          .children.flatMap((inline) => inline.marks.map((mark) => [mark.type.name, mark.attrs.id]))
      ).toEqual([
        ["proofComment", "comment-a1"],
        ["dispatchAsk", "ask-a1"],
      ]);
      expect(header.children.map((cell) => cell.attrs.alignment)).toEqual(
        original.child(0).children.map((cell) => cell.attrs.alignment)
      );
      const edited = repaired.children
        .slice(1)
        .flatMap((row) => row.children)
        .find((cell) => cell.textContent.startsWith("B1"));
      expect(edited?.textContent).toBe("B1 kept");
      expect(reader.sent).toHaveLength(0);
    },
    { observerAccess: "read" }
  );
});
