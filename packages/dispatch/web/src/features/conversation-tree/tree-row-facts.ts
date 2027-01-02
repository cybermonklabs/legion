import { useEffect, useRef } from "react";
import { type FocusedNode, useSetFocusedNode } from "../issue-page/focused-node";
import { DETAILS_OR_PHONE_THREAD } from "../issue-page/margin-slot";
import { NODE_STATE_WORDS, NODE_TYPE_NAMES, type NodeType } from "../issue-page/page-words";
import { PAGE_FOOT_ATTRIBUTE } from "../refs/page-foot";
import { buildDispatchReference } from "../refs/routes";
import { textSourceOf } from "../refs/text-references";
import type { AssembledTree, TreeRow } from "./assemble";
import type { ConversationNode } from "./conversation-wire";
import { ROW_ATTRIBUTE } from "./row-name";

const PAGE_FOOT = `[${PAGE_FOOT_ATTRIBUTE}]`;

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

function referenceOf(row: TreeRow, issueKey: string): string | undefined {
  const { id, kind } = row.node;
  if (kind === "ask" || kind === "comment") {
    return buildDispatchReference({ id, key: issueKey, kind });
  }
  return row.address;
}

export function focusedNodeOfRow(row: TreeRow, issueKey: string): FocusedNode | undefined {
  const { node } = row;
  if (!isNodeType(node.kind)) return undefined;
  const item = node.kind === "ask" || node.kind === "comment" ? node.kind : undefined;
  const author = node.author[0];
  const reference = referenceOf(row, issueKey);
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

function inside(box: Element, target: EventTarget | null): boolean {
  return target instanceof Node && box.contains(target);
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
    setFocusedNode(focusedNodeOfRow(row, issueKey));
  }, [issueKey, setFocusedNode, tree]);
  useEffect(() => {
    if (list === null) return undefined;
    const listening = new AbortController();
    let inFoot: AbortController | undefined;
    const letGo = () => {
      if (shown.current === undefined) return;
      shown.current = undefined;
      setFocusedNode(undefined);
    };
    const keep = (to: EventTarget | null) => {
      inFoot?.abort();
      if (inside(list, to)) return;
      if (to instanceof Element && to.closest(DETAILS_OR_PHONE_THREAD) !== null) return;
      const foot = to instanceof Element ? to.closest<HTMLElement>(PAGE_FOOT) : null;
      if (foot === null) {
        letGo();
        return;
      }
      const watch = new AbortController();
      inFoot = watch;
      foot.addEventListener(
        "focusout",
        (event) => {
          const next = event.relatedTarget;
          if (inside(foot, next)) return;
          if (next !== null) {
            keep(next);
            return;
          }
          queueMicrotask(() => {
            const settled = document.activeElement;
            if (!watch.signal.aborted && !inside(foot, settled)) keep(settled);
          });
        },
        { signal: watch.signal }
      );
    };
    list.addEventListener(
      "focusin",
      (event) => {
        inFoot?.abort();
        const at =
          event.target instanceof Element ? event.target.closest(`[${ROW_ATTRIBUTE}]`) : null;
        const id = at?.getAttribute(ROW_ATTRIBUTE);
        const row = id == null ? undefined : treeNow.current.rows.get(id);
        if (id == null || row === undefined) return;
        shown.current = { node: row.node, row: id };
        setFocusedNode(focusedNodeOfRow(row, issueKey));
      },
      { signal: listening.signal }
    );
    list.addEventListener("focusout", (event) => keep(event.relatedTarget), {
      signal: listening.signal,
    });
    return () => {
      listening.abort();
      inFoot?.abort();
      letGo();
    };
  }, [issueKey, list, setFocusedNode]);
}
