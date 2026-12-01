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
 *  read it, or Dispatch did not answer the read of it. */
export type PlaceNotKeptWhy = "changed" | "unread";

/** What the board says of the place of `key` a move made and did not write. A place is written
 *  whole or not at all, so nothing of it went out and the card keeps the place Dispatch holds
 *  it at. */
export function placeNotKeptMessage(key: string, why: PlaceNotKeptWhy): string {
  return why === "unread"
    ? `${key} could not be read, so the place you moved it to was not kept.`
    : `${key} changed since you moved it, so the place you moved it to was not kept.`;
}

/** A place the page refused itself, before any PATCH of it went out. Its message is what the
 *  board says of it, and what the shell's Pending changes says once the board has gone, there
 *  too after a reload (`keptRefusal`). */
export class PlaceNotKept extends WriteRefusedHere {
  constructor(key: string, why: PlaceNotKeptWhy) {
    super(placeNotKeptMessage(key, why));
    this.name = "PlaceNotKept";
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
 *  at, and what the PATCH writes - the card's rank, its priority for a move into another lane,
 *  and its status where the move's own PATCH carries it. */
export interface BoardPlace {
  readonly at: PressedCard;
  readonly input: Pick<UpdateIssueInput, "priority" | "rank" | "status">;
  readonly key: string;
}

const keptPlace = shape.record({
  at: shape.record({
    priority: shape.nullable(shape.number),
    rank: shape.string,
    status: shape.string,
  }),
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

/** The key each place's PATCH last went out under, by the place itself - one record per press,
 *  which every attempt of that press is made with. A place has no second standing to hold the
 *  card to: once a PATCH of it has gone out under a key, what Dispatch holds may be this very
 *  place. Weak, so a place is forgotten with the press that made it. */
const patchedUnder = new WeakMap<BoardPlace, string>();

/** One attempt of the place `place`: Dispatch's answer to a read of the card, which must still
 *  stand as the press read it, and then the PATCH of the place. Nothing goes out where the card
 *  stands otherwise, nor where that read failed or was refused - the card could not be read, so
 *  the place is not kept - and the write is refused in the page's own words (`PlaceNotKept`).
 *  The read is held to the attempt's own deadline (`bounds`), not a read's longer one, since it
 *  holds the issue's line while it is out, and the board's scope with it for a place made inside
 *  the move's check.
 *
 *  Only the attempt that sends the first PATCH of this place under a key reads and compares. An
 *  attempt made again under that key - `writeUnderKey` makes one after a connection that failed,
 *  15 s of silence, a 5xx, a 408 or `409 KEY_IN_FLIGHT` - sends the PATCH again and reads
 *  nothing: where the first PATCH reached Dispatch the card stands at this very place, so a read
 *  there would find the card changed and refuse a place that landed, and Dispatch answers the
 *  repeat under the key with what that first one did. A Retry under a new key is the person's
 *  action anew, so it reads and compares afresh. */
export async function placeAttempt(place: BoardPlace, bounds: WriteBounds): Promise<Issue> {
  const { at, input, key } = place;
  if (patchedUnder.get(place) !== bounds.key) {
    const card = await api.getIssue(key, bounds).catch(() => undefined);
    if (card === undefined) {
      throw new PlaceNotKept(key, "unread");
    }
    if (!stillStands(card, at)) {
      throw new PlaceNotKept(key, "changed");
    }
  }
  // From here a PATCH of this place may have reached Dispatch under this key, whatever becomes
  // of the attempt that sends it.
  patchedUnder.set(place, bounds.key);
  return api.send(issuePatchRequest(key, input), bounds);
}

/** Every place a move of a card's status makes once it has waited - on its dry run, on its
 *  question, or on a chosen change that lands after that question closed: one write on the
 *  issue's line (`issue:<KEY>`), whose attempt reads the card at its turn there, so what it
 *  reads holds every write of that issue pressed before it. A reload, and the Retry the shell's
 *  Pending changes offers, make that same attempt again (`placeAttempt`, which sends the place's
 *  own PATCH, so the request the store kept is made afresh rather than replayed from the
 *  record). The key a PATCH of the place has already gone out under (`sentUnder`) is taken up
 *  with it, so an attempt under that very key sends the PATCH again with no read - Dispatch
 *  answers the repeat with what the first one did - while an attempt under any other key, a
 *  Retry after Dispatch's verdict, reads and compares afresh and writes only a place the card
 *  still allows. */
export const boardPlaceWrite = defineWriteKind<BoardPlace>({
  kept: keptPlace,
  name: "board-place",
  resume: (place, _request, sentUnder) => {
    if (sentUnder !== null) patchedUnder.set(place, sentUnder);
    return (bounds) => placeAttempt(place, bounds);
  },
});
