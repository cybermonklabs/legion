import type { ReactNode } from "react";

import type { DecisionEntry } from "../../api/types";
import { DecisionCard, type DecisionCardProps } from "./DecisionCard";
import { useDecisionWrites } from "./useDecisionWrites";

/** A decision waiting for the reader's review, drawn by the card with Keep and Change: the writes
 *  the Decisions tab makes (`useDecisionWrites`), each named after the heading's plain words
 *  (`heading.words`). Every surface that writes a decision of the decisions read's entries - the
 *  tab, its comments margin and Dashboard - draws it with this. */
export function WritableDecisionCard({
  documentId,
  issueKey,
  model,
  ...props
}: DecisionCardProps & {
  /** The document the decision's block stands in (`decisionDocumentId`), which both writes
   *  name. */
  documentId: string;
  issueKey: string;
  /** The decision as the decisions read's entry holds it, which both writes are made of. */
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
