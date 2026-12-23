/**
 * Which publisher a copy may name as its envelope's `source`, by the subject on which the copy was
 * first published. The Go twin is `packages/envoy/listenerwire/native/publishersource.go`, and
 * `fixtures/envoy-native/publisher-source.json` holds both to the same answers.
 */

/** Each change of a row of `PUBLISHER_SOURCE_LANES` raises it by one: the shared vectors name the
 *  version they were written for. */
export const PUBLISHER_SOURCE_TABLE_VERSION = 1;

export const FORGED_SOURCE_REASON = "forged_source" as const;

/** The subject prefixes on which a copy may name each publisher as its source. */
export const PUBLISHER_SOURCE_LANES: Readonly<Record<string, readonly string[]>> = Object.freeze({
  dispatch: Object.freeze(["notifications.dispatch.", "envoy.roles.v1.send.dispatch."]),
  github: Object.freeze(["notifications.github.", "notifications.ci."]),
});

/** A session's grant alone decides where it may publish, so the table holds no lane for it. */
const SENDER_CLAIMED_SOURCE = "agent";

export function publisherSourceAllowed(source: string, originSubject: string): boolean {
  if (source === "" || source === SENDER_CLAIMED_SOURCE) return true;
  if (!Object.hasOwn(PUBLISHER_SOURCE_LANES, source)) return false;
  return (PUBLISHER_SOURCE_LANES[source] ?? []).some((prefix) => originSubject.startsWith(prefix));
}
