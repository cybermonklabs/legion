import type { Actor, DisplayTree } from "../../api/types";
import type { TextSource } from "../refs/text-references";
import type { AssembledTree, TreeRow } from "./assemble";
import { underAddress } from "./tree-lines";
import { stateWord } from "./tree-words";

export interface FocusedNode {
  readonly author?: Actor;
  readonly id: string;
  readonly item?: { readonly id: string; readonly kind: "ask" | "comment" | "message" };
  readonly reference?: string;
  readonly source?: TextSource;
  readonly state?: string;
  readonly text: string;
  readonly tree?: DisplayTree;
  readonly type: string;
}

export type OnRowFocus = (row: FocusedNode | undefined, to?: EventTarget | null) => void;

function typeOf(row: TreeRow): string {
  switch (row.kind) {
    case "question":
      return "ask";
    case "answer":
      return "decision";
    case "post":
      return row.node.kind;
    default:
      return row.kind;
  }
}

export function focusedRowOf(
  issueKey: string,
  tree: AssembledTree,
  row: TreeRow
): FocusedNode | undefined {
  const address = underAddress(issueKey, row.id, tree);
  if (address === undefined) return undefined;
  const { kind, id } = row.node;
  const state = stateWord(row.kind, row.state);
  return {
    ...(row.by === undefined ? {} : { author: row.by }),
    id: address,
    ...(kind === "ask" || kind === "comment" || kind === "message" ? { item: { id, kind } } : {}),
    reference: address,
    ...(state === "" ? {} : { state }),
    text: row.text,
    ...(row.tree === undefined ? {} : { tree: row.tree }),
    type: typeOf(row),
  };
}
