import {
  createContext,
  type ReactNode,
  useCallback,
  useContext,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import type { Actor, DisplayTree } from "../../api/types";
import type { TextSource } from "../refs/text-references";
import type { NodeType } from "./page-words";
import { VIEW_ROW } from "./tree-focus";

/**
 * What the reader's focus is on, which the panel draws the facts of.
 *
 * The tree moves the focus: `IssueTree` calls `useSetFocusedNode` on every move, and hands back
 * `undefined` when the focus leaves the tree for anywhere but Details, which leaves the issue
 * itself focused, so the panel draws the facts of something rather than an empty box.
 */
export interface FocusedNode {
  /** Who made it, where the model holds an author: the panel names them by the page's one rule
   *  for an author (`AgentText.author`), so a name the registry learns later reaches it too. */
  readonly author?: Actor;
  /** The node's own address inside the issue (`[data-node-id]`). */
  readonly id: string;
  /** The ask, comment or message the node is, by its own id, which its pin and its thread's
   *  resolve are written to (`outline-writer.ts`'s `conversationItem`); absent for every other
   *  node. */
  readonly item?: { readonly id: string; readonly kind: "ask" | "comment" | "message" };
  /** The node's own `dispatch://` address (`TreeNode.reference`), where the model gives it one:
   *  what references it is read under that address, in Details
   *  (`node-references/NodeReferences.tsx`). */
  readonly reference?: string;
  /** The record the node's words are, whose issue reads each role in them (`TreeNode.source`). */
  readonly source?: TextSource;
  /** How it stands, as the page's own word for that state, where its type has one. */
  readonly state?: string;
  /** The node's own words as the tree holds them (`TreeNode.text`), or an issue's title: the
   *  author's words, which the panel names the node by as every place that names a node by its
   *  one line does - projected by the shared plain-text projection, each reference in them read
   *  as its target's current name (R8), and the page's word for the node's kind where they hold
   *  none (`node-line.tsx`'s `useNodeLine`, `lineOrKindWord`). They are handed whole rather than
   *  as a line cut from them, since only a draw can read a reference's name. */
  readonly text: string;
  /** The server's reading of `text` (`TreeNode.tree`), where the node has one. */
  readonly tree?: DisplayTree;
  readonly type: NodeType;
}

const FocusedNodeContext = createContext<FocusedNode | undefined>(undefined);

const SetFocusedNodeContext = createContext<(node: FocusedNode | undefined) => void>(() => {});

const LastFocusedRowContext = createContext<() => HTMLElement | null>(() => null);

/**
 * Holds the focused node for one issue page, above the page itself: the tree sets it, and the
 * page reads it and hands it to the panel, whose facts are that node's, and to the preset row,
 * which draws the toolbar of the document holding it. Beside it, it keeps the row of the view the
 * focus was last in (`useLastFocusedRow`), which the focus going back to the issue itself, or out
 * to the Contents pane or the Outline sheet, does not clear.
 */
export function FocusedNodeProvider({ children }: { children: ReactNode }): ReactNode {
  const [focused, setFocused] = useState<FocusedNode | undefined>(undefined);
  // The row of the view the focus was last in, by the drawing itself: a check of the Verification
  // view is drawn under each statement it serves, each drawing under the check's one node id, and
  // the reader had one of them. Heard on the document, so every view's rows are heard alike, the
  // focus a key, a press or a landing gives one; kept in a ref, so a move of the focus draws
  // nothing. Heard from the layout of the provider's first commit, before any passive effect of
  // that commit gives a row the focus, starting from the row that holds it then, if any.
  const lastRow = useRef<HTMLElement | null>(null);
  useLayoutEffect(() => {
    lastRow.current = document.activeElement?.closest<HTMLElement>(VIEW_ROW) ?? null;
    const noted = (event: FocusEvent) => {
      const row =
        event.target instanceof Element ? event.target.closest<HTMLElement>(VIEW_ROW) : null;
      if (row !== null) lastRow.current = row;
    };
    document.addEventListener("focusin", noted, { capture: true });
    return () => document.removeEventListener("focusin", noted, { capture: true });
  }, []);
  const lastFocusedRow = useCallback(() => lastRow.current, []);
  return (
    <SetFocusedNodeContext.Provider value={setFocused}>
      <LastFocusedRowContext.Provider value={lastFocusedRow}>
        <FocusedNodeContext.Provider value={focused}>{children}</FocusedNodeContext.Provider>
      </LastFocusedRowContext.Provider>
    </SetFocusedNodeContext.Provider>
  );
}

/** What the focus is on, or `undefined` while nothing has taken it: the page then draws the
 *  issue's own facts, because a reader who is on no node is reading the issue. */
export function useFocusedNode(): FocusedNode | undefined {
  return useContext(FocusedNodeContext);
}

/** The row of the view the focus was last in, read when it is called: a row of the outline or of
 *  the view the stage draws (`tree-focus.ts`'s `VIEW_ROW`), the drawing itself, which may have
 *  left the page since; null while no row has taken the focus. The provider is drawn anew for
 *  each issue (`slots/providers.tsx`), so it never answers another issue's row. What the entry of
 *  the reader's history records of the row they had reads it (`readers-row-record.ts`): the
 *  Outline sheet and the Contents pane hold the focus as the reader presses their lines, after it
 *  left the row. */
export function useLastFocusedRow(): () => HTMLElement | null {
  return useContext(LastFocusedRowContext);
}

/** Moves the focus to `node`, or back to the issue itself with `undefined`. */
export function useSetFocusedNode(): (node: FocusedNode | undefined) => void {
  return useContext(SetFocusedNodeContext);
}
