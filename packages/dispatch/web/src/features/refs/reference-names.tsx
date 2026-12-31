import {
  createContext,
  type ReactNode,
  useCallback,
  useContext,
  useId,
  useLayoutEffect,
  useMemo,
  useReducer,
  useRef,
  useState,
} from "react";
import { useRefusedReads } from "../../api/page-error";
import type { Actor, DisplayTree } from "../../api/types";
import { type AgentText, actorLabelText } from "./AgentName";
import { type ReferenceNaming, useMarkdownHeadline } from "./markdown-engine";
import { type CitedPost, citedPostName, citesPost } from "./post-citation";
import type { PostDeletion } from "./post-marks";
import { type DispatchReferenceRoute, parseNodeReference } from "./routes";
import { referenceReadKeys, referenceTargetKind } from "./target-id";
import { EMPTY_CUT, type TaskCommentScope } from "./task-comments";
import { firstWordedBlock } from "./tree-fragment";

const TITLE_HEADLINE_MAX = 60;

export function linkTitleMax(route: DispatchReferenceRoute | undefined): number {
  switch (route === undefined ? undefined : referenceTargetKind(route)) {
    case "ask":
    case "block":
    case "comment":
    case "message":
      return TITLE_HEADLINE_MAX;
    default:
      return Number.POSITIVE_INFINITY;
  }
}

export const NAMES_TEXT: Pick<AgentText, "author" | "label"> = {
  author: (actor) => (actor === undefined ? "" : actorLabelText(actor)),
  label: actorLabelText,
};

export type ReferenceNameReading = (
  | {
      readonly tree: DisplayTree;
      readonly fallback?: string;
      readonly taskComments: TaskCommentScope;
    }
  | { readonly words: string }
) & { readonly chipWord?: string; readonly cited?: CitedPost };

export interface PublishedReferences {
  readonly ambiguous: ReadonlySet<string>;
  readonly asked: ReadonlySet<string>;
  readonly deleted: ReadonlyMap<string, PostDeletion>;
  readonly edited: ReadonlySet<string>;
  readonly gone: ReadonlySet<string>;
  readonly readings: ReadonlyMap<string, ReferenceNameReading>;
  readonly statuses: ReadonlyMap<string, string>;
  readonly unnamed: ReadonlySet<string>;
}

export interface KnownReferences {
  readonly ambiguous: ReadonlySet<string>;
  readonly asked: ReadonlySet<string>;
  readonly cited: ReadonlyMap<string, CitedPost>;
  readonly deleted: ReadonlyMap<string, PostDeletion>;
  readonly edited: ReadonlySet<string>;
  readonly gone: ReadonlySet<string>;
  readonly lines: ReadonlyMap<string, string>;
  readonly names: ReadonlyMap<string, string>;
  readonly pointers: ReadonlyMap<string, string>;
  readonly statuses: ReadonlyMap<string, string>;
  readonly unnamed: ReadonlySet<string>;
}

const NO_REFERENCES: ReadonlySet<string> = new Set();
const NO_READINGS: ReadonlyMap<string, ReferenceNameReading> = new Map();
const NO_NAMES: ReadonlyMap<string, string> = new Map();
const NO_DELETED: ReadonlyMap<string, PostDeletion> = new Map();
const NO_STATUSES: ReadonlyMap<string, string> = new Map();
const NO_CITED: ReadonlyMap<string, CitedPost> = new Map();

export const NOTHING_PUBLISHED: PublishedReferences = {
  ambiguous: NO_REFERENCES,
  asked: NO_REFERENCES,
  deleted: NO_DELETED,
  edited: NO_REFERENCES,
  gone: NO_REFERENCES,
  readings: NO_READINGS,
  statuses: NO_STATUSES,
  unnamed: NO_REFERENCES,
};

const NOTHING_KNOWN: KnownReferences = {
  ambiguous: NO_REFERENCES,
  asked: NO_REFERENCES,
  cited: NO_CITED,
  deleted: NO_DELETED,
  edited: NO_REFERENCES,
  gone: NO_REFERENCES,
  lines: NO_NAMES,
  names: NO_NAMES,
  pointers: NO_NAMES,
  statuses: NO_STATUSES,
  unnamed: NO_REFERENCES,
};

interface Publication {
  readonly published: PublishedReferences | undefined;
  readonly publisher: string;
}

interface Store {
  readonly cited: ReadonlyMap<string, CitedPost>;
  readonly publications: ReadonlyMap<string, PublishedReferences>;
  readonly value: PublishedReferences;
}

const NO_PUBLICATIONS: Store = {
  cited: NO_CITED,
  publications: new Map(),
  value: NOTHING_PUBLISHED,
};

const ReferenceNamesContext = createContext<KnownReferences>(NOTHING_KNOWN);

const ReferenceNamesRegistry = createContext<(publication: Publication) => void>(() => {});

function holdsEvery(held: ReadonlySet<string>, references: ReadonlySet<string>): boolean {
  for (const reference of references) {
    if (!held.has(reference)) return false;
  }
  return true;
}

function including(held: ReadonlySet<string>, added: ReadonlySet<string>): ReadonlySet<string> {
  if (holdsEvery(held, added)) return held;
  return held.size === 0 ? added : new Set([...held, ...added]);
}

function union(parts: readonly ReadonlySet<string>[], kept: ReadonlySet<string>) {
  const held = parts.filter((part) => part.size > 0);
  const joined =
    held.length > 1 ? new Set(held.flatMap((part) => [...part])) : (held[0] ?? NO_REFERENCES);
  return joined.size === kept.size && holdsEvery(kept, joined) ? kept : joined;
}

function lastStanding<V>(
  maps: readonly ReadonlyMap<string, V>[],
  kept: ReadonlyMap<string, V>,
  none: ReadonlyMap<string, V>
): ReadonlyMap<string, V> {
  const held = maps.filter((map) => map.size > 0);
  const joined = held.length > 1 ? new Map(held.flatMap((map) => [...map])) : (held[0] ?? none);
  const same =
    joined === kept ||
    (joined.size === kept.size &&
      [...joined].every(([reference, value]) => kept.get(reference) === value));
  return same ? kept : joined;
}

function editedOfLast(
  published: readonly PublishedReferences[],
  kept: ReadonlySet<string>
): ReadonlySet<string> {
  const named = published.filter((value) => value.readings.size > 0);
  let edited: ReadonlySet<string> = named[0]?.edited ?? NO_REFERENCES;
  if (named.length > 1) {
    const marked = new Set<string>();
    for (const value of named) {
      for (const reference of value.readings.keys()) {
        if (value.edited.has(reference)) marked.add(reference);
        else marked.delete(reference);
      }
    }
    edited = marked;
  }
  return edited.size === kept.size && holdsEvery(kept, edited) ? kept : edited;
}

function deletedOfLast(
  published: readonly PublishedReferences[],
  kept: ReadonlyMap<string, PostDeletion>
): ReadonlyMap<string, PostDeletion> {
  const named = published.filter((value) => value.readings.size > 0);
  let deleted: ReadonlyMap<string, PostDeletion> = named[0]?.deleted ?? NO_DELETED;
  if (named.length > 1) {
    const marked = new Map<string, PostDeletion>();
    for (const value of named) {
      for (const reference of value.readings.keys()) {
        const deletion = value.deleted.get(reference);
        if (deletion === undefined) marked.delete(reference);
        else marked.set(reference, deletion);
      }
    }
    deleted = marked;
  }
  const same =
    deleted === kept ||
    (deleted.size === kept.size &&
      [...deleted].every(([reference, deletion]) => kept.get(reference) === deletion));
  return same ? kept : deleted;
}

function sameAuthor(a: Actor | undefined, b: Actor | undefined): boolean {
  return (
    a === b ||
    (a !== undefined &&
      b !== undefined &&
      a.kind === b.kind &&
      a.id === b.id &&
      a.origin?.session_title === b.origin?.session_title)
  );
}

function citedOf(
  readings: ReadonlyMap<string, ReferenceNameReading>,
  kept: ReadonlyMap<string, CitedPost>
): ReadonlyMap<string, CitedPost> {
  const posts = new Map<string, CitedPost>();
  for (const [reference, reading] of readings) {
    if (reading.cited !== undefined) posts.set(reference, reading.cited);
  }
  const same =
    posts.size === kept.size &&
    [...posts].every(([reference, post]) => {
      const held = kept.get(reference);
      return (
        held !== undefined &&
        held.askPart === post.askPart &&
        held.documentName === post.documentName &&
        sameAuthor(held.author, post.author)
      );
    });
  return same ? kept : posts.size === 0 ? NO_CITED : posts;
}

function merged(
  publications: ReadonlyMap<string, PublishedReferences>,
  previous: PublishedReferences
): PublishedReferences {
  if (publications.size === 0) return NOTHING_PUBLISHED;
  const published = [...publications.values()];
  return {
    ambiguous: union(
      published.map((value) => value.ambiguous),
      previous.ambiguous
    ),
    asked: union(
      published.map((value) => value.asked),
      previous.asked
    ),
    deleted: deletedOfLast(published, previous.deleted),
    edited: editedOfLast(published, previous.edited),
    gone: union(
      published.map((value) => value.gone),
      previous.gone
    ),
    readings: lastStanding(
      published.map((value) => value.readings),
      previous.readings,
      NO_READINGS
    ),
    statuses: lastStanding(
      published.map((value) => value.statuses),
      previous.statuses,
      NO_STATUSES
    ),
    unnamed: union(
      published.map((value) => value.unnamed),
      previous.unnamed
    ),
  };
}

function withPublication(store: Store, { published, publisher }: Publication): Store {
  if (published === undefined && !store.publications.has(publisher)) return store;
  const publications = new Map(store.publications);
  publications.delete(publisher);
  if (published !== undefined) publications.set(publisher, published);
  const value = merged(publications, store.value);
  const cited =
    value.readings === store.value.readings ? store.cited : citedOf(value.readings, store.cited);
  return { cited, publications, value };
}

const NAME_NAMING: ReferenceNaming = { names: new Map(), readsNone: true };

function useReadingName(
  reading: ReferenceNameReading | undefined,
  max: number
): string | undefined {
  const treeReading = reading !== undefined && "tree" in reading ? reading : undefined;
  const headline = useMarkdownHeadline(
    treeReading?.tree,
    max,
    treeReading?.taskComments ?? EMPTY_CUT,
    undefined,
    NAME_NAMING
  );
  if (reading === undefined) return undefined;
  if ("words" in reading) return reading.words;
  return headline === undefined ? undefined : headline.text || (reading.fallback ?? "");
}

export function namesBlockByLine(
  route: DispatchReferenceRoute | undefined,
  reading: ReferenceNameReading | undefined
): boolean {
  return (
    route !== undefined &&
    referenceTargetKind(route) === "block" &&
    reading !== undefined &&
    "tree" in reading
  );
}

function chipLineReading(
  reference: string,
  reading: ReferenceNameReading
): ReferenceNameReading | undefined {
  if (reading.chipWord !== undefined) return { words: reading.chipWord };
  if (!("tree" in reading) || !namesBlockByLine(parseNodeReference(reference), reading)) {
    return undefined;
  }
  const tree = firstWordedBlock(reading.tree) ?? reading.tree;
  return { ...reading, taskComments: EMPTY_CUT, tree };
}

interface Named {
  readonly line: string | undefined;
  readonly name: string | undefined;
  readonly pointer: string | undefined;
}

type NameReport = (reference: string, named: Named | undefined) => void;

function NameProjection({
  deletion,
  onName,
  reading,
  reference,
}: {
  deletion: PostDeletion | undefined;
  onName: NameReport;
  reading: ReferenceNameReading;
  reference: string;
}): ReactNode {
  const route = useMemo(() => parseNodeReference(reference), [reference]);
  const isPost = citesPost(route);
  const pointed = isPost && route !== undefined && referenceTargetKind(route) === "ask";
  const projected = useReadingName(isPost && !pointed ? undefined : reading, linkTitleMax(route));
  const name =
    route !== undefined && isPost
      ? citedPostName(route, reading.cited, NAMES_TEXT, { deleted: deletion })
      : projected;
  const pointer = pointed ? projected : undefined;
  const lineReading = useMemo(() => chipLineReading(reference, reading), [reading, reference]);
  const line = useReadingName(lineReading, Number.POSITIVE_INFINITY);
  useLayoutEffect(() => {
    onName(
      reference,
      name === undefined && line === undefined && pointer === undefined
        ? undefined
        : { line, name, pointer }
    );
  }, [line, name, onName, pointer, reference]);
  useLayoutEffect(() => () => onName(reference, undefined), [onName, reference]);
  return null;
}

interface Projected {
  readonly blank: ReadonlySet<string>;
  readonly lines: ReadonlyMap<string, string>;
  readonly names: ReadonlyMap<string, string>;
  readonly pointers: ReadonlyMap<string, string>;
}

function readableReferenceMap<T>(
  entries: ReadonlyMap<string, T>,
  readable: (reference: string) => boolean
): ReadonlyMap<string, T> {
  let visible: Map<string, T> | undefined;
  for (const reference of entries.keys()) {
    if (readable(reference)) continue;
    visible ??= new Map(entries);
    visible.delete(reference);
  }
  return visible ?? entries;
}

export function ReferenceNamesProvider({ children }: { children: ReactNode }): ReactNode {
  const [{ cited, value }, publish] = useReducer(withPublication, NO_PUBLICATIONS);
  const refused = useRefusedReads();
  const readable = useCallback(
    (reference: string) => !refused(referenceReadKeys(parseNodeReference(reference))),
    [refused]
  );
  const reported = useRef(new Map<string, Named>());
  const [version, setVersion] = useState(0);
  const onName = useCallback<NameReport>((reference, named) => {
    const all = reported.current;
    const now = all.get(reference);
    if (now?.name === named?.name && now?.line === named?.line && now?.pointer === named?.pointer) {
      return;
    }
    if (named === undefined) all.delete(reference);
    else all.set(reference, named);
    setVersion((count) => count + 1);
  }, []);
  // biome-ignore lint/correctness/useExhaustiveDependencies: `version` counts each change of the map the ref holds.
  const projected = useMemo<Projected>(() => {
    const names = new Map<string, string>();
    const lines = new Map<string, string>();
    const pointers = new Map<string, string>();
    const blank = new Set<string>();
    for (const [reference, { line, name, pointer }] of reported.current) {
      if (!readable(reference)) continue;
      if (name === "") blank.add(reference);
      else if (name !== undefined) names.set(reference, name);
      if (line !== undefined && line !== "") lines.set(reference, line);
      if (pointer !== undefined && pointer !== "") pointers.set(reference, pointer);
    }
    return {
      blank: blank.size === 0 ? NO_REFERENCES : blank,
      lines: lines.size === 0 ? NO_NAMES : lines,
      names: names.size === 0 ? NO_NAMES : names,
      pointers: pointers.size === 0 ? NO_NAMES : pointers,
    };
  }, [readable, version]);
  const { ambiguous, asked, deleted, edited, gone, readings, statuses, unnamed } = value;
  const known = useMemo<KnownReferences>(
    () => ({
      ambiguous,
      asked,
      cited: readableReferenceMap(cited, readable),
      deleted: readableReferenceMap(deleted, readable),
      edited,
      gone,
      lines: projected.lines,
      names: projected.names,
      pointers: projected.pointers,
      statuses: readableReferenceMap(statuses, readable),
      unnamed: including(unnamed, projected.blank),
    }),
    [ambiguous, asked, cited, deleted, edited, gone, projected, readable, statuses, unnamed]
  );
  const projections = useMemo(
    () =>
      [...readings]
        .filter(([reference]) => readable(reference))
        .map(([reference, reading]) => (
          <NameProjection
            deletion={deleted.get(reference)}
            key={reference}
            onName={onName}
            reading={reading}
            reference={reference}
          />
        )),
    [deleted, onName, readable, readings]
  );
  return (
    <ReferenceNamesRegistry.Provider value={publish}>
      <ReferenceNamesContext.Provider value={known}>
        {children}
        {projections}
      </ReferenceNamesContext.Provider>
    </ReferenceNamesRegistry.Provider>
  );
}

export function usePublishReferenceNames(published: PublishedReferences | undefined): void {
  const register = useContext(ReferenceNamesRegistry);
  const publisher = useId();
  useLayoutEffect(() => {
    register({ published, publisher });
  }, [published, publisher, register]);
  useLayoutEffect(() => () => register({ published: undefined, publisher }), [publisher, register]);
}

export function PublishedReferenceNames({
  children,
  published,
}: {
  children: ReactNode;
  published: PublishedReferences;
}): ReactNode {
  const known = useContext(ReferenceNamesContext);
  const { ambiguous, asked, gone, unnamed } = published;
  const own = useMemo<KnownReferences>(() => {
    const value = {
      ambiguous: including(known.ambiguous, ambiguous),
      asked: including(known.asked, asked),
      cited: known.cited,
      deleted: known.deleted,
      edited: known.edited,
      gone: including(known.gone, gone),
      lines: known.lines,
      names: known.names,
      pointers: known.pointers,
      statuses: known.statuses,
      unnamed: including(known.unnamed, unnamed),
    };
    const kept =
      value.ambiguous === known.ambiguous &&
      value.asked === known.asked &&
      value.gone === known.gone &&
      value.unnamed === known.unnamed;
    return kept ? known : value;
  }, [ambiguous, asked, gone, known, unnamed]);
  return <ReferenceNamesContext.Provider value={own}>{children}</ReferenceNamesContext.Provider>;
}

export function useKnownReferences(): KnownReferences {
  return useContext(ReferenceNamesContext);
}

export function useKnownEditedReferences(): ReadonlySet<string> {
  return useContext(ReferenceNamesContext).edited;
}

export function useKnownDeletedReferences(): ReadonlyMap<string, PostDeletion> {
  return useContext(ReferenceNamesContext).deleted;
}
