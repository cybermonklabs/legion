import { Y } from "@legion/proof-editor/sync-wire";

import type { DocumentFrame } from "./document-frames";
import type { DocumentTransport } from "./editor";

const times = (count: number, block: (index: number) => string) =>
  Array.from({ length: count }, (_, index) => block(index));

export const AGENTS_LAST_LINE = "The agent's last line.";

export function blocksOf(
  { items, quotes, rows }: { items: number; quotes: number; rows: number },
  words = ""
): string {
  return [
    times(items, (index) => `- Item ${index}${words}`).join("\n"),
    ["| A | B |", "| - | - |", ...times(rows, (index) => `| c${index}${words} | d${index} |`)].join(
      "\n"
    ),
    ...times(quotes, (index) => `> Quote ${index}.${words}`).flatMap((quote, index) => [
      quote,
      `:::callout{#note-${index}}\nNote ${index}.${words}\n:::`,
    ]),
    ':::ask{#way urgency="low" multiple="false"}\nWhich way?\n\n- Left: the short one\n- Right: the long one\n:::',
    AGENTS_LAST_LINE,
  ].join("\n\n");
}

export const AGENTS_BLOCKS = blocksOf({ items: 1200, quotes: 150, rows: 300 });

export const carries = ({ clocks, deletes }: DocumentFrame) => clocks.length + deletes.length > 0;

const deletedBy = (frames: readonly DocumentFrame[]) =>
  frames.flatMap(({ deletes }) =>
    deletes.flatMap(({ client, from, to }) =>
      Array.from({ length: to - from }, (_, offset) => `${client}:${from + offset}`)
    )
  );

/**
 * What the page deleted and had not heard of from the server before. The page answers each question of
 * the server with every deletion it knows, those that others made included.
 */
export function deletedByThePageItself(transport: DocumentTransport): string[] {
  return transport.clientFrames().flatMap((frame) => {
    const heardOf = transport.serverFrames().filter(({ index }) => index < frame.index);
    const known = new Set(deletedBy(heardOf));
    return deletedBy([frame]).filter((item) => !known.has(item));
  });
}

/**
 * What the server sent from `since` on, but for messages that hold only the page's own writing. Once
 * the room takes in letters that it had set aside, it sends them to the page that wrote them too.
 */
export function newsToThePage(transport: DocumentTransport, since: number): DocumentFrame[] {
  const own = new Set(
    transport.clientFrames().flatMap(({ clocks }) => clocks.map(({ client }) => client))
  );
  return transport
    .serverFrames()
    .slice(since)
    .filter(
      ({ clocks, deletes }) => deletes.length > 0 || clocks.some(({ client }) => !own.has(client))
    );
}

export function givePageHighYjsClient(): void {
  const random = crypto.getRandomValues.bind(crypto);
  Object.defineProperty(crypto, "getRandomValues", {
    value: (array: Uint32Array<ArrayBuffer>) => {
      random(array);
      if (array instanceof Uint32Array && array.length === 1) {
        array[0] = (array[0] ?? 0) | 0xfff00000;
      }
      return array;
    },
  });
}

function itemsOf({ update }: DocumentFrame): Y.Item[] {
  if (update === undefined) return [];
  return Y.decodeUpdate(update).structs.filter((struct) => struct instanceof Y.Item);
}

/** The letters that the page sent, each once; anything else but texts and marks by its kind. */
export function writtenByThePage(transport: DocumentTransport): string {
  const written = new Map<number, string>();
  for (const { content, id } of transport.clientFrames().flatMap(itemsOf)) {
    if (content instanceof Y.ContentFormat) continue;
    if (content instanceof Y.ContentType && content.type instanceof Y.XmlText) continue;
    const letters =
      content instanceof Y.ContentString ? content.str : [`<${content.constructor.name}>`];
    for (const [at, letter] of [...letters].entries()) written.set(id.clock + at, letter);
  }
  return [...written]
    .sort(([one], [other]) => one - other)
    .map(([, letter]) => letter)
    .join("");
}

export function bringsMark(piece: DocumentFrame, mark: string): boolean {
  return itemsOf(piece).some(
    ({ content }) => content instanceof Y.ContentFormat && content.key === mark
  );
}

export function piecesOfMarkAndWord(
  transport: DocumentTransport,
  mark: string,
  word: string
): { readonly mark: number; readonly word: number } {
  const pieces = transport.serverFrames().filter(carries);
  return {
    mark: pieces.findIndex((piece) => bringsMark(piece, mark)),
    word: pieces.findIndex((piece) =>
      itemsOf(piece).some(
        ({ content }) => content instanceof Y.ContentString && content.str.includes(word)
      )
    ),
  };
}

export function cutsABlockFromWhatItHolds(transport: DocumentTransport): boolean {
  const pieces = transport.serverFrames().filter(carries);
  return pieces.some((piece, at) =>
    itemsOf(piece).some(
      ({ parent, parentSub }) =>
        parentSub === null &&
        parent instanceof Y.ID &&
        pieces
          .slice(0, at)
          .some(({ clocks }) =>
            clocks.some(
              ({ client, from, to }) =>
                client === parent.client && from <= parent.clock && parent.clock < to
            )
          )
    )
  );
}
