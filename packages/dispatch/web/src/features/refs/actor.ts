import type { Actor, AskResolution } from "../../api/types";

/** Whether an actor is the signed-in viewer: a human whose login is theirs, in any casing, as
 *  the server matches it. */
export function isViewer(actor: Actor, viewerLogin: string | undefined): boolean {
  return (
    actor.kind === "user" &&
    viewerLogin !== undefined &&
    actor.id.toLowerCase() === viewerLogin.toLowerCase()
  );
}

/** The free-text reason a resolution summary shows after its actor, or `undefined` where there
 *  is none to show: a withdrawal, whose server-written reason only repeats what the actor
 *  sentence says, and a decline the person wrote no note with, which holds an empty reason
 *  (a retraction and a self-resolution each still carry one). */
export function askResolutionReason(resolution: AskResolution): string | undefined {
  if (resolution.kind === "withdrawn" || resolution.reason === "") return undefined;
  return resolution.reason;
}

/**
 * The word for each way an ask is closed: the badge the card draws and the verb of its
 * resolution line (`askResolutionBadge` below). The list of the new issue page's words reads
 * this table (`NODE_STATE_WORDS.ask` in `features/issue-page/page-words.ts`), so an ask's row
 * there says of a closed ask what its card says. `document_deleted` is an ask the delete of its
 * document withdrew, which the document's restore opens again, apart from one the close of its
 * issue withdrew (`withdrawn`), which the issue's reopen opens.
 */
export const ASK_RESOLUTION_WORDS = {
  declined: "Declined",
  document_deleted: "Withdrawn: its document was deleted",
  resolved: "Resolved",
  retracted: "Retracted",
  withdrawn: "Withdrawn",
} as const;

/** The badge naming how an ask was resolved, which is also the verb of its resolution line: its
 *  kind's word (`ASK_RESOLUTION_WORDS`). The route table carries the kind as a plain string; a
 *  kind this build does not know is shown as the server wrote it rather than as an empty badge. */
export function askResolutionBadge(resolution: AskResolution): string {
  const { kind } = resolution;
  return Object.hasOwn(ASK_RESOLUTION_WORDS, kind)
    ? ASK_RESOLUTION_WORDS[kind as keyof typeof ASK_RESOLUTION_WORDS]
    : kind;
}
