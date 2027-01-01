import type {
  Actor,
  ArtifactBlock,
  AskWithTrees,
  GraphEdge,
  GraphEdgeKind,
  GraphNode,
  GraphReferences,
  IssueCoverage,
  IssueReferencesAnswer,
} from "@legion/contracts";
import type { IssueReadV2, ReferenceSummaryV2 } from "@legion/contracts/dispatch-api-v2";
import { DISPATCH_NAMES } from "@legion/contracts/dispatch-names";
import { actorText, deletedMark, editedMark, withEditedMark } from "../actor-text";
import { textHead } from "../ask-answer";
import {
  answeredByOlderBuild,
  type DispatchClient,
  type GraphReferencesQuery,
  queryKeyUnknown,
  referencesTimedOut,
} from "../dispatch-http";
import { ITEM_KINDS, type ItemKind, type ParsedDispatchRef } from "../dispatch-owner";
import { messageFor } from "../errors";
import { nodeKindWord } from "../stored-words";
import { LEFT_OUT, type LeftOutPart, type ReadCut } from "./as-of";
import { dispatchAnswered } from "./failures";
import { attributeValueText } from "./one-line-json";

export type EdgeDirection = "in" | "out";

export function referenceLines(read: GraphReferences | string, direction: EdgeDirection): string[] {
  if (typeof read === "string") return [`- ${read}`];
  const edges = read.edges ?? [];
  if (edges.length === 0) return ["- none"];
  return edges.map((edge) => edgeLine(edge, direction));
}

const EDGE_WORDS: Readonly<Record<EdgeDirection, ReadonlyMap<GraphEdgeKind, string>>> = {
  out: new Map([["blocked_by", DISPATCH_NAMES.needs.toLowerCase()]]),
  in: new Map([
    ["blocked_by", DISPATCH_NAMES.needed_by.toLowerCase()],
    ["child_of", "parent of"],
    ["owned_by", "owns"],
    ["followed_by", "follows"],
  ]),
};

export function edgeWords(
  kinds: readonly GraphEdgeKind[],
  direction: EdgeDirection,
  dependencyKind?: string
): string {
  const named = EDGE_WORDS[direction];
  const words = kinds.map((kind) => named.get(kind) ?? kind).join(",");
  const detailed = dependencyKind === undefined ? words : `${words} (${dependencyKind})`;
  return direction === "in" && kinds.some((kind) => !named.has(kind))
    ? `${detailed} from`
    : detailed;
}

function isItemKind(kind: string | undefined): kind is ItemKind {
  return ITEM_KINDS.some((item) => item === kind);
}

export function edgeLine(edge: GraphEdge, direction: EdgeDirection): string {
  const { node } = edge;
  const words = edgeWords([edge.kind], direction, edge.dependency_kind);
  const head = edge.excerpt === undefined ? "" : `${textHead(edge.excerpt.text)} · `;
  const excerpt =
    node.deleted_at == null
      ? node.edited_at == null
        ? head
        : `${head}${editedMark(node.edited_at)} · `
      : `${deletedMark(node.deleted_at, node.deleted_by)} · `;
  const block = edge.block === undefined ? "" : ` (block ${edge.block.ref ?? edge.block.id})`;
  const parent = node.parent ?? undefined;
  const item =
    node.kind === "block" && node.document === undefined && isItemKind(parent?.kind)
      ? parent
      : undefined;
  const source =
    item === undefined
      ? `${nodeKindWord(node.kind)} ${node.ref ?? node.id}`
      : `${item.kind} ${item.ref ?? item.id} block ${node.block_id ?? node.id}`;
  return `- ${words} ${source} (${excerpt}${edge.created_at})${block}`;
}

function unavailableReason(error: unknown): string {
  return dispatchAnswered(error, 404) ? "unavailable" : `unavailable: ${messageFor(error)}`;
}

async function presentOrUnavailable<T>(
  cut: ReadCut | undefined,
  part: LeftOutPart,
  read: () => Promise<T>
): Promise<T | string> {
  if (cut !== undefined) return cut.leave(part);
  try {
    return await read();
  } catch (error) {
    return unavailableReason(error);
  }
}

export function graphReferences(
  client: DispatchClient,
  query: GraphReferencesQuery,
  cut?: ReadCut
): Promise<GraphReferences | string> {
  return presentOrUnavailable(cut, LEFT_OUT.graph, () => client.getReferences(query));
}

export async function linksEndingInside(
  client: DispatchClient,
  issueRef: string,
  cut?: ReadCut
): Promise<readonly string[]> {
  if (cut !== undefined) return [];
  try {
    const links = await client.readLinksWithin(issueRef);
    return links.flatMap((link) =>
      link.at === undefined
        ? []
        : [`${edgeLine(link, "in")} · at ${link.at.kind} ${link.at.ref ?? link.at.id}`]
    );
  } catch (error) {
    if (queryKeyUnknown(error, "within") || answeredByOlderBuild(error)) return [];
    return [`- links that end at a part of this issue: ${unavailableReason(error)}`];
  }
}

export function issueReferencesOrUnavailable(
  client: DispatchClient,
  key: string,
  cut?: ReadCut
): Promise<ReferenceSummaryV2 | IssueReferencesAnswer | string> {
  return presentOrUnavailable(cut, LEFT_OUT.issueReferences, async () => {
    try {
      return await client.getIssueReferenceSummary(key);
    } catch (error) {
      if (answeredByOlderBuild(error)) return client.getIssueReferences(key);
      if (!referencesTimedOut(error)) throw error;
      return client.getIssueReferenceSummary(key, { mentions: false }).catch(() => {
        throw error;
      });
    }
  });
}

export function issueCoverageOrReason(
  client: DispatchClient,
  key: string,
  cut?: ReadCut
): Promise<IssueCoverage | string> {
  return presentOrUnavailable(cut, LEFT_OUT.coverage, () => client.issueCoverage(key));
}

export function legionStateOrReason(
  client: DispatchClient,
  key: string,
  cut?: ReadCut
): Promise<IssueReadV2 | string> {
  return presentOrUnavailable(cut, LEFT_OUT.legion, () => client.issueLegion(key));
}

export async function graphSections(
  client: DispatchClient,
  ref: string,
  cut?: ReadCut
): Promise<string[]> {
  const [incoming, outgoing] = await Promise.all([
    graphReferences(client, { to: ref }, cut),
    graphReferences(client, { from: ref }, cut),
  ]);
  return graphSectionLines(incoming, outgoing);
}

export function graphSectionLines(
  incoming: GraphReferences | string,
  outgoing: GraphReferences | string,
  referencedBy: readonly string[] = referenceLines(incoming, "in")
): string[] {
  return [
    ...(typeof incoming === "string" ? [] : nodeLine(incoming.node)),
    "Referenced by:",
    ...referencedBy,
    "Links:",
    ...referenceLines(outgoing, "out"),
  ];
}

function nodeLine(node: GraphNode): string[] {
  if (node.made_by === undefined) return [];
  const fact = (by: Actor[] | null | undefined, time: string | null | undefined) =>
    `${by == null || by.length === 0 ? "nobody recorded" : by.map(actorText).join(", ")}${time == null ? "" : ` at ${time}`}`;
  const made = fact(node.made_by, node.made_at);
  const changed = fact(node.changed_by, node.changed_at);
  const { parent } = node;
  const partOf =
    parent == null
      ? ""
      : ` · part of ${parent.ref ?? `${nodeKindWord(parent.kind)} ${parent.id}`}${node.parent_version == null ? "" : ` (${isItemKind(parent.kind) ? "revision" : "version"} ${node.parent_version})`}`;
  return [
    `Node: ${nodeKindWord(node.kind)} ${node.ref ?? node.id} · made by ${made} · changed by ${changed}${partOf}`,
  ];
}

export type BlockNode = Pick<
  GraphNode,
  "block_id" | "document" | "changed_version" | "text" | "pin" | "deleted_at" | "edited_at"
>;

export function blockLines(
  node: BlockNode,
  ref: ParsedDispatchRef,
  typed?: ArtifactBlock | undefined,
  noun = "Block"
): string[] {
  const unit = ref.item === undefined ? "version" : "revision";
  const blockID = node.block_id ?? ref.block;
  const head =
    ref.item === undefined
      ? [
          `Block: ${blockID}`,
          ...(typed === undefined ? [] : [`Type: ${typed.type}`]),
          `Document: ${node.document ?? ref.holder}`,
          ...(typed?.attributes ?? []).map(
            ({ name, kind, value }) =>
              `${name}: ${value === "" ? "(empty)" : attributeValueText(kind, value)}`
          ),
          ...(node.changed_version === undefined
            ? []
            : [`Changed in version: ${node.changed_version}`]),
          ...(node.text === undefined ? [] : ["Text:", node.text]),
        ]
      : [
          `${withEditedMark(
            `${noun} ${blockID} of ${ref.item.kind} ${ref.item.id}${node.changed_version === undefined ? "" : ` (changed in revision ${node.changed_version})`}`,
            node.edited_at
          )}:`,
          ...(node.text === undefined ? [] : [node.text]),
        ];
  const { pin } = node;
  if (pin === undefined) return head;
  const state =
    pin.state === "saved"
      ? []
      : pin.state === "unchanged"
        ? [`Unchanged since ${unit} ${pin.version}.`]
        : pin.state === "changed"
          ? [
              `Changed since ${unit} ${pin.version}; last changed in ${unit} ${node.changed_version}.`,
            ]
          : [`Removed in ${unit} ${pin.removed_version}.`];
  return [
    ...head,
    `Pinned to ${unit}: ${pin.version}`,
    ...state,
    `Text at ${unit} ${pin.version}:`,
    pin.text,
  ];
}

export async function typedBlockOf(
  client: DispatchClient,
  ref: ParsedDispatchRef
): Promise<ArtifactBlock | undefined> {
  if (ref.item !== undefined || ref.block === undefined) return undefined;
  try {
    const blocks =
      ref.owner.kind === "project"
        ? await client.projectArtifactBlocks(ref.owner.project, ref.id)
        : await client.issueArtifactBlocks(ref.owner.issue, ref.id);
    return blocks.find((block) => block.id === ref.block);
  } catch {
    return undefined;
  }
}

export function askPartNoun(
  ask: AskWithTrees,
  node: Pick<GraphNode, "pin">,
  blockID: string
): string {
  if (ask.answer?.id === blockID) return "Answer";
  if ((ask.options ?? []).some((option) => option.id === blockID)) return "Option";
  const placed =
    (ask.revision ?? 0) > 0 &&
    (ask.options ?? []).every((option) => option.id !== undefined) &&
    (ask.answer === null || ask.answer.id !== undefined);
  return placed && node.pin?.state !== "removed" ? "Question" : "Part";
}
