import type {
  AskRead,
  AskUrgency,
  AskWithTrees,
  CreateAskInput,
  EditAskInput,
  OpenAsk,
  Suggestions,
  WriteSuggestion,
} from "@legion/contracts";
import { ASK_URGENCIES, isIdPrefix } from "@legion/contracts";
import { askAnswerText, textHead } from "../ask-answer";
import { type AsOfRead, type DispatchClient, DispatchServiceError } from "../dispatch-http";
import { issueTopic, type Owner, parseDispatchRef } from "../dispatch-owner";
import { DECISION_SUPPORT_LINE, declinedAskLines, relatedCheckLines } from "../related-check";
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
import { linkFor } from "./links";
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
    const document = await resolveArtifact(client, ref.owner, ref.artifact, { canonical: true });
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
const PREVIOUS_ANSWERS_LIMIT = 5;
const ANSWER_LOOKUP_TIMEOUT_MS = 2000;

const OPEN_LINK_LINE = "  Answered. Open the link to read the answer.";

function sanitizeControl(text: string): string {
  return text.replace(/[\x00-\x08\x0b\x0c\x0e-\x1f\x7f-\x9f]/g, " ").replace(/\s+/g, " ").trim();
}

async function fetchPreviousAnswers(
  client: DispatchClient,
  suggestions: Suggestions | null | undefined,
  newAskId: string,
  linkBase: string | undefined,
): Promise<Map<string, string>> {
  if (suggestions === null || suggestions === undefined) return new Map();
  const all = [
    ...(suggestions.related ?? []),
    ...(suggestions.other_projects ?? []),
  ];
  const seen = new Set<string>();
  const answered: WriteSuggestion[] = [];
  for (const item of all) {
    if (
      item.kind === "ask" &&
      item.ask?.state === "answered" &&
      item.id !== newAskId &&
      !seen.has(item.id)
    ) {
      seen.add(item.id);
      answered.push(item);
    }
  }
  if (answered.length === 0) return new Map();
  const toFetch = answered.slice(0, PREVIOUS_ANSWERS_LIMIT);
  const results = await Promise.allSettled(
    toFetch.map(async (item) => {
      const read = client.getAsk(item.id);
      const { promise: timeout, reject: expire } = Promise.withResolvers<never>();
      const id = setTimeout(() => expire(new Error("timeout")), ANSWER_LOOKUP_TIMEOUT_MS);
      try {
        const { ask } = await Promise.race([read, timeout]);
        return { item, ask };
      } finally {
        clearTimeout(id);
      }
    }),
  );
  const answerMap = new Map<string, string>();
  for (const result of results) {
    if (result.status !== "fulfilled") continue;
    const { item, ask } = result.value;
    if (ask.id !== item.id) continue;
    if (ask.state !== "answered") continue;
    if (ask.answer === null || ask.answer === undefined) continue;
    const text = sanitizeControl(askAnswerText(ask.answer));
    const href = linkFor(item.href, linkBase);
    if (text === "") {
      answerMap.set(href, "  Answered, but the answer is empty.");
    } else {
      const who = ask.answer.user ? sanitizeControl(ask.answer.user) : undefined;
      const prefix = who !== undefined && who !== "" ? `${who} answered: ` : "Answer: ";
      answerMap.set(href, `  ${prefix}${text}`);
    }
  }
  return answerMap;
}

function inlineAnswers(checkLines: string[], answerMap: Map<string, string>): string[] {
  if (answerMap.size === 0) return checkLines;
  return checkLines.map((line, i) => {
    if (line !== OPEN_LINK_LINE || i === 0) return line;
    const prev = checkLines[i - 1];
    if (prev === undefined) return line;
    for (const [href, answerLine] of answerMap) {
      if (prev.includes(href)) return answerLine;
    }
    return line;
  });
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
    writePictures,
    issue,
  } = context;
  const anchorArgs = asObject(args.anchor);
  const owner = documentOwner();
  const artifactReference =
    optionalString(args, "artifact") ??
    (anchorArgs === null ? undefined : optionalString(anchorArgs, "artifact"));
  const resolved =
    owner.kind === "project" || artifactReference === undefined
      ? owner.kind === "project"
        ? await resolveDocument(owner, artifactReference)
        : undefined
      : await resolveDocument(owner, artifactReference);
  const options = args.options;
  const multiple = optionalBoolean(args, "multiple");
  const urgency = askUrgency(args);
  const anchored = anchorArgs && resolved ? anchor(resolved.artifact, anchorArgs) : undefined;
  const question = await writePictures(resolved, askQuestionWithRef(args));
  const askInput = {
    question,
    ...(Array.isArray(options)
      ? { options: options as NonNullable<CreateAskInput["options"]> }
      : {}),
    ...(multiple === undefined ? {} : { multiple }),
    ...(urgency === undefined ? {} : { urgency }),
    ...(anchored === undefined ? {} : { anchor: anchored }),
    actor,
  };
  const ask =
    resolved?.owner.kind === "project"
      ? await client.artifactAsk(resolved.artifact.id, askInput)
      : await client.ask(issue(), askInput);
  const askOwner =
    ask.issue_key !== null
      ? issueTopic(ask.issue_key)
      : resolved === undefined
        ? issueTopic(issue())
        : documentTopic(resolved.artifact);
  const checkLines = relatedCheckLines(ask.advice?.suggestions, {
    project: resolved?.artifact.project ?? (ask.issue_key ?? "").replace(/-[0-9]+$/, ""),
    text: stringArg(args, "question"),
    linkBase,
  });
  const answerMap = await fetchPreviousAnswers(
    client,
    ask.advice?.suggestions,
    ask.id,
    linkBase,
  );
  const finalCheckLines = inlineAnswers(checkLines, answerMap);
  const declinedLines =
    ask.issue_key === null ? [] : declinedAskLines(ask.advice, ask.issue_key, linkBase);
  const adviceLines = await otherAdviceLines(async () =>
    renderAdvice(input.tool, askOwner.label, ask.advice, {
      legionRunsIssue: await legionRunsPostedIssue(client, input.tool, ask.issue_key, ask.advice),
    })
  );
  const asked = waitsOnPerson(ask);
  return withWriteRecipients(
    {
      text: [
        `Asked ${ask.id} on ${askOwner.label} (urgency ${ask.urgency})${asked === undefined ? "" : `, waiting on ${asked}`}: ${ask.question}`,
        ...finalCheckLines,
        DECISION_SUPPORT_LINE,
        ...declinedLines,
        await followsAsk(askOwner, input.subscriptions),
        ...adviceLines,
      ].join("\n"),
      details: {
        ...(await followedAskDetails(client, ask, resolved?.artifact)),
        ...(ask.advice === undefined ? {} : { advice: ask.advice }),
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
    kind,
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
