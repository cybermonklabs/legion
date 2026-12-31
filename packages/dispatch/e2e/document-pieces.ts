import { Y } from "@legion/proof-editor/sync-wire";

import type { DocumentFrame } from "./document-frames";
import type { DocumentTransport } from "./editor";

const times = (count: number, block: (index: number) => string) =>
  Array.from({ length: count }, (_, index) => block(index));

export const AGENTS_LAST_LINE = "The agent's last line.";

export const AGENTS_BLOCKS = [
  times(1200, (index) => `- Item ${index}`).join("\n"),
  ["| A | B |", "| - | - |", ...times(300, (index) => `| c${index} | d${index} |`)].join("\n"),
  ...times(150, (index) => `> Quote ${index}.`).flatMap((quote, index) => [
    quote,
    `:::callout{#note-${index}}\nNote ${index}.\n:::`,
  ]),
  ':::ask{#way urgency="low" multiple="false"}\nWhich way?\n\n- Left: the short one\n- Right: the long one\n:::',
  AGENTS_LAST_LINE,
].join("\n\n");

export const carries = ({ clocks, deletes }: DocumentFrame) => clocks.length + deletes.length > 0;

const deletedBy = (frames: readonly DocumentFrame[]) =>
  frames.flatMap(({ deletes }) =>
    deletes.flatMap(({ client, from, to }) =>
      Array.from({ length: to - from }, (_, offset) => `${client}:${from + offset}`)
    )
  );

export function deletedByThePageItself(transport: DocumentTransport): string[] {
  return transport.clientFrames().flatMap((frame) => {
    const heardOf = transport.serverFrames().filter(({ index }) => index < frame.index);
    const known = new Set(deletedBy(heardOf));
    return deletedBy([frame]).filter((item) => !known.has(item));
  });
}

function itemsOf({ update }: DocumentFrame): Y.Item[] {
  if (update === undefined) return [];
  return Y.decodeUpdate(update).structs.filter((struct) => struct instanceof Y.Item);
}

export function piecesOfMarkAndWord(
  transport: DocumentTransport,
  mark: string,
  word: string
): { readonly mark: number; readonly word: number } {
  const pieces = transport.serverFrames().filter(carries).map(itemsOf);
  const pieceWith = (holds: (content: Y.Item["content"]) => boolean) =>
    pieces.findIndex((items) => items.some(({ content }) => holds(content)));
  return {
    mark: pieceWith((content) => content instanceof Y.ContentFormat && content.key === mark),
    word: pieceWith((content) => content instanceof Y.ContentString && content.str.includes(word)),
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
