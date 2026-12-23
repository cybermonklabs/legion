import { utf8Bytes } from "./dispatch-text-rules";
import { sha256Hex } from "./sha256";

export const AGENT_TOPIC_PREFIX = "notifications.agent." as const;
export const ROLE_TOPIC_PREFIX = "notifications.role." as const;

/** Literal namespaces that may omit `notifications.` in a subscription or unsubscription. */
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

/** Use the listener's spelling before local follow filtering and warning matching. */
export function normalizeSubscriptionTopic(topic: string): string {
  const dot = topic.indexOf(".");
  const first = dot === -1 ? topic : topic.slice(0, dot);
  return SHORT_TOPIC_NAMESPACE_SET.has(first) ? `notifications.${topic}` : topic;
}

/**
 * The project token of a message name that belongs to no project: an agent message or a role
 * lane outside every project, such as a lead role's. A project key matches `PROJECT_KEY_PATTERN`
 * (`^[A-Z][A-Z0-9]{1,9}$`), which `_` never does, so no project can be named this. The readers of
 * a name in both its forms are in `subject-project.ts`.
 */
export const NO_PROJECT = "_" as const;

export const LEGION_NOTICE_TOPIC_PREFIX = "notifications.legion." as const;

export type LegionNoticeSubject<
  Project extends string = string,
  Issue extends string = string,
> = `${typeof LEGION_NOTICE_TOPIC_PREFIX}${Project}.${Issue}`;

/** The Go daemon's controller topic for `project` (the project token): the notice family's one
 * member that names no issue, since no issue key can be `controller`. A Go daemon of an earlier
 * release publishes its controller notices here; a current one publishes them to the controller's
 * role topic (`ROLE_TOPIC_PREFIX` and `legion-<project>-controller`, the daemon outbox's
 * `controllerNotice`, which lists what they are), and the controller follows this one too, so it
 * still hears a daemon not yet upgraded. */
export function legionControllerNoticeSubject<Project extends string>(
  project: Project
): LegionNoticeSubject<Project, "controller"> {
  return `${LEGION_NOTICE_TOPIC_PREFIX}${project}.controller`;
}

export type LegionWakeSubject<Token extends string = string> =
  `${typeof LEGION_NOTICE_TOPIC_PREFIX}${Token}.wake`;

/** The wake lane of the Legion deployment whose project token is `token`
 * (`legionProjectToken`), beside its controller lane: the role, agent and followed-topic wakes the
 * listener reports for a released issue pod of that deployment. The listener stores each wake of a
 * known project here and on the shared `notifications.legion.wake` (`bus.LegionWakeTopic`), one
 * envelope but for its topic, which names the subject that stores it; a wake of no known project,
 * and `listener_ready`, go on the shared subject alone. */
export function legionWakeSubject<Token extends string>(token: Token): LegionWakeSubject<Token> {
  return `${LEGION_NOTICE_TOPIC_PREFIX}${token}.wake`;
}

/** What ends the state lane of every Legion deployment (`legionStateSubject`), so that a reader
 * of every deployment's state lane names them all with one pattern,
 * `notifications.legion.*.state`. */
export const LEGION_STATE_SUFFIX = ".state" as const;

export type LegionStateSubject<Token extends string = string> =
  `${typeof LEGION_NOTICE_TOPIC_PREFIX}${Token}${typeof LEGION_STATE_SUFFIX}`;

/** The state lane of the Legion deployment whose project token is `token`
 * (`legionProjectToken`), beside its controller and wake lanes: the daemon publishes its state
 * events here, one message per committed transaction (`legionStateMessage` in `legion-api.ts`),
 * and Dispatch's durable reads every deployment's lane at once, on
 * `notifications.legion.*.state`. */
export function legionStateSubject<Token extends string>(token: Token): LegionStateSubject<Token> {
  return `${LEGION_NOTICE_TOPIC_PREFIX}${token}${LEGION_STATE_SUFFIX}`;
}

export type MergeBotRunSubject<
  Token extends string = string,
  Event extends string = string,
> = `${typeof LEGION_NOTICE_TOPIC_PREFIX}${Token}.mergebot.run.${Event}`;

/** An event of a merge bot runner's run for the Legion deployment whose project token is `token`
 * (`legionProjectToken`): `started`, `finished` or `unavailable`, as
 * `notifications.legion.<token>.mergebot.run.<event>`. The runner publishes the family, and
 * the merge bot reads it on its durable of the notification stream. `*` in both places names the
 * whole family, as a grant or a reader writes it. */
export function mergeBotRunSubject<Token extends string, Event extends string>(
  token: Token,
  event: Event
): MergeBotRunSubject<Token, Event> {
  return `${LEGION_NOTICE_TOPIC_PREFIX}${token}.mergebot.run.${event}`;
}

export const DISPATCH_TOPIC_PREFIX = "notifications.dispatch." as const;
export const DISPATCH_ISSUE_TOPIC_PREFIX = `${DISPATCH_TOPIC_PREFIX}issue.` as const;
export const DISPATCH_DOCUMENT_TOPIC_PREFIX = `${DISPATCH_TOPIC_PREFIX}document.` as const;
export const DISPATCH_RECORD_TOPIC_PREFIX = `${DISPATCH_TOPIC_PREFIX}record.` as const;

/** An issue's event, named under the issue's project and then its key:
 * `notifications.dispatch.issue.INFRA.INFRA-12.comment.created`. The project comes first so a
 * grant or a reader can name every message of one project with one pattern. */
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

/** An issue's event in the old form, with no project: `notifications.dispatch.issue.INFRA-12.…`.
 * Every reader takes both forms until the old one is refused; a caller still on this one is
 * counted where it registers (`canonicalTopic` in `subject-project.ts`). */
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

/** A Legion record of one run of an issue (`step.recorded`, `plan.recorded`), named under the
 * issue's project and then its key: `notifications.dispatch.record.ACME.ACME-12.step.recorded`.
 * The record is a row of Dispatch's event log that no issue owns: it never takes the issue's
 * sequence, it goes out on this family alone and never on the issue's subjects, and no Legion
 * daemon's durable filter takes it. A session that wants an issue's records subscribes to
 * `notifications.dispatch.record.<PROJECT>.<KEY>.>`. */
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

export const DISPATCH_ENGINE_TOPIC_PREFIX = "notifications.dispatch.engine." as const;

export type DispatchEngineSubject<
  Project extends string = string,
  Owner extends string = string,
  Type extends string = string,
> = `${typeof DISPATCH_ENGINE_TOPIC_PREFIX}${Project}.${Owner}.${Type}`;

export function dispatchEngineSubject<
  Project extends string,
  IssueKey extends string,
  Type extends string,
>(
  project: Project,
  issueKey: IssueKey,
  type: Type
): DispatchEngineSubject<Project, IssueKey, Type> {
  return `${DISPATCH_ENGINE_TOPIC_PREFIX}${project}.${issueKey}.${type}`;
}

export function dispatchEngineProjectSubject<Project extends string, Type extends string>(
  project: Project,
  type: Type
): DispatchEngineSubject<Project, "project", Type> {
  return dispatchEngineSubject(project, "project", type);
}

/** One session's messages, named under the project they belong to, `NO_PROJECT` for none:
 * `notifications.agent.INFRA.<session>`. */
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

/** A role's lane, named under the project the role works for, `NO_PROJECT` for none:
 * `notifications.role.INFRA.legion-infra-infra-12-architect`. The old form,
 * `notifications.role.<role>`, is `roleTopic` in `legion-roles.ts`. */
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

export type GithubSubject<
  Owner extends string = string,
  Repo extends string = string,
  Kind extends string = string,
> = `notifications.github.${SanitizedSubjectSegment<Owner>}.${SanitizedSubjectSegment<Repo>}.${Kind}`;

/** What every GitHub subject begins with: the topic tree Envoy's GitHub webhook publishes under. */
export const GITHUB_TOPIC_PREFIX = "notifications.github." as const;

/**
 * The kind token, the fifth, under which every CI subject of GitHub's lane sits:
 * `notifications.github.<owner>.<repo>.ci.>`. A CI delivery's copy is one of them. The Go twin is
 * `contracts.GithubCIKind`.
 */
export const GITHUB_CI_KIND = "ci" as const;

/**
 * The kind token of the events GitHub's Event Streams send of a watched pull request, which cipher
 * publishes on GitHub's lane: `notifications.github.<owner>.<repo>.stream.<n>.<type>`.
 */
export const GITHUB_STREAM_KIND = "stream" as const;

/**
 * The kinds of GitHub's lane a session gets only by naming them: the CI kind, whose copies carry
 * each CI delivery's body whole, and the Event Streams events. The Go twin is
 * `contracts.GithubKindNamedOnly`.
 */
export const GITHUB_KINDS_NAMED_ONLY: readonly string[] = [GITHUB_CI_KIND, GITHUB_STREAM_KIND];

/** The place of a GitHub subject's kind token, counting from zero. */
const GITHUB_KIND_INDEX = 4;

/**
 * The kind of `GITHUB_KINDS_NAMED_ONLY` that `subject` is under on GitHub's lane, any subject under
 * it (a CI delivery's copy or another), or undefined. The Go twin is
 * `contracts.IsGithubNamedOnlySubject`.
 */
export function githubNamedOnlyKind(subject: string): string | undefined {
  if (!subject.startsWith(GITHUB_TOPIC_PREFIX)) return undefined;
  const tokens = subject.split(".");
  const kind = tokens[GITHUB_KIND_INDEX];
  return tokens.length > GITHUB_KIND_INDEX + 1 &&
    kind !== undefined &&
    GITHUB_KINDS_NAMED_ONLY.includes(kind)
    ? kind
    : undefined;
}

/**
 * Whether `topic`, a followed topic, is a topic of GitHub's lane that holds `kind` itself in the
 * kind's place: for a kind of `GITHUB_KINDS_NAMED_ONLY`, the only topics that reach a subject under
 * it. A `*` there or before the owner's place, or a `>` at or before the kind's place, does not. The
 * Go twin is `contracts.NamesGithubNamedOnlyKind`; the listener's subject index holds sessions to
 * the same rule, and `fixtures/github-named-only-follow.json` is one table both run.
 */
export function topicNamesGithubKind(topic: string, kind: string): boolean {
  return topic.startsWith(GITHUB_TOPIC_PREFIX) && topic.split(".")[GITHUB_KIND_INDEX] === kind;
}

/**
 * Every GitHub subject begins with its repository's owner and name, each one segment: a name may
 * hold a dot, which a NATS subject splits on, so both go through `sanitizeSubjectSegment`
 * (`sjawhar/.github` is `notifications.github.sjawhar._github`). The payload's `repo` is the exact
 * name; a subscriber matching the subject only is matching a dot and an underscore alike.
 */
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

/**
 * The characters a subject segment writes as `_`: a dot, which a NATS subject splits on, and
 * whitespace and the wildcards `*` and `>`, which a published subject may not hold. The one list
 * `sanitizeSubjectSegment`, its type and the Go side's `SanitizeSubjectSegment` (generated from it
 * by `scripts/gen-go.ts`) all read, so what the listener publishes and what a consumer expects
 * cannot drift apart.
 */
export const SUBJECT_SEGMENT_REPLACED = [".", " ", "\t", "\r", "\n", "*", ">"] as const;

type SubjectSegmentReplaced = (typeof SUBJECT_SEGMENT_REPLACED)[number];

/**
 * Makes a value one NATS subject segment, writing each of `SUBJECT_SEGMENT_REPLACED` as `_`; a
 * slash is kept. The Go coordinator's intake (`packages/daemon/internal/intake`) mirrors it for
 * the GitHub subjects' owner and name, where only a dot can occur.
 *
 * Note: this is intentionally lossy; subscribers needing the exact identifier
 * should inspect the envelope payload.
 */
export function sanitizeSubjectSegment(value: string): string {
  const replaced: readonly string[] = SUBJECT_SEGMENT_REPLACED;
  return Array.from(value, (char) => (replaced.includes(char) ? "_" : char)).join("");
}

// Tail-recursive through an accumulator, so the compiler takes a literal of any practical length
// rather than stopping at its instantiation depth after about 100 characters.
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

/**
 * The longest subject the Envoy bus publishes on, in bytes: `maxSubjectBytes` in
 * `packages/envoy/internal/bus/nats.go`, the NATS server's 4 KiB max control line less the rest of
 * the longest protocol line nats.go sends. The bus refuses a longer subject before sending it, since
 * the server would close the connection over it. `scripts/gen-go.ts` emits it as
 * `contracts.SubjectMaxBytes`.
 */
export const SUBJECT_MAX_BYTES = 4032;

/**
 * The longest protocol line nats-server takes from a client, in bytes: `MAX_CONTROL_LINE_SIZE`,
 * the default `max_control_line` (nats-server `server/const.go`, line 90, at v2.15.1 and v2.15.3).
 * The server closes a client connection whose control line runs past it. It measures the line's
 * arguments alone; these contracts measure the whole line, verb, spaces and CRLF included, which is
 * a few bytes more and so keeps under the server's limit. `scripts/gen-go.ts` emits it as
 * `native.NatsMaxControlLineBytes`.
 */
export const NATS_MAX_CONTROL_LINE_BYTES = 4096;

/**
 * The widest size field of a `PUB` or `HPUB` line, in decimal digits: nats-server's `parseSize`
 * refuses a longer one (`maxParseSizeLen`, `server/util.go` line 84, at v2.15.1 and v2.15.3).
 * `scripts/gen-go.ts` emits it as `native.NatsSizeFieldMaxDigits`.
 */
export const NATS_SIZE_FIELD_MAX_DIGITS = 9;

/**
 * The widest subscription id of a `SUB` line, in decimal digits: nats.go v1.55.0's subscription id
 * is an `int64`, whose largest value has 19 digits. `scripts/gen-go.ts` emits it as
 * `native.NatsSubscriptionIDMaxDigits`.
 */
export const NATS_SUBSCRIPTION_ID_MAX_DIGITS = 19;

export type GithubPushSubject<
  Owner extends string = string,
  Repo extends string = string,
  RefType extends GithubPushRefType = GithubPushRefType,
  RefName extends string = string,
> = `notifications.github.${SanitizedSubjectSegment<Owner>}.${SanitizedSubjectSegment<Repo>}.push.${RefType}.${SanitizedSubjectSegment<RefName>}`;

/**
 * A push's subject: its ref name is one segment, sanitized. The ref is the one part of a GitHub
 * subject that GitHub bounds only as git does, which is not at all, so a subject past
 * `SUBJECT_MAX_BYTES` keeps of the segment what fits, cut between characters, followed by `~` and
 * the first 16 hex digits of the SHA-256 of the whole ref name's UTF-8, and is then at most
 * `SUBJECT_MAX_BYTES`: the bus publishes it, and two refs that share the kept text still have two
 * subjects. Git refuses `~` in a ref, so a cut segment is never another ref's whole one. The type
 * names the uncut subject; a subscriber that needs the exact ref reads the payload's `ref`. The Go
 * side's `GithubPushSubject` (generated by `scripts/gen-go.ts`) cuts the same way.
 */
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

/**
 * The second subject of a run of a workflow on its repository's default branch: Envoy publishes a
 * `workflow_run` it publishes on its `workflow` subject here too, first and with the same dedupe
 * key, when the run's `head_branch` is the repository's `default_branch` and its
 * `head_repository` is the repository itself. The subject names the run's trigger event
 * (`schedule`, `push`, `workflow_dispatch` and GitHub's others) after its action, so a subscriber
 * hears only the runs of the events it names. Each segment is one, sanitized as
 * `sanitizeSubjectSegment` writes it. The Go side's `GithubDefaultBranchWorkflowSubject`
 * (generated by `scripts/gen-go.ts`) builds the same subject.
 */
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

/** Reads the action of a valid default-branch workflow subject, including unknown actions. */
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

/**
 * A GitHub Actions job on the repository's default branch, of a run with no pull request, published
 * when it finishes: Envoy reads one from a `check_run` webhook whose App is GitHub Actions, whose
 * check suite's `head_branch` is the repository's `default_branch` and whose `details_url` names the
 * run and the job. The run id is the subject's segment, so a consumer follows one run's jobs as they
 * end.
 */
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
  | MergeBotRunSubject
  | AgentSubject
  | LegacyAgentSubject
  | RoleSubject
  | DispatchIssueSubject
  | LegacyDispatchIssueSubject
  | DispatchDocumentSubject
  | DispatchRecordSubject
  | DispatchEngineSubject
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

/**
 * The warning the listener answers a registration with for each `topic` it stores for `sessionID`
 * that no stream subject captures yet: a `notifications.` topic that is no role lane and reaches no
 * private stream subject. The listener keeps such a topic in the session's row and names it in
 * this warning (`uncapturedTopics` in
 * packages/envoy/cmd/listener/api.go, through `listenerwire.UncapturedTopicWarning`, which
 * `scripts/gen-go.ts` emits from this builder). Nothing is delivered on the topic until a stream
 * subject captures it; a subject a newer build adds during a roll then does, and nothing stored
 * on the topic in between is lost, because the filter held the topic the whole time. The plugins
 * judge no topic on the stream subjects they were built with: they send every followed topic
 * (`registrationTopics` in `@legion/envoy-client`). pi-envoy's `envoy_subscribe` and
 * claude-envoy's `follow` show the caller this warning only for a topic it named, and not for one
 * the plugin added, such as the base of a named `X.>` (`warningsForNamedTopics`). That filter
 * reads a warning as this one only when it is the exact text this builder makes for its topic and
 * the answer's `session_id`, so a plugin built on other words shows every such warning.
 */
export function uncapturedTopicWarning(topic: string, sessionID: string): string {
  return `${topic} is registered, but no stream subject captures it yet, so nothing is delivered to ${sessionID} on it until one does; to hear what agents publish, follow a notifications.team.<name> topic`;
}

/**
 * The start of the error of the `503` the Envoy listener's `POST /v1/messages/send` and
 * `POST /v1/messages/publish` answer when the message bus refused the message before it sent
 * anything: the topic is one this build stores, and the deployed stream does not capture it, as a
 * read of its subjects the listener made for that request confirms (`bus.ErrSubjectNotDeployed`
 * in packages/envoy/internal/bus, during a hub move's quiesce or after an operator's edit of the
 * subjects). Nothing was stored, so the same message may be sent again once the stream captures
 * the topic. The listener writes it
 * (`writeBusUnavailable` in packages/envoy/cmd/listener/api.go, through the
 * `contracts.MessageNotSentPrefix` `scripts/gen-go.ts` emits from this constant), and
 * `@legion/envoy-client`'s transport reads it to tell this answer from a `5xx` after which the
 * message may have been stored. One string, so a reword reaches both sides at once.
 */
export const MESSAGE_NOT_SENT_PREFIX =
  "envoy: the message was not sent, and may be sent again later";
