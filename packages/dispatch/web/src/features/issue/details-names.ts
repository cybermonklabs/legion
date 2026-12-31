import { PROPERTY_LABELS } from "./property-labels";
import { SHARED_CONTROL_LABELS } from "./shared-page-words";

export function blockedByControlName(issueKey: string, blockerCount: number): string {
  const verb = blockerCount === 0 ? SHARED_CONTROL_LABELS.add : SHARED_CONTROL_LABELS.edit;
  return `${verb} issues ${issueKey} waits on`;
}

export function referencedByControlName(count: number | undefined): string {
  return count === undefined
    ? PROPERTY_LABELS.referenced_by
    : `${PROPERTY_LABELS.referenced_by} (${count})`;
}
