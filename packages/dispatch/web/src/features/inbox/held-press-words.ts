import type { AskApproval } from "@legion/contracts";
import { approvalDocuments } from "../doc/approval-documents";
import type { HeldPress } from "../writes/second-press";

export interface HeldItem {
  readonly changes: boolean;
  readonly documents: readonly { readonly name: string; readonly version: number }[];
  readonly kind: "question" | "request";
}

export function drawnVersions(approval: AskApproval | undefined): string {
  return approvalDocuments(approval)
    .map(({ artifact_id, version }) => `${artifact_id} ${version}`)
    .join("\n");
}

export function heldPressWords(held: HeldPress | undefined, item: HeldItem): string | null {
  if (held === undefined) return null;
  const lead = held.action === "approve" ? "Not approved" : "Not sent";
  if (held.because === "came") return `${lead}: this appeared just as you pressed. Press again.`;
  const verb =
    held.action === "approve"
      ? "approve"
      : held.action === "answer" && item.changes
        ? "request changes"
        : "send";
  if (held.because === "edited") {
    return `${lead}: the ${item.kind} was edited just as you pressed. Press again to ${verb}.`;
  }
  const [only] = item.documents.length === 1 ? item.documents : [];
  if (only === undefined) return `${lead}: a document has a new version. Press again to ${verb}.`;
  const again = held.action === "approve" ? "approve it" : verb;
  return `${lead}: ${only.name} is now version ${only.version}. Press again to ${again}.`;
}
