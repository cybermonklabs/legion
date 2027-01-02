import { utf8Bytes } from "./dispatch-text-rules";
import { PROJECT_KEY_PATTERN } from "./dispatch-tools-constants";
import {
  AGENT_INPUT_CUT_SUBJECT,
  DISPATCH_AGENT_PREFIX,
  ENVOY_AUTHORITY_INDEX_SUBJECT,
  ENVOY_AUTHORITY_PASS_SUBJECT,
  ENVOY_AUTHORITY_RECORD_PREFIX,
  ENVOY_BROKER_WAKE_PREFIX,
  ENVOY_CATCHUP_VISIBILITY_SUBJECT,
  ENVOY_CONTEXT_PREFIX,
  ENVOY_COPY_FENCE_PREFIX,
  ENVOY_DEAD_LETTER_PREFIX,
  ENVOY_MAILBOX_FENCE_PREFIX,
  ENVOY_NOTICE_PREFIX,
  ENVOY_RETIRE_PREFIX,
  ENVOY_ROLE_MAILBOX_PREFIX,
  ENVOY_SESSION_MAILBOX_PREFIX,
  ENVOY_TRANSFERS_BUCKET,
  GITHUB_MERGE_STATE_PREFIX,
  isNativeSessionId,
  legionTokenProject,
  parseMergeStateSubject,
} from "./envoy-native-subjects";
import { DISPATCH_KEY_PATTERN } from "./legion-roles";
import {
  AGENT_TOPIC_PREFIX,
  DISPATCH_ISSUE_TOPIC_PREFIX,
  DISPATCH_RECORD_TOPIC_PREFIX,
  ENVOY_KEPT_TOPIC_PREFIX,
  NO_PROJECT,
  PRIVATE_PREFIX,
  ROLE_TOPIC_PREFIX,
  SUBJECT_MAX_BYTES,
} from "./subject";

const NOTIFICATIONS = "notifications.";
const EXCEPTION_PREFIX = "notifications.envoy.exceptions.";

function cutExceptions(topic: string): { lead: string; wrapped: string } {
  let end = 0;
  while (topic.length - end > EXCEPTION_PREFIX.length && topic.startsWith(EXCEPTION_PREFIX, end)) {
    end += EXCEPTION_PREFIX.length;
  }
  return { lead: topic.slice(0, end), wrapped: topic.slice(end) };
}

function isLiteral(token: string | undefined): token is string {
  return token !== undefined && token !== "" && token !== "*" && token !== ">";
}

function projectOfToken(token: string | undefined): string {
  return token !== undefined && PROJECT_KEY_PATTERN.test(token) ? token : NO_PROJECT;
}

export function issueProject(key: string): string | undefined {
  const project = DISPATCH_KEY_PATTERN.exec(key)?.[1];
  return project !== undefined && PROJECT_KEY_PATTERN.test(project) ? project : undefined;
}

const LEGION_ROLE_TOKEN = /^legion-([a-z0-9]+)-[\s\S]/;

function projectOfLegionToken(token: string | undefined): string {
  return (token === undefined ? undefined : legionTokenProject(token)) ?? NO_PROJECT;
}

export function roleProject(role: string): string {
  return projectOfLegionToken(LEGION_ROLE_TOKEN.exec(role)?.[1]);
}

function roleLaneProject(rest: readonly string[]): string {
  return rest.length >= 2 ? projectOfToken(rest[0]) : roleProject(rest[0] ?? "");
}

function githubRepository([owner, repo]: readonly string[]): string {
  return owner === undefined || repo === undefined || (owner === "_" && repo === "_")
    ? ""
    : `${owner}/${repo}`;
}

export interface SubjectProject {
  readonly project: string;
  readonly repo: string;
  readonly ok: boolean;
}

interface SubjectProjectRow {
  readonly family: string;
  readonly read: (rest: readonly string[]) => { project: string; repo?: string };
}

const none = () => ({ project: NO_PROJECT });

const SUBJECT_PROJECT_ROWS: readonly SubjectProjectRow[] = [
  {
    family: "notifications.dispatch.issue.>",
    read: (rest) => ({ project: issueProject(rest[0] ?? "") ?? projectOfToken(rest[0]) }),
  },
  {
    family: "notifications.dispatch.document.>",
    read: (rest) => ({ project: projectOfToken(rest[0]) }),
  },
  {
    family: "notifications.dispatch.project.>",
    read: (rest) => ({ project: projectOfToken(rest[0]) }),
  },
  {
    family: "notifications.dispatch.record.>",
    read: (rest) => ({ project: projectOfToken(rest[0]) }),
  },
  {
    family: `${DISPATCH_AGENT_PREFIX}>`,
    read: (rest) => ({ project: projectOfToken(rest[0]) }),
  },
  { family: "notifications.dispatch.server.>", read: none },
  {
    family: "notifications.agent.>",
    read: (rest) => ({ project: rest.length >= 2 ? projectOfToken(rest[0]) : NO_PROJECT }),
  },
  { family: "notifications.role.>", read: (rest) => ({ project: roleLaneProject(rest) }) },
  {
    family: "notifications.legion.>",
    read: (rest) => ({ project: rest.length >= 2 ? projectOfLegionToken(rest[0]) : NO_PROJECT }),
  },
  {
    family: `${GITHUB_MERGE_STATE_PREFIX}>`,
    read: (rest) => ({ project: "", repo: githubRepository(rest.slice(1)) }),
  },
  {
    family: "notifications.github.>",
    read: (rest) => ({ project: "", repo: githubRepository(rest) }),
  },
  { family: "notifications.slack.>", read: none },
  { family: "notifications.ghostwispr.>", read: none },
  { family: "notifications.whatsapp.>", read: none },
  { family: "notifications.team.>", read: none },
  { family: "notifications.envoy.exceptions.>", read: none },
  {
    family: `${ENVOY_KEPT_TOPIC_PREFIX}>`,
    read: (rest) => {
      if (rest[0] === "daemon" && rest.length >= 3) {
        return { project: projectOfToken(rest[1]) };
      }
      const start = rest[0] === "for" && rest.length >= 4 ? 2 : 0;
      return rest[start] === "role" || rest[start] === "cursor"
        ? { project: roleLaneProject(rest.slice(start + 1)) }
        : { project: NO_PROJECT };
    },
  },
  {
    family: `${ENVOY_NOTICE_PREFIX}>`,
    read: (rest) => ({ project: rest.length >= 2 ? projectOfToken(rest[0]) : NO_PROJECT }),
  },
  { family: `${ENVOY_BROKER_WAKE_PREFIX}>`, read: none },
  { family: "notifications.envoy.resume.>", read: none },
  { family: "notifications.envoy.github_rate.>", read: none },
  { family: "envoy.private.direct_send.>", read: none },
  {
    family: "notifications.envoy.takeover.>",
    read: (rest) => ({
      project: rest.length === 4 ? projectOfToken(rest[0]) : roleProject(rest[0] ?? ""),
    }),
  },
  {
    family: "notifications.envoy.holder.>",
    read: (rest) => ({
      project: rest.length === 2 ? projectOfToken(rest[0]) : roleProject(rest[0] ?? ""),
    }),
  },
  { family: `${ENVOY_SESSION_MAILBOX_PREFIX}>`, read: none },
  { family: `${ENVOY_ROLE_MAILBOX_PREFIX}>`, read: none },
  { family: `${ENVOY_MAILBOX_FENCE_PREFIX}>`, read: none },
  { family: `${ENVOY_CONTEXT_PREFIX}>`, read: none },
  { family: `${ENVOY_AUTHORITY_RECORD_PREFIX}>`, read: none },
  { family: ENVOY_AUTHORITY_PASS_SUBJECT, read: none },
  { family: ENVOY_AUTHORITY_INDEX_SUBJECT, read: none },
  { family: `${ENVOY_COPY_FENCE_PREFIX}>`, read: none },
  { family: `${ENVOY_DEAD_LETTER_PREFIX}>`, read: none },
  { family: AGENT_INPUT_CUT_SUBJECT, read: none },
  { family: ENVOY_CATCHUP_VISIBILITY_SUBJECT, read: none },
  { family: `${ENVOY_RETIRE_PREFIX}>`, read: none },
  { family: `$KV.${ENVOY_TRANSFERS_BUCKET}.>`, read: none },
];

export function subjectProjectFamilies(): string[] {
  return SUBJECT_PROJECT_ROWS.map((row) => row.family);
}

function familyRest(family: string, subject: string): string | undefined {
  if (!family.endsWith(">")) return subject === family ? "" : undefined;
  const prefix = family.slice(0, -1);
  return subject.length > prefix.length && subject.startsWith(prefix)
    ? subject.slice(prefix.length)
    : undefined;
}

export function splitPrivate(name: string): { project: string; subject: string } | undefined {
  if (!name.startsWith(PRIVATE_PREFIX)) return undefined;
  const rest = name.slice(PRIVATE_PREFIX.length);
  const dot = rest.indexOf(".");
  if (dot < 0) return undefined;
  const project = rest.slice(0, dot);
  const subject = rest.slice(dot + 1);
  return PROJECT_KEY_PATTERN.test(project) &&
    subject.startsWith(NOTIFICATIONS) &&
    subject.length > NOTIFICATIONS.length
    ? { project, subject }
    : undefined;
}

export function publicForm(name: string): string {
  return splitPrivate(name)?.subject ?? name;
}

export function dispatchRecordSubjectParts(subject: string):
  | {
      project: string;
      issueKey: string;
      eventType: string;
    }
  | undefined {
  const wrapped = splitPrivate(subject);
  if (subject.startsWith(PRIVATE_PREFIX) && wrapped === undefined) return undefined;
  const canonical = wrapped?.subject ?? subject;
  if (!canonical.startsWith(DISPATCH_RECORD_TOPIC_PREFIX)) return undefined;
  const [project = "", issueKey = "", kind, verb, ...extra] = canonical
    .slice(DISPATCH_RECORD_TOPIC_PREFIX.length)
    .split(".");
  if (
    !PROJECT_KEY_PATTERN.test(project) ||
    !ISSUE_EVENT_KEY.test(issueKey) ||
    (wrapped !== undefined && wrapped.project !== project) ||
    (kind !== "plan" && kind !== "step" && kind !== "milestone") ||
    verb !== "recorded" ||
    extra.length !== 0
  ) {
    return undefined;
  }
  return { project, issueKey, eventType: `${kind}.${verb}` };
}

export function subjectProject(subject: string): SubjectProject {
  const { topic, project, exception } = unwrap(subject);
  const read = topic === undefined ? { project: "", repo: "", ok: false } : topicProject(topic);
  if (project !== undefined) return { project, repo: read.repo, ok: true };
  return exception && !read.ok ? { project: NO_PROJECT, repo: "", ok: true } : read;
}

function unwrap(subject: string): {
  topic?: string;
  project: string | undefined;
  exception: boolean;
} {
  let topic = subject;
  let project: string | undefined;
  let exception = false;
  for (;;) {
    const hidden = splitPrivate(topic);
    if (hidden === undefined) {
      const { lead, wrapped } = cutExceptions(topic);
      if (lead === "") return { topic, project, exception };
      topic = wrapped;
      exception = true;
      continue;
    }
    if (
      hidden.subject.startsWith(DISPATCH_RECORD_TOPIC_PREFIX) &&
      dispatchRecordSubjectParts(topic) === undefined
    ) {
      return { project, exception };
    }
    project ??= hidden.project;
    topic = hidden.subject;
  }
}

function topicProject(subject: string): SubjectProject {
  for (const row of SUBJECT_PROJECT_ROWS) {
    const rest = familyRest(row.family, subject);
    if (rest !== undefined) {
      const read = row.read(rest.split("."));
      return { project: read.project, repo: read.repo ?? "", ok: true };
    }
  }
  if (!subject.startsWith(NOTIFICATIONS)) return { project: "", repo: "", ok: false };
  return { project: NO_PROJECT, repo: "", ok: true };
}

/** The four forms that carry a copy for one session. */
export type PerSessionFormKind = "dispatch" | "merge_state" | "broker_wake" | "notice";

function projectSession(subject: string, prefix: string): string | undefined {
  const [project = "", session, ...extra] = subject.slice(prefix.length).split(".");
  return extra.length === 0 && (project === NO_PROJECT || PROJECT_KEY_PATTERN.test(project))
    ? session
    : undefined;
}

const PER_SESSION_FORMS: readonly {
  readonly kind: PerSessionFormKind;
  readonly prefix: string;
  readonly session: (subject: string) => string | undefined;
}[] = [
  {
    kind: "dispatch",
    prefix: DISPATCH_AGENT_PREFIX,
    session: (subject) => projectSession(subject, DISPATCH_AGENT_PREFIX),
  },
  {
    kind: "merge_state",
    prefix: GITHUB_MERGE_STATE_PREFIX,
    session: (subject) => parseMergeStateSubject(subject)?.sid,
  },
  {
    kind: "broker_wake",
    prefix: ENVOY_BROKER_WAKE_PREFIX,
    session: (subject) => subject.slice(ENVOY_BROKER_WAKE_PREFIX.length),
  },
  {
    kind: "notice",
    prefix: ENVOY_NOTICE_PREFIX,
    session: (subject) => projectSession(subject, ENVOY_NOTICE_PREFIX),
  },
];

/**
 * Which of the four per-session forms `subject` is and the session it names; undefined for every
 * other subject, including one under a form's prefix that is not well formed.
 */
export function perSessionForm(
  subject: string
): { kind: PerSessionFormKind; session: string } | undefined {
  const form = PER_SESSION_FORMS.find((candidate) => subject.startsWith(candidate.prefix));
  if (form === undefined || utf8Bytes(subject) > SUBJECT_MAX_BYTES) return undefined;
  const session = form.session(subject);
  return session !== undefined && isNativeSessionId(session)
    ? { kind: form.kind, session }
    : undefined;
}

/** Well formed or not: a subject that `perSessionForm` answers nothing for is no session's. */
export function underPerSessionFormPrefix(subject: string): boolean {
  return PER_SESSION_FORMS.some((form) => subject.startsWith(form.prefix));
}

function keptLane(topic: string): { kind: string; rest: string[] } | undefined {
  if (!topic.startsWith(ENVOY_KEPT_TOPIC_PREFIX)) return undefined;
  const [kind, ...rest] = topic.slice(ENVOY_KEPT_TOPIC_PREFIX.length).split(".");
  return kind === "role" || kind === "cursor" ? { kind, rest } : undefined;
}

export function canonicalTopic(topic: string): { canonical: string; legacy: boolean } {
  const unchanged = { canonical: topic, legacy: false };
  if (topic.startsWith(DISPATCH_ISSUE_TOPIC_PREFIX)) {
    const rest = topic.slice(DISPATCH_ISSUE_TOPIC_PREFIX.length);
    const project = issueProject(rest.split(".")[0] ?? "");
    return project === undefined
      ? unchanged
      : { canonical: `${DISPATCH_ISSUE_TOPIC_PREFIX}${project}.${rest}`, legacy: true };
  }
  if (topic.startsWith(AGENT_TOPIC_PREFIX)) {
    const rest = topic.slice(AGENT_TOPIC_PREFIX.length).split(".");
    return rest.length === 1 && isLiteral(rest[0])
      ? { canonical: `${AGENT_TOPIC_PREFIX}*.${rest[0]}`, legacy: true }
      : unchanged;
  }
  if (topic.startsWith(ROLE_TOPIC_PREFIX)) {
    const rest = topic.slice(ROLE_TOPIC_PREFIX.length).split(".");
    return rest.length === 1 && isLiteral(rest[0])
      ? { canonical: `${ROLE_TOPIC_PREFIX}${roleProject(rest[0])}.${rest[0]}`, legacy: true }
      : unchanged;
  }
  const { lead, wrapped } = cutExceptions(topic);
  if (lead !== "") {
    const inner = canonicalTopic(wrapped);
    return inner.legacy ? { canonical: `${lead}${inner.canonical}`, legacy: true } : unchanged;
  }
  const kept = keptLane(topic);
  if (kept !== undefined && kept.rest.length === 1 && isLiteral(kept.rest[0])) {
    const role = kept.rest[0];
    return {
      canonical: `${ENVOY_KEPT_TOPIC_PREFIX}${kept.kind}.${roleProject(role)}.${role}`,
      legacy: true,
    };
  }
  return unchanged;
}

function isProjectPosition(token: string | undefined): boolean {
  return (
    token !== undefined &&
    (PROJECT_KEY_PATTERN.test(token) || token === NO_PROJECT || token === "*")
  );
}

export function legacyTwin(canonical: string): string | undefined {
  if (canonical.startsWith(DISPATCH_ISSUE_TOPIC_PREFIX)) {
    const [project, key, ...rest] = canonical.slice(DISPATCH_ISSUE_TOPIC_PREFIX.length).split(".");
    if (key === undefined || project === undefined) return undefined;
    const keyProject = issueProject(key);
    if (keyProject === undefined || project !== keyProject) return undefined;
    return [`${DISPATCH_ISSUE_TOPIC_PREFIX}${key}`, ...rest].join(".");
  }
  for (const prefix of [AGENT_TOPIC_PREFIX, ROLE_TOPIC_PREFIX]) {
    if (canonical.startsWith(prefix)) {
      const rest = canonical.slice(prefix.length).split(".");
      return rest.length === 2 && isProjectPosition(rest[0]) && isLiteral(rest[1])
        ? `${prefix}${rest[1]}`
        : undefined;
    }
  }
  const { lead, wrapped } = cutExceptions(canonical);
  if (lead !== "") {
    const twin = legacyTwin(wrapped);
    return twin === undefined ? undefined : `${lead}${twin}`;
  }
  const kept = keptLane(canonical);
  if (kept !== undefined && kept.rest.length === 2 && isProjectPosition(kept.rest[0])) {
    const role = kept.rest[1];
    return isLiteral(role) ? `${ENVOY_KEPT_TOPIC_PREFIX}${kept.kind}.${role}` : undefined;
  }
  return undefined;
}

export function topicForms(topic: string): string[] {
  const { canonical, legacy } = canonicalTopic(topic);
  if (legacy) return [topic, canonical];
  const twin = legacyTwin(topic);
  return twin === undefined ? [topic] : [topic, twin];
}

export function canonicalRole(role: string): { project: string; name: string; legacy: boolean } {
  const dot = role.indexOf(".");
  if (dot >= 0) {
    const project = role.slice(0, dot);
    const name = role.slice(dot + 1);
    if (
      (PROJECT_KEY_PATTERN.test(project) || project === NO_PROJECT) &&
      name !== "" &&
      !name.includes(".")
    ) {
      return { project, name, legacy: false };
    }
  }
  return { project: roleProject(role), name: role, legacy: true };
}

const ISSUE_EVENT_KEY = /^([A-Z][A-Z0-9]*)-[0-9]+$/;

export function issueEventKey(subject: string): { key: string; legacy: boolean } | undefined {
  if (!subject.startsWith(DISPATCH_ISSUE_TOPIC_PREFIX)) return undefined;
  const [first = "", second = ""] = subject.slice(DISPATCH_ISSUE_TOPIC_PREFIX.length).split(".");
  if (ISSUE_EVENT_KEY.test(first)) return { key: first, legacy: true };
  if (ISSUE_EVENT_KEY.exec(second)?.[1] === first) return { key: second, legacy: false };
  return undefined;
}

export function roleClaimKey(project: string, role: string): string {
  return project === roleProject(role) ? role : `${project}.${role}`;
}

export function claimProject(role: string, requested?: string): string | Error {
  const own = roleProject(role);
  if (requested === undefined || requested === "") return own;
  if (own !== NO_PROJECT) {
    return requested === own
      ? own
      : new Error(
          `role ${role} works for project ${own}, and a claim of it cannot ask for project ${requested}`
        );
  }
  if (!PROJECT_KEY_PATTERN.test(requested) && requested !== NO_PROJECT) {
    return new Error(
      `a claim of role ${role} asks for project ${requested}, which is no project key`
    );
  }
  return requested;
}

export function parseRoleClaimKey(key: string): { project: string; role: string } {
  const dot = key.indexOf(".");
  if (dot >= 0) {
    const project = key.slice(0, dot);
    const role = key.slice(dot + 1);
    if (
      (PROJECT_KEY_PATTERN.test(project) || project === NO_PROJECT) &&
      role !== "" &&
      !role.includes(".")
    ) {
      return { project, role };
    }
  }
  return { project: roleProject(key), role: key };
}
