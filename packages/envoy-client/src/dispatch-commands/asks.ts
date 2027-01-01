import type {
  AskRead,
  AskUrgency,
  AskWithTrees,
  CreateAskInput,
  EditAskInput,
  OpenAsk,
  Suggestions,
} from "@legion/contracts";
import { ASK_URGENCIES, isIdPrefix } from "@legion/contracts";
import { textHead } from "../ask-answer";
import { commandLine } from "../dispatch-command";
import { type AsOfRead, type DispatchClient, DispatchServiceError } from "../dispatch-http";
import { issueTopic, type Owner, parseDispatchRef } from "../dispatch-owner";
import { DECISION_SUPPORT_LINE, declinedAskLines, relatedCheckLines } from "../related-check";
import { askStateLines } from "../search-answer";
import { ToolInputError } from "../tool-input-errors";
import {
  handBackApprovalCommand,
  legionRunsPostedIssue,
  movedApprovalClauses,
  movedApprovalDocuments,
  otherAdviceLines,
  renderAdvice,
} from "./advice";
import { leftOutWords } from "./as-of";
import { askQuestionWithRef } from "./check";
import {
  asObject,
  type CommandContext,
  type DispatchToolResult,
  optionalBoolean,
  optionalNumber,
  optionalString,
  type ReadingContext,
  type ResolvedArtifact,
  type SessionContext,
  stringArg,
  type ToolArguments,
} from "./context";
import { anchor, resolveArtifact } from "./document-targets";
import { comparedByMeaning } from "./meaning-check";
import { refuseUnplacedAsk } from "./older-server";
import { askId, normalizeUUID, refuseItemOffRef, resolveIdPrefix } from "./refs";
import { formatOpenAsksSummary, waitsOnPerson } from "./render-item";
import {
  askOwnerDetails,
  documentTopic,
  followedAskDetails,
  followsAsk,
  withWriteRecipients,
} from "./results";
import { deleteCountOf } from "./text-asks";

function askUrgency(args: ToolArguments): AskUrgency | undefined {
  const value = args.urgency;
  return ASK_URGENCIES.find((urgency) => urgency === value);
}
const askHintLimit = 8;

function openAskChoices(
  asks: readonly Pick<AskWithTrees, "id" | "question">[],
  owner: string
): string {
  if (asks.length === 0) return `${owner} holds no open ask.`;
  const hints = asks.slice(0, askHintLimit).map((ask) => {
    const question: string | undefined = ask.question;
    return `${ask.id.slice(0, 8)}… ${question === undefined ? leftOutWords(undefined) : textHead(question)}`;
  });
  return `The open asks of ${owner} are: ${hints.join(", ")}.`;
}

function askIDInputProblem(
  asks: readonly Pick<AskWithTrees, "id" | "question">[],
  owner: string
): string {
  return `ask ids are uuids. Write the whole id, or at least its first 8 characters. ${openAskChoices(asks, owner)}`;
}

export async function movedApprovalLine(
  client: DispatchClient,
  askID: string
): Promise<string | undefined> {
  const ask = (await client.getAsk(askID).catch(() => undefined))?.ask;
  const approval = ask?.approval;
  if (ask?.kind !== "approval" || approval === undefined) return undefined;
  const listed = approval.documents ?? [];
  const documents =
    listed.length > 0
      ? listed
      : [
          {
            name: approval.name,
            requested_version: approval.requested_version,
            version: approval.version,
          },
        ];
  const moved = movedApprovalDocuments(documents);
  if (moved.length === 0) return undefined;
  const firstMoved = moved[0];
  if (firstMoved === undefined) return undefined;
  const command = handBackApprovalCommand({
    owner:
      ask.issue_key === null
        ? { kind: "project", key: ask.approval_artifact?.project ?? "<project>" }
        : { kind: "issue", key: ask.issue_key },
    artifactID: approval.artifact_id,
    primary: ask.approval_artifact?.primary === true,
    verification: documents.length > 1 && ask.approval_artifact?.primary === true,
    summaryVersion: firstMoved.requested_version,
  });
  return (
    "The reply did not hand the ask to the human: it is an open approval request, and " +
    `${movedApprovalClauses(moved)}. No reply hands a moved approval request back. Once the ` +
    `human has agreed to every point in it, run: ${command}`
  );
}

async function replyToAskCandidates(
  client: DispatchClient,
  owner: Owner,
  resolved: ResolvedArtifact | undefined
): Promise<{
  readonly asks: readonly Pick<AskWithTrees, "id" | "question">[];
  readonly owner: string;
}> {
  if (owner.kind === "issue") {
    const issue = resolved?.issue ?? (await client.getIssue(owner.issue));
    return { asks: issue.open_asks ?? [], owner: "this issue" };
  }
  if (resolved === undefined) throw new Error("project document is missing its resolved artifact");
  return {
    asks: await client.getArtifactAsks(resolved.artifact.id, "open"),
    owner: "this document",
  };
}

export async function resolveReplyToAsk(
  tool: string,
  client: DispatchClient,
  target: Owner,
  resolved: ResolvedArtifact | undefined,
  id: string
): Promise<string> {
  const whole = normalizeUUID(id);
  if (whole !== undefined) return whole;
  const { asks, owner } = await replyToAskCandidates(client, target, resolved);
  if (!isIdPrefix(id)) {
    throw new ToolInputError(tool, [askIDInputProblem(asks, owner)], { aboutAFlag: false });
  }
  return resolveIdPrefix(tool, "ask", id, owner, async () => asks, {
    refusal: (found, all) =>
      found.length === 0
        ? `reply_to_ask ${id} names no open ask of ${owner}. ${openAskChoices(all, owner)}`
        : `reply_to_ask ${id} names ${found.length} open asks of ${owner}. Write more of the id. ${openAskChoices(all, owner)}`,
  });
}
const askIdShapeProblem = "ask ids are uuids (a prefix of at least 8 hex characters works)";

export async function readAskRef(
  tool: string,
  id: string,
  ownerName: string,
  client: DispatchClient,
  list: () => Promise<readonly Pick<AskWithTrees, "id" | "block_id">[]>,
  read: AsOfRead = {}
): Promise<AskRead> {
  const fullID = normalizeUUID(id);
  if (fullID !== undefined) {
    try {
      return await client.getAsk(fullID, read);
    } catch (error) {
      if (!(error instanceof DispatchServiceError) || error.status !== 404) throw error;
      const blocks = (await list()).filter((ask) => ask.block_id?.toLowerCase() === fullID);
      if (blocks.length !== 1 || blocks[0] === undefined) throw error;
      return client.getAsk(blocks[0].id, read);
    }
  }
  const asks = await list();
  let matches = asks.filter((ask) => ask.block_id === id);
  if (matches.length === 0) {
    if (!isIdPrefix(id)) {
      throw new ToolInputError(tool, [
        `ask id ${id} must be a full uuid, a prefix of at least 8 hex characters, or the id of an :::ask block on ${ownerName}`,
      ]);
    }
    const prefix = id.toLowerCase();
    matches = asks.filter(
      (ask) =>
        ask.id.toLowerCase().startsWith(prefix) ||
        (ask.block_id?.toLowerCase().startsWith(prefix) ?? false)
    );
  }
  if (matches.length === 1 && matches[0] !== undefined) {
    return client.getAsk(matches[0].id, read);
  }
  throw new ToolInputError(tool, [
    matches.length === 0
      ? `ask id ${id} matches none of the asks on ${ownerName}; use the full id`
      : `ask id ${id} matches ${matches.length} asks on ${ownerName}; use the full id`,
  ]);
}

async function sessionOpenAsks(
  client: DispatchClient,
  sessionId: string | undefined
): Promise<readonly Pick<OpenAsk, "id" | "question">[]> {
  if (!sessionId) throw new Error("host session id is required to read this session's open asks");
  return (await client.openAsks(sessionId)).asks ?? [];
}

function openAskHints(asks: readonly Pick<OpenAsk, "id" | "question">[]): string {
  if (asks.length === 0) return "you have no open asks";
  const hints = asks
    .slice(0, askHintLimit)
    .map((ask) => `${ask.id.slice(0, 8)} — ${textHead(ask.question)}`);
  return `your open asks: ${hints.join("; ")}`;
}

export async function refuseAskOffRef(
  tool: string,
  client: DispatchClient,
  reference: string,
  ask: AskWithTrees
): Promise<void> {
  const ref = reference.startsWith("dispatch://") ? parseDispatchRef(reference) : null;
  if (ref === null) return;
  await refuseItemOffRef(tool, "ask", ref, reference, ask, async () => {
    const document = await resolveArtifact(client, ref.owner, ref.artifact, {
      canonical: true,
      retired: ref.owner.kind === "project",
    });
    return document.artifact.id;
  });
}

async function resolveAskArgument(
  tool: string,
  args: ToolArguments,
  client: DispatchClient,
  sessionId: string | undefined
): Promise<{ readonly id: string; readonly read?: AskRead }> {
  const id = askId(args);
  if (normalizeUUID(id) === undefined && !isIdPrefix(id)) {
    const asks = await sessionOpenAsks(client, sessionId).catch(() => undefined);
    throw new ToolInputError(tool, [
      asks === undefined ? askIdShapeProblem : `${askIdShapeProblem}; ${openAskHints(asks)}`,
    ]);
  }
  const resolved = await resolveIdPrefix(tool, "ask", id, "this session", () =>
    sessionOpenAsks(client, sessionId)
  );
  const reference = stringArg(args, "ask");
  if (!reference.startsWith("dispatch://")) return { id: resolved };
  const read = await client.getAsk(resolved);
  await refuseAskOffRef(tool, client, reference, read.ask);
  return { id: resolved, read };
}

export async function openAsksCommand(
  context: ReadingContext<SessionContext>
): Promise<DispatchToolResult> {
  const {
    hostSession: sessionId,
    linkBase,
    ownerArguments,
    newClient: dispatchClient,
    reading,
  } = context;
  const client = dispatchClient();
  const project = optionalString(ownerArguments.args, "project");
  const asOf = reading.cut?.asOf;
  if (project !== undefined) {
    const response = await client.openAsksForProject(project, reading.cut);
    return {
      text: formatOpenAsksSummary(response, linkBase, { project, asOf }),
      details: { ...response },
    };
  }
  if (!sessionId) throw new Error("host session id is required for dispatch open-asks");
  const response = await client.openAsks(sessionId, undefined, reading.cut);
  return {
    text: formatOpenAsksSummary(response, linkBase, { asOf }),
    details: { ...response },
  };
}

// The ask is already written here, so a check result this client cannot read returns no answers
// instead of failing the command; relatedCheckLines reports that result itself.
async function previousAnswers(
  client: DispatchClient,
  suggestions: Suggestions | null | undefined
): Promise<Map<string, string[]>> {
  try {
    const answered = [
      ...(suggestions?.related ?? []),
      ...(suggestions?.other_projects ?? []),
    ].filter((item) => item.kind === "ask" && item.ask?.state === "answered");
    const reads = await Promise.allSettled(
      answered.map(async (item) => {
        const { id, state, answer } = (await client.getAsk(item.id)).ask;
        return state === "answered" && answer !== null
          ? [[id, askStateLines({ state, answer })] as const]
          : [];
      })
    );
    return new Map(reads.flatMap((read) => (read.status === "fulfilled" ? read.value : [])));
  } catch {
    return new Map();
  }
}

export async function askCommand(context: CommandContext): Promise<DispatchToolResult> {
  const {
    args,
    client,
    actor,
    input,
    linkBase,
    documentOwner,
    resolveDocument,
    hasDocumentSelector,
    writePictures,
    issue,
  } = context;
  const anchorArgs = asObject(args.anchor);
  const owner = documentOwner();
  const artifactReference =
    optionalString(args, "artifact") ??
    (anchorArgs === null ? undefined : optionalString(anchorArgs, "artifact"));
  const resolved =
    hasDocumentSelector || owner.kind === "project"
      ? await resolveDocument(owner, artifactReference)
      : undefined;
  if (anchorArgs !== null && resolved === undefined) {
    throw new ToolInputError(input.tool, [
      "An ask anchor needs a document: supply anchor.artifact or a document link without a separate --issue citation.",
    ]);
  }
  const options = args.options;
  const multiple = optionalBoolean(args, "multiple");
  const urgency = askUrgency(args);
  const mark = anchorArgs === null ? undefined : optionalString(anchorArgs, "mark_id");
  const anchored =
    anchorArgs === null || resolved === undefined
      ? undefined
      : mark === undefined
        ? anchor(resolved.artifact, anchorArgs)
        : { artifact: resolved.artifact.id, mark_id: mark };
  if (owner.kind === "issue" && resolved !== undefined && anchored === undefined) {
    const anchoredCommand = commandLine(input.tool, {
      ...args,
      anchor: { artifact: resolved.artifact.id, quote: "<exact passage>" },
    });
    const citationCommand = commandLine(input.tool, {
      ...args,
      issue: owner.issue,
      artifact: undefined,
      anchor: undefined,
    });
    throw new ToolInputError(input.tool, [
      `An ask on issue document ${resolved.artifact.name} (${resolved.artifact.id}) needs a quoted passage or an existing ask mark. Use ${anchoredCommand}, replacing <exact passage> with the quote. For an issue ask that only cites the link, use an explicit --issue without a document target: ${citationCommand}.`,
    ]);
  }
  if (anchorArgs !== null && anchored === undefined) {
    throw new ToolInputError(input.tool, [
      "An explicit ask anchor needs an exact quote or an existing ask mark.",
    ]);
  }
  const under = optionalString(args, "under");
  const after = optionalString(args, "after");
  const respondsTo = optionalString(args, "responds_to");
  const question = await writePictures(owner, askQuestionWithRef(args));
  const askInput = {
    question,
    ...(Array.isArray(options)
      ? { options: options as NonNullable<CreateAskInput["options"]> }
      : {}),
    ...(multiple === undefined ? {} : { multiple }),
    ...(urgency === undefined ? {} : { urgency }),
    ...(anchored === undefined ? {} : { anchor: anchored }),
    ...(under === undefined ? {} : { under }),
    ...(after === undefined ? {} : { after }),
    ...(respondsTo === undefined ? {} : { responds_to: respondsTo }),
    actor,
  };
  const ask =
    resolved?.owner.kind === "project"
      ? await client.artifactAsk(resolved.artifact.id, askInput)
      : await client.ask(issue(), askInput);
  refuseUnplacedAsk(ask, under, respondsTo);
  const askOwner =
    ask.issue_key !== null
      ? issueTopic(ask.issue_key)
      : resolved === undefined
        ? issueTopic(issue())
        : documentTopic(resolved.artifact);
  const asked = waitsOnPerson(ask);
  const askedLine = `Asked ${ask.id} on ${askOwner.label}${ask.under === undefined ? "" : ` under ${ask.under}`} (urgency ${ask.urgency})${asked === undefined ? "" : `, waiting on ${asked}`}: ${ask.question}`;
  const project = resolved?.artifact.project ?? (ask.issue_key ?? "").replace(/-[0-9]+$/, "");
  const advice = await comparedByMeaning(
    context,
    {
      line: askedLine,
      project,
      issue: ask.issue_key,
      document: resolved?.artifact.id,
      checked: { text: ask.question },
    },
    ask.advice
  );
  const checkLines = relatedCheckLines(advice?.suggestions, {
    project,
    text: stringArg(args, "question"),
    linkBase,
    answers: await previousAnswers(client, advice?.suggestions),
  });
  const declinedLines =
    ask.issue_key === null ? [] : declinedAskLines(ask.advice, ask.issue_key, linkBase);
  const adviceLines = await otherAdviceLines(async () =>
    renderAdvice(input.tool, askOwner.label, ask.advice, {
      legionRunsIssue: await legionRunsPostedIssue(client, input.tool, ask.issue_key, ask.advice),
    })
  );
  return withWriteRecipients(
    {
      text: [
        askedLine,
        ...checkLines,
        DECISION_SUPPORT_LINE,
        ...declinedLines,
        await followsAsk(askOwner, input.subscriptions),
        ...adviceLines,
      ].join("\n"),
      details: {
        ...(await followedAskDetails(client, ask, resolved?.artifact)),
        ...(ask.under === undefined ? {} : { under: ask.under }),
        ...(advice === undefined ? {} : { advice }),
      },
    },
    ask
  );
}

export async function editAskCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, input, hostSession } = context;
  const question = optionalString(args, "question");
  const options = args.options;
  const multiple = optionalBoolean(args, "multiple");
  const urgency = askUrgency(args);
  const given = optionalNumber(args, "delete_count");
  const { id, read } = await resolveAskArgument(input.tool, args, client, hostSession);
  const block =
    given === undefined ? (read ?? (await client.getAsk(id))).ask.block_artifact?.id : undefined;
  const deleteCount =
    given ?? (block === undefined ? undefined : await deleteCountOf(client.docRead(block)));
  const ask = await client.editAsk(id, {
    ...(question === undefined ? {} : { question }),
    ...(Array.isArray(options) ? { options: options as NonNullable<EditAskInput["options"]> } : {}),
    ...(multiple === undefined ? {} : { multiple }),
    ...(urgency === undefined ? {} : { urgency }),
    ...(deleteCount === undefined ? {} : { delete_count: deleteCount }),
    actor,
  });
  return withWriteRecipients(
    {
      text: `Ask edited: ${ask.question}`,
      details: await askOwnerDetails(client, ask),
    },
    ask
  );
}

export async function resolveAskCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, input, hostSession } = context;
  const kind = stringArg(args, "kind") as "retracted" | "resolved";
  const { id } = await resolveAskArgument(input.tool, args, client, hostSession);
  const ask = await client.resolveAsk(id, {
    state: kind,
    reason: stringArg(args, "reason"),
    actor,
  });
  if (ask.resolution === undefined) throw new Error("resolved ask is missing its resolution");
  return withWriteRecipients(
    {
      text: `${kind === "retracted" ? "Retracted" : "Resolved"} ask ${ask.id}: ${ask.resolution.reason}`,
      details: await askOwnerDetails(client, ask),
    },
    ask
  );
}

export async function setAskFollow(
  context: CommandContext,
  sessionId: string,
  follow: boolean
): Promise<DispatchToolResult> {
  const { args, client, actor, input } = context;
  const { id: ask, read: refRead } = await resolveAskArgument(input.tool, args, client, sessionId);
  if (!follow) {
    const answer = await client.unfollowAsk(ask, sessionId, actor);
    return withWriteRecipients({ text: `Unfollowed ask ${ask}.`, details: { ask } }, answer);
  }
  const read = refRead ?? (await client.getAsk(ask));
  const answer = await client.followAsk(ask, sessionId, actor);
  return withWriteRecipients(
    {
      text: `Following ask ${ask}: its answer and replies reach this session directly.`,
      details: await followedAskDetails(client, read.ask),
    },
    answer
  );
}
