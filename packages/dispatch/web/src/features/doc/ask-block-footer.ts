import type { ReactNode } from "react";

import type { Ask } from "../../api/types";
import type { AskBlockFacts } from "./typed-block-drawing";

export type AskBlockFooterChoice =
  | { readonly kind: "malformed"; readonly reason: string }
  | { readonly ask: Ask; readonly kind: "card" }
  | { readonly ask: Ask; readonly kind: "resolution" }
  | { readonly kind: "record" };

export interface AskBlockFooterInput {
  readonly ask: Ask | undefined;
  readonly facts: Pick<AskBlockFacts, "malformedReason" | "state">;
  readonly readOnly: boolean;
  readonly rowResolution: boolean;
}

export interface PlacedAskBlock {
  readonly ask?: Ask;
  readonly facts: AskBlockFacts;
  readonly readOnly: boolean;
  readonly rowResolution: boolean;
}

export interface AskBlockFooterHost {
  readonly hold: (target: HTMLElement) => (() => void) | undefined;
  readonly onPlaced: (
    block: PlacedAskBlock,
    own: ReactNode,
    instructions: HTMLElement | null
  ) => void;
}

export function samePlacedBlock(a: PlacedAskBlock, b: PlacedAskBlock): boolean {
  return (
    a.ask === b.ask &&
    a.readOnly === b.readOnly &&
    a.rowResolution === b.rowResolution &&
    a.facts === b.facts
  );
}

export function askBlockFooterChoice({
  ask,
  facts,
  readOnly,
  rowResolution,
}: AskBlockFooterInput): AskBlockFooterChoice {
  if (facts.malformedReason !== undefined) {
    return { kind: "malformed", reason: facts.malformedReason };
  }
  if (!readOnly && ask !== undefined) {
    return { ask, kind: "card" };
  }
  if (rowResolution && facts.state === "resolved" && ask?.state === "resolved") {
    return { ask, kind: "resolution" };
  }
  return { kind: "record" };
}

export interface AskBlockHeaderChoice {
  readonly answered: { readonly at: string | undefined; readonly by: string } | undefined;
  readonly carded: boolean;
  readonly copiedFrom: AskBlockFacts["copiedFrom"];
  readonly malformedReason: string | undefined;
}

export function askBlockHeaderChoice(
  footer: AskBlockFooterChoice,
  facts: AskBlockFacts,
  ask: Ask | undefined
): AskBlockHeaderChoice {
  const carded = footer.kind === "card" || footer.kind === "resolution";
  const malformed = footer.kind === "malformed";
  return {
    answered:
      !carded && facts.state === "answered"
        ? { at: facts.answeredAt, by: facts.answeredBy }
        : undefined,
    carded,
    copiedFrom: ask === undefined && !malformed ? facts.copiedFrom : undefined,
    malformedReason: malformed ? footer.reason : undefined,
  };
}
