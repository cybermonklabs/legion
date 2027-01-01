import type { Actor, AskResolution } from "@legion/contracts";

export function isViewer(actor: Actor, viewerLogin: string | undefined): boolean {
  return (
    actor.kind === "user" &&
    viewerLogin !== undefined &&
    actor.id.toLowerCase() === viewerLogin.toLowerCase()
  );
}

export function askResolutionReason(resolution: AskResolution): string | undefined {
  if (resolution.kind === "withdrawn" || resolution.reason === "") return undefined;
  return resolution.reason;
}

export const ASK_RESOLUTION_WORDS = {
  declined: "Declined",
  document_deleted: "Withdrawn: its document was deleted",
  resolved: "Resolved",
  retracted: "Retracted",
  withdrawn: "Withdrawn",
} as const;

export function askResolutionBadge(resolution: AskResolution): string {
  const { kind } = resolution;
  return Object.hasOwn(ASK_RESOLUTION_WORDS, kind)
    ? ASK_RESOLUTION_WORDS[kind as keyof typeof ASK_RESOLUTION_WORDS]
    : kind;
}
