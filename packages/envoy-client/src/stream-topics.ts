import {
  AGENT_TOPIC_PREFIX,
  LEGION_NOTICE_TOPIC_PREFIX,
  legacyTwin,
  normalizeSubscriptionTopic,
  ROLE_TOPIC_PREFIX,
  uncapturedTopicWarning,
} from "@legion/contracts";
import type { Interest } from "./transport";

export const EXCEPTION_TOPIC_PREFIX = "notifications.envoy.exceptions.";

export const STORED_TOPIC_KINDS: readonly string[] = [
  "agent",
  "dispatch",
  "github",
  "slack",
  "legion",
  "ghostwispr",
  "whatsapp",
  "team",
] as const;

export function isInboxOrRoleTopic(topic: string): boolean {
  return topic.startsWith(AGENT_TOPIC_PREFIX) || topic.startsWith(ROLE_TOPIC_PREFIX);
}

const PRIVATE_STREAM_SUBJECTS = [
  `${AGENT_TOPIC_PREFIX}>`,
  `${LEGION_NOTICE_TOPIC_PREFIX}>`,
  `${EXCEPTION_TOPIC_PREFIX}${AGENT_TOPIC_PREFIX}>`,
  `${EXCEPTION_TOPIC_PREFIX}notifications.team.>`,
  "notifications.envoy.kept.>",
  "notifications.envoy.resume.>",
  "notifications.envoy.takeover.>",
  "envoy.private.direct_send.>",
  "notifications.envoy.list.>",
  "notifications.envoy.deadletter.>",
];

const CONTROLLER_NOTICE_SUFFIX = ".controller";

export function controllerNoticeRole(topic: string): string | undefined {
  if (!topic.startsWith(LEGION_NOTICE_TOPIC_PREFIX) || !topic.endsWith(CONTROLLER_NOTICE_SUFFIX)) {
    return undefined;
  }
  const project = topic.slice(
    LEGION_NOTICE_TOPIC_PREFIX.length,
    topic.length - CONTROLLER_NOTICE_SUFFIX.length
  );
  if (project === "" || /[.*>]/.test(project)) return undefined;
  return `legion-${project}-controller`;
}

export function subjectsOverlap(a: string, b: string): boolean {
  const aTokens = a.split(".");
  const bTokens = b.split(".");
  for (let index = 0; index < aTokens.length && index < bTokens.length; index += 1) {
    const aToken = aTokens[index];
    const bToken = bTokens[index];
    if (aToken === ">" || bToken === ">") return true;
    if (aToken !== "*" && bToken !== "*" && aToken !== bToken) return false;
  }
  return aTokens.length === bTokens.length;
}

export function reachesPrivateStreamSubject(
  ownAgentSubject: string,
  topic: string,
  roles: readonly string[] = []
): boolean {
  if (!PRIVATE_STREAM_SUBJECTS.some((subject) => subjectsOverlap(topic, subject))) return false;
  const role = controllerNoticeRole(topic);
  if (role !== undefined) return !roles.includes(role);
  const own = topic === ownAgentSubject || legacyTwin(topic) === ownAgentSubject;
  return !own || /[*>]/.test(ownAgentSubject);
}

export function registrationTopics(
  ownAgentSubject: string,
  followed: Iterable<string>,
  roles: readonly string[] = []
): string[] {
  return [
    ...new Set([
      ownAgentSubject,
      ...[...followed].filter(
        (topic) => !reachesPrivateStreamSubject(ownAgentSubject, topic, roles)
      ),
    ]),
  ];
}

export function refusingEmptyTopics(topics: readonly string[]): {
  readonly named: readonly string[];
  readonly refusals: readonly string[];
} {
  const named = topics.filter((topic) => topic !== "");
  const refusals = named.length === topics.length ? [] : ['Envoy refused the empty topic ""'];
  return { named, refusals };
}

export function replayFollowedSubjects(
  ownAgentSubject: string,
  topics: Iterable<string>,
  heldForRole: (topic: string) => boolean = () => false
): string[] {
  const followed = [...topics].filter(
    (topic) =>
      !topic.startsWith(ROLE_TOPIC_PREFIX) &&
      !reachesPrivateStreamSubject(ownAgentSubject, topic) &&
      !heldForRole(topic)
  );
  return [...new Set([ownAgentSubject, ...followed])];
}

export function rememberedTopics(topics: readonly string[] | undefined): string[] {
  return (topics ?? []).filter((topic) => !isInboxOrRoleTopic(normalizeSubscriptionTopic(topic)));
}
