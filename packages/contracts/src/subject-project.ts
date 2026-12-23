import { PROJECT_KEY_PATTERN } from "./dispatch-tools-constants";
import {
  AGENT_INPUT_CUT_SUBJECT,
  ENVOY_AUTHORITY_INDEX_SUBJECT,
  ENVOY_AUTHORITY_PASS_SUBJECT,
  ENVOY_AUTHORITY_RECORD_PREFIX,
  ENVOY_BROKER_WAKE_PREFIX,
  ENVOY_CATCHUP_VISIBILITY_SUBJECT,
  ENVOY_CATCHUP_WITNESS_SUBJECT,
  ENVOY_CONTEXT_PREFIX,
  ENVOY_COPY_FENCE_PREFIX,
  ENVOY_DEAD_LETTER_PREFIX,
  ENVOY_MAILBOX_FENCE_PREFIX,
  ENVOY_NATIVE_SESSION_ID_MAX_BYTES,
  ENVOY_NOTICE_PREFIX,
  ENVOY_RETIRE_PREFIX,
  ENVOY_ROLE_MAILBOX_PREFIX,
  ENVOY_SESSION_ID_PATTERN,
  ENVOY_SESSION_MAILBOX_PREFIX,
  ENVOY_TRANSFERS_BUCKET,
  GITHUB_MERGE_STATE_PREFIX,
  legionTokenProject,
  PULL_REQUEST_NUMBER_PATTERN,
  SUBJECT_TOKEN_PATTERN,
} from "./envoy-native-subjects";
import { DISPATCH_KEY_PATTERN } from "./legion-roles";
import {
  AGENT_TOPIC_PREFIX,
  DISPATCH_ISSUE_TOPIC_PREFIX,
  GITHUB_TOPIC_PREFIX,
  NO_PROJECT,
  ROLE_TOPIC_PREFIX,
} from "./subject";

const NOTIFICATIONS = "notifications.";
const EXCEPTION_PREFIX = "notifications.envoy.exceptions.";
const KEPT_PREFIX = "notifications.envoy.kept.";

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

/** The repository of the merge-state copy `subject` names, `owner/name` as it writes both, or
 * undefined for any other subject. It refuses what `parseMergeStateSubject` refuses, through the
 * constants that parser reads, since the barrel carries no function of native delivery. */
function mergeStateRepository(subject: string): string | undefined {
  if (!subject.startsWith(GITHUB_MERGE_STATE_PREFIX)) return undefined;
  const [sid = "", owner = "", repo = "", pullRequest = "", ...extra] = subject
    .slice(GITHUB_MERGE_STATE_PREFIX.length)
    .split(".");
  return extra.length === 0 &&
    sid.length <= ENVOY_NATIVE_SESSION_ID_MAX_BYTES &&
    ENVOY_SESSION_ID_PATTERN.test(sid) &&
    SUBJECT_TOKEN_PATTERN.test(owner) &&
    SUBJECT_TOKEN_PATTERN.test(repo) &&
    PULL_REQUEST_NUMBER_PATTERN.test(pullRequest)
    ? `${owner}/${repo}`
    : undefined;
}

/** A GitHub name's repository, `owner/name` as the name writes both: its owner and name tokens, or
 * for a merge-state copy, whose owner and name tokens are `_`, the ones after its session. A name
 * with fewer tokens, or with `_` for both and no merge-state copy, names none, never `_/_`. */
function githubRepository(rest: readonly string[]): string {
  const copy = mergeStateRepository(`${GITHUB_TOPIC_PREFIX}${rest.join(".")}`);
  if (copy !== undefined) return copy;
  if (rest.length < 2 || (rest[0] === "_" && rest[1] === "_")) return "";
  return `${rest[0]}/${rest[1]}`;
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
    family: "notifications.github.>",
    read: (rest) => ({ project: "", repo: githubRepository(rest) }),
  },
  { family: "notifications.slack.>", read: none },
  { family: "notifications.ghostwispr.>", read: none },
  { family: "notifications.whatsapp.>", read: none },
  { family: "notifications.team.>", read: none },
  {
    family: "notifications.envoy.exceptions.>",
    read: (rest) => {
      const wrapped = subjectProject(rest.join("."));
      return wrapped.ok
        ? { project: wrapped.project, repo: wrapped.repo }
        : { project: NO_PROJECT };
    },
  },
  {
    family: "notifications.envoy.kept.>",
    read: (rest) => {
      const start = rest[0] === "for" && rest.length >= 4 ? 2 : 0;
      return rest[start] === "role" || rest[start] === "cursor"
        ? { project: roleLaneProject(rest.slice(start + 1)) }
        : { project: NO_PROJECT };
    },
  },
  // The listener's notice to a session (`ENVOY_NOTICE_PREFIX`), named under its project as the
  // token after the prefix, `NO_PROJECT` for none; a name without the session after it names none.
  {
    family: `${ENVOY_NOTICE_PREFIX}>`,
    read: (rest) => ({ project: rest.length >= 2 ? projectOfToken(rest[0]) : NO_PROJECT }),
  },
  // The secrets broker's wake of one session (`ENVOY_BROKER_WAKE_PREFIX`), which names a session
  // and no project.
  { family: `${ENVOY_BROKER_WAKE_PREFIX}>`, read: none },
  { family: "notifications.envoy.resume.>", read: none },
  { family: "notifications.envoy.github_rate.>", read: none },
  {
    family: "notifications.envoy.takeover.>",
    read: (rest) => ({
      project: rest.length === 4 ? projectOfToken(rest[0]) : roleProject(rest[0] ?? ""),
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
  { family: ENVOY_CATCHUP_WITNESS_SUBJECT, read: none },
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

export function subjectProject(subject: string): SubjectProject {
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

function keptLane(topic: string): { kind: string; rest: string[] } | undefined {
  if (!topic.startsWith(KEPT_PREFIX)) return undefined;
  const [kind, ...rest] = topic.slice(KEPT_PREFIX.length).split(".");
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
  if (topic.startsWith(EXCEPTION_PREFIX)) {
    const wrapped = canonicalTopic(topic.slice(EXCEPTION_PREFIX.length));
    return wrapped.legacy
      ? { canonical: `${EXCEPTION_PREFIX}${wrapped.canonical}`, legacy: true }
      : unchanged;
  }
  const kept = keptLane(topic);
  if (kept !== undefined && kept.rest.length === 1 && isLiteral(kept.rest[0])) {
    const role = kept.rest[0];
    return { canonical: `${KEPT_PREFIX}${kept.kind}.${roleProject(role)}.${role}`, legacy: true };
  }
  return unchanged;
}

function familyToken(token: string | undefined, name: string): boolean {
  return token === name || token === "*";
}

const issueKeyToken = (token: string) => token.includes("-");
const issueTypeToken = (token: string) => !token.includes("-");

function issueFilterMatches(tokens: readonly string[], ...lead: ((token: string) => boolean)[]) {
  const open = tokens.at(-1) === ">";
  const fixed = open ? tokens.slice(0, -1) : tokens;
  if (!open && fixed.length < lead.length + 2) return false;
  return fixed.every((token, i) => token === "*" || (lead[i] ?? issueTypeToken)(token));
}

// The old-only filter reading must agree with Go's LegacyIssueFilter, not just canonicalTopic.
function legacyIssueFilter(topic: string): string | undefined {
  if (topic.startsWith(EXCEPTION_PREFIX)) {
    const canonical = legacyIssueFilter(topic.slice(EXCEPTION_PREFIX.length));
    return canonical === undefined ? undefined : EXCEPTION_PREFIX + canonical;
  }
  const tokens = topic.split(".");
  if (
    tokens.length < 4 ||
    !familyToken(tokens[0], "notifications") ||
    !familyToken(tokens[1], "dispatch") ||
    !familyToken(tokens[2], "issue")
  ) {
    return undefined;
  }
  const rest = tokens.slice(3);
  return issueKeyToken(rest[0] ?? "") ||
    (issueFilterMatches(rest, issueKeyToken) &&
      !issueFilterMatches(rest, (token) => PROJECT_KEY_PATTERN.test(token), issueKeyToken))
    ? `${DISPATCH_ISSUE_TOPIC_PREFIX}*.${rest.join(".")}`
    : undefined;
}

const ISSUE_FAMILY = DISPATCH_ISSUE_TOPIC_PREFIX.slice(0, -1).split(".");

/** One issue (project and key), one project's issues (project only), or the issues the context's
 * scope permits (neither). The kind keeps a missing hint distinct from the widest hint. */
export type IssueReloadHint =
  | { readonly kind: "issue"; readonly project: string; readonly key: string }
  | { readonly kind: "project"; readonly project: string }
  | { readonly kind: "scope" };

/** Applied follows name reloadable Dispatch issue state, not a recovery of lost events. Entries
 * are distinct, sorted by project then key with empty values first; broader entries keep narrower
 * ones. */
export function issueReloadHints(follows: readonly string[]): IssueReloadHint[] {
  const hints = new Map<string, IssueReloadHint>();
  for (const follow of follows) {
    const hint = issueReloadHint(follow);
    if (hint === undefined) continue;
    const project = hint.kind === "scope" ? "" : hint.project;
    const key = hint.kind === "issue" ? hint.key : "";
    hints.set(`${project}.${key}`, hint);
  }
  return [...hints].sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0)).map(([, hint]) => hint);
}

function issueReloadHint(follow: string): IssueReloadHint | undefined {
  const canonical = canonicalTopic(follow);
  const form = canonical.legacy ? canonical.canonical : (legacyIssueFilter(follow) ?? follow);
  const tokens = form.split(".");
  for (const [i, name] of ISSUE_FAMILY.entries()) {
    if (i === tokens.length - 1 && tokens[i] === ">") return { kind: "scope" };
    if (i >= tokens.length || !familyToken(tokens[i], name)) return undefined;
  }
  const rest = tokens.slice(ISSUE_FAMILY.length);
  if (!issueFilterMatches(rest, (token) => PROJECT_KEY_PATTERN.test(token), issueKeyToken)) {
    return undefined;
  }
  if (isLiteral(rest[1])) {
    const project = issueProject(rest[1]);
    if (project === undefined || (isLiteral(rest[0]) && rest[0] !== project)) return undefined;
    return { kind: "issue", project, key: rest[1] };
  }
  return isLiteral(rest[0]) ? { kind: "project", project: rest[0] } : { kind: "scope" };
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
  if (canonical.startsWith(EXCEPTION_PREFIX)) {
    const twin = legacyTwin(canonical.slice(EXCEPTION_PREFIX.length));
    return twin === undefined ? undefined : `${EXCEPTION_PREFIX}${twin}`;
  }
  const kept = keptLane(canonical);
  if (kept !== undefined && kept.rest.length === 2 && isProjectPosition(kept.rest[0])) {
    const role = kept.rest[1];
    return isLiteral(role) ? `${KEPT_PREFIX}${kept.kind}.${role}` : undefined;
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
