import { PROJECT_KEY_PATTERN } from "./dispatch-tools-constants";
import {
  AGENT_INPUT_CUT_SUBJECT,
  ENVOY_AUTHORITY_INDEX_SUBJECT,
  ENVOY_AUTHORITY_PASS_SUBJECT,
  ENVOY_AUTHORITY_RECORD_PREFIX,
  ENVOY_CATCHUP_VISIBILITY_SUBJECT,
  ENVOY_CATCHUP_WITNESS_SUBJECT,
  ENVOY_CONTEXT_PREFIX,
  ENVOY_COPY_FENCE_PREFIX,
  ENVOY_DEAD_LETTER_PREFIX,
  ENVOY_MAILBOX_FENCE_PREFIX,
  ENVOY_RETIRE_PREFIX,
  ENVOY_ROLE_MAILBOX_PREFIX,
  ENVOY_SESSION_MAILBOX_PREFIX,
  ENVOY_TRANSFERS_BUCKET,
  legionTokenProject,
} from "./envoy-native-subjects";
import { DISPATCH_KEY_PATTERN } from "./legion-roles";
import {
  AGENT_TOPIC_PREFIX,
  DISPATCH_ISSUE_TOPIC_PREFIX,
  NO_PROJECT,
  ROLE_TOPIC_PREFIX,
} from "./subject";

/**
 * The readers of a message name's project, and of the two forms of the names the rename moves:
 * an issue's events, an agent's messages and a role's lane each gained the project as a token of
 * their own (`dispatchIssueSubject`, `agentSubject`, `roleSubject`). Every reader takes both
 * forms until the old one is refused. The Go readers are the hand-written twins of these
 * (packages/envoy/internal/contracts/subject_project.go), and fixtures/subject-project.json is one
 * table both run.
 */

const NOTIFICATIONS = "notifications.";
const EXCEPTION_PREFIX = "notifications.envoy.exceptions.";
const KEPT_PREFIX = "notifications.envoy.kept.";

function isLiteral(token: string | undefined): token is string {
  return token !== undefined && token !== "" && token !== "*" && token !== ">";
}

/** A token in a new-form name's project position read as a project: a project key is itself, and
 * `NO_PROJECT`, a wildcard and anything else name no project. */
function projectOfToken(token: string | undefined): string {
  return token !== undefined && PROJECT_KEY_PATTERN.test(token) ? token : NO_PROJECT;
}

/** The project of an issue key (`INFRA` of `INFRA-12`), or undefined for a token that is no issue
 * key: `DISPATCH_KEY_PATTERN` with a project part that is a project key. */
export function issueProject(key: string): string | undefined {
  const project = DISPATCH_KEY_PATTERN.exec(key)?.[1];
  return project !== undefined && PROJECT_KEY_PATTERN.test(project) ? project : undefined;
}

// The tail is `[\s\S]`, any character a line terminator among them, as the Go twin's
// non-empty rest is (subject_project.go RoleProject): `.` matches no line terminator.
const LEGION_ROLE_TOKEN = /^legion-([a-z0-9]+)-[\s\S]/;

/** The project of a Legion deployment's token (`legionTokenProject`), `NO_PROJECT` for a token
 * that names none. The token is checked before it is upper-cased, so a name whose upper case only
 * a Unicode table makes a key (`ßk`) reads as it does in the Go twin. */
function projectOfLegionToken(token: string | undefined): string {
  return (token === undefined ? undefined : legionTokenProject(token)) ?? NO_PROJECT;
}

export function roleProject(role: string): string {
  return projectOfLegionToken(LEGION_ROLE_TOKEN.exec(role)?.[1]);
}

function roleLaneProject(rest: readonly string[]): string {
  return rest.length >= 2 ? projectOfToken(rest[0]) : roleProject(rest[0] ?? "");
}

export interface SubjectProject {
  /** The project, `NO_PROJECT` for a name of none, and "" for a GitHub name, which names a
   * repository and no project. */
  readonly project: string;
  /** A GitHub name's repository, `owner/name` as the name writes both (sanitized), else "". */
  readonly repo: string;
  /** False only for a name that does not begin `notifications.` and that no row names. */
  readonly ok: boolean;
}

interface SubjectProjectRow {
  readonly family: string;
  readonly read: (rest: readonly string[]) => { project: string; repo?: string };
}

const none = () => ({ project: NO_PROJECT });

/**
 * One row for every family the notification stream carries and for the role lanes, which it does
 * not. A family with no row reads as no project, which is never a guess at a project: the bus
 * census (packages/envoy/internal/bus/subject_project_coverage_test.go) holds the Go twin of this
 * table to the stream's own subject list, so a family the stream gains has a row before any
 * reader meets it. A family is a prefix and `>`, every name under it, or one literal subject.
 */
const SUBJECT_PROJECT_ROWS: readonly SubjectProjectRow[] = [
  // Dispatch's issue events: the new form names the project first, and the old form's project is
  // its key's.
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
  // The Legion records of a run of an issue (`dispatchRecordSubject`), named under the issue's
  // project before its key.
  {
    family: "notifications.dispatch.record.>",
    read: (rest) => ({ project: projectOfToken(rest[0]) }),
  },
  { family: "notifications.dispatch.server.>", read: none },
  // One session's messages: the new form names a project, the old form none.
  {
    family: "notifications.agent.>",
    read: (rest) => ({ project: rest.length >= 2 ? projectOfToken(rest[0]) : NO_PROJECT }),
  },
  { family: "notifications.role.>", read: (rest) => ({ project: roleLaneProject(rest) }) },
  // The Legion daemon's lanes: `<token>.controller`, `<token>.<issue>` and `<token>.wake` are the
  // deployment's, and the one `wake` every deployment shares is none's.
  {
    family: "notifications.legion.>",
    read: (rest) => ({ project: rest.length >= 2 ? projectOfLegionToken(rest[0]) : NO_PROJECT }),
  },
  {
    family: "notifications.github.>",
    read: (rest) => ({
      project: "",
      repo: rest.length >= 2 ? `${rest[0]}/${rest[1]}` : "",
    }),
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
  // Where a deleted session consumer stopped, which names a session and no project.
  { family: "notifications.envoy.resume.>", read: none },
  // A program's GitHub API use, each minute for each scope it counts its calls under: an App
  // installation's account, an App or the program names no project.
  { family: "notifications.envoy.github_rate.>", read: none },
  // A role a session took from another, named by its claim's key before the previous holder and
  // the attempt: a key of one token, a role's bare name, works for the role's own project, and a
  // key of two, a free-form role under a project, for the project it names first, as its kept
  // lane reads it.
  {
    family: "notifications.envoy.takeover.>",
    read: (rest) => ({
      project: rest.length === 4 ? projectOfToken(rest[0]) : roleProject(rest[0] ?? ""),
    }),
  },
  // The native families of the source and mailbox streams (envoyNativeFamilies), and the
  // transfer keys, which are no notification topic: each names no project, so every reader that
  // serves a session refuses them. A role mailbox holds its project as a token of its own, but no
  // session reads that subject.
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

/** The families `subjectProject` has a row for, each as the pattern naming all of it (a prefix
 *  and `>`) or as the one literal subject it is. */
export function subjectProjectFamilies(): string[] {
  return SUBJECT_PROJECT_ROWS.map((row) => row.family);
}

/** The tokens after `family`'s prefix in `subject`, when the family names it: every name with
 *  more after the prefix for a family ending `>`, and the one subject for a literal family, which
 *  leaves no tokens. */
function familyRest(family: string, subject: string): string | undefined {
  if (!family.endsWith(">")) return subject === family ? "" : undefined;
  const prefix = family.slice(0, -1);
  return subject.length > prefix.length && subject.startsWith(prefix)
    ? subject.slice(prefix.length)
    : undefined;
}

/**
 * The project a message name belongs to. Every family the stream carries, and the role lanes,
 * have a row (`subjectProjectFamilies`); a family with none, and a wildcard where a project
 * would be, answer `NO_PROJECT`. `ok` is false only for a name that does not begin
 * `notifications.` and that no row names, which no delivery carries.
 */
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

/** The kept lane names with a canonical or legacy twin. No earlier listener read or wrote
 * keep-time lanes, and the role's spelling is part of their address. */
function keptLane(topic: string): { kind: string; rest: string[] } | undefined {
  if (!topic.startsWith(KEPT_PREFIX)) return undefined;
  const [kind, ...rest] = topic.slice(KEPT_PREFIX.length).split(".");
  return kind === "role" || kind === "cursor" ? { kind, rest } : undefined;
}

/**
 * The new form of an old-form topic, and whether `topic` was in the old form: an issue's topic
 * naming its key alone (`notifications.dispatch.issue.INFRA-12.>`) gains its key's project, a
 * session's own agent subject (`notifications.agent.<session>`) gains a wildcard project, and a
 * role lane gains its role's project (`roleProject`); a failed-delivery report of one, and a kept
 * role lane, follow the name they carry. Every other topic, a wildcard where the old form's key,
 * session or role would be among them, is its own new form.
 */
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

/**
 * The old form of a new-form topic, while readers take the old form too, and undefined for a topic
 * with none: an issue's topic under its key's own project names its key alone; one session's agent
 * subject and one role's lane under any project name the session and the role alone; a
 * failed-delivery report and a kept lane follow the name they carry. A topic over every issue of a
 * project (`notifications.dispatch.issue.INFRA.>`) has no old form, since no subject pattern names
 * the issues of one project in the old form. Nor has an issue's topic under a wildcard project
 * (`notifications.dispatch.issue.*.INFRA-12.>`): its old form would overlap it, and a session
 * consumer handed both would be reduced to a filter over every project's issues; the new form alone
 * already reaches the key's own project.
 */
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

/**
 * A claimed role read in either form: the new form names its project and then the role
 * (`INFRA.legion-infra-infra-12-architect`, `_.lead-reviewer`), and the old form, the role alone,
 * works for the project its name says (`roleProject`). A role's name holds no dot
 * (`roles.PatternString`), so a name that is not the new form is the old one, and is left to the
 * role check to refuse.
 */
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

/** The shape of an issue key in an issue event's name as the Legion daemon has always read it
 * (`claim.IsIssueKey`): no length is held to its project part, since a daemon's own project is
 * held to none. Dispatch's keys are held to `PROJECT_KEY_PATTERN` by its database, so every name
 * Dispatch writes is read here too. */
const ISSUE_EVENT_KEY = /^([A-Z][A-Z0-9]*)-[0-9]+$/;

/**
 * The issue key an issue event's name carries, in either form: the new form names the key's own
 * project and then the key (`notifications.dispatch.issue.INFRA.INFRA-12.<type>`), and the old form
 * the key alone (`notifications.dispatch.issue.INFRA-12.<type>`), with `legacy` true. Undefined for
 * a name of the family whose key is in neither form, a project that is not the key's own among
 * them, and for a name of any other family. A key is read by `ISSUE_EVENT_KEY`, the shape every
 * daemon has accepted. The old form is read until it is refused only.
 */
export function issueEventKey(subject: string): { key: string; legacy: boolean } | undefined {
  if (!subject.startsWith(DISPATCH_ISSUE_TOPIC_PREFIX)) return undefined;
  const [first = "", second = ""] = subject.slice(DISPATCH_ISSUE_TOPIC_PREFIX.length).split(".");
  if (ISSUE_EVENT_KEY.test(first)) return { key: first, legacy: true };
  if (ISSUE_EVENT_KEY.exec(second)?.[1] === first) return { key: second, legacy: false };
  return undefined;
}

/**
 * The key of a role claim in the `envoy_roles` bucket: the bare role name when `project` is
 * `roleProject(role)`, which every claim made before a producer addresses a role under another
 * project is, and `<project>.<role>` only when it is not, so no claim that exists ever changes key.
 * `project` is a project key or `NO_PROJECT`. A role's name holds no dot, so the two kinds of key
 * never collide.
 */
export function roleClaimKey(project: string, role: string): string {
  return project === roleProject(role) ? role : `${project}.${role}`;
}

/**
 * The project a claim of `role` works for, given the project the claim requested (`undefined` or
 * `""` for none), or an `Error` for a request the rule refuses. The listener's `POST /v1/roles/set`
 * asks its Go twin of a role named in the new form and refuses a claim it refuses; a claim it
 * allows is keyed by `roleClaimKey` of that project, so a free-form role under a project
 * (`PRIV.lead-reviewer`) is that project's own claim beside the claim of the same name under none.
 *
 * A Legion role token (`legion-<token>-…`) works for the project its own name gives
 * (`roleProject`), whatever the claim asks for, and a request naming another project is refused
 * rather than quietly ignored: a caller that asked for one project and got another would believe
 * a claim it does not hold. Only a free-form role name takes a requested project, which must be a
 * project key or `NO_PROJECT`. A claim that requests none works for `roleProject`.
 */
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

/**
 * A role claim's key read back to the project and role it was written from (`roleClaimKey`): a key
 * naming a project and a role is that pair, and a bare key is the role, working for the project
 * its name says (`roleProject`). Unlike `canonicalRole`, which goes with the old form of a claimed
 * role, it stays: a bare key is how every claim of a role's own project is keyed for good.
 */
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
