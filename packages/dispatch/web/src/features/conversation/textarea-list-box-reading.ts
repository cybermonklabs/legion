import {
  type Block,
  codeFence,
  emptyItemChain,
  footnotePrefix,
  lineStart,
  lineView,
  type Probe,
  type ProbedRead,
  probedBlocks,
  type Reading,
  readLines,
  readSource,
  type SourceLine,
} from "./textarea-list-reading";
import {
  containingItems,
  continuedItem,
  holdsBlocks,
  itemBlockOnLine,
  locate,
  nestedItems,
} from "./textarea-list-tree";

/** The box's reading of its whole text: micromark's tree with the chains of empty items the box
 *  reads in a line of markers alone under an item's words, and each line's pieces in that reading.
 *  Each key plans in it and the read-back reads it, so a plan and its check read a text alike. */

/** The last readings made: a key reads its text many times while it plans, and its read-back
 *  reads the text it writes too. */
const readings = new Map<string, Reading>();
const KEPT_READINGS = 4;

/** Whether `emptyItemChain` holds for each line of the last text `sourceReading` read, by the line
 *  from its first marker or its content on: a key reads several texts that share most of their
 *  lines, and an outline repeats the same marker lines. Only the last text's are kept: they are
 *  slices of that text, which would otherwise stay held after the readings let it go. */
let lastChainLines: ReadonlyMap<string, boolean> = new Map();

/** Marker-only lines directly under an item's paragraph can supply empty sub-items that raw
 *  CommonMark absorbs into words or setext headings. Each such line is a candidate, and the box
 *  holds it as a chain of empty items only where it still belongs to an item, as its sublist, once
 *  a blank line (its probe) parts it from the paragraph above. A candidate that its probe would
 *  make code or take out of its item stays words, as CommonMark reads it, so its probe judges no
 *  other line: whatever stands above an item's words, a lazy line included, a chain under them
 *  stays a chain. Both block readings and the line pieces keep their offsets in the original
 *  text. */
function sourceReading(text: string): Reading {
  const kept = readings.get(text);
  if (kept !== undefined) return kept;
  const own = readSource(text);
  const tree = own.blocks;
  let lines = readLines(text, own);
  const raw = lines;
  const chainLines: {
    readonly at: number;
    readonly number: number;
    readonly probe: Probe;
    /** The column where the line's markers start, and the quotes before them. */
    readonly column: number;
    readonly quotes: number;
  }[] = [];
  const judged = new Map<string, boolean>();
  let number = 0;
  for (const line of lines.values()) {
    number++;
    const at = line.pieces.find((piece) => piece.kind === "list")?.start ?? line.contentStart;
    const tail = text.slice(at, line.end);
    const chain = judged.get(tail) ?? lastChainLines.get(tail) ?? emptyItemChain(tail);
    judged.set(tail, chain);
    if (!chain) continue;
    let quote = line.pieces.length - 1;
    while (quote >= 0 && (line.pieces[quote].kind !== "quote" || line.pieces[quote].end > at))
      quote--;
    const quotes = text.slice(line.start, line.pieces[quote]?.end ?? line.start);
    const before = line.pieces.filter((piece) => piece.end <= at);
    const last = before.at(-1);
    chainLines.push({
      at,
      column: last === undefined ? 0 : last.column + last.columns,
      number,
      probe: { at: line.start, text: `${quotes}\n` },
      quotes: before.filter((piece) => piece.kind === "quote").length,
    });
  }
  lastChainLines = judged;
  // Whether the candidate at `index` would leave the item whose words it goes on with in `blocks`,
  // or read as that item's code, once its probe goes before it: where it misses a quote marker or a
  // footnote definition's prefix the item stands in or the item's content column, or starts four or
  // more columns past it. Such a line is no chain under those words. Where `blocks` holds the
  // line's probe (`probed`), those words are the ones that end right above it. An item that `text`
  // holds no marker line of, as one only a probe makes, is left to the reads.
  const isApart = (blocks: readonly Block[], index: number, probed: boolean) => {
    const chain = chainLines[index];
    const above = chain.number - 1;
    const item = (
      probed
        ? itemBlockOnLine(
            blocks,
            above,
            (child) =>
              (child.type === "paragraph" || child.type === "heading") &&
              child.position?.end.line === above
          )
        : continuedItem(blocks, chain.number, false)
    )?.item.position?.start.offset;
    if (item === undefined) return false;
    const line = raw.get(lineStart(text, item));
    const marker = line?.pieces.find((piece) => piece.kind === "list" && piece.start === item);
    if (line === undefined || marker === undefined) return false;
    const holders = line.pieces.filter((piece) => piece.end <= item);
    const quotes = holders.filter((piece) => piece.kind === "quote").length;
    const definitions = holders.filter(footnotePrefix).length;
    if (chain.quotes < quotes) return true;
    const content = marker.column + marker.width - lineView(line, quotes, definitions).baseColumn;
    const own = raw.get(lineStart(text, chain.at));
    if (own === undefined) return false;
    const view = lineView(own, quotes, definitions);
    if (view.definitions < definitions) return true;
    const column = chain.column - view.baseColumn;
    return column < content || column >= content + 4;
  };
  // `isApart` walks a whole reading for each candidate, and a pass and the trial after it, or the
  // trial's drop and its batch, ask it of the same reading.
  const judgedApart = new Map<readonly Block[], Map<number, boolean>>();
  const apart = (blocks: readonly Block[], index: number, probed: boolean) => {
    let judged = judgedApart.get(blocks);
    if (judged === undefined) {
      judged = new Map();
      judgedApart.set(blocks, judged);
    }
    const key = probed ? -index - 1 : index;
    let found = judged.get(key);
    if (found === undefined) {
      found = isApart(blocks, index, probed);
      judged.set(key, found);
    }
    return found;
  };
  // Each pass reads the held candidates' probes and settles the lines through the first one that
  // changed. A line that turns held settles only once a read with its own probe has kept it under
  // the words, and a line that turns unheld drops its probe from the reads that judge the lines
  // below it, also when no candidate stays held. A candidate that is `apart` in a read is never
  // held in it, so it costs no pass. Once a settled chain survives, its own marker-only items must
  // not split the batch of later chains. Quote boundaries still separate ownership, even inside a
  // chain's item.
  const held = chainLines.map(
    (chain, index) => underItemWords(tree, chain.number) && !apart(tree, index, false)
  );
  let read: readonly Block[] = tree;
  let allHeld: readonly Block[] | undefined;
  // A pass can probe exactly the candidates a trial's last read probed, and a reading of the text
  // with the same probes is the same reading, so each set of probes is read once, its line
  // pieces included.
  const probedReads = new Map<string, ProbedRead>();
  const probedRead = (probes: readonly Probe[]): ProbedRead => {
    const key = JSON.stringify(probes.map(({ at, text: line }) => [at, line]));
    let found = probedReads.get(key);
    if (found === undefined) {
      found = probedBlocks(text, probes);
      probedReads.set(key, found);
    }
    return found;
  };
  const probed = (probes: readonly Probe[]): readonly Block[] => probedRead(probes).blocks;
  // Where the tree nests in an item a candidate that it holds no chain and that no item's words
  // leave `apart`, as a chain line that only a chain above it puts under words, the first pass's
  // read of the tree's held probes would settle only the candidates above its first change, and
  // the trial's batch read from the tree's own reading settles them alike, so that read is left
  // out. This rests on a premise that holds over the box's text sets rather than by proof: a
  // candidate's status depends only on the probes at or above its line.
  const treeNested = nestedItems(tree);
  let fromTree =
    held.includes(true) &&
    chainLines.some(
      (chain, index) => !held[index] && treeNested.has(chain.at) && !apart(tree, index, false)
    );
  for (let settled = 0; ; ) {
    const inRead = held.slice();
    if (fromTree) {
      fromTree = false;
      read = tree;
    } else {
      const probes = chainLines.filter((_, index) => inRead[index]).map(({ probe }) => probe);
      read = allHeld ?? (probes.length === 0 ? tree : probed(probes));
      allHeld = undefined;
      let changed = -1;
      for (let index = settled; index < chainLines.length; index++) {
        const line = chainLines[index].number;
        const now =
          (inRead[index] ? afterItemWords(read, line) : underItemWords(read, line)) &&
          !apart(read, index, inRead[index]);
        if (now === held[index]) continue;
        held[index] = now;
        if (changed === -1) changed = index;
      }
      if (changed === -1) break;
      settled = held[changed] ? changed : changed + 1;
      if (settled === chainLines.length || !held.slice(0, settled).includes(true)) continue;
    }
    // The trial probes every unsettled candidate but those that go on with words they would
    // leave in this read. Where its own read finds probed candidates `apart`, as one whose context
    // only the trial's earlier chains settle, it is read once more without their probes.
    let trial = new Set(
      chainLines.flatMap((_, index) =>
        (index < settled ? held[index] : inRead[index] || !apart(read, index, false)) ? [index] : []
      )
    );
    let all = probed([...trial].map((index) => chainLines[index].probe));
    const drop = [...trial].filter((index) => index >= settled && apart(all, index, true));
    if (drop.length > 0) {
      trial = new Set([...trial].filter((index) => !drop.includes(index)));
      all = probed([...trial].map((index) => chainLines[index].probe));
    }
    // A later candidate that the trial reading does not hold still joins the batch, as not held,
    // where the item of a candidate the batch holds contains it, through any quote between them
    // (`containingItems`): it is one of that chain's own items, which do not split the batch. So
    // does one that is `apart` there and whose probe the trial left out. Any other candidate the
    // trial reading does not hold ends the batch there.
    const containers = containingItems(all);
    const batched = new Set<number>();
    for (let index = 0; index < settled; index++) {
      if (held[index]) batched.add(chainLines[index].at);
    }
    let run = settled;
    let sameProbes = true;
    for (; run < chainLines.length; run++) {
      if (apart(all, run, trial.has(run))) {
        if (trial.has(run)) break;
        held[run] = false;
        continue;
      }
      const chain = chainLines[run];
      const now = afterItemWords(all, chain.number);
      if (!now) {
        let parent = containers.get(chain.at);
        while (parent !== undefined && !batched.has(parent)) parent = containers.get(parent);
        if (parent === undefined) break;
        sameProbes = false;
      } else {
        batched.add(chain.at);
      }
      held[run] = now;
    }
    if (run === settled) continue;
    settled = run;
    if (run === chainLines.length && sameProbes) allHeld = all;
  }
  const candidates = chainLines.filter((_, index) => held[index]);
  let blocks: readonly Block[] = tree;
  let chains: ReadonlySet<number> = new Set();
  if (candidates.length > 0) {
    const nested = nestedItems(read);
    const accepted = candidates.filter(({ at }) => nested.has(at));
    if (accepted.length > 0) {
      let probes = accepted.map(({ probe }) => probe);
      chains = new Set(probes.map(({ at }) => at));
      blocks = accepted.length === candidates.length ? read : probed(probes);
      // An item that micromark starts right after a line the box reads as indented code
      // starts there in the box too: a heading the box then drops, put before its line, ends that
      // code, as no blank line does for micromark.
      const freed = itemsAfterBoxCode(text, blocks, tree);
      if (freed.length > 0) {
        probes = [...probes, ...freed].sort((a, b) => a.at - b.at);
        const freedBlocks = [...probedRead(probes).blocks];
        dropHeadingsAt(freedBlocks, new Set(freed.map(({ at }) => at)));
        blocks = freedBlocks;
      }
      const final = probedRead(probes);
      lines = readLines(text, final, final.source, final.original, final.inserted);
    }
  }
  const reading = { blocks, chains, lines, tree };
  for (const old of readings.keys()) {
    if (readings.size < KEPT_READINGS) break;
    readings.delete(old);
  }
  readings.set(text, reading);
  return reading;
}

/** The probes that free each line where `blocks`, the box's reading of `text`, starts a paragraph
 *  right after indented code and `tree`, micromark's reading, starts a list item: micromark
 *  starts no item that cannot interrupt a paragraph, as an empty one or one numbered other than 1,
 *  while it holds indented code open, blank lines between included. Each is an empty heading with
 *  the line's own quotes and indent, which ends the code and leaves the line in its blocks. */
function itemsAfterBoxCode(
  text: string,
  blocks: readonly Block[],
  tree: readonly Block[]
): Probe[] {
  const itemLines = new Set<number>();
  const items = (nodes: readonly Block[]) => {
    for (const node of nodes) {
      if (node.type === "listItem" && node.position !== undefined) {
        itemLines.add(node.position.start.line);
      }
      if (holdsBlocks(node)) items(node.children);
    }
  };
  items(tree);
  const probes: Probe[] = [];
  const visit = (nodes: readonly Block[]) => {
    for (const [index, node] of nodes.entries()) {
      const code = nodes[index - 1];
      const start = node.position?.start;
      if (
        node.type === "paragraph" &&
        code?.type === "code" &&
        start?.offset !== undefined &&
        itemLines.has(start.line) &&
        codeFence(text, code.position?.start.offset ?? 0) === undefined
      ) {
        const at = lineStart(text, start.offset);
        probes.push({ at, text: `${text.slice(at, start.offset)}#\n` });
      }
      if (holdsBlocks(node)) visit(node.children);
    }
  };
  visit(blocks);
  return probes;
}

/** Takes out of `nodes`, at any depth, each empty heading that a probe put in at one of `ats`,
 *  which reads as no place of the text. */
function dropHeadingsAt(nodes: Block[], ats: ReadonlySet<number>): void {
  for (let index = nodes.length - 1; index >= 0; index--) {
    const node = nodes[index];
    const span = node.position;
    if (node.type === "heading" && span?.start.offset === span?.end.offset) {
      if (ats.has(span?.start.offset ?? -1)) nodes.splice(index, 1);
    } else if (holdsBlocks(node)) {
      dropHeadingsAt(node.children, ats);
    }
  }
}

/** The line of `text` that holds `offset`, as the box reads it (`sourceReading`): the one reading
 *  of the columns of quotes, markers and indents that every key plans and writes with. */
export function sourceLine(text: string, offset: number): SourceLine {
  const line = sourceReading(text).lines.get(lineStart(text, offset));
  if (line === undefined) throw new Error("The box's reading holds no line at the offset");
  return line;
}

/** Whether CommonMark reads the line `line` of `tree` right under an item's words: as more of
 *  them (`continuedItem`), or as the first item of a list the item holds right after its
 *  paragraph, as it reads a line of markers alone there whose first marker has more after it. */
function underItemWords(tree: readonly Block[], line: number): boolean {
  if (continuedItem(tree, line, false) !== undefined) return true;
  const found = locate(tree, line);
  const before = found?.previous === undefined ? found?.before : undefined;
  return (
    found?.parent !== undefined &&
    before?.type === "paragraph" &&
    before.position?.end.line === line - 1
  );
}

/** Whether a paragraph of a list item in `tree` ends on the line right before `line`, and the item
 *  goes on with `line` as its sublist: how CommonMark reads a line of markers that stood right
 *  under the item's words (`underItemWords`) once the blank line of the chain of empty items it
 *  holds goes before it (`sourceReading`). Four or more columns past the item's content, that
 *  line reads as the item's code instead, which is no chain of empty items. */
function afterItemWords(tree: readonly Block[], line: number): boolean {
  for (const node of tree) {
    const span = node.position;
    // Blocks side by side share no line: only the one that spans both lines can hold them.
    if (span === undefined || span.start.line >= line || span.end.line < line) continue;
    if (node.type !== "listItem") {
      return holdsBlocks(node) && afterItemWords(node.children, line);
    }
    const blocks: readonly Block[] = node.children;
    const next = blocks.findIndex((child) => child.position?.start.line === line);
    const words = blocks[next - 1];
    if (words?.type === "paragraph" && words.position?.end.line === line - 1) {
      return blocks[next].type === "list";
    }
    return afterItemWords(blocks, line);
  }
  return false;
}

/** The blocks of the whole of `text` as the box reads them (`sourceReading`), each in its place
 *  in `text`: the one reading each key plans its moves in and the read-back reads, tables
 *  included, so a key's plan and its read-back end each item at the same line. */
export function boxBlocks(text: string): readonly Block[] {
  return sourceReading(text).blocks;
}

/** The blocks of the whole of `text` as micromark reads them with the box's extensions, with none
 *  of the empty items the box reads in a line of markers alone under an item's words
 *  (`sourceReading`). Where the box writes an empty item that it means to be one, this reading
 *  must read it so too, as a reader of the stored text without those empty items does. */
export function micromarkBlocks(text: string): readonly Block[] {
  return sourceReading(text).tree;
}

/** Whether the box reads the line that starts at `start` in `text` as a chain of empty items
 *  under an item's words, where micromark reads its markers as words or a heading's underline. */
export function isEmptyItemChain(text: string, start: number): boolean {
  return sourceReading(text).chains.has(start);
}
