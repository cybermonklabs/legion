import type { BlockMark } from "@legion/proof-editor";
import { replaceEqualDeep, useQuery, useQueryClient } from "@tanstack/react-query";
import { useMemo, useState } from "react";

import { api, documentReadRequest } from "../../api/client";
import { replaceQueryData } from "../../api/query-client";
import type {
  Artifact,
  ArtifactBlock,
  DecisionEntry,
  GraphReferences,
  IssueDecisions,
} from "../../api/types";
import type { EventFreshness } from "../../hooks/useIsHuman";
import { changedSinceReadMark, staleBlockMark } from "../../theme/classes";
import { isDecisionEntry, withEntries } from "../issue/decision-entries";
import { useSendMarkOnce } from "../writes/useSendMarkOnce";

/** What a stale block says when the reader rests on it. */
export const STALE_BLOCK_TITLE = "A decision that shaped this block changed after it.";

/** One block of the spec as its `part_of` edge reads it: the version in which its text last
 *  changed (none where the server never recorded one) and the head of its text. */
export interface SpecBlockPart {
  readonly blockId: string;
  readonly changedVersion: number | null;
  readonly text: string;
}

/** The blocks that changed since the version the person last read, in document order, and the
 *  heading of each one's section, each once. */
export interface ChangedSinceRead {
  readonly blockIds: readonly string[];
  readonly headings: readonly string[];
  readonly version: number;
}

/**
 * The structural sharing of the decisions read, by each entry's address (`ref`) rather than by
 * its place. An answer can hold an entry at another place than the answer before it did, as when
 * an edit of one decision moves that decision after the others, and TanStack's own sharing, which
 * matches the old answer to the new one place by place, would then hand each entry that moved a
 * new object: a card drawn from it makes the readings of its heading and its text again and
 * paints them again, which replaces the nodes a reader has scrolled, selected or focused in.
 * Here each entry whose new value is deep-equal to the one the read held under its address keeps
 * that object, and one that changed keeps the parts the two hold alike (`replaceEqualDeep`). The
 * new answer alone says which entries there are and in what order, so an entry it no longer holds
 * is gone. Every other member of the read is shared as TanStack shares it, and so is an answer
 * where either side holds no list of entries.
 */
function shareEntriesByRef(previous: unknown, next: unknown): unknown {
  const before = previous as IssueDecisions | undefined;
  const after = next as IssueDecisions | undefined;
  const held = before?.entries;
  const fresh = after?.entries;
  if (after === undefined || !Array.isArray(held) || !Array.isArray(fresh)) {
    return replaceEqualDeep(previous, next);
  }
  const byRef = new Map<string, DecisionEntry>();
  for (const entry of held) byRef.set(entry.ref, entry);
  const entries = fresh.map((entry) => {
    const old = byRef.get(entry.ref);
    return old === undefined ? entry : replaceEqualDeep(old, entry);
  });
  // The held entries stand in for the new ones, so the rest of the read is shared without
  // matching the entries place by place.
  const rest = replaceEqualDeep(previous, { ...after, entries: held });
  return entries.length === held.length && entries.every((entry, index) => entry === held[index])
    ? rest
    : { ...rest, entries };
}

/** The decisions view, which the margin's decision cards, the issue page and the Decisions tab read
 *  under the same key: the read with its `entries`, whichever release's server answered it
 *  (`withEntries`), each entry shared with the answer before by its address
 *  (`shareEntriesByRef`). */
export const issueDecisionsQuery = (issueKey: string, enabled: boolean) => ({
  enabled,
  queryFn: async (): Promise<IssueDecisions> =>
    // kept for one release: compat-objects
    withEntries(await api.getIssueDecisions(issueKey), issueKey),
  queryKey: ["decisions", issueKey] as const,
  structuralSharing: shareEntriesByRef,
});

/** Every spec block a stale link of any decision names, each once, in the order the read names
 *  them: the `shaped` links of the Decisions read's decisions (isDecisionEntry). A link is stale
 *  when its decision changed after it first linked the block and the block has not changed since
 *  (`DecisionLink.stale`). With `refKey`, only the blocks of that document, whose node ids open
 *  `<refKey>#`. */
export function staleSpecBlocks(decisions: IssueDecisions | undefined, refKey?: string): string[] {
  const stale: string[] = [];
  for (const entry of decisions?.entries ?? []) {
    if (!isDecisionEntry(entry)) continue;
    for (const link of entry.shaped ?? []) {
      const blockId = link.to.block_id;
      if (refKey !== undefined && !link.to.id.startsWith(`${refKey}#`)) continue;
      if (link.stale && blockId !== undefined && !stale.includes(blockId)) stale.push(blockId);
    }
  }
  return stale;
}

/** The spec's blocks from a read of its `part_of` edges. */
export function specBlockParts(references: GraphReferences): SpecBlockPart[] {
  return (references.edges ?? []).flatMap((edge) => {
    const blockId = edge.node.block_id;
    if (edge.kind !== "part_of" || edge.node.kind !== "block" || blockId === undefined) return [];
    return [
      {
        blockId,
        changedVersion: edge.node.changed_version ?? null,
        text: edge.excerpt?.text ?? "",
      },
    ];
  });
}

/**
 * The blocks whose text changed in a version above `readVersion`, read from the spec's blocks in
 * document order (`blocks`, the listing, by position) and their parts. Each is named by the
 * heading of the section it sits in - itself, for a heading - or, before the first heading, by
 * its own first line. Undefined when the person has read no version, or nothing changed since.
 */
export function changedSinceRead(
  blocks: readonly ArtifactBlock[],
  parts: readonly SpecBlockPart[],
  readVersion: number | null
): ChangedSinceRead | undefined {
  if (readVersion === null) return undefined;
  return changedInBlockOrder(specBlockOrder(blocks), parts, readVersion);
}

type OrderedSpecBlock = Pick<ArtifactBlock, "id" | "type">;

function specBlockOrder(blocks: readonly ArtifactBlock[]): OrderedSpecBlock[] {
  return [...blocks]
    .sort((left, right) => left.from - right.from)
    .map(({ id, type }) => ({ id, type }));
}

function changedInBlockOrder(
  blocks: readonly OrderedSpecBlock[],
  parts: readonly SpecBlockPart[],
  readVersion: number
): ChangedSinceRead | undefined {
  const partOf = new Map(parts.map((part) => [part.blockId, part]));
  const blockIds: string[] = [];
  const headings: string[] = [];
  let section: string | undefined;
  for (const block of blocks) {
    const part = partOf.get(block.id);
    // A heading's words: its markdown without the leading `#`s.
    if (block.type === "heading") section = (part?.text ?? "").replace(/^#{1,6}\s+/u, "").trim();
    if (part === undefined || part.changedVersion === null || part.changedVersion <= readVersion) {
      continue;
    }
    blockIds.push(block.id);
    const name = section ?? part.text.split("\n", 1)[0]?.trim() ?? "";
    if (!headings.includes(name)) headings.push(name);
  }
  return blockIds.length === 0 ? undefined : { blockIds, headings, version: readVersion };
}

/** The one line above the document. */
export function readLineText(changed: ChangedSinceRead): string {
  return `Changed since you last read version ${changed.version}: ${changed.headings.join(", ")}`;
}

/** The editor's block marks: each stale block with its title, then each changed block. */
export function specBlockMarks(stale: readonly string[], changed: readonly string[]): BlockMark[] {
  return [
    ...stale.map((blockId) => ({ blockId, className: staleBlockMark, title: STALE_BLOCK_TITLE })),
    ...changed.map((blockId) => ({ blockId, className: changedSinceReadMark })),
  ];
}

const NO_MARKS: readonly BlockMark[] = [];

/**
 * The Spec tab's marks for one visit: it reads the issue's decisions and the person's last read
 * version of the spec, marks each block a stale link names, and - when the person has read a
 * version - each block that changed since it, with the line naming their sections. Then it records
 * `shownVersion` as read. The read version is the one the visit opened on, so the marks stay for
 * the visit after the record moves it.
 */
export function useSpecMarks({
  artifact,
  enabled,
  freshness,
  issueKey,
  shownVersion,
}: {
  artifact: Artifact;
  /** The live spec of an issue, on its own page. */
  enabled: boolean;
  /** The host's freshness for decisions; the visit's read baseline stays independent. */
  freshness?: EventFreshness;
  issueKey: string;
  /** The version the page shows: the spec's latest. */
  shownVersion: number | undefined;
}): { changed: ChangedSinceRead | undefined; marks: readonly BlockMark[] } {
  const queryClient = useQueryClient();
  const decisions = useQuery({ ...issueDecisionsQuery(issueKey, enabled), ...freshness });
  const readKey = ["document-read", artifact.id] as const;
  // After the first answer, this visit keeps its original baseline. The read mark writes back
  // every version it sees, but its success must not rerender the editor that already shows it.
  const [opened, setOpened] = useState<{ artifactId: string; version: number | null }>();
  const readAtOpen = opened?.artifactId === artifact.id ? opened : undefined;
  const read = useQuery({
    enabled,
    notifyOnChangeProps: enabled && readAtOpen === undefined ? ["data"] : [],
    queryFn: () => api.getDocumentRead(artifact.id),
    queryKey: readKey,
  });
  if (enabled && readAtOpen === undefined && read.data !== undefined) {
    setOpened({ artifactId: artifact.id, version: read.data.version });
  }
  const readVersion = readAtOpen?.version ?? null;
  const specReference = `dispatch://${issueKey}/spec`;
  const parts = useQuery({
    enabled: enabled && readVersion !== null,
    notifyOnChangeProps: enabled && readVersion !== null ? ["data"] : [],
    queryFn: () => api.getReferences(specReference, { kind: "part_of" }),
    queryKey: ["references", "to", specReference, "part_of"],
  });
  const blocks = useQuery({
    enabled: enabled && readVersion !== null,
    notifyOnChangeProps: enabled && readVersion !== null ? ["data"] : [],
    queryFn: () => api.getArtifactBlocks(artifact.id),
    queryKey: ["artifact", artifact.id, "blocks"],
    // Text edits move offsets even when the block order and the marks it draws stand.
    select: specBlockOrder,
  });
  const changed = useMemo(
    () =>
      readVersion === null || parts.data === undefined || blocks.data === undefined
        ? undefined
        : changedInBlockOrder(blocks.data, specBlockParts(parts.data), readVersion),
    [blocks.data, parts.data, readVersion]
  );
  const marks = useMemo(() => {
    if (!enabled) return NO_MARKS;
    const stale = staleSpecBlocks(decisions.data, artifact.ref_key);
    const changedIds = changed?.blockIds ?? [];
    return stale.length === 0 && changedIds.length === 0
      ? NO_MARKS
      : specBlockMarks(stale, changedIds);
  }, [artifact.ref_key, changed, decisions.data, enabled]);
  useSendMarkOnce({
    mark:
      enabled && readAtOpen !== undefined && shownVersion !== undefined
        ? { key: `${artifact.id}@${shownVersion}`, value: shownVersion }
        : undefined,
    // Over any read of the mark still out, which was asked before it and would put back the
    // version read before (`replaceQueryData`).
    onSuccess: (result) => replaceQueryData(queryClient, readKey, result),
    request: (version) => documentReadRequest(artifact.id, version),
    shouldSend: true,
    target: `read:document:${artifact.id}`,
  });
  return { changed: enabled ? changed : undefined, marks };
}
