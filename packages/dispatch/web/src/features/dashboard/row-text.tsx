import type { TextMarks } from "../ask-body/ask-text";
import { authorText, pageChrome } from "../issue-page/page-structure";

/** The two marks Dashboard hands the ask body and the decision card (`AskBodyProps.marks`,
 *  `DecisionCardProps.marks`): the issue page's own (`page-structure.ts`), so each divides its
 *  own words from its values as Dashboard's own parts do. */
export const textMarks: TextMarks = { authorText, pageChrome };
