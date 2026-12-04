import type { QueryClient } from "@tanstack/react-query";

import type { ChosenLanding } from "../issue/parent-status/useParentStatusMove";
import { WriteRefusedHere } from "../writes/keyed-write";
import { type Shape, shape } from "../writes/tab-storage";
import {
  defineWriteKind,
  signedInLogin,
  type Write,
  type WriteOutcome,
  type Writes,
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
 * and at its turn says nothing only where it knows the change ended without landing and no Retry
 * can bring it back; else it says the place was not kept, in the board's words where it knows
 * the change landed, and in words that do not say it landed wherever else what the change comes
 * to is unknown or still open, since nothing else would say it once a Retry lands the change
 * (`sayPlace`). Nothing of it shows while it waits: the shell's Pending changes names it only
 * once it is refused (`once-refused`, write-storage.ts's `PRESENTATIONS`). A build of the page
 * that knows neither the kind nor that presentation drops the mark alone on a reload
 * (`Writes.resume`, `WriteStorage.load`): only its words, nothing of what the reader chose. A
 * kind is registered as its module is evaluated, and the project page that draws the board is
 * loaded lazily (`app.tsx`), so a reload would take its writes up before that chunk is there and
 * let a kept one go for want of its kind: this module is loaded with the app's shell instead
 * (`features/writes/kinds.ts`), and holds nothing of the board's drawing.
 */

/** What the shell's Pending changes names a move of the card `key`, and the place that move
 *  gives up: both halves of one move of the reader's, which the line names once. */
export function movedOnTheBoard(key: string): string {
  return `${key} moved on the board`;
}

/** What the board says of the place of `key` it gave up, by what its mark knows of the drop's
 *  chosen change (`change`, `sayPlace`): that it landed after the question closed, or not that -
 *  a Retry may land it yet, or what it came to is not known. Nothing of the place went out, and
 *  the card keeps the place Dispatch holds it at, so the words say what the reader can do
 *  instead: move the card again, once a Retry has landed the change where it did not land. One
 *  function for both, which the e2e rows import, so that a run of them against a build from
 *  before `change` still loads: that build's function reads `key` alone. */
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
 *  waits behind and reads at its turn. The record the tab keeps of it names both (`keptPlace`). */
export interface GivenUpPlace {
  readonly change: string;
  readonly key: string;
}

const keptPlace = shape.record({
  change: shape.string,
  key: shape.string,
}) satisfies Shape<GivenUpPlace>;

/** What the mark of a given-up place was told, by its turn, of what became of the drop's chosen
 *  change: that it landed (`"landed"`); that it ended without landing, after which a store that
 *  no longer holds it holds nothing a Retry could land (`"ended"`) - on the page that made it, a
 *  refusal (a conflict among them) or a discard its landing told (`toldByLanding`), and after a
 *  reload, a discard the mark heard (`heardAfterReload`); or nothing that settles it
 *  (`undefined`) - on the page that made it, a stop its landing told, since a change the reader
 *  stopped may have been made. */
type Told = "landed" | "ended" | undefined;

/** What the mark of `place` comes to at its turn, by what it was told of the drop's chosen change
 *  (`told`) and how the store holds the change then (`held`, `matchChange`): one rule for the
 *  mark of the page that made the change and for one a reload took up. The words that say the
 *  change landed only where the mark was told it did: the card stands where Dispatch holds it,
 *  and no place of the drop went out. Nothing only where the mark knows the change ended without
 *  landing and that no Retry can bring it back: the store holds it refused with no Retry offered
 *  (a conflict, `writeRetries`), or holds it no longer after an end the mark was told of
 *  (`"ended"`) - the board said its refusal while it was drawn and the store let it go, or the
 *  reader discarded it. Else what the change comes to is unknown or still open - the store holds
 *  it refused or stopped with a Retry, or again after a Retry, queued or out, or does not hold a
 *  change the mark has no word of that settles it, as one the reader stopped while the board was
 *  drawn, which may have been made - and the mark is refused in words that do not say the change
 *  landed, which stay true whatever it comes to: a Retry joins the card's line behind the mark,
 *  which cannot wait for it, and nothing else says the place was not kept once it lands. Nothing
 *  is said either where another person than the one who pressed the mark (`login`) is signed in
 *  by then: nothing of it shows under their login. */
function sayPlace(
  client: QueryClient,
  place: GivenUpPlace,
  login: string | undefined,
  told: Told,
  held: Write | undefined
): Promise<null> {
  if (signedInLogin(client) !== login) return Promise.resolve(null);
  if (told === "landed") return Promise.reject(new PlaceNotKept(place.key, "landed"));
  const over =
    held === undefined ? told === "ended" : held.status === "refused" && !writeRetries(held);
  if (over) return Promise.resolve(null);
  return Promise.reject(new PlaceNotKept(place.key, "not landed"));
}

/** What the mark of the page that made the drop's chosen change is told by that change's landing
 *  (`ChosenLanding`), for `sayPlace`: that it landed; that it ended without landing (`"ended"`) -
 *  a refusal, which the board says while it is drawn, a conflict among them, or a discard; and
 *  nothing (`undefined`) of the reader's stop, since a stopped change may have been made: what it
 *  came to is not known. */
const toldByLanding = {
  landed: "landed",
  refused: "ended",
  stopped: undefined,
} as const satisfies Record<ChosenLanding["kind"], Told>;

/** Whether a write in `writes` is the drop's chosen change, from now to the mark's turn: by the
 *  key it was pressed under (`change`, `Write.pressedKey`), and by the id `writes` holds it under
 *  now (`Write.id`), which a Retry keeps where the key may not - a Retry of a refusal Dispatch
 *  gave makes the change again under a new key, its pressed key from then on (`Writes.retry`).
 *  Now is as the mark is made, while the change is out, or as a reload takes the mark up, before
 *  or after the change (`Writes.resume`, in press order, which a Retry before the reload moves
 *  later). Used both to listen for what becomes of the change after a reload (`Writes.onOutcome`)
 *  and to read how `writes` holds it at the mark's turn (`sayPlace`). */
function matchChange(writes: Writes, change: string): (write: Write) => boolean {
  const id = writes.rows().find((write) => write.pressedKey === change)?.id;
  return (write) => write.id === id || write.pressedKey === change;
}

/** What a mark a reload took up was told by the last word it heard of its change
 *  (`Writes.onOutcome`): a landing; a discard, after which no Retry can bring the change back; or
 *  a refusal, which settles nothing, since the store keeps the change for a Retry or a Retry has
 *  made it again. */
const heardAfterReload = {
  discarded: "ended",
  landed: "landed",
  refused: undefined,
} as const satisfies Record<WriteOutcome["kind"], Told>;

/** How each mark a reload took up stops listening for what becomes of its change
 *  (`boardPlaceWrite.resume`), by the mark's record, which the store hands its kind's `resume`
 *  and `undone` alike (`Write.detail`): at the mark's turn, as the store lets the mark go before
 *  it, or, for one taken up already refused, as the reader discards it or the store drops it. */
const listening = new WeakMap<GivenUpPlace, () => void>();

/** The mark of the place a board drop gave up (`markGivenUpPlace`): one attempt, at its turn on
 *  the card's line, once the change ahead of it is no longer being tried (`Writes.#advance`),
 *  that sends nothing and says of the place what `sayPlace` rules. A reload keeps it, and takes
 *  it up again on the card's line however long ago it was made, since there is no request of it
 *  to mean (`resumesAtAnyAge`). The page that read the change's landing has gone with the reload,
 *  so from its take-up the mark listens for what the store tells of the change
 *  (`Writes.onOutcome`) and matches it in the store (`matchChange`), and rules at its turn by
 *  the last word it heard (`heardAfterReload`), where no word at all settles nothing either. */
export const boardPlaceWrite = defineWriteKind<GivenUpPlace>({
  kept: keptPlace,
  // A mark that ends with nothing said wrote nothing, so nothing is read again.
  landed: () => {},
  name: "board-place",
  resume: (place, _request, client) => {
    const writes = writesOf(client);
    const isChange = matchChange(writes, place.change);
    let told: Told;
    const unlisten = writes.onOutcome((outcome) => {
      if (isChange(outcome.write)) told = heardAfterReload[outcome.kind];
    });
    const stop = () => {
      unlisten();
      listening.delete(place);
    };
    listening.set(place, stop);
    return ({ login }) => {
      stop();
      return sayPlace(client, place, login, told, writes.rows().find(isChange));
    };
  },
  resumesAtAnyAge: true,
  /** A Retry of the mark cannot place the card - nothing of the drop's place goes out - so none
   *  is offered: Discard, and the board, where the reader moves the card again
   *  (`placeNotKeptMessage`). */
  retries: () => false,
  // A mark the store lets go before its turn - discarded, or dropped with its person's writes -
  // stops listening for its change too.
  undone: (_client, write) => listening.get(write.detail)?.(),
});

/**
 * Marks the place of the card `place.key` a board drop gave up as its question closed with the
 * drop's chosen change out (`useParentStatusMove`'s `onGivenUp`), in the store of `client`, at
 * once: the store keeps the mark in the tab's `sessionStorage` before this returns
 * (`WriteStorage.keep`), so the page's own unload loses nothing of it. It goes on the card's line
 * (`issue:<KEY>`), the line the change goes on, so its turn comes once the change is no longer
 * being tried: landed, refused, or stopped. Until it is refused nothing of it shows: the shell's
 * Pending changes names it only then (`once-refused`). `landing` settles with what the change came
 * to, as the page that made the change reads it (`ChosenLanding`), which tells the mark
 * (`toldByLanding`) that it landed, that it ended without landing, or, where the reader stopped
 * it, nothing that settles it. Where it did not land, the mark reads at its turn how the store
 * holds the change, which it matches from now (`matchChange`): no longer, where the board said its
 * refusal or its stop while it was drawn and the store let it go at once, or where the reader
 * discarded it; refused or stopped once the board has gone, with a Retry or not; or again after a
 * Retry (`sayPlace`). `inline` is whether a surface shows the mark's refusal itself: the board,
 * while it is drawn; once it has gone, the shell's Pending changes says it. Answers the mark's
 * press: `null` where it ended with nothing said, else its refusal - `PlaceNotKept`, or the
 * store's own where it let the mark go unmade.
 */
export function markGivenUpPlace(
  client: QueryClient,
  place: GivenUpPlace,
  landing: Promise<ChosenLanding>,
  inline: () => boolean
): Promise<unknown> {
  const writes = writesOf(client);
  const isChange = matchChange(writes, place.change);
  return writes.run({
    detail: place,
    inline,
    kind: boardPlaceWrite,
    label: movedOnTheBoard(place.key),
    method: "PATCH",
    presentation: "once-refused",
    target: `issue:${place.key}`,
    write: ({ login }) =>
      landing.then((end) =>
        sayPlace(client, place, login, toldByLanding[end.kind], writes.rows().find(isChange))
      ),
  });
}
