import type { ConstraintRead } from "@legion/contracts";

import { ApiError } from "../../../api/client";
import { addressPath } from "../../../lib/page-address";
import {
  isOutlineKind,
  lensEligibility,
  nodeRenderers,
  type OutlineKind,
  outlineKind,
} from "../outline/node-kind-tables";
import type { OutlineHost } from "../outline/outline-source";
import type {
  LensFindingRead,
  LensInvoked,
  LensKindRead,
  LensRead,
  NodeLenses,
  ReasoningAuthor,
  RiskRead,
} from "./lens-api";

export const LENS_WORDS = Object.freeze({
  act: "Lens",
  catalogueLoading: "Loading lens kinds…",
  catalogueFailed: "Could not read the lens kinds.",
  catalogueEmpty: "No lens kinds in the catalogue.",
  examining: "Examining…",
  invokeFailed: "The lens could not examine this node.",
  targetGone: "This node is gone. No lens was added.",
  noVerdict: "No verdict yet",
  noKind: "Lens",
  earlyWarning: "Early warning",
  prevention: "Prevention",
  preventedBy: "Prevented by",
  preventedByNothing: "Prevented by nothing",
  triggeredBy: "Triggered by",
  triggered: "Triggered",
  wholeChain: "Show the whole chain",
  chainTitle: "The whole chain",
  chainLoading: "Loading the whole chain…",
  chainFailed: "Could not read the whole chain.",
  chainGone: "This lens or its chain is no longer available.",
  chainCut: "More lenses past this one",
  readNode: "Examined",
  next: "Show the next 50",
  left: "left",
  constrainedBy: "Constrained by",
  source: "Source",
  measurement: "Measurement",
  value: "Value",
  takenWhere: "Where",
  added: "Lens added.",
  openGraph: "Open it in Graph",
  refreshFailed: "The lens was added, but its read failed.",
});

export type LensPlacement = "row" | "memo" | "margin";

export interface LensTarget {
  readonly address: string;
  readonly kind: string;
  readonly supertag?: string;
}

export function lensControlEligible(target: LensTarget): boolean {
  const kind = outlineKind({ kind: target.kind, supertag: target.supertag ?? "" });
  return kind !== undefined && lensEligibility[kind];
}

/** A lens read never determines membership. Only the host can say its node is drawn. */
export function drawsLenses(
  view: OutlineHost,
  placement: LensPlacement,
  nodeDrawn: boolean
): boolean {
  return (
    nodeDrawn &&
    (placement === "margin" || view === "conversation" || view === "graph" || view === "documents")
  );
}

/** A lens's UUID, or a finding's stored `lens/<uuid>#<block>` identity, never its label. */
export function lensNodeId(address: string): string {
  const stored = address.replace(/^dispatch:\/\//, "").replace(/@v\d+$/, "");
  if (stored.includes("#b-")) return stored.replace("#b-", "#");
  return stored.slice(stored.lastIndexOf("/") + 1);
}

export function lensGraphHref(issueKey: string, address?: string): string {
  const query = new URLSearchParams({ issue_page: "new" });
  if (address !== undefined) query.set("node", lensNodeId(address));
  return addressPath(`/issues/${encodeURIComponent(issueKey)}/graph`, query);
}

export interface LensChip {
  readonly address: string;
  readonly words: string;
  readonly href?: string;
  /** A catalogue constraint is context, not a navigable node of the issue. */
  readonly catalogue?: boolean;
}

export type LensNameLookup = (address: string) => string | undefined;

/** Until its words arrive, keep a chip with the target's kind word and Graph destination. */
export function lensReference(
  issueKey: string,
  address: string,
  name?: LensNameLookup
): LensChip {
  const stored = address.replace(/^dispatch:\/\//, "");
  const head = stored.split("/")[0] ?? "";
  let kind: OutlineKind = isOutlineKind(head) ? head : "block";
  if (head === "lens" && stored.includes("#")) kind = "lens_block";
  const word = nodeRenderers[kind].label;
  return { address, words: name?.(address) ?? word, href: lensGraphHref(issueKey, address) };
}

export interface LensFindingModel {
  readonly id: string;
  readonly finding: LensFindingRead;
}

export interface LensRiskModel {
  readonly id: string;
  readonly risk: RiskRead;
  readonly checks: readonly LensChip[];
}

export interface LensRowModel {
  readonly id: string;
  readonly lens: LensRead;
  readonly kindWords: string;
  readonly verdict: string;
  readonly author: ReasoningAuthor | null;
  readonly time: string;
  readonly findings: readonly LensFindingModel[];
  readonly risks: readonly LensRiskModel[];
  readonly triggeredBy: readonly LensChip[];
  readonly triggered: readonly LensChip[];
  readonly on: LensChip | null;
}

export interface LensChainCut {
  readonly seed: string;
  readonly stoppedAt: LensChip | null;
  readonly count: number;
}

export interface LensListModel {
  readonly lenses: readonly LensRowModel[];
  readonly chains: readonly LensChainCut[];
}

export function projectLens(
  lens: LensRead,
  issueKey: string,
  name?: LensNameLookup
): LensRowModel {
  const chip = (address: string) => lensReference(issueKey, address, name);
  return {
    id: lensNodeId(lens.address),
    lens,
    kindWords: lens.kind?.words ?? LENS_WORDS.noKind,
    verdict: lens.verdict?.trim() ? lens.verdict : LENS_WORDS.noVerdict,
    author: lens.author,
    time: lens.created_at,
    findings: (lens.findings ?? []).map((finding) => ({ id: lensNodeId(finding.address), finding })),
    risks: (lens.risks ?? []).map((risk) => ({
      id: lensNodeId(risk.address),
      risk,
      checks: (risk.prevented_by ?? []).map((address) => ({
        ...chip(address),
        words: name?.(address) ?? "Check",
      })),
    })),
    triggeredBy: (lens.triggered_by ?? []).map(chip),
    triggered: (lens.triggered ?? []).map(chip),
    on: lens.on === null ? null : chip(lens.on),
  };
}

function lensNames(read: NodeLenses, name?: LensNameLookup): LensNameLookup {
  const held = new Map<string, string>();
  const add = (lens: LensRead) => held.set(lens.address, lens.kind?.words ?? LENS_WORDS.noKind);
  for (const lens of read.lenses ?? []) add(lens);
  if (read.lens !== null) add(read.lens);
  for (const chain of read.chains ?? []) for (const lens of chain.lenses ?? []) add(lens);
  return (address) => name?.(address) ?? held.get(address);
}

export function projectLensList({
  read,
  issueKey,
  view,
  placement = "row",
  nodeDrawn,
  name,
}: {
  readonly read: NodeLenses;
  readonly issueKey: string;
  readonly view: OutlineHost;
  readonly placement?: LensPlacement;
  readonly nodeDrawn: boolean;
  readonly name?: LensNameLookup;
}): LensListModel {
  if (!drawsLenses(view, placement, nodeDrawn)) return { lenses: [], chains: [] };
  const names = lensNames(read, name);
  return {
    // The read already supplies invocation order. Neither dates nor IDs re-sort it.
    lenses: (read.lenses ?? []).map((lens) => projectLens(lens, issueKey, names)),
    chains: (read.chains ?? []).flatMap((chain) => {
      const first = chain.lenses?.[0];
      if (first === undefined) return [];
      return [
        {
          seed: first.address,
          stoppedAt:
            chain.stopped_at === null
              ? null
              : lensReference(issueKey, chain.stopped_at, names),
          count: chain.lenses?.length ?? 0,
        },
      ];
    }),
  };
}

/** A whole-chain answer contains no placed lenses; its chain is the complete result. */
export function projectLensChain(
  read: NodeLenses,
  issueKey: string,
  name?: LensNameLookup
): readonly LensRowModel[] {
  const names = lensNames(read, name);
  return (read.chains?.[0]?.lenses ?? []).map((lens) => projectLens(lens, issueKey, names));
}

export type LensCatalogueState =
  | { readonly phase: "lens-catalogue/loading" }
  | { readonly phase: "lens-catalogue/failed"; readonly reason: string }
  | { readonly phase: "lens-catalogue/ready"; readonly kinds: readonly LensKindRead[] };

export function lensCatalogueState(
  kinds: readonly LensKindRead[] | undefined,
  error: unknown,
  fetching: boolean
): LensCatalogueState {
  if (kinds !== undefined) return { phase: "lens-catalogue/ready", kinds };
  if (fetching || error == null) return { phase: "lens-catalogue/loading" };
  return {
    phase: "lens-catalogue/failed",
    reason: error instanceof Error ? error.message : LENS_WORDS.catalogueFailed,
  };
}

export type LensLanding =
  | {
      readonly kind: "focus";
      readonly address: string;
      readonly id: string;
      readonly placement: LensPlacement;
    }
  | { readonly kind: "status"; readonly href: string };

export function lensLanding(
  view: OutlineHost,
  placement: LensPlacement,
  issueKey: string,
  address: string | undefined
): LensLanding {
  if (address !== undefined && drawsLenses(view, placement, true)) {
    return { kind: "focus", address, id: lensNodeId(address), placement };
  }
  return { kind: "status", href: lensGraphHref(issueKey, address) };
}

export interface LensRefusal {
  readonly kind: "gone" | "refused";
  readonly sentence: string;
}

export function lensRefusal(error: unknown): LensRefusal {
  if (error instanceof ApiError && (error.status === 404 || error.code === "NODE_GONE")) {
    return { kind: "gone", sentence: `${LENS_WORDS.targetGone} ${error.message}` };
  }
  return {
    kind: "refused",
    sentence: error instanceof Error ? error.message : LENS_WORDS.invokeFailed,
  };
}

export type LensInvokeState =
  | { readonly phase: "lens-invoke/idle" }
  | { readonly phase: "lens-invoke/pending"; readonly kind: LensKindRead }
  | {
      readonly phase: "lens-invoke/success";
      readonly invoked: LensInvoked | null;
      readonly landing: LensLanding;
      readonly refreshFailed: boolean;
    }
  | { readonly phase: "lens-invoke/refused"; readonly refusal: LensRefusal };

export type LensInvokeEvent =
  | { readonly type: "pick"; readonly kind: LensKindRead }
  | {
      readonly type: "succeeded";
      readonly invoked: LensInvoked | null;
      readonly landing: LensLanding;
      readonly refreshFailed: boolean;
    }
  | { readonly type: "refused"; readonly error: unknown }
  | { readonly type: "dismiss" };

export function lensInvokeReducer(state: LensInvokeState, event: LensInvokeEvent): LensInvokeState {
  switch (event.type) {
    case "pick":
      return state.phase === "lens-invoke/pending"
        ? state
        : { phase: "lens-invoke/pending", kind: event.kind };
    case "succeeded":
      return state.phase !== "lens-invoke/pending"
        ? state
        : {
            phase: "lens-invoke/success",
            invoked: event.invoked,
            landing: event.landing,
            refreshFailed: event.refreshFailed,
          };
    case "refused":
      return state.phase !== "lens-invoke/pending"
        ? state
        : { phase: "lens-invoke/refused", refusal: lensRefusal(event.error) };
    case "dismiss":
      return state.phase === "lens-invoke/pending" ? state : { phase: "lens-invoke/idle" };
  }
}

export function constraintWords(constraint: ConstraintRead): string {
  return constraint.standard ?? constraint.measurement ?? "Constraint";
}
