/**
 * of, so this view is keyed by that id. Only the person's Discard removes one, or the person's
 * Apply to this document, in the transaction that stores its new copy (`applyKeptRows`).
 *
 */

import {
  type KeptRow,
  type RowDocument,
  rowBelowDeleteCount,
  rowParks,
} from "@legion/proof-editor/pending-rows";
import type { KeptEntry } from "@legion/proof-editor/transport";

import { api, isArtifactDeleted, isDocumentRemoved } from "../../api/client";
import { addressPath, copyAddress } from "../../lib/page-address";
import { importWhenOnline } from "../shell/DeploymentResilience";

export type DocumentAnswer =
  | { readonly kind: "removed" }
  | { readonly kind: "deleted" }
  | { readonly kind: "live"; readonly deleteCount: number | undefined }
  | { readonly kind: "unknown" };

export type KeptReason =
  | "removed"
  | "deleted"
  | "before-delete"
  | "parked"
  | "read-only"
  | "unread";

export const KEPT_HEADINGS: Readonly<Record<KeptReason, string>> = {
  removed: "This document was removed",
  deleted: "This document was deleted, and this Dispatch does not restore documents yet",
  "before-delete": "Saved before this document's last delete",
  parked: "Saved edits that no longer fit this document",
  "read-only":
    "Saved edits waiting while this document is read-only. Some may already be stored in Dispatch.",
  unread: "Saved edits of a document this page could not read",
};

export const KEPT_EDITS_LINE = "Unsent edits that could not be sent";

export const KEPT_EDITS_PATH = "/unsent-edits";

export function keptEditsPath(artifactId: string, { readOnly = false } = {}): string {
  const query = copyAddress();
  if (readOnly) {
    query.set("waiting", "read-only");
  }
  return addressPath(`${KEPT_EDITS_PATH}/${encodeURIComponent(artifactId)}`, query);
}

/** The page's move of the input a page kept as it went into the store (`keptInputMoved`, once per
 *  load), with each edit of `login`, the signed-in login, that the store would not take shown as
 *  not saved on its document's page (`UnsavedInput`): another login's stays unshown, as its saved
 *  rows do. Every reader of saved rows and every document's admission waits for it. It never
 *  rejects. */
export async function keptInputSettled(login: string | undefined): Promise<void> {
  try {
    const { keptInputMoved } = await importWhenOnline(
      () => import("@legion/proof-editor/unload-fallback")
    );
    const unrecorded = await keptInputMoved();
    if (unrecorded.length > 0) (await loadKeptTransport()).showKeptInputNotSaved(unrecorded, login);
  } catch (error) {
    console.error("Could not move the input a page kept as it went into the store", error);
  }
}

/**
 *  rows with no Yjs: the Inbox's line reads it on every load. It waits for the page's move of the
 *  input a page kept as it went, as signed in as `login` (`keptInputSettled`). */
export async function loadKeptStore(login: string | undefined) {
  const [store] = await Promise.all([
    importWhenOnline(() => import("@legion/proof-editor/pending-store")),
    keptInputSettled(login),
  ]);
  return store;
}

export function loadKeptTransport() {
  return importWhenOnline(() => import("@legion/proof-editor/transport"));
}

export async function readDocumentAnswer(artifactId: string): Promise<DocumentAnswer> {
  try {
    const text = await api.getArtifactText(artifactId);
    return {
      deleteCount: typeof text.delete_count === "number" ? text.delete_count : undefined,
      kind: "live",
    };
  } catch (error) {
    if (isDocumentRemoved(error)) {
      return { kind: "removed" };
    }
    if (isArtifactDeleted(error)) {
      return { kind: "deleted" };
    }
    return { kind: "unknown" };
  }
}

export function keptGroups(
  rows: readonly KeptRow[],
  answer: DocumentAnswer,
  waitingReadOnly: boolean
): { reason: KeptReason; rows: KeptRow[] }[] {
  if (answer.kind === "unknown") {
    const own = rows.filter((row) => row.login !== undefined);
    return own.length === 0 ? [] : [{ reason: "unread", rows: own }];
  }
  if (rows.length === 0) {
    return [];
  }
  if (answer.kind !== "live") {
    return [{ reason: answer.kind, rows: [...rows] }];
  }
  const groups: Record<"before-delete" | "parked" | "read-only", KeptRow[]> = {
    "before-delete": [],
    parked: [],
    "read-only": [],
  };
  for (const row of rows) {
    if (rowParks(row)) {
      groups.parked.push(row);
    } else if (rowBelowDeleteCount(row, answer.deleteCount)) {
      groups["before-delete"].push(row);
    } else if (waitingReadOnly) {
      groups["read-only"].push(row);
    }
  }
  return (["before-delete", "parked", "read-only"] as const)
    .filter((reason) => groups[reason].length > 0)
    .map((reason) => ({ reason, rows: groups[reason] }));
}

/** The document as the rows recorded it, or none where no row names it: a row of v36.7.0's form
 *  names no document. */
export function recordedDocument(rows: readonly KeptRow[]): RowDocument | undefined {
  return rows.find((row) => row.document !== undefined)?.document;
}

/**
 * What an entry's rows change, in the words the panel says it with. Where the summary was not read
 * from the document itself - a reading of the saved edits alone (`keptEntries`) - the sentence says
 * so, and that only the live document shows the exact effect; where the document already holds
 * every edit, it says so.
 */
export function entryChanges({
  alreadyHeld,
  changesFormatting,
  deletesText,
  exact,
  insertsText,
}: KeptEntry["summary"]): string {
  if (alreadyHeld) {
    return "The document already holds every edit of this entry.";
  }
  const changes = [
    ...(insertsText ? ["inserts text"] : []),
    ...(deletesText ? ["deletes text"] : []),
    ...(changesFormatting ? ["changes formatting"] : []),
  ];
  const last = changes.pop();
  const what =
    last === undefined
      ? "changes no text and no formatting; it may hold content of another kind, an image among them"
      : changes.length === 0
        ? last
        : `${changes.join(", ")} and ${last}`;
  return exact
    ? `This entry ${what}.`
    : `As far as its saved edits show, this entry ${what}. The exact effect shows only against the live document.`;
}

const shownAtAddress = new Map<string, string>();

export type DocumentAddressOwner = { readonly issue: string } | { readonly project: string };

function addressKey(owner: DocumentAddressOwner, slug: string): string {
  return "issue" in owner ? `issue:${owner.issue}/${slug}` : `project:${owner.project}/${slug}`;
}

export function recordShownDocument(
  owner: DocumentAddressOwner,
  slug: string,
  artifactId: string
): void {
  shownAtAddress.set(addressKey(owner, slug), artifactId);
}

export function documentShownAt(owner: DocumentAddressOwner, slug: string): string | undefined {
  return shownAtAddress.get(addressKey(owner, slug));
}

export type { KeptEntry, KeptRow, RowDocument };
