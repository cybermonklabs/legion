import { ApiError, artifactVersionPath, isArtifactDeleted, isRefusal } from "../../api/client";
import { artifactAtAddress } from "../../api/issue-cache";
import type { ReferenceTargetsAnswer } from "../../api/queries";
import type {
  ArchitectureComponentRead,
  ArtifactText,
  ArtifactVersionContent,
  AskRead,
  CommentRead,
  DisplayTree,
  GraphReferences,
  IssueReferenceSummary,
  MessageRead,
} from "../../api/types";
import type { AgentText } from "./AgentName";
import { isDocumentBlock, itemOfBlock } from "./block-reference";
import type { MarkdownHeadline } from "./markdown-engine";
import { type AskPartType, type CitedPost, citedPostName, citesPost } from "./post-citation";
import { deletedLineText, editedName, type PostDeletion, postDeletion } from "./post-marks";
import type { ReferenceArtifact, ReferenceReads } from "./reference-target";
import {
  type DispatchReferenceRoute,
  issueOfRoute,
  issueOrDocumentTitle,
  type ReferencedArtifact,
  referencedArtifact,
} from "./routes";
import { referenceTargetKind } from "./target-id";

export interface ReferenceTarget {
  readonly title: string | undefined;
  readonly status: string | undefined;
  readonly cited: Pick<CitedPost, "author"> | undefined;
  readonly description: string | undefined;
  readonly deleted: PostDeletion | null;
  readonly edited: string | null;
  readonly descriptionTree: DisplayTree | undefined;
  readonly questionDocument: string | null | undefined;
  readonly picture: string | undefined;
  readonly missing: boolean;
  readonly refused: boolean;
  readonly known: boolean;
}

type ShownTarget = Omit<
  ReferenceTarget,
  "cited" | "deleted" | "edited" | "missing" | "known" | "questionDocument" | "refused" | "status"
>;

export interface ReferenceData {
  readonly issue: IssueReferenceSummary | undefined;
  readonly artifact: ReferenceArtifact | undefined;
  readonly markdown: string | undefined;
  readonly markdownTree: DisplayTree | undefined;
  readonly ask: AskRead | undefined;
  readonly comment: CommentRead | undefined;
  readonly message: MessageRead | undefined;
  readonly block: GraphReferences | undefined;
  readonly component: ArchitectureComponentRead | undefined;
  readonly sessionTitle: string | undefined;
  readonly sessionKnown: boolean;
  readonly personKnown: boolean;
  readonly roleKnown: boolean;
  readonly missing: boolean;
  readonly blockDeletion: PostDeletion | null;
  readonly documentDeletion: PostDeletion | null;
  readonly refused: boolean;
}

export function answeredNotFound(error: unknown): boolean {
  return error instanceof ApiError && error.status === 404;
}

export interface ReadAnswer<T> {
  readonly data: T | undefined;
  readonly error: unknown;
}

function blockGone(error: unknown): boolean {
  return error instanceof ApiError && error.status === 404 && error.code === "NOT_FOUND";
}

export function goneBlockPost(
  reads: ReferenceReads,
  block: ReadAnswer<GraphReferences> | undefined
): ReferenceReads["blockItem"] {
  return reads.postBlock && blockGone(block?.error) ? reads.blockItem : undefined;
}

export function referencedDocumentOf(
  reads: ReferenceReads,
  issue: ReadAnswer<IssueReferenceSummary> | undefined,
  projectDocument: ReadAnswer<ReferenceArtifact> | undefined,
  sessionArtifact: ReadAnswer<ReferenceArtifact> | undefined
): ReferenceArtifact | undefined {
  const { route } = reads;
  if (reads.document !== undefined) return projectDocument?.data;
  if (reads.sessionArtifact !== undefined) return sessionArtifact?.data;
  return route?.kind === "artifact"
    ? artifactAtAddress(issue?.data?.documents, route.slug)
    : undefined;
}

export interface PartyFacts {
  readonly missing: boolean;
  readonly roleKnown: boolean;
  readonly sessionKnown: boolean;
  readonly sessionTitle: string | undefined;
}

export interface ReferenceAnswers {
  readonly prefix: ReadAnswer<GraphReferences> | undefined;
  readonly block: ReadAnswer<GraphReferences> | undefined;
  readonly issue: ReadAnswer<IssueReferenceSummary> | undefined;
  readonly message: ReadAnswer<MessageRead> | undefined;
  readonly projectDocument: ReadAnswer<ReferenceArtifact> | undefined;
  readonly sessionArtifact: ReadAnswer<ReferenceArtifact> | undefined;
  readonly names: ReadAnswer<ReferenceTargetsAnswer> | undefined;
  readonly text: ReadAnswer<ArtifactText | ArtifactVersionContent> | undefined;
  readonly ask: ReadAnswer<AskRead> | undefined;
  readonly comment: ReadAnswer<CommentRead> | undefined;
  readonly architecture:
    | ReadAnswer<{ readonly components: readonly ArchitectureComponentRead[] | null }>
    | undefined;
  readonly people: ReadAnswer<readonly { readonly login: string }[]> | undefined;
}

export function referenceData(
  reads: ReferenceReads,
  answers: ReferenceAnswers,
  parties: PartyFacts
): ReferenceData {
  const { ask, architecture, block, comment, issue, message, names, people, text } = answers;
  const { route } = reads;
  const prefixError = answers.prefix?.error;
  const blockError =
    reads.documentBlock && isArtifactDeleted(prefixError) ? prefixError : block?.error;
  const blockOfDeletedDocument = isArtifactDeleted(blockError);
  const documentBlockDeletion =
    reads.documentBlock && blockOfDeletedDocument && blockError instanceof ApiError
      ? postDeletion({ deleted_at: blockError.deletedAt, deleted_by: blockError.deletedBy })
      : null;
  const gone = goneBlockPost(reads, block);
  const artifact = referencedDocumentOf(
    reads,
    issue,
    answers.projectDocument,
    answers.sessionArtifact
  );
  const namedDocument = names?.data?.targets[0];
  const documentDeletion =
    namedDocument?.kind === "artifact" && !namedDocument.gone ? postDeletion(namedDocument) : null;
  const blockData = blockGone(block?.error) || blockOfDeletedDocument ? undefined : block?.data;
  const component = (architecture?.data?.components ?? []).find(
    (candidate) => candidate.id === reads.component?.id
  );
  const personKnown =
    route?.kind === "person" && (people?.data ?? []).some((person) => person.login === route.login);
  const textRead = text?.data;
  const post =
    gone === undefined
      ? undefined
      : gone.kind === "comment"
        ? comment?.data?.comment
        : message?.data?.message;
  const blockDeletion =
    documentBlockDeletion ??
    (gone === undefined ? postDeletion(blockData?.node) : postDeletion(post));
  const blockMissing =
    (blockOfDeletedDocument && documentBlockDeletion === null) ||
    (answeredNotFound(block?.error) &&
      (gone === undefined || (post !== undefined && blockDeletion === null)));
  return {
    issue: issue?.data,
    artifact,
    markdown: textRead !== undefined && "markdown" in textRead ? textRead.markdown : undefined,
    markdownTree:
      textRead !== undefined && "markdown_tree" in textRead ? textRead.markdown_tree : undefined,
    ask: ask?.data,
    comment: comment?.data,
    message: message?.data,
    component,
    sessionTitle: parties.sessionTitle,
    sessionKnown: parties.sessionKnown,
    personKnown,
    roleKnown: parties.roleKnown,
    missing:
      parties.missing ||
      blockMissing ||
      [
        issue,
        message,
        answers.projectDocument,
        answers.sessionArtifact,
        ask,
        comment,
        architecture,
      ].some((read) => answeredNotFound(read?.error)) ||
      (reads.component !== undefined &&
        architecture?.data !== undefined &&
        component === undefined) ||
      (route?.kind === "artifact" &&
        issue?.data !== undefined &&
        artifact === undefined &&
        documentDeletion === null),
    block: blockData,
    blockDeletion,
    documentDeletion,
    refused:
      isRefusal(answers.prefix?.error) ||
      [block, ask, comment, message].some((read) => isRefusal(read?.error)),
  };
}

export function blockText(node: GraphReferences["node"]): string | undefined {
  return node.pin === undefined ? node.text : node.pin.text;
}

export function blockTextTree(node: GraphReferences["node"]): DisplayTree | undefined {
  return node.pin === undefined ? node.text_tree : node.pin.text_tree;
}

export interface AuthoredText {
  readonly text: string | undefined;
  readonly tree: DisplayTree | undefined;
}

const NO_AUTHORED_TEXT: AuthoredText = { text: undefined, tree: undefined };

export function authoredText(
  route: DispatchReferenceRoute | undefined,
  { ask, block, comment, message }: ReferenceData
): AuthoredText {
  switch (route === undefined ? undefined : referenceTargetKind(route)) {
    case "ask":
      return { text: ask?.ask.question, tree: ask?.ask.question_tree };
    case "comment":
      return { text: comment?.comment.body, tree: comment?.comment.body_tree };
    case "block":
      return block === undefined
        ? NO_AUTHORED_TEXT
        : { text: blockText(block.node), tree: blockTextTree(block.node) };
    case "message":
      return { text: message?.message.body, tree: message?.message.body_tree };
    default:
      return NO_AUTHORED_TEXT;
  }
}

export function referenceTarget(
  route: DispatchReferenceRoute | undefined,
  data: ReferenceData,
  own: AuthoredText,
  headline: MarkdownHeadline | undefined
): ReferenceTarget {
  const {
    artifact,
    ask,
    block,
    blockDeletion,
    comment,
    documentDeletion,
    component,
    issue,
    markdown,
    markdownTree,
    message,
    missing,
    personKnown,
    refused,
    roleKnown,
    sessionKnown,
    sessionTitle,
  } = data;
  const kind = route === undefined ? undefined : referenceTargetKind(route);
  const post =
    kind === "comment" ? comment?.comment : kind === "message" ? message?.message : undefined;
  const deleted =
    kind === "block" ? blockDeletion : kind === "document" ? documentDeletion : postDeletion(post);
  const edited = (kind === "block" ? block?.node.edited_at : post?.edited_at) ?? null;
  const author =
    kind === "ask" ? ask?.ask.author : kind === "block" ? block?.node.made_by?.[0] : post?.author;
  const cited =
    route === undefined || !citesPost(route) ? undefined : author === undefined ? {} : { author };
  const questionDocument =
    kind === "ask"
      ? ask?.ask.question_document
      : kind === "block"
        ? block?.node.parent?.question_document
        : post?.question_document;

  let shown: ShownTarget;
  if (kind === "message") {
    shown = {
      title: headline?.text,
      description: message?.message.body,
      descriptionTree: message?.message.body_tree,
      picture: undefined,
    };
  } else if (kind === "session") {
    shown = {
      title: sessionTitle,
      description: undefined,
      descriptionTree: undefined,
      picture: undefined,
    };
  } else if (kind === "component") {
    const prose =
      component !== undefined && component.prose.trim() !== "" ? component.prose : undefined;
    shown = {
      title: component?.title,
      description: prose,
      descriptionTree: prose === undefined ? undefined : component?.prose_tree,
      picture: undefined,
    };
  } else if (kind === "ask" || kind === "comment" || kind === "block") {
    shown = {
      title: headline?.text,
      description: headline?.cut === true ? own.text : undefined,
      descriptionTree: headline?.cut === true ? own.tree : undefined,
      picture: undefined,
    };
  } else if (route?.kind === "role") {
    shown = {
      title: roleKnown ? route.role : undefined,
      description: undefined,
      descriptionTree: undefined,
      picture: undefined,
    };
  } else if (route?.kind === "person") {
    shown = {
      title: personKnown ? route.login : undefined,
      description: undefined,
      descriptionTree: undefined,
      picture: undefined,
    };
  } else {
    const text = markdown !== undefined && markdown.trim() !== "" ? markdown : undefined;
    const named = route === undefined ? undefined : referencedArtifact(route);
    shown = {
      title: issueOrDocumentTitle(route, issue, artifact),
      description: text ?? (artifact === undefined ? issue?.status : undefined),
      descriptionTree: text === undefined ? undefined : markdownTree,
      picture: named === undefined ? undefined : picturePath(named, artifact),
    };
  }
  return {
    ...shown,
    cited,
    deleted,
    edited,
    missing,
    questionDocument,
    refused,
    known: kind === "session" && sessionKnown && sessionTitle === undefined,
    status: route !== undefined && issueOfRoute(route) !== undefined ? issue?.status : undefined,
  };
}

export function citedAskPart(
  route: DispatchReferenceRoute | undefined
): { readonly ask: string; readonly id: string } | undefined {
  const item = route === undefined ? undefined : itemOfBlock(route);
  return route !== undefined &&
    "block" in route &&
    route.block !== undefined &&
    item?.kind === "ask"
    ? { ask: item.id, id: route.block.id }
    : undefined;
}

export function citedPost(
  route: DispatchReferenceRoute | undefined,
  cited: Pick<CitedPost, "author"> | undefined,
  ask: AskRead | undefined,
  summary: Pick<ReferenceArtifact, "name"> | undefined
): CitedPost {
  const part = citedAskPart(route);
  const askPart = part === undefined ? undefined : askPartType(ask, part.id);
  const author = part !== undefined && askPart === undefined ? undefined : cited?.author;
  const documentName = summary?.name;
  return {
    ...(author === undefined ? {} : { author }),
    ...(askPart === undefined ? {} : { askPart }),
    ...(documentName === undefined ? {} : { documentName }),
  };
}

export function askPartType(ask: AskRead | undefined, part: string): AskPartType | undefined {
  if (ask === undefined) return undefined;
  if (ask.ask.answer?.id === part) return "answer";
  return (ask.ask.options ?? []).some((option) => option.id === part) ? "option" : "question";
}

export interface ReferenceLabel {
  readonly text: string | undefined;
  readonly deleted: boolean;
}

export function referenceLabel(
  route: DispatchReferenceRoute | undefined,
  target: Pick<ReferenceTarget, "deleted" | "edited" | "missing" | "refused" | "title">,
  cited: CitedPost,
  text: Pick<AgentText, "author" | "label">,
  address: boolean
): ReferenceLabel {
  const kind = route === undefined ? undefined : referenceTargetKind(route);
  if (route !== undefined && address && citesPost(route)) {
    if (target.missing || target.refused || (target.deleted !== null && kind === "block")) {
      return { deleted: false, text: undefined };
    }
    return {
      deleted: target.deleted !== null,
      text: citedPostName(route, cited, text, {
        deleted: target.deleted,
        edited: target.edited !== null,
      }),
    };
  }
  if (target.deleted !== null) {
    return kind === "comment" || kind === "message" || kind === "document" || isDocumentBlock(route)
      ? { deleted: true, text: deletedLineText(target.deleted, text) }
      : { deleted: false, text: undefined };
  }
  const title = target.title === "" ? undefined : target.title;
  return {
    deleted: false,
    text: title === undefined ? undefined : editedName(title, target.edited !== null),
  };
}

export function picturePath(
  named: ReferencedArtifact,
  artifact: Pick<ReferenceArtifact, "kind" | "latest_version"> | undefined
): string | undefined {
  const version = named.version ?? artifact?.latest_version;
  return artifact?.kind !== "image" || !version
    ? undefined
    : artifactVersionPath(named.owner, named.slug, version);
}
