import type {
  Actor,
  AskRead,
  CommentRead,
  DisplayTree,
  GraphReferences,
  IssueReferenceSummary,
} from "@legion/contracts";
import type { ArchitectureComponentRead } from "@legion/contracts/dispatch-api-v2";
import {
  type QueryClient,
  type QueryKey,
  QueryObserver,
  type QueryObserverBaseResult,
  type QueryObserverOptions,
  type QueryObserverResult,
  queryOptions,
} from "@tanstack/react-query";
import { useContext } from "react";
import { ApiError, api, isArtifactDeleted, isRefusal } from "../../api/client";
import { artifactAtAddress, primarySpec } from "../../api/issue-cache";
import { ASK_LOOKUP_KEY } from "../../api/item-refusals";
import {
  heldIssueQuery,
  issueCollaboratorsQuery,
  issueQueryToFetch,
  referenceTargetsQuery,
  usersQuery,
} from "../../api/queries";
import { useFailedRead } from "../../api/query-client";
import { artifactVersionUrl } from "../artifacts/version-address";
import { rowIdOf } from "../conversation-tree/row-id";
import { useMarginDrawer } from "../issue-page/margin-slot";
import { useAgentText } from "./AgentName";
import { EMPTY_AGENTS, registeredAgent, registeredTitle, useAgentRegistry } from "./agent-registry";
import { blockExcerpt, blockHeadline, isDocumentBlock, itemOfBlock } from "./block-reference";
import { knownSessionQuery } from "./known-sessions";
import {
  type MarkdownHeadline,
  plainHeadlineText,
  type ReferenceNaming,
  useMarkdownHeadline,
} from "./markdown-engine";
import { type IssueRoute, treeRowPath } from "./page-routes";
import { type AskPartType, type CitedPost, citedPostName, citesPost } from "./post-citation";
import { deletedLineText, editedName, type PostDeletion, postDeletion } from "./post-marks";
import { linkTitleMax } from "./reference-names";
import {
  agentArtifactQuery,
  agentReferenceArtifact,
  answeredNotFound,
  answerStillOut,
  architectureQuery,
  artifactTextQuery,
  blockQuery,
  blockReferenceOf,
  documentSummaryQuery,
  EVENT_FRESH,
  type FourSlotQuerySelection,
  issueSummaryQuery,
  REFERENCE_READ,
  type ReferenceArtifact,
  singleRead,
  summarySpec,
  useFourSlotReferenceQuery,
  useReferenceQuery,
  useWholeRouteRead,
} from "./reference-queries";
import { ReferenceReadsHeld } from "./reference-reads-held";
import { useHoldReadsTogether } from "./reference-reads-together";
import { RecordIssue, recordedRoles, roleHolders } from "./role-holders";
import {
  buildDispatchReference,
  type DispatchReferenceRoute,
  issueOfRoute,
  issueOrDocumentTitle,
  isTreeNodeRoute,
  type ReferencedArtifact,
  referencedArtifact,
  referenceHref,
} from "./routes";
import { referenceTargetKind } from "./target-id";
import { WHOLE_TEXT } from "./task-comments";
import { excerptSource, isSessionPost, type TextSource, textSourceOf } from "./text-references";
import { useTreeRowWords } from "./tree-row-words";

export function useNewIssuePageFreshness(): typeof EVENT_FRESH | undefined {
  return useMarginDrawer() === undefined ? undefined : EVENT_FRESH;
}

export function standsFailed(state: {
  readonly data: unknown;
  readonly errorUpdateCount: number;
}): boolean {
  return state.data === undefined && state.errorUpdateCount > 0;
}

export function useReadFailure(
  queryKey: QueryKey,
  read: Pick<QueryObserverBaseResult, "data" | "error" | "errorUpdateCount" | "isError">
): { readonly error: Error | null } | undefined {
  const failed = useFailedRead(queryKey);
  if (!read.isError && !standsFailed(read)) return undefined;
  return { error: failed?.error ?? read.error };
}

export interface ReferenceTarget {
  readonly title: string | undefined;
  readonly headline: MarkdownHeadline | undefined;
  readonly status: string | undefined;
  readonly cited: Pick<CitedPost, "author"> | undefined;
  readonly description: string | undefined;
  readonly deleted: PostDeletion | null;
  readonly edited: string | null;
  readonly descriptionTree: DisplayTree | undefined;
  readonly source: TextSource | undefined;
  readonly picture: string | undefined;
  readonly answered: boolean;
  readonly missing: boolean;
  readonly refused: boolean;
  readonly known: boolean;
}

type ShownTarget = Omit<
  ReferenceTarget,
  | "answered"
  | "cited"
  | "deleted"
  | "edited"
  | "missing"
  | "known"
  | "headline"
  | "refused"
  | "status"
  | "source"
>;

const TITLE_NAMING: ReferenceNaming = { names: new Map(), readsNone: true };

export const askQuery = (id: string | undefined) =>
  queryOptions({
    queryKey: [ASK_LOOKUP_KEY, id],
    queryFn: () => api.getAsk(id ?? ""),
    ...singleRead("/api/v1/asks/{id}", { id }),
  });

export const commentQuery = (id: string | undefined) =>
  queryOptions({
    queryKey: ["comment", id],
    queryFn: () => api.getComment(id ?? ""),
    ...singleRead("/api/v1/comments/{id}", { id }),
  });

const askReferenceQuery = (id: string | undefined) =>
  queryOptions({ ...askQuery(id), ...EVENT_FRESH });

const commentReferenceQuery = (id: string | undefined) =>
  queryOptions({ ...commentQuery(id), ...EVENT_FRESH });

export interface ReferenceData {
  readonly issue: IssueReferenceSummary | undefined;
  readonly artifact: ReferenceArtifact | undefined;
  readonly markdown: string | undefined;
  readonly markdownTree: DisplayTree | undefined;
  readonly ask: AskRead | undefined;
  readonly comment: CommentRead | undefined;
  readonly message: CommentRead | undefined;
  readonly block: GraphReferences | undefined;
  readonly component: ArchitectureComponentRead | undefined;
  readonly sessionTitle: string | undefined;
  readonly sessionKnown: boolean;
  readonly personKnown: boolean;
  readonly roleKnown: boolean;
  readonly answered: boolean;
  readonly missing: boolean;
  readonly blockDeletion: PostDeletion | null;
  readonly documentDeletion: PostDeletion | null;
  readonly refused: boolean;
}

export interface ReferenceReadOptions {
  readonly text: boolean;
}

export function prefetchReference(queryClient: QueryClient, route: DispatchReferenceRoute): void {
  const warmText = (
    artifact: Pick<ReferenceArtifact, "id" | "kind"> | undefined,
    version: number | undefined
  ) => {
    if (artifact?.kind === "doc") {
      void queryClient.prefetchQuery(artifactTextQuery(artifact.id, version));
    }
  };
  const block = blockReferenceOf(route);
  if (block !== undefined) {
    void queryClient.prefetchQuery(blockQuery(block));
    if (itemOfBlock(route) !== undefined) {
      return;
    }
    if (route.kind === "document") {
      void queryClient.prefetchQuery(documentSummaryQuery(route.project, route.slug));
    } else if ("key" in route) {
      void queryClient.prefetchQuery(issueSummaryQuery(route.key));
    }
    return;
  }
  switch (route.kind) {
    case "agent-artifact": {
      const query = agentArtifactQuery(route.session, route.slug);
      void queryClient.prefetchQuery(query).then(() => {
        const artifact = queryClient.getQueryData(query.queryKey);
        warmText(
          artifact === undefined ? undefined : agentReferenceArtifact(artifact),
          route.version
        );
      });
      return;
    }
    case "message":
      void queryClient.prefetchQuery(commentReferenceQuery(route.id));
      return;
    case "ask":
      void queryClient.prefetchQuery(askReferenceQuery(route.id));
      return;
    case "comment":
      void queryClient.prefetchQuery(commentReferenceQuery(route.id));
      return;
    case "document": {
      if (route.item?.kind === "ask") {
        void queryClient.prefetchQuery(askReferenceQuery(route.item.id));
        return;
      }
      if (route.item?.kind === "comment") {
        void queryClient.prefetchQuery(commentReferenceQuery(route.item.id));
        return;
      }
      const query = documentSummaryQuery(route.project, route.slug);
      void queryClient
        .prefetchQuery(query)
        .then(() => warmText(queryClient.getQueryData(query.queryKey), route.version));
      return;
    }
    case "artifact": {
      const query = issueSummaryQuery(route.key);
      void queryClient.prefetchQuery(query).then(() => {
        warmText(
          artifactAtAddress(queryClient.getQueryData(query.queryKey)?.documents, route.slug),
          route.version
        );
      });
      return;
    }
    case "agent-session":
    case "role":
    case "person":
      return;
    case "component":
      void queryClient.prefetchQuery(architectureQuery(route.project));
      return;
    case "requirement":
    case "check":
      return;
    default: {
      const held = heldIssueQuery(queryClient, route.key);
      warmText(primarySpec(queryClient.getQueryData(held.queryKey)), undefined);
      void queryClient.prefetchQuery(issueQueryToFetch(queryClient, route.key)).then(() => {
        const latest = heldIssueQuery(queryClient, route.key);
        warmText(primarySpec(queryClient.getQueryData(latest.queryKey)), undefined);
      });
    }
  }
}

export function useReferenceData(
  given: DispatchReferenceRoute | undefined,
  options: ReferenceReadOptions
): ReferenceData {
  const whole = useWholeRouteRead(given, REFERENCE_READ);
  const route = whole.route;
  const blockReference = blockReferenceOf(route);
  const blockItem = route === undefined ? undefined : itemOfBlock(route);
  const record = blockItem !== undefined ? undefined : route;
  const issueRoute =
    route === undefined || !("key" in route) || blockReference !== undefined ? undefined : route;
  const summaryKey =
    issueRoute === undefined ||
    issueRoute.kind === "ask" ||
    issueRoute.kind === "comment" ||
    issueRoute.kind === "message"
      ? undefined
      : issueRoute.key;
  const document =
    route?.kind === "document" && route.item === undefined && blockReference === undefined
      ? route
      : undefined;
  const agentArtifact = route?.kind === "agent-artifact" ? route : undefined;
  const block = useReferenceQuery(
    blockReference === undefined ? undefined : blockQuery(blockReference)
  );
  const blockNotFound =
    block?.error instanceof ApiError &&
    block.error.status === 404 &&
    block.error.code === "NOT_FOUND";
  const documentBlock = isDocumentBlock(given);
  const prefixError = whole.resolution.error;
  const blockError = documentBlock && isArtifactDeleted(prefixError) ? prefixError : block?.error;
  const blockOfDeletedDocument = isArtifactDeleted(blockError);
  const documentBlockDeletion =
    documentBlock && blockOfDeletedDocument && blockError instanceof ApiError
      ? postDeletion({ deleted_at: blockError.deletedAt, deleted_by: blockError.deletedBy })
      : null;
  const postBlock = blockItem !== undefined && blockItem.kind !== "ask";
  const goneBlockPost = blockNotFound && postBlock ? blockItem : undefined;
  const held = useContext(ReferenceReadsHeld);
  useHoldReadsTogether(!held && postBlock && answerStillOut(block));
  const message =
    record?.kind === "message"
      ? record
      : goneBlockPost?.kind === "message" && route?.kind === "message"
        ? route
        : undefined;
  const version =
    route?.kind === "artifact" || route?.kind === "document" || route?.kind === "agent-artifact"
      ? route.version
      : undefined;
  const askId =
    record?.kind === "ask"
      ? record.id
      : record?.kind === "document" && record.item?.kind === "ask"
        ? record.item.id
        : undefined;
  const commentId =
    record?.kind === "comment"
      ? record.id
      : record?.kind === "document" && record.item?.kind === "comment"
        ? record.item.id
        : goneBlockPost?.kind === "comment"
          ? goneBlockPost.id
          : undefined;
  const issueSummary = summaryKey === undefined ? undefined : issueSummaryQuery(summaryKey);
  const documentSummary =
    document === undefined ? undefined : documentSummaryQuery(document.project, document.slug);
  const selection: FourSlotQuerySelection | undefined =
    issueSummary !== undefined
      ? { slot: "issue", options: issueSummary }
      : message !== undefined
        ? {
            slot: "messageQueryResult",
            options: commentReferenceQuery(message.id),
          }
        : documentSummary !== undefined
          ? { slot: "projectDocument", options: documentSummary }
          : agentArtifact !== undefined
            ? {
                slot: "sessionArtifact",
                options: {
                  ...agentArtifactQuery(agentArtifact.session, agentArtifact.slug),
                  select: agentReferenceArtifact,
                },
              }
            : undefined;
  const selected = useFourSlotReferenceQuery(selection);
  const issue = selected?.slot === "issue" ? selected.result : undefined;
  const messageQueryResult = selected?.slot === "messageQueryResult" ? selected.result : undefined;
  const projectDocument = selected?.slot === "projectDocument" ? selected.result : undefined;
  const sessionArtifact = selected?.slot === "sessionArtifact" ? selected.result : undefined;
  const artifact: ReferenceArtifact | undefined =
    document !== undefined
      ? projectDocument?.data
      : agentArtifact !== undefined
        ? sessionArtifact?.data
        : route?.kind === "artifact"
          ? artifactAtAddress(issue?.data?.documents, route.slug)
          : undefined;
  const absentDocument =
    route?.kind === "artifact" && issue?.data !== undefined && artifact === undefined
      ? route
      : document !== undefined && isArtifactDeleted(projectDocument?.error)
        ? document
        : undefined;
  const awaitedSummary = (route?.kind === "artifact" ? issueSummary : documentSummary)?.meta
    ?.referenceRead;
  useHoldReadsTogether(
    !held &&
      ((route?.kind === "artifact" && answerStillOut(issue)) || answerStillOut(projectDocument)),
    typeof awaitedSummary === "string" ? awaitedSummary : undefined
  );
  const absentAddress =
    absentDocument === undefined
      ? undefined
      : buildDispatchReference({ ...absentDocument, version: undefined });
  const names = useReferenceQuery(
    absentAddress === undefined
      ? undefined
      : {
          ...referenceTargetsQuery([absentAddress]),
          ...singleRead("/api/v1/reference-targets", {}, { ref: absentAddress }),
          ...EVENT_FRESH,
        }
  );
  const namedDocument = names?.data?.targets[0];
  const documentDeletion =
    namedDocument?.kind === "artifact" && !namedDocument.gone ? postDeletion(namedDocument) : null;
  const text = useReferenceQuery(
    options.text && artifact?.kind === "doc" ? artifactTextQuery(artifact.id, version) : undefined
  );
  const ask = useReferenceQuery(askId === undefined ? undefined : askReferenceQuery(askId));
  const comment = useReferenceQuery(
    commentId === undefined ? undefined : commentReferenceQuery(commentId)
  );
  const blockData = blockNotFound || blockOfDeletedDocument ? undefined : block?.data;
  const componentRoute = route?.kind === "component" ? route : undefined;
  const architecture = useReferenceQuery(
    componentRoute === undefined ? undefined : architectureQuery(componentRoute.project)
  );
  const component = (architecture?.data?.components ?? []).find(
    (candidate) => candidate.id === componentRoute?.id
  );
  const sessionRoute = route?.kind === "agent-session" ? route : undefined;
  const roleRoute = route?.kind === "role" ? route : undefined;
  const registry = useAgentRegistry(
    { roles: [roleRoute?.role], sessions: [sessionRoute?.session] },
    sessionRoute !== undefined || roleRoute !== undefined
  );
  const listed =
    sessionRoute === undefined ? undefined : registeredAgent(registry.rows, sessionRoute.session);
  const unlisted =
    sessionRoute !== undefined && registry.rows !== undefined && listed === undefined;
  const recorded = useReferenceQuery(
    unlisted ? knownSessionQuery(sessionRoute.session) : undefined
  );
  const listedTitle =
    sessionRoute === undefined ? undefined : registeredTitle(registry.rows, sessionRoute.session);
  const recordIssue = useContext(RecordIssue);
  const roleHeld =
    roleRoute !== undefined && roleHolders(registry.rows ?? EMPTY_AGENTS).has(roleRoute.role);
  const roleUnheld = roleRoute !== undefined && registry.known && !roleHeld;
  const collaborators = useReferenceQuery(
    roleUnheld && recordIssue !== undefined ? issueCollaboratorsQuery(recordIssue) : undefined
  );
  const roleKnown =
    roleHeld ||
    (roleRoute !== undefined && recordedRoles(collaborators?.data?.agents).has(roleRoute.role));
  const roleUnknown =
    roleUnheld &&
    !roleKnown &&
    (collaborators === undefined ||
      collaborators.data?.legion_registry === "ok" ||
      answeredNotFound(collaborators.error));
  const personRoute = route?.kind === "person" ? route : undefined;
  const people = useReferenceQuery(personRoute === undefined ? undefined : usersQuery());
  const personKnown =
    personRoute !== undefined &&
    (people?.data ?? []).some((person) => person.login === personRoute.login);
  const textRead = text?.data;
  const post =
    goneBlockPost === undefined
      ? undefined
      : goneBlockPost.kind === "comment"
        ? comment?.data?.comment
        : messageQueryResult?.data?.comment;
  const blockDeletion =
    documentBlockDeletion ??
    (goneBlockPost === undefined ? postDeletion(blockData?.node) : postDeletion(post));
  const blockMissing =
    (blockOfDeletedDocument && documentBlockDeletion === null) ||
    (answeredNotFound(block?.error) &&
      (goneBlockPost === undefined || (post !== undefined && blockDeletion === null)));
  const recordReads = [
    issue,
    messageQueryResult,
    projectDocument,
    sessionArtifact,
    ask,
    comment,
    architecture,
  ];
  return {
    issue: issue?.data,
    artifact,
    markdown: textRead !== undefined && "markdown" in textRead ? textRead.markdown : undefined,
    markdownTree:
      textRead !== undefined && "markdown_tree" in textRead ? textRead.markdown_tree : undefined,
    ask: ask?.data,
    comment: comment?.data,
    message: messageQueryResult?.data,
    component,
    sessionTitle: listedTitle ?? recorded?.data?.title,
    sessionKnown: listed !== undefined || recorded?.data?.known === true,
    personKnown,
    roleKnown,
    answered: [...recordReads, block, collaborators, people].some(
      (read) => read?.data !== undefined
    ),
    missing:
      (unlisted && recorded?.data?.known === false) ||
      roleUnknown ||
      blockMissing ||
      recordReads.some((read) => answeredNotFound(read?.error)) ||
      (componentRoute !== undefined &&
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
      (whole.prefix !== undefined && isRefusal(whole.resolution.error)) ||
      [block, ask, comment, messageQueryResult].some((read) => isRefusal(read?.error)),
  };
}

export function blockText(node: GraphReferences["node"]): string | undefined {
  return blockExcerpt(node.pin ?? node).markdown;
}

export function blockTextTree(node: GraphReferences["node"]): DisplayTree | undefined {
  return blockExcerpt(node.pin ?? node).tree;
}

export function useReferenceHeadline(
  route: DispatchReferenceRoute | undefined,
  tree: DisplayTree | undefined,
  markdown: string | undefined,
  source?: TextSource
) {
  return useMarkdownHeadline(
    blockHeadline(route, tree, markdown).tree,
    linkTitleMax(route),
    WHOLE_TEXT,
    blockHeadline(route, tree, markdown).markdown,
    TITLE_NAMING,
    false,
    isSessionPost(source)
  );
}

function targetTextSource(
  route: DispatchReferenceRoute | undefined,
  questionDocument: string | null | undefined,
  authorKind: Actor["kind"] | undefined
): TextSource | undefined {
  if (route?.kind === "ask" || route?.kind === "comment" || route?.kind === "message") {
    return textSourceOf(route.kind, route.id, route.key, questionDocument, authorKind);
  }
  return route?.kind === "document" && route.item !== undefined
    ? textSourceOf(route.item.kind, route.item.id, undefined, questionDocument)
    : undefined;
}

export function useReferenceTarget(
  route: DispatchReferenceRoute | undefined,
  options: ReferenceReadOptions
): ReferenceTarget {
  const {
    answered,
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
  } = useReferenceData(route, options);
  const kind = route === undefined ? undefined : referenceTargetKind(route);
  const treeWords = useTreeRowWords(
    route === undefined || (route.kind !== "requirement" && route.kind !== "check")
      ? undefined
      : buildDispatchReference(route)
  );
  const treeNode = useTreeNodeNamed(route);
  let authored: string | undefined;
  let authoredTree: DisplayTree | undefined;
  switch (kind) {
    case "ask":
      authored = ask?.ask.question;
      authoredTree = ask?.ask.question_tree;
      break;
    case "comment":
      authored = comment?.comment.body;
      authoredTree = comment?.comment.body_tree;
      break;
    case "block":
      authored = block === undefined ? undefined : blockText(block.node);
      authoredTree = block === undefined ? undefined : blockTextTree(block.node);
      break;
    case "message":
      authored = message?.comment.body;
      authoredTree = message?.comment.body_tree;
      break;
  }
  const post =
    kind === "comment" ? comment?.comment : kind === "message" ? message?.comment : undefined;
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
  const blockSource = block === undefined ? undefined : excerptSource(block.node);
  const source = targetTextSource(
    route,
    questionDocument,
    kind === "block" ? blockSource?.authorKind : author?.kind
  );
  const headline = useReferenceHeadline(
    route,
    authoredTree,
    authored,
    options.text ? source : undefined
  );
  const wordsPending = headline === undefined && (authoredTree !== undefined || !!authored);

  let shown: ShownTarget;
  if (kind === "message") {
    shown = {
      title: plainHeadlineText(headline),
      description: message?.comment.body,
      descriptionTree: message?.comment.body_tree,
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
      title: plainHeadlineText(headline),
      description: headline?.cut === true ? authored : undefined,
      descriptionTree: headline?.cut === true ? authoredTree : undefined,
      picture: undefined,
    };
  } else if (kind === "requirement" || kind === "check") {
    shown = {
      title: treeWords ?? (treeNode?.gone === false ? treeNode.name : undefined),
      description: undefined,
      descriptionTree: undefined,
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
      picture:
        named === undefined || artifact?.kind !== "image"
          ? undefined
          : picturePath(named, artifact),
    };
  }
  return {
    ...shown,
    answered: answered && !wordsPending,
    cited,
    deleted,
    edited,
    headline,
    missing: missing || treeNode?.gone === true,
    source,
    refused,
    known: kind === "session" && sessionKnown && sessionTitle === undefined,
    status: route !== undefined && issueOfRoute(route) !== undefined ? issue?.status : undefined,
  };
}

function useCitedPost(
  route: DispatchReferenceRoute | undefined,
  cited: Pick<CitedPost, "author"> | undefined
): CitedPost {
  const item = route === undefined ? undefined : itemOfBlock(route);
  const part =
    route !== undefined && "block" in route && route.block !== undefined && item?.kind === "ask"
      ? { ask: item.id, id: route.block.id }
      : undefined;
  const owner = route?.kind === "document" && route.item !== undefined ? route : undefined;
  const ask = useReferenceQuery(part === undefined ? undefined : askReferenceQuery(part.ask));
  const summary = useReferenceQuery(
    owner === undefined ? undefined : documentSummaryQuery(owner.project, owner.slug)
  );
  const askPart = part === undefined ? undefined : askPartType(ask?.data, part.id);
  const author = part !== undefined && askPart === undefined ? undefined : cited?.author;
  const documentName = summary?.data?.name;
  return {
    ...(author === undefined ? {} : { author }),
    ...(askPart === undefined ? {} : { askPart }),
    ...(documentName === undefined ? {} : { documentName }),
  };
}

function askPartType(ask: AskRead | undefined, part: string): AskPartType | undefined {
  if (ask === undefined) return undefined;
  if (ask.ask.answer?.id === part) return "answer";
  return (ask.ask.options ?? []).some((option) => option.id === part) ? "option" : "question";
}

export interface ReferenceLabel {
  readonly text: string | undefined;
  readonly deleted: boolean;
}

export function useReferenceLabel(
  route: DispatchReferenceRoute | undefined,
  target: Pick<ReferenceTarget, "cited" | "deleted" | "edited" | "missing" | "refused" | "title">,
  address: boolean
): ReferenceLabel {
  const cites = address && citesPost(route);
  const cited = useCitedPost(
    useWholeRouteRead(cites ? route : undefined, REFERENCE_READ).route,
    target.cited
  );
  const kind = route === undefined ? undefined : referenceTargetKind(route);
  const agentText = useAgentText(
    cited.author,
    target.deleted?.by,
    target.missing,
    target.refused,
    cites,
    kind
  );
  if (route !== undefined && cites) {
    if (target.missing || target.refused || (target.deleted !== null && kind === "block")) {
      return { deleted: false, text: undefined };
    }
    return {
      deleted: target.deleted !== null,
      text: citedPostName(route, cited, agentText, {
        deleted: target.deleted,
        edited: target.edited !== null,
      }),
    };
  }
  if (target.deleted !== null) {
    return kind === "comment" || kind === "message" || kind === "document" || isDocumentBlock(route)
      ? { deleted: true, text: deletedLineText(target.deleted, agentText) }
      : { deleted: false, text: undefined };
  }
  const title = target.title === "" ? undefined : target.title;
  return {
    deleted: false,
    text: title === undefined ? undefined : editedName(title, target.edited !== null),
  };
}

function picturePath(
  named: ReferencedArtifact,
  artifact: Pick<ReferenceArtifact, "id" | "kind" | "latest_version"> | undefined
): string | undefined {
  const version =
    named.version ?? (artifact?.kind === "image" ? artifact.latest_version : undefined);
  return artifact === undefined || !version ? undefined : artifactVersionUrl(artifact.id, version);
}

export function usePicturePath(route: DispatchReferenceRoute): string | undefined {
  const named = referencedArtifact(route);
  const { artifact } = useReferenceData(named === undefined ? undefined : route, { text: false });
  return named === undefined ? undefined : picturePath(named, artifact);
}

function observePicturePath<TData, TKey extends QueryKey>(
  queryClient: QueryClient,
  options: QueryObserverOptions<TData, Error, TData, TData, TKey>,
  artifactOf: (data: TData) => ReferenceArtifact | undefined,
  named: ReferencedArtifact,
  onPicture: (path: string | undefined) => void
): () => void {
  const observer = new QueryObserver(queryClient, { ...options, ...REFERENCE_READ });
  const report = (result: QueryObserverResult<TData, Error>) =>
    onPicture(result.data === undefined ? undefined : picturePath(named, artifactOf(result.data)));
  const unsubscribe = observer.subscribe(report);
  report(observer.getCurrentResult());
  return unsubscribe;
}

export function watchPicturePath(
  queryClient: QueryClient,
  route: DispatchReferenceRoute,
  onPicture: (path: string | undefined) => void
): () => void {
  const named = referencedArtifact(route);
  if (named !== undefined && route.kind === "document") {
    return observePicturePath(
      queryClient,
      documentSummaryQuery(route.project, route.slug),
      (summary) => summary,
      named,
      onPicture
    );
  }
  if (named !== undefined && route.kind === "agent-artifact") {
    return observePicturePath(
      queryClient,
      agentArtifactQuery(route.session, route.slug),
      agentReferenceArtifact,
      named,
      onPicture
    );
  }
  if (named !== undefined && route.kind === "artifact") {
    return observePicturePath(
      queryClient,
      issueSummaryQuery(route.key),
      (summary) => artifactAtAddress(summary.documents, route.slug),
      named,
      onPicture
    );
  }
  onPicture(undefined);
  return () => {};
}

export async function fetchArtifactID(
  queryClient: QueryClient,
  route: DispatchReferenceRoute
): Promise<string | undefined> {
  switch (route.kind) {
    case "artifact": {
      const issue = await queryClient.fetchQuery(issueSummaryQuery(route.key));
      return artifactAtAddress(issue.documents, route.slug)?.id;
    }
    case "document":
      return (await queryClient.fetchQuery(documentSummaryQuery(route.project, route.slug))).id;
    case "agent-artifact":
      return (await queryClient.fetchQuery(agentArtifactQuery(route.session, route.slug))).id;
    default:
      return undefined;
  }
}

export function needsSpecSlug(
  route: DispatchReferenceRoute
): route is Extract<IssueRoute, { kind: "spec" }> & { block: { id: string; pin: string } } {
  return route.kind === "spec" && route.block?.pin !== undefined;
}

export function useReferenceHref(route: DispatchReferenceRoute | undefined): string | undefined {
  const specKey = route !== undefined && needsSpecSlug(route) ? route.key : undefined;
  const issue = useReferenceQuery(specKey === undefined ? undefined : issueSummaryQuery(specKey));
  const treeNode = useTreeNodeNamed(route);
  if (isTreeNodeRoute(route)) {
    return treeNode?.issue === undefined
      ? undefined
      : treeRowPath(treeNode.issue, rowIdOf(route.kind, route.id));
  }
  return route === undefined ? undefined : referenceHref(route, summarySpec(issue?.data)?.slug);
}

function useTreeNodeNamed(route: DispatchReferenceRoute | undefined) {
  const address = isTreeNodeRoute(route) ? buildDispatchReference(route) : undefined;
  const asked = useTreeRowWords(address) === undefined ? address : undefined;
  const names = useReferenceQuery(
    asked === undefined
      ? undefined
      : {
          ...referenceTargetsQuery([asked]),
          ...singleRead("/api/v1/reference-targets", {}, { ref: asked }),
          ...EVENT_FRESH,
        }
  );
  return names?.data?.targets.find((target) => target.ref === asked);
}

export async function fetchReferenceHref(
  queryClient: QueryClient,
  route: DispatchReferenceRoute,
  { strictPin = false } = {}
): Promise<string | undefined> {
  if (!needsSpecSlug(route)) {
    return referenceHref(route);
  }
  const issue = await queryClient.fetchQuery(issueSummaryQuery(route.key)).catch(() => undefined);
  const slug = summarySpec(issue)?.slug;
  return strictPin && slug === undefined ? undefined : referenceHref(route, slug);
}
