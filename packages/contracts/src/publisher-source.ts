export const PUBLISHER_SOURCE_TABLE_VERSION = 6;

export const FORGED_SOURCE_REASON = "forged_source" as const;

export const PUBLISHER_SOURCE_LANES: Readonly<Record<string, readonly string[]>> = Object.freeze({
  dispatch: Object.freeze(["notifications.dispatch.", "envoy.roles.v1.send.dispatch."]),
  github: Object.freeze(["notifications.github.", "notifications.ci."]),
  "dispatch-repair": Object.freeze(["notifications.github."]),
  envoy: Object.freeze([
    "notifications.envoy.brokerwake.",
    "notifications.envoy.notice.",
    "notifications.github.",
  ]),
  slack: Object.freeze(["notifications.slack."]),
  whatsapp: Object.freeze(["notifications.whatsapp."]),
  ghostwispr: Object.freeze(["notifications.ghostwispr."]),
});

const SENDER_CLAIMED_SOURCE = "agent";

export function publisherSourceAllowed(source: string, originSubject: string): boolean {
  if (source === "" || source === SENDER_CLAIMED_SOURCE) return true;
  if (!Object.hasOwn(PUBLISHER_SOURCE_LANES, source)) return false;
  return (PUBLISHER_SOURCE_LANES[source] ?? []).some((prefix) => originSubject.startsWith(prefix));
}
