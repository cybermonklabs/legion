import { utf8Bytes } from "./dispatch-text-rules";
import { sha256Hex } from "./sha256";

export const AGENT_TOPIC_PREFIX = "notifications.agent." as const;
export const ROLE_TOPIC_PREFIX = "notifications.role." as const;
export const PRIVATE_PREFIX = "private." as const;

export const SHORT_TOPIC_NAMESPACES = [
  "github",
  "dispatch",
  "agent",
  "role",
  "team",
  "slack",
  "legion",
  "ghostwispr",
  "whatsapp",
  "envoy",
] as const;

const SHORT_TOPIC_NAMESPACE_SET = new Set<string>(SHORT_TOPIC_NAMESPACES);

export function normalizeSubscriptionTopic(topic: string): string {
  const dot = topic.indexOf(".");
  const first = dot === -1 ? topic : topic.slice(0, dot);
  return SHORT_TOPIC_NAMESPACE_SET.has(first) ? `notifications.${topic}` : topic;
}

export const NO_PROJECT = "_" as const;

export const LEGION_NOTICE_TOPIC_PREFIX = "notifications.legion." as const;

export type LegionNoticeSubject<
  Project extends string = string,
  Issue extends string = string,
> = `${typeof LEGION_NOTICE_TOPIC_PREFIX}${Project}.${Issue}`;

export function legionControllerNoticeSubject<Project extends string>(
  project: Project
): LegionNoticeSubject<Project, "controller"> {
  return `${LEGION_NOTICE_TOPIC_PREFIX}${project}.controller`;
}

export type LegionWakeSubject<Token extends string = string> =
  `${typeof LEGION_NOTICE_TOPIC_PREFIX}${Token}.wake`;

export function legionWakeSubject<Token extends string>(token: Token): LegionWakeSubject<Token> {
  return `${LEGION_NOTICE_TOPIC_PREFIX}${token}.wake`;
}

export const LEGION_STATE_SUFFIX = ".state" as const;

export type LegionStateSubject<Token extends string = string> =
  `${typeof LEGION_NOTICE_TOPIC_PREFIX}${Token}${typeof LEGION_STATE_SUFFIX}`;

export function legionStateSubject<Token extends string>(token: Token): LegionStateSubject<Token> {
  return `${LEGION_NOTICE_TOPIC_PREFIX}${token}${LEGION_STATE_SUFFIX}`;
}

export const LEGION_WORKER_SUFFIX = ".worker" as const;

export type LegionWorkerSubject<Token extends string = string> =
  `${typeof LEGION_NOTICE_TOPIC_PREFIX}${Token}${typeof LEGION_WORKER_SUFFIX}`;

export function legionWorkerSubject<Token extends string>(
  token: Token
): LegionWorkerSubject<Token> {
  return `${LEGION_NOTICE_TOPIC_PREFIX}${token}${LEGION_WORKER_SUFFIX}`;
}

export type MergeBotRunSubject<
  Token extends string = string,
  Event extends string = string,
> = `${typeof LEGION_NOTICE_TOPIC_PREFIX}${Token}.mergebot.run.${Event}`;

export function mergeBotRunSubject<Token extends string, Event extends string>(
  token: Token,
  event: Event
): MergeBotRunSubject<Token, Event> {
  return `${LEGION_NOTICE_TOPIC_PREFIX}${token}.mergebot.run.${event}`;
}

export const DISPATCH_TOPIC_PREFIX = "notifications.dispatch." as const;
export const DISPATCH_ISSUE_TOPIC_PREFIX = `${DISPATCH_TOPIC_PREFIX}issue.` as const;
export const DISPATCH_DOCUMENT_TOPIC_PREFIX = `${DISPATCH_TOPIC_PREFIX}document.` as const;
export const DISPATCH_PROJECT_TOPIC_PREFIX = `${DISPATCH_TOPIC_PREFIX}project.` as const;
export const DISPATCH_RECORD_TOPIC_PREFIX = `${DISPATCH_TOPIC_PREFIX}record.` as const;

export type DispatchIssueSubject<
  Project extends string = string,
  IssueKey extends string = string,
  Type extends string = string,
> = `${typeof DISPATCH_ISSUE_TOPIC_PREFIX}${Project}.${IssueKey}.${Type}`;

export function dispatchIssueSubject<
  Project extends string,
  IssueKey extends string,
  Type extends string,
>(project: Project, issueKey: IssueKey, type: Type): DispatchIssueSubject<Project, IssueKey, Type>;
export function dispatchIssueSubject(project: string, issueKey: string, type: string) {
  return `${DISPATCH_ISSUE_TOPIC_PREFIX}${project}.${issueKey}.${type}`;
}

export type LegacyDispatchIssueSubject<
  IssueKey extends string = string,
  Type extends string = string,
> = `${typeof DISPATCH_ISSUE_TOPIC_PREFIX}${IssueKey}.${Type}`;

export function legacyDispatchIssueSubject<IssueKey extends string, Type extends string>(
  issueKey: IssueKey,
  type: Type
): LegacyDispatchIssueSubject<IssueKey, Type>;
export function legacyDispatchIssueSubject(issueKey: string, type: string) {
  return `${DISPATCH_ISSUE_TOPIC_PREFIX}${issueKey}.${type}`;
}

export type DispatchDocumentSubject<
  Project extends string = string,
  Slug extends string = string,
  Type extends string = string,
> = `${typeof DISPATCH_DOCUMENT_TOPIC_PREFIX}${Project}.${Slug}.${Type}`;

export function dispatchDocumentSubject<
  Project extends string,
  Slug extends string,
  Type extends string,
>(project: Project, slug: Slug, type: Type): DispatchDocumentSubject<Project, Slug, Type>;
export function dispatchDocumentSubject(project: string, slug: string, type: string) {
  return `${DISPATCH_DOCUMENT_TOPIC_PREFIX}${project}.${slug}.${type}`;
}

export type DispatchProjectSubject<
  Project extends string = string,
  Type extends string = string,
> = `${typeof DISPATCH_PROJECT_TOPIC_PREFIX}${Project}.${Type}`;

export function dispatchProjectSubject<Project extends string, Type extends string>(
  project: Project,
  type: Type
): DispatchProjectSubject<Project, Type> {
  return `${DISPATCH_PROJECT_TOPIC_PREFIX}${project}.${type}`;
}

export type DispatchRecordSubject<
  Project extends string = string,
  IssueKey extends string = string,
  Type extends string = string,
> = `${typeof DISPATCH_RECORD_TOPIC_PREFIX}${Project}.${IssueKey}.${Type}`;

export function dispatchRecordSubject<
  Project extends string,
  IssueKey extends string,
  Type extends string,
>(project: Project, issueKey: IssueKey, type: Type): DispatchRecordSubject<Project, IssueKey, Type>;
export function dispatchRecordSubject(project: string, issueKey: string, type: string) {
  return `${DISPATCH_RECORD_TOPIC_PREFIX}${project}.${issueKey}.${type}`;
}

export type AgentSubject<
  Project extends string = string,
  Session extends string = string,
> = `${typeof AGENT_TOPIC_PREFIX}${Project}.${Session}`;

export function agentSubject<Project extends string, Session extends string>(
  project: Project,
  session: Session
): AgentSubject<Project, Session>;
export function agentSubject(project: string, session: string) {
  return `${AGENT_TOPIC_PREFIX}${project}.${session}`;
}

export type LegacyAgentSubject<Session extends string = string> =
  `${typeof AGENT_TOPIC_PREFIX}${Session}`;

export function legacyAgentSubject<Session extends string>(
  session: Session
): LegacyAgentSubject<Session>;
export function legacyAgentSubject(session: string) {
  return `${AGENT_TOPIC_PREFIX}${session}`;
}

export type RoleSubject<
  Project extends string = string,
  Role extends string = string,
> = `${typeof ROLE_TOPIC_PREFIX}${Project}.${Role}`;

export function roleSubject<Project extends string, Role extends string>(
  project: Project,
  role: Role
): RoleSubject<Project, Role>;
export function roleSubject(project: string, role: string) {
  return `${ROLE_TOPIC_PREFIX}${project}.${role}`;
}

export const ENVOY_KEPT_TOPIC_PREFIX = "notifications.envoy.kept." as const;

export function keptRoleSubject(role: string): string {
  return `${ENVOY_KEPT_TOPIC_PREFIX}role.${role}`;
}

export type GithubSubject<
  Owner extends string = string,
  Repo extends string = string,
  Kind extends string = string,
> = `notifications.github.${SanitizedSubjectSegment<Owner>}.${SanitizedSubjectSegment<Repo>}.${Kind}`;

export const GITHUB_TOPIC_PREFIX = "notifications.github." as const;

export function githubFilter(pattern: string): string {
  return `${GITHUB_TOPIC_PREFIX}${pattern}`;
}

export const GITHUB_CI_KIND = "ci" as const;

export const GITHUB_STREAM_KIND = "stream" as const;

const GITHUB_READINESS_KIND = "readiness" as const;

const GITHUB_BODY_KIND = "body" as const;

const GITHUB_PR_WORKFLOW_KIND = "pr_workflow" as const;

/** The kinds of GitHub's lane a subscriber gets only by naming them, as the listener's
 *  contracts.githubKindsNamedOnly lists them. A ci or stream subject has tokens after its kind; a
 *  readiness or body subject may end at its kind (notifications.github.<owner>.<repo>.body). */
export const GITHUB_KINDS_NAMED_ONLY: readonly string[] = [
  GITHUB_CI_KIND,
  GITHUB_STREAM_KIND,
  GITHUB_READINESS_KIND,
  GITHUB_BODY_KIND,
  GITHUB_PR_WORKFLOW_KIND,
];

const GITHUB_KINDS_ENDING_A_SUBJECT: readonly string[] = [GITHUB_READINESS_KIND, GITHUB_BODY_KIND];

const GITHUB_KIND_INDEX = 4;

export function githubNamedOnlyKind(subject: string): string | undefined {
  if (!subject.startsWith(GITHUB_TOPIC_PREFIX)) return undefined;
  const tokens = subject.split(".");
  const kind = tokens[GITHUB_KIND_INDEX];
  if (kind === undefined || !GITHUB_KINDS_NAMED_ONLY.includes(kind)) return undefined;
  return tokens.length > GITHUB_KIND_INDEX + 1 || GITHUB_KINDS_ENDING_A_SUBJECT.includes(kind)
    ? kind
    : undefined;
}

export function topicNamesGithubKind(topic: string, kind: string): boolean {
  return topic.startsWith(GITHUB_TOPIC_PREFIX) && topic.split(".")[GITHUB_KIND_INDEX] === kind;
}

function githubRepositoryPrefix(owner: string, repo: string): string {
  return `${GITHUB_TOPIC_PREFIX}${sanitizeSubjectSegment(owner)}.${sanitizeSubjectSegment(repo)}`;
}

export function githubSubject<Owner extends string, Repo extends string, Kind extends string>(
  owner: Owner,
  repo: Repo,
  kind: Kind
): GithubSubject<Owner, Repo, Kind>;
export function githubSubject(owner: string, repo: string, kind: string) {
  return `${githubRepositoryPrefix(owner, repo)}.${kind}`;
}

export const GITHUB_CI_REPAIR = "repair" as const;

export function githubCIRepairSubject(owner: string, repo: string): string {
  return `${githubSubject(owner, repo, GITHUB_CI_KIND)}.${GITHUB_CI_REPAIR}`;
}

export type SlackSubject<
  Team extends string = string,
  Channel extends string = string,
  Kind extends string = string,
> = `notifications.slack.${Team}.${Channel}.${Kind}`;

export function slackSubject<Team extends string, Channel extends string, Kind extends string>(
  team: Team,
  channel: Channel,
  kind: Kind
): SlackSubject<Team, Channel, Kind>;
export function slackSubject(team: string, channel: string, kind: string) {
  return `notifications.slack.${team}.${channel}.${kind}`;
}

export const SUBJECT_SEGMENT_REPLACED = [
  ".",
  "*",
  ">",
  "\u0000",
  "\u0001",
  "\u0002",
  "\u0003",
  "\u0004",
  "\u0005",
  "\u0006",
  "\u0007",
  "\u0008",
  "\u0009",
  "\u000a",
  "\u000b",
  "\u000c",
  "\u000d",
  "\u000e",
  "\u000f",
  "\u0010",
  "\u0011",
  "\u0012",
  "\u0013",
  "\u0014",
  "\u0015",
  "\u0016",
  "\u0017",
  "\u0018",
  "\u0019",
  "\u001a",
  "\u001b",
  "\u001c",
  "\u001d",
  "\u001e",
  "\u001f",
  "\u0020",
  "\u007f",
  "\u0080",
  "\u0081",
  "\u0082",
  "\u0083",
  "\u0084",
  "\u0085",
  "\u0086",
  "\u0087",
  "\u0088",
  "\u0089",
  "\u008a",
  "\u008b",
  "\u008c",
  "\u008d",
  "\u008e",
  "\u008f",
  "\u0090",
  "\u0091",
  "\u0092",
  "\u0093",
  "\u0094",
  "\u0095",
  "\u0096",
  "\u0097",
  "\u0098",
  "\u0099",
  "\u009a",
  "\u009b",
  "\u009c",
  "\u009d",
  "\u009e",
  "\u009f",
  "\u00a0",
  "\u1680",
  "\u2000",
  "\u2001",
  "\u2002",
  "\u2003",
  "\u2004",
  "\u2005",
  "\u2006",
  "\u2007",
  "\u2008",
  "\u2009",
  "\u200a",
  "\u2028",
  "\u2029",
  "\u202f",
  "\u205f",
  "\u3000",
] as const;

type SubjectSegmentReplaced = (typeof SUBJECT_SEGMENT_REPLACED)[number];

const REPLACED_PATTERN = new RegExp(`[\\p{Cs}${SUBJECT_SEGMENT_REPLACED.join("")}]`, "gu");

export function sanitizeSubjectSegment(value: string): string {
  return value.replace(REPLACED_PATTERN, "_");
}

type SanitizedSubjectSegment<
  Value extends string,
  Done extends string = "",
> = Value extends `${infer Head}${infer Tail}`
  ? SanitizedSubjectSegment<Tail, `${Done}${Head extends SubjectSegmentReplaced ? "_" : Head}`>
  : `${Done}${Value}`;

export type SlackThreadSubject<
  Team extends string = string,
  Channel extends string = string,
  ThreadTs extends string = string,
  Kind extends string = string,
> = `notifications.slack.${Team}.${Channel}.thread.${SanitizedSubjectSegment<ThreadTs>}.${Kind}`;

export function slackThreadSubject<
  Team extends string,
  Channel extends string,
  ThreadTs extends string,
  Kind extends string,
>(
  team: Team,
  channel: Channel,
  threadTs: ThreadTs,
  kind: Kind
): SlackThreadSubject<Team, Channel, ThreadTs, Kind>;
export function slackThreadSubject(team: string, channel: string, threadTs: string, kind: string) {
  return `notifications.slack.${team}.${channel}.thread.${sanitizeSubjectSegment(threadTs)}.${kind}`;
}

export type GithubResourceSubject<
  Owner extends string = string,
  Repo extends string = string,
  ResourceType extends string = string,
  ResourceNumber extends string | number = string | number,
> = `notifications.github.${SanitizedSubjectSegment<Owner>}.${SanitizedSubjectSegment<Repo>}.${ResourceType}.${ResourceNumber}`;

export function githubResourceSubject<
  Owner extends string,
  Repo extends string,
  ResourceType extends string,
  ResourceNumber extends string | number,
>(
  owner: Owner,
  repo: Repo,
  resourceType: ResourceType,
  resourceNumber: ResourceNumber
): GithubResourceSubject<Owner, Repo, ResourceType, ResourceNumber>;
export function githubResourceSubject(
  owner: string,
  repo: string,
  resourceType: string,
  resourceNumber: number | string
) {
  return `${githubRepositoryPrefix(owner, repo)}.${resourceType}.${resourceNumber}`;
}

export type GithubPushRefType = "branch" | "tag";

export const SUBJECT_MAX_BYTES = 4032;

export const NATS_MAX_CONTROL_LINE_BYTES = 4096;

export const NATS_SIZE_FIELD_MAX_DIGITS = 9;

export const NATS_SUBSCRIPTION_ID_MAX_DIGITS = 19;

export type GithubPushSubject<
  Owner extends string = string,
  Repo extends string = string,
  RefType extends GithubPushRefType = GithubPushRefType,
  RefName extends string = string,
> = `notifications.github.${SanitizedSubjectSegment<Owner>}.${SanitizedSubjectSegment<Repo>}.push.${RefType}.${SanitizedSubjectSegment<RefName>}`;

export function githubPushSubject<
  Owner extends string,
  Repo extends string,
  RefType extends GithubPushRefType,
  RefName extends string,
>(
  owner: Owner,
  repo: Repo,
  refType: RefType,
  refName: RefName
): GithubPushSubject<Owner, Repo, RefType, RefName>;
export function githubPushSubject(
  owner: string,
  repo: string,
  refType: GithubPushRefType,
  refName: string
) {
  const prefix = `${githubRepositoryPrefix(owner, repo)}.push.${refType}.`;
  const segment = sanitizeSubjectSegment(refName);
  if (utf8Bytes(prefix) + utf8Bytes(segment) <= SUBJECT_MAX_BYTES) {
    return prefix + segment;
  }
  const suffix = `~${sha256Hex(new TextEncoder().encode(refName)).slice(0, 16)}`;
  let room = SUBJECT_MAX_BYTES - utf8Bytes(prefix) - suffix.length;
  let kept = "";
  for (const char of segment) {
    const size = utf8Bytes(char);
    if (size > room) {
      break;
    }
    kept += char;
    room -= size;
  }
  return prefix + kept + suffix;
}

export type GithubWorkflowAction = "requested" | "in_progress" | "completed";

export type GithubWorkflowSubject<
  Owner extends string = string,
  Repo extends string = string,
  Workflow extends string = string,
  Action extends GithubWorkflowAction = GithubWorkflowAction,
> = `notifications.github.${SanitizedSubjectSegment<Owner>}.${SanitizedSubjectSegment<Repo>}.workflow.${SanitizedSubjectSegment<Workflow>}.${Action}`;

export function githubWorkflowSubject<
  Owner extends string,
  Repo extends string,
  Workflow extends string,
  Action extends GithubWorkflowAction,
>(
  owner: Owner,
  repo: Repo,
  workflowFilename: Workflow,
  action: Action
): GithubWorkflowSubject<Owner, Repo, Workflow, Action>;
export function githubWorkflowSubject(
  owner: string,
  repo: string,
  workflowFilename: string,
  action: GithubWorkflowAction
) {
  return `${githubRepositoryPrefix(owner, repo)}.workflow.${sanitizeSubjectSegment(workflowFilename)}.${action}`;
}

export type GithubDefaultBranchWorkflowSubject<
  Owner extends string = string,
  Repo extends string = string,
  Workflow extends string = string,
  Action extends GithubWorkflowAction = GithubWorkflowAction,
  Event extends string = string,
> = `notifications.github.${SanitizedSubjectSegment<Owner>}.${SanitizedSubjectSegment<Repo>}.default_branch.workflow.${SanitizedSubjectSegment<Workflow>}.${SanitizedSubjectSegment<Action>}.${SanitizedSubjectSegment<Event>}`;

export function githubDefaultBranchWorkflowSubject<
  Owner extends string,
  Repo extends string,
  Workflow extends string,
  Action extends GithubWorkflowAction,
  Event extends string,
>(
  owner: Owner,
  repo: Repo,
  workflowFilename: Workflow,
  action: Action,
  event: Event
): GithubDefaultBranchWorkflowSubject<Owner, Repo, Workflow, Action, Event>;
export function githubDefaultBranchWorkflowSubject(
  owner: string,
  repo: string,
  workflowFilename: string,
  action: GithubWorkflowAction,
  event: string
) {
  return `${githubRepositoryPrefix(owner, repo)}.default_branch.workflow.${sanitizeSubjectSegment(workflowFilename)}.${sanitizeSubjectSegment(action)}.${sanitizeSubjectSegment(event)}`;
}

export function githubDefaultBranchWorkflowAction(subject: string): string | undefined {
  const tokens = subject.split(".");
  if (
    tokens.length === 9 &&
    tokens[0] === "notifications" &&
    tokens[1] === "github" &&
    tokens[4] === "default_branch" &&
    tokens[5] === "workflow" &&
    tokens.every((token) => token !== "")
  ) {
    return tokens[7];
  }
  return undefined;
}

export function isGithubDefaultBranchWorkflowSubject(
  subject: string
): subject is GithubDefaultBranchWorkflowSubject {
  return githubDefaultBranchWorkflowAction(subject) !== undefined;
}

export type GithubJobAction = "completed";

export type GithubJobSubject<
  Owner extends string = string,
  Repo extends string = string,
  RunId extends string | number = string | number,
  Action extends GithubJobAction = GithubJobAction,
> = `notifications.github.${SanitizedSubjectSegment<Owner>}.${SanitizedSubjectSegment<Repo>}.job.${SanitizedSubjectSegment<`${RunId}`>}.${Action}`;

export function githubJobSubject<
  Owner extends string,
  Repo extends string,
  RunId extends string | number,
  Action extends GithubJobAction,
>(
  owner: Owner,
  repo: Repo,
  runId: RunId,
  action: Action
): GithubJobSubject<Owner, Repo, RunId, Action>;
export function githubJobSubject(
  owner: string,
  repo: string,
  runId: string | number,
  action: GithubJobAction
) {
  return `${githubRepositoryPrefix(owner, repo)}.job.${sanitizeSubjectSegment(String(runId))}.${action}`;
}

export const GHOSTWISPR_TOPIC_PREFIX = "notifications.ghostwispr." as const;

export type GhostWisprSubject<
  SessionId extends string = string,
  Kind extends string = string,
> = `${typeof GHOSTWISPR_TOPIC_PREFIX}${SessionId}.${Kind}`;

export function ghostWisprSubject<SessionId extends string, Kind extends string>(
  sessionId: SessionId,
  kind: Kind
): GhostWisprSubject<SessionId, Kind>;
export function ghostWisprSubject(sessionId: string, kind: string) {
  return `${GHOSTWISPR_TOPIC_PREFIX}${sessionId}.${kind}`;
}

export type WhatsappSubject<
  Phone extends string = string,
  Jid extends string = string,
  Kind extends string = string,
> = `notifications.whatsapp.${Phone}.${Jid}.${Kind}`;

export function whatsappSubject<Phone extends string, Jid extends string, Kind extends string>(
  phone: Phone,
  jid: Jid,
  kind: Kind
): WhatsappSubject<Phone, Jid, Kind>;
export function whatsappSubject(phone: string, jid: string, kind: string) {
  return `notifications.whatsapp.${phone}.${jid}.${kind}`;
}

export type Subject =
  | LegionNoticeSubject
  | LegionWakeSubject
  | LegionStateSubject
  | LegionWorkerSubject
  | MergeBotRunSubject
  | AgentSubject
  | LegacyAgentSubject
  | RoleSubject
  | DispatchIssueSubject
  | LegacyDispatchIssueSubject
  | DispatchDocumentSubject
  | DispatchProjectSubject
  | DispatchRecordSubject
  | GithubSubject
  | GithubResourceSubject
  | GithubPushSubject
  | GithubWorkflowSubject
  | GithubDefaultBranchWorkflowSubject
  | GithubJobSubject
  | SlackSubject
  | SlackThreadSubject
  | GhostWisprSubject
  | WhatsappSubject;

export function uncapturedTopicWarning(topic: string, sessionID: string): string {
  return `${topic} is registered, but no stream subject captures it yet, so nothing is delivered to ${sessionID} on it until one does; to hear what agents publish, follow a notifications.team.<name> topic`;
}

export const MESSAGE_NOT_SENT_PREFIX =
  "envoy: the message was not sent, and may be sent again later";
