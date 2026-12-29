import { ENVOY_BROKER_WAKE_PREFIX, ENVOY_NOTICE_PREFIX } from "./envoy-native-subjects";

export const PUBLISHER_SOURCE_TABLE_VERSION = 8;

export const FORGED_SOURCE_REASON = "forged_source" as const;

export const PUBLISHER_SOURCE_LANES: Readonly<Record<string, readonly string[]>> = Object.freeze({
  dispatch: Object.freeze([
    "notifications.dispatch.",
    "envoy.roles.v1.send.dispatch.",
    "notifications.envoy.github_rate.",
  ]),
  github: Object.freeze(["notifications.github.", "notifications.ci."]),
  "dispatch-repair": Object.freeze(["notifications.github."]),
  envoy: Object.freeze([ENVOY_BROKER_WAKE_PREFIX, ENVOY_NOTICE_PREFIX, "notifications.github."]),
  slack: Object.freeze(["notifications.slack."]),
  whatsapp: Object.freeze(["notifications.whatsapp."]),
  ghostwispr: Object.freeze(["notifications.ghostwispr."]),
  "legion-daemon": Object.freeze(["notifications.envoy.github_rate."]),
});

const SENDER_CLAIMED_SOURCE = "agent";

export function publisherSourceAllowed(source: string, originSubject: string): boolean {
  if (source === "" || source === SENDER_CLAIMED_SOURCE) return true;
  if (!Object.hasOwn(PUBLISHER_SOURCE_LANES, source)) return false;
  return (PUBLISHER_SOURCE_LANES[source] ?? []).some((prefix) => originSubject.startsWith(prefix));
}
