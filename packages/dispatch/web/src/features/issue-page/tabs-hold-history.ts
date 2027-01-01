import { createContext, useContext } from "react";

const TabsHoldHistory = createContext(false);

/** Says that the page has an Activity and a Collaborators tab of its own, so their addresses and
 *  their chords are the tabs' and open nothing in Details. */
export const TabsHoldHistoryProvider = TabsHoldHistory.Provider;

export function useTabsHoldHistory(): boolean {
  return useContext(TabsHoldHistory);
}
