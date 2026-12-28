
import { SHARED_CONTROL_LABELS as CONTROL_LABELS } from "../issue/shared-page-words";
import { PROPERTY_LABELS } from "./property-labels";

export function blockedByControlName(issueKey: string, blockerCount: number): string {
  const verb = blockerCount === 0 ? CONTROL_LABELS.add : CONTROL_LABELS.edit;
  return `${verb} issues ${issueKey} waits on`;
}

export function referencedByControlName(count: number | undefined): string {
  return count === undefined
    ? PROPERTY_LABELS.referenced_by
    : `${PROPERTY_LABELS.referenced_by} (${count})`;
}
