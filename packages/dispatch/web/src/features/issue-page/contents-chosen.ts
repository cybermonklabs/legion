import { createContext, useContext } from "react";

/**
 * What closes the Outline sheet when a control inside it acts (`contents-frame.tsx` provides it),
 * optionally running `after` once the sheet has closed and returned focus to its opener. Outside
 * the sheet - in the Contents pane or the desktop view row - it leaves nothing to close and runs
 * `after` at once. It is a file of its own, importing no slot, because `slots/contents.tsx` calls
 * it and `contents-frame.tsx` draws that slot.
 */
export const ContentsChosen = createContext<(after?: () => void) => void>((after) => {
  after?.();
});

/** Closes the Outline sheet this control stands in, running `after` once the sheet has closed;
 *  outside the sheet, runs `after` immediately (or does nothing when omitted). */
export function useContentsChosen(): (after?: () => void) => void {
  return useContext(ContentsChosen);
}
