import { mentionDrawn } from "@legion/contracts/dispatch-mentions";
import type { QueryClient } from "@tanstack/react-query";

import { ApiError, isArtifactDeleted, isRefusal } from "../../api/client";
import { artifactAtAddress } from "../../api/issue-cache";
import { usersQuery } from "../../api/queries";
import type { Actor } from "../../api/types";
import { itemOfBlock, routeItem } from "./block-reference";
import {
  headlineOf,
  loadedEngine,
  type ReferenceName,
  type ReferenceNameLookup,
  type ReferenceNaming,
} from "./markdown-engine";
import type { IssueRoute } from "./page-routes";
import { type AskPartType, citedPostName, citesPost } from "./post-citation";
import { deletedLineText, editedName, type PostDeletion, postDeletion } from "./post-marks";
import { linkTitleMax, NAMES_TEXT } from "./reference-names";
import {
  agentArtifactQuery,
  answeredNotFound,
  architectureQuery,
  askPartType,
  askQuery,
  blockQuery,
  blockTextTree,
  commentQuery,
  documentSummaryQuery,
  issueSummaryQuery,
  messageQuery,
  referencesQuery,
  resolvedPrefixItems,
} from "./reference-target";
import {
  buildDispatchReference,
  type DispatchReferenceRoute,
  issueOfRoute,
  issueOrDocumentTitle,
  parseNodeReference,
  shortForm,
} from "./routes";
import { WHOLE_TEXT } from "./task-comments";
import { prefixReference, routeWithWholeIds } from "./text-references";

/**
 * The names a held turn draws its references by (`heldWords`), read from the page's query cache
 * as it stands, with no read and no subscription, by the rule a settled turn's full form names
 * each by (`RefLink`, through `useReferenceTarget` and `useReferenceLabel`), from the reads it
 * names them from, under their own keys:
 *
 * - an issue, by its own address or a tab of its page, as its key once its summary is cached
 *   (`standingName`); its spec, and every other address of it that names no post, by the issue's
 *   title; a document of the issue by the name its summary lists it under;
 * - a project document by its summary's name, an agent conversation's artifact by its own, a
 *   component by the title its project's architecture gives it, and a person by their login once
 *   the cached list of people holds it, a mention of them as the mention sign and the login;
 * - a post written as its address - a comment, an ask, a part of an ask, a message, or a block of
 *   a comment or a message - by its citation (`citedPostName`), which needs no read: its issue's
 *   key or its document's name and its kind, then its maker, its edit and its delete as far as
 *   its cached read says them;
 * - a block of a document by the headline of its text, drawn from the reading its read carries.
 *
 * A read Dispatch answered with its target's absence names nothing, as it turns the full form's
 * link into its words; a read whose refresh failed otherwise keeps the answer it holds, which the
 * full form goes on drawing. What the full form names from the agent registry, which holds its
 * names outside the query cache, keeps the words its author wrote: a session and a mention of
 * it, a role, and a post or a block whose maker or deleter is a session. So does a deleted
 * document, which the full form names by a read of the deletion its summary leaves out, and a
 * block whose read carries no reading of its text, which the full form would parse.
 */
export function cachedReferenceNames(client: QueryClient): ReferenceNameLookup {
  return { get: (reference) => cachedName(client, reference) };
}

function cachedName(client: QueryClient, reference: string): ReferenceName | undefined {
  const route = parseNodeReference(reference);
  if (route === undefined) return undefined;
  if (citesPost(route)) {
    // Only a post's address reads as its citation; a `#id` points at an ask by its question,
    // which a held turn never reads, as it names no document's questions.
    const name = postName(client, route);
    return name === undefined ? undefined : { mention: undefined, name, pointer: undefined };
  }
  const name = targetName(client, route);
  if (name === undefined) return undefined;
  const mention =
    route.kind === "person"
      ? mentionDrawn({ known: false, title: name }, shortForm(route))
      : undefined;
  return { mention, name, pointer: name };
}

/** A title the full form reads: an empty one is no title, and the words written stand. */
function named(title: string | undefined): string | undefined {
  return title === "" ? undefined : title;
}

/** What a reference to anything but a post reads as (`useReferenceLabel`'s title). */
function targetName(client: QueryClient, route: DispatchReferenceRoute): string | undefined {
  if ("block" in route && route.block !== undefined) return documentBlockName(client, route);
  switch (route.kind) {
    case "agent-session":
    case "role":
      return undefined;
    case "person":
      return client
        .getQueryData(usersQuery().queryKey)
        ?.some((person) => person.login === route.login)
        ? route.login
        : undefined;
    case "component": {
      const read = client.getQueryState(architectureQuery(route.project).queryKey);
      if (answeredNotFound(read?.error)) return undefined;
      return named((read?.data?.components ?? []).find(({ id }) => id === route.id)?.title);
    }
    case "agent-artifact": {
      const read = client.getQueryState(agentArtifactQuery(route.session, route.slug).queryKey);
      return answeredNotFound(read?.error) ? undefined : named(read?.data?.name);
    }
    case "document": {
      const read = client.getQueryState(documentSummaryQuery(route.project, route.slug).queryKey);
      return answeredNotFound(read?.error) || isArtifactDeleted(read?.error)
        ? undefined
        : named(read?.data?.name);
    }
    default:
      return issueName(client, route);
  }
}

/** What an address of an issue that names no post reads as, from the issue's summary: the issue
 *  itself and a tab of its page by its title, which the projection draws as the key alone, as the
 *  full form draws the key whatever the title says; its spec and any other page of it by the
 *  title; a document of it by the name the summary lists it under, and one the summary does not
 *  list, missing or deleted, by none. */
function issueName(client: QueryClient, route: IssueRoute): string | undefined {
  const read = client.getQueryState(issueSummaryQuery(route.key).queryKey);
  const summary = read?.data;
  if (summary === undefined || answeredNotFound(read?.error)) return undefined;
  const document =
    route.kind === "artifact" ? artifactAtAddress(summary.documents, route.slug) : undefined;
  const title = issueOrDocumentTitle(route, summary, document);
  return issueOfRoute(route) === undefined ? named(title) : title;
}

/** How a title reads the references in the text it is cut from: as none, a name inside a name
 *  resolving nothing (`reference-target.ts`'s `TITLE_NAMING`). */
const TITLE_NAMING: ReferenceNaming = { names: new Map(), readsNone: true };

/** What a block of a document reads as: the headline of its text, drawn from the reading its
 *  read carries, ` · edited` after it once edited; the deleted line once its document is
 *  deleted, which the read's refusal names; none while its read is out, where it is gone, or
 *  where the read carries no reading of its text, or before the engine that draws one loads. */
function documentBlockName(client: QueryClient, route: DispatchReferenceRoute): string | undefined {
  const whole = wholeRoute(client, route);
  const read =
    whole.route === undefined
      ? undefined
      : client.getQueryState(blockQuery(buildDispatchReference(whole.route)).queryKey);
  const error = isArtifactDeleted(whole.error) ? whole.error : read?.error;
  if (isArtifactDeleted(error)) {
    const deletion =
      error instanceof ApiError
        ? postDeletion({ deleted_at: error.deletedAt, deleted_by: error.deletedBy })
        : null;
    return deletion === null ? undefined : deletedLine(deletion);
  }
  const node = read?.data?.node;
  if (node === undefined || answeredNotFound(error)) return undefined;
  const deletion = postDeletion(node);
  if (deletion !== null) return deletedLine(deletion);
  const tree = blockTextTree(node);
  const document = tree === undefined ? undefined : loadedEngine()?.draw(tree);
  if (document === undefined) return undefined;
  const title = headlineOf(document, linkTitleMax(route), TITLE_NAMING, false, WHOLE_TEXT).text;
  return named(editedName(title, (node.edited_at ?? null) !== null));
}

/** The deleted line's words (`deletedLineText`), but where a session deleted it, whom only the
 *  agent registry names. */
function deletedLine(deletion: PostDeletion): string | undefined {
  return deletion.by?.kind === "session" ? undefined : deletedLineText(deletion, NAMES_TEXT);
}

/** `route` with every id it writes short written whole by the graph read the page holds for
 *  them, undefined until that read names each, and that read's error (`useWholeRouteRead`). */
function wholeRoute(
  client: QueryClient,
  route: DispatchReferenceRoute
): { route: DispatchReferenceRoute | undefined; error: unknown } {
  const prefix = prefixReference(route);
  if (prefix === undefined) return { error: undefined, route };
  const read = client.getQueryState(referencesQuery(prefix).queryKey);
  return { error: read?.error, route: routeWithWholeIds(route, resolvedPrefixItems(read?.data)) };
}

/** What a post's citation says of it beyond its address, as far as its cached reads say it. */
interface CitedFacts {
  readonly author?: Actor;
  readonly askPart?: AskPartType;
  readonly documentName?: string;
  readonly deleted: PostDeletion | null;
  readonly edited: boolean;
}

/** A post's citation (`useReferenceLabel`), or none where Dispatch refused or answered missing a
 *  read of it, where it is a block of a deleted post, and where a session made or deleted it. */
function postName(client: QueryClient, route: DispatchReferenceRoute): string | undefined {
  const whole = wholeRoute(client, route);
  if (isRefusal(whole.error)) return undefined;
  const cited: CitedFacts | undefined =
    whole.route === undefined ? { deleted: null, edited: false } : citedFacts(client, whole.route);
  if (
    cited === undefined ||
    cited.author?.kind === "session" ||
    cited.deleted?.by?.kind === "session"
  ) {
    return undefined;
  }
  return citedPostName(route, cited, NAMES_TEXT, { deleted: cited.deleted, edited: cited.edited });
}

/** What the reads of the post `route` names with every id whole say for its citation
 *  (`useReferenceData`, `useCitedPost`): a block of a post by its own read, and the type of a
 *  part of an ask by the ask's; a whole post by its own read; an item of a project document with
 *  its document's name. */
function citedFacts(client: QueryClient, route: DispatchReferenceRoute): CitedFacts | undefined {
  const documentName =
    route.kind === "document" && route.item !== undefined
      ? client.getQueryData(documentSummaryQuery(route.project, route.slug).queryKey)?.name
      : undefined;
  const item = itemOfBlock(route);
  if (item !== undefined && "block" in route && route.block !== undefined) {
    const read = client.getQueryState(blockQuery(buildDispatchReference(route)).queryKey);
    const node = read?.data?.node;
    if (isRefusal(read?.error) || postDeletion(node) !== null) return undefined;
    const askPart =
      item.kind === "ask"
        ? askPartType(client.getQueryData(askQuery(item.id).queryKey), route.block.id)
        : undefined;
    return {
      askPart,
      // A part of an ask names its maker once its type is read: the maker of an answer part is
      // the person who answered, who asked nothing.
      author: item.kind === "ask" && askPart === undefined ? undefined : node?.made_by?.[0],
      deleted: null,
      documentName,
      edited: (node?.edited_at ?? null) !== null,
    };
  }
  const post = routeItem(route);
  if (post?.kind === "ask") {
    const read = client.getQueryState(askQuery(post.id).queryKey);
    if (isRefusal(read?.error)) return undefined;
    return { author: read?.data?.ask.author, deleted: null, documentName, edited: false };
  }
  const read =
    post?.kind === "comment"
      ? client.getQueryState(commentQuery(post.id).queryKey)
      : post?.kind === "message" && "key" in route
        ? client.getQueryState(messageQuery(route.key, post.id).queryKey)
        : undefined;
  if (isRefusal(read?.error)) return undefined;
  const data = read?.data;
  const own = data === undefined ? undefined : "comment" in data ? data.comment : data.message;
  return {
    author: own?.author,
    deleted: postDeletion(own),
    documentName,
    edited: (own?.edited_at ?? null) !== null,
  };
}
