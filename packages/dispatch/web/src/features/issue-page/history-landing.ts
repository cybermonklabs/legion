import { useQuery } from "@tanstack/react-query";
import { type RefObject, useEffect, useLayoutEffect, useRef } from "react";
import { useNavigationType } from "react-router-dom";

import { whoAmIQuery } from "../../api/queries";
import { moveTheBox, placeInView, placingPort } from "../doc/readers-place";
import { scrollElementToTop } from "../doc/scroll-block";
import { HISTORY_ENTRY_ATTRIBUTE } from "../margin/details-focus-keeper";
import { EVENT_FRESH } from "../refs/reference-target";
import type { ViewportAnchor } from "../shell/ViewportAnchor";
import { ENTRY_CONTROLS } from "./details-leaves";
import { type HistoryDay, type HistoryInput, type HistoryTurn, threadOf } from "./history-model";
import { LANDING_WAIT_MS, type LandingSight, newOwnNode } from "./outline-writer";
import type { HeldLanding } from "./outline-writer-context";
import { scrollingAncestor } from "./scroll-box";

/** The event the history's heading raises, bubbling, once a following of `/activity`
 *  (`useFollowing`) has brought it to the top of Details' view. That scroll is the landing that
 *  following asked for, not a move that takes the reader from their place: the hold of the place
 *  `t v` lands the focus at keeps the focused history where this scroll leaves it
 *  (`details-more.tsx`). */
export const HISTORY_HEADING_LANDED_EVENT = "history-heading-landed";

/** A turn of a thread the history holds that an address names (`/issues/<key>/comments/<id>` or
 *  `/messages/<id>`), with the following of that address it was named at (`useFollowing`). */
export interface AddressedTurn {
  readonly following: string;
  readonly id: string;
}

/** What a page address names in the history (`DetailsHistory`), with the following of that
 *  address it was named at (`useFollowing`): a handoff, by its id, at
 *  `/issues/<key>/handoffs/<id>`, or the newest run, at `/issues/<key>/steps`
 *  (`HistoryInput.addressed`). */
export type AddressedHistory = NonNullable<HistoryInput["addressed"]> & {
  readonly following: string;
};

/** The turn `id` as the history drawn under `root` draws it, where it has a box: undefined where
 *  it is not drawn yet, and where Details is still closed around the list, which gives it none.
 *  The address's landing finds it (`item`) and so does a write's (`useHistoryLanding`). */
export function drawnTurn(root: ParentNode | null, id: string): HTMLElement | undefined {
  const turn = root?.querySelector<HTMLElement>(`[data-history-item="${CSS.escape(id)}"]`);
  return turn == null || turn.getClientRects().length === 0 ? undefined : turn;
}

/**
 * Brings `target` - an entry of the history, a turn of a thread, or the part of an entry that an
 * address names - into Details' view, and has the history's anchor keep it there. A target taller
 * than Details' view lands at the top of that view, so its head is read first; a shorter one in
 * the middle of it. The anchor keeps the target's own place, inside `entry`, the row of the history
 * it stands in (`keepRow`'s `element`), or the row's own place where the target is the row. A
 * change of height in the same frame, whether the scroll's event is read before it or after it,
 * then moves Details by as much rather than moving the target, until the reader's next act names
 * their place. That holds for a change inside the entry too, such as a turn above a reply whose
 * words finish drawing after the scroll, which leaves the entry's top where it was and moves the
 * reply. The place the reader's hand was on before the landing is often wholly outside the view
 * after it, and is no place they can see (`rowToKeep`).
 */
function landEntry(
  anchor: ViewportAnchor | null,
  target: HTMLElement,
  entry: HTMLElement | null
): void {
  // Details' view: the box's own where one of its own scrolls the history, else the band the
  // page places content in, since the sidebar holds the history in the page's flow (the
  // design's 11.2).
  const box = scrollingAncestor(target);
  const view = box === null ? placingPort(null) : box.getBoundingClientRect();
  const tall = target.getBoundingClientRect().height > view.bottom - view.top;
  placeInView(target, { block: tall ? "start" : "center" });
  anchor?.keepRow(entry, target === entry ? undefined : target);
}

/** How many frames a landing watches the band that stays at the top of the screen for the
 *  shrink its own scroll makes (`bringToThePort`): the page's `scroll-padding-top` follows that
 *  band through a scroll listener, a React render and a `ResizeObserver`, which land about two
 *  frames after the scroll. The watch stops at the frame that reads the shrink, so these are a
 *  bound and not a number of passes. */
const BAND_SETTLES_IN = 6;

/**
 * Brings `element` to the top of the band the page places content in, which is under the band
 * that stays at the top of the screen (`placingPort`, `scroll-padding-top` in `styles.css`), so
 * what lands there is read and not covered. Nothing to do where the element has left the page.
 *
 * One pass, and then one settling of the band's own shrink. The band is two rows at the page's
 * top and one row once the page has scrolled past 40 px (`identity-block.ts`'s
 * `useIdentityBlock`, `CONDENSED_AFTER`), so a landing from the top is measured against the
 * tall band and the port it lands in is shorter by the time React has drawn the slim one: a
 * probe of 2026-12-05 read `[data-identity-block]` going from 68 px to 42 px in the frame after
 * the landing's own scroll, which is the 26 px `/activity read cold` read under the port
 * (`e2e/issue-page-m.e2e.ts`). So the landing moves again by what the band itself lost, once,
 * and only while the page stands where its own move left it: it lets go at the first scroll
 * that is not its own, so it never holds the page against a wheel the reader turns right after
 * it (`issue-page-m.e2e.ts:4298` and `:4452`, which a landing made again on every frame held).
 */
function bringToThePort(element: HTMLElement): void {
  if (element.getClientRects().length === 0) return;
  const band = placingPort(null).top;
  moveTheBox(null, element.getBoundingClientRect().top - band);
  let frames = BAND_SETTLES_IN;
  const settle = () => {
    const now = placingPort(null).top;
    if (now === band) {
      frames -= 1;
      if (frames > 0) requestAnimationFrame(settle);
      return;
    }
    // The band lost height under the landing's own scroll. What the element now stands below
    // the port is that loss and nothing else where the page is still where the landing left
    // it; where it is anything else the reader, or the history's own anchor, has moved the
    // page since, and the landing lets go rather than taking it back from them.
    const below = element.getBoundingClientRect().top - now;
    if (Math.abs(below - (band - now)) <= 1) moveTheBox(null, below);
  };
  requestAnimationFrame(settle);
}

/** Brings the heading to the top of the box Details scrolls in, and says it has landed
 *  (`HISTORY_HEADING_LANDED_EVENT`). Only the box Details scrolls in moves, never the page under
 *  it; the reader's own scroll after that is theirs. Where no box of its own scrolls the
 *  history, the page is that box - the sidebar holds the history in the page's flow (the
 *  design's 11.2) - and the heading comes to the top of that band, in the one pass
 *  `bringToThePort` makes. */
function landHeading(element: HTMLElement): void {
  const box = scrollingAncestor(element);
  if (box === null) {
    bringToThePort(element);
  } else {
    scrollElementToTop(element, box);
  }
  element.dispatchEvent(new CustomEvent(HISTORY_HEADING_LANDED_EVENT, { bubbles: true }));
}

/** The heading, where it has a box and the log under it is drawn, else null: Details still
 *  closed around it, or the panel not yet placed in the drawer, gives it no box, and before the
 *  log is drawn Details has nothing to scroll the heading up by. */
function drawnHeading(heading: HTMLElement | null, listDrawn: boolean): HTMLElement | null {
  return heading !== null && heading.getClientRects().length > 0 && listDrawn ? heading : null;
}

/** What one landing holds of the followings of its address (`useFollowing`): it lands once for
 *  each. */
interface Landing {
  /** Notes that the following has landed, and says whether the reader came back to it: a Back or
   *  a Forward to an address (`POP`) once a following of it has landed, which brings nothing to
   *  the landings of the heading and of the entry an address names. A reader who comes back to
   *  the history this list drew there before - Details left open beside a view, or at a turn's
   *  address - finds Details where they left it, and so does one who types a fragment at the
   *  address. */
  readonly note: () => boolean;
  /** Whether nothing is left to land: no address is followed, or its following has landed. */
  readonly settled: () => boolean;
}

/** The landing of the address at `following`, or none where no address is followed. */
function useLanding(following: string | undefined): Landing {
  const navigation = useNavigationType();
  const landed = useRef<string | undefined>(undefined);
  return {
    note: () => {
      const comingBack = navigation === "POP" && landed.current !== undefined;
      landed.current = following;
      return comingBack;
    },
    settled: () => following === undefined || landed.current === following,
  };
}

/**
 * How the history brings what a page address names into Details' view, once for each following
 * of that address (`useFollowing`), as the list first draws it there: the same address followed
 * again, a link to it pressed in the history among them, brings it into view again however far
 * the reader has read since. Returns whether every landing the history's address asks for has
 * landed, which the bodies' loader waits for.
 *
 * The turn an address names (`item`) lands once the list draws it. A turn with no box yet - not
 * drawn yet, or Details still closed around the list, which the page opens a commit after this
 * one mounts - is not landed on, so the render that draws it lands it (`landEntry`).
 *
 * `/activity` opens Details at the history: its heading (`activityFollowing`) lands on the first
 * render it has a box and the log under it is drawn. Each entry the page makes at the address is
 * a following of its own - `t v` pressed there, a link to it followed there - so each brings the
 * heading back to the top of Details' view, however far down Details the reader has read. A
 * following the browser steps to itself (`POP`) once this list has landed a heading brings
 * nothing (`Landing.note`). A reader who acted after following the address, before the heading
 * could land - a key, a press, the wheel or a touch, or the focus moved elsewhere (`acts`) - finds
 * the page and Details' box where they left them: that following lands nothing, as the outline's
 * address landing does (`useAddressLanding`). Once the heading has landed it says so
 * (`HISTORY_HEADING_LANDED_EVENT`).
 *
 * A handoff's page address lands on the entry that holds that handoff, and `/steps` on the
 * newest run (`addressed`, `addressedEntry`), on the first render that draws that entry:
 * a handoff by its own line and fields inside a run's entry, and kept there by the history's
 * anchor as the bodies of the entries around it are read and drawn. An address whose handoff
 * the answered list does not hold, or whose list did not read, and `/steps` where no run is
 * read, land on the heading, as `/activity` does. Back or Forward to an address once this list
 * has landed one brings nothing, as at `/activity`.
 */
export function useHistoryLandings({
  activityFollowing,
  acts,
  addressed,
  addressedEntry,
  anchor,
  heading,
  item,
  listDrawn,
}: {
  /** The following of `/activity` the reader is on, or undefined at any other address. */
  activityFollowing: string | undefined;
  /** The following's watch of the reader's acts (`FollowingReaderActsProvider`), absent where
   *  the history is drawn without the issue page around it. */
  acts: RefObject<AbortController | undefined> | undefined;
  /** The handoff or the newest run the page address names. */
  addressed: AddressedHistory | undefined;
  /** The id of the entry `addressed` names, where the list holds one. */
  addressedEntry: string | undefined;
  /** The history's anchor, which keeps the reader's place in Details. */
  anchor: RefObject<ViewportAnchor | null>;
  heading: RefObject<HTMLHeadingElement | null>;
  /** The turn the address names. */
  item: AddressedTurn | undefined;
  /** Whether the list under the heading is drawn. */
  listDrawn: boolean;
}): () => boolean {
  const turnLanding = useLanding(item?.following);
  const headingLanding = useLanding(activityFollowing);
  const entryLanding = useLanding(addressed?.following);
  useEffect(() => {
    if (item === undefined || turnLanding.settled()) return;
    const turn = drawnTurn(document, item.id);
    if (turn === undefined) return;
    // A Back or Forward to the address lands the turn again, as any following does.
    turnLanding.note();
    landEntry(anchor.current, turn, turn.closest<HTMLElement>(`[${HISTORY_ENTRY_ATTRIBUTE}]`));
  });
  useEffect(() => {
    const element = drawnHeading(heading.current, listDrawn);
    if (element === null || headingLanding.settled()) return;
    if (!headingLanding.note() && acts?.current?.signal.aborted !== true) landHeading(element);
  });
  useEffect(() => {
    const element = drawnHeading(heading.current, listDrawn);
    if (element === null || addressed === undefined || entryLanding.settled()) return;
    const entry =
      addressedEntry === undefined
        ? null
        : (element.parentElement?.querySelector<HTMLElement>(
            `[${HISTORY_ENTRY_ATTRIBUTE}="${CSS.escape(addressedEntry)}"]`
          ) ?? null);
    if (addressedEntry !== undefined && (entry === null || entry.getClientRects().length === 0)) {
      return;
    }
    if (entryLanding.note()) return;
    if (entry === null) {
      landHeading(element);
      return;
    }
    const line =
      addressed.kind === "handoff"
        ? entry.querySelector(`[data-handoff-line="${CSS.escape(addressed.id)}"]`)?.parentElement
        : undefined;
    landEntry(anchor.current, line ?? entry, entry);
  });
  return () => turnLanding.settled() && headingLanding.settled() && entryLanding.settled();
}

/**
 * Lands a write from the line at the foot that answered a turn of a thread the history drawn in
 * `list` holds, which is the history's to land (`landing`, `HeldLanding.in`), as every other
 * write's is the outline's: the reader is taken to their new turn in that thread - or, for a
 * `self` landing, back to the turn they answered - focused, and wholly in Details' view by the
 * least scroll of Details' box, never of the page, as a hand-on brings what it focuses there
 * (`handTo`), the turn first (`bringIntoBox`) and then its first control, which takes the focus.
 * The send has landed when the line asks, but the read that draws the new turn is still out, so
 * the turns the thread holds are noted first, and the reader's turn that is new is gone to once a
 * read has brought it and the list has drawn it, by the one rule the outline goes to their new
 * row by (`newOwnNode`). A landing the writer already holds as the history mounts was asked for
 * while it was not drawn, with Details shut, and the reader has been elsewhere since, unless the
 * writer opened Details for it, on a phone, where a turn's Reply shut it
 * (`HeldLanding.opensDetails`): the history is drawn from the commit that holds that landing,
 * down to the thread the landing answers (`IssueHistory`'s `landingPlace`), and lands it as one
 * asked for while it is drawn. That thread can stand on a page of the log not read yet: the log's
 * pages can have left the cache while Details was shut, and the log read anew holds its first page
 * alone, which leaves out a thread older than every event on it (`HistoryInput.loadedFrom`). The
 * landing then waits while the history reads on for it (`readsOnForThread`, as `IssueHistory`'s
 * `seeksThread` reads on), and no longer: once a read of the log has failed, or the log has ended
 * without that thread, it has no turn to go to; the reader has the failed read's Retry line where
 * the next page's read failed, or Show more under the entries where a refetch over the pages held
 * failed. Nor has one asked for while Details is shut around the list, nor one whose thread this
 * history no longer holds, as an agents' post a person wrote in, which the outline draws from then
 * on. Each of these ends with the focus where it is, as the outline ends a landing under a node it
 * draws no row of, but for one whose reply takes that node out of this history
 * (`HeldLanding.leavesHistory`), and so does one whose new turn no read has drawn once the read's
 * wait is out (`LANDING_WAIT_MS`), and one still waiting as the history goes.
 */
export function useHistoryLanding({
  bringIntoBox,
  days,
  endLanding,
  handTo,
  landing,
  list,
  open,
  readsOnForThread,
}: {
  readonly bringIntoBox: (element: HTMLElement) => void;
  readonly days: readonly HistoryDay[];
  /** Ends the writer's landing (`OutlineWriter.landed`); undefined where no writer is drawn. */
  readonly endLanding: (() => void) | undefined;
  readonly handTo: (element: HTMLElement) => void;
  /** The writer's landing where it is the history's (`HeldLanding.in`). */
  readonly landing: HeldLanding | undefined;
  readonly list: RefObject<HTMLElement | null>;
  /** Whether Details is open, as `IssueHistory`'s `open` says. */
  readonly open: boolean;
  /** Whether the history still reads the log on for the thread of `landing`, one the writer
   *  opened Details for, which `days` does not hold yet (`IssueHistory`'s `seeksThread`): while
   *  an older page of the log is left to read and no read of the log has failed. False for every
   *  other landing. */
  readonly readsOnForThread: boolean;
}): void {
  const landingAtMount = useRef(landing);
  const endsAtMount = landing === landingAtMount.current && landing?.opensDetails !== true;
  const landingFrom = useRef<LandingSight | undefined>(undefined);
  // The reader, whose own new turn a landing goes to, as the outline reads them: read only while
  // a landing waits, and answered by the shell's own read of them.
  const signedIn = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH, enabled: landing !== undefined });
  const reader = signedIn.data?.login;
  useLayoutEffect(() => {
    if (landing === undefined || endLanding === undefined) return;
    if (endsAtMount || !open) {
      endLanding();
      return;
    }
    const answered = landing.under?.id;
    const thread = answered === undefined ? undefined : threadOf(days, answered);
    if (thread === undefined) {
      if (!readsOnForThread) endLanding();
      return;
    }
    const turns = [thread.root, ...thread.replies];
    let to: HistoryTurn | undefined;
    if (landing.to === "self") {
      to = turns.find((turn) => turn.id === answered);
    } else {
      const look = newOwnNode(landing, landingFrom.current, turns, reader);
      if ("sight" in look) {
        landingFrom.current = look.sight;
        return;
      }
      to = look.made;
    }
    const landedOn = to === undefined ? undefined : drawnTurn(list.current, to.id);
    if (landedOn === undefined) return;
    endLanding();
    bringIntoBox(landedOn);
    const control = landedOn.querySelector<HTMLElement>(ENTRY_CONTROLS);
    if (control !== null) handTo(control);
  });
  // A landing waits for the read that draws the reader's new turn no longer than
  // `LANDING_WAIT_MS`, and no longer than the history it waits in: one still waiting as the
  // history goes - Details shut before a read drew that turn, as a reader on a phone shuts the
  // sheet the writer opened for it - ends then. Only this history can end it, as the outline
  // takes none of its landings, and held on, it would be taken up by the next history to mount at
  // any later open of Details: one the writer opened Details for would draw that history down to
  // its thread and take a new turn of the reader's there. A landing that ends, or a newer one in
  // its place, runs this effect again, and the cleanup of the run before ends nothing while the
  // history is still on the page. Once the history has gone, that cleanup ends the landing the
  // writer holds a microtask later, whichever it is (`endLanding` is the writer's `landed`, which
  // names no landing to end): that is the one this run waited on, since no path today sets a new
  // landing in the task that takes the history off the page - on a phone `land` opens Details and
  // never shuts it (`outline-writer.tsx`), and a turn's Reply shuts Details and sets no landing
  // (`history-entries.tsx`). React runs a mount's effects a second time under StrictMode, their
  // cleanups between, within the same task, so whether the history went is read a microtask on
  // (`onPage`).
  const onPage = useRef(false);
  useEffect(() => {
    onPage.current = true;
    return () => {
      onPage.current = false;
    };
  }, []);
  useEffect(() => {
    if (landing === undefined || endsAtMount || endLanding === undefined) return;
    const late = window.setTimeout(endLanding, LANDING_WAIT_MS);
    return () => {
      window.clearTimeout(late);
      queueMicrotask(() => {
        if (!onPage.current) endLanding();
      });
    };
  }, [endLanding, endsAtMount, landing]);
}
