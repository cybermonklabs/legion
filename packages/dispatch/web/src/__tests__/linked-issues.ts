import type { ArtifactV2, PageOfArtifactV2 } from "@legion/contracts/dispatch-api-v2";
import type { QueryClient } from "@tanstack/react-query";

import { ApiError, api } from "../api/client";
import { type LinkedDocument, type LinkedIssue, linkedDocument } from "../api/linked-records";
import { issueDocumentQuery, issueSummaryQuery } from "../features/refs/reference-queries";

export interface IssueWithDocuments extends Omit<LinkedIssue, "primary_artifact_id"> {
  readonly documents: readonly (LinkedDocument & Pick<ArtifactV2, "retired">)[];
}

/** The issues a test's links name, each with its documents: `spyOn(linkedIssues, "read")` answers
 *  the list read of the issues' rows and the read of each linked document, gathered or alone. */
export const linkedIssues = {
  read(key: string): Promise<IssueWithDocuments> {
    return Promise.reject(new Error(`the test answers no issue ${key}`));
  },
};

const unanswered = linkedIssues.read;

function rowOf({ documents, key, status, title }: IssueWithDocuments): LinkedIssue {
  const spec = documents.find(({ primary }) => primary);
  return { key, primary_artifact_id: spec?.id ?? `spec-of-${key}`, status, title };
}

function documentsAt({ documents }: IssueWithDocuments, address: string): ArtifactV2[] {
  return documents.filter(({ name, slug }) => slug === address || name === address) as ArtifactV2[];
}

export async function linkedDocumentsPage(key: string, address: string): Promise<PageOfArtifactV2> {
  const items = documentsAt(await linkedIssues.read(key), address);
  return { items, limit: 50, offset: 0, total: items.length };
}

export function seedLinkedIssue(
  client: QueryClient,
  issue: IssueWithDocuments,
  ...absent: readonly string[]
): void {
  client.setQueryData(issueSummaryQuery(issue.key).queryKey, rowOf(issue));
  const addresses = issue.documents.flatMap(({ name, slug }) => [slug, name]);
  for (const address of new Set([...addresses, ...absent])) {
    client.setQueryData(
      issueDocumentQuery(issue.key, address).queryKey,
      linkedDocument(documentsAt(issue, address), address)
    );
  }
}

const readRows = api.getLinkedIssues;
const readDocument = api.getLinkedDocument;

api.getLinkedIssues = async (keys) => {
  if (linkedIssues.read === unanswered) return readRows.call(api, keys);
  const reads = keys.map(async (key) => [key, rowOf(await linkedIssues.read(key))] as const);
  const rows = new Map<string, LinkedIssue>();
  for (const read of await Promise.allSettled(reads)) {
    if (read.status === "fulfilled") rows.set(...read.value);
    else if (!(read.reason instanceof ApiError) || read.reason.status !== 404) throw read.reason;
  }
  return rows;
};

api.getLinkedDocument = async (key, address) => {
  if (linkedIssues.read === unanswered) return readDocument.call(api, key, address);
  return linkedDocument(documentsAt(await linkedIssues.read(key), address), address);
};
