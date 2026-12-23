import { mentionDrawn } from "@legion/contracts/dispatch-mentions";
import {
  hashKey,
  type QueryClient,
  type QueryKey,
  type QueryState,
  useQueryClient,
} from "@tanstack/react-query";
import { useLayoutEffect, useReducer } from "react";

import type { GraphReferences } from "../../api/types";
import { isDocumentBlock } from "./block-reference";
import {
  headlineOf,
  loadedEngine,
  type ReferenceName,
  type ReferenceNameLookup,
} from "./markdown-engine";
import { citesPost } from "./post-citation";
import { linkTitleMax, NAMES_TEXT } from "./reference-names";
import {
  authoredText,
  citedPost,
  citedPostReads,
  deletionRead,
  goneBlockPost,
  type PartyFacts,
  postReads,
  type ReadAnswer,
  type ReferenceData,
  referenceData,
  referencedDocumentOf,
  referenceLabel,
  referenceReads,
  referencesQuery,
  referenceTarget,
  TITLE_NAMING,
  wholeRouteOf,
} from "./reference-target";
import { type DispatchReferenceRoute, issueOfRoute, parseNodeReference, shortForm } from "./routes";
import { WHOLE_TEXT } from "./task-comments";
import { prefixReference } from "./text-references";

/**
 * The names a held turn draws its references by (`heldWords`), read from the page's query cache
 * as it stands, with no read of its own, by the rule a settled turn's full form names each by
 * (`RefLink`, through `useReferenceTarget` and `useReferenceLabel`): the same steps from the same
 * reads, under their own keys (`referenceReads`, `referenceData`, `referenceTarget`,
 * `citedPost`, `referenceLabel`), each read's answer the one the cache holds. A read Dispatch
 * answered with its target's absence names nothing, as it turns the full form's link into its
 * words; a read whose refresh failed otherwise keeps the answer it holds, which the full form
 * goes on drawing.
 *
 * What the full form names from the agent registry, which holds its names outside the query
 * cache, keeps the words its author wrote: a session and a mention of it, a role, and a post or
 * a deleted line whose maker or deleter is a session. So does a block of a document whose read
 * carries no reading of its text, which the full form would parse, and one read before the engine
 * that draws its reading loads. An issue, by its own address or a tab of its page, reads as its
 * title, which the projection draws as the key alone, as the full form draws the key whatever the
 * title says (`standingName`). A post reads only by its address, as its citation: a `#id`, which
 * reads an ask by its question, is never named in a held turn, which reads no document's
 * questions.
 */
export function cachedReferenceNames(client: QueryClient): ReferenceNameLookup {
  return namesFrom(cacheReader(client, undefined));
}

/**
 * `cachedReferenceNames` for a component that draws a held turn, while its turn has `settled`
 * (undefined while the session still writes it): the component draws again once a read its names
 * came from answers anew, as the full form's reads do, so a title refetched while the turn stays
 * held reads as it does now. Only the reads the last draw's names took are watched.
 */
export function useCachedReferenceNames(settled: boolean): ReferenceNameLookup | undefined {
  const client = useQueryClient();
  const [, drawAgain] = useReducer((count: number) => count + 1, 0);
  const reads: CacheReads = new Map();
  useLayoutEffect(() => {
    if (reads.size === 0) return;
    const cache = client.getQueryCache();
    // A read that answered between this draw and its commit makes no event this subscription
    // sees.
    for (const [hash, read] of reads) {
      if (answeredAnew(read, cache.get(hash)?.state)) {
        drawAgain();
        return;
      }
    }
    return cache.subscribe((event) => {
      if (event.type !== "updated" || !reads.has(event.query.queryHash)) return;
      if (answeredAnew(reads.get(event.query.queryHash), event.query.state)) drawAgain();
    });
  });
  return settled ? namesFrom(cacheReader(client, reads)) : undefined;
}

/** The reads the names of one draw took of the query cache, by each key's hash: the state its
 *  query held then, undefined where the cache held none. */
type CacheReads = Map<string, QueryState<unknown> | undefined>;

/** Whether a query's state `now` holds another answer or another error than the state `read`
 *  that a draw's names were read from. */
function answeredAnew(
  read: QueryState<unknown> | undefined,
  now: QueryState<unknown> | undefined
): boolean {
  return read?.data !== now?.data || read?.error !== now?.error;
}

/** A read of one query as the cache holds it (`ReadAnswer`), its answer selected as the query
 *  selects it; undefined for no query and for one the cache holds none of. */
type CacheReader = <TQueryFnData, TData = TQueryFnData>(
  options:
    | { readonly queryKey: QueryKey; readonly select?: (data: TQueryFnData) => TData }
    | undefined
) => ReadAnswer<TData> | undefined;

/** Reads the cache of `client`, noting in `reads` each query it read and the state it held. */
function cacheReader(client: QueryClient, reads: CacheReads | undefined): CacheReader {
  return <TQueryFnData, TData = TQueryFnData>(
    options:
      | { readonly queryKey: QueryKey; readonly select?: (data: TQueryFnData) => TData }
      | undefined
  ): ReadAnswer<TData> | undefined => {
    if (options === undefined) return undefined;
    const state = client.getQueryState<TQueryFnData>(options.queryKey);
    reads?.set(hashKey(options.queryKey), state);
    if (state === undefined) return undefined;
    const { data, error } = state;
    return {
      data:
        data === undefined || options.select === undefined
          ? (data as TData | undefined)
          : options.select(data),
      error,
    };
  };
}

/** A party's facts where the agent registry is not read: no session or role is named. */
const NO_PARTY: PartyFacts = {
  missing: false,
  roleKnown: false,
  sessionKnown: false,
  sessionTitle: undefined,
};

function namesFrom(read: CacheReader): ReferenceNameLookup {
  return { get: (reference) => cachedName(read, reference) };
}

function cachedName(read: CacheReader, reference: string): ReferenceName | undefined {
  const given = parseNodeReference(reference);
  if (given === undefined) return undefined;
  const prefix = prefixReference(given);
  const prefixAnswer = read(prefix === undefined ? undefined : referencesQuery(prefix));
  const route = wholeRouteOf(given, prefix, prefixAnswer?.data);
  const data = cachedData(read, given, route, prefixAnswer);
  const own = authoredText(given, data);
  const cites = citesPost(given);
  // Only a block of a document reads by the head of its text here: a post reads as its citation.
  const drawn =
    cites || !isDocumentBlock(given) || own.tree === undefined
      ? undefined
      : loadedEngine()?.draw(own.tree);
  const headline =
    drawn === undefined
      ? undefined
      : headlineOf(drawn, linkTitleMax(given), TITLE_NAMING, false, WHOLE_TEXT);
  const target = referenceTarget(given, data, own, headline);
  if (target.missing || target.deleted?.by?.kind === "session") return undefined;
  if (cites) {
    const sources = citedPostReads(route);
    const cited = citedPost(
      route,
      target.cited,
      read(sources.ask)?.data,
      read(sources.summary)?.data
    );
    if (cited.author?.kind === "session") return undefined;
    const name = referenceLabel(given, target, cited, NAMES_TEXT, true).text;
    return name === undefined ? undefined : { mention: undefined, name, pointer: undefined };
  }
  const name =
    issueOfRoute(given) === undefined
      ? referenceLabel(given, target, {}, NAMES_TEXT, false).text
      : target.title;
  if (name === undefined) return undefined;
  const mention =
    given.kind === "person"
      ? mentionDrawn({ known: false, title: name }, shortForm(given))
      : undefined;
  return { mention, name, pointer: name };
}

/** What the reads behind a reference to `given` say of it as the cache holds them
 *  (`useReferenceData`), `route` the route with every id whole that `prefix`, the graph read of
 *  its short ids, gives. */
function cachedData(
  read: CacheReader,
  given: DispatchReferenceRoute,
  route: DispatchReferenceRoute | undefined,
  prefix: ReadAnswer<GraphReferences> | undefined
): ReferenceData {
  const reads = referenceReads(given, route);
  const block = read(reads.block);
  const posts = postReads(reads, goneBlockPost(reads, block));
  const issue = read(reads.issue);
  const projectDocument = read(reads.projectDocument);
  const sessionArtifact = read(reads.sessionArtifact);
  const artifact = referencedDocumentOf(reads, issue, projectDocument, sessionArtifact);
  return referenceData(
    reads,
    {
      architecture: read(reads.architecture),
      ask: read(reads.ask),
      block,
      comment: read(posts.comment),
      issue,
      message: read(posts.message),
      names: read(deletionRead(reads, issue, projectDocument, artifact)),
      people: read(reads.people),
      prefix,
      projectDocument,
      sessionArtifact,
      text: undefined,
    },
    NO_PARTY
  );
}
