import { type AskWithTrees, isIdPrefix } from "@legion/contracts";
import { askAnswerText } from "../ask-answer";
import { type DispatchClient, DispatchServiceError, type IssueReadOptions } from "../dispatch-http";
import {
  type AgentItemRef,
  dispatchAgentItemRef,
  dispatchChildRef,
  dispatchDocumentRef,
  dispatchIssueRef,
  documentLabel,
  type ParsedDispatchRef,
} from "../dispatch-owner";
import {
  askTexts,
  datedBodies,
  eventTextsWhole,
  type PicturesRead,
  readPictures,
} from "../dispatch-picture-tools";
import { type DatedText, picturesNewestFirst } from "../dispatch-pictures";
import { ToolInputError } from "../tool-input-errors";
import { LEFT_OUT, type ReadCut } from "./as-of";
import { readAskRef } from "./asks";
import {
  type CommandContext,
  type DispatchToolResult,
  optionalBoolean,
  optionalNumber,
  optionalString,
  type ReadingContext,
  stringArg,
} from "./context";
import { resolveMessageArgument } from "./conversation";
import {
  approvalLine,
  documentListLines,
  liveBlocks,
  readRefOwner,
  retiredLine,
} from "./document-targets";
import {
  DocumentNotFoundError,
  dispatchAnswered,
  refuseMissingOfRef,
  throughPostCorrections,
} from "./failures";
import { planViewRead } from "./plan-view";
import {
  messageIdOf,
  normalizeUUID,
  refOwnerName,
  refTarget,
  refuseItemOffRef,
  resolveIdPrefix,
} from "./refs";
import {
  askPartNoun,
  blockLines,
  graphReferences,
  graphSectionLines,
  graphSections,
  issueCoverageOrReason,
  issueReferencesOrUnavailable,
  typedBlockOf,
} from "./render-graph";
import {
  childrenSummary,
  holdsSession,
  issueSummary,
  liveAgents,
  logSummary,
  olderServerWarnings,
  referencedByReadsEveryEdgeIn,
  routeHeldBySession,
  STRUCTURAL_EDGES_IN,
} from "./render-issue";
import {
  askSummary,
  commentSummary,
  commentsSummary,
  messageSummary,
  optionText,
  postHistorySummary,
} from "./render-item";

export async function readCommand(
  context: ReadingContext<CommandContext>
): Promise<DispatchToolResult> {
  const {
    args,
    client,
    input,
    linkBase,
    ownerArguments,
    shown,
    hostSession: sessionId,
    documentOwner,
    resolveDocument,
    issue,
    configUrl,
    hostSession,
    reading: { cut },
  } = context;
  const message = optionalString(args, "message");
  const history = optionalBoolean(args, "history") === true;
  if (optionalString(args, "view") === "plan") return planViewRead(client, issue());
  const picturesOf = (texts: readonly DatedText[]) =>
    readPictures(client, picturesNewestFirst(texts), shown, cut);
  const showImages = (pictures: PicturesRead) => {
    for (const address of pictures.shown) shown?.add(address);
    return pictures.images.length === 0 ? {} : { images: pictures.images };
  };
  if (message !== undefined) {
    if (!sessionId) throw new Error("host session id is required for dispatch read --message");
    const thread = await client.getMessageThread(messageIdOf(message) as string, sessionId, cut);
    const issueKey = thread.message.issue_key;
    const [pictures, graph] = await Promise.all([
      picturesOf(datedBodies([thread.message, ...(thread.replies ?? [])])),
      issueKey === null
        ? []
        : graphSections(
            client,
            dispatchChildRef(dispatchIssueRef(issueKey), "message", thread.message.id),
            cut
          ),
    ]);
    return {
      text: messageSummary(thread, [...pictures.lines, ...graph], cut?.asOf),
      details: {
        message: thread.message.id,
        ...(issueKey === null ? {} : { issue: issueKey }),
      },
      ...showImages(pictures),
    };
  }
  if (ownerArguments.agentItem?.kind === "message") {
    const item = ownerArguments.agentItem;
    if (!sessionId) throw new Error("host session id is required to read a direct message");
    const target = "role" in item ? `role:${item.role}` : `session:${item.session}`;
    const thread = await client.getMessageThread(item.id, sessionId, cut);
    if (thread.message.issue_key !== null || thread.message.target !== target) {
      throw new ToolInputError(input.tool, [
        `${stringArg(args, "ref")} names message ${item.id} in the direct conversation sent to ${target}, but its thread was sent to ${thread.message.issue_key === null ? (thread.message.target ?? "nobody") : `issue ${thread.message.issue_key}`}`,
      ]);
    }
    const pictures = await picturesOf(datedBodies([thread.message, ...(thread.replies ?? [])]));
    return {
      text: messageSummary(thread, pictures.lines, cut?.asOf),
      details: { message: thread.message.id, target },
      ...showImages(pictures),
    };
  }
  if (ownerArguments.agentItem !== undefined) {
    const item = ownerArguments.agentItem;
    const conversation = `the conversation of session ${item.session}`;
    const id = await agentItemId(input.tool, client, item, conversation);
    const requireOnFile = async (post: {
      readonly issue_key: string | null;
      readonly artifact_id?: string | null;
    }) => {
      const file =
        post.issue_key === null && typeof post.artifact_id === "string"
          ? await client.getArtifact(post.artifact_id, cut)
          : undefined;
      if (file?.session_id !== item.session) {
        throw new ToolInputError(input.tool, [
          `${stringArg(args, "ref")} names ${item.kind} ${id} on ${conversation}, but it is not on a file of that conversation`,
        ]);
      }
    };
    const itemRef = dispatchAgentItemRef({ ...item, id });
    if (item.kind === "comment") {
      const comment = await client.getComment(id, cut);
      await requireOnFile(comment.comment);
      const [pictures, graph] = await Promise.all([
        picturesOf(datedBodies([comment.comment, ...(comment.replies ?? [])])),
        graphSections(client, itemRef, cut),
      ]);
      return {
        text: commentSummary(comment, [...pictures.lines, ...graph], cut?.asOf),
        details: { session: item.session },
        ...showImages(pictures),
      };
    }
    const askRead = await client.getAsk(id, cut);
    await requireOnFile(askRead.ask);
    const askRef = itemRef;
    const [pictures, incoming, outgoing] = await Promise.all([
      picturesOf(askTexts(askRead)),
      graphReferences(client, { to: askRef }, cut),
      graphReferences(client, { from: askRef }, cut),
    ]);
    return {
      text: askSummary(askRead, askRef, pictures.lines, incoming, outgoing, cut?.asOf),
      details: { session: item.session },
      ...showImages(pictures),
    };
  }
  let refDocumentId: Promise<string> | undefined;
  const documentIdOf = (ref: ParsedDispatchRef) => {
    refDocumentId ??= resolveDocument(ref.owner, ref.artifact).then(
      (resolved) => resolved.artifact.id
    );
    return refDocumentId;
  };
  const deletedPostClause = async (ref: ParsedDispatchRef): Promise<string> => {
    const item = ref.item;
    if (item === undefined || (item.kind !== "comment" && item.kind !== "message")) {
      return "";
    }
    const deleted = await (item.kind === "comment"
      ? client.getComment(item.id, cut).then((read) => read.comment.deleted_at)
      : ref.owner.kind === "issue"
        ? client.getMessage(ref.owner.issue, item.id, cut).then((read) => read.message.deleted_at)
        : Promise.resolve(undefined)
    ).catch(() => undefined);
    return deleted == null ? "" : ` This ${item.kind} is deleted.`;
  };
  if (ownerArguments.ref?.kind === "ask") {
    const ref = ownerArguments.ref;
    const askRead = await readAskRef(
      input.tool,
      ref.id,
      refOwnerName(ref),
      client,
      async () =>
        ref.owner.kind === "issue"
          ? client.listIssueAsks(ref.owner.issue, undefined, cut)
          : client.getArtifactAsks(await documentIdOf(ref), "all", cut),
      cut
    ).catch(async (error: unknown) => {
      throw await refuseMissingOfRef(
        error,
        "ask",
        ref.id,
        ref.owner,
        refOwnerName(ref),
        readRefOwner(client, ref.owner, () => documentIdOf(ref), cut)
      );
    });
    await refuseItemOffRef(input.tool, "ask", ref, stringArg(args, "ref"), askRead.ask, () =>
      documentIdOf(ref)
    );
    const askRef = refTarget(ref, "ask", askRead.ask.id);
    const [pictures, incoming, outgoing] = await Promise.all([
      picturesOf(askTexts(askRead)),
      graphReferences(client, { to: askRef }, cut),
      graphReferences(client, { from: askRef }, cut),
    ]);
    return {
      text: askSummary(askRead, askRef, pictures.lines, incoming, outgoing, cut?.asOf),
      details:
        ref.owner.kind === "project" ? { project: ref.owner.project } : { issue: ref.owner.issue },
      ...showImages(pictures),
    };
  }
  if (ownerArguments.ref?.kind === "comment") {
    const ref = ownerArguments.ref;
    const id = await resolveIdPrefix(input.tool, "comment", ref.id, refOwnerName(ref), async () =>
      ref.owner.kind === "issue"
        ? client.getComments(ref.owner.issue, cut)
        : client.getArtifactComments(await documentIdOf(ref), cut)
    );
    const comment = await client.getComment(id, cut).catch(async (error: unknown) => {
      throw await refuseMissingOfRef(
        error,
        "comment",
        id,
        ref.owner,
        refOwnerName(ref),
        readRefOwner(client, ref.owner, () => documentIdOf(ref), cut)
      );
    });
    await refuseItemOffRef(
      input.tool,
      "comment",
      ref,
      stringArg(args, "ref"),
      comment.comment,
      () => documentIdOf(ref)
    );
    if (history) {
      return {
        text: postHistorySummary(
          "Comment",
          refTarget(ref, "comment", id),
          id,
          await throughPostCorrections(input.tool, configUrl, client.commentHistory(id, cut))
        ),
        details:
          ref.owner.kind === "project"
            ? { project: ref.owner.project, comment: id }
            : { issue: comment.comment.issue_key, comment: id },
      };
    }
    const commentRef = refTarget(ref, "comment", id);
    const [pictures, graph] = await Promise.all([
      picturesOf(datedBodies([comment.comment, ...(comment.replies ?? [])])),
      graphSections(client, commentRef, cut),
    ]);
    return {
      text: commentSummary(comment, [...pictures.lines, ...graph], cut?.asOf),
      details:
        ref.owner.kind === "project"
          ? { project: ref.owner.project }
          : { issue: comment.comment.issue_key },
      ...showImages(pictures),
    };
  }
  if (ownerArguments.ref?.kind === "message") {
    if (ownerArguments.ref.owner.kind !== "issue") {
      throw new Error("message references are issue-scoped");
    }
    const messageIssue = ownerArguments.ref.owner.issue;
    if (history) {
      const id = await resolveMessageArgument(
        input.tool,
        "ref",
        stringArg(args, "ref"),
        client,
        hostSession,
        cut
      );
      return {
        text: postHistorySummary(
          "Message",
          dispatchChildRef(dispatchIssueRef(messageIssue), "message", id),
          id,
          await throughPostCorrections(
            input.tool,
            configUrl,
            client.messageHistory(id, hostSession === "" ? undefined : hostSession, cut)
          )
        ),
        details: { issue: messageIssue, message: id },
      };
    }
    const named = ownerArguments.ref;
    const messageRead = await client
      .getMessage(messageIssue, named.id, cut)
      .catch(async (error: unknown) => {
        throw await refuseMissingOfRef(
          error,
          "message",
          named.id,
          { kind: "issue", issue: messageIssue },
          messageIssue,
          () => client.getIssue(messageIssue, cut)
        );
      });
    const messageRef = dispatchChildRef(
      dispatchIssueRef(ownerArguments.ref.owner.issue),
      "message",
      ownerArguments.ref.id
    );
    const [pictures, graph] = await Promise.all([
      picturesOf(datedBodies([messageRead.message, ...(messageRead.replies ?? [])])),
      graphSections(client, messageRef, cut),
    ]);
    return {
      text: messageSummary(messageRead, [...pictures.lines, ...graph], cut?.asOf),
      details: { issue: messageRead.message.issue_key },
      ...showImages(pictures),
    };
  }
  if (ownerArguments.ref?.kind === "block") {
    const ref = ownerArguments.ref;
    const blockRef = stringArg(args, "ref");
    const holder = blockRef.slice(0, blockRef.indexOf("#"));
    if (cut !== undefined) return blockAtCut(context, ref, holder, cut);
    const askOfPart =
      ref.item?.kind === "ask" ? client.getAsk(ref.item.id).catch(() => undefined) : undefined;
    const [incoming, outgoing, partOf, typed] = await Promise.all([
      client.getReferences({ to: blockRef }).catch(async (error: unknown) => {
        if (ref.pin === undefined && dispatchAnswered(error, 404)) {
          throw new Error(`No block ${ref.block} in ${holder}.${await deletedPostClause(ref)}`);
        }
        throw error;
      }),
      graphReferences(client, { from: blockRef }),
      askOfPart,
      typedBlockOf(client, ref),
    ]);
    const blockID = incoming.node.block_id ?? ref.block ?? "";
    const noun =
      ref.item?.kind !== "ask"
        ? undefined
        : partOf === undefined
          ? "Part"
          : askPartNoun(partOf.ask, incoming.node, blockID);
    return {
      text: [
        ...blockLines(incoming.node, ref, typed, noun),
        ...graphSectionLines(incoming, outgoing),
      ].join("\n"),
      details: {
        ...(ref.owner.kind === "project"
          ? { project: ref.owner.project }
          : { issue: ref.owner.issue }),
        block: incoming.node.block_id ?? ref.block,
      },
    };
  }
  const projectOwner = documentOwner();
  if (projectOwner.kind === "project" && optionalString(args, "artifact") === undefined) {
    const documents = await client.listProjectArtifacts(projectOwner.project, true, cut);
    return {
      text: [
        `Project: ${projectOwner.project}`,
        "Documents:",
        ...documentListLines(documents),
      ].join("\n"),
      details: { project: projectOwner.project },
    };
  }
  const documentReference = optionalString(args, "artifact");
  if (documentOwner().kind === "project" || documentReference !== undefined) {
    const resolved = await resolveDocument(documentOwner(), documentReference);
    const { artifact } = resolved;
    const ownerKey = resolved.issue?.key ?? artifact.project;
    const documentRef = dispatchDocumentRef(ownerKey, artifact.slug);
    const approval = approvalLine(
      artifact,
      typeof resolved.issue?.closed_at === "string",
      resolved.retired === true
    );
    return {
      text: [
        `Document: ${ownerKey} / ${artifact.name}`,
        ...(resolved.issue === undefined
          ? []
          : [`Issue: ${resolved.issue.key} [${resolved.issue.status}] ${resolved.issue.title}`]),
        `Reference: ${documentRef}`,
        `Versions: ${(artifact.versions ?? []).length}`,
        ...(resolved.retired === true ? [retiredLine(resolved)] : []),
        ...(approval === undefined ? [] : [approval]),
        ...(await graphSections(client, documentRef, cut)),
      ].join("\n"),
      details: {
        ...(resolved.issue === undefined
          ? { project: artifact.project }
          : { issue: resolved.issue.key }),
        document: documentLabel(ownerKey, artifact.slug),
      },
    };
  }
  const issueKey = issue();
  const readEvents: IssueReadOptions = {
    events: optionalBoolean(args, "all_events") === true ? "all" : optionalNumber(args, "events"),
  };
  if (ownerArguments.ref?.kind === "log") {
    const read = await client.read(issueKey, readEvents, cut);
    const pictures = await picturesOf(await eventTextsWhole(client, read.events, cut));
    return {
      text: [logSummary(read.issue, read.events), ...pictures.lines].join("\n"),
      details: { issue: read.issue.key },
      ...showImages(pictures),
    };
  }
  if (ownerArguments.ref?.kind === "children") {
    const parent = await client.getIssue(issueKey, cut);
    return {
      text: childrenSummary(parent),
      details: { issue: parent.key },
    };
  }
  if (ownerArguments.ref?.kind === "comments") {
    const [owner, comments] = await Promise.all([
      client.getIssue(issueKey, cut),
      client.getComments(issueKey, cut),
    ]);
    const pictures = await picturesOf(datedBodies(comments));
    return {
      text: [commentsSummary(owner.key, comments, cut?.asOf), ...pictures.lines].join("\n"),
      details: { issue: owner.key },
      ...showImages(pictures),
    };
  }
  const readPromise = client.read(issueKey, readEvents, cut);
  const referencesPromise = issueReferencesOrUnavailable(client, issueKey, cut);
  const read = await readPromise;
  const issueRef = dispatchIssueRef(read.issue.key);
  const [references, structuralIn, outgoing, agents, pictures, coverage] = await Promise.all([
    referencesPromise,
    graphReferences(client, { to: issueRef, kind: STRUCTURAL_EDGES_IN }, cut),
    graphReferences(client, { from: issueRef }, cut),
    liveAgents(client, holdsSession(read.issue.claim) || routeHeldBySession(read.issue), cut),
    picturesOf([
      ...(read.issue.open_asks ?? []).flatMap((ask) => {
        const question: string | undefined = ask.question;
        return question === undefined ? [] : [{ text: question, at: ask.created_at }];
      }),
      ...(await eventTextsWhole(client, read.events, cut)),
    ]),
    issueCoverageOrReason(client, read.issue.key, cut),
  ]);
  const incoming = referencedByReadsEveryEdgeIn(references)
    ? await graphReferences(client, { to: issueRef }, cut)
    : structuralIn;
  return {
    text: issueSummary(
      read.issue,
      read.events,
      references,
      pictures.lines,
      { incoming, outgoing },
      linkBase,
      coverage,
      agents,
      cut?.asOf
    ),
    details: { issue: read.issue.key },
    ...showImages(pictures),
    ...olderServerWarnings(read.issue),
  };
}

async function blockAtCut(
  context: ReadingContext<CommandContext>,
  ref: ParsedDispatchRef,
  holder: string,
  cut: ReadCut
): Promise<DispatchToolResult> {
  const { client, resolveDocument } = context;
  const blockID = ref.block ?? "";
  const missing = (clause = "") =>
    new Error(`No block ${blockID} in ${holder} at ${cut.asOf}.${clause}`);
  const orMissing = (error: unknown): never => {
    throw dispatchAnswered(error, 404) || error instanceof DocumentNotFoundError
      ? missing()
      : error;
  };
  cut.leave(LEFT_OUT.blockChanged);
  if (ref.pin !== undefined) cut.leave(LEFT_OUT.blockPin);
  const graphLeftOut = cut.leave(LEFT_OUT.graph);
  const graph = graphSectionLines(graphLeftOut, graphLeftOut);
  const details = {
    ...(ref.owner.kind === "project" ? { project: ref.owner.project } : { issue: ref.owner.issue }),
    block: blockID,
  };
  const item = ref.item;
  let lines: string[];
  if (item === undefined) {
    const document = await resolveDocument(ref.owner, ref.id).catch(orMissing);
    const { bytes, blocks } = await liveBlocks(client, document.artifact, cut).catch(orMissing);
    const block = blocks.find((candidate) => candidate.id === blockID);
    if (block === undefined) throw missing();
    const text = new TextDecoder().decode(bytes.subarray(block.from, block.to));
    lines = blockLines({ block_id: blockID, text }, ref, block);
  } else if (item.kind === "ask") {
    const { ask } = await client.getAsk(item.id, cut).catch(orMissing);
    const noun = askPartNoun(ask, {}, blockID);
    const text = askPartText(ask, blockID, noun);
    lines = blockLines(
      { block_id: blockID, ...(text === undefined ? {} : { text }) },
      ref,
      undefined,
      noun
    );
  } else {
    const post =
      item.kind === "comment"
        ? (await client.getComment(item.id, cut).catch(orMissing)).comment
        : (
            await client
              .getMessage(ref.owner.kind === "issue" ? ref.owner.issue : "", item.id, cut)
              .catch(orMissing)
          ).message;
    if (post.deleted_at != null) throw missing(` This ${item.kind} is deleted.`);
    cut.leave(LEFT_OUT.postBlock);
    const body: string | undefined = post.body;
    lines = [
      ...blockLines(
        { block_id: blockID, ...(post.edited_at == null ? {} : { edited_at: post.edited_at }) },
        ref
      ),
      ...(body === undefined ? [] : [`The ${item.kind}'s text at ${cut.asOf}:`, body]),
    ];
  }
  return { text: [...lines, ...graph].join("\n"), details };
}

function askPartText(ask: AskWithTrees, blockID: string, noun: string): string | undefined {
  const option = (ask.options ?? []).find((candidate) => candidate.id === blockID);
  if (option !== undefined) return optionText(option);
  if (noun === "Answer") return askAnswerText(ask.answer);
  if (noun === "Question") return ask.question;
  return undefined;
}

async function agentItemId(
  tool: string,
  client: DispatchClient,
  item: AgentItemRef,
  conversation: string
): Promise<string> {
  const whole = normalizeUUID(item.id);
  if (whole !== undefined) return whole;
  if (!isIdPrefix(item.id)) {
    throw new ToolInputError(tool, [
      `${item.kind} id ${item.id} must be a full uuid or a prefix of at least 8 hex characters`,
    ]);
  }
  try {
    return (await client.getReferences({ to: dispatchAgentItemRef(item) })).node.id;
  } catch (error) {
    if (!(error instanceof DispatchServiceError) || error.status !== 404) throw error;
    throw new ToolInputError(tool, [
      `${item.kind} id ${item.id} matches none of the ${item.kind}s on ${conversation}; use the full id`,
    ]);
  }
}
