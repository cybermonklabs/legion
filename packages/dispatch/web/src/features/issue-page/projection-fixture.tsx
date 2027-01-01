import type { ArtifactBlock, IssueDetails } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, renderHook } from "@testing-library/react";
import { type ReactNode, useLayoutEffect } from "react";
import type { CitedPost } from "../refs/post-citation";
import { deletedLineText, type PostDeletion, postDeletion } from "../refs/post-marks";
import {
  type KnownReferences,
  type PublishedReferences,
  type ReferenceNameReading,
  ReferenceNamesProvider,
  useKnownReferences,
  usePublishReferenceNames,
} from "../refs/reference-names";
import { parseNodeReference } from "../refs/routes";
import { chipName } from "./first-line";
import type { IssueTreeReads, NodeChip, TreeNode } from "./issue-tree";
import { lineOrKindWord, useNodeLine } from "./node-line";
import type { LineNames } from "./one-line";
import { knownIssueKeys } from "./row-references";
import { ACTOR, chipNaming, targetNaming } from "./target-naming";

export function nodeLineOf(node: Parameters<typeof useNodeLine>[0]): string {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = renderHook(() => useNodeLine(node, { surface: "node-row-first-line" }), {
    wrapper: ({ children }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  });
  const { line } = view.result.current;
  view.unmount();
  return line ?? "";
}

export function parentLinkWords(node: Parameters<typeof useNodeLine>[0]): string {
  return lineOrKindWord(nodeLineOf(node), node.type);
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

export function publishedChips(chips: readonly NodeChip[]): PublishedReferences {
  return {
    ...chipNaming(chips.filter((chip) => chip.answered)),
    asked: new Set(chips.map((chip) => chip.ref)),
  };
}

export function publishedTree(root: TreeNode): PublishedReferences {
  const chips: NodeChip[] = [];
  const walk = (node: TreeNode): void => {
    chips.push(...node.chips, ...node.alsoUnder);
    for (const child of node.children) walk(child);
  };
  walk(root);
  return publishedChips(chips);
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
    const drawn = useKnownReferences();
    useLayoutEffect(() => {
      known = drawn;
    }, [drawn]);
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

export function blockReads(
  issue: IssueDetails,
  nodes: readonly Pick<TreeNode, "reference" | "text" | "tree" | "type">[]
): IssueTreeReads {
  const blocks = new Map<string, ArtifactBlock[]>();
  for (const { reference, type } of nodes) {
    const route = reference === undefined ? undefined : parseNodeReference(reference);
    if ((route?.kind !== "spec" && route?.kind !== "artifact") || route.block === undefined) {
      continue;
    }
    const slug = route.kind === "artifact" ? route.slug : undefined;
    const artifactId =
      slug === undefined
        ? issue.primary_artifact_id
        : issue.artifacts?.find((artifact) => artifact.slug === slug)?.id;
    if (artifactId === undefined) continue;
    const id = route.block.id;
    const block: ArtifactBlock = {
      attributes: [],
      from: 0,
      id,
      references: { asks: 0, comments: 0 },
      to: 1,
      token: id,
      type,
    };
    blocks.set(artifactId, [...(blocks.get(artifactId) ?? []), block]);
  }
  return {
    documents: [...blocks].map(([artifactId, held]) => ({ artifactId, blocks: held })),
    issue,
    targets: nodes.flatMap(({ reference, text, tree }) =>
      reference === undefined || tree === undefined
        ? []
        : [{ gone: false, kind: "block", name: text, ref: reference, text_tree: tree }]
    ),
  };
}

export function namesOf(reads: IssueTreeReads): ReadonlyMap<string, string> {
  const { deleted, readings } = targetNaming(reads);
  return projectedKnown(readings, deleted).names;
}

export function nameOf(chip: NodeChip): string {
  if (chip.reading === undefined) return "";
  const route = parseNodeReference(chip.ref);
  const deleted = postDeletion({ deleted_at: chip.deletedAt, deleted_by: chip.deletedBy });
  if (deleted !== null) return chipName(route, deletedLineText(deleted, ACTOR));
  const { lines, names } = projectedKnown(new Map([[chip.ref, chip.reading]]));
  return chipName(route, lines.get(chip.ref) ?? names.get(chip.ref) ?? "");
}
