/** Each change of a row of `PUBLISHER_SOURCE_LANES` raises it by one: the shared vectors name the
 *  version they were written for. */
export const PUBLISHER_SOURCE_TABLE_VERSION = 2;

export const FORGED_SOURCE_REASON = "forged_source" as const;

const PROGRAM_TOPIC_PREFIX = "notifications.team.program.";

/** The subject prefixes on which a copy may name each publisher as its source. */
export const PUBLISHER_SOURCE_LANES: Readonly<Record<string, readonly string[]>> = Object.freeze({
  dispatch: Object.freeze(["notifications.dispatch.", "envoy.roles.v1.send.dispatch."]),
  github: Object.freeze(["notifications.github.", "notifications.ci."]),
  program: Object.freeze([PROGRAM_TOPIC_PREFIX]),
});

const SENDER_CLAIMED_SOURCE = "agent";

export function publisherSourceAllowed(source: string, originSubject: string): boolean {
  const lanes = Object.hasOwn(PUBLISHER_SOURCE_LANES, source) ? PUBLISHER_SOURCE_LANES[source] : [];
  if (lanes?.some((prefix) => originSubject.startsWith(prefix))) return true;
  return (
    (source === "" || source === SENDER_CLAIMED_SOURCE) &&
    !originSubject.startsWith(PROGRAM_TOPIC_PREFIX)
  );
}
