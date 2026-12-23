import { MENTION_SIGN, mentionName } from "./dispatch-mention-sign";

export type ReferenceReading = "mention" | "name" | "words";

export type WordsFormatting = "plain" | "code" | "mixed";

export interface WordsPiece {
  readonly code: boolean;
  readonly formatting: string;
}

const WORD_FORMATTING_MARKS: readonly string[] = ["emphasis", "strong", "strike_through"];

export function wordsPieceUnder(
  marks: readonly {
    readonly type: { readonly name: string; readonly spec: { readonly code?: boolean } };
  }[]
): WordsPiece {
  return {
    code: marks.some((mark) => mark.type.spec.code === true),
    formatting: marks
      .map((mark) => mark.type.name)
      .filter((name) => WORD_FORMATTING_MARKS.includes(name))
      .sort()
      .join(" "),
  };
}

export function wordsFormatting(pieces: readonly WordsPiece[]): WordsFormatting {
  const [first, ...rest] = pieces;
  if (first === undefined) {
    return "plain";
  }
  if (rest.some((piece) => piece.code !== first.code || piece.formatting !== first.formatting)) {
    return "mixed";
  }
  return first.code ? "code" : "plain";
}

export const HARD_BREAK_PIECE: WordsPiece = { code: false, formatting: "hard break" };

export interface WrittenReference {
  readonly address: string;
  readonly party: boolean;
  readonly words?: string;
  readonly wordsFormatting?: WordsFormatting;
}

export function wordsAreAddress(words: string, address: string): boolean {
  return address === words || address === `http://${words}`;
}

export function isMentionWords(words: string, formatting: WordsFormatting = "plain"): boolean {
  return formatting === "plain" && words.startsWith(MENTION_SIGN);
}

export function referenceReading({
  address,
  party,
  words,
  wordsFormatting: formatting = "plain",
}: WrittenReference): ReferenceReading {
  if (words === undefined) {
    return "name";
  }
  if (formatting === "mixed") {
    return "words";
  }
  if (wordsAreAddress(words, address)) {
    return "name";
  }
  return party && isMentionWords(words, formatting) ? "mention" : "words";
}

export interface MentionedParty {
  readonly title: string | undefined;
  readonly known: boolean;
}

export function mentionDrawn(party: MentionedParty, shortForm: string): string | undefined {
  if (party.title !== undefined) {
    return mentionName(party.title);
  }
  return party.known ? mentionName(shortForm) : undefined;
}
