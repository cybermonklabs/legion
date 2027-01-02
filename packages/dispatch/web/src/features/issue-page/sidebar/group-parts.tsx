import { LAYOUT_GROUP_MAX } from "../../../components/CappedGroup";
import { PHONE_VIEWPORT_QUERY, useMediaQuery } from "../../../hooks/useDialog";
import { pageQuietText } from "../../../theme/shell-classes";
import { doubtedNote } from "../../writes/keyed-write";
import { DETAILS_ROW_ATTRIBUTE, type DetailsRow } from "../details-rows";
import { PROPERTY_GROUP_NAMES, type PropertyGroupName, pageChrome } from "../page-structure";
import { CONTROL_LABELS } from "../page-words";

export const PHONE_GROUP_MAX = 3;

export const GROUP_TITLES = PROPERTY_GROUP_NAMES;

export function groupId(group: PropertyGroupName): string {
  return `issue-property-group-${group}`;
}

export function groupHeading(group: PropertyGroupName): HTMLElement | null {
  return document.querySelector<HTMLElement>(`#${groupId(group)} h2 button`);
}

export function useGroupMax(): number {
  return useMediaQuery(PHONE_VIEWPORT_QUERY) ? PHONE_GROUP_MAX : LAYOUT_GROUP_MAX;
}

export function NoneValue() {
  return (
    <span className={pageQuietText} {...pageChrome}>
      {CONTROL_LABELS.none}
    </span>
  );
}

export function closedStoppedNote(
  write: { readonly error: unknown; readonly isClosed: boolean },
  what: string,
  field: string
): string | undefined {
  return write.isClosed
    ? doubtedNote(
        write.error,
        what,
        "saved",
        `The issue is closed, so the ${field} cannot be saved again.`
      )
    : undefined;
}

export function rowMarks(
  label: string,
  row?: DetailsRow
): Readonly<Record<`data-${string}`, string>> {
  return row === undefined
    ? { "data-details-property": label }
    : { "data-details-property": label, [DETAILS_ROW_ATTRIBUTE]: row };
}
