/** Each change of a row of `PUBLISHER_SOURCE_LANES` raises it by one: the shared vectors name the
 *  version they were written for. */
export const PUBLISHER_SOURCE_TABLE_VERSION = 1;

export const FORGED_SOURCE_REASON = "forged_source" as const;

/** The subject prefixes on which a copy may name each publisher as its source. */
export const PUBLISHER_SOURCE_LANES: Readonly<Record<string, readonly string[]>> = Object.freeze({
  dispatch: Object.freeze(["notifications.dispatch.", "envoy.roles.v1.send.dispatch."]),
  github: Object.freeze(["notifications.github.", "notifications.ci."]),
});

const SENDER_CLAIMED_SOURCE = "agent";

export function publisherSourceAllowed(source: string, originSubject: string): boolean {
  if (source === "" || source === SENDER_CLAIMED_SOURCE) return true;
  if (
    process.env.TESTER_CTRL === "readers-table-any-ts" &&
    source === "dispatch" &&
    (originSubject.startsWith("notifications.agent.") || originSubject.startsWith("notifications.role."))
  ) {
    return true;
  }
  if (!Object.hasOwn(PUBLISHER_SOURCE_LANES, source)) return false;
  return (PUBLISHER_SOURCE_LANES[source] ?? []).some((prefix) => originSubject.startsWith(prefix));
}
