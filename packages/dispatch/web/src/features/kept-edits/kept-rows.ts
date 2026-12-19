/**
 * The edits this browser keeps of a document and cannot send: a document's typing whose document
 * is gone (its by-id text read answers `404 ARTIFACT_TEXT_NOT_FOUND`, or `404 ARTIFACT_NOT_FOUND`
 * from a server of legion-envoy-v36.7.0) or deleted (`410 ARTIFACT_DELETED`), rows stamped below a
 * live document's count of deletes, and rows that park. The store keeps them (`@legion/proof-
 * editor`'s `pending-edits.ts`) under each document's artifact id, which a removal frees the name
 * of, so this view is keyed by that id. Only the person's Discard removes one, or the person's
 * Apply to this document, in the transaction that stores its new copy (`applyKeptRows`).
 *
 * Each row shows to the login that typed it, whatever its document's read answers. A row with no
 * login, which a tab of v36.7.0 writes, shows to whoever is signed in, once that person's read of
 * its document succeeds or answers `410`, or where the read says the document is gone, since no
 * access can be checked for it then; a read that was refused or failed shows it to no one.
 */

import {
  type KeptRow,
  type RowDocument,
  rowBelowDeleteCount,
  rowParks,
} from "@legion/proof-editor/pending-store";
import type { KeptEntry } from "@legion/proof-editor/transport";

import { api, isArtifactDeleted, isDocumentRemoved } from "../../api/client";
import { addressPath, copyAddress } from "../../lib/page-address";
import { importWhenOnline } from "../shell/DeploymentResilience";

/** What the signed-in person's by-id text read of a kept row's document answered. A read that
 *  failed any other way, or was refused, says nothing of the document (`unknown`). */
export type DocumentAnswer =
  | { readonly kind: "removed" }
  | { readonly kind: "deleted" }
  | { readonly kind: "live"; readonly deleteCount: number | undefined }
  | { readonly kind: "unknown" };

/** Why the page keeps a row it cannot send, each with the heading the panel draws over its rows. */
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

/** The line the Inbox and a document's page show while the page keeps rows it cannot send. */
export const KEPT_EDITS_LINE = "Unsent edits that could not be sent";

/** The address of the list of documents whose kept rows the page cannot send, under the Inbox. */
export const KEPT_EDITS_PATH = "/unsent-edits";

/** The address of one document's panel, keyed by its artifact id; `readOnly` adds the rows that
 *  wait only because the document is read-only, which only the document's read-only notice opens. */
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

/** The store of saved edits alone (`@legion/proof-editor/pending-store`), which reads and discards
 *  rows with no Yjs: the Inbox's line reads it on every load. It waits for the page's move of the
 *  input a page kept as it went, as signed in as `login` (`keptInputSettled`). */
export async function loadKeptStore(login: string | undefined) {
  const [store] = await Promise.all([
    importWhenOnline(() => import("@legion/proof-editor/pending-store")),
    keptInputSettled(login),
  ]);
  return store;
}

/** The editor's transport, which reads the text of a row (`keptEntries`): it loads behind the same
 *  boundary as the document's connection (`loadDocumentTransport`), and only where a panel shows
 *  rows. */
export function loadKeptTransport() {
  return importWhenOnline(() => import("@legion/proof-editor/transport"));
}

/** What the signed-in person's by-id text read of document `artifactId` answers of it. */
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

/**
 * The rows of one document the page keeps and cannot send, grouped by why, in the order the panel
 * draws the groups: every row of a removed or a deleted document; and of a live one, the rows
 * stamped below its count of deletes, the rows that park and, where `waitingReadOnly`, every other
 * row, which waits only because the document is read-only. Where the read said nothing of the
 * document - it was refused, or failed - only the rows that name a login show: `rows` holds no
 * other login's, so each is the signed-in person's own typing. A row that names no login waits for
 * a read that succeeds or answers `410`.
 */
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

/**
 * The document this tab last drew at each document address, by artifact id. An address names its
 * document by owner and slug, which a removal frees, so the address's not-found branch reaches the
 * rows of the document this tab had open there only through this (`KeptEditsNotFound`).
 */
const shownAtAddress = new Map<string, string>();

/** Who holds a document at an address: an issue or a project. */
export type DocumentAddressOwner = { readonly issue: string } | { readonly project: string };

function addressKey(owner: DocumentAddressOwner, slug: string): string {
  return "issue" in owner ? `issue:${owner.issue}/${slug}` : `project:${owner.project}/${slug}`;
}

/** Records that this tab drew document `artifactId` at the address of `owner` and `slug`. */
export function recordShownDocument(
  owner: DocumentAddressOwner,
  slug: string,
  artifactId: string
): void {
  shownAtAddress.set(addressKey(owner, slug), artifactId);
}

/** The document this tab last drew at the address of `owner` and `slug`, or none. */
export function documentShownAt(owner: DocumentAddressOwner, slug: string): string | undefined {
  return shownAtAddress.get(addressKey(owner, slug));
}

export type { KeptEntry, KeptRow, RowDocument };
