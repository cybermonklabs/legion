import type { ConstraintRead } from "@legion/contracts";

import { nodeStoreAddress } from "../graph-view/node-settle";
import { outlineKind } from "../outline/node-kind-tables";
import type { OutlineNode, OutlineSource } from "../outline/outline-source";
import type { LensRead, NodeLenses, ReasoningAuthor, RiskRead } from "./lens-api";
import { constraintWords, lensReference } from "./lens-model";

function text(node: OutlineNode, field: string): string | null {
  const value = node.attributes[field];
  return typeof value === "string" ? value : null;
}

function author(node: OutlineNode): ReasoningAuthor | null {
  const value = node.author[0];
  if (typeof value?.id !== "string") return null;
  if (value.kind === "user" || value.kind === "person") {
    return { id: value.id, kind: "person" };
  }
  return value.kind === "session" || value.kind === "agent"
    ? { id: value.id, kind: "session" }
    : null;
}

function standing(node: OutlineNode) {
  return {
    state: node.state as LensRead["state"],
    visibility: node.visibility as LensRead["visibility"],
  };
}

/** The Lens API accepts store addresses; global reasoning references also have this spelling. */
export function canonicalNodeAddress(node: Pick<OutlineNode, "id" | "kind">): string {
  const address = nodeStoreAddress(node);
  return node.kind === "lens" || node.kind === "risk" || node.kind === "constraint"
    ? `dispatch://${address}`
    : address;
}

function targets(source: OutlineSource, nodeId: string, kind: string): string[] {
  return source.tuples.flatMap((tuple) => {
    if (tuple.kind !== kind || tuple.from.id !== nodeId) return [];
    const node = source.nodes.get(tuple.to.id);
    return [canonicalNodeAddress(node ?? tuple.to)];
  });
}

function childrenOf(source: OutlineSource, nodeId: string): readonly OutlineNode[] {
  if (source.noRowNodes.has(nodeId)) {
    return [...source.nodes.values()].filter((child) => child.parent?.id === nodeId);
  }
  return (source.childrenByParent.get(nodeId) ?? []).map((placement) => placement.node);
}

function lensRead(source: OutlineSource, node: OutlineNode): LensRead {
  const kindId = source.tuples.find(
    (tuple) => tuple.kind === "has_kind" && tuple.from.id === node.id
  )?.to.id;
  const kind = kindId === undefined ? undefined : source.nodes.get(kindId);
  const children = childrenOf(source, node.id);
  return {
    ...standing(node),
    address: canonicalNodeAddress(node),
    author: author(node),
    created_at: node.made_at ?? "",
    findings: children.flatMap((child) =>
      outlineKind(child) === "lens_block"
        ? [
            {
              ...standing(child),
              address: canonicalNodeAddress(child),
              rank: typeof child.rank === "number" ? child.rank : 0,
              text: child.text,
            },
          ]
        : []
    ),
    kind: kind === undefined ? null : { id: kind.id, words: text(kind, "words") ?? kind.text },
    on: node.parent === null ? null : canonicalNodeAddress(node.parent),
    risks: children.flatMap((child): RiskRead[] =>
      outlineKind(child) === "risk"
        ? [
            {
              ...standing(child),
              address: canonicalNodeAddress(child),
              early_warning: text(child, "early_warning") ?? "",
              heading: text(child, "heading") ?? child.text,
              prevented_by: targets(source, child.id, "prevented_by"),
              prevention: text(child, "prevention") ?? "",
            },
          ]
        : []
    ),
    triggered: targets(source, node.id, "triggered"),
    triggered_by: targets(source, node.id, "triggered_by"),
    verdict: text(node, "verdict") ?? (kind === undefined ? node.text : null),
  };
}

/** The canonical answer supplies first paint. Only an invocation refresh uses the Lens API;
 * no per-row catalogue or duplicate outline request is made while the page opens. */
export function canonicalNodeLenses(source: OutlineSource, node: OutlineNode): NodeLenses {
  return {
    chains: [],
    lens: outlineKind(node) === "lens" ? lensRead(source, node) : null,
    lenses: childrenOf(source, node.id).flatMap((child) =>
      outlineKind(child) === "lens" ? [lensRead(source, child)] : []
    ),
    on: { ...standing(node), address: canonicalNodeAddress(node), kind: node.kind },
  };
}

export function canonicalConstraint(node: OutlineNode): ConstraintRead {
  return {
    ...standing(node),
    address: canonicalNodeAddress(node),
    author: author(node),
    created_at: node.made_at ?? "",
    id: node.id,
    measurement: text(node, "measurement"),
    reference: text(node, "reference"),
    standard: text(node, "standard") ?? (text(node, "measurement") === null ? node.text : null),
    taken_where: text(node, "taken_where"),
    value: text(node, "value"),
  };
}

export function canonicalConstraints(source: OutlineSource, node: OutlineNode, issueKey: string) {
  return source.tuples.flatMap((tuple) => {
    if (tuple.kind !== "constrained_by" || tuple.from.id !== node.id) return [];
    const constraint = source.nodes.get(tuple.to.id);
    if (constraint === undefined) return [];
    const address = canonicalNodeAddress(constraint);
    return [
      {
        ...lensReference(issueKey, address),
        words: constraintWords(canonicalConstraint(constraint)),
      },
    ];
  });
}
