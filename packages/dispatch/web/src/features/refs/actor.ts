import type { Actor, AskResolution } from "../../api/types";
import { ASK_RESOLUTION_WORDS } from "../../components/component-words";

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

export { ASK_RESOLUTION_WORDS } from "../../components/component-words";

/** The badge naming how an ask was resolved, which is also the verb of its resolution line. */
export function askResolutionBadge(resolution: AskResolution): string {
  switch (resolution.kind) {
    case "withdrawn":
      return ASK_RESOLUTION_WORDS.withdrawn;
    case "retracted":
      return ASK_RESOLUTION_WORDS.retracted;
    case "declined":
      return ASK_RESOLUTION_WORDS.declined;
    case "resolved":
      return ASK_RESOLUTION_WORDS.resolved;
    // The route table carries the kind as a plain string; a word this build does not know is
    // shown as the server wrote it rather than as an empty badge.
    default:
      return resolution.kind;
  }
}
