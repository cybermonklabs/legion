import type { Ask, AskBlockArtifact } from "@legion/contracts";

export type BlockAsk = Pick<Ask, "block_id" | "block_artifact">;

export interface AskDecisionBlock {
  block_id: string;
  block_artifact: AskBlockArtifact;
}

export function isDecisionAsk<T extends BlockAsk>(ask: T): ask is T & AskDecisionBlock {
  return ask.block_id !== undefined && ask.block_id !== null && ask.block_artifact !== undefined;
}
