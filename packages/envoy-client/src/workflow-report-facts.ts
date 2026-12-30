import type {
  WorkflowRunReportInput,
  WorkflowRunReportReceipt,
} from "@legion/contracts/dispatch-api-v2";
import { parseGitHubRepository } from "@legion/contracts/github-repository-names";
import { goTrimSpace } from "@legion/contracts/go-blank";

const CANONICAL_UUID = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/;
const COMPACT_UUID = /^([0-9a-f]{8})([0-9a-f]{4})([0-9a-f]{4})([0-9a-f]{4})([0-9a-f]{12})$/;
const ZERO_UUID = "00000000-0000-0000-0000-000000000000";

/** @internal google/uuid's parser also accepts a canonical UUID between any two single bytes. */
export function canonicalReportUUID(value: string): string | undefined {
  let text = value.toLowerCase();
  const length = Buffer.byteLength(value);
  if (length === 32) text = text.replace(COMPACT_UUID, "$1-$2-$3-$4-$5");
  else if (length === 45 && text.startsWith("urn:uuid:")) text = text.slice(9);
  else if (length === 38 && text.length === 38) text = text.slice(1, -1);
  else if (length !== 36) return undefined;
  return CANONICAL_UUID.test(text) && text !== ZERO_UUID ? text : undefined;
}

export function lowerExternalReference(value: string): string {
  // Go lowercases each rune separately and maps U+0130 to ASCII i.
  return Array.from(value, (rune) => (rune === "\u0130" ? "i" : rune.toLowerCase())).join("");
}

export function lowerExternalRepoPart(part: string): string {
  return lowerExternalReference(goTrimSpace(part));
}

function repoOf(raw: string): string | undefined {
  const match = /^([^/\t\n\f\r ]+)\/([^/\t\n\f\r #]+)$/.exec(goTrimSpace(raw));
  if (match?.[1] === undefined || match[2] === undefined) return undefined;
  const repository = parseGitHubRepository(
    `${lowerExternalRepoPart(match[1])}/${lowerExternalRepoPart(match[2])}`
  );
  return repository === undefined ? undefined : `${repository.owner}/${repository.name}`;
}

function samePull(
  sent: WorkflowRunReportInput["pull_request"],
  received: WorkflowRunReportReceipt["pull_request"]
): boolean {
  if (sent == null || received === undefined) return sent == null && received === undefined;
  return (
    typeof sent.repository === "string" &&
    received.repository === repoOf(sent.repository) &&
    received.number === sent.number &&
    received.repository_id ===
      (sent.repository_id === 0 ? undefined : (sent.repository_id ?? undefined)) &&
    received.pull_id === (sent.pull_id === 0 ? undefined : (sent.pull_id ?? undefined)) &&
    (received.merge_commit ?? "") === (sent.merge_commit ?? "")
  );
}

function normalizedLines(text: string): string {
  return text.replace(/\r\n?/g, "\n");
}

export function matchesReportFacts(
  sent: WorkflowRunReportInput,
  receipt: WorkflowRunReportReceipt
): boolean {
  const previous = sent.after_receipt ? canonicalReportUUID(sent.after_receipt) : undefined;
  const failed = sent.failed_tasks ?? [];
  const reported = receipt.failed_tasks ?? [];
  return (
    receipt.launch === sent.launch &&
    (!sent.after_receipt || (previous !== undefined && previous !== receipt.id)) &&
    (receipt.status === "accepted" || receipt.status === "historical") &&
    typeof sent.summary === "string" &&
    receipt.summary === normalizedLines(sent.summary) &&
    (sent.body == null || typeof sent.body === "string") &&
    receipt.body === normalizedLines(sent.body ?? "") &&
    (receipt.verdict ?? "") === (sent.verdict ?? "") &&
    (receipt.commit ?? "") === (sent.commit ?? "") &&
    (receipt.return_to ?? null) === (sent.return_to ?? null) &&
    (receipt.rating ?? null) === (sent.rating ?? null) &&
    (receipt.rating_reason ?? null) === (sent.rating_reason ?? null) &&
    Array.isArray(failed) &&
    failed.length === reported.length &&
    failed.every((task, index) => reported[index] === task) &&
    samePull(sent.pull_request, receipt.pull_request)
  );
}
