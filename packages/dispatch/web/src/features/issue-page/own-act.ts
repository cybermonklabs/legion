import { replaceEqualDeep } from "@tanstack/react-query";
import { createContext, useContext } from "react";

import type { DisplayTree } from "../../api/types";
import { compiledBlockSchema } from "../doc/schema";
import { decisionBlockOf } from "../issue/decision-text";
import { firstWordedBlock, wordsOf } from "../refs/tree-fragment";
import type { TreeNode } from "./issue-tree";
import { nodeWords } from "./outline-core";
import { rowSelectorOf } from "./tree-focus";
import { pathTo } from "./tree-fold";

/**
 * How a write a row makes tells the tree that draws the row that the reader acted on the row's
 * node: Keep calls it as its write lands, before the page draws the write's answer, with the
 * node's own `dispatch://` address (`TreeNode.reference`, which is the decision's `ref`). The tree
 * notes that node, and a read that then drops its row is the reader's own doing, so the focus
 * goes on to the nearest row rather than to the page's body (`IssueTree.tsx`'s `ownAct`). Outside
 * a tree nothing hears it. It is a file of its own: the tree imports the row's writes
 * (`DecisionActions.tsx`), so it cannot live in the tree's file, and the tree, not any one row,
 * is what gives it. An edit in a row's editor is noted by the tree itself, with the words the
 * edit left (`editWords`, `drawnWords`).
 */
export const NoteOwnAct = createContext<(reference: string) => void>(() => {});

/** What a row's write calls as it lands, with the address of the node it acted on. */
export function useNoteOwnAct(): (reference: string) => void {
  return useContext(NoteOwnAct);
}

/**
 * The note of the node the reader last acted on themselves, by its id, with the tree drawn as it
 * was noted (`root`): a read that drops that node's row is theirs (`IssueTree.tsx`'s `ownAct`). A
 * Keep of a decision notes the node as that tree draws it (`node`). An edit in a row's editor notes
 * the words it left in the row's block (`editWords`; a decision's own content's, for a decision's
 * block, `decisionOwnContent`), and the row it was made in, not yet `ended`. Each tree drawn after
 * it decides whether the note lasts (`noteAfterDraw`).
 */
export type OwnAct =
  | {
      readonly id: string;
      readonly kind: "keep";
      readonly node: TreeNode;
      readonly root: TreeNode;
    }
  | {
      readonly ended: boolean;
      readonly id: string;
      readonly kind: "edit";
      readonly root: TreeNode;
      readonly row: string;
      readonly words: string;
    };

/**
 * The note of the reader's own act once the tree drawn from `root` is drawn, `editingRow` the row
 * being edited then (`useNodeEditing.ts`'s `editing.row`): the note held to `root`, the note marked
 * `ended`, the note as it was, or none where it ends. The tree reads the note for a drop of its
 * node's row before it asks this (`IssueTree.tsx`'s `ownAct`), so the tree that ends a note can
 * still count such a drop as the reader's. A note is held to the last tree that kept it, so a
 * render of that same tree compares nothing, and a tree that draws the node nowhere ends it.
 *
 * A Keep's note lasts while each tree drawn draws its node as it was noted (`sameOwnFields`), so
 * another read that lands first - a comment, a read mark - leaves it for the Keep's own read. The
 * node is compared by its own fields, its children and their count left out, so a reply someone
 * else adds under it changes nothing.
 *
 * An edit's note follows decision 409. The note ends at the first tree that draws the node with
 * the words the edit left, or at the first tree drawn after the editing of its row ends, whichever
 * comes first. The row is how the tree tells that end (`editing.row`), and `ended` says it has
 * been seen. A tree's words are read by the rule the edit's own are read by (`drawnWords`). While
 * the reader edits the row, a tree that draws the node with other words keeps the note: a save
 * lands between two of the reader's keys, so the read that draws an earlier edit comes before the
 * one that drops the row. The tree that draws the edit's words is the edit's own read, so a drop in
 * a later tree - a version a collaborator wrote, another session's change - is not the reader's.
 * The edit's words may never be drawn: a collaborator's change to the block, saved before the read
 * of the reader's words, is drawn merged with them. So the editing's end bounds the note, or it
 * would last until the row left the tree and count any later drop of the row as the reader's. The
 * render that finds the editing of the row over marks the note `ended`, held to the tree drawn
 * then, and the next tree drawn ends it. That tree still reads the note for a drop, as the read of
 * the reader's last edit may come just after they leave the row. That errs in one narrow case,
 * which decision 409 accepts: a collaborator's change that drops the row in that one tree counts as
 * the reader's, and the focus moves on to the nearest row rather than to the page's body, which
 * loses the reader nothing.
 */
export function noteAfterDraw(
  noted: OwnAct | undefined,
  root: TreeNode,
  editingRow: string | undefined
): OwnAct | undefined {
  if (noted === undefined) return undefined;
  let held = noted;
  if (noted.root !== root) {
    if (noted.kind === "edit" && noted.ended) return undefined;
    const now = pathTo(root, noted.id)?.at(-1);
    if (now === undefined) return undefined;
    const lasts =
      noted.kind === "keep" ? sameOwnFields(noted.node, now) : drawnWords(now) !== noted.words;
    if (!lasts) return undefined;
    held = { ...noted, root };
  }
  return held.kind === "edit" && !held.ended && held.row !== editingRow
    ? { ...held, ended: true }
    : held;
}

/** Whether `after` draws the node `before` drew as it was, by its own fields: what it holds under
 *  it - its children, and their count (`held`) - is left out. Each read builds the whole tree
 *  anew, so the fields are compared by value, as TanStack Query compares two answers of a read
 *  (`replaceEqualDeep` gives back its first value where the second holds the same values). The
 *  tree keeps its note of a Keep while each tree it draws draws the noted node so
 *  (`noteAfterDraw`). */
function sameOwnFields(before: TreeNode, after: TreeNode): boolean {
  const own = { ...before, children: [], held: 0 };
  return replaceEqualDeep(own, { ...after, children: [], held: 0 }) === own;
}

/**
 * The words of a block as an edit leaves them and as a read draws them, by one rule: the block's
 * text, each text run joined to the one before it and a space wherever anything else stands
 * between two (`refs/tree-fragment.ts`'s `wordsOf`), with each run of white space made one space
 * and none left at either end. The block is the JSON of a ProseMirror node of the documents' one
 * schema: the editor's own block as `Node.toJSON` writes it, which the editor's hold reports an
 * edit with (`node-caret.ts`'s `holdEditsToBlock`), and the server's reading of the markdown the
 * block is stored as (`DisplayTree`, `drawnWords`). Both hold the words of a link and the address
 * of a `dispatch://` reference as they are stored: the editor draws a reference's title over the
 * address it holds (`@legion/proof-editor`'s `reference-decorations.ts`), and no drawing is in
 * either. No mark splits a word, as two marks may split a run on one side alone: the editor holds
 * the reader's own letters under an authorship mark (`proofAuthored`) the stored markdown does
 * not write, and an address typed out bare under no mark, which the server's reading links.
 */
function editWords(block: DisplayTree): string {
  return flatWords(wordsOf(block));
}

/**
 * The types of block a `decision` block admits after its own content, as the manifest this page
 * was built with names them (`BlockTypeSchema.parents`): the readings a decision closes with.
 */
const AFTER_DECISION_CONTENT: ReadonlySet<string> = new Set(
  compiledBlockSchema.types
    .filter((type) => type.parents?.includes("decision") === true)
    .map((type) => type.name)
);

/**
 * A decision's own content, by the one rule both sides of an edit's note read a decision by: the
 * blocks of its `decision` block, with the trailing run of blocks of the types it admits after
 * that content (`AFTER_DECISION_CONTENT`) left out, as the server leaves them out of the text the
 * decisions read answers (`pmdoc.TypedContent`). `tree` is the `decision` block itself, as the
 * row's editor holds it, its readings included (`node-caret.ts`'s `holdEditsToBlock`); that block
 * wrapped in a document, as the reference read reads the block's whole stored text
 * (`outline-core.ts`'s `addDocumentBlocks`); or its content already, as the decisions read sends
 * it (`decisionContent`). Each is taken to one shape, a `decision` block of that content alone,
 * whose words `editWords` reads.
 */
function decisionOwnContent(tree: DisplayTree): DisplayTree {
  const block = tree.type === "decision" ? tree : (decisionBlockOf(tree) ?? tree);
  const blocks = Array.isArray(block.content) ? (block.content as DisplayTree[]) : [];
  let end = blocks.length;
  while (end > 0 && AFTER_DECISION_CONTENT.has(blocks[end - 1]?.type ?? "")) end -= 1;
  return { content: blocks.slice(0, end), type: "decision" };
}

/**
 * The note of the reader's own edit in the row whose key is `row` (`tree-keys.ts`'s `rowKeyOf`),
 * among the rows `container` draws: the row's node, the words the edit left in the row's block
 * (`block`, read by `editWords`; a `decision` block by its own content, `decisionOwnContent`, as
 * a read draws it) and the tree or view drawn as the edit is noted (`root`). The outline and the
 * Spec view each note it at each edit of the reader's that changes the document
 * (`useNodeEditing.ts`'s `onOwnEdit`). Undefined where `container` draws no such row.
 */
export function editNote(
  container: HTMLElement | null,
  row: string,
  block: DisplayTree,
  root: TreeNode
): OwnAct | undefined {
  const id = container?.querySelector<HTMLElement>(rowSelectorOf(row))?.dataset.nodeId;
  if (id === undefined) return undefined;
  const words = editWords(block.type === "decision" ? decisionOwnContent(block) : block);
  return { ended: false, id, kind: "edit", root, row, words };
}

/**
 * The words a tree draws `node` with, by the rule an edit's are read by (`editWords`), for the
 * block an edit of the node's row holds (`useNodeEditing.ts`): the node's words as a reader reads
 * them (`outline-core.ts`'s `nodeWords`), the server's reading of them (`TreeNode.tree`), which for
 * a block of a document is the reading of the block's whole stored text. A node whose read sent
 * no reading - this page asks every read for one (`api/client.ts`'s `Dispatch-Trees`) - is read
 * from its words as that read holds them (`TreeNode.text`). A decision whose row holds its whole
 * `decision` block (`TreeNode.decisionBlock`) is read by its own content, as the edit of that
 * block is (`decisionOwnContent`): its heading and its body, the readings it closes with left
 * out as `pmdoc.TypedContent` leaves them, whether its reading is the decisions read's or the
 * reference read's. Any other decision whose read sent a reading is drawn with the words of the
 * first block of it that holds any (`refs/tree-fragment.ts`'s `firstWordedBlock`), the block its
 * one line is read from (`lineReading`). For a section a server of the release before read
 * (`withEntries`), that block is the decision's own heading, the block its row edits. The issue's
 * words join its key to its title, which no edit leaves, but the outline draws no row of the
 * issue, so no edit notes it.
 */
function drawnWords(node: TreeNode): string {
  if (node.type === "decision" && node.tree !== undefined) {
    if (node.decisionBlock === true) return editWords(decisionOwnContent(node.tree));
    const block = firstWordedBlock(node.tree);
    if (block !== undefined) return editWords(block);
  }
  return flatWords(nodeWords(node));
}

/** `words` with each run of white space made one space and none left at either end. */
function flatWords(words: string): string {
  return words.trim().replace(/\s+/g, " ");
}
