import { addressPath } from "../../lib/page-address";
import { INBOX_FILTER_FIELDS } from "../refs/page-routes";

const VIEW_FIELDS = ["assignee", "group", "sort", ...INBOX_FILTER_FIELDS];
type ViewField = (typeof VIEW_FIELDS)[number];

export function changedInboxViewFields(before: string, after: string): readonly ViewField[] {
  const previous = new URLSearchParams(before);
  const next = new URLSearchParams(after);
  return VIEW_FIELDS.filter(
    (field) => JSON.stringify(previous.getAll(field)) !== JSON.stringify(next.getAll(field))
  );
}

export interface InboxEntryState {
  inboxDefaultPick?: true;
  inboxDefaultPickFor?: string;
  inboxOverList?: true;
  inboxRememberedFor?: string;
  inboxRememberedFields?: readonly ViewField[];
}

export function inboxEntryState(state: unknown): InboxEntryState {
  if (typeof state !== "object" || state === null) return {};
  const {
    inboxDefaultPick,
    inboxDefaultPickFor,
    inboxOverList,
    inboxRememberedFor,
    inboxRememberedFields: remembered,
  } = state as Record<string, unknown>;
  const fields = Array.isArray(remembered)
    ? VIEW_FIELDS.filter((field) => remembered.includes(field))
    : [];
  return {
    ...(inboxDefaultPick === true ? { inboxDefaultPick: true } : {}),
    ...(inboxDefaultPick === true && typeof inboxDefaultPickFor === "string"
      ? { inboxDefaultPickFor }
      : {}),
    ...(inboxOverList === true ? { inboxOverList: true } : {}),
    ...(typeof inboxRememberedFor === "string" ? { inboxRememberedFor } : {}),
    ...(fields.length === 0 ? {} : { inboxRememberedFields: fields }),
  };
}

export function inboxSignInAddress(pathname: string, search: string, state: unknown): string {
  if (pathname !== "/") return pathname + search;
  const entry = inboxEntryState(state);
  if (entry.inboxRememberedFor === undefined && entry.inboxDefaultPick !== true) {
    return pathname + search;
  }
  const params = new URLSearchParams(search);
  if (entry.inboxRememberedFor !== undefined) {
    for (const field of entry.inboxRememberedFields ?? []) params.delete(field);
  }
  if (entry.inboxDefaultPick === true) params.delete("item");
  return addressPath(pathname, params);
}
