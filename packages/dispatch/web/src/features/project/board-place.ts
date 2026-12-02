import { api, issuePatchRequest } from "../../api/client";
import type { Issue, UpdateIssueInput } from "../../api/types";
import { type AttemptBounds, WriteRefusedHere } from "../writes/keyed-write";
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
 *  read it, Dispatch did not answer the read of it, that press could record no standing to hold
 *  the card to, since a change of the card's own was still out as it was moved (`outstanding`,
 *  `board-moves.ts`'s `commit`), or no place could be planned (`board-moves.ts`'s
 *  `placeUnplanned`): the card was no longer in the board's list (`gone`), the board's list was
 *  gone when the place came to be planned (`unlisted`), or both cards the drop fell between had
 *  left its cell (`unanchored`, `insertionIndexAt`). */
export type PlaceNotKeptWhy = "changed" | "outstanding" | "unread" | UnplannedWhy;

/** Why no place of a move could be planned (`PlaceNotKeptWhy`). */
const UNPLANNED_WHYS = ["gone", "unanchored", "unlisted"] as const;
export type UnplannedWhy = (typeof UNPLANNED_WHYS)[number];

/** What the board says of the place of `key` a move made and did not write. A place is written
 *  whole or not at all, so nothing of it went out and the card keeps the place Dispatch holds
 *  it at. A place refused for want of a standing (`outstanding`) or of a plan (`unanchored`,
 *  `unlisted`) is refused the same way however often it is made again, so its words say what
 *  the reader can do instead: move the card again, which records a standing and plans a place of
 *  its own (`boardPlaceWrite`'s `retries`). A card no longer on the board (`gone`) cannot be
 *  moved on it again, so its words say only what happened. */
export function placeNotKeptMessage(key: string, why: PlaceNotKeptWhy): string {
  switch (why) {
    case "changed":
      return `${key} changed since you moved it, so the place you moved it to was not kept.`;
    case "outstanding":
      return `${key} had a change of its own still out when you moved it, so the place you moved it to was not kept. Move it again on the board to place it.`;
    case "gone":
      return `${key} is no longer on this board, so the place you moved it to was not kept.`;
    case "unanchored":
      return `The cards you dropped ${key} between have left that column, so the place you moved it to was not kept. Move it again on the board to place it.`;
    case "unlisted":
      return `The board could not be read to place ${key}, so the place you moved it to was not kept. Move it again on the board to place it.`;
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
 *  PATCH carries it. A place marked `unplanned` is one that could not be planned, since the
 *  card was no longer in the board's list (`gone`), the list was gone or could not be read
 *  (`unlisted`), or both cards its drop fell between had left the cell (`unanchored`): it
 *  records no standing and writes nothing, and goes only so that the store keeps its refusal
 *  where the reader reads it (`placeAttempt`). */
export interface BoardPlace {
  readonly at: PressedCard | null;
  readonly input: Pick<UpdateIssueInput, "priority" | "rank" | "status">;
  readonly key: string;
  readonly unplanned?: UnplannedWhy;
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
  unplanned: shape.optional(shape.oneOf(...UNPLANNED_WHYS)),
}) satisfies Shape<BoardPlace>;

/** One attempt of the place `place`: Dispatch's answer to a read of the card, which must still
 *  stand as the press read it, and then the PATCH of the place. Nothing goes out where the card
 *  stands otherwise, nor where that read failed or was refused - the card could not be read, so
 *  the place is not kept - and the write is refused in the page's own words (`PlaceNotKept`).
 *  The read is held to the attempt's own deadline (`bounds`), not a read's longer one, since it
 *  holds the issue's line while it is out, and the board's scope with it for a place made inside
 *  the move's check.
 *
 *  A place whose press could record no standing (`at` is `null`) holds the card to nothing, so
 *  nothing of it is written: it is refused before any read, and the board says the card had a
 *  change of its own still out when it was moved. A place that could not be planned
 *  (`unplanned`) is refused the same way, before anything goes out, in its own words.
 *
 *  Only the attempt that sends the first PATCH of this place under a key reads and compares: one
 *  made where the key has carried nothing (`AttemptBounds.carried`). An attempt made again under
 *  that key - `writeUnderKey` makes one after a connection that failed, 15 s of silence, a 5xx, a
 *  408 or `409 KEY_IN_FLIGHT` - sends the PATCH again and reads nothing: where the first PATCH
 *  reached Dispatch the card stands at this very place, so a read there would find the card
 *  changed and refuse a place that landed, and Dispatch answers the repeat under the key with
 *  what that first one did. A Retry after Dispatch's verdict goes under a new key, which has
 *  carried nothing, so it reads and compares afresh. */
export async function placeAttempt(
  place: BoardPlace,
  bounds: AttemptBounds
): Promise<Issue | null> {
  const { at, input, key } = place;
  if (place.unplanned !== undefined) {
    throw new PlaceNotKept(key, place.unplanned);
  }
  if (bounds.carried === null) {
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
  }
  return api.send(issuePatchRequest(key, input), bounds);
}

/** Every place a move of a card's status makes once it has waited - on its dry run, on its
 *  question, or on a chosen change that lands after that question closed: one write on the
 *  issue's line (`issue:<KEY>`), whose attempt reads the card at its turn there, so what it
 *  reads holds every write of that issue pressed before it. A reload, and the Retry the shell's
 *  Pending changes offers, make that same attempt again (`placeAttempt`, which sends the place's
 *  own PATCH, so the request the store kept is made afresh rather than replayed from the
 *  record), and what the key has carried before it is the attempt's own (`AttemptBounds.carried`),
 *  so a kept place whose PATCH had gone out sends it again with no read. */
export const boardPlaceWrite = defineWriteKind<BoardPlace>({
  kept: keptPlace,
  name: "board-place",
  resume: (place) => (bounds) => placeAttempt(place, bounds),
  /** A place with no standing (`at` is `null`) - one whose press recorded none, and every place
   *  that could not be planned (`unplanned`) - is refused before anything goes out, on every
   *  attempt, so no Retry of it is offered: Discard, and the board, where the reader moves the
   *  card again (`placeNotKeptMessage`). A place refused because the card changed, or could not
   *  be read, reads the card again on a Retry. */
  retries: (write) => write.detail.at !== null,
});
