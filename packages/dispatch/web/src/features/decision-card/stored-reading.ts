import type { DisplayTree } from "../../api/types";
import { loadedEngine } from "../refs/engine-state";
import { warmMarkdownRenderer } from "../refs/markdown-engine";

/** One remembered reading, and the registrations of living holders that asked for it. */
interface HeldReading {
  readonly reading: DisplayTree;
  holders: number;
}

/** Readings held by living objects: a node, read answer or other holder. A reading goes when its
 *  last holder is collected. */
const readings = new Map<string, HeldReading>();
const held = new WeakMap<object, { readonly markdown: string; readonly reading: DisplayTree }>();
const releases = new FinalizationRegistry<string>((markdown) => {
  const entry = readings.get(markdown);
  if (entry === undefined) return;
  entry.holders -= 1;
  if (entry.holders === 0) readings.delete(markdown);
});

/** A plain line ending, used when a reader splits a code block's already parsed text into lines.
 *  It reads no Markdown syntax. */
export const LINE_FEED = /\r\n?|\n/gu;

/**
 * The reading of a stored text that arrived with no server tree (a missing-tree fallback): the
 * one engine's reading of it as the server reads a document's latest text for display, keeping
 * only the ids its Markdown names (`MarkdownEngine.read`). A caller with the server's tree draws
 * that tree and never asks here, so only a text with none starts the engine's load: until it has
 * loaded, the text reads as one paragraph of its literal characters, remembered nowhere, and a
 * caller that draws it reads it again once the load lands (`useLoadedMarkdownEngine`).
 *
 * A parsed reading is shared while any holder that asked for it lives, never evicted by a count
 * bound: a page of many nodes can repaint without parsing every one again. A holder asking for
 * the same text again registers no second time. A caller with no holder takes an existing shared
 * reading or one read for it alone; nothing holds that new reading forever.
 */
export function storedReading(markdown: string, holder?: object): DisplayTree {
  const own = holder === undefined ? undefined : held.get(holder);
  if (own?.markdown === markdown) return own.reading;
  if (loadedEngine() === undefined) {
    void warmMarkdownRenderer().catch(() => undefined);
    return literalReading(markdown);
  }
  if (holder === undefined) return readings.get(markdown)?.reading ?? parsedReading(markdown);
  let entry = readings.get(markdown);
  if (entry === undefined) {
    entry = { holders: 0, reading: parsedReading(markdown) };
    readings.set(markdown, entry);
  }
  entry.holders += 1;
  releases.register(holder, markdown);
  held.set(holder, { markdown, reading: entry.reading });
  return entry.reading;
}

/** How many stored texts the engine read in this process, so tests hold a repaint to the parses
 *  it actually made rather than to a machine's speed. */
let parses = 0;

export function storedTextParses(): number {
  return parses;
}

/** The reading of a text by the one assembly, with nothing remembered. Every Markdown family -
 *  plain paragraphs included - takes the same parse; no second grammar decides which text is
 *  plain, how paragraphs split, or what words a typed block holds. A piece of raw HTML stays the
 *  `html` node the engine read, less the characters it holds: a reading of a stored text is what
 *  its words are projected from, and raw HTML - an inline tag, the comment an agent's or the
 *  outbox's body ends with - is no word of the text, as the server's reading holds none of it
 *  (`wordsOf`). */
export function parsedReading(markdown: string): DisplayTree {
  const engine = loadedEngine();
  if (engine === undefined) return literalReading(markdown);
  parses += 1;
  const reading = engine.read(markdown)?.toJSON() as DisplayTree | undefined;
  return reading === undefined ? literalReading(markdown) : withoutHtmlCharacters(reading);
}

/** `node` with every `html` node under it holding no characters (`parsedReading`). */
function withoutHtmlCharacters(node: DisplayTree): DisplayTree {
  if (node.type === "html") return { type: "html" };
  const content = node.content as readonly DisplayTree[] | undefined;
  return content === undefined ? node : { ...node, content: content.map(withoutHtmlCharacters) };
}

/** A text whose engine is not available, shown as its own characters, not parsed into blocks. */
function literalReading(markdown: string): DisplayTree {
  if (markdown === "") return { type: "doc" };
  const paragraph = { content: [{ text: markdown, type: "text" }], type: "paragraph" };
  return { content: [paragraph], type: "doc" };
}
