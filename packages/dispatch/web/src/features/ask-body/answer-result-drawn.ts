import { createContext } from "react";

/** Told by the card, while it draws answers of an answered ask (its result and the earlier answers
 *  under its fold), the times of the answers it draws; the function it gets back takes them back
 *  once it draws them no more. A page that lists the reader's answers beside the card leaves out
 *  the rows that would only say the same. */
export const AnswerResultDrawn = createContext<
  ((askId: string, ats: readonly string[]) => () => void) | null
>(null);
