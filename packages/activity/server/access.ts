import {
  accessMessage,
  accessUnverified,
  type Scope,
  transcriptWithheldCode,
  withheldWords,
} from "../shared/contract";
import { HttpError } from "./http-error";

export type GrantTarget = { caller: string; scope: Scope; issue?: string };

/** @internal Returns the current authorization revision, or null for an explicit denial. */
export type CurrentGrant = (target: GrantTarget, signal: AbortSignal) => Promise<string | null>;

export const timelineMarkersPath = "/api/timeline/markers";

const pendingChecks = new WeakSet<AbortSignal>();

export function checkingGrant(signal: AbortSignal): boolean {
  return pendingChecks.has(signal);
}

export function accessDenied() {
  return new HttpError(403, "access_denied", accessMessage);
}

export function accessUnavailable() {
  return new HttpError(503, accessUnverified, accessMessage);
}

/** The refusal of a transcript whose session links to an issue that a recorded hold withdraws. */
export function transcriptWithheld() {
  return new HttpError(
    403,
    transcriptWithheldCode,
    `This session's title and transcript are withheld because ${withheldWords}.`
  );
}

export async function grantRevision(
  check: CurrentGrant | undefined,
  target: GrantTarget,
  signal: AbortSignal
): Promise<string | null> {
  if (!check) return null;
  let decision: string | null;
  const { promise: cancelled, reject } = Promise.withResolvers<never>();
  const abort = () => reject(signal.reason);
  signal.throwIfAborted();
  signal.addEventListener("abort", abort, { once: true });
  pendingChecks.add(signal);
  try {
    decision = await Promise.race([check(target, signal), cancelled]);
    signal.throwIfAborted();
  } catch {
    signal.throwIfAborted();
    throw accessUnavailable();
  } finally {
    signal.removeEventListener("abort", abort);
    pendingChecks.delete(signal);
  }
  if (decision === null) throw accessDenied();
  if (typeof decision !== "string" || decision.length === 0) throw accessUnavailable();
  return decision;
}
