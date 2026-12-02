import { WriteRefusedHere } from "../writes/keyed-write";
import { type Shape, shape } from "../writes/tab-storage";
import { defineWriteKind } from "../writes/write-store";

/**
 * The place a board move gave up (`board-moves.ts`'s `givePlaceUp`): the reader closed the
 * parent-status question of a drop while its chosen change was out, the change landed after
 * that, and the board wrote no place for the drop, so the card stands where Dispatch holds it.
 * What the board says of it is one kind of write (`board-place`, `write-store.ts`), refused
 * before anything goes out, so that the shell's Pending changes says it once the board has gone,
 * there too after a reload. A kind is registered as its module is evaluated, and the project page
 * that draws the board is loaded lazily (`app.tsx`), so a reload would take its writes up before
 * that chunk is there and let a kept one go for want of its kind: this module is loaded with the
 * app's shell instead (`features/writes/kinds.ts`), and holds nothing of the board's drawing.
 */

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
