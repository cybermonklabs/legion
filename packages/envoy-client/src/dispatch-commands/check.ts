import {
  dispatchToolSchema,
  dispatchToolSpecs,
  isBareCommentReply,
  isIdPrefix,
  PROJECT_KEY_PATTERN,
  PROJECT_KEY_RULE,
  withoutOwnerRule,
} from "@legion/contracts";
import { goTrimSpace } from "@legion/contracts/go-blank";
import { isHttpUrl } from "@legion/contracts/log-text";
import { canonicalRepo } from "@legion/contracts/repo";
import type { z } from "zod";
import { askWordingProblem } from "../dispatch-ask-input";
import { commandName } from "../dispatch-command";
import type { ActiveDispatchConfig } from "../dispatch-config";
import { defaultExec, resolveCwdRepo } from "../dispatch-cwd";
import { type Owner, type ParsedDispatchRef, parseDispatchRef } from "../dispatch-owner";
import { localPictures, parseAgentArtifactRef } from "../dispatch-picture-tools";
import { formatZodIssues } from "../tool-input-errors";
import { normalizeUUID } from "../uuid";
import { realZodSchemaApi } from "../zod-schema-api";
import { RESULTS_AT_AS_OF_PROBLEM } from "./as-of";
import {
  asObject,
  type CheckedCall,
  type DispatchCallCheckInput,
  type OwnerResolution,
  optionalBoolean,
  optionalNumber,
  optionalString,
  type ToolArguments,
  type WhoamiOriginsFn,
} from "./context";
import { conversationNodeProblems } from "./conversation-nodes";
import { dispatchRefFromUrl } from "./links";
import {
  answerAskIdProblem,
  askIdOf,
  askIdProblem,
  commentIdProblem,
  commentRefOf,
  innerRefProblem,
  itemRefProblem,
  messageArgumentId,
  messageArgumentProblem,
  messageIdOf,
  messageIdProblem,
  messageInReplyTo,
  refOwnerName,
  replyBlockProblem,
  replyToProblem,
} from "./refs";

const nativeIssueKeyPattern = /^[A-Z][A-Z0-9]{1,9}-[0-9]+$/;
const externalIssueRefPattern = /^([^/\s]+)\/([^/\s#]+)#([1-9][0-9]*)$/;
const bareIssueNumberPattern = /^[1-9][0-9]*$/;

const issueFreeTools: Readonly<Record<string, true>> = {
  dispatch_issue: true,
  dispatch_edit_ask: true,
  dispatch_resolve_ask: true,
  dispatch_answer: true,
  dispatch_resolve_comment: true,
  dispatch_reopen_comment: true,
  dispatch_accept_suggestion: true,
  dispatch_reject_suggestion: true,
  dispatch_edit_comment: true,
  dispatch_delete_comment: true,
  dispatch_edit_message: true,
  dispatch_delete_message: true,
  dispatch_follow: true,
  dispatch_unfollow: true,
  dispatch_search: true,
  dispatch_related: true,
  dispatch_next_issue: true,
  dispatch_delivery_rank: true,
  dispatch_config: true,
  dispatch_issues: true,
  dispatch_plans: true,
  dispatch_project: true,
  dispatch_projects: true,
  dispatch_priorities: true,
  dispatch_open_asks: true,
  dispatch_answers: true,
  dispatch_whoami: true,
  dispatch_limits: true,
  dispatch_api: true,
  dispatch_inbox: true,
  dispatch_deploy: true,
  dispatch_deploys: true,
  dispatch_merge_bot_shadow: true,
  dispatch_merge_bot_staging: true,
  dispatch_send_to_agent: true,
  dispatch_architecture_sync: true,
};

function canonicalExternalIssueRef(value: string): string {
  const match = goTrimSpace(value).match(externalIssueRefPattern);
  return match ? `${canonicalRepo(match[1] ?? "", match[2] ?? "")}#${match[3]}` : value;
}

const pictureSendingTools: Readonly<Record<string, true>> = {
  dispatch_ask: true,
  dispatch_edit_ask: true,
  dispatch_comment: true,
  dispatch_message: true,
};
const refGrammarProblem =
  "ref must be a valid dispatch:// reference such as dispatch://KEY-1, " +
  "dispatch://KEY-1/ask/<uuid>, dispatch://KEY-1/comment/<uuid>, " +
  "dispatch://KEY-1/message/<uuid>, dispatch://KEY-1/artifact/<slug>, " +
  "dispatch://PROJECT/artifact/<document-ref> (an artifact id, slug, or filename), " +
  "dispatch://KEY-1/spec#b-<block id>, dispatch://KEY-1/artifact/<slug>#b-<block id> or " +
  "dispatch://PROJECT/artifact/<slug>#b-<block id> (one block of a document, its id " +
  "percent-encoded, optionally pinned to a version of the document with @v<N> after it; for " +
  "dispatch read), dispatch://KEY-1/ask/<uuid>#b-<part id> or " +
  "dispatch://PROJECT/artifact/<slug>/ask/<uuid>#b-<part id> (one part of an ask: its question, " +
  "one of its options or its answer, optionally pinned to a revision of the ask's parts with " +
  "@v<N> after it; for dispatch read), dispatch://KEY-1/comment/<uuid>#b-<block id>, " +
  "dispatch://PROJECT/artifact/<slug>/comment/<uuid>#b-<block id> or " +
  "dispatch://KEY-1/message/<uuid>#b-<block id> (one block of a comment or message, a " +
  "comment's optionally pinned to a revision of the comment with @v<N> after it; for dispatch " +
  "read), or " +
  "dispatch://agent/<session id>/artifact/<slug> (a picture in a conversation on the Agents page, " +
  "for dispatch doc-read); a dashboard URL on this Dispatch server is accepted too";

const ownerRequiredProblem = "issue is required; supply issue or set LEGION_ISSUE";
const ownerStandInIssue = "OWNER-1";
function commentArgumentProblem(comment: string | undefined): string | undefined {
  if (comment === undefined) return undefined;
  if (!comment.startsWith("dispatch://")) {
    return normalizeUUID(comment) === undefined && !isIdPrefix(comment)
      ? commentIdProblem
      : undefined;
  }
  return parseDispatchRef(comment)?.kind === "comment"
    ? undefined
    : (itemRefProblem(comment) ?? commentIdProblem);
}

function argumentProblems(tool: string, args: ToolArguments): string[] {
  const problems: string[] = [];
  switch (tool) {
    case "dispatch_edit_ask":
    case "dispatch_resolve_ask":
    case "dispatch_answer":
    case "dispatch_follow":
    case "dispatch_unfollow": {
      const ask = optionalString(args, "ask");
      if (ask?.startsWith("dispatch://") && parseDispatchRef(ask)?.kind !== "ask") {
        problems.push(itemRefProblem(ask) ?? askIdProblem);
      } else if (
        tool === "dispatch_answer" &&
        ask !== undefined &&
        normalizeUUID(askIdOf(ask)) === undefined
      ) {
        problems.push(answerAskIdProblem);
      }
      const comment =
        tool === "dispatch_follow" || tool === "dispatch_unfollow"
          ? commentArgumentProblem(optionalString(args, "comment"))
          : undefined;
      if (comment !== undefined) problems.push(comment);
      break;
    }
    case "dispatch_followers":
    case "dispatch_resolve_comment":
    case "dispatch_reopen_comment":
    case "dispatch_accept_suggestion":
    case "dispatch_reject_suggestion":
    case "dispatch_edit_comment":
    case "dispatch_delete_comment": {
      const comment = commentArgumentProblem(optionalString(args, "comment"));
      if (comment !== undefined) problems.push(comment);
      break;
    }
    case "dispatch_edit_message":
    case "dispatch_delete_message": {
      const message = optionalString(args, "message");
      if (message !== undefined && messageArgumentId(message) === undefined) {
        problems.push(messageArgumentProblem("message"));
      }
      break;
    }
    case "dispatch_comment": {
      if (
        optionalString(args, "quote") !== undefined &&
        optionalString(args, "artifact") === undefined
      ) {
        problems.push("artifact is required when quote is supplied");
      }
      const replyTo = optionalString(args, "reply_to");
      const replyToAsk = optionalString(args, "reply_to_ask");
      if (replyTo !== undefined && replyToAsk !== undefined) {
        problems.push("reply_to and reply_to_ask cannot both be set");
      }
      for (const problem of [
        replyTo === undefined ? undefined : replyToProblem(replyTo),
        replyToAsk === undefined ? undefined : replyBlockProblem("reply_to_ask", "ask", replyToAsk),
      ]) {
        if (problem !== undefined) problems.push(problem);
      }
      break;
    }
    case "dispatch_message": {
      const inReplyTo = optionalString(args, "in_reply_to");
      if (inReplyTo !== undefined) {
        const problem =
          replyBlockProblem("in_reply_to", "message", inReplyTo) ??
          (messageInReplyTo(args) === undefined ? messageIdProblem : undefined);
        if (problem !== undefined) problems.push(problem);
      }
      break;
    }
    case "dispatch_read": {
      const message = optionalString(args, "message");
      if (message !== undefined && messageIdOf(message) === undefined) {
        problems.push(messageArgumentProblem("message"));
      }
      const comment = optionalString(args, "comment");
      if (comment !== undefined && normalizeUUID(comment) === undefined) {
        problems.push(
          "comment must be a full comment id (uuid): a direct conversation belongs to no issue a prefix could be resolved on. Pass a dispatch:// comment reference with --ref"
        );
      }
      const historyRef =
        optionalBoolean(args, "history") === true ? optionalString(args, "ref") : undefined;
      const historyKind = historyRef === undefined ? undefined : parseDispatchRef(historyRef)?.kind;
      if (historyRef !== undefined && historyKind !== "comment" && historyKind !== "message") {
        problems.push(
          "--history lists the bodies an edit of one comment or issue message replaced, so --ref must name one: dispatch://KEY/comment/<id> or dispatch://KEY/message/<id>"
        );
      }
      const events = optionalNumber(args, "events");
      const allEvents = optionalBoolean(args, "all_events") === true;
      if (events !== undefined && allEvents) {
        problems.push(
          "--events and --all-events both say how many events the read lists: name one, --events N for the last N or --all-events for every one"
        );
      }
      const count = events !== undefined ? "--events" : allEvents ? "--all-events" : undefined;
      const eventless = count === undefined ? undefined : readWithoutEvents(args);
      if (eventless !== undefined) {
        problems.push(
          `${count} lists an issue's events, which dispatch read prints only for an issue or its dispatch://KEY/log, not for ${eventless}: drop ${count}`
        );
      }
      break;
    }
    case "dispatch_doc_read": {
      if (
        optionalBoolean(args, "blocks") === true &&
        optionalNumber(args, "version") !== undefined
      ) {
        problems.push(
          "blocks lists the live document, the one dispatch doc-edit changes; name no version"
        );
      }
      break;
    }
    case "dispatch_results": {
      if (optionalString(args, "at") !== undefined && optionalString(args, "as_of") !== undefined) {
        problems.push(RESULTS_AT_AS_OF_PROBLEM);
      }
      break;
    }
    case "dispatch_issues": {
      if (optionalBoolean(args, "all") === true) {
        const paging = [
          ...(optionalNumber(args, "limit") === undefined ? [] : ["--limit"]),
          ...(optionalNumber(args, "offset") === undefined ? [] : ["--offset"]),
        ];
        if (paging.length > 0) {
          problems.push(
            `--all takes every matching issue in one unpaged read, so it cannot be combined with ${paging.join(" or ")}: name --all on its own, or page with --limit and --offset`
          );
        }
      }
      break;
    }
    case "dispatch_requirement":
      problems.push(...conversationNodeProblems(args, "requirement"));
      break;
    case "dispatch_check":
      problems.push(...conversationNodeProblems(args, "check"));
      break;
  }
  return problems;
}

function readWithoutEvents(args: ToolArguments): string | undefined {
  if (optionalString(args, "message") !== undefined) return "a message's conversation";
  if (optionalString(args, "comment") !== undefined) return "a comment's conversation";
  const ref = optionalString(args, "ref");
  switch (ref === undefined ? undefined : parseDispatchRef(ref)?.kind) {
    case "ask":
      return "an ask";
    case "comment":
      return "a comment";
    case "message":
      return "a message's conversation";
    case "children":
      return "the issue's children";
    case "comments":
      return "the issue's comments";
    case "log":
      return undefined;
  }
  if (
    optionalString(args, "artifact") !== undefined ||
    optionalString(args, "project") !== undefined
  ) {
    return "a document summary";
  }
  return undefined;
}
export function replyOwnerProblem(
  args: ToolArguments,
  owner: Owner,
  sameDocument = true
): string | undefined {
  const replyTo = optionalString(args, "reply_to");
  const named = replyTo === undefined ? undefined : commentRefOf(replyTo);
  if (named === undefined) return undefined;
  const agrees =
    owner.kind === "project"
      ? named.owner.kind === "project" && named.owner.project === owner.project && sameDocument
      : named.owner.kind === "issue" &&
        (named.owner.issue === owner.issue || !nativeIssueKeyPattern.test(owner.issue));
  if (agrees) return undefined;
  const selectors = ["issue", "project", "artifact", "ref"].flatMap((field) => {
    const value = optionalString(args, field);
    return value === undefined ? [] : [`${field} ${value}`];
  });
  return `${selectors.join(", ")} and reply_to ${replyTo} name two owners; --reply-to ${replyTo} alone writes on ${refOwnerName(named)}`;
}

export function ownerConflictProblems(
  tool: string,
  args: ToolArguments,
  parsedRef: ParsedDispatchRef | null,
  refText: string | undefined
): string[] {
  const problems: string[] = [];
  const command = `dispatch ${commandName(tool)}`;
  const issue = optionalString(args, "issue");
  const project = optionalString(args, "project");
  const artifact = optionalString(args, "artifact");
  const version = optionalNumber(args, "version");
  const ref =
    tool === "dispatch_ask" && (issue !== undefined || project !== undefined) ? null : parsedRef;
  const refDocument =
    ref === null
      ? undefined
      : ref.owner.kind === "project"
        ? (ref.artifact ?? ref.id)
        : ref.kind === "spec" ||
            ref.kind === "artifact" ||
            (ref.kind === "block" && ref.item === undefined)
          ? ref.id
          : undefined;
  for (const field of ["under", "responds_to"] as const) {
    const place = optionalString(args, field);
    const placeOwner = place === undefined ? undefined : parseDispatchRef(place)?.owner;
    if (placeOwner?.kind !== "issue") continue;
    const named =
      issue !== undefined
        ? nativeIssueKeyPattern.test(issue) && issue !== placeOwner.issue
          ? `issue ${issue}`
          : undefined
        : ref?.owner.kind === "issue" && ref.owner.issue !== placeOwner.issue
          ? `ref ${refText}`
          : undefined;
    if (named !== undefined) {
      const flag = `--${field.replace("_", "-")}`;
      problems.push(
        `${named} and ${field} ${place} name two issues; ${flag} ${place} alone writes on ${placeOwner.issue}`
      );
    }
  }
  if (ref !== null && refText !== undefined) {
    const refOwner = refOwnerName(ref);
    if (
      issue !== undefined &&
      (ref.owner.kind !== "issue" ||
        (nativeIssueKeyPattern.test(issue) && issue !== ref.owner.issue))
    ) {
      problems.push(
        `issue ${issue} and ref ${refText} name two owners; --ref ${refText} alone acts on ${refOwner}, and --issue ${issue} alone acts on ${issue}`
      );
    }
    if (project !== undefined && ref.owner.kind === "issue") {
      problems.push(
        `project ${project} and ref ${refText} name two owners; --ref ${refText} alone acts on ${refOwner}, and --project ${project}${artifact === undefined ? "" : ` --artifact ${artifact}`} alone acts on that project document`
      );
    }
    if (
      tool !== "dispatch_ask" &&
      project === undefined &&
      artifact !== undefined &&
      refDocument !== undefined &&
      artifact !== refDocument
    ) {
      const owner =
        ref.owner.kind === "issue"
          ? `--issue ${ref.owner.issue}`
          : `--project ${ref.owner.project}`;
      problems.push(
        `artifact ${artifact} and ref ${refText} name two documents; --ref ${refText} alone names ${refDocument}, and ${owner} --artifact ${artifact} names ${artifact}`
      );
    }
    if (
      tool === "dispatch_read" &&
      project === undefined &&
      artifact !== undefined &&
      ref.owner.kind === "issue" &&
      ref.kind !== "issue" &&
      refDocument === undefined
    ) {
      problems.push(
        `ref ${refText} names no document, so dispatch read would read it and drop artifact ${artifact}: drop --artifact to read the ref, or read the document with --issue ${ref.owner.issue} --artifact ${artifact}`
      );
    }
    if (version !== undefined && ref.version !== undefined && version !== ref.version) {
      problems.push(
        `version ${version} and ref ${refText} name two versions; name the version once`
      );
    }
    if (
      ref.version !== undefined &&
      (tool === "dispatch_comment" || tool === "dispatch_suggest" || tool === "dispatch_doc_edit")
    ) {
      problems.push(
        `${command} acts on the live document, so the version ref ${refText} names would be dropped: drop its @v${ref.version}`
      );
    }
    if (ref.version !== undefined && tool === "dispatch_read") {
      problems.push(
        `dispatch read prints the live document's summary, so the version ref ${refText} names would be dropped: read that version with dispatch doc-read --ref ${refText}`
      );
    }
  }
  const owned = ref ?? commentRefOf(optionalString(args, "reply_to") ?? "");
  const projectOwned = project !== undefined || owned?.owner.kind === "project";
  if (tool === "dispatch_comment" && !projectOwned && optionalString(args, "quote") === undefined) {
    const document = artifact ?? (ref?.kind === "block" ? undefined : refDocument);
    if (document !== undefined) {
      problems.push(
        `${command} posts on the issue unless quote anchors it in a document, so document ${document} would be dropped: add --quote to comment on a passage of it, or name only the issue`
      );
    }
  }
  if (tool === "dispatch_ask") {
    const anchor = asObject(args.anchor);
    const anchorArtifact = anchor === null ? undefined : optionalString(anchor, "artifact");
    if (!projectOwned && artifact !== undefined && anchor === null) {
      problems.push(
        `${command} opens the ask on the issue unless anchor quotes a document, so artifact ${artifact} would be dropped: add --anchor-json '${JSON.stringify({ artifact, quote: "<exact text>" })}' to ask about a passage of it, or drop --artifact`
      );
    }
    if (artifact !== undefined && anchorArtifact !== undefined && anchorArtifact !== artifact) {
      problems.push(
        `artifact ${artifact} and anchor.artifact ${anchorArtifact} name two documents; name the document once`
      );
    }
  }
  return problems;
}

const toolSchemas = new Map<string, z.ZodType>();

function toolSchema(tool: string): z.ZodType {
  const cached = toolSchemas.get(tool);
  if (cached !== undefined) return cached;
  const spec = dispatchToolSpecs.find((candidate) => candidate.name === tool);
  if (!spec) throw new Error(`Unknown Dispatch tool: ${tool}`);
  const schema = dispatchToolSchema(spec, realZodSchemaApi, { strict: true });
  toolSchemas.set(tool, schema);
  return schema;
}

function dispatchRefAtFirst(refArgument: string, bases: readonly unknown[]): string | undefined {
  for (const base of bases) {
    if (typeof base !== "string") continue;
    const resolved = dispatchRefFromUrl(refArgument, base);
    if (resolved !== undefined) return resolved;
  }
  return undefined;
}

async function resolveDashboardRef(
  refArgument: string,
  dashboardUrls: readonly string[],
  whoami: WhoamiOriginsFn | undefined
): Promise<string> {
  const configured = dispatchRefAtFirst(refArgument, dashboardUrls);
  if (configured !== undefined) return configured;
  if (whoami === undefined || !isHttpUrl(refArgument)) return refArgument;
  let origins: unknown;
  try {
    origins = (await whoami()).origins;
  } catch {
    return refArgument;
  }
  if (!Array.isArray(origins)) return refArgument;
  return dispatchRefAtFirst(refArgument, origins) ?? refArgument;
}

export type OwnerContext = Pick<
  DispatchCallCheckInput,
  "cwd" | "env" | "exec" | "serverUrls" | "whoami"
>;

export async function resolveOwnerArguments(
  tool: string,
  input: ToolArguments,
  context: OwnerContext,
  problems: string[]
): Promise<OwnerResolution> {
  if (issueFreeTools[tool] === true && tool !== "dispatch_edit_ask") {
    return { args: input, ref: null, owner: null };
  }
  const refArgument = input.ref;
  let ref: ParsedDispatchRef | null = null;
  let args = input;
  if (typeof refArgument === "string") {
    const refText = await resolveDashboardRef(refArgument, context.serverUrls, context.whoami);
    if (refText !== refArgument) args = { ...input, ref: refText };
    const agentArtifact = parseAgentArtifactRef(refText);
    if (agentArtifact !== null) {
      if (tool !== "dispatch_doc_read") {
        problems.push(
          `ref ${refText} names a picture in a conversation on the Agents page; only dispatch doc-read reads one`
        );
      }
      if (args.issue !== undefined || args.project !== undefined || args.artifact !== undefined) {
        problems.push(
          "a dispatch://agent/... ref names its upload alone: name no issue, project, or artifact with it"
        );
      }
      return { args, ref: null, owner: null, agentArtifact };
    }
    ref = parseDispatchRef(refText);
    if (ref === null) {
      problems.push(
        itemRefProblem(refText) ??
          ((tool === "dispatch_ask" || tool === "dispatch_edit_ask") &&
          !refText.startsWith("dispatch://")
            ? "ref must be a dispatch:// reference"
            : refGrammarProblem)
      );
    } else {
      const inner = innerRefProblem(tool, ref, refText);
      if (inner !== undefined) problems.push(inner);
    }
  }
  if (tool === "dispatch_edit_ask") return { args, ref: null, owner: null };
  const issueArgument = args.issue;
  const projectArgument = args.project;
  const artifactArgument = args.artifact;
  const versionFromRef =
    tool === "dispatch_doc_read" && args.version === undefined ? ref?.version : undefined;
  const refVersion = versionFromRef === undefined ? {} : { version: versionFromRef };
  const ownerRef =
    tool === "dispatch_ask" && (issueArgument !== undefined || projectArgument !== undefined)
      ? null
      : ref;

  if (issueArgument !== undefined && projectArgument !== undefined) {
    problems.push("exactly one of issue and project is required");
  }
  if (typeof projectArgument === "string") {
    if (!PROJECT_KEY_PATTERN.test(projectArgument)) {
      problems.push(`project is not a project key: ${PROJECT_KEY_RULE}`);
    }
    const refDocument =
      ownerRef?.owner.kind === "project" ? (ownerRef.artifact ?? ownerRef.id) : undefined;
    if (
      ownerRef?.owner.kind === "project" &&
      (ownerRef.owner.project !== projectArgument ||
        (artifactArgument !== undefined && artifactArgument !== refDocument))
    ) {
      problems.push("project and ref must name the same document");
    }
    return {
      args: {
        ...args,
        ...(artifactArgument === undefined && refDocument !== undefined
          ? { artifact: refDocument }
          : {}),
        ...refVersion,
      },
      ref,
      owner: { kind: "project", project: projectArgument },
    };
  }
  if (ownerRef?.owner.kind === "project") {
    return {
      args: {
        ...args,
        project: ownerRef.owner.project,
        ...(artifactArgument === undefined ? { artifact: ownerRef.artifact ?? ownerRef.id } : {}),
        ...refVersion,
      },
      ref,
      owner: ownerRef.owner,
    };
  }
  if (issueArgument !== undefined || ownerRef !== null) {
    const issue =
      typeof issueArgument === "string"
        ? canonicalExternalIssueRef(issueArgument)
        : ref?.owner.kind === "issue"
          ? ref.owner.issue
          : undefined;
    return {
      args: {
        ...args,
        ...(issue === undefined ? {} : { issue }),
        ...(artifactArgument === undefined &&
        tool !== "dispatch_ask" &&
        (ref?.kind === "spec" || ref?.kind === "artifact")
          ? { artifact: ref.id }
          : {}),
        ...refVersion,
      },
      ref,
      owner: issue === undefined ? null : { kind: "issue", issue },
    };
  }
  if (typeof args.ref === "string") return { args, ref, owner: null };
  const replyTarget = args.in_reply_to;
  if (
    tool === "dispatch_message" &&
    typeof replyTarget === "string" &&
    !replyTarget.startsWith("dispatch://")
  ) {
    return { args, ref, owner: null };
  }
  if (
    tool === "dispatch_read" &&
    (typeof args.message === "string" || typeof args["comment"] === "string")
  ) {
    return { args, ref, owner: null };
  }
  const { reply_to: replyTo } = args;
  if (
    tool === "dispatch_comment" &&
    (typeof args["session"] === "string" ||
      (isBareCommentReply(args) && normalizeUUID(replyTo as string) !== undefined))
  ) {
    return { args, ref, owner: null };
  }
  const replyRef =
    tool === "dispatch_comment" && typeof replyTo === "string" ? commentRefOf(replyTo) : undefined;
  if (replyRef?.owner.kind === "issue") {
    return { args: { ...args, issue: replyRef.owner.issue }, ref, owner: replyRef.owner };
  }
  if (replyRef?.owner.kind === "project") {
    const { project } = replyRef.owner;
    return {
      args: { ...args, project, artifact: args.artifact ?? replyRef.artifact },
      ref,
      owner: replyRef.owner,
    };
  }
  if (tool === "dispatch_followers" && typeof args["comment"] === "string") {
    return { args, ref, owner: null };
  }
  const { retract } = args;
  if (tool === "dispatch_result" && typeof retract === "string") {
    return { args, ref, owner: null };
  }
  if (tool === "dispatch_spec_form" && typeof args["root"] === "string") {
    return { args, ref, owner: null };
  }
  const placeField =
    tool !== "dispatch_ask" && tool !== "dispatch_comment"
      ? undefined
      : typeof args["under"] === "string"
        ? "under"
        : typeof args["responds_to"] === "string"
          ? "responds_to"
          : undefined;
  const place = placeField === undefined ? undefined : (args[placeField] as string);
  const placeOwner = place === undefined ? undefined : parseDispatchRef(place)?.owner;
  if (placeOwner?.kind === "issue") {
    return { args: { ...args, issue: placeOwner.issue }, ref, owner: placeOwner };
  }
  const legionIssue = (context.env ?? process.env).LEGION_ISSUE;
  if (!legionIssue) {
    problems.push(
      place !== undefined
        ? `${placeField} ${JSON.stringify(place)} names no issue, so ${ownerRequiredProblem}`
        : tool === "dispatch_comment" &&
            typeof replyTo === "string" &&
            normalizeUUID(replyTo) === undefined
          ? `${ownerRequiredProblem}, or give reply_to a whole comment id or a comment reference, which needs neither`
          : ownerRequiredProblem
    );
    return { args, ref, owner: null, ownerMissing: true };
  }
  if (nativeIssueKeyPattern.test(legionIssue) || externalIssueRefPattern.test(legionIssue)) {
    const issue = canonicalExternalIssueRef(legionIssue);
    return { args: { ...args, issue }, ref, owner: { kind: "issue", issue } };
  }
  if (!bareIssueNumberPattern.test(legionIssue)) {
    problems.push(
      "LEGION_ISSUE must be a native issue key (e.g. LEGION-3), an external owner/repo#n reference, or a bare positive issue number"
    );
    return { args, ref, owner: null, ownerMissing: true };
  }
  const repo = await resolveCwdRepo(context.cwd, context.exec ?? defaultExec);
  if (!repo) {
    problems.push("issue is required; LEGION_ISSUE needs a GitHub repository in cwd");
    return { args, ref, owner: null, ownerMissing: true };
  }
  const issue = `${repo}#${legionIssue}`;
  return { args: { ...args, issue }, ref, owner: { kind: "issue", issue } };
}
function withoutMissingOwner(issue: z.core.$ZodIssue): z.core.$ZodIssue | undefined {
  if (
    issue.code === "invalid_type" &&
    issue.path.length === 1 &&
    issue.path[0] === "issue" &&
    issue.input === undefined
  ) {
    return undefined;
  }
  if (issue.code !== "custom" || issue.path.length !== 0) return issue;
  const message = withoutOwnerRule(issue.message);
  return message === undefined
    ? undefined
    : message === issue.message
      ? issue
      : { ...issue, message };
}
export function dispatchServerUrls(
  config: Pick<ActiveDispatchConfig, "url" | "publicUrl">
): readonly string[] {
  return config.publicUrl === undefined ? [config.url] : [config.url, config.publicUrl];
}

export async function checkDispatchCall(input: DispatchCallCheckInput): Promise<CheckedCall> {
  const { tool, args, cwd } = input;
  const problems: string[] = [];
  const owner = await resolveOwnerArguments(tool, args, input, problems);
  const conflicts =
    issueFreeTools[tool] === true
      ? []
      : ownerConflictProblems(tool, args, owner.ref, optionalString(owner.args, "ref"));
  const replyOwner =
    tool === "dispatch_comment" && owner.owner !== null
      ? replyOwnerProblem(args, owner.owner)
      : undefined;
  if (replyOwner !== undefined) conflicts.push(replyOwner);
  problems.push(...conflicts);
  const ownerAlreadySaid =
    issueFreeTools[tool] !== true && (owner.owner === null || conflicts.length > 0);
  const schema = toolSchema(tool);
  const standIn = owner.ownerMissing === true;
  const parsed = schema.safeParse(
    standIn ? { ...owner.args, issue: ownerStandInIssue } : owner.args,
    { reportInput: true }
  );
  if (!parsed.success) {
    const issues = standIn
      ? parsed.error.issues
      : ownerAlreadySaid
        ? parsed.error.issues.flatMap((issue) => withoutMissingOwner(issue) ?? [])
        : parsed.error.issues;
    problems.push(...formatZodIssues(issues, schema, tool));
  }
  problems.push(...argumentProblems(tool, owner.args));
  const pictures =
    pictureSendingTools[tool] === true ? await localPictures(owner.args.images, cwd, problems) : [];
  const checkedArgs = parsed.success && !standIn ? (parsed.data as ToolArguments) : owner.args;
  // Before any picture is uploaded, the authored question and options must fit an event, since
  // Dispatch only adds to them. Whether a picture adds a line depends on whether the question
  // already shows the address its upload gets, which the create or edit's dry run works out.
  if (
    (tool === "dispatch_ask" || tool === "dispatch_edit_ask") &&
    typeof checkedArgs["question"] === "string" &&
    pictures.length > 0
  ) {
    const problem = askWordingProblem(checkedArgs["question"], checkedArgs.options);
    if (problem !== undefined) problems.push(problem);
  }
  return {
    problems,
    owner,
    args: checkedArgs,
    pictures,
  };
}
