import { metered } from "./cost-meter";
export const PUBLISHER_SOURCE_TABLE_VERSION = 7;

export const FORGED_SOURCE_REASON = "forged_source" as const;

const PROGRAM_TOPIC_PREFIX = "notifications.team.program.";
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
  program: Object.freeze([PROGRAM_TOPIC_PREFIX]),
});

const SENDER_CLAIMED_SOURCE = "agent";

function publisherSourceAllowedUnmetered(source: string, originSubject: string): boolean {
  const lanes = Object.hasOwn(PUBLISHER_SOURCE_LANES, source) ? PUBLISHER_SOURCE_LANES[source] : [];
  if (lanes?.some((prefix) => originSubject.startsWith(prefix))) return true;
  return (
    (source === "" || source === SENDER_CLAIMED_SOURCE) &&
    !originSubject.startsWith(PROGRAM_TOPIC_PREFIX)
  );
}

export const publisherSourceAllowed = metered("publisherSourceAllowed", publisherSourceAllowedUnmetered);
