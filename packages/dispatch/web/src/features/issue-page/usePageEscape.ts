import { type RefObject, useRef } from "react";
import { useLocation } from "react-router-dom";

import type { IssueTabRowProps } from "../issue/issue-tab-list";
import { type IssueTab, parseIssuePath } from "../refs/page-routes";
import { useKeymap } from "../shell/keymap";

const PANEL = '[role="tabpanel"]';

/** The views that show a part of the conversation. */
const PARTS: ReadonlySet<IssueTab> = new Set(["spec", "verification", "decisions", "plan"]);

/**
 * The last steps of Escape: from an opened document to the list of documents, from a part of the
 * conversation to the whole. The head, Details and the navigation keep their own Escape.
 */
export function usePageEscape<Row extends HTMLElement>({
  activeTab,
  onBeforeTabChange,
  onSelect,
}: Pick<IssueTabRowProps, "activeTab" | "onBeforeTabChange" | "onSelect">): RefObject<Row | null> {
  const row = useRef<Row>(null);
  const { pathname, search } = useLocation();
  const inDocument =
    activeTab === "artifacts" && parseIssuePath(pathname, search)?.kind === "artifact";
  const inPart = PARTS.has(activeTab);
  useKeymap("issue", [
    {
      effect: "moves the reader",
      id: "step-back",
      keys: "Escape",
      label: "Close the opened document, or go back to the whole conversation",
      palette: false,
      run: () => {
        if (inDocument) return onSelect("artifacts");
        onBeforeTabChange();
        onSelect("conversation");
      },
      when: () => {
        if (!inDocument && !inPart) return false;
        const focused = document.activeElement;
        return (
          focused === null ||
          focused === document.body ||
          focused.closest(PANEL) !== null ||
          row.current?.contains(focused) === true
        );
      },
    },
  ]);
  return row;
}
