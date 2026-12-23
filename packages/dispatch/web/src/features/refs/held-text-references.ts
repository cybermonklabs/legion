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
import {
  authoredText,
  citedPost,
  goneBlockPost,
  type PartyFacts,
  type ReadAnswer,
  type ReferenceData,
  referenceData,
  referencedDocumentOf,
  referenceLabel,
  referenceTarget,
} from "./reference-answers";
import { linkTitleMax, NAMES_TEXT } from "./reference-names";
import {
  citedPostReads,
  deletionRead,
  postReads,
  referenceReads,
  referencesQuery,
  TITLE_NAMING,
  wholeRouteOf,
} from "./reference-target";
import { type DispatchReferenceRoute, issueOfRoute, parseNodeReference, shortForm } from "./routes";
import { WHOLE_TEXT } from "./task-comments";
import { prefixReference } from "./text-references";

// The full form's names by its own steps over the reads the query cache holds, with no read of
// its own. What the full form names from the agent registry, which holds its names outside the
// cache, keeps its author's words here.
export function cachedReferenceNames(client: QueryClient): ReferenceNameLookup {
  return namesFrom(cacheReader(client, undefined));
}

// A title refetched while the turn stays held must read as the full form's would now.
export function useCachedReferenceNames(settled: boolean): ReferenceNameLookup | undefined {
  const client = useQueryClient();
  const [, drawAgain] = useReducer((count: number) => count + 1, 0);
  const reads: CacheReads = new Map();
  useLayoutEffect(() => {
    if (reads.size === 0) return;
    const cache = client.getQueryCache();
    // A read that answered between this draw and its commit makes no event the listener sees.
    for (const [hash, read] of reads) {
      if (answeredAnew(read, cache.get(hash)?.state)) {
        drawAgain();
        return;
      }
    }
    return listenToAnswers(client, reads.keys(), (hash, now) => {
      if (answeredAnew(reads.get(hash), now)) drawAgain();
    });
  });
  return settled ? namesFrom(cacheReader(client, reads)) : undefined;
}

type CacheReads = Map<string, QueryState<unknown> | undefined>;

function answeredAnew(
  read: QueryState<unknown> | undefined,
  now: QueryState<unknown> | undefined
): boolean {
  return read?.data !== now?.data || read?.error !== now?.error;
}

type AnswerListener = (hash: string, now: QueryState<unknown>) => void;

// One cache listener for every held turn of a client: each event of a page of 2,000 held turns
// would otherwise call each turn's listener.
const answerListeners = new WeakMap<
  QueryClient,
  { readonly byHash: Map<string, Set<AnswerListener>>; readonly stop: () => void }
>();

function listenToAnswers(
  client: QueryClient,
  hashes: Iterable<string>,
  listener: AnswerListener
): () => void {
  let watch = answerListeners.get(client);
  if (watch === undefined) {
    const byHash = new Map<string, Set<AnswerListener>>();
    const stop = client.getQueryCache().subscribe((event) => {
      if (event.type !== "updated") return;
      const { queryHash, state } = event.query;
      for (const told of [...(byHash.get(queryHash) ?? [])]) told(queryHash, state);
    });
    watch = { byHash, stop };
    answerListeners.set(client, watch);
  }
  const { byHash, stop } = watch;
  const listened = [...hashes];
  for (const hash of listened) {
    const told = byHash.get(hash) ?? new Set<AnswerListener>();
    told.add(listener);
    byHash.set(hash, told);
  }
  return () => {
    for (const hash of listened) {
      const told = byHash.get(hash);
      told?.delete(listener);
      if (told?.size === 0) byHash.delete(hash);
    }
    if (byHash.size > 0) return;
    stop();
    answerListeners.delete(client);
  };
}

type CacheReader = <TQueryFnData, TData = TQueryFnData>(
  options:
    | { readonly queryKey: QueryKey; readonly select?: (data: TQueryFnData) => TData }
    | undefined
) => ReadAnswer<TData> | undefined;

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
