import { createContext } from "react";

/** No row: a control drawn outside an Inbox stands in no view a row could have left. */
const NO_ROWS_LEFT: ReadonlySet<string> = new Set();

/**
 * The rows the Inbox still draws after they left the view it shows, by row id: the row the
 * reading column or the reading view keeps for the reader's writing, and a drawer card the
 * reader's hand holds. A control that acts on the row as the view lists it - Dismiss or Move to
 * Inbox, Snooze, Mark read - would act on a row that is no longer there, so it draws nothing for
 * them, and the page says they left (`Inbox`'s `notices`).
 */
export const RowsLeftContext = createContext<ReadonlySet<string>>(NO_ROWS_LEFT);
