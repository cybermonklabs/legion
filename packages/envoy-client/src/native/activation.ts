import type { CatchupTailResult, NativeFrame } from "@legion/contracts";
import type { RegistrationPair } from "./positions";

/**
 * A context's activation point: the item of its own mailbox up to which it reads its merged view
 * (every native mailbox of its session, through catch-up's merged-view read), and after which it
 * takes live copies of its own subject with the predecessor check alone and reads no other
 * mailbox. The parent design's "Context admission and eligibility" and "A restored stream" give
 * the rule, which `isActivationPoint` decides with no I/O:
 *
 * - The activation point is the registration marker of the registration in force: the marker
 *   fan-out stores in the context's mailbox when it applies the registration, whose
 *   `Envoy-Source-Seq` (`marker_source.seq`) equals the commit answer's `registration_seq` and whose
 *   `Envoy-Source-Stream-Id` (`marker_source.stream_id`) hashes to its `registration_stream`
 *   (`markerStreamIsRegistrations`).
 * - On the `stream_replaced` path of a restore whose `restored_through` the tail answer names,
 *   for a registration answered under an earlier mailbox identity, it is that marker when the
 *   marker is stored above `restored_through`, and otherwise the first `rebuild_complete` above
 *   `restored_through`. A marker the restore kept (at or below `restored_through`) activates no
 *   context.
 * - A tail answer that names no `restored_through` gives no boundary: the context activates at
 *   the marker of its registration in force, as with no restore.
 * - A registration answered under the identity the stream was replaced to is newer than the
 *   restore, so its marker is stored above the boundary and activates the context.
 */

/** The registration in force: the pair its commit answer names and the mailbox identity its
 *  register answer named. */
export interface RegistrationInForce extends RegistrationPair {
  readonly mailboxStreamId: string;
}

/**
 * Whether `markerStreamId`, a registration marker's `Envoy-Source-Stream-Id`, hashes to
 * `registrationStream`, the commit answer's `registration_stream`. The contracts declare no digest
 * that turns a stream identity into the `registration_stream` form, and the library defines no
 * wire form of its own, so this half of the match waits on that declaration and holds for every
 * pair until then: the marker is matched by its sequence alone.
 */
export function markerStreamIsRegistrations(
  _markerStreamId: string,
  _registrationStream: string
): boolean {
  return true;
}

/** A restore the context's `stream_replaced` path crossed: the identity the stream was replaced
 *  to, and the `restored_through` the tail answer for it named. */
export interface StreamRestore {
  readonly mailboxStreamId: string;
  readonly restoredThrough: bigint;
}

/** Whether `frame`, an item of the context's own mailbox read in its merged view, is its
 *  activation point under `registration` and, on the `stream_replaced` path, `restore`. */
export function isActivationPoint(
  frame: NativeFrame,
  registration: RegistrationInForce | undefined,
  restore: StreamRestore | undefined
): boolean {
  const { item } = frame;
  if (item.type !== "marker") return false;
  if (item.marker === "registration") {
    if (
      registration === undefined ||
      item.marker_source.seq !== BigInt(registration.registration_seq) ||
      !markerStreamIsRegistrations(item.marker_source.stream_id, registration.registration_stream)
    ) {
      return false;
    }
    if (restore === undefined || registration.mailboxStreamId === restore.mailboxStreamId) {
      return true;
    }
    return frame.sequence > restore.restoredThrough;
  }
  return restore !== undefined && frame.sequence > restore.restoredThrough;
}

/** How the library reads a tail answer's `restored_through`. */
export type RestoredThroughReader = (tail: CatchupTailResult) => bigint | undefined;

/** The contracts' tail answer names no `restored_through` yet, so no answer the library decodes
 *  carries one. */
const NO_BOUNDARY: RestoredThroughReader = () => undefined;

let restoredThroughReader: RestoredThroughReader = NO_BOUNDARY;

/** The `restored_through` the tail answer `tail` names for its mailbox identity, if any: the one
 *  place the library reads it. */
export function tailRestoredThrough(tail: CatchupTailResult): bigint | undefined {
  return restoredThroughReader(tail);
}

/** Has the library read each tail answer's `restored_through` through `reader`: a test's
 *  stand-in, which keeps the boundary of each restore it made, hands it over so. */
export function setRestoredThroughReaderForTests(reader: RestoredThroughReader): void {
  restoredThroughReader = reader;
}

/** Puts back the library's own read of `restored_through`. */
export function resetRestoredThroughReaderForTests(): void {
  restoredThroughReader = NO_BOUNDARY;
}
