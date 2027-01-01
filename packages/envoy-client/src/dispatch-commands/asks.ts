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
} from "@legion/contracts";
import { textHead } from "../ask-answer";
import {
  askInputProblem,
  askWordingProblem,
  fenceCloser,
  withAskPictures,
} from "../dispatch-ask-input";
import {
  type AsOfRead,
  type DispatchClient,
  DispatchServiceError,
  isNoRoute,
} from "../dispatch-http";
import { issueTopic, type Owner, parseDispatchRef } from "../dispatch-owner";
import type { UploadedPicture } from "../dispatch-picture-tools";
import { type LocalPicture, pictureLine } from "../dispatch-pictures";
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

// The question an older server stores: the wording, a footer for the reference, then a paragraph
// of the pictures, each after a fence that closes a code block the text before it ends inside, as
// a current server renders it, so that a current server finds both again after an upgrade.
function legacyQuestion(
  question: string,
  ref: string | undefined,
  pictureLines: readonly string[]
) {
  return withAskPictures(
    ref ? `${question}${fenceCloser(question)}\n\nRef: ${ref}` : question,
    pictureLines
  );
}

// The reference footer and the paragraph of pictures that end an ask's stored question. A
// question-only edit carries both whole, also when the new wording shows the same address: an older
// server keeps only the question it stores, so the paragraph is its one record of the pictures, and
// a later edit, or a current server after an upgrade, finds the pictures only there. During that
// window a picture the new wording shows shows twice. A current server reads the authored wording
// and its own attachment record instead.
function legacyQuestionAttachments(stored: string) {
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
  return { ref, pictures: hasPictures ? final : [] };
}

// GET /api/v2 lists the routes a server serves, each with the query keys it takes in `query`. A
// server that has no such route predates the v2 route list, so it lists nothing, and a server
// that predates `query` names no query key. The ask write routes take `dry_run` from the same
// release as attached references and pictures, so a server whose write route takes it stores both.
async function serverTakesDryRun(
  client: DispatchClient,
  method: "POST" | "PATCH",
  path: string
): Promise<boolean> {
  const index = await client.readRoute("/api/v2").catch((error: unknown) => {
    if (isNoRoute(error)) return undefined;
    throw error;
  });
  if (index === undefined) return false;
  const routes = "payload" in index ? asObject(index.payload)?.items : undefined;
  if (!Array.isArray(routes)) throw new Error("Dispatch did not return its v2 route list.");
  return routes.some((value) => {
    const route = asObject(value);
    return (
      route?.method === method &&
      route.path === path &&
      Array.isArray(route.query) &&
      route.query.includes("dry_run")
    );
  });
}

// The planned uploads a dry run checks, in upload order. The server assigns each its address
// as the upload will, so the CLI never guesses one for a server that takes the dry run.
function plannedUploads(photos: readonly LocalPicture[]) {
  return photos.map(({ name, size, file, head }) => ({
    name,
    size,
    mime: file.type,
    header: Buffer.from(head).toString("base64"),
  }));
}

// The dry run of an ask write checks the request as the write would, stores nothing and answers
// 204. It takes no request key.
async function dryRunWrite(
  client: DispatchClient,
  method: "POST" | "PATCH",
  path: string,
  body: object
): Promise<void> {
  const answer = await client.sendRoute(method, `${path}?dry_run=true`, JSON.stringify(body));
  if (answer.status !== 204) {
    throw new Error(`Dispatch ask dry run answered HTTP ${answer.status}, expected 204.`);
  }
}

// An older server, one whose ask write takes no dry run, cannot check an ask with pictures before
// the CLI uploads them, and refuses some such asks only after it has stored the uploads. So the CLI
// sends it no pictures: a new ask with pictures, and an edit that changes an ask's pictures, wait
// for the server update, during a rollout that ships the CLI first and after a server rollback.
const ASK_PICTURES_NEED_NEWER_SERVER =
  "This Dispatch server is older than this CLI and cannot check an ask with pictures before they upload. Send the ask without --image, or retry after the server update. Nothing was uploaded or written.";

const PICTURE_CHANGE_NEEDS_NEWER_SERVER =
  "This Dispatch server is older than this CLI and cannot check an ask's picture change before it uploads or writes anything. Send the edit without --image or --clear-images, or retry after the server update. Nothing was uploaded or changed.";

// An older server stores the question the CLI renders, the wording and its reference footer. It
// holds that question and the options together to the event limit, and a new ask's question alone
// to its question limit, which the reference footer counts toward.
function olderServerGate(rendered: string, options: unknown): void {
  const wordingProblem = askWordingProblem(rendered, options);
  if (wordingProblem !== undefined) {
    throw new ToolInputError("dispatch_ask", [wordingProblem], { aboutAFlag: false });
  }
  if (rendered.length > DISPATCH_ASK_QUESTION_MAX_UNITS) {
    throw new ToolInputError(
      "dispatch_ask",
      [
        `CAP_EXCEEDED: This Dispatch server counts an attached reference toward its ${DISPATCH_ASK_QUESTION_MAX_UNITS} UTF-16 code unit question limit. Shorten the question or use a newer server.`,
      ],
      { aboutAFlag: false }
    );
  }
}

function withStoredPictures(error: unknown, uploaded: readonly UploadedPicture[]): unknown {
  if (uploaded.length === 0) return error;
  const files = `Dispatch uploaded these picture versions: ${uploaded.map(({ ref }) => ref).join(", ")}.`;
  if (error instanceof Error && Object.getOwnPropertyDescriptor(error, "message")?.writable) {
    error.message = `${error.message}\n${files}`;
    return error;
  }
  return new Error(`${messageFor(error)}\n${files}`, { cause: error });
}

async function dryRunCheck(subject: string, check: () => Promise<unknown>): Promise<DryRunVerdict> {
  try {
    await check();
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
      warning: `dispatch: warning: the dry run could not check the ${subject} with Dispatch: ${messageFor(error)}`,
    };
  }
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
  const ref = optionalString(args, "ref");
  const options = args.options;
  const multiple = optionalBoolean(args, "multiple");
  const urgency = askUrgency(args);
  const anchored = anchorArgs && resolved ? anchor(resolved.artifact, anchorArgs) : undefined;
  const under = optionalString(args, "under");
  const after = optionalString(args, "after");
  const respondsTo = optionalString(args, "responds_to");
  const askInput: CreateAskInput = {
    question: legacyQuestion(question, ref, []),
    authored_question: question,
    ...(ref === undefined ? {} : { ref }),
    ...(Array.isArray(options)
      ? { options: options as NonNullable<CreateAskInput["options"]> }
      : {}),
    ...(multiple === undefined ? {} : { multiple }),
    ...(urgency === undefined ? {} : { urgency }),
    ...(anchored === undefined ? {} : { anchor: anchored }),
    ...(under === undefined ? {} : { under }),
    ...(after === undefined ? {} : { after }),
    ...(respondsTo === undefined ? {} : { responds_to: respondsTo }),
    actor: await actor(),
  };
  if (dryRun || photos.length > 0 || askInput.question.length > DISPATCH_ASK_QUESTION_MAX_UNITS) {
    const scope = "artifact" in target ? "artifacts" : "issues";
    const placeholder = "artifact" in target ? "{id}" : "{key}";
    if (await serverTakesDryRun(client, "POST", `/api/v2/${scope}/${placeholder}/asks`)) {
      const routeOwner = encodeURIComponent("artifact" in target ? target.artifact : target.issue);
      await dryRunWrite(client, "POST", `/api/v2/${scope}/${routeOwner}/asks`, {
        ...askInput,
        ...(photos.length === 0 ? {} : { uploads: plannedUploads(photos) }),
      });
    } else if ((false as boolean) && photos.length > 0) {
      throw new ToolInputError("dispatch_ask", [ASK_PICTURES_NEED_NEWER_SERVER], {
        aboutAFlag: false,
      });
    } else {
      olderServerGate(askInput.question, options);
    }
  }
  return { owner, resolved, target, askInput };
}

export async function askDryRun(context: DryRunContext): Promise<DryRunVerdict> {
  const { args, owner, pictures, actor } = context;
  if (owner.owner === null) return { kind: "passed" };
  return dryRunCheck("ask", async () => {
    const client = context.client();
    await prepareAsk(client, await documentTargets(client, owner), args, pictures, actor, true);
  });
}

export async function askCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, input, linkBase, uploadPictures, pictures, issue } = context;
  const { owner, resolved, target, askInput } = await prepareAsk(
    client,
    context,
    args,
    pictures,
    () => actor
  );
  const uploaded = await uploadPictures(owner);
  const sent: CreateAskInput =
    uploaded.length === 0
      ? askInput
      : {
          ...askInput,
          question: withAskPictures(
            askInput.question,
            uploaded.map(({ name, ref }) => pictureLine(name, ref))
          ),
          pictures: uploaded,
        };
  const ask = await ("artifact" in target
    ? client.artifactAsk(target.artifact, sent)
    : client.ask(target.issue, sent)
  ).catch((error: unknown) => {
    throw withStoredPictures(error, uploaded);
  });
  refuseUnplacedAsk(ask, optionalString(args, "under"), optionalString(args, "responds_to"));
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

const EDIT_ROUTE = "/api/v2/asks/{id}";

const REFERENCE_NEEDS_WORDING =
  "This Dispatch server changes an ask's reference only together with new wording: it would refuse an edit of the reference alone, and apply --option, --multiple or --urgency without the reference change. Send --question too, so the reference goes into the new wording, or retry after the server update. Nothing was changed.";

// An edit asks which server it writes to when it changes pictures, or the reference with no new
// wording: an older server, one whose edit takes no dry run, cannot check a picture change before
// the upload (PICTURE_CHANGE_NEEDS_NEWER_SERVER), and would refuse a reference change alone as an
// empty edit, or drop it when other fields come with it.
function editAsksTheServer(args: ToolArguments): boolean {
  if (args.images !== undefined) return true;
  return (
    (typeof args.ref === "string" || args.ref === null) &&
    optionalString(args, "question") === undefined
  );
}

async function askOwnerOf(
  client: DispatchClient,
  ask: Pick<AskWithTrees, "issue_key" | "artifact_id">
): Promise<Owner> {
  if (ask.issue_key !== null) return { kind: "issue", issue: ask.issue_key };
  if (ask.artifact_id === undefined || ask.artifact_id === null) {
    throw new Error("document ask is missing its artifact ID");
  }
  return { kind: "project", project: (await client.getArtifact(ask.artifact_id)).project };
}

async function prepareEdit(
  tool: string,
  client: DispatchClient,
  args: ToolArguments,
  photos: readonly LocalPicture[],
  actor: Actor,
  sessionId: string | undefined,
  dryRun = false
) {
  const question = optionalString(args, "question");
  const ref = args.ref === null ? "" : optionalString(args, "ref");
  const pictureChange =
    args.images === null ? "clear" : Array.isArray(args.images) ? "replace" : undefined;
  const options = args.options;
  const multiple = optionalBoolean(args, "multiple");
  const urgency = askUrgency(args);
  const given = optionalNumber(args, "delete_count");
  const { id, read } = await resolveAskArgument(tool, args, client, sessionId);
  // A named delete_count is the count of the document that holds the ask's block, so the edit
  // reads no document for a newer one. It still reads the ask when the edit rewords it or changes
  // its reference or pictures: a standalone ask's stored question holds the reference and picture
  // lines an older server keeps only if the new wording carries them, and the count says nothing
  // about whether the ask is block-backed.
  const current =
    read?.ask ??
    (given === undefined ||
    question !== undefined ||
    ref !== undefined ||
    pictureChange !== undefined
      ? (await client.getAsk(id)).ask
      : undefined);
  const block = current?.block_artifact?.id;
  const blockBacked = typeof current?.block_id === "string" || block !== undefined;
  if (blockBacked && (ref !== undefined || pictureChange !== undefined)) {
    const changed = [
      ...(ref === undefined ? [] : ["references"]),
      ...(pictureChange === undefined ? [] : ["pictures"]),
    ].join(" and ");
    throw new ToolInputError(tool, [
      `ASK_BLOCK_TEXT: Edit the :::ask block to change its ${changed}.`,
    ]);
  }
  const attachmentServer = editAsksTheServer(args)
    ? await serverTakesDryRun(client, "PATCH", EDIT_ROUTE)
    : undefined;
  if ((false as boolean) && attachmentServer === false && pictureChange !== undefined) {
    throw new ToolInputError(tool, [PICTURE_CHANGE_NEEDS_NEWER_SERVER], { aboutAFlag: false });
  }
  if (attachmentServer === false && question === undefined) {
    throw new ToolInputError(tool, [REFERENCE_NEEDS_WORDING], { aboutAFlag: false });
  }
  const deleteCount =
    given ?? (block === undefined ? undefined : await deleteCountOf(client.docRead(block)));
  const carried =
    question === undefined || blockBacked || current === undefined
      ? undefined
      : legacyQuestionAttachments(current.question ?? "");
  const reference = ref ?? carried?.ref;
  const owner =
    pictureChange === "replace"
      ? await askOwnerOf(client, current ?? (await client.getAsk(id)).ask)
      : undefined;
  const settings = {
    ...(Array.isArray(options) ? { options: options as NonNullable<EditAskInput["options"]> } : {}),
    ...(multiple === undefined ? {} : { multiple }),
    ...(urgency === undefined ? {} : { urgency }),
    ...(deleteCount === undefined ? {} : { delete_count: deleteCount }),
    actor,
  };
  // The edit for the given picture lines: the rendered question an older server stores as it
  // is, beside the authored wording, reference and pictures a current server stores.
  const editInput = (
    pictureLines: readonly string[],
    pictures?: readonly UploadedPicture[]
  ): EditAskInput => {
    const rendered =
      question === undefined ? undefined : legacyQuestion(question, reference, pictureLines);
    return {
      ...(rendered === undefined ? {} : { question: rendered }),
      ...(question === undefined || rendered === question ? {} : { authored_question: question }),
      ...(ref === undefined ? {} : { ref }),
      ...(pictures === undefined ? {} : { pictures: [...pictures] }),
      ...settings,
    };
  };
  if (attachmentServer === true && (pictureChange === "replace" || dryRun)) {
    // The dry run stores nothing in a document and does not check a delete_count, so it gets none.
    const { delete_count: _count, ...change } = editInput(
      [],
      pictureChange === "clear" ? [] : undefined
    );
    await dryRunWrite(client, "PATCH", `/api/v2/asks/${encodeURIComponent(id)}`, {
      ...change,
      ...(pictureChange === "replace" ? { uploads: plannedUploads(photos) } : {}),
    });
  }
  return { id, owner, pictureChange, keptPictureLines: carried?.pictures ?? [], editInput };
}

export async function editAskDryRun(context: DryRunContext): Promise<DryRunVerdict> {
  const { tool, args, pictures } = context;
  // The call reads the ask for a change of the reference or the pictures, and refuses it for a
  // block-backed ask (ASK_BLOCK_TEXT); the dry run reads it too, so it gives the same answer.
  if (!editAsksTheServer(args)) return { kind: "passed" };
  return dryRunCheck("ask edit", async () => {
    const actor = await context.actor();
    const session = actor.id === "unknown" ? undefined : actor.id;
    await prepareEdit(tool, context.client(), args, pictures, actor, session, true);
  });
}

export async function editAskCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, input, hostSession, pictures, uploadPictures } = context;
  const { id, owner, pictureChange, keptPictureLines, editInput } = await prepareEdit(
    input.tool,
    client,
    args,
    pictures,
    actor,
    hostSession
  );
  const uploaded = owner === undefined ? [] : await uploadPictures(owner);
  const sent =
    pictureChange === undefined
      ? editInput(keptPictureLines)
      : editInput(
          uploaded.map(({ name, ref }) => pictureLine(name, ref)),
          uploaded
        );
  const ask = await client.editAsk(id, sent).catch((error: unknown) => {
    throw withStoredPictures(error, uploaded);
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
