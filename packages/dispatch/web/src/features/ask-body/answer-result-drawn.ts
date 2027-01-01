import { createContext } from "react";

/** Told by the card, while it draws the result of an answered ask, the time of the answer that
 *  result shows, and told null once it draws it no more: a page that lists the reader's answers
 *  beside the card leaves out a list that would only say the same. */
export const AnswerResultDrawn = createContext<((askId: string, at: string | null) => void) | null>(
  null
);
