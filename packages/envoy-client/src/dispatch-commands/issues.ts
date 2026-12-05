import type {
  Advised,
  CheckResultRecorded,
  ClaimedIssue,
  DuplicateCandidate,
  Issue,
  IssueCheckResults,
  IssueComponents,
  IssueComponentsInput,
  IssueDetails,
  IssueRouteStatus,
  IssueSummary,
  SearchResultKind,
} from "@legion/contracts";
import { DEFAULT_ISSUE_PAGE_LIMIT, issueStatusOptionsOf } from "@legion/contracts";
import { actorText } from "../actor-text";
import { commandLine, fieldFlag } from "../dispatch-command";
import {
  AnswerCut,
  type AsOfRead,
  type DispatchClient,
  DispatchServiceError,
  DispatchWriteLandedError,
  DispatchWriteUnsettledError,
} from "../dispatch-http";
import { dispatchChildRef, dispatchIssueRef, issueTopic } from "../dispatch-owner";
import { messageFor } from "../errors";
import { relatedCheckLines } from "../related-check";
import { printableJson } from "../runner-log";
import { pageSummaryText, searchAnswer } from "../search-answer";
import { otherAdviceLines, renderAdvice } from "./advice";
import {
  type CommandContext,
  type DispatchToolResult,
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
  unsettledWithAccount,
  withAccount,
  writeMayHaveLanded,
} from "./failures";
import { linkFor } from "./links";
import {
  refuseServerWithoutAdvances,
  refuseServerWithoutDueDate,
  refuseUnsavedDueDate,
  refuseUnsavedRepository,
} from "./older-server";
import {
  claimText,
  holdsSession,
  type LiveAgents,
  liveAgents,
  priorityText,
  progressText,
  routeText,
} from "./render-issue";
import {
  formatCheckResults,
  formatNoVerificationDocument,
  recorderPhrase,
} from "./render-results";
import { notSubscribed } from "./results";
import { specCheckResultCommand, specCheckResultsCommand } from "./spec-check-results";
import { issuesBeforeStatusChange, statusChangeCommand } from "./status-change";

/** The change line after a components write: what the issue's own attachment became. */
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

const architectureComponentsAction =
  'Review the `dispatch` skill, "Architecture components", to attach it to the parts it changes or mark it as non-architectural with a reason.';

/** What both claim results say when the server answers `legion_managed_status`: on an issue
 *  Legion runs, its daemon owns the status. One copy, since the claim and the release
 *  must say the same thing. */
const LEGION_OWNS_STATUS =
  "Legion's daemon moves this issue's status on an issue it runs, so leave it alone — where Dispatch runs with DISPATCH_LEGION_STATUS_SCOPE on, it refuses a status written here from a credential without the person or legion-status scope (403 LEGION_STATUS_SCOPE_REQUIRED), but for done, backlog, icebox or triage from an architect of an issue above with its own broker token, and otherwise the daemon undoes it.";

/**
 * Guidance only: creation already succeeded, so an unavailable source lookup must not turn this
 * into a failed write.
 */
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

/** The clause a 409 ADVANCES_REVISION adds to the refusal: how the caller answers it, since the
 *  server's sentence speaks of the API's field and not of this command's flags. In both of the
 *  server's sentences (`refuseAdvancesRevision`, internal/dispatch/api/issue_advances.go) the
 *  last number is the revision the issue holds, and no other field of the answer carries it, so
 *  the clause takes that number. Every other error adds nothing, so it reads as it did. */
function advancesRevisionAnswer(issueKey: string, error: unknown): string {
  if (!dispatchAnswered(error, 409) || error.code !== "ADVANCES_REVISION") return "";
  const held = /(\d+)\D*$/.exec(error.message)?.[1] ?? "<the revision named above>";
  return `read the issue with ${commandLine("dispatch_read", { issue: issueKey })}, then send the whole set you mean with ${fieldFlag("dispatch_issue_update", "advances_revision")} ${held}`;
}

/** The two members a create or an update names the issue's waits by: needs, which a Dispatch of
 *  the issue tree reads, and blocked_by with the same targets, which a Dispatch of the release
 *  before reads alone, so a CLI of this release is served by either (R10 of the issue-tree spec).
 *  A call naming no waits sends neither. */
function waitsBody(blockedBy: readonly string[] | undefined): {
  readonly needs?: string[];
  readonly blocked_by?: string[];
} {
  return blockedBy === undefined ? {} : { needs: [...blockedBy], blocked_by: [...blockedBy] };
}

/** The issues an issue answer says the issue waits on: its needs, where the answer holds it, and
 *  else its blocked_by, which a Dispatch of the release before answers alone. */
function waitsOf(issue: {
  readonly needs?: readonly string[] | null;
  readonly blocked_by?: readonly string[] | null;
}): readonly string[] {
  return issue.needs ?? issue.blocked_by ?? [];
}

/** `dispatch issue`: open an issue, or report the one an external reference already holds. */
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
  const labels = optionalStringArray(args, "labels");
  const blockedBy = optionalStringArray(args, "blocked_by");
  const duplicateOf = optionalString(args, "duplicate_of");
  const filedFrom = optionalString(args, "filed_from");
  const advances = optionalStringArray(args, "advances");
  try {
    const created = await client.issue({
      project,
      title,
      ...(parent === undefined ? {} : { parent }),
      ...waitsBody(blockedBy),
      ...(duplicateOf === undefined ? {} : { duplicate_of: duplicateOf }),
      ...(filedFrom === undefined ? {} : { filed_from: filedFrom }),
      ...(advances === undefined ? {} : { advances }),
      ...(external === undefined ? {} : { external }),
      ...(force === undefined ? {} : { force }),
      ...(spec === undefined ? {} : { spec }),
      ...(priority === undefined ? {} : { priority }),
      ...(assignee === undefined ? {} : { assignee }),
      ...(components === undefined ? {} : { components }),
      ...(repo === undefined ? {} : { repo }),
      ...(dueDate === undefined ? {} : { due_date: dueDate }),
      ...(labels === undefined ? {} : { labels }),
      actor,
    });
    refuseUnsavedRepository(created.created ? "created" : "already holds", created, repo);
    refuseUnsavedDueDate(created.created ? "created" : "already holds", created, dueDate);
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
    const href = linkFor(`/issues/${encodeURIComponent(created.key)}`, linkBase);
    // Dispatch picks the assignee when the call names none (the creating person, the personal
    // token's owner, the parent's, or the project's default), so the line says whom it
    // answered.
    const assigned =
      created.assignee === undefined
        ? ""
        : created.assignee === null
          ? "; unassigned"
          : `; assigned to ${created.assignee}`;
    const suffixes = `${assigned}${await notSubscribed(issueTopic(created.key), input.subscriptions)}`;
    // Dispatch answers an `external` reference it already holds with that issue and nothing
    // new, so no related-item check was made and "search before you rely on this being new"
    // does not apply: the first line says so instead.
    return {
      text: [
        created.created
          ? `Created ${created.key}: ${created.title} → ${href}${suffixes}`
          : `Dispatch already holds ${created.key}: ${created.title} → ${href}; nothing was created${suffixes}`,
        ...(created.created
          ? relatedCheckLines(created.advice?.suggestions, {
              project: created.project,
              text: title,
              linkBase,
            })
          : []),
        ...adviceLines,
      ].join("\n"),
      details: {
        issue: created.key,
        ...(created.advice === undefined ? {} : { advice: created.advice }),
      },
    };
  } catch (error) {
    if (!(error instanceof DispatchServiceError) || error.code !== "POSSIBLE_DUPLICATE") {
      throw error;
    }
    const candidates = duplicateCandidates(error);
    return {
      text: [
        `Not created: "${title}" is a near copy of an open issue.`,
        ...candidates.map((candidate) => {
          const href = linkFor(candidate.href, linkBase);
          return `${candidate.key} [${candidate.status}] ${candidate.title} → ${href}`;
        }),
        "Read each issue above. If one is the same work, fold this into it by the duplicate rule of skill://dispatch-first.",
        "If none is, run dispatch issue again with --force, and write in the new issue's spec why it is not each issue named here.",
      ].join("\n"),
      details: { duplicates: candidates },
      refused: true,
    };
  }
}

/** `dispatch issue-update`: change one issue's fields, posting a closing reason first. `--labels-add`
 *  adds labels to those the issue holds, inside Dispatch's write, where `--label` replaces them.
 *  With an option of the status change, it sends that route in place of the PATCH. */
export async function issueUpdateCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, input, issue } = context;
  const issueKey = issue();
  const status = optionalString(args, "status");
  const reason = optionalString(args, "reason");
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
  const labels = optionalStringArray(args, "labels");
  const labelsAdd = optionalStringArray(args, "labels_add");
  const blockedBy = optionalStringArray(args, "blocked_by");
  const duplicateOf = optionalString(args, "duplicate_of");
  const filedFrom = optionalString(args, "filed_from");
  const advances = optionalStringArray(args, "advances");
  const advancesRevision = optionalNumber(args, "advances_revision");
  const requestedLinks = Array.isArray(args.external_links)
    ? [...new Set(args.external_links as string[])]
    : undefined;
  // The schema refused an option beside any field but status and reason, include_children beside
  // unlink_children, and include_children with done.
  const options = issueStatusOptionsOf(args);
  let before: IssueDetails;
  try {
    before = await client.getIssue(issueKey);
  } catch (error) {
    throw refusalWithCode(error);
  }
  if (advances !== undefined) refuseServerWithoutAdvances(before);
  if (dueDate !== undefined) refuseServerWithoutDueDate(before);
  // The command replaces the issue's own set. The revision it carries is the caller's alone: a
  // revision says which read the whole set answers, and only a read the caller saw can be that
  // read. The revision of this command's own read would let the set retract a relation another
  // writer added after the caller last read the issue. With none, the server takes the write one
  // relation at a time and refuses one that moves two or more (409 ADVANCES_REVISION), naming the
  // revision it holds, and the catch below says how to answer that refusal.
  const advancesWrite =
    advances === undefined
      ? undefined
      : { advances, ...defined("advances_revision", advancesRevision) };
  // The schema admits reason only beside status done. The reason is posted first, so the
  // close carries its note and an issue that cannot take the note stays open. Dispatch takes
  // messages on a closed issue (though not asks or artifacts) and answers a second close with
  // ISSUE_CLOSED, so an issue already closed gets that refusal here, before its reason could
  // land as a stray message.
  if (status === "done" && typeof before.closed_at === "string") {
    throw refusalWithCode(
      new DispatchServiceError("ISSUE_CLOSED", 409, "issue is closed"),
      `${issueKey} closed at ${before.closed_at}, so the reason was not posted and the close was not sent`
    );
  }
  const issuesBefore =
    options.length === 0 ? undefined : await issuesBeforeStatusChange(client, before, options);
  let closingNote: ClosingNote | undefined;
  if (reason !== undefined) {
    try {
      const message = await client.message(issueKey, { body: reason, actor });
      closingNote = {
        id: message.id,
        ref: dispatchChildRef(dispatchIssueRef(issueKey), "message", message.id),
      };
    } catch (error) {
      if (error instanceof DispatchWriteLandedError) {
        throw new Error(
          `${error.message} That was the closing reason, so the close was not sent: read the issue's messages for it, then close with a reason that points at it, since retrying this call posts its reason again.`,
          { cause: error }
        );
      }
      // The close's PATCH below follows the same rule: only an answer sent before the reason
      // could be stored proves it was not posted. An unsettled post is told in these words alone,
      // which say what it was.
      const told = writeMayHaveLanded(error)
        ? "the reason may or may not have been posted, and the close was not sent: read the issue's messages before retrying, since retrying this call posts its reason again"
        : "the reason was not posted, so the close was not sent";
      if (error instanceof DispatchServiceError) throw refusalWithCode(error, told);
      if (error instanceof DispatchWriteUnsettledError) throw unsettledWithAccount(error, told);
      throw withAccount(error, told);
    }
  }
  if (issuesBefore !== undefined) {
    return statusChangeCommand(context, before, options, issuesBefore, closingNote);
  }
  // The server replaces the whole link set. The common call is "link the pull request I just
  // opened", so a non-empty list merges by URL and keeps every existing link (and its kind).
  // An explicit empty list (only `--clear-external-links` sends one) is a genuine clear: it
  // replaces the set with nothing rather than merging in zero new links, which would just
  // re-send the issue's current links unchanged.
  const existingLinks = before.external_links ?? [];
  const linked = existingLinks.map((link) => link.url);
  const newLinks = requestedLinks?.filter((url) => !linked.includes(url)) ?? [];
  const sentLinks =
    requestedLinks === undefined
      ? undefined
      : requestedLinks.length === 0
        ? []
        : [...existingLinks, ...newLinks.map((url) => ({ url }))];
  // A rank with neither neighbour is not a no-op: the server ranks the issue last in its
  // project. So an ordinary update sends no rank key at all.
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
      ...(title === undefined ? {} : { title }),
      ...(labels === undefined ? {} : { labels }),
      ...(labelsAdd === undefined ? {} : { labels_add: labelsAdd }),
      ...(priority === undefined ? {} : { priority }),
      ...(assignee === undefined ? {} : { assignee }),
      ...(route === undefined ? {} : { route }),
      // `--parent ''` clears as `--clear-parent` does: the server clears a parent on JSON null and
      // refuses a blank one (400 PARENT_INPUT), so an empty value goes out as null. The tool's
      // description names only null, since the going catalogue sends `""` as given.
      ...(parent === undefined ? {} : { parent: parent === "" ? null : parent }),
      ...waitsBody(blockedBy),
      ...(duplicateOf === undefined
        ? {}
        : { duplicate_of: duplicateOf === "" ? null : duplicateOf }),
      ...(filedFrom === undefined ? {} : { filed_from: filedFrom === "" ? null : filedFrom }),
      ...advancesWrite,
      ...(components === undefined ? {} : { components }),
      ...(repo === undefined ? {} : { repo: repo === "" ? null : repo }),
      // `--due-date ''` clears as `--clear-due-date` does, as an empty `--parent` does: the server
      // clears the day on JSON null and refuses a blank one (400 DUE_DATE_INPUT).
      ...(dueDate === undefined ? {} : { due_date: dueDate === "" ? null : dueDate }),
      ...(sentLinks === undefined ? {} : { external_links: sentLinks }),
      ...(rank === undefined ? {} : { rank }),
      actor,
    });
  } catch (error) {
    // The update is this call's own last write: one that landed without its answer is the
    // call's landing, which the caller reports as done.
    if (error instanceof DispatchWriteLandedError) throw error;
    // A URL links exactly one issue. A server from before EXTERNAL_LINK_TAKEN answers the
    // unique-index violation with 500 INTERNAL, which names nothing; say what it means. A
    // gateway's 500 page is not that answer, and gets no such reading. A 500 can also come after
    // the update committed, so the client ends such a write unsettled (write-outcome.ts), with
    // that answer as `last`: the hint reads it there and joins the unsettled account.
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
    // The reason is on the issue, so a blind retry would post it a second time: the error
    // says where the first one is, and whether the close may have landed anyway.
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
  // What the issue states itself after the write: the answer carries the inherited ones beside
  // them, and this write replaced only its own.
  const stated = (after.advances ?? [])
    .filter((advance) => !advance.inherited)
    .map((advance) => advance.id);
  const changes = [
    ...(closingNote === undefined
      ? []
      : [`reason posted as message ${closingNote.id} (${closingNote.ref})`]),
    ...(status === undefined ? [] : [`status ${before.status} -> ${after.status}`]),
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
    ...(route === undefined
      ? []
      : [after.route === null ? "route cleared" : `route ${after.route}`]),
    ...(parent === undefined
      ? []
      : [after.parent === null ? "parent cleared" : `parent -> ${after.parent}`]),
    ...(blockedBy === undefined
      ? []
      : [
          waitsOf(after).length === 0
            ? "blocked_by cleared"
            : `blocked by ${waitsOf(after).join(", ")}`,
        ]),
    ...(duplicateOf === undefined
      ? []
      : [
          (after.duplicate_of ?? null) === null
            ? "duplicate_of cleared"
            : `duplicate of ${after.duplicate_of}`,
        ]),
    ...(filedFrom === undefined
      ? []
      : [
          (after.filed_from ?? null) === null
            ? "filed_from cleared"
            : `filed from ${after.filed_from}`,
        ]),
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
  return {
    text: [
      `${after.key}: ${changes.join("; ")}${await notSubscribed(issueTopic(after.key), input.subscriptions)}`,
      ...adviceLines,
    ].join("\n"),
    details: {
      issue: after.key,
      status: after.status,
      external_links: (after.external_links ?? []).map((link) => link.url),
      ...(closingNote === undefined ? {} : { message: closingNote.id }),
      ...(after.advice === undefined ? {} : { advice: after.advice }),
    },
  };
}

/** `dispatch claim`: take the issue's claim for this session, or release the one it holds. */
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
    // ISSUE_CLAIMED and CLAIM_CONTENDED are two different refusals with two different
    // answers, and the tool description and the skill both name the codes.
    throw refusalWithCode(error);
  }
  const held = after.claim;
  // On an issue Legion runs, the result says who owns the status (LEGION_OWNS_STATUS) rather
  // than asking for a move.
  // An absent field (an older Dispatch, or a failed label walk) reads as not managed.
  const legionManaged = after.legion_managed_status === true;
  // A release answers with the claim cleared or it does not answer at all: the server
  // refuses a release the caller may not make (409 ISSUE_CLAIMED, naming the live holder),
  // and loads the issue inside the releasing transaction. So there is no "released but
  // still claimed" state to render here.
  let text: string;
  if (release) {
    const released = `${issueKey}: claim released; nobody is working it now. Its status is still ${after.status}`;
    text = legionManaged
      ? `${released}; ${LEGION_OWNS_STATUS}`
      : `${released} — move it yourself if that is no longer where the work is.`;
  } else {
    if (held === null) {
      // A successful claim always answers with the claim in place; anything else is a
      // server that no longer matches this contract, worth saying rather than papering over.
      throw new Error(`Dispatch claimed ${issueKey} but answered with no claim`);
    }
    const claimed = `${issueKey}: claimed by you since ${held.at}. Its status is ${after.status}`;
    // The claimant route (Dispatch's outbox) delivers a person's answers, comments and
    // messages on the issue to this session; the notSubscribed suffix below is about every
    // other event on the issue.
    const reaches = `A person's answers, comments and messages on ${issueKey} now reach you directly.`;
    text = legionManaged
      ? `${claimed}; ${LEGION_OWNS_STATUS} Release the claim when you stop. ${reaches}`
      : `${claimed}; a claim moves nothing, so move it to in_progress with dispatch issue-update when you start, and release the claim when you stop. ${reaches}`;
  }
  return {
    text: `${text}${await notSubscribed(issueTopic(issueKey), input.subscriptions)}`,
    details: { issue: issueKey, status: after.status, claim: held },
  };
}

/** `dispatch search`: the issues, documents and items matching one query; at a cut, the text each
 *  item had then. */
export async function searchCommand(
  context: ReadingContext<CommandContext>
): Promise<DispatchToolResult> {
  const { args, client, linkBase, reading } = context;
  const query = stringArg(args, "query");
  const project = optionalString(args, "project");
  const limit = optionalNumber(args, "limit");
  const offset = optionalNumber(args, "offset");
  // The schema holds the vocabulary (`SEARCH_KINDS`), and Dispatch refuses a kind outside it,
  // so the values are passed on as they were written rather than checked twice.
  const kind = optionalStringArray(args, "kind") as SearchResultKind[] | undefined;
  const search = await client.search(
    query,
    {
      ...(project === undefined ? {} : { project }),
      ...(limit === undefined ? {} : { limit }),
      ...(offset === undefined ? {} : { offset }),
      ...(kind === undefined ? {} : { kind }),
    },
    reading.cut
  );
  return searchAnswer(search, query, offset, linkBase, reading.cut?.asOf);
}

/** `dispatch related`: the issues a title and text look like, before one more is opened. */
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

/** A Unicode format character (Cf), which `breaksRow` quotes. */
const FORMAT_CHARACTER = /\p{Cf}/u;

/** Whether a title, a label or a holder's name holds what can split an issue's one-line row or
 *  forge a part of it: the ` · ` that parts the row, the `, ` that parts the labels, a `"` that
 *  opens or closes a quoted part, any control or line-separating character (C0, DEL, C1 with
 *  U+0085, U+2028, U+2029), and any Unicode format character (Cf: a zero-width or bidirectional
 *  mark, which can hide or reorder what a row shows). Lookalikes of `·` are left out: the row
 *  prints the parent as a part of its own. Dispatch trims only a title's ends (`issue_create.go`,
 *  `issue_patch.go`) and a label's (`normalizeIssueLabels`), and an agent writes a session's
 *  title, which names a claim's holder, so a part holding any of them is printed quoted
 *  (`rowPart`), as a route's holder is: a title or a holder holding ` · child of ACME-9` then
 *  cannot read as a child's row, and a reader that skips what is in quotes skips each quoted part
 *  whole. */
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

/** One part of a row as `breaksRow` says: as written, or quoted as JSON quotes it, with the three
 *  separators JSON leaves raw (U+0085, U+2028, U+2029) escaped too, so no quoted part splits the
 *  row for a reader that breaks lines on them. */
function rowPart(value: string): string {
  if (!breaksRow(value)) return value;
  return JSON.stringify(value).replace(
    /[\u0085\u2028\u2029]/g,
    (character) => `\\u${character.charCodeAt(0).toString(16).padStart(4, "0")}`
  );
}

/** A member of a `dispatch issues` row's details: `{ [name]: value }`, null where Dispatch
 *  answered none, or nothing at all where a listing at a cut left the member out, since its null
 *  says something of the present (no route, nobody holds it, no reason) that the cut does not. */
function listedMember<K extends string>(
  name: K,
  value: string | null | undefined,
  atCut: boolean
): Partial<Record<K, string | null>> {
  if (value === undefined && atCut) return {};
  return { [name]: value ?? null } as Record<K, string | null>;
}

/** One issue of `dispatch issues` as the call's details carry it. A listing Dispatch answered at a
 *  cut (`atCut`), as it answers a token that carries one, leaves out where each route reaches
 *  (`Dispatch-As-Of-Absent`), and the row leaves those members out too (`listedMember`). */
function issueListingRow(row: IssueSummary, atCut: boolean) {
  return {
    key: row.key,
    title: row.title,
    status: row.status,
    priority: row.priority,
    // The priority the issue works at and the issue it takes it from, as Dispatch served them: a
    // Dispatch release that sends no `resolved_priority` sends no `priority_from` either, and the
    // JSON row then carries neither.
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

/**
 * What a line of `dispatch issues` says of the issue's route. A route that reaches a live session
 * changes nothing about the line; one that reaches nobody, or cannot be judged, is what the owner
 * audit reads. A listing read with a token that carries a cut answers as of that cut, and leaves
 * out where each route reaches (`Dispatch-As-Of-Absent`): its state is then absent, not null, and
 * the line names the route and says that the listing does not say whether it reaches anyone, so
 * it never reads as a route that reaches a live session.
 */
function listingRouteText(row: IssueSummary): string {
  const route = row.route ?? null;
  const status: string | null | undefined = row.route_status;
  if (route === null || status === "live" || status === null) return "";
  if (status === undefined) {
    return ` · route ${route} (the listing does not say whether it reaches anyone)`;
  }
  return ` · route ${routeText(row, { name: rowPart })}`;
}

/** One issue of `dispatch issues` as a line: its key, status, priority (`priorityText`) and
 *  title, its parent and labels, its open asks, its claim, its progress, and its route
 *  (`listingRouteText`). Each title, label and holder that could split the row is quoted
 *  (`rowPart`). */
function issueListingLine(row: IssueSummary, agents: LiveAgents | undefined): string {
  const claim = row.claim ?? null;
  const progress = progressText(row.progress, " · ");
  const labels = row.labels ?? [];
  const priority = priorityText(row);
  return (
    `${row.key} [${row.status}]${priority === undefined ? "" : ` ${priority}`} ` +
    rowPart(row.title) +
    // The help says each row carries its parent and labels: a root names no parent, so a reader
    // of the text tells the open roots from their children.
    (row.parent ? ` · child of ${row.parent}` : "") +
    (labels.length === 0 ? "" : ` · labels ${labels.map(rowPart).join(", ")}`) +
    (row.open_asks === 0
      ? ""
      : ` · ${row.open_asks} open ${row.open_asks === 1 ? "ask" : "asks"}`) +
    (claim === null ? "" : ` · claimed by ${claimText(claim, agents, { name: rowPart })}`) +
    (progress === "" ? "" : ` · ${progress}`) +
    listingRouteText(row)
  );
}

/** Whether a call prints JSON that a program reads without the CLI's own lines. */
export function printsJson(tool: string, args: Readonly<Record<string, unknown>>): boolean {
  const { json } = args;
  return json === true && (tool === "dispatch_issues" || tool === "dispatch_results");
}

/** `dispatch issues`: one project's issues, filtered and paged as the arguments ask, as lines or,
 *  with `--json`, as one JSON object. */
export async function issuesCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, input } = context;
  const project = stringArg(args, "project");
  const status = optionalString(args, "status");
  const parent = optionalString(args, "parent");
  const label = optionalString(args, "label");
  const priority = optionalPriorityFilter(args, "priority");
  const updatedSince = optionalString(args, "updated_since");
  // The zod spec already refused anything but one of ISSUE_ROUTE_STATUSES.
  const routeStatus = optionalString(args, "route_status") as IssueRouteStatus | undefined;
  const filters = {
    project,
    ...(status === undefined ? {} : { status }),
    ...(parent === undefined ? {} : { parent }),
    ...(label === undefined ? {} : { label }),
    ...(priority === undefined ? {} : { priority }),
    ...(updatedSince === undefined ? {} : { updated_since: updatedSince }),
    ...(routeStatus === undefined ? {} : { route_status: routeStatus }),
  };
  // --all reads the whole filtered listing in one request, which Dispatch answers as a bare
  // array; argumentProblems has already refused it beside --limit or --offset. Everything
  // else pages exactly as before, the tool's schema having refused a limit outside
  // 1..MAX_ISSUE_PAGE_LIMIT and a negative or fractional offset.
  // A token that carries a cut is answered at its cut whatever this read sends, and the listing
  // learns that cut from the answer (`AnswerCut`).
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
  if (printsJson(input.tool, args)) {
    return { text: JSON.stringify(listing), details: listing };
  }
  const agents = await liveAgents(
    client,
    issues.some((row) => holdsSession(row.claim))
  );
  const isPartial = offset !== 0 || issues.length !== total;
  const showing = !isPartial
    ? ""
    : issues.length === 0
      ? `showing 0-0 of ${total}`
      : pageSummaryText(offset, issues.length, total);
  return {
    text:
      issues.length === 0
        ? `No issues in ${project}.${isPartial ? ` (${showing})` : ""}`
        : [
            `${issues.length} ${issues.length === 1 ? "issue" : "issues"} in ${project}` +
              (isPartial ? ` (${showing})` : ""),
            ...issues.map((row) => issueListingLine(row, agents)),
          ].join("\n"),
    details: listing,
  };
}

/** Whether the CLI's `--dry-run` of a call asks Dispatch what the call's write would answer: a
 *  `dispatch result` record of an issue's check, whose dry run prints the pull-request body line
 *  the record would print, since that line is Dispatch's to write and a copy written here would
 *  be a second grammar. Every other dry run, a retraction's and a CI job's record of a check of
 *  the spec files (`project`) included, prints the arguments and writes nothing. A command whose
 *  call asks Dispatch something before it writes asks that too, through its step in the command
 *  table (`DispatchCommand.dryRun`): `dispatch artifact` asks how Dispatch would store its text.
 *  A dry run with no such question sends nothing.
 */
export function dryRunAsksDispatch(tool: string, args: Readonly<Record<string, unknown>>): boolean {
  const { retract, project } = args;
  return tool === "dispatch_result" && retract === undefined && project === undefined;
}

/** `dispatch result`: record one result of one check of an issue's Verification document, or,
 *  with `project`, a CI job's result of a check of the spec files; or, as the CLI's dry run of
 *  an issue's record, ask Dispatch for the pull-request body line the record would print. */
export async function resultCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor } = context;
  if (optionalString(args, "project") !== undefined) {
    return await specCheckResultCommand(client, args);
  }
  const retract = optionalString(args, "retract");
  if (retract !== undefined) {
    const retraction = await client.retractResult(retract, {
      actor,
      reason: stringArg(args, "reason"),
    });
    return {
      text: `Retracted result ${retraction.result_id}. ${actorText(retraction.actor)} retracted it at ${retraction.created_at}. The reason: ${retraction.reason}\n\nThe result stays readable, and it proves nothing from now on. Record a new result where the check still needs one.`,
      details: {
        result: retraction.result_id,
        reason: retraction.reason,
        created_at: retraction.created_at,
      },
    };
  }
  const issue = stringArg(args, "issue");
  // Each optional field is omitted rather than passed as `undefined`: the input's optional
  // properties are exact (`exactOptionalPropertyTypes`, which claude-envoy compiles this
  // file under), so `{ surface: undefined }` is not the same shape as `{}`.
  const optional = {
    ...defined("surface", optionalString(args, "surface")),
    ...defined("run", optionalString(args, "run")),
    ...defined("observed", optionalString(args, "observed")),
    ...defined("negative_control", optionalString(args, "negative_control")),
    ...defined("failed", optionalNumber(args, "failed")),
    ...defined("skipped", optionalNumber(args, "skipped")),
    ...defined("excluded", optionalNumber(args, "excluded")),
    ...defined("screenshots", optionalStringArray(args, "screenshots")),
  };
  const input = {
    actor,
    check: stringArg(args, "check"),
    role: stringArg(args, "role"),
    verdict: stringArg(args, "verdict") as "pass" | "fail",
    commit: stringArg(args, "commit"),
    ...optional,
  };
  if (context.input.dryRun === true) {
    const dry = await client.dryRunResult(issue, input);
    return {
      text: `Nothing was recorded: this is a dry run.\n\nPull request body line:\n${dry.line}`,
      details: { issue, check: input.check, verdict: input.verdict, line: dry.line },
    };
  }
  let recorded: CheckResultRecorded;
  try {
    recorded = await client.recordResult(issue, input);
  } catch (error) {
    // CHECK_CONTENDED is the one refusal of this route that asks for nothing but the same
    // call again: a document version reworded the check at both of the write's attempts, so
    // nothing was recorded and the next call resolves the check afresh. Every other refusal
    // it can give asks the caller to change something first, and reaches them as Dispatch
    // wrote it. Untouched, this one reaches them as prose with its code hidden, which reads
    // as a failure to work out rather than a write to repeat.
    if (dispatchAnswered(error, 409) && error.code === "CHECK_CONTENDED") {
      throw refusalWithCode(
        error,
        "the check moved twice while this result was being written, and nothing was recorded: run the same dispatch result command again"
      );
    }
    throw error;
  }
  // Dispatch records the role the session holds on the issue, never one the call names. The
  // recorder is named as `dispatch results` names it (recorderPhrase). `role_notice` stands as its
  // own paragraph: it says what became of a role the call named, and why a session's result was
  // stored with no role and what to do about it.
  const stored = recorded.result;
  const recorder = `as ${recorderPhrase(stored)}.`;
  const notice =
    recorded.role_notice === undefined || recorded.role_notice === ""
      ? ""
      : `\n\n${recorded.role_notice}`;
  return {
    text: `Recorded ${stored.verdict} for check ${stored.check_block_id} of ${stored.check_issue_key} at ${stored.commit_sha}, ${recorder}${notice}\n\nPull request body line:\n${recorded.line}`,
    details: {
      issue,
      result: stored.id,
      check: stored.check_block_id,
      verdict: stored.verdict,
      line: recorded.line,
    },
  };
}

/**
 * Whether the issue whose results read answered no check has a Verification document at all: its
 * queries say, where the issue read carries them, since a results read with no check is the same
 * for an empty verification query and for none.
 */
async function hasVerificationDocument(
  client: DispatchClient,
  issue: string,
  results: IssueCheckResults,
  cut?: AsOfRead
): Promise<boolean> {
  const { queries } = await client.getIssue(issue, cut);
  // A server of the release before answers the issue read with no `queries`. Its results read
  // names the Verification document itself, "" where the issue has none.
  // kept for one release: role-artifact-ids
  if (queries === undefined) return results.verification_artifact_id !== "";
  return queries.some(({ query }) => query === "verification");
}

/** `dispatch results`: each check of an issue's Verification document with every result recorded
 *  against it, and for an issue with no Verification query or role document, that it has none
 *  rather than an empty list; at a cut, the checks and results recorded by then; or, with
 *  `project`, the results CI jobs stored for checks of the spec files, of which Dispatch keeps no
 *  history, so `--as-of` with `project` is refused before any request (`resultsProblem`). `--at`
 *  is refused with a cut before this runs: beside `--as-of` before any request (`check.ts`), and
 *  under a token's cut right after whoami (`readAtCut`). */
export async function resultsCommand(
  context: ReadingContext<CommandContext>
): Promise<DispatchToolResult> {
  const { args, client, reading } = context;
  if (optionalString(args, "project") !== undefined) {
    return await specCheckResultsCommand(client, args);
  }
  const issue = stringArg(args, "issue");
  const at = optionalString(args, "at");
  const json = optionalBoolean(args, "json") === true;
  const results = await client.issueResults(issue, at, reading.cut);
  const checks = results.checks ?? [];
  const details = {
    issue,
    checks: checks.length,
    results: checks.reduce((total, check) => total + (check.results ?? []).length, 0),
  };
  if (json) return { text: printableJson(JSON.stringify(results, null, 2)), details };
  const brief = optionalBoolean(args, "brief") === true;
  const hasVerification =
    checks.length > 0 || (await hasVerificationDocument(client, issue, results, reading.cut));
  // A basis omits the issue's own repository. Resolve it only for the two answers that name
  // that repository, once per check owner, including a check inherited from an ancestor.
  const repositories: Record<string, string> = {};
  const owners = new Set(
    checks
      .filter(
        (check) =>
          check.pass_stands?.reason === "program_not_named" ||
          check.pass_stands?.reason === "no_deploy"
      )
      .map((check) => check.issue_key)
  );
  await Promise.all(
    [...owners].map(async (owner) => {
      const issue = await client.getIssue(owner);
      if (issue.resolved_repo != null) repositories[owner] = issue.resolved_repo;
    })
  );
  return {
    text: hasVerification
      ? formatCheckResults(results, { brief, repositories, asOf: reading.cut?.asOf, at })
      : formatNoVerificationDocument(results.issue),
    details,
  };
}
