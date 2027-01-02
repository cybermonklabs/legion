import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, renderHook } from "@testing-library/react";
import type { ReactNode } from "react";
import type { CitedPost } from "../refs/post-citation";
import type { PostDeletion } from "../refs/post-marks";
import {
  type KnownReferences,
  type PublishedReferences,
  type ReferenceNameReading,
  ReferenceNamesProvider,
  useKnownReferences,
  usePublishReferenceNames,
} from "../refs/reference-names";
import { useNodeLine } from "./node-line";
import type { LineNames } from "./one-line";
import { knownIssueKeys } from "./row-references";
import { targetNaming } from "./target-naming";

export function nodeLineOf(node: Parameters<typeof useNodeLine>[0]): string {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = renderHook(() => useNodeLine(node, { surface: "issue-pin" }), {
    wrapper: ({ children }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  });
  const { line } = view.result.current;
  view.unmount();
  return line ?? "";
}

export function Publisher({ published }: { published: PublishedReferences }): ReactNode {
  usePublishReferenceNames(published);
  return null;
}

export function publishedNames(
  names: ReadonlyMap<string, string>,
  {
    ambiguous = new Set(),
    asked = [],
    cited = new Map(),
    deleted = new Map(),
    edited = new Set(),
    gone = new Set(),
    unnamed = new Set(),
  }: {
    ambiguous?: ReadonlySet<string>;
    asked?: readonly string[];
    cited?: ReadonlyMap<string, CitedPost>;
    deleted?: ReadonlyMap<string, PostDeletion>;
    edited?: ReadonlySet<string>;
    gone?: ReadonlySet<string>;
    unnamed?: ReadonlySet<string>;
  } = {}
): PublishedReferences {
  return {
    ambiguous,
    asked: new Set([...names.keys(), ...ambiguous, ...gone, ...unnamed, ...asked]),
    deleted,
    edited,
    gone,
    readings: new Map(
      [...names].map(([reference, words]) => {
        const post = cited.get(reference);
        return [reference, post === undefined ? { words } : { cited: post, words }];
      })
    ),
    statuses: new Map(),
    unnamed,
  };
}

export function lineNamesOf(
  issue: string,
  { lines = new Map(), names = new Map() }: Partial<Pick<LineNames, "lines" | "names">> = {}
): LineNames {
  return {
    ambiguous: new Set(),
    author: () => "",
    cited: new Map(),
    deleted: new Map(),
    edited: new Set(),
    issue,
    issues: knownIssueKeys(names),
    lines,
    names,
    unread: new Set(),
  };
}

export function publishingNames(
  names: ReadonlyMap<string, string>
): (props: { children: ReactNode }) => ReactNode {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const published = publishedNames(names);
  return ({ children }) => (
    <QueryClientProvider client={client}>
      <ReferenceNamesProvider>
        <Publisher published={published} />
        {children}
      </ReferenceNamesProvider>
    </QueryClientProvider>
  );
}

function projectedKnown(
  readings: ReadonlyMap<string, ReferenceNameReading>,
  deleted: ReadonlyMap<string, PostDeletion> = new Map()
): KnownReferences {
  const published: PublishedReferences = {
    ambiguous: new Set(),
    asked: new Set(readings.keys()),
    deleted,
    edited: new Set(),
    gone: new Set(),
    readings,
    statuses: new Map(),
    unnamed: new Set(),
  };
  let known: KnownReferences | undefined;
  const Reader = (): ReactNode => {
    known = useKnownReferences();
    return null;
  };
  const view = render(
    <ReferenceNamesProvider>
      <Publisher published={published} />
      <Reader />
    </ReferenceNamesProvider>
  );
  view.unmount();
  if (known === undefined) throw new Error("the store handed no references");
  return known;
}

export function projectedNames(
  readings: ReadonlyMap<string, ReferenceNameReading>
): ReadonlyMap<string, string> {
  return projectedKnown(readings).names;
}

export function knownTo(reads: Parameters<typeof targetNaming>[0]): KnownReferences {
  const { deleted, readings } = targetNaming(reads);
  return projectedKnown(readings, deleted);
}

export function namesOf(reads: Parameters<typeof targetNaming>[0]): ReadonlyMap<string, string> {
  return knownTo(reads).names;
}
