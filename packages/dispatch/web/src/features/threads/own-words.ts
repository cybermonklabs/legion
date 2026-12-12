// A box's own words, apart from Quote reply (`quote-reply.ts`): they are read with the engine a
// load has already resolved (`engine-state.ts`), so a check of what a box holds imports no module
// that loads the engine.
import { loadedEngine } from "../refs/engine-state";
import { syntaxRoot } from "../refs/syntax-tree";

/** The text `ownWords` read last and its answer: a box asks for its own words more than once on
 *  every draw, and the parse is read once per text. Only an engine's answer is kept. */
let lastOwnWords: { readonly text: string; readonly words: string } | undefined;

/** A box's text without the block quotes the one parser reads at its top level: the reader's own
 *  words. What a check of what the reader wrote reads - an empty answer, an answer shaped as a
 *  question - so a quote is never taken for it. The box warms the engine when it takes the
 *  focus; until it has loaded the whole text is the reader's. */
export function ownWords(text: string): string {
  if (lastOwnWords?.text === text) return lastOwnWords.words;
  const tree = loadedEngine()?.syntax(text);
  if (tree === undefined) return text;
  let words = "";
  let at = 0;
  for (const block of syntaxRoot(tree).children ?? []) {
    const start = block.position?.start.offset;
    const end = block.position?.end.offset;
    if (block.type !== "blockquote" || start === undefined || end === undefined) continue;
    words += text.slice(at, start);
    at = end;
  }
  words += text.slice(at);
  lastOwnWords = { text, words };
  return words;
}
