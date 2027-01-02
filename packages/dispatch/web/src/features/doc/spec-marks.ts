import type {
  ArtifactBlock,
  DecisionEntry,
  GraphReferences,
  IssueDecisions,
} from "@legion/contracts";
import type { BlockMark } from "@legion/proof-editor";
import { replaceEqualDeep, useQuery, useQueryClient } from "@tanstack/react-query";
import { useMemo, useState } from "react";
import { api, documentReadRequest } from "../../api/client";
import { replaceQueryData } from "../../api/query-client";
import type { ShownArtifact } from "../../api/read-shapes";
import { changedSinceReadMark, staleBlockMark } from "../../theme/classes";
import { isDecisionEntry, withEntries } from "../issue/decision-entries";
import { blockWords } from "../refs/block-reference";
import { referencesOfKindQuery } from "../refs/reference-queries";
import { useSendMarkOnce } from "../writes/useSendMarkOnce";

export const STALE_BLOCK_TITLE = "A decision that shaped this block changed after it.";

export interface SpecBlockPart {
  readonly blockId: string;
  readonly changedVersion: number | null;
  readonly text: string;
}

export interface ChangedSinceRead {
  readonly blockIds: readonly string[];
  readonly headings: readonly string[];
  readonly version: number;
}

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
  const rest = replaceEqualDeep(previous, { ...after, entries: held });
  return entries.length === held.length && entries.every((entry, index) => entry === held[index])
    ? rest
    : { ...rest, entries };
}

export const issueDecisionsQuery = (issueKey: string, enabled: boolean, view?: "spec-marks") => ({
  enabled,
  queryFn: async (): Promise<IssueDecisions> =>
    // kept for one release: compat-objects
    withEntries(
      await (view === undefined
        ? api.getIssueDecisions(issueKey)
        : api.getIssueDecisions(issueKey, view)),
      issueKey
    ),
  queryKey:
    view === undefined
      ? (["decisions", issueKey] as const)
      : (["decisions", issueKey, view] as const),
  structuralSharing: shareEntriesByRef,
});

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

export function changedSinceRead(
  blocks: readonly ArtifactBlock[],
  parts: readonly SpecBlockPart[],
  readVersion: number | null
): ChangedSinceRead | undefined {
  if (readVersion === null) return undefined;
  const partOf = new Map(parts.map((part) => [part.blockId, part]));
  const blockIds: string[] = [];
  const headings: string[] = [];
  let section: string | undefined;
  for (const block of [...blocks].sort((left, right) => left.from - right.from)) {
    const part = partOf.get(block.id);
    if (block.type === "heading") section = (part?.text ?? "").replace(/^#{1,6}\s+/u, "").trim();
    if (part === undefined || part.changedVersion === null || part.changedVersion <= readVersion) {
      continue;
    }
    blockIds.push(block.id);
    const name = section ?? (blockWords(part.text).split("\n", 1)[0]?.trim() || block.id);
    if (!headings.includes(name)) headings.push(name);
  }
  return blockIds.length === 0 ? undefined : { blockIds, headings, version: readVersion };
}

export function readLineText(changed: ChangedSinceRead): string {
  return `Changed since you last read version ${changed.version}: ${changed.headings.join(", ")}`;
}

export function specBlockMarks(stale: readonly string[], changed: readonly string[]): BlockMark[] {
  return [
    ...stale.map((blockId) => ({ blockId, className: staleBlockMark, title: STALE_BLOCK_TITLE })),
    ...changed.map((blockId) => ({ blockId, className: changedSinceReadMark })),
  ];
}

const NO_MARKS: readonly BlockMark[] = [];

export function useSpecMarks({
  artifact,
  enabled,
  issueKey,
  shownVersion,
}: {
  artifact: ShownArtifact;
  enabled: boolean;
  issueKey: string;
  shownVersion: number | undefined;
}): { changed: ChangedSinceRead | undefined; marks: readonly BlockMark[] } {
  const queryClient = useQueryClient();
  const decisions = useQuery(issueDecisionsQuery(issueKey, enabled, "spec-marks"));
  const readKey = ["document-read", artifact.id] as const;
  const read = useQuery({
    enabled,
    queryFn: () => api.getDocumentRead(artifact.id),
    queryKey: readKey,
  });
  const [opened, setOpened] = useState<{ artifactId: string; version: number | null }>();
  const readAtOpen = opened?.artifactId === artifact.id ? opened : undefined;
  if (enabled && readAtOpen === undefined && read.data !== undefined) {
    setOpened({ artifactId: artifact.id, version: read.data.version });
  }
  const readVersion = readAtOpen?.version ?? null;
  const specReference = `dispatch://${issueKey}/spec`;
  const parts = useQuery({
    ...referencesOfKindQuery(specReference, "part_of"),
    enabled: enabled && readVersion !== null,
  });
  const blocks = useQuery({
    enabled: enabled && readVersion !== null,
    queryFn: () => api.getArtifactBlocks(artifact.id),
    queryKey: ["artifact", artifact.id, "blocks"],
  });
  const changed = useMemo(
    () =>
      parts.data === undefined || blocks.data === undefined
        ? undefined
        : changedSinceRead(blocks.data, specBlockParts(parts.data), readVersion),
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
    onSuccess: (result) => replaceQueryData(queryClient, readKey, result),
    request: (version) => documentReadRequest(artifact.id, version),
    shouldSend: true,
    target: `read:document:${artifact.id}`,
  });
  return { changed: enabled ? changed : undefined, marks };
}
