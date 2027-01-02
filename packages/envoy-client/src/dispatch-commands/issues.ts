import type {
  Advised,
  ClaimedIssue,
  DuplicateCandidate,
  Issue,
  IssueComponents,
  IssueComponentsInput,
  IssueRouteStatus,
  IssueSummary,
  SearchResultKind,
} from "@legion/contracts";
import { DEFAULT_ISSUE_PAGE_LIMIT, issueStatusOptionsOf, overCapMessage } from "@legion/contracts";
import { ISSUE_LABEL_MAX, MAX_ISSUE_LABELS } from "@legion/contracts/dispatch-api-constants";
import type { VerifiedCloseRecord } from "@legion/contracts/dispatch-api-v2";
import { goTrimSpace } from "@legion/contracts/go-blank";
import { ownRepoLabel, repoLabelKey } from "@legion/contracts/own-repo-label";
import { commandLine, fieldFlag } from "../dispatch-command";
import {
  AnswerCut,
  type DispatchClient,
  DispatchServiceError,
  DispatchWriteLandedError,
  DispatchWriteUnsettledError,
  type IssueWith,
  type SearchOptions,
  writeOutcomeUnknown,
} from "../dispatch-http";
import { dispatchChildRef, dispatchIssueRef, issueTopic } from "../dispatch-owner";
import { messageFor } from "../errors";
import { DECISION_SUPPORT_LINE, relatedCheckLines } from "../related-check";
import { type LongFilesRead, pageSummaryText, searchAnswer } from "../search-answer";
import { overCountMessage, ToolInputError } from "../tool-input-errors";
import { otherAdviceLines, renderAdvice } from "./advice";
import { printsJson } from "./as-of";

import {
  type CommandContext,
  type DispatchToolResult,
  type DryRunContext,
  type DryRunVerdict,
  defined,
  optionalBoolean,
  optionalComponents,
  optionalNullableString,
  optionalNumber,
  optionalPriority,
  optionalPriorityFilter,
  optionalString,
  optionalStringArray,
  type ReadingContext,
  stringArg,
} from "./context";
import {
  type ClosingNote,
  closeAccount,
  dispatchAnswered,
  refusalWithCode,
  searchNotRun,
  unansweredDryRun,
  unsettledWithAccount,
  withAccount,
  writeMayHaveLanded,
} from "./failures";
import { linkFor } from "./links";
import { comparedByMeaning } from "./meaning-check";
import {
  refuseServerWithoutAdvances,
  refuseServerWithoutDueDate,
  refuseUnsavedDueDate,
  refuseUnsavedRepository,
} from "./older-server";
import {
  claimText,
  type LiveAgents,
  liveAgents,
  priorityText,
  progressText,
  routeText,
  sessionsOf,
} from "./render-issue";
import { notSubscribed, withWriteRecipients } from "./results";
import { checkStatusChange, issuesBeforeStatusChange, statusChangeCommand } from "./status-change";

const labelKey = (label: string) => repoLabelKey(goTrimSpace(label));

const canBeOwnLabel = (key: string) => /^repo:[^/]+\/[^/]+$/.test(key);

function labelProblems(labels: readonly string[], isExempt: (key: string) => boolean): string[] {
  const flag = fieldFlag("dispatch_issue_update", "labels");
  const others = labels.flatMap((label, index) =>
    isExempt(labelKey(label)) ? [] : [{ text: goTrimSpace(label), item: `${flag}[${index}]` }]
  );
  return [
    ...others.flatMap(({ text, item }) => {
      if (text === "") return [`${item} must not be blank`];
      if (text.length <= ISSUE_LABEL_MAX) return [];
      return [`${item} ${overCapMessage(text.length, ISSUE_LABEL_MAX)}`];
    }),
    ...(others.length > MAX_ISSUE_LABELS
      ? [overCountMessage(flag, others.length, MAX_ISSUE_LABELS)]
      : []),
  ];
}

function replacedLabelsRefusal(
  issue: Pick<IssueWith, "labels" | "external_links">,
  labels: readonly string[]
): ToolInputError | undefined {
  const own = ownRepoLabel(issue.labels ?? [], issue.external_links ?? []);
  const problems = labelProblems(labels, (key) => key === own);
  return problems.length === 0 ? undefined : new ToolInputError("dispatch_issue_update", problems);
}

function unreadIssueVerdict(
  context: DryRunContext,
  labels: readonly string[],
  error: unknown
): DryRunVerdict {
  const unread = (then: string) =>
    unansweredDryRun(context, `read ${stringArg(context.args, "issue")}`, messageFor(error), then);
  const refused = (problems: readonly string[]): DryRunVerdict => ({
    kind: "refused",
    refusal: new ToolInputError(context.tool, problems),
  });
  const certain = labelProblems(labels, canBeOwnLabel);
  if (certain.length > 0) {
    return refused([
      ...certain,
      unread(
        "It checked no repo:owner/name label, since the issue's own is exempt from the limits."
      ),
    ]);
  }
  const fitsAsOwn = labels
    .map(labelKey)
    .find((own) => canBeOwnLabel(own) && labelProblems(labels, (key) => key === own).length === 0);
  return fitsAsOwn === undefined
    ? refused([unread("The call refuses these labels, since it exempts one repo: label at most.")])
    : {
        kind: "passed",
        warning: `dispatch: warning: ${unread(`The call refuses these labels unless ${fitsAsOwn} is the issue's own repository label.`)}`,
      };
}

export async function issueUpdateDryRun(context: DryRunContext): Promise<DryRunVerdict> {
  const { args, client } = context;
  const labels = optionalStringArray(args, "labels") ?? [];
  if (labelProblems(labels, () => false).length === 0) return { kind: "passed" };
  let issue: IssueWith;
  try {
    issue = await client().getIssue(stringArg(args, "issue"), []);
  } catch (error) {
    return unreadIssueVerdict(context, labels, error);
  }
  const refusal = replacedLabelsRefusal(issue, labels);
  return refusal === undefined ? { kind: "passed" } : { kind: "refused", refusal };
}

function componentsChange(input: IssueComponentsInput, after: IssueComponents): string {
  switch (input.mode) {
    case "explicit":
      return `components -> explicit [${(after.ids ?? []).join(", ")}]`;
    case "none":
      return `components -> none (${after.reason ?? input.reason ?? ""})`;
    case "inherit":
      return "components -> inherit";
    default:
      return `components -> ${input.mode}`;
  }
}

function linksWithout<Link extends { readonly url: string }>(
  issueKey: string,
  links: readonly Link[],
  url: string
): Link[] {
  const remaining = links.filter((link) => link.url !== url);
  if (remaining.length === links.length) {
    throw new Error(`${url} is not linked from ${issueKey}. Nothing was sent.`);
  }
  return remaining;
}

function issueRevisionFence(issueKey: string, before: IssueWith): number {
  if (Number.isSafeInteger(before.last_seq) && before.last_seq >= 1) return before.last_seq;
  throw new Error(
    `Dispatch read ${issueKey} without a valid last_seq. Nothing was sent. Upgrade the server or use ${fieldFlag("dispatch_issue_update", "expected_sequence")} from your own read.`
  );
}

const architectureComponentsAction =
  "Review the `using-dispatch` skill to attach it to the parts it changes or mark it as non-architectural with a reason.";

const LEGION_OWNS_STATUS =
  "Legion's daemon moves this issue's status on an issue it runs, so leave it alone: the daemon undoes a status anyone else writes.";

async function architectureGuidance(
  client: DispatchClient,
  project: string,
  components: IssueComponents
): Promise<string | undefined> {
  if (components.mode === "none" || (components.ids ?? []).length > 0) return undefined;

  try {
    if ((await client.listArchitectureSources(project)).length === 0) return undefined;
    return `Project ${project} has an architecture model, but this issue is not linked to any of its current components. ${architectureComponentsAction}`;
  } catch (error) {
    return `Could not check whether project ${project} has an architecture model: ${messageFor(error)}. ${architectureComponentsAction}`;
  }
}
interface DuplicateCandidateShape {
  readonly key?: unknown;
  readonly title?: unknown;
  readonly status?: unknown;
  readonly snippet?: unknown;
  readonly shared_terms?: unknown;
  readonly href?: unknown;
}

function isDuplicateCandidate(value: unknown): value is DuplicateCandidate {
  if (typeof value !== "object" || value === null) return false;
  const candidate = value as DuplicateCandidateShape;
  return (
    typeof candidate.key === "string" &&
    typeof candidate.title === "string" &&
    typeof candidate.status === "string" &&
    typeof candidate.snippet === "string" &&
    typeof candidate.shared_terms === "number" &&
    typeof candidate.href === "string"
  );
}

function duplicateCandidates(error: DispatchServiceError): DuplicateCandidate[] {
  if (error.candidates === undefined || !error.candidates.every(isDuplicateCandidate)) throw error;
  return error.candidates;
}

function advancesRevisionAnswer(issueKey: string, error: unknown): string {
  if (!dispatchAnswered(error, 409) || error.code !== "ADVANCES_REVISION") return "";
  const held = /(\d+)\D*$/.exec(error.message)?.[1] ?? "<the revision named above>";
  return `read the issue with ${commandLine("dispatch_read", { issue: issueKey })}, then send the whole set you mean with ${fieldFlag("dispatch_issue_update", "advances_revision")} ${held}`;
}

export async function issueCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, input, linkBase } = context;
  const project = stringArg(args, "project");
  const title = stringArg(args, "title");
  const parent = optionalString(args, "parent");
  const external = optionalString(args, "external");
  const force = optionalBoolean(args, "force");
  const spec = optionalString(args, "spec");
  const priority = optionalPriority(args, "priority");
  const assignee = optionalString(args, "assignee");
  const components = optionalComponents(args, "components");
  const repo = optionalString(args, "repo");
  const dueDate = optionalNullableString(args, "due_date");
  const labels = args.labels;
  const blockedBy = optionalStringArray(args, "blocked_by");
  const advances = optionalStringArray(args, "advances");
  try {
    const created = await client.issue({
      project,
      title,
      ...(parent === undefined ? {} : { parent }),
      ...(blockedBy === undefined ? {} : { needs: blockedBy, blocked_by: blockedBy }),
      ...(advances === undefined ? {} : { advances }),
      ...(external === undefined ? {} : { external }),
      ...(force === undefined ? {} : { force }),
      ...(spec === undefined ? {} : { spec }),
      ...(priority === undefined ? {} : { priority }),
      ...(assignee === undefined ? {} : { assignee }),
      ...(components === undefined ? {} : { components }),
      ...(repo === undefined ? {} : { repo }),
      ...(dueDate === undefined ? {} : { due_date: dueDate }),
      ...(Array.isArray(labels) ? { labels: labels as string[] } : {}),
      actor,
    });
    refuseUnsavedRepository(created.created ? "created" : "already holds", created, repo);
    refuseUnsavedDueDate(created.created ? "created" : "already holds", created, dueDate);
    const href = linkFor(`/issues/${encodeURIComponent(created.key)}`, linkBase);
    const assigned =
      created.assignee === undefined
        ? ""
        : created.assignee === null
          ? "; unassigned"
          : `; assigned to ${created.assignee}`;
    const suffixes = `${assigned}${await notSubscribed(issueTopic(created.key), input.subscriptions)}`;
    const issueLine = created.created
      ? `Created ${created.key}: ${created.title} → ${href}${suffixes}`
      : `Dispatch already holds ${created.key}: ${created.title} → ${href}; nothing was created${suffixes}`;
    const advice = await comparedByMeaning(
      context,
      {
        line: issueLine,
        project: created.project,
        issue: created.key,
        checked: { title: created.title, ...defined("text", spec) },
      },
      created.advice
    );
    const adviceLines = await otherAdviceLines(async () => {
      const componentGuidance = await architectureGuidance(
        client,
        created.project,
        created.components
      );
      return [
        ...renderAdvice(input.tool, created.key, created.advice, {
          isPrimarySpec: spec !== undefined,
        }),
        ...(componentGuidance === undefined ? [] : [componentGuidance]),
      ];
    });
    const result: DispatchToolResult = {
      text: [
        issueLine,
        ...(created.created
          ? [
              ...relatedCheckLines(advice?.suggestions, {
                project: created.project,
                text: title,
                linkBase,
              }),
              DECISION_SUPPORT_LINE,
            ]
          : []),
        ...adviceLines,
      ].join("\n"),
      details: {
        issue: created.key,
        ...(advice === undefined ? {} : { advice }),
      },
    };
    return withWriteRecipients(result, created);
  } catch (error) {
    if (!(error instanceof DispatchServiceError) || error.code !== "POSSIBLE_DUPLICATE") {
      throw error;
    }
    const candidates = duplicateCandidates(error);
    if (candidates.length === 0) {
      return { text: error.message, details: { duplicates: candidates }, refused: true };
    }
    return {
      text: [
        `Not created: "${title}" is a near copy of an open issue.`,
        ...candidates.map((candidate) => {
          const href = linkFor(candidate.href, linkBase);
          return `${candidate.key} [${candidate.status}] ${candidate.title} → ${href}`;
        }),
        "Read each issue above. If one is the same work, fold this into it by the duplicate rule of skill://using-dispatch.",
        "If none is, run dispatch issue again with --force, and write in the new issue's spec why it is not each issue named here.",
      ].join("\n"),
      details: { duplicates: candidates },
      refused: true,
    };
  }
}

export async function issueUpdateCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, input, issue } = context;
  const issueKey = issue();
  const status = optionalString(args, "status");
  const reason = optionalString(args, "reason");
  const foldedInto = optionalString(args, "folded_into");
  const title = optionalString(args, "title");
  const route = optionalString(args, "route");
  const parent = optionalNullableString(args, "parent");
  const components = optionalComponents(args, "components");
  const repo = optionalString(args, "repo");
  const dueDate = optionalNullableString(args, "due_date");
  const rankBefore = optionalString(args, "before");
  const rankAfter = optionalString(args, "after");
  const priority = optionalPriority(args, "priority");
  const assignee = optionalNullableString(args, "assignee");
  const labels = Array.isArray(args.labels) ? (args.labels as string[]) : undefined;
  const labelsAdd = optionalStringArray(args, "labels_add");
  const advances = optionalStringArray(args, "advances");
  const advancesRevision = optionalNumber(args, "advances_revision");
  const expectedSequence = optionalNumber(args, "expected_sequence");
  const requestedLinks = Array.isArray(args.external_links)
    ? [...new Set(args.external_links as string[])]
    : undefined;
  const removeExternalLink = optionalString(args, "remove_external_link");
  const option = issueStatusOptionsOf(args).at(0);
  if (args["ended"] === true) {
    return await endedCloseCommand(context, issueKey, reason, expectedSequence);
  }
  let before: IssueWith & Partial<IssueWith<"children">>;
  try {
    before =
      option === undefined
        ? await client.getIssue(issueKey, [])
        : await client.getIssue(issueKey, ["children"]);
  } catch (error) {
    throw refusalWithCode(error);
  }
  if (advances !== undefined) refuseServerWithoutAdvances(before);
  if (dueDate !== undefined) refuseServerWithoutDueDate(before);
  const existingLinks = before.external_links ?? [];
  const remainingLinks =
    removeExternalLink === undefined
      ? undefined
      : linksWithout(issueKey, existingLinks, removeExternalLink);
  const fence =
    expectedSequence ??
    (removeExternalLink === undefined ? undefined : issueRevisionFence(issueKey, before));
  const advancesWrite =
    advances === undefined
      ? undefined
      : { advances, ...defined("advances_revision", advancesRevision) };
  if (status === "done" && foldedInto === undefined && typeof before.closed_at === "string") {
    throw refusalWithCode(
      new DispatchServiceError("ISSUE_CLOSED", 409, "issue is closed"),
      `${issueKey} closed at ${before.closed_at}, so the reason was not posted and the close was not sent`
    );
  }
  const labelsRefusal = replacedLabelsRefusal(before, labels ?? []);
  if (labelsRefusal !== undefined) throw labelsRefusal;
  const childrenChange =
    option === undefined
      ? undefined
      : { option, issuesBefore: await issuesBeforeStatusChange(client, before, option) };
  const linked = existingLinks.map((link) => link.url);
  const newLinks = requestedLinks?.filter((url) => !linked.includes(url)) ?? [];
  const sentLinks =
    remainingLinks ??
    (requestedLinks === undefined
      ? undefined
      : requestedLinks.length === 0
        ? []
        : [...existingLinks, ...newLinks.map((url) => ({ url }))]);
  const closeBasis = {
    ...defined("external_links", sentLinks),
    ...defined("repo", repo === "" ? null : repo),
    ...defined("parent", parent === "" ? null : parent),
  };
  let closingNote: ClosingNote | undefined;
  // A fold posts no reason message ahead of its write, so only a close that posts one is checked
  // first. A fold never comes with include_children or unlink_children: the command refuses that.
  if (reason !== undefined && foldedInto === undefined) {
    await checkStatusChange(context, option, closeBasis);
    try {
      const comment = await client.comment(issueKey, { body: reason, actor });
      closingNote = {
        id: comment.id,
        ref: dispatchChildRef(dispatchIssueRef(issueKey), "comment", comment.id),
        answer: comment,
      };
    } catch (error) {
      if (error instanceof DispatchWriteLandedError) {
        throw new Error(
          `${error.message} That was the closing reason, so the close was not sent: read the issue's comments for it, then close with a reason that points at it, since retrying this call posts its reason again.`,
          { cause: error }
        );
      }
      const told = writeMayHaveLanded(error)
        ? "the reason may or may not have been posted, and the close was not sent: read the issue's comments before retrying, since retrying this call posts its reason again"
        : "the reason was not posted, so the close was not sent";
      if (error instanceof DispatchServiceError) throw refusalWithCode(error, told);
      if (error instanceof DispatchWriteUnsettledError) throw unsettledWithAccount(error, told);
      throw withAccount(error, told);
    }
  }
  if (childrenChange !== undefined) {
    return statusChangeCommand(context, before, childrenChange, closingNote);
  }
  const rank =
    rankBefore === undefined && rankAfter === undefined
      ? undefined
      : {
          ...(rankBefore === undefined ? {} : { before: rankBefore }),
          ...(rankAfter === undefined ? {} : { after: rankAfter }),
        };
  let after: Advised<Issue>;
  try {
    after = await client.updateIssue(issueKey, {
      ...(status === undefined ? {} : { status }),
      ...defined("folded_into", foldedInto),
      ...defined("fold_reason", foldedInto === undefined ? undefined : reason),
      ...(title === undefined ? {} : { title }),
      ...(labels === undefined ? {} : { labels }),
      ...(labelsAdd === undefined ? {} : { labels_add: labelsAdd }),
      ...(priority === undefined ? {} : { priority }),
      ...(assignee === undefined ? {} : { assignee }),
      ...(route === undefined ? {} : { route }),
      ...closeBasis,
      ...advancesWrite,
      ...(components === undefined ? {} : { components }),
      ...(dueDate === undefined ? {} : { due_date: dueDate === "" ? null : dueDate }),
      ...(rank === undefined ? {} : { rank }),
      ...defined("expected_sequence", fence),
      actor,
    });
  } catch (error) {
    if (error instanceof DispatchWriteLandedError) throw error;
    if (
      foldedInto !== undefined &&
      expectedSequence !== undefined &&
      error instanceof DispatchWriteUnsettledError
    ) {
      throw unsettledWithAccount(
        error,
        `the fold may already have taken effect. To recover the answer, repeat the same fold with --expected-sequence ${expectedSequence}`
      );
    }
    const answered = error instanceof DispatchWriteUnsettledError ? error.last : error;
    const taken =
      dispatchAnswered(answered, 500) && newLinks.length > 0
        ? `one of ${newLinks.join(", ")} may already be linked from another issue (a URL links exactly one issue)`
        : "";
    const revisionClause = advancesRevisionAnswer(issueKey, error);
    if (closingNote === undefined) {
      if (taken !== "" && !(error instanceof DispatchServiceError)) {
        throw withAccount(error, taken);
      }
      throw refusalWithCode(error, taken, revisionClause);
    }
    const landed = closeAccount(error, closingNote);
    if (error instanceof DispatchServiceError) {
      throw refusalWithCode(error, taken, revisionClause, landed);
    }
    if (error instanceof DispatchWriteUnsettledError) {
      throw unsettledWithAccount(error, taken, landed);
    }
    throw withAccount(error, [taken, landed].filter((clause) => clause !== "").join("; "));
  }
  refuseUnsavedRepository("updated", after, repo);
  refuseUnsavedDueDate("updated", after, dueDate);
  const links = after.external_links ?? [];
  const linkCount = `(${links.length} ${links.length === 1 ? "link" : "links"})`;
  const stated = (after.advances ?? [])
    .filter((advance) => !advance.inherited)
    .map((advance) => advance.id);
  const changes = [
    ...(closingNote === undefined
      ? []
      : [`reason posted as comment ${closingNote.id} (${closingNote.ref})`]),
    ...(status === undefined ? [] : [`status ${before.status} -> ${after.status}`]),
    ...(foldedInto === undefined ? [] : [`folded into dispatch://${foldedInto}`]),
    ...(title === undefined ? [] : [`title "${after.title}"`]),
    ...(labels === undefined && labelsAdd === undefined
      ? []
      : [
          (after.labels ?? []).length > 0
            ? `labels ${(after.labels ?? []).join(", ")}`
            : labels === undefined
              ? "labels none"
              : "labels cleared",
        ]),
    ...(priority === undefined
      ? []
      : [after.priority === null ? "priority cleared" : `priority -> P${after.priority}`]),
    ...(assignee === undefined
      ? []
      : [after.assignee === null ? "assignee cleared" : `assignee -> ${after.assignee}`]),
    ...(rank === undefined
      ? []
      : [
          `rank -> ${[
            ...(rankAfter === undefined ? [] : [`after ${rankAfter}`]),
            ...(rankBefore === undefined ? [] : [`before ${rankBefore}`]),
          ].join(", ")}`,
        ]),
    ...(requestedLinks === undefined
      ? []
      : [
          requestedLinks.length === 0
            ? "external links cleared"
            : newLinks.length === 0
              ? `already linked ${requestedLinks.join(", ")} ${linkCount}`
              : `linked ${newLinks.join(", ")} ${linkCount}`,
        ]),
    ...(removeExternalLink === undefined ? [] : [`unlinked ${removeExternalLink} ${linkCount}`]),
    ...(route === undefined
      ? []
      : [after.route === null ? "route cleared" : `route ${after.route}`]),
    ...(parent === undefined
      ? []
      : [after.parent === null ? "parent cleared" : `parent -> ${after.parent}`]),
    ...(advances === undefined
      ? []
      : [stated.length === 0 ? "advances cleared" : `advances ${stated.join(", ")}`]),
    ...(components === undefined ? [] : [componentsChange(components, after.components)]),
    ...(repo === undefined
      ? []
      : [
          after.repo === null
            ? `repo cleared (resolves to ${after.resolved_repo ?? "none"})`
            : `repo -> ${after.repo}`,
        ]),
    ...(dueDate === undefined
      ? []
      : [after.due_date === null ? "due date cleared" : `due date -> ${after.due_date}`]),
  ];
  const adviceLines = renderAdvice(input.tool, after.key, after.advice, {
    setsStatus: status !== undefined,
  });
  const result: DispatchToolResult = {
    text: [
      `${after.key}: ${changes.join("; ")}${await notSubscribed(issueTopic(after.key), input.subscriptions)}`,
      ...adviceLines,
    ].join("\n"),
    details: {
      issue: after.key,
      status: after.status,
      external_links: (after.external_links ?? []).map((link) => link.url),
      ...(closingNote === undefined ? {} : { comment: closingNote.id }),
      ...(after.advice === undefined ? {} : { advice: after.advice }),
    },
  };
  return withWriteRecipients(result, after, {
    additional: closingNote ? [closingNote.answer] : [],
  });
}

async function endedCloseCommand(
  context: CommandContext,
  issueKey: string,
  reason: string | undefined,
  expectedSequence: number | undefined
): Promise<DispatchToolResult> {
  if (reason === undefined || expectedSequence === undefined) {
    throw new Error(
      "--ended closes the issue through Dispatch's reasoned close and needs --status done, --reason and --expected-sequence"
    );
  }
  let record: VerifiedCloseRecord;
  try {
    record = await context.client.closeIssue(issueKey, {
      request_id: crypto.randomUUID(),
      expected_revision: expectedSequence,
      reason,
    });
  } catch (error) {
    if (error instanceof DispatchWriteLandedError) throw error;
    const told = `the close of ${issueKey} may already have taken effect. Read the issue: if it is not closed, run the command again, which sends a new request_id`;
    if (error instanceof DispatchWriteUnsettledError) throw unsettledWithAccount(error, told);
    if (writeOutcomeUnknown(error)) throw withAccount(error, told);
    throw refusalWithCode(error, `${issueKey} was not closed`);
  }
  let disposition: "verified" | "cancelled" | undefined;
  let told = "was already closed, so this close changed nothing";
  if (record.outcome === "closed" && record.reason !== "") {
    disposition = "cancelled";
    told =
      "closed as cancelled: Dispatch recorded the reason on the cancelled close, recorded no pass, and kept the check results";
  } else if (record.outcome === "closed") {
    disposition = "verified";
    told =
      "closed as verified: nothing blocked a verified close, so Dispatch recorded a verified close and kept the reason on the close request";
  }
  return {
    text: `${issueKey} ${told} (request ${record.request_id}, revision ${record.revision}).`,
    details: {
      issue: issueKey,
      request_id: record.request_id,
      outcome: record.outcome,
      ...defined("disposition", disposition),
      revision: record.revision,
    },
  };
}

export async function claimCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, input, issue } = context;
  const issueKey = issue();
  const release = optionalBoolean(args, "release") ?? false;
  let after: ClaimedIssue;
  try {
    after = release
      ? await client.releaseIssueClaim(issueKey, { actor })
      : await client.claimIssue(issueKey, { actor });
  } catch (error) {
    throw refusalWithCode(error);
  }
  const held = after.claim;
  const legionManaged = after.legion_managed_status === true;
  let text: string;
  if (release) {
    const released = `${issueKey}: claim released; nobody is working it now. Its status is still ${after.status}`;
    text = legionManaged
      ? `${released}; ${LEGION_OWNS_STATUS}`
      : `${released} — move it yourself if that is no longer where the work is.`;
  } else {
    if (held === null) {
      throw new Error(`Dispatch claimed ${issueKey} but answered with no claim`);
    }
    const claimed = `${issueKey}: claimed by you since ${held.at}. Its status is ${after.status}`;
    const reaches = `A person's answers, comments and messages on ${issueKey} now reach you directly.`;
    text = legionManaged
      ? `${claimed}; ${LEGION_OWNS_STATUS} Release the claim when you stop. ${reaches}`
      : `${claimed}; a claim moves nothing, so move it to in_progress with dispatch issue-update when you start, and release the claim when you stop. ${reaches}`;
  }
  const result: DispatchToolResult = {
    text: `${text}${await notSubscribed(issueTopic(issueKey), input.subscriptions)}`,
    details: { issue: issueKey, status: after.status, claim: held },
  };
  return withWriteRecipients(result, after);
}

export async function searchCommand(
  context: ReadingContext<CommandContext>
): Promise<DispatchToolResult> {
  const { args, client, linkBase, reading } = context;
  const query = stringArg(args, "query");
  const project = optionalString(args, "project");
  const limit = optionalNumber(args, "limit");
  const offset = optionalNumber(args, "offset");
  const kind = optionalStringArray(args, "kind") as SearchResultKind[] | undefined;
  const scope = {
    ...(project === undefined ? {} : { project }),
    ...(kind === undefined ? {} : { kind }),
  };
  const search = client
    .search(
      query,
      {
        ...scope,
        ...(limit === undefined ? {} : { limit }),
        ...(offset === undefined ? {} : { offset }),
      },
      reading.cut
    )
    .catch((error: unknown) => {
      throw searchNotRun(error);
    });
  const asksLongFiles =
    (offset ?? 0) === 0 && reading.cut === undefined && (kind?.includes("document") ?? true);
  const longFiles = asksLongFiles ? longFilesRead(client, query, scope) : undefined;
  return searchAnswer(await search, query, offset, linkBase, reading.cut?.asOf, await longFiles);
}

const LONG_FILES_SHOWN = 5;

async function longFilesRead(
  client: DispatchClient,
  query: string,
  scope: Pick<SearchOptions, "kind" | "project">
): Promise<LongFilesRead | undefined> {
  try {
    const read = await client.searchLongFiles(query, { ...scope, limit: LONG_FILES_SHOWN });
    return read.state === "off" ? undefined : read;
  } catch (error) {
    return dispatchAnswered(error, 404) ? undefined : "failed";
  }
}

export async function relatedCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, linkBase } = context;
  const project = stringArg(args, "project");
  const title = optionalString(args, "title");
  const text = optionalString(args, "text");
  const excludeIssues = optionalStringArray(args, "exclude_issues");
  const keywordsOnly = optionalBoolean(args, "keywords_only");
  const suggestions = await client.related(project, {
    ...(title === undefined ? {} : { title }),
    ...(text === undefined ? {} : { text }),
    ...(excludeIssues === undefined ? {} : { exclude_issues: excludeIssues }),
    ...(keywordsOnly === undefined ? {} : { keywords_only: keywordsOnly }),
  });
  return {
    text: relatedCheckLines(suggestions, {
      project,
      text: [title, text].filter((part) => part !== undefined).join("\n"),
      linkBase,
    }).join("\n"),
    details: { project, suggestions },
  };
}

const FORMAT_CHARACTER = /\p{Cf}/u;

function breaksRow(value: string): boolean {
  for (const character of value) {
    const code = character.codePointAt(0) ?? 0;
    if (code < 0x20 || (code >= 0x7f && code <= 0x9f) || code === 0x2028 || code === 0x2029) {
      return true;
    }
    if (character === "·" || character === "," || character === '"') return true;
    if (FORMAT_CHARACTER.test(character)) return true;
  }
  return false;
}

function rowPart(value: string): string {
  if (!breaksRow(value)) return value;
  return JSON.stringify(value).replace(
    /[\u0085\u2028\u2029]/g,
    (character) => `\\u${character.charCodeAt(0).toString(16).padStart(4, "0")}`
  );
}

function listedMember<K extends string>(
  name: K,
  value: string | null | undefined,
  atCut: boolean
): Partial<Record<K, string | null>> {
  if (value === undefined && atCut) return {};
  return { [name]: value ?? null } as Record<K, string | null>;
}

function issueListingRow(row: IssueSummary, atCut: boolean) {
  return {
    key: row.key,
    title: row.title,
    status: row.status,
    priority: row.priority,
    resolved_priority: row.resolved_priority,
    priority_from: row.priority_from,
    parent: row.parent,
    labels: row.labels ?? [],
    open_asks: row.open_asks,
    claim: row.claim ?? null,
    route: row.route ?? null,
    ...listedMember("route_status", row.route_status, atCut),
    ...listedMember("route_holder", row.route_holder, atCut),
    ...listedMember("route_status_reason", row.route_status_reason, atCut),
    updated_at: row.updated_at,
    progress: row.progress,
  };
}

function listingRouteText(row: IssueSummary): string {
  const route = row.route ?? null;
  const status: string | null | undefined = row.route_status;
  if (route === null || status === "live" || status === null) return "";
  if (status === undefined) {
    return ` · route ${route} (the listing does not say whether it reaches anyone)`;
  }
  return ` · route ${routeText(row, { name: rowPart })}`;
}

function issueListingLine(
  row: IssueSummary,
  agents: LiveAgents | undefined,
  namesProject: boolean
): string {
  const claim = row.claim ?? null;
  const progress = progressText(row.progress, " · ");
  const labels = row.labels ?? [];
  const priority = priorityText(row);
  return (
    `${row.key} [${row.status}]${priority === undefined ? "" : ` ${priority}`} ` +
    rowPart(row.title) +
    (namesProject ? ` · project ${row.key.slice(0, row.key.indexOf("-"))}` : "") +
    (row.parent ? ` · child of ${row.parent}` : "") +
    (labels.length === 0 ? "" : ` · labels ${labels.map(rowPart).join(", ")}`) +
    (row.open_asks === 0
      ? ""
      : ` · ${row.open_asks} open ${row.open_asks === 1 ? "ask" : "asks"}`) +
    (claim === null
      ? ""
      : ` · claimed by ${claimText(claim, agents, { name: rowPart, read: row.claim_liveness ?? {} })}`) +
    (progress === "" ? "" : ` · ${progress}`) +
    listingRouteText(row)
  );
}

export async function issuesCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client } = context;
  const project = optionalString(args, "project")?.trim() || undefined;
  const status = optionalString(args, "status");
  const parent = optionalString(args, "parent");
  const label = optionalString(args, "label");
  const priority = optionalPriorityFilter(args, "priority");
  const updatedSince = optionalString(args, "updated_since");
  const routeStatus = optionalString(args, "route_status") as IssueRouteStatus | undefined;
  const filters = {
    ...(project === undefined ? { order: "rank" as const } : { project }),
    ...(status === undefined ? {} : { status }),
    ...(parent === undefined ? {} : { parent }),
    ...(label === undefined ? {} : { label }),
    ...(priority === undefined ? {} : { priority }),
    ...(updatedSince === undefined ? {} : { updated_since: updatedSince }),
    ...(routeStatus === undefined ? {} : { route_status: routeStatus }),
  };
  const cut = new AnswerCut();
  const page =
    optionalBoolean(args, "all") === true
      ? await client.listAllIssues(filters, cut).then((issues) => ({
          issues,
          total: issues.length,
          limit: issues.length,
          offset: 0,
        }))
      : await client.listIssuePage(
          filters,
          {
            limit: optionalNumber(args, "limit") ?? DEFAULT_ISSUE_PAGE_LIMIT,
            offset: optionalNumber(args, "offset") ?? 0,
          },
          cut
        );
  const { total, limit, offset } = page;
  const issues = page.issues ?? [];
  const atCut = cut.cut !== undefined;
  const listing = {
    issues: issues.map((row) => issueListingRow(row, atCut)),
    total,
    offset,
    limit,
  };
  if (printsJson(args)) {
    return { text: JSON.stringify(listing), details: listing };
  }
  const agents = await liveAgents(client, sessionsOf(issues.map((row) => row.claim?.actor)));
  const isPartial = offset !== 0 || issues.length !== total;
  const showing = !isPartial
    ? ""
    : issues.length === 0
      ? `showing 0-0 of ${total}`
      : pageSummaryText(offset, issues.length, total);
  const noun = issues.length === 1 ? "issue" : "issues";
  const heading =
    project === undefined
      ? `${issues.length} ${noun} across all projects, in the one board order`
      : `${issues.length} ${noun} in ${project}`;
  return {
    text:
      issues.length === 0
        ? `No issues in ${project ?? "any project"}.${isPartial ? ` (${showing})` : ""}`
        : [
            heading + (isPartial ? ` (${showing})` : ""),
            ...issues.map((row) => issueListingLine(row, agents, project === undefined)),
          ].join("\n"),
    details: listing,
  };
}
