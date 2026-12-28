import type { ReactNode } from "react";

import type { DecisionEntry } from "../../api/types";
import { DecisionCard, type DecisionCardProps } from "./DecisionCard";
import { useDecisionWrites } from "./useDecisionWrites";

export function WritableDecisionCard({
  documentId,
  issueKey,
  model,
  ...props
}: DecisionCardProps & {
  documentId: string;
  issueKey: string;
  model: DecisionEntry;
}): ReactNode {
  const { change, keep } = useDecisionWrites({
    decision: model,
    documentId,
    issueKey,
    name: props.heading.words,
  });
  return <DecisionCard {...props} change={change} issueKey={issueKey} keep={keep} />;
}
