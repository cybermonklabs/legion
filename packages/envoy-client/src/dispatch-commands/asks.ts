import type {
  Actor,
  AskRead,
  AskUrgency,
  AskWithTrees,
  CreateAskInput,
  EditAskInput,
  OpenAsk,
  Suggestions,
} from "@legion/contracts";
import {
  ASK_URGENCIES,
  DISPATCH_ASK_QUESTION_MAX_UNITS,
  isIdPrefix,
  pictureSyntax,
  referenceSpans,
} from "@legion/contracts";
import { textHead } from "../ask-answer";
import { askInputProblem, askWordingProblem, withAskPictures } from "../dispatch-ask-input";
import {
  type AsOfRead,
  type DispatchClient,
  DispatchServiceError,
  isNoRoute,
} from "../dispatch-http";
import { issueTopic, type Owner, parseDispatchRef } from "../dispatch-owner";
import { planPictureUploads } from "../dispatch-picture-tools";
import { type LocalPicture, pictureAddresses, pictureLine } from "../dispatch-pictures";
import { messageFor } from "../errors";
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
import {
  asObject,
  type CommandContext,
  type DispatchToolResult,
  type DryRunContext,
  type DryRunVerdict,
  optionalBoolean,
  optionalNumber,
  optionalString,
  type ReadingContext,
  type ResolvedArtifact,
  type SessionContext,
  stringArg,
  type ToolArguments,
} from "./context";
import { anchor, type DocumentTargets, documentTargets, resolveArtifact } from "./document-targets";
import { DocumentNotFoundError } from "./failures";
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

function legacyQuestion(
  question: string,
  ref: string | undefined,
  pictureLines: readonly string[]
) {
  return withAskPictures(ref ? `${question}\n\nRef: ${ref}` : question, pictureLines);
}

function legacyQuestionAttachments(stored: string, replacement: string) {
  const boundary = stored.lastIndexOf("\n\n");
  const final = (boundary < 0 ? stored : stored.slice(boundary + 2)).split("\n");
  const pinned = final.map(
    (line) => Array.from(line.matchAll(pictureSyntax())).find(([whole]) => whole === line)?.[1]
  );
  const hasPictures = pinned.every(
    (ref) => ref !== undefined && parseDispatchRef(ref)?.kind === "artifact"
  );
  const beforePictures = hasPictures ? (boundary < 0 ? "" : stored.slice(0, boundary)) : stored;
  const footer = /\n\nRef: (dispatch:\/\/\S+)$/.exec(beforePictures)?.[1];
  const ref = footer && parseDispatchRef(footer) ? footer : undefined;
  const mentionedPictures = new Set(pictureAddresses(replacement));
  const pictures = hasPictures
    ? final.filter((_, index) => !mentionedPictures.has(pinned[index] ?? ""))
    : [];
  return { ref, pictures };
}

function routeListed(routes: unknown, method: string, path: string): boolean {
  return (
    Array.isArray(routes) &&
    routes.some((value) => {
      const route = asObject(value);
      return route?.method === method && route.path === path;
    })
  );
}

async function prepareAsk(
  client: DispatchClient,
  targets: Pick<DocumentTargets, "documentOwner" | "resolveDocument">,
  args: ToolArguments,
  photos: readonly LocalPicture[],
  actor: () => Actor | Promise<Actor>,
  dryRun = false
) {
  const question = stringArg(args, "question");
  const problem = askInputProblem(question, "question");
  if (problem !== undefined)
    throw new ToolInputError("dispatch_ask", [problem], { aboutAFlag: false });
  const owner = targets.documentOwner();
  const anchorArgs = asObject(args.anchor);
  const artifactReference =
    optionalString(args, "artifact") ??
    (anchorArgs === null ? undefined : optionalString(anchorArgs, "artifact"));
  let resolved: ResolvedArtifact | undefined;
  let target: { issue: string } | { artifact: string };
  if (owner.kind === "project") {
    resolved = await targets.resolveDocument(owner, artifactReference);
    target = { artifact: resolved.artifact.id };
  } else {
    resolved =
      artifactReference === undefined
        ? undefined
        : await targets.resolveDocument(owner, artifactReference);
    target = { issue: owner.issue };
  }
  const planned = await planPictureUploads(client, owner, photos);
  const pictureLines = planned.map(({ name, ref }) => pictureLine(name, ref));
  const ref = optionalString(args, "ref");
  const legacy = legacyQuestion(question, ref, pictureLines);
  const options = args.options;
  const multiple = optionalBoolean(args, "multiple");
  const urgency = askUrgency(args);
  const anchored = anchorArgs && resolved ? anchor(resolved.artifact, anchorArgs) : undefined;
  const askInput: CreateAskInput = {
    question: legacy,
    authored_question: question,
    ...(ref === undefined ? {} : { ref }),
    ...(planned.length === 0 ? {} : { pictures: planned }),
    ...(Array.isArray(options)
      ? { options: options as NonNullable<CreateAskInput["options"]> }
      : {}),
    ...(multiple === undefined ? {} : { multiple }),
    ...(urgency === undefined ? {} : { urgency }),
    ...(anchored === undefined ? {} : { anchor: anchored }),
    actor: await actor(),
  };
  if (dryRun || planned.length > 0 || legacy.length > DISPATCH_ASK_QUESTION_MAX_UNITS) {
    const index = await client.readRoute("/api/v2").catch((error: unknown) => {
      if (isNoRoute(error)) return undefined;
      throw error;
    });
    const routes =
      index !== undefined && "payload" in index ? asObject(index.payload)?.items : undefined;
    if (index !== undefined && !Array.isArray(routes)) {
      throw new Error("Dispatch did not return its v2 route list.");
    }
    const scope = "artifact" in target ? "artifacts" : "issues";
    const placeholder = "artifact" in target ? "{id}" : "{key}";
    if (routeListed(routes, "POST", `/api/v2/${scope}/${placeholder}/asks/preflight`)) {
      const uploads = photos.map(({ size, file, head }) => ({
        size,
        mime: file.type,
        header: Buffer.from(head).toString("base64"),
      }));
      const routeOwner = encodeURIComponent("artifact" in target ? target.artifact : target.issue);
      const answer = await client.sendRoute(
        "POST",
        `/api/v2/${scope}/${routeOwner}/asks/preflight`,
        JSON.stringify({ ...askInput, ...(uploads.length === 0 ? {} : { uploads }) })
      );
      if (answer.status !== 204) {
        throw new Error(`Dispatch ask preflight answered HTTP ${answer.status}, expected 204.`);
      }
    } else {
      const v1 = await client.readRoute("/api/v1");
      const v1Routes = "payload" in v1 ? asObject(v1.payload)?.routes : undefined;
      const supportsAuthoredLength = routeListed(v1Routes, "PATCH", "/api/v1/asks/{id}/reference");
      const alreadyCited =
        supportsAuthoredLength &&
        ref !== undefined &&
        referenceSpans(question, "dispatch://").some(({ value }) => value === ref);
      const projected = alreadyCited ? withAskPictures(question, pictureLines) : legacy;
      const wordingProblem = askWordingProblem(projected, options);
      if (wordingProblem !== undefined) {
        throw new ToolInputError("dispatch_ask", [wordingProblem], { aboutAFlag: false });
      }
      if (!supportsAuthoredLength && legacy.length > DISPATCH_ASK_QUESTION_MAX_UNITS) {
        throw new ToolInputError(
          "dispatch_ask",
          [
            `CAP_EXCEEDED: This Dispatch server counts attached references and pictures toward its ${DISPATCH_ASK_QUESTION_MAX_UNITS} UTF-16 code unit question limit. Shorten the question or use a newer server.`,
          ],
          { aboutAFlag: false }
        );
      }
    }
  }
  return { owner, resolved, target, planned, askInput };
}

export async function askDryRun(context: DryRunContext): Promise<DryRunVerdict> {
  const { args, owner, pictures, actor } = context;
  if (owner.owner === null) return { kind: "passed" };
  try {
    const client = context.client();
    await prepareAsk(client, await documentTargets(client, owner), args, pictures, actor, true);
    return { kind: "passed" };
  } catch (error) {
    if (
      error instanceof ToolInputError ||
      error instanceof DocumentNotFoundError ||
      (error instanceof DispatchServiceError && error.fromDispatch && error.status < 500)
    ) {
      return { kind: "refused", refusal: error };
    }
    return {
      kind: "passed",
      warning: `dispatch: warning: the dry run could not check the ask with Dispatch: ${messageFor(error)}`,
    };
  }
}

export async function askCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, input, linkBase, uploadPictures, pictures, issue } = context;
  const { owner, resolved, target, planned, askInput } = await prepareAsk(
    client,
    context,
    args,
    pictures,
    () => actor
  );
  const uploaded = await uploadPictures(owner, planned);
  const ask = await ("artifact" in target
    ? client.artifactAsk(target.artifact, askInput)
    : client.ask(target.issue, askInput)
  ).catch((error: unknown) => {
    if (uploaded.length === 0) throw error;
    const files = `Dispatch uploaded these picture versions: ${uploaded.map(({ ref }) => ref).join(", ")}.`;
    if (error instanceof Error && Object.getOwnPropertyDescriptor(error, "message")?.writable) {
      error.message = `${error.message}\n${files}`;
      throw error;
    }
    throw new Error(`${messageFor(error)}\n${files}`, { cause: error });
  });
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
    answers: await previousAnswers(client, ask.advice?.suggestions),
  });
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
        ...checkLines,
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
  const ref = args.ref === null ? "" : optionalString(args, "ref");
  const options = args.options;
  const multiple = optionalBoolean(args, "multiple");
  const urgency = askUrgency(args);
  const given = optionalNumber(args, "delete_count");
  const { id, read } = await resolveAskArgument(input.tool, args, client, hostSession);
  let current = read?.ask;
  if (
    current === undefined &&
    (given === undefined || ref !== undefined || question !== undefined)
  ) {
    current = (await client.getAsk(id)).ask;
  }
  const block = current?.block_artifact?.id;
  const blockBacked = typeof current?.block_id === "string" || block !== undefined;
  if (ref !== undefined && blockBacked) {
    throw new ToolInputError(input.tool, [
      "ASK_BLOCK_TEXT: Edit the :::ask block to change its references.",
    ]);
  }
  const deleteCount =
    given ?? (block === undefined ? undefined : await deleteCountOf(client.docRead(block)));
  const carried =
    question === undefined || blockBacked
      ? undefined
      : legacyQuestionAttachments(current?.question ?? "", question);
  const rendered =
    question === undefined
      ? undefined
      : legacyQuestion(question, ref ?? carried?.ref, carried?.pictures ?? []);
  const editInput = {
    ...(rendered === undefined ? {} : { question: rendered }),
    ...(question === undefined || rendered === question ? {} : { authored_question: question }),
    ...(ref === undefined ? {} : { ref }),
    ...(Array.isArray(options) ? { options: options as NonNullable<EditAskInput["options"]> } : {}),
    ...(multiple === undefined ? {} : { multiple }),
    ...(urgency === undefined ? {} : { urgency }),
    ...(deleteCount === undefined ? {} : { delete_count: deleteCount }),
    actor,
  };
  const ask = await client.editAsk(id, editInput);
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
