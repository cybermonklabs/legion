import { createContext, useContext } from "react";

/** The Element Timing mark of a card whose byline is its view's first screen (`lib/first-load.ts`):
 *  the Conversation tab gives its first drawn card `issue-panel-content`, and every other card,
 *  and every card outside that tab, has none. */
export const TurnFirstScreen = createContext<string | undefined>(undefined);

/** The attribute a card's byline box carries: the box that holds the byline's text, which
 *  Chromium names in the text's paint entry. */
export function useTurnFirstScreen(): { elementtiming?: string } {
  const mark = useContext(TurnFirstScreen);
  return mark === undefined ? {} : { elementtiming: mark };
}
