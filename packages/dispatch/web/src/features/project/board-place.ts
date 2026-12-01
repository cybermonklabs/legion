import { api, issuePatchRequest, type WriteBounds } from "../../api/client";
import type { Issue, UpdateIssueInput } from "../../api/types";
import { WriteRefusedHere } from "../writes/keyed-write";
import { type Shape, shape } from "../writes/tab-storage";
import { defineWriteKind } from "../writes/write-store";

/**
 * The place a board move makes of the card it moved - its rank, its priority for a move into
 * another lane, and its status where the move's own PATCH carries it - as one kind of write
 * (`board-place`, `write-store.ts`), which the board's moves make (`board-moves.ts`). A kind is
 * registered as its module is evaluated, and the project page that draws the board is loaded
 * lazily (`app.tsx`), so a reload would take its writes up before that chunk is there and let a
 * kept place go for want of its kind: this module is loaded with the app's shell instead
 * (`features/writes/kinds.ts`), and holds nothing of the board's drawing.
 */

/** Why a place a move made wrote nothing: the card stands otherwise than the press of that move
 *  read it, Dispatch did not answer the read of it, or that press could record no standing to
 *  hold the card to, since a change of the card's own was still out as it was moved
 *  (`outstanding`, `board-moves.ts`'s `commit`). */
export type PlaceNotKeptWhy = "changed" | "outstanding" | "unread";

/** What the board says of the place of `key` a move made and did not write. A place is written
 *  whole or not at all, so nothing of it went out and the card keeps the place Dispatch holds
 *  it at. */
export function placeNotKeptMessage(key: string, why: PlaceNotKeptWhy): string {
  switch (why) {
    case "changed":
      return `${key} changed since you moved it, so the place you moved it to was not kept.`;
    case "outstanding":
      return `${key} had a change of its own still out when you moved it, so the place you moved it to was not kept.`;
    case "unread":
      return `${key} could not be read, so the place you moved it to was not kept.`;
  }
}

/** A place the page refused itself, before any PATCH of it went out. Its message is what the
 *  board says of it, and what the shell's Pending changes says once the board has gone, there
 *  too after a reload (`keptRefusal`). */
export class PlaceNotKept extends WriteRefusedHere {
  /** Why nothing of the place was written, for the board to tell a place refused for want of a
   *  standing - whose move's status went out alone and landed - from one refused with nothing of
   *  the move sent (`board-moves.ts`'s `place`). Live only: a reload reads a refusal of the
   *  page's own back as the words it was kept as (`WriteRefusedHere`). */
  readonly why: PlaceNotKeptWhy;

  constructor(key: string, why: PlaceNotKeptWhy) {
    super(placeNotKeptMessage(key, why));
    this.name = "PlaceNotKept";
    this.why = why;
  }
}

/** The card as the press of a move read it in the board's list: the standing every place of that
 *  move holds the card to before it writes (`stillStands`). */
export interface PressedCard {
  readonly priority: number | null;
  readonly rank: string;
  readonly status: string;
}

/** Whether the card `now` - as the board's list reads it, or as Dispatch answers a read of it -
 *  still stands as `at`. A place writes its priority and its rank whole only then: both were
 *  chosen for the cell the card was moved to, and a card at another status, priority or rank has
 *  been written since the press, by this page or by anyone else. */
function stillStands(now: PressedCard, at: PressedCard): boolean {
  return now.priority === at.priority && now.rank === at.rank && now.status === at.status;
}

/** One place of the board as the write store keeps it: the card, the standing it must still be
 *  at - `null` where the press of its move could record none - and what the PATCH writes, the
 *  card's rank, its priority for a move into another lane, and its status where the move's own
 *  PATCH carries it. */
export interface BoardPlace {
  readonly at: PressedCard | null;
  readonly input: Pick<UpdateIssueInput, "priority" | "rank" | "status">;
  readonly key: string;
}

const keptPlace = shape.record({
  at: shape.nullable(
    shape.record({
      priority: shape.nullable(shape.number),
      rank: shape.string,
      status: shape.string,
    })
  ),
  input: shape.record({
    priority: shape.optional(shape.nullable(shape.number)),
    rank: shape.optional(
      shape.nullable(
        shape.record({
          after: shape.optional(shape.nullable(shape.string)),
          before: shape.optional(shape.nullable(shape.string)),
        })
      )
    ),
    status: shape.optional(shape.nullable(shape.string)),
  }),
  key: shape.string,
}) satisfies Shape<BoardPlace>;

/** Whether a move of the card has been made since the place that holds the record was planned,
 *  told by the board's moves (`yieldsToNewerMove`). Held beside the live place and nowhere
 *  else: a place a reload took up has no record and is nobody's to supersede. Weak, so a record
 *  is forgotten with the press that made it. */
const supersededBy = new WeakMap<BoardPlace, () => boolean>();

/** Holds `place` to the move that planned it: `newer` says whether a move of the card has been
 *  made since, and a place whose move is no longer the card's newest writes nothing at its turn
 *  (`placeAttempt`). Hands `place` back, for the write to be made with. Only a place that waits
 *  for a turn of the board's scope needs it - the one a chosen change makes once its question
 *  closed - since a move of the card made while it waits is newer and places the card itself. */
export function yieldsToNewerMove(place: BoardPlace, newer: () => boolean): BoardPlace {
  supersededBy.set(place, newer);
  return place;
}

/** Every place that yielded to a newer move at its turn (`placeAttempt`). It wrote nothing and
 *  answered as a place with no answer to give, which the store meets with a read of every query
 *  the app holds, as it meets a landing Dispatch had no answer for: the kind reads nothing again
 *  for one of these (`boardPlaceWrite`). Weak, as `supersededBy` is, so a place is forgotten
 *  with the press that made it. */
const yieldedPlaces = new WeakSet<BoardPlace>();

/** One attempt of the place `place`: Dispatch's answer to a read of the card, which must still
 *  stand as the press read it, and then the PATCH of the place. Nothing goes out where the card
 *  stands otherwise, nor where that read failed or was refused - the card could not be read, so
 *  the place is not kept - and the write is refused in the page's own words (`PlaceNotKept`).
 *  The read is held to the attempt's own deadline (`bounds`), not a read's longer one, since it
 *  holds the issue's line while it is out, and the board's scope with it for a place made inside
 *  the move's check.
 *
 *  A place a newer move of the card supersedes writes nothing and says nothing: it answers as a
 *  place with no answer to give (`null`), and the newer move places the card. It asks before
 *  the read of the card and again after it, since the reader can begin that move while the read
 *  is out and nothing of the place has gone out until the PATCH. Nothing was written, so the
 *  kind reads nothing of the app again for it (`boardPlaceWrite`, `yieldedPlaces`).
 *
 *  A place whose press could record no standing (`at` is `null`) holds the card to nothing, so
 *  nothing of it is written: it is refused before any read, and the board says the card had a
 *  change of its own still out when it was moved.
 *
 *  Only the attempt that sends the first PATCH of this place under a key reads and compares: one
 *  made where the key has carried nothing (`WriteBounds.carried`). An attempt made again under
 *  that key - `writeUnderKey` makes one after a connection that failed, 15 s of silence, a 5xx, a
 *  408 or `409 KEY_IN_FLIGHT` - sends the PATCH again and reads nothing: where the first PATCH
 *  reached Dispatch the card stands at this very place, so a read there would find the card
 *  changed and refuse a place that landed, and Dispatch answers the repeat under the key with
 *  what that first one did. A Retry after Dispatch's verdict goes under a new key, which has
 *  carried nothing, so it reads and compares afresh. */
export async function placeAttempt(place: BoardPlace, bounds: WriteBounds): Promise<Issue | null> {
  const { at, input, key } = place;
  /** Whether a move of the card has been made since this place was planned; records the place
   *  as yielded where one has, since it writes nothing from here on. */
  const yieldsNow = (): boolean => {
    if (supersededBy.get(place)?.() !== true) {
      return false;
    }
    yieldedPlaces.add(place);
    return true;
  };
  if (bounds.carried === null) {
    if (yieldsNow()) {
      return null;
    }
    if (at === null) {
      throw new PlaceNotKept(key, "outstanding");
    }
    const card = await api.getIssue(key, bounds).catch(() => undefined);
    if (card === undefined) {
      throw new PlaceNotKept(key, "unread");
    }
    if (!stillStands(card, at)) {
      throw new PlaceNotKept(key, "changed");
    }
    if (yieldsNow()) {
      return null;
    }
  }
  return api.send(issuePatchRequest(key, input), bounds);
}

/** Every place a move of a card's status makes once it has waited - on its dry run, on its
 *  question, or on a chosen change that lands after that question closed: one write on the
 *  issue's line (`issue:<KEY>`), whose attempt reads the card at its turn there, so what it
 *  reads holds every write of that issue pressed before it. A reload, and the Retry the shell's
 *  Pending changes offers, make that same attempt again (`placeAttempt`, which sends the place's
 *  own PATCH, so the request the store kept is made afresh rather than replayed from the
 *  record), and what the key has carried before it is the attempt's own (`WriteBounds.carried`),
 *  so a kept place whose PATCH had gone out sends it again with no read. */
export const boardPlaceWrite = defineWriteKind<BoardPlace>({
  kept: keptPlace,
  /** A place that yielded to a newer move wrote nothing, so nothing of the app is read again for
   *  it (`yieldedPlaces`): the newer move writes the card and reads the lists after it. Every
   *  other landing is the store's own: every query is read again for one no surface awaits and
   *  for one Dispatch had no answer to give for, which may have written the card. */
  landed: (client, write, answer, awaited) => {
    if (yieldedPlaces.has(write.detail)) {
      return;
    }
    if (!awaited || answer === null) {
      void client.invalidateQueries();
    }
  },
  name: "board-place",
  resume: (place) => (bounds) => placeAttempt(place, bounds),
});
