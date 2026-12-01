import { createContext, type ReactNode, useContext } from "react";

/** No plain line is read in the render that draws it unless a host says so (`HeadlineNow`), so
 *  every other caller of the projection reads its line as it always has. */
const HeadlineNowContext = createContext(false);

/** Whether the caller's plain line is read in the render that draws it (`HeadlineNow`). */
export function useHeadlineNow(): boolean {
  return useContext(HeadlineNowContext);
}

/** Declares that every plain line drawn inside must hold its place in the commit that first draws
 *  it: a block chip held invisible until the names read names its target (`NodeRow.tsx`'s
 *  `HeldChipName`, `held-chip-lines.tsx`). Where the engine has loaded, `usePlainHeadline` reads
 *  such a line in the render (`headlineNow`), so a layout effect of that commit - the landing on
 *  the row an address names (`IssueTree.tsx`'s `landOnRow`) - reads the box the page paints. */
export function HeadlineNow({ children }: { children: ReactNode }): ReactNode {
  return <HeadlineNowContext.Provider value={true}>{children}</HeadlineNowContext.Provider>;
}
