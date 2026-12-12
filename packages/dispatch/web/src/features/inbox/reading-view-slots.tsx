import { createContext } from "react";

/** `true` inside a phone's reading view (`PhoneReadingView`), which sets it around the open
 *  item, and null everywhere else. Its readers - the card, its heads and the pane's frame - ask
 *  only whether it is set, to draw the item as that view needs it, so the value is a bare `true`
 *  and carries nothing else. */
export const ReadingViewSlotsContext = createContext<true | null>(null);
