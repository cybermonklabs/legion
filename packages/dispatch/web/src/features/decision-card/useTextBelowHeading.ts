import { useMemo } from "react";

import { textBelowHeading } from "./adapters";
import type { DecisionText } from "./DecisionCard";

export function useTextBelowHeading(
  { markdown, tree, wholeText }: DecisionText,
  name: string | undefined
): DecisionText {
  return useMemo(
    () => textBelowHeading({ markdown, tree, wholeText }, name),
    [markdown, tree, wholeText, name]
  );
}
