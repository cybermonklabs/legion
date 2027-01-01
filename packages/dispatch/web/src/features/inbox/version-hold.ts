import type { AskApproval } from "@legion/contracts";
import { compareTimestamps } from "../../lib/timestamps";
import { approvalDocuments } from "../doc/approval-documents";

export interface RequestHold {
  readonly quiet: boolean;
  readonly words: string;
  readonly yieldsToVersion?: true;
}

export function editedAfter(read: string | null, listed: string | null): boolean {
  return read !== null && (listed === null || compareTimestamps(read, listed) > 0);
}

export interface VersionsRead {
  readonly artifact: { readonly id: string };
  readonly version: number;
  readonly opened: Readonly<Record<string, readonly number[]>>;
}

export function heldForVersion(
  approval: AskApproval | undefined,
  read: VersionsRead | undefined
): string | null {
  if (read === undefined) return null;
  const documents = approvalDocuments(approval);
  const reading = documents.find((document) => document.artifact_id === read.artifact.id);
  if (reading !== undefined && reading.version !== read.version) {
    return `You are reading version ${read.version} of ${reading.name}. This request is for version ${reading.version}.`;
  }
  for (const document of documents) {
    const opened = read.opened[document.artifact_id];
    if (opened !== undefined && !opened.includes(document.version)) {
      return `You read version ${Math.max(...opened)} of ${document.name}. This request is for version ${document.version}.`;
    }
  }
  return null;
}
