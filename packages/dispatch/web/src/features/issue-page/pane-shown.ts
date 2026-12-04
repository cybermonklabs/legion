import { createContext, useContext } from "react";

/**
 * Whether the Contents pane that holds the caller is shown (`contents-frame.tsx` provides it):
 * false while the pane stands hidden under a view that draws none, in the document with its
 * layout kept, and true everywhere else, the Outline sheet and every part of the page outside the
 * pane included. Each hook inside the pane that observes, listens or schedules work reads it, does
 * none while it is false, and starts again as the pane shows: the lists' reading of their width
 * (`one-line.ts`'s `useOneLineBox`), the Contents list's chunks (`useRowChunks.ts`) and its
 * scroller's placing (`IssueContents.tsx`'s `useScrollerPlace`). It is a file of its own,
 * importing nothing of the page, because those hooks serve the views' lists as well as the pane's.
 */
export const PaneShown = createContext(true);

/** Whether the Contents pane that holds the caller is shown (`PaneShown`): true outside it. */
export function usePaneShown(): boolean {
  return useContext(PaneShown);
}
