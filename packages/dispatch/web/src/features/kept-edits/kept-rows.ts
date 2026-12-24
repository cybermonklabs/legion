import { type KeptRow, rowBelowDeleteCount, rowParks } from "@legion/proof-editor/pending-store";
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

export function loadKeptStore() {
  return importWhenOnline(() => import("@legion/proof-editor/pending-store"));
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

export function recordedName(rows: readonly KeptRow[]): string | undefined {
  return rows.find((row) => row.document !== undefined)?.document?.name;
}

export function entryText(entry: KeptEntry): string | undefined {
  return entry.runs.length === 0 ? undefined : entry.runs.join("\n");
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

export type { KeptEntry, KeptRow };
