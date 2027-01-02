import { expect, test } from "bun:test";
import type { FolderV2 as Folder } from "@legion/contracts/dispatch-api-v2";
import {
  buildFolderTree,
  counted,
  folderChain,
  folderPath,
  matchingRows,
  movedFoldersOf,
  moveTargets,
  plannedMove,
  rowsOf,
  type Selection,
  selectionNow,
} from "./folder-tree";

function folder(id: string, name: string, parent: string | null, documents: string[] = []): Folder {
  return {
    created_at: "2026-12-01T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    documents,
    id,
    issue_key: "CORE-1",
    name,
    parent_id: parent,
    project: "CORE",
  };
}

const doc = (id: string, name = id, kind = "doc") => ({ id, kind, name });

const FOLDERS = [
  folder("f-notes", "notes", null, ["d-2"]),
  folder("f-archive", "Archive", null, ["d-4", "d-3"]),
  folder("f-old", "old", "f-archive", ["d-5"]),
  folder("f-b", "beta", "f-archive"),
];

const DOCUMENTS = ["d-1", "d-2", "d-3", "d-4", "d-5", "d-6"].map((id) => doc(id));

test("each folder holds the folders and documents filed in it, folders first by name, documents in the list's order", () => {
  const tree = buildFolderTree(FOLDERS, DOCUMENTS);
  expect(rowsOf(tree).map((row) => row.id)).toEqual(["f-archive", "f-notes", "d-1", "d-6"]);
  const archive = tree.node("f-archive");
  expect(archive === undefined ? [] : rowsOf(archive).map((row) => row.id)).toEqual([
    "f-b",
    "f-old",
    "d-3",
    "d-4",
  ]);
  expect(tree.node("f-old")?.depth).toBe(2);
  expect(tree.order.map((node) => node.id)).toEqual(["f-archive", "f-b", "f-old", "f-notes"]);
});

test("a folder names its path and its chain from the top", () => {
  const tree = buildFolderTree(FOLDERS, DOCUMENTS);
  const old = tree.node("f-old") ?? null;
  expect(folderPath(old)).toEqual(["Archive", "old"]);
  expect(folderChain(old)).toEqual(["f-archive", "f-old"]);
  expect(tree.folderOf("d-5")?.id).toBe("f-old");
  expect(tree.folderOf("d-1")).toBeNull();
});

test("a folder whose parent is gone stands at the top, a loop is cut, and an id no document has is ignored", () => {
  const tree = buildFolderTree(
    [
      folder("a", "a", "b"),
      folder("b", "b", "a"),
      folder("orphan", "orphan", "gone", ["missing", "d-1"]),
    ],
    [doc("d-1")]
  );
  expect(tree.folders.map((node) => node.id)).toEqual(["a", "b", "orphan"]);
  expect(tree.node("orphan")?.documents.map(({ id }) => id)).toEqual(["d-1"]);
  expect(tree.documents).toEqual([]);
});

test("the chooser offers the top first, then each folder by path, without moved folders and the folders inside them", () => {
  const tree = buildFolderTree(FOLDERS, DOCUMENTS);
  expect(moveTargets(tree, new Set(["f-archive"]))).toEqual([
    { id: null, path: [] },
    { id: "f-notes", path: ["notes"] },
  ]);
  expect(moveTargets(tree, new Set()).map(({ path }) => path.join("/"))).toEqual([
    "",
    "Archive",
    "Archive/beta",
    "Archive/old",
    "notes",
  ]);
});

test("the filter draws matching folders and the listed documents as one flat list in the tree's order", () => {
  const tree = buildFolderTree(FOLDERS, [doc("d-5"), doc("d-1")]);
  expect(matchingRows(tree, "ol").map((row) => row.id)).toEqual(["f-old", "d-5", "d-1"]);
});

test("a move sends each selected item that is not already at the destination", () => {
  const tree = buildFolderTree(FOLDERS, DOCUMENTS);
  const selection: Selection = new Map([
    ["d-2", "document"],
    ["d-1", "document"],
    ["f-old", "folder"],
    ["f-b", "folder"],
  ]);
  expect(plannedMove(tree, selection, "f-notes")).toEqual({
    documents: ["d-1"],
    folders: ["f-old", "f-b"],
  });
  expect(plannedMove(tree, selection, null)).toEqual({
    documents: ["d-2"],
    folders: ["f-old", "f-b"],
  });
  expect(plannedMove(tree, selection, "f-archive")).toEqual({
    documents: ["d-2", "d-1"],
    folders: [],
  });
  expect(counted(selection)).toEqual({ documents: 2, folders: 2 });
  expect([...movedFoldersOf(selection)]).toEqual(["f-old", "f-b"]);
});

test("a selected folder or document that is gone leaves the selection", () => {
  const tree = buildFolderTree(FOLDERS, DOCUMENTS);
  const selection: Selection = new Map([
    ["d-1", "document"],
    ["d-9", "document"],
    ["f-gone", "folder"],
    ["f-old", "folder"],
  ]);
  expect([...selectionNow(selection, tree, new Set(DOCUMENTS.map(({ id }) => id))).keys()]).toEqual(
    ["d-1", "f-old"]
  );
  const same: Selection = new Map([["d-1", "document"]]);
  expect(selectionNow(same, tree, new Set(["d-1"]))).toBe(same);
});

test("a list of 658 documents in 40 folders four levels deep builds its tree once", () => {
  const folders: Folder[] = [];
  for (let index = 0; index < 40; index += 1) {
    const parent = index < 10 ? null : `f-${index - 10}`;
    folders.push(folder(`f-${index}`, `folder ${index}`, parent));
  }
  const documents = Array.from({ length: 658 }, (_, index) => doc(`d-${index}`));
  const filed = folders.map((each, index) => ({
    ...each,
    documents: documents.filter((_, at) => at % 41 === index).map(({ id }) => id),
  }));
  const started = performance.now();
  const tree = buildFolderTree(filed, documents);
  expect(performance.now() - started).toBeLessThan(200);
  expect(Math.max(...tree.order.map((node) => node.depth))).toBe(4);
  const filedCount = tree.order.reduce((sum, node) => sum + node.documents.length, 0);
  expect(filedCount + tree.documents.length).toBe(658);
});
