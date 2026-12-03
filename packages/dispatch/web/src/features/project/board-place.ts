import type { QueryClient } from "@tanstack/react-query";

import { WriteRefusedHere } from "../writes/keyed-write";
import { type Shape, shape } from "../writes/tab-storage";
import {
  defineWriteKind,
  signedInLogin,
  type Write,
  writeRetries,
  writesOf,
} from "../writes/write-store";

/**
 * The place a board move gave up (`board-moves.ts`'s `givePlaceUp`): the reader closed the
 * parent-status question of a drop while its chosen change was out, so the board writes no place
 * for the drop, and once the change lands the card stands where Dispatch holds it. The drop's
 * chosen change is a plain write (`useParentStatusMove`), which every build of the page takes up
 * again after a reload. What the board says of the place is a write of its own (`board-place`,
 * `write-store.ts`), the place's mark, made as the question closes - the page's own unload
 * included - and kept for a reload from then on: it waits behind the change on the card's line,
 * and says the place was not kept once the change has landed, or once it did not land and the
 * store keeps it for a Retry, since nothing else would say it once that Retry lands; else it says
 * nothing. A build of the page that does not know the kind drops the mark alone on a reload
 * (`Writes.resume`): only its words, nothing of what the reader chose. A kind is registered as its
 * module is evaluated, and the project page that draws the board is loaded lazily (`app.tsx`), so
 * a reload would take its writes up before that chunk is there and let a kept one go for want of
 * its kind: this module is loaded with the app's shell instead (`features/writes/kinds.ts`), and
 * holds nothing of the board's drawing.
 */

/** What the shell's Pending changes names a move of the card `key`, and the place that move
 *  gives up: both halves of one move of the reader's, which the line names once. */
export function movedOnTheBoard(key: string): string {
  return `${key} moved on the board`;
}

/** What the board says of the place of `key` it gave up, by what became of the drop's chosen
 *  change (`change`): it landed after the question closed, or it did not land and the store keeps
 *  it for a Retry. Nothing of the place went out, and the card keeps the place Dispatch holds it
 *  at, so the words say what the reader can do instead: move the card again, once a Retry has
 *  landed the change where it did not land. One function for both, which the e2e rows import, so
 *  that a run of them against a build from before `change` still loads: that build's function
 *  reads `key` alone. */
export function placeNotKeptMessage(key: string, change: "landed" | "not landed"): string {
  return change === "landed"
    ? `The place you moved ${key} to was not kept, because its change landed after the question closed. Move it again on the board to place it.`
    : `The place you moved ${key} to was not kept. If you retry its change, move the card again on the board to place it.`;
}

/** The refusal of a given-up place, which the page makes itself before anything goes out, in the
 *  words for what became of its change (`placeNotKeptMessage`). Its message is what the board
 *  says of it, and what the shell's Pending changes says once the board has gone, there too after
 *  a reload (`keptRefusal`). */
export class PlaceNotKept extends WriteRefusedHere {
  constructor(key: string, change: "landed" | "not landed") {
    super(placeNotKeptMessage(key, change));
    this.name = "PlaceNotKept";
  }
}

/** The place a board drop gave up, as the write store keeps its mark: the card (`key`), and the
 *  key the drop's chosen change was pressed under (`change`, `Write.pressedKey`), which the mark
 *  waits behind and reads at its turn. No build before the one that made this kind kept one, so
 *  its record names both from the first. */
export interface GivenUpPlace {
  readonly change: string;
  readonly key: string;
}

const keptPlace = shape.record({
  change: shape.string,
  key: shape.string,
}) satisfies Shape<GivenUpPlace>;

/** What the mark of `place` comes to at its turn, once it is known whether the drop's chosen
 *  change landed (`landed`). Where it landed, the mark is refused in the board's words: the card
 *  stands where Dispatch holds it, and no place of the drop went out. Where it did not land, the
 *  card stands where it stood, and nothing was written. The mark is then refused in words that
 *  do not say the change landed where the store keeps the change refused or stopped with a Retry
 *  offered (`heldUnlanded`, `writeRetries`): that Retry joins the card's line behind the mark,
 *  which cannot wait for it, and nothing else says the place was not kept once it lands. Else the
 *  mark ends with nothing said: the board said the refusal while it was drawn and the store let
 *  the change go, or the store keeps it as a conflict, for which no Retry is offered. Nothing is
 *  said either where another person than the one who pressed the mark (`login`) is signed in by
 *  then: nothing of it shows under their login. */
function sayPlace(
  client: QueryClient,
  place: GivenUpPlace,
  login: string | undefined,
  landed: boolean
): Promise<null> {
  if (signedInLogin(client) !== login) return Promise.resolve(null);
  if (landed) return Promise.reject(new PlaceNotKept(place.key, "landed"));
  const held = heldUnlanded(client, place.change);
  if (held !== undefined && writeRetries(held)) {
    return Promise.reject(new PlaceNotKept(place.key, "not landed"));
  }
  return Promise.resolve(null);
}

/** The chosen change `change` names as the store of `client` holds it where it did not land:
 *  refused by Dispatch, or stopped, under the key it was pressed under or the one it went under
 *  since; `undefined` where the store holds no such write. A change a reload took up stays in the
 *  store once it is refused, since no surface of the page that took it up shows it; one refused
 *  while the board is drawn is the board's to say, and has left the store; one that landed has
 *  left it too. */
function heldUnlanded(client: QueryClient, change: string): Write | undefined {
  return writesOf(client)
    .rows()
    .find(
      (write) => write.status === "refused" && (write.key === change || write.pressedKey === change)
    );
}

/** The mark of the place a board drop gave up (`markGivenUpPlace`): one attempt, at its turn on
 *  the card's line, once the change ahead of it is no longer being tried (`Writes.#advance`),
 *  that says the place was not kept where the change landed, or where it did not and the store
 *  keeps it for a Retry, and nothing else (`sayPlace`). A reload keeps it, and takes it up again
 *  behind the change it took up again, reading at its turn whether the store still holds that
 *  change as refused or stopped (`heldUnlanded`): a change it does not hold has landed. */
export const boardPlaceWrite = defineWriteKind<GivenUpPlace>({
  kept: keptPlace,
  // A mark that ends with nothing said wrote nothing, so nothing is read again.
  landed: () => {},
  name: "board-place",
  resume:
    (place, _request, client) =>
    ({ login }) =>
      sayPlace(client, place, login, heldUnlanded(client, place.change) === undefined),
  /** A place the mark gave up is refused the same way on every attempt, so no Retry of it is
   *  offered: Discard, and the board, where the reader moves the card again
   *  (`placeNotKeptMessage`). */
  retries: () => false,
});

/**
 * Marks the place of the card `place.key` a board drop gave up as its question closed with the
 * drop's chosen change out (`useParentStatusMove`'s `onGivenUp`), in the store of `client`, at
 * once: the store keeps the mark in the tab's `sessionStorage` before this returns
 * (`WriteStorage.keep`), so the page's own unload loses nothing of it. It goes on the card's line
 * (`issue:<KEY>`), the line the change goes on, so its turn comes once the change is no longer
 * being tried: landed, refused, or stopped. `landed` settles with whether the change landed, as
 * the page that made the change reads it (`ChosenLanding`): a change refused while the board is
 * drawn is the board's to say, so the store lets it go at once and keeps no word of it to read;
 * one refused or stopped once the board has gone stays in the store, which the mark reads at its
 * turn for whether a Retry is offered (`sayPlace`). `inline` is whether a surface shows the
 * mark's refusal itself: the board, while it is drawn; once it has gone, the shell's Pending
 * changes says it. Answers the mark's press: `null` where it ended with nothing said, else its
 * refusal - `PlaceNotKept`, or the store's own where it let the mark go unmade.
 */
export function markGivenUpPlace(
  client: QueryClient,
  place: GivenUpPlace,
  landed: Promise<boolean>,
  inline: () => boolean
): Promise<unknown> {
  return writesOf(client).run({
    detail: place,
    inline,
    kind: boardPlaceWrite,
    label: movedOnTheBoard(place.key),
    method: "PATCH",
    presentation: "indicator",
    target: `issue:${place.key}`,
    write: ({ login }) => landed.then((did) => sayPlace(client, place, login, did)),
  });
}
