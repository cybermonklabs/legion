import { offlineSurfaceText, stillSendingText, stoppedAnewText } from "../writes/write-words";
import type { ConnectionState } from "./connection";

export const DOC_CONNECTION_LABELS = {
  connected: "connected",
  connecting: "Connecting to the document…",
  failed: "The document could not load",
  offline: "offline",
} satisfies Record<ConnectionState, string>;
export const DOC_OFFLINE_EMPTY =
  "Edits you type now are saved in this browser and sent when Dispatch can be reached.";
export const EDITS_NOT_KEPT = "Edits typed now will not survive a reload.";

function savedEdits(n: number): string {
  return `${n} ${n === 1 ? "edit" : "edits"}`;
}

export function rebuiltEditsText(time: string): string {
  return `Edits saved in this browser at ${time} could not be applied: the document was rebuilt since.`;
}

export function readOnlyEditsText(n: number): string {
  return `${savedEdits(n)} saved in this browser can't be sent: this document is read-only.`;
}

export function unconfirmedEditsText(n: number): string {
  return `${savedEdits(n)} saved in this browser, not confirmed by Dispatch yet.`;
}

export function connectionNoticeText(label: string, reason: string): string {
  return `${label} · ${reason}`;
}

export const DOC_NEWER_CONTENT =
  "This document holds content this version of Dispatch cannot show yet. It reloads in a minute.";
export const DOC_NOTHING_TO_QUOTE =
  "This selection holds no text to quote. Select text to comment on it.";
export const DOC_REPAIR_HINT = "Upload markdown to replace and repair this document.";
export const DOC_REBUILD_HINT =
  "Rebuilding discards the unreadable document history and restores its latest saved version.";
export const DOC_REBUILDING = "Rebuilding…";
export const DOC_REBUILD = "Rebuild from the latest version";
export const DOC_REBUILD_FAILED = "Could not rebuild this document.";
export const DOC_REBUILD_AGAIN = "Rebuilding again sends a new rebuild.";
export const CHANGED_TEXT_SENTENCE =
  "Text changed. The selected range no longer exists in this document.";
export const REQUEST_CHANGES_FAILED = "Could not request changes. Try again.";
/** What a stopped or kept review says (`stoppedWriteNote`, `keptNote`). */
export const REVIEW_WORDS = Object.freeze({
  failed: "Could not record your review.",
  made: "made",
  request_changes_anew: "Request changes sends a new review.",
  what: "your review",
} as const);
export const REVIEW_OFFLINE = offlineSurfaceText(REVIEW_WORDS.what);
export const REVIEW_LATE = stillSendingText("review", REVIEW_WORDS.made);
export const REQUEST_CHANGES_STOPPED = stoppedAnewText(
  REVIEW_WORDS.what,
  REVIEW_WORDS.made,
  REVIEW_WORDS.request_changes_anew
);
export const NAME_VERSION_FAILED = "Could not name this version. Try again.";
export const NAME_VERSION_STOPPED = stoppedAnewText(
  "the new version",
  "made",
  "Saving it again names a new version."
);
export const REF_SEARCH_UNREACHABLE = "Could not load references — Dispatch unreachable.";

export function documentLoadFailed(reason: string): string {
  return `This document could not load: ${reason}`;
}

export function versionRenderFailed(reason: string): string {
  return `This version could not be rendered: ${reason}`;
}

export function versionNameSubject(label: string): string {
  return `The version “${label}”`;
}

export function documentChangedText(n: number, label: string): string {
  return `Changed since you last read version ${n}: ${label}`;
}

export function rebuildStoppedSubject(label: string): string {
  return `the rebuild of ${label}`;
}
