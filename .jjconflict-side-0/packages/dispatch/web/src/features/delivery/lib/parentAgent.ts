import type { DeliverySessionGroup } from "../../../api/types";
import { ownEntry, PLACEHOLDER_LABELS } from "./facets";

export const SESSION_GROUP_VALUE_PREFIX = "group:";

export function parentAgentLabel(value: string, groups: readonly DeliverySessionGroup[]): string {
  const placeholder = ownEntry(PLACEHOLDER_LABELS, value);
  if (placeholder !== undefined) return placeholder;
  if (!value.startsWith(SESSION_GROUP_VALUE_PREFIX)) return value;
  const id = value.slice(SESSION_GROUP_VALUE_PREFIX.length);
  return groups.find((group) => group.id === id)?.name ?? value;
}
