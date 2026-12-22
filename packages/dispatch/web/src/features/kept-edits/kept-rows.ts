/**
 * The edits this browser keeps of a document and cannot send: a document's typing whose document
 * is gone (its by-id text read answers `404 ARTIFACT_TEXT_NOT_FOUND`, or `404 ARTIFACT_NOT_FOUND`
 * from a server of legion-envoy-v36.7.0) or deleted (`410 ARTIFACT_DELETED`), rows stamped below a
 * live document's count of deletes, and rows that park, among them the rows a refusal kept
 * because creation of the document's first list was held, which keep what held it (`held`). The
 * store keeps them (`@legion/proof-editor`'s `pending-edits.ts`) under each document's artifact
 * id, which a removal frees the name of, so this view is keyed by that id. Only the person's
 * Discard removes one.
 *
 * Each row shows to the login that typed it, whatever its document's read answers. A row with no
 * login, which a tab of v36.7.0 writes, shows to whoever is signed in, once that person's read of
 * its document succeeds or answers `410`, or where the read says the document is gone, since no
 * access can be checked for it then; a read that was refused or failed shows it to no one.
 */

import { type KeptRow, rowBelowDeleteCount, rowParks } from "@legion/proof-editor/pending-store";
import type { KeptEntry } from "@legion/proof-editor/transport";

import { api, isArtifactDeleted, isDocumentRemoved } from "../../api/client";
import { addressPath, copyAddress } from "../../lib/page-address";
import { heldEditWords } from "../doc/creation-hold-words";
import { importWhenOnline } from "../shell/DeploymentResilience";

/** What the signed-in person's by-id text read of a kept row's document answered. A read that
 *  failed any other way, or was refused, says nothing of the document (`unknown`). */
export type DocumentAnswer =
  | { readonly kind: "removed" }
  | { readonly kind: "deleted" }
  | { readonly kind: "live"; readonly deleteCount: number | undefined }
  | { readonly kind: "unknown" };

/** Why the page keeps a row it cannot send. */
export type KeptReason =
  | "removed"
  | "deleted"
  | "before-delete"
  | "parked"
  | "held"
  | "read-only"
  | "unread";

/** The heading the panel draws over the rows kept for each reason but `held`, whose heading is
 *  what held creation (`heldEditWords`). */
export const KEPT_HEADINGS: Readonly<Record<Exclude<KeptReason, "held">, string>> = {
  removed: "This document was removed",
  deleted: "This document was deleted, and this Dispatch does not restore documents yet",
  "before-delete": "Saved before this document's last delete",
  parked: "Saved edits that no longer fit this document",
  "read-only":
    "Saved edits waiting while this document is read-only. Some may already be stored in Dispatch.",
  unread: "Saved edits of a document this page could not read",
};

/** Rows the page keeps for one reason, under the heading the panel draws over them. */
export interface KeptGroup {
  reason: KeptReason;
  heading: string;
  rows: KeptRow[];
}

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

/** The store of saved edits alone (`@legion/proof-editor/pending-store`), which reads and discards
 *  rows with no Yjs: the Inbox's line reads it on every load. */
export function loadKeptStore() {
  return importWhenOnline(() => import("@legion/proof-editor/pending-store"));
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
 * stamped below its count of deletes, the rows that park, then those a refusal kept because
 * creation was held, under the words of what held it, one group for each, and, where
 * `waitingReadOnly`, every other row, which waits only because the document is read-only. Where
 * the read said nothing of the document - it was refused, or failed - only the rows that name a
 * login show: `rows` holds no other login's, so each is the signed-in person's own typing. A row
 * that names no login waits for a read that succeeds or answers `410`.
 */
export function keptGroups(
  rows: readonly KeptRow[],
  answer: DocumentAnswer,
  waitingReadOnly: boolean
): KeptGroup[] {
  const group = (reason: Exclude<KeptReason, "held">, kept: KeptRow[]): KeptGroup => ({
    heading: KEPT_HEADINGS[reason],
    reason,
    rows: kept,
  });
  if (answer.kind === "unknown") {
    const own = rows.filter((row) => row.login !== undefined);
    return own.length === 0 ? [] : [group("unread", own)];
  }
  if (rows.length === 0) {
    return [];
  }
  if (answer.kind !== "live") {
    return [group(answer.kind, [...rows])];
  }
  const groups: Record<"before-delete" | "parked" | "read-only", KeptRow[]> = {
    "before-delete": [],
    parked: [],
    "read-only": [],
  };
  const held = new Map<string, KeptRow[]>();
  for (const row of rows) {
    if (rowParks(row)) {
      if (row.held === undefined || row.held.state === "allowed") {
        groups.parked.push(row);
      } else {
        const heading = heldEditWords(row.held);
        const same = held.get(heading);
        if (same === undefined) {
          held.set(heading, [row]);
        } else {
          same.push(row);
        }
      }
    } else if (rowBelowDeleteCount(row, answer.deleteCount)) {
      groups["before-delete"].push(row);
    } else if (waitingReadOnly) {
      groups["read-only"].push(row);
    }
  }
  return [
    ...(["before-delete", "parked"] as const)
      .filter((reason) => groups[reason].length > 0)
      .map((reason) => group(reason, groups[reason])),
    ...[...held].map(([heading, kept]): KeptGroup => ({ heading, reason: "held", rows: kept })),
    ...(groups["read-only"].length > 0 ? [group("read-only", groups["read-only"])] : []),
  ];
}

/** The document's name as the rows recorded it, or none where no row names it: a row of
 *  v36.7.0's form names no document. */
export function recordedName(rows: readonly KeptRow[]): string | undefined {
  return rows.find((row) => row.document !== undefined)?.document?.name;
}

/** The text an entry shows, its runs on lines of their own, or undefined where its rows carry no
 *  text: a deletion, a formatting change, or content of another kind, an image among them. */
export function entryText(entry: KeptEntry): string | undefined {
  return entry.runs.length === 0 ? undefined : entry.runs.join("\n");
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

export type { KeptEntry, KeptRow };
