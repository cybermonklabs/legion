import { PROJECT_KEY_PATTERN } from "./dispatch-tools-constants";
import { ENVOY_BROKER_WAKE_PREFIX, ENVOY_NOTICE_PREFIX } from "./envoy-native-subjects";

export const PUBLISHER_SOURCE_TABLE_VERSION = 10;

export const FORGED_SOURCE_REASON = "forged_source" as const;

export const PROGRAM_TOPIC_PREFIX = "notifications.team.program.";
export const PUBLISHER_SOURCE_LANES: Readonly<Record<string, readonly string[]>> = Object.freeze({
  dispatch: Object.freeze([
    "notifications.dispatch.",
    "envoy.roles.v1.send.dispatch.",
    "notifications.envoy.github_rate.",
    "private.*.notifications.dispatch.record.",
  ]),
  github: Object.freeze(["notifications.github.", "notifications.ci."]),
  "dispatch-repair": Object.freeze(["notifications.github."]),
  envoy: Object.freeze([ENVOY_BROKER_WAKE_PREFIX, ENVOY_NOTICE_PREFIX, "notifications.github."]),
  slack: Object.freeze(["notifications.slack."]),
  whatsapp: Object.freeze(["notifications.whatsapp."]),
  ghostwispr: Object.freeze(["notifications.ghostwispr."]),
  "legion-daemon": Object.freeze(["notifications.envoy.github_rate."]),
  program: Object.freeze([PROGRAM_TOPIC_PREFIX]),
});

const SENDER_CLAIMED_SOURCE = "agent";

function onPublisherLane(lane: string, subject: string): boolean {
  const [before = "", after] = lane.split("*.");
  if (after === undefined) return subject.startsWith(lane);
  if (!subject.startsWith(before)) return false;
  const [project = "", ...rest] = subject.slice(before.length).split(".");
  return PROJECT_KEY_PATTERN.test(project) && rest.join(".").startsWith(after);
}

export function publisherSourceAllowed(source: string, originSubject: string): boolean {
  const lanes = Object.hasOwn(PUBLISHER_SOURCE_LANES, source) ? PUBLISHER_SOURCE_LANES[source] : [];
  if (lanes?.some((lane) => onPublisherLane(lane, originSubject))) return true;
  return (
    (source === "" || source === SENDER_CLAIMED_SOURCE) &&
    !originSubject.startsWith(PROGRAM_TOPIC_PREFIX)
  );
}
