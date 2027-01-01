import type { AskWithTrees } from "@legion/contracts";
import { askAnswerText } from "../ask-answer";
import type { IssueReadOptions } from "../dispatch-http";
import {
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
import { LEFT_OUT, type ReadCut } from "./as-of";
import { readAskRef } from "./asks";
import {
  type CommandContext,
  type DispatchToolResult,
  optionalBoolean,
  optionalNumber,
  optionalString,
  type ReadingContext,
  type ResolvedArtifact,
  stringArg,
} from "./context";
import { resolveMessageArgument } from "./conversation";
import { conversationViewRead } from "./conversation-view";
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
  refuseMissingPost,
  throughPostCorrections,
} from "./failures";
import { mentionsViewRead } from "./mentions-view";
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
  edgesSetOnPurposeIn,
  holdsSession,
  issueSummary,
  liveAgents,
  logSummary,
  olderServerWarnings,
  readIssueReferences,
  routeHeldBySession,
} from "./render-issue";
import {
  askSummary,
  commentSummary,
  commentsSummary,
  messageSummary,
  optionText,
  postHistorySummary,
} from "./render-item";
import { ownerOfComment } from "./results";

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
    checkDocumentSelectors,
    issue,
    configUrl,
    hostSession,
    reading: { cut },
  } = context;
  const message = optionalString(args, "message");
  const ref = ownerArguments.ref;
  if (
    checkDocumentSelectors !== undefined &&
    !(cut !== undefined && ref?.kind === "block" && ref.item === undefined)
  ) {
    await checkDocumentSelectors();
  }
  const history = optionalBoolean(args, "history") === true;
  const view = optionalString(args, "view");
  if (view === "plan") return planViewRead(client, issue());
  if (view === "conversation") return conversationViewRead(client, issue());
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
  const comment = optionalString(args, "comment");
  if (comment !== undefined) {
    const id = normalizeUUID(comment) as string;
    const thread = await client
      .getComment(id, cut, undefined, sessionId || undefined)
      .catch((error: unknown) => {
        throw refuseMissingPost(error, { kind: "comment", id });
      });
    const owner = await ownerOfComment(client, thread.comment, cut);
    const ownerRef =
      owner.kind === "issue"
        ? dispatchIssueRef(owner.issue)
        : owner.kind === "document"
          ? dispatchDocumentRef(owner.artifact.project, owner.artifact.slug)
          : undefined;
    const [pictures, graph] = await Promise.all([
      picturesOf(datedBodies([thread.comment, ...(thread.replies ?? [])])),
      ownerRef === undefined
        ? []
        : graphSections(client, dispatchChildRef(ownerRef, "comment", id), cut),
    ]);
    return {
      text: commentSummary(thread, [...pictures.lines, ...graph], cut?.asOf),
      details: {
        comment: id,
        ...(owner.kind === "issue" ? { issue: owner.issue } : {}),
        ...(owner.kind === "document" ? { project: owner.artifact.project } : {}),
      },
      ...showImages(pictures),
    };
  }
  let refDocument: Promise<ResolvedArtifact> | undefined;
  const documentOf = (ref: ParsedDispatchRef) => {
    refDocument ??= resolveDocument(ref.owner, ref.artifact);
    return refDocument;
  };
  const documentIdOf = async (ref: ParsedDispatchRef) => (await documentOf(ref)).artifact.id;
  const refBySlug = async (ref: ParsedDispatchRef): Promise<ParsedDispatchRef> =>
    ref.owner.kind === "issue" ? ref : { ...ref, artifact: (await documentOf(ref)).artifact.slug };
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
    if (ref.owner.kind === "project") await documentIdOf(ref);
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
    const askRef = refTarget(await refBySlug(ref), "ask", askRead.ask.id);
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
    if (ref.owner.kind === "project") await documentIdOf(ref);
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
    const commentRef = refTarget(await refBySlug(ref), "comment", id);
    if (history) {
      return {
        text: postHistorySummary(
          "Comment",
          commentRef,
          id,
          await throughPostCorrections(input.tool, configUrl, client.commentHistory(id, cut))
        ),
        details:
          ref.owner.kind === "project"
            ? { project: ref.owner.project, comment: id }
            : { issue: comment.comment.issue_key, comment: id },
      };
    }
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
    const holder = blockRef.slice(0, blockRef.indexOf("#b-"));
    if (cut !== undefined) return blockAtCut(context, ref, holder, cut);
    const document = ref.item === undefined ? await resolveDocument(ref.owner, ref.id) : undefined;
    if (ref.owner.kind === "project" && ref.item !== undefined) await documentIdOf(ref);
    const askOfPart =
      ref.item?.kind === "ask"
        ? await client.getAsk(ref.item.id).catch((error: unknown) => {
            if (ref.owner.kind === "project") throw error;
            return undefined;
          })
        : undefined;
    if (ref.owner.kind === "project" && ref.item !== undefined) {
      if (ref.item.kind === "ask" && askOfPart !== undefined) {
        await refuseItemOffRef(input.tool, "ask", ref, blockRef, askOfPart.ask, () =>
          documentIdOf(ref)
        );
      } else if (ref.item.kind === "comment") {
        const { comment } = await client.getComment(ref.item.id);
        await refuseItemOffRef(input.tool, "comment", ref, blockRef, comment, () =>
          documentIdOf(ref)
        );
      }
    }
    const [incoming, outgoing, partOf, typed] = await Promise.all([
      client.getReferences({ to: blockRef }).catch(async (error: unknown) => {
        if (ref.pin === undefined && dispatchAnswered(error, 404)) {
          throw new Error(`No block ${ref.block} in ${holder}.${await deletedPostClause(ref)}`);
        }
        throw error;
      }),
      graphReferences(client, { from: blockRef }),
      askOfPart,
      document === undefined ? undefined : typedBlockOf(client, document.artifact.id, ref.block),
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
    const documents =
      cut === undefined
        ? await client.listProjectDocuments(projectOwner.project)
        : await client.listProjectArtifacts(projectOwner.project, true, cut);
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
        `Versions: ${"version_count" in artifact ? artifact.version_count : (artifact.versions ?? []).length}`,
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
  const referencesDirection = optionalString(args, "references");
  if (referencesDirection === "in" || referencesDirection === "out") {
    return mentionsViewRead(
      client,
      issueKey,
      referencesDirection,
      optionalNumber(args, "offset") ?? 0
    );
  }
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
  const [references, setOnPurposeIn, outgoing, agents, pictures, coverage] = await Promise.all([
    referencesPromise,
    edgesSetOnPurposeIn(client, issueRef, cut),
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
  return {
    text: issueSummary(
      read.issue,
      read.events,
      await readIssueReferences(client, read.issue.key, references, setOnPurposeIn, cut),
      pictures.lines,
      outgoing,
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
  const { client, resolveDocument, checkDocumentSelectors, input } = context;
  const blockID = ref.block ?? "";
  const missing = (clause = "") =>
    new Error(`No block ${blockID} in ${holder} at ${cut.asOf}.${clause}`);
  const orMissing = (error: unknown): never => {
    if (error instanceof DocumentNotFoundError) {
      throw missing(checkDocumentSelectors === undefined ? "" : ` ${error.message}`);
    }
    throw dispatchAnswered(error, 404) ? missing() : error;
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
  const parent =
    ref.owner.kind === "project" && item !== undefined
      ? await resolveDocument(ref.owner, ref.artifact).catch(orMissing)
      : undefined;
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
    if (parent !== undefined) {
      await refuseItemOffRef(
        input.tool,
        "ask",
        ref,
        stringArg(context.args, "ref"),
        ask,
        async () => parent.artifact.id
      );
    }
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
    if (parent !== undefined && item.kind === "comment") {
      await refuseItemOffRef(
        input.tool,
        "comment",
        ref,
        stringArg(context.args, "ref"),
        post,
        async () => parent.artifact.id
      );
    }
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
