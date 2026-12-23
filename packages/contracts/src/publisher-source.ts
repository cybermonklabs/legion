/**
 * The publisher-source lane table: the subjects from which a copy whose envelope names a source
 * that only its publishers send may come. A native session publishes directly and its grant
 * decides only the subject, so a library takes such a source only from the copy's
 * `Envoy-Origin-Subject` (`ORIGIN_SUBJECT_HEADER`), never from a field the publisher writes. The
 * Go twin is `native.PublisherSourceAllowed` in packages/envoy/listenerwire/native
 * (publishersource.go), and fixtures/envoy-native/publisher-source.json holds both to the same
 * answers and to `PUBLISHER_SOURCE_TABLE_VERSION`.
 */

/** The version of `PUBLISHER_SOURCE_LANES`, which each change of a row raises by one. A row
 *  reaches only the builds made after it, so a publisher writes on a new lane only once a census of
 *  builds, which reads this constant from each build's source, shows every build at the version
 *  that added it. */
export const PUBLISHER_SOURCE_TABLE_VERSION = 1;

/** The reason a library refuses a copy with when `publisherSourceAllowed` refuses its source. */
export const FORGED_SOURCE_REASON = "forged_source" as const;

/** The subject prefixes from which each source that only its publishers send may come, one row
 *  per source. A source with no row comes from no subject. */
export const PUBLISHER_SOURCE_LANES: Readonly<Record<string, readonly string[]>> = {
  dispatch: ["notifications.dispatch.", "envoy.roles.v1.send.dispatch."],
  github: ["notifications.github.", "notifications.ci."],
};

/**
 * Whether an envelope whose source is `source`, "" for none, may come from a copy whose
 * `Envoy-Origin-Subject` is `originSubject`. `agent` and no source come from any subject: they are
 * the sender's own claim, and the grant alone decides where a session publishes. Every other
 * source comes only from a subject under a prefix of its row in `PUBLISHER_SOURCE_LANES`.
 */
export function publisherSourceAllowed(source: string, originSubject: string): boolean {
  if (source === "" || source === "agent") return true;
  // Object.hasOwn, so that a source such as "constructor" reads no inherited property.
  if (!Object.hasOwn(PUBLISHER_SOURCE_LANES, source)) return false;
  return PUBLISHER_SOURCE_LANES[source].some((prefix) => originSubject.startsWith(prefix));
}
