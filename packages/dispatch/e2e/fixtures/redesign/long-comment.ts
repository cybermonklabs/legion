import { createComment } from "../../api";
import { wordsAtLength } from "./shape";

export const LONG_COMMENT_CHARACTERS = 191_667;
export const LONG_COMMENT_HEAD = "AMBER COMMENT HEAD";
export const LONG_COMMENT_TAIL = "ZINNIA COMMENT TAIL";

/** Paragraphs, a code block, a list and a link, with independent head/tail sentinels. */
export function longComment(): string {
  return wordsAtLength(
    LONG_COMMENT_CHARACTERS,
    `${LONG_COMMENT_HEAD}\n\nA synthetic paragraph.\n\n\`\`\`text\ncedar dune\n\`\`\`\n\n- Elm\n- Fern\n\n[Notes](https://example.com/notes)\n`,
    LONG_COMMENT_TAIL
  );
}

export async function seedLongComment(key: string) {
  const body = longComment();
  const comment = await createComment(key, { body });
  return { body, comment, key };
}
