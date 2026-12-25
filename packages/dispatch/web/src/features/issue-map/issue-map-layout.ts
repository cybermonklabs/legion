import type { IssueMapResponse } from "@legion/contracts";
import type { ElkExtendedEdge, ElkNode } from "elkjs/lib/elk-api.js";

import {
  MAP_CONTENT_LEFT as CONTENT_LEFT,
  MAP_TILE_GAP as GRID_GAP,
  type MapProfile,
  mapTileSize,
  MAP_PADDING as PADDING,
} from "./issue-map-profile";
import { drawnCards } from "./issue-map-words";

const HEADING_HEIGHT = 30;
const GROUP_GAP = 20;

export interface MapPoint {
  readonly x: number;
  readonly y: number;
}

interface MapTile extends MapPoint {
  readonly key: string;
  readonly width: number;
  readonly height: number;
}

interface MapEdge {
  readonly kind: "parent" | "dependency";
  readonly from: string;
  readonly to: string;
}

interface MapLine extends MapEdge {
  readonly points: readonly MapPoint[];
}

interface MapGroup {
  readonly y: number;
  readonly count: number;
  readonly kind: "related" | "other" | "children";
}

export interface IssueMapLayout {
  readonly width: number;
  readonly height: number;
  readonly groups: readonly MapGroup[];
  readonly tiles: readonly MapTile[];
  readonly lines: readonly MapLine[];
  readonly parent: Omit<MapTile, "key">;
  readonly trunk: string;
}

export async function arrangeIssueMap(
  answer: IssueMapResponse,
  profile: MapProfile,
  layoutGraph: (graph: ElkNode) => Promise<ElkNode>
): Promise<IssueMapLayout> {
  const cards = drawnCards(answer);
  const drawnKeys = new Set(cards.map(({ key }) => key));
  const edges: MapEdge[] = [];
  for (const { from, to } of answer.arrows ?? []) {
    if (drawnKeys.has(from) && drawnKeys.has(to)) edges.push({ kind: "dependency", from, to });
  }
  for (const { head, cards: descendants } of answer.lanes ?? []) {
    if (head === null) continue;
    for (const { key } of descendants ?? [])
      edges.push({ kind: "parent", from: head.key, to: key });
  }
  const edgeIds = new Map(edges.map((edge) => [`${edge.kind}:${edge.from}:${edge.to}`, edge]));
  const linkedKeys = new Set(edges.flatMap(({ from, to }) => [from, to]));
  const linked = cards.filter(({ key }) => linkedKeys.has(key));
  const independent = cards.filter(({ key }) => !linkedKeys.has(key));
  const size = mapTileSize(profile);
  const parent = { x: 12, y: 8, width: 216, height: 44 };
  const tiles: MapTile[] = [];
  const lines: MapLine[] = [];
  const groups: MapGroup[] = [];
  let top = 66;
  let width = parent.x + parent.width + PADDING;

  if (linked.length > 0) {
    groups.push({ count: linked.length, kind: "related", y: top });
    top += HEADING_HEIGHT;
    const graph = await layoutGraph({
      id: "children",
      layoutOptions: {
        "elk.algorithm": "layered",
        "elk.direction": "RIGHT",
        "elk.edgeRouting": "ORTHOGONAL",
        "elk.layered.layering.strategy": "NETWORK_SIMPLEX",
        "elk.layered.spacing.edgeEdgeBetweenLayers": "6",
        "elk.layered.spacing.nodeNodeBetweenLayers": profile.compact ? "24" : "32",
        "elk.padding": "[top=0,left=0,bottom=0,right=0]",
        "elk.spacing.nodeNode": "10",
      },
      children: linked.map(({ key }) => ({ id: key, ...size })),
      edges: Array.from(
        edgeIds,
        ([id, { from, to }]): ElkExtendedEdge => ({
          id,
          sources: [from],
          targets: [to],
        })
      ),
    });
    for (const { id, x = 0, y = 0 } of graph.children ?? []) {
      tiles.push({ key: id, x: x + CONTENT_LEFT, y: y + top, ...size });
    }
    for (const { id, sections } of graph.edges ?? []) {
      const edge = edgeIds.get(id);
      const section = sections?.[0];
      if (edge === undefined || section === undefined || sections?.length !== 1) {
        throw new Error(`Missing route for map edge ${id}`);
      }
      const points = [section.startPoint, ...(section.bendPoints ?? []), section.endPoint].map(
        ({ x, y }) => ({ x: x + CONTENT_LEFT, y: y + top })
      );
      lines.push({ ...edge, points });
    }
    if (
      tiles.length !== linked.length ||
      lines.length !== edgeIds.size ||
      graph.width === undefined ||
      graph.height === undefined
    ) {
      throw new Error("ELK did not lay out the entire issue graph");
    }
    width = Math.max(width, CONTENT_LEFT + graph.width + PADDING);
    top += graph.height + (independent.length > 0 ? GROUP_GAP : 0);
  }

  if (independent.length > 0) {
    groups.push({
      count: independent.length,
      kind: linked.length === 0 ? "children" : "other",
      y: top,
    });
    top += HEADING_HEIGHT;
    const columns = Math.min(profile.columns, independent.length);
    const strideX = size.width + GRID_GAP;
    const strideY = size.height + GRID_GAP;
    for (const [index, { key }] of independent.entries()) {
      tiles.push({
        key,
        x: CONTENT_LEFT + (index % columns) * strideX,
        y: top + Math.floor(index / columns) * strideY,
        ...size,
      });
    }
    width = Math.max(width, CONTENT_LEFT + columns * strideX - GRID_GAP + PADDING);
    top += Math.ceil(independent.length / columns) * strideY - GRID_GAP;
  }

  const lastGroup = groups.at(-1);
  const trunk =
    lastGroup === undefined
      ? ""
      : `M18 ${parent.y + parent.height} V${lastGroup.y + 10} ${groups.map(({ y }) => `M18 ${y + 10} H${CONTENT_LEFT - 8}`).join(" ")}`;
  return {
    width: Math.ceil(width),
    height: Math.ceil(top + PADDING),
    groups,
    tiles,
    lines,
    parent,
    trunk,
  };
}
