import type { BlockItemKind } from "./block-reference";

export const BLOCK_ITEM_WORDS = Object.freeze({
  ask: "question",
  comment: "comment",
  message: "message",
} as const satisfies Record<BlockItemKind, string>);
