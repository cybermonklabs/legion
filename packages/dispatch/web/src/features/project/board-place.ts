import type { QueryClient } from "@tanstack/react-query";

import { WriteRefusedHere } from "../writes/keyed-write";
import { type Shape, shape } from "../writes/tab-storage";
import { defineWriteKind, writesOf } from "../writes/write-store";

/**
 * The place a board move gave up (`board-moves.ts`'s `givePlaceUp`): the reader closed the
 * parent-status question of a drop while its chosen change was out, the change landed after
 * that, and the board wrote no place for the drop, so the card stands where Dispatch holds it.
 * What the board says of it is one kind of write (`board-place`, `write-store.ts`), refused
 * before anything goes out, so that the shell's Pending changes says it once the board has gone,
 * there too after a reload. The drop's chosen change is a kind of its own
 * (`board-drop-change`): a landing of it that no press of this page waits for - a change a reload
 * took up, or a Retry from Pending changes - has no board move left to place the card, so the
 * kind gives the place up itself and says so there. A kind is registered as its module is
 * evaluated, and the project page that draws the board is loaded lazily (`app.tsx`), so a reload
 * would take its writes up before that chunk is there and let a kept one go for want of its kind:
 * this module is loaded with the app's shell instead (`features/writes/kinds.ts`), and holds
 * nothing of the board's drawing.
 */

/** What the shell's Pending changes names a move of the card `key`, and the place that move
 *  gives up: both halves of one move of the reader's, which the line names once. */
export function movedOnTheBoard(key: string): string {
  return `${key} moved on the board`;
}

/** What the board says of the place of `key` it gave up. Nothing of the place went out, and the
 *  card keeps the place Dispatch holds it at, so the words say what the reader can do instead:
 *  move the card again. */
export function placeNotKeptMessage(key: string): string {
  return `The place you moved ${key} to was not kept, because its change landed after the question closed. Move it again on the board to place it.`;
}

/** The refusal of a given-up place, which the page makes itself before anything goes out. Its
 *  message is what the board says of it, and what the shell's Pending changes says once the
 *  board has gone, there too after a reload (`keptRefusal`). */
export class PlaceNotKept extends WriteRefusedHere {
  constructor(key: string) {
    super(placeNotKeptMessage(key));
    this.name = "PlaceNotKept";
  }
}

/** A given-up place as the write store keeps it: the card's key alone. */
export interface GivenUpPlace {
  readonly key: string;
}

const keptPlace = shape.record({ key: shape.string }) satisfies Shape<GivenUpPlace>;

/** The one attempt of a given-up place, however often it is made: refused before anything goes
 *  out, in the board's words (`PlaceNotKept`). */
export function refusePlace({ key }: GivenUpPlace): Promise<never> {
  return Promise.reject(new PlaceNotKept(key));
}

/** The place a board move gave up, said as one write that is refused at once (`refusePlace`). A
 *  reload keeps it and takes it up again, refused, from the key it keeps. */
export const boardPlaceWrite = defineWriteKind<GivenUpPlace>({
  kept: keptPlace,
  name: "board-place",
  resume: (place) => () => refusePlace(place),
  /** A given-up place is refused the same way on every attempt, so no Retry of it is offered:
   *  Discard, and the board, where the reader moves the card again (`placeNotKeptMessage`). */
  retries: () => false,
});

/** A drop's chosen status change as the write store keeps it: the dropped card's key. */
export interface DropChange {
  readonly card: string;
}

const keptDropChange = shape.record({ card: shape.string }) satisfies Shape<DropChange>;

/** Says in the shell's Pending changes that the place of `card` was not kept: one write of the
 *  given-up place (`boardPlaceWrite`), made as the board makes it (`board-moves.ts`'s `notKept`)
 *  and refused at once (`refusePlace`). The store tells a kind of a landing in the middle of its
 *  own bookkeeping of it (`Writes.#landed`), so the write is made once that is done, in a
 *  microtask of its own; its refusal is what says the place was not kept, so nothing else reads
 *  it. */
function sayPlaceNotKept(client: QueryClient, card: string): void {
  queueMicrotask(() => {
    void writesOf(client)
      .run({
        detail: { key: card },
        kind: boardPlaceWrite,
        label: movedOnTheBoard(card),
        method: "PATCH",
        presentation: "indicator",
        write: () => refusePlace({ key: card }),
      })
      .catch(() => {});
  });
}

/**
 * A board drop's chosen status change (`useParentStatusMove`'s `change`, which `board-moves.ts`
 * names this kind): a plain write but for its record, the dropped card, so a reload makes it
 * again from its request as it makes any plain write (no `resume`). A kind that tells its
 * landings is left to read the queries again itself (`Writes.#landed`), so it reads every query
 * again where a plain write's landing would: one no press waits for, or one Dispatch had no
 * answer to give for (`plainWrite`). A press of this page that waits for the write is the board's
 * own move, which places the card or gives its place up and says so (`givePlaceUp`). A write no
 * press waits for is one a reload took up, or a Retry from Pending changes: nobody is left to place
 * the card, so its place is given up, and said in Pending changes (`sayPlaceNotKept`).
 */
export const boardDropChangeWrite = defineWriteKind<DropChange>({
  kept: keptDropChange,
  landed: (client, { detail }, answer, awaited) => {
    if (!awaited || answer === null) void client.invalidateQueries();
    if (!awaited) sayPlaceNotKept(client, detail.card);
  },
  name: "board-drop-change",
});
