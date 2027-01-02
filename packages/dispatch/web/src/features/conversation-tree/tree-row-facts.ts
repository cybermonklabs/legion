import { useEffect, useRef } from "react";
import { type FocusedNode, useSetFocusedNode, watchFocusLeaving } from "../issue-page/focused-node";
import { NODE_STATE_WORDS, NODE_TYPE_NAMES, type NodeType } from "../issue-page/page-words";
import { textSourceOf } from "../refs/text-references";
import type { AssembledTree } from "./assemble";
import type { ConversationNode } from "./conversation-wire";
import { ROW_ATTRIBUTE } from "./row-name";
import { rowReference } from "./tree-reference";

function isNodeType(kind: string): kind is NodeType {
  return Object.hasOwn(NODE_TYPE_NAMES, kind);
}

function isAskState(state: string): state is keyof typeof NODE_STATE_WORDS.ask {
  return Object.hasOwn(NODE_STATE_WORDS.ask, state);
}

function askState(node: ConversationNode): string {
  const ended = node.resolution?.kind;
  if (ended !== undefined && isAskState(ended)) return NODE_STATE_WORDS.ask[ended];
  return node.answer === undefined ? NODE_STATE_WORDS.ask.open : NODE_STATE_WORDS.ask.answered;
}

function focusedNodeOf(node: ConversationNode, issueKey: string): FocusedNode | undefined {
  if (!isNodeType(node.kind)) return undefined;
  const item = node.kind === "ask" || node.kind === "comment" ? node.kind : undefined;
  const author = node.author[0];
  const reference = rowReference(node, issueKey);
  const source = item === undefined ? undefined : textSourceOf(item, node.id, issueKey, undefined);
  const tree = node.text_tree;
  return {
    ...(author === undefined ? {} : { author }),
    id: node.id,
    ...(item === undefined ? {} : { item: { id: node.id, kind: item } }),
    ...(reference === undefined ? {} : { reference }),
    ...(source === undefined ? {} : { source }),
    ...(item === "ask" ? { state: askState(node) } : {}),
    text: node.text,
    ...(tree === undefined ? {} : { tree }),
    type: node.kind,
  };
}

export function useTreeRowFacts(
  list: HTMLElement | null,
  tree: AssembledTree,
  issueKey: string
): void {
  const setFocusedNode = useSetFocusedNode();
  const treeNow = useRef(tree);
  treeNow.current = tree;
  const shown = useRef<{ row: string; node: ConversationNode } | undefined>(undefined);
  useEffect(() => {
    const held = shown.current;
    const row = held === undefined ? undefined : tree.rows.get(held.row);
    if (held === undefined || row === undefined || row.node === held.node) return;
    shown.current = { node: row.node, row: held.row };
    setFocusedNode(focusedNodeOf(row.node, issueKey));
  }, [issueKey, setFocusedNode, tree]);
  useEffect(() => {
    if (list === null) return undefined;
    const listening = new AbortController();
    const letGo = () => {
      if (shown.current === undefined) return;
      shown.current = undefined;
      setFocusedNode(undefined);
    };
    list.addEventListener(
      "focusin",
      (event) => {
        const at =
          event.target instanceof Element ? event.target.closest(`[${ROW_ATTRIBUTE}]`) : null;
        const id = at?.getAttribute(ROW_ATTRIBUTE);
        const row = id == null ? undefined : treeNow.current.rows.get(id);
        if (id == null || row === undefined) return;
        shown.current = { node: row.node, row: id };
        setFocusedNode(focusedNodeOf(row.node, issueKey));
      },
      { signal: listening.signal }
    );
    watchFocusLeaving(list, (to) => list.contains(to), letGo, listening.signal);
    return () => {
      listening.abort();
      letGo();
    };
  }, [issueKey, list, setFocusedNode]);
}
