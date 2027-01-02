import {
  AGENT_TOPIC_PREFIX,
  GITHUB_KINDS_NAMED_ONLY,
  GITHUB_TOPIC_PREFIX,
  LEGION_NOTICE_TOPIC_PREFIX,
  legacyTwin,
  normalizeSubscriptionTopic,
  ROLE_TOPIC_PREFIX,
  topicForms,
} from "@legion/contracts";
import { isTaskSubagentAddress } from "./task-subagent-address";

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

export function registrySubscriptionTopics(registered: readonly string[] | undefined): {
  topics: string[];
  shortKeys: Map<string, string> | undefined;
} {
  const topics: string[] = [];
  let shortKeys: Map<string, string> | undefined;
  for (const key of registered ?? []) {
    if (key.startsWith("notifications.")) {
      topics.push(key);
      continue;
    }
    const canonical = normalizeSubscriptionTopic(key);
    if (canonical !== key) {
      shortKeys ??= new Map();
      shortKeys.set(canonical, key);
    }
  }
  return { topics, shortKeys };
}

export function namedShortRegistryRemovals(
  named: readonly string[] | undefined,
  removed: readonly string[],
  observed: ReadonlyMap<string, string> | undefined
): ReadonlyMap<string, string> | undefined {
  if (named === undefined || observed === undefined) return undefined;
  let exact: Map<string, string> | undefined;
  for (const topic of named) {
    const key = observed.get(topic);
    if (key === undefined || isInboxOrRoleTopic(topic) || removed.includes(topic)) {
      continue;
    }
    exact ??= new Map();
    exact.set(topic, key);
  }
  return exact;
}

export function isInboxOrRoleTopic(topic: string): boolean {
  return topic.startsWith(AGENT_TOPIC_PREFIX) || topic.startsWith(ROLE_TOPIC_PREFIX);
}

export function shortKeysForRetry(
  pending: readonly string[] | undefined,
  observed: ReadonlyMap<string, string> | undefined
): readonly string[] {
  if (pending === undefined || observed === undefined) return [];
  return pending.filter((key) => {
    const full = normalizeSubscriptionTopic(key);
    return !isInboxOrRoleTopic(full) && observed.get(full) === key;
  });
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

const NO_GITHUB_EVENT = /^no GitHub event for (\S+) in /;
const UNVERIFIED_GITHUB_WIRING = /^could not verify GitHub wiring for (\S+): /;
const GITHUB_COLON_WARNING =
  /^((?:notifications\.)?github\.\S+): "(?:[^"\\]|\\.)*" (?:is a kind only as a topic's last token|after )/;

const LISTENER_GITHUB_KINDS = new Set([
  ...GITHUB_KINDS_NAMED_ONLY,
  "comment",
  "default_branch",
  "github_app_authorization",
  "installation",
  "installation_repositories",
  "issue",
  "job",
  "mention",
  "merge_group",
  "pr",
  "push",
  "repository",
  "review",
  "sub_issue",
  "workflow",
]);

function githubRepositoryKey(topic: string): string | undefined {
  if (!topic.startsWith(GITHUB_TOPIC_PREFIX)) return undefined;
  const parts = topic.slice(GITHUB_TOPIC_PREFIX.length).split(".");
  const owner = parts[0];
  if (!owner || parts.length < 3 || /[*>]/.test(owner)) return undefined;

  let end = 2;
  while (true) {
    const part = parts[end];
    if (part === undefined || part === "*" || part === ">") break;
    const isKind =
      part === "body" || part === "readiness"
        ? end === parts.length - 1
        : LISTENER_GITHUB_KINDS.has(part);
    if (isKind) break;
    end += 1;
  }
  const repo = parts.slice(1, end).join("_");
  return repo === "" || /[*>]/.test(repo) ? undefined : `${owner}/${repo}`;
}

function warnedTopic(warning: string): string | undefined {
  const [word = ""] = warning.split(" ", 1);
  if (!word.includes(".")) return undefined;
  return word.endsWith(":") ? (GITHUB_COLON_WARNING.exec(warning)?.[1] ?? word) : word;
}

export function isSubagentAddressOldFormNotice(warning: string): boolean {
  const raw = /^(\S+) is the old form of /.exec(warning)?.[1];
  if (raw === undefined) return false;
  const topic = normalizeSubscriptionTopic(raw);
  return (
    topic.startsWith(AGENT_TOPIC_PREFIX) &&
    isTaskSubagentAddress(topic.slice(AGENT_TOPIC_PREFIX.length))
  );
}

export function warningsForNamedTopics(
  answer: {
    readonly session_id?: string | undefined;
    readonly warnings?: readonly string[] | undefined;
  },
  named: readonly string[]
): string[] {
  if (answer.warnings === undefined || answer.warnings.length === 0) return [];
  const asked = new Set<string>();
  const repositories = new Set<string>();
  for (const name of named) {
    const topic = normalizeSubscriptionTopic(name);
    for (const form of topicForms(topic)) asked.add(form);
    const base = topic.endsWith(".>") ? githubRepositoryKey(topic.slice(0, -2)) : undefined;
    const repository = base ?? githubRepositoryKey(topic);
    if (repository !== undefined) repositories.add(repository);
  }
  return answer.warnings.filter((warning) => {
    if (isSubagentAddressOldFormNotice(warning)) return false;
    const repository =
      NO_GITHUB_EVENT.exec(warning)?.[1] ?? UNVERIFIED_GITHUB_WIRING.exec(warning)?.[1];
    if (repository !== undefined) return repositories.has(repository);
    const topic = warnedTopic(warning);
    return topic === undefined || asked.has(normalizeSubscriptionTopic(topic));
  });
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
