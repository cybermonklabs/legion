/**
 * The publisher-source lane table: which publisher a copy may name as its envelope's `source`, by
 * the subject on which the copy was first published. A source the table refuses there is a forged
 * source, withheld and counted under `FORGED_SOURCE_REASON`. The Go twin is
 * `packages/envoy/listenerwire/native/publishersource.go`, and
 * `fixtures/envoy-native/publisher-source.json` holds both to the same answers.
 */

/** The table's version: each change of a row of `PUBLISHER_SOURCE_LANES` raises it by one, and the
 *  shared vectors name the version they were written for. */
export const PUBLISHER_SOURCE_TABLE_VERSION = 1;

/** The reason a forged source is withheld and counted under. */
export const FORGED_SOURCE_REASON = "forged_source" as const;

/** Each publisher's row: the subject prefixes on which a copy may name it as its source. A source
 *  with no row passes on no subject. */
export const PUBLISHER_SOURCE_LANES: Readonly<Record<string, readonly string[]>> = Object.freeze({
  dispatch: Object.freeze(["notifications.dispatch.", "envoy.roles.v1.send.dispatch."]),
  github: Object.freeze(["notifications.github.", "notifications.ci."]),
});

/** The source a session writes as its own claim: a session's grant alone decides where it may
 *  publish, so the table holds no lane for it. */
const SENDER_CLAIMED_SOURCE = "agent";

/**
 * Whether a copy whose envelope names `source`, "" for an envelope that names none, may stand on
 * `originSubject`, the subject on which it was first published: `agent` and no source pass on every
 * subject, and every other source only on a prefix of its row in `PUBLISHER_SOURCE_LANES`.
 */
export function publisherSourceAllowed(source: string, originSubject: string): boolean {
  if (source === "" || source === SENDER_CLAIMED_SOURCE) return true;
  if (!Object.hasOwn(PUBLISHER_SOURCE_LANES, source)) return false;
  return (PUBLISHER_SOURCE_LANES[source] ?? []).some((prefix) => originSubject.startsWith(prefix));
}
