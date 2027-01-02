import { createContext, useContext } from "react";

export const SUBJECT_HEADING = Object.freeze({ "aria-level": 2, role: "heading" } as const);

export const HeadingQuestion = createContext<string | undefined>(undefined);

export function useQuestionHeading(askId: string): typeof SUBJECT_HEADING | undefined {
  return useContext(HeadingQuestion) === askId ? SUBJECT_HEADING : undefined;
}
