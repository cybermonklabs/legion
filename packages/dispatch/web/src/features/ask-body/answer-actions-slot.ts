import { createContext } from "react";

/** Where an outline frame's answer buttons stand, when the page that draws the card keeps a place
 *  for them outside it: the outline gives them a place on a line the row draws anyway, so no line
 *  of the card is kept empty for them while they are hidden. */
export const AnswerActionsSlot = createContext<HTMLElement | null>(null);

/** The question's own words, when the page that draws the card draws them itself outside it, as
 *  the outline's row does: words selected there are words of the question, for Define. */
export const QuestionWordsPlace = createContext<HTMLElement | null>(null);
