import { type FocusEvent, type SyntheticEvent, useLayoutEffect, useRef } from "react";

import { REQUEST_DEADLINE_MS } from "../api/client";
import { moveTheBox, placeInView } from "../features/doc/readers-place";
import { PANEL_ATTRIBUTE } from "../features/shell/keymap";
import { focusOnDocument } from "../features/shell/roving";
import { SEND_DEADLINE_MS } from "../features/writes/keyed-write";
import { inputMethodKey } from "../hooks/inputMethodKey";
import {
  thePageLeftItThereSince,
  thePagesOwnScrollCount,
  watchPageScroll,
} from "../lib/readers-offset";
import { commitsOnBlur, takesText } from "../lib/text-entry";
import { afterComponents } from "./after-components";
import { CONTROL } from "./control-names";
import { ROW_SELECTOR } from "./row-marker";

/**
 * The page's focus hand-offs: a component's own hand-off (`useFocusPlace`) and the armed press
 * that hands on the focus a held control loses (`armHeldControl`). A component arms at its root
 * (`armOnPress`), and a held control arms at its own press, even outside such a root
 * (`held-press.ts`). A row is `row-marker.ts`'s one rule, `ROW_SELECTOR`. A loss is the reader's
 * only while a press that armed it is still live there (`causedByReader`, `pressOnRowMark`): on
 * the lost control, inside any row around it, or inside the dialog, panel or selection bar it
 * was lost from. Some hand-offs work from a record of their own instead, and ask none of this,
 * among them ControlRow's chips hand-off, which watches a click inside a chip's box or on
 * **Clear filters** through `useLeavingWatch` until what was clicked leaves or the reader moves
 * (`ControlRow`'s `handOff`),
 * and the Agents page's follow of a row the reader's own pin moved (`AgentsPage`'s
 * `focusAfterPin`), which keeps a pin made from the row holding the focus until the commit that
 * draws it. The Inbox's reading column, row and empty-list hand-offs move the focus only on a
 * record of the reader's own act that took the row or moved the selection (`Inbox.tsx`'s
 * `readerTook` - their writes that take a row, and their act that ended a change the column kept a
 * row for past the list, under a press made after that keep began (`keep-start.ts`) - and
 * `readerStep`, and its own Send's `tookRow`), so a press alone hands nothing on. A write the
 * press began keeps it live while the write is out, however late (`pressWriteOut`, which the app's
 * write store begins for every write it makes, `pressFollowsWrite`), and so does a hold on what
 * answers the press (`holdHandOff`) - a hold over a write holds the press that write began under
 * (`pressOfWrite`), never a later press of the reader's - and its control's own hold, up to the
 * write deadline and only until a hold on what answers the press has begun: a control still held
 * once that hold has ended says only that there is nothing left to do. Where no hold on what
 * answers the press begins - a step of `StepButton` or `Pager` that leaves its control held with
 * no page to go to - its control's own hold keeps the press live up to the write deadline. A
 * hand-off moves only a focus that was in the press's places: a reader who moves the focus out of
 * them leaves the press for good (`ArmedPress`'s `left`, `leftPress`), so a press kept live while
 * its write is out never moves a reader who has gone elsewhere since, even once the focus comes
 * back. A Tab that moves the focus inside the region a press was made in,
 * while that press's own write is out, leaves the press live, since the region's later going is
 * that press's own doing. Nothing armed, a loss is answered as the page answered it before it had
 * any hand-off: the focus stays on the body, and nothing scrolls. A loss
 * under a press on a row's mark is the selection bar's to land while its landing is owed
 * (`yieldMarkPressTo`), and no component's hand-off moves the focus then.
 *
 * A loss the reader caused lands on the control now at the lost control's place in the
 * component's container - one that moved there from the lost control's own row, card or toolbar,
 * and not one that only took its index in the Tab order (`atPlaceOf`) - or the nearest one before
 * it, else on the fallback the component names, else on the own stop the component names for that
 * container, else on the region's own stop. Where neither the container nor the fallback offers a
 * control, and the component names no stop, the hand-off walks back the same way over the
 * region its container was in (`walkBackInRegion`). A component's hand-off answers only for its
 * own controls: a focus in a dialog, a panel or a selection bar drawn inside its container is
 * that region's, and in a selection bar the bar's own hand-off answers a loss the reader caused
 * (`SelectionBar`). So is a focus lost in a list or a panel a control of the container opened
 * outside it, while that list or panel stays (`portalRegionOf`). Each walk back passes over every
 * control that takes typed text (`takesText`) and every control the reader cannot see now
 * (`inSightNow`). It lands a control with `land`, which scrolls a control partly in sight to its
 * nearest edge and one wholly in sight not at all, as it lands and again once the commit it
 * landed in is done. A region's own stop takes the focus with no scroll (`focusOwnStop`). A loss
 * of a control the reader had scrolled out of their sight, read against what the reader could see
 * while the press was armed - a scroll of the window or of a box around it took it out of sight
 * after a read had found it in sight, where a move of the page's own draw with no scroll is none -
 * scrolls nothing and focuses no control (`outOfSight`).
 *
 * When a held control leaves the page or turns natively disabled, its armed press walks back
 * over the control's own region. It checks after the commit's layout effects, and only moves
 * focus still on the body. A component's own hand-off thus goes first.
 *
 * `useDelayedFocus`, `useFocusGrant` and `useQuoteLanding` start pending landings at the owning act
 * and expire them on a later unrelated act or focus move. Quote's recognized Retry press or touch
 * and a navigation's accepted opening stops may continue pending permission, but cannot revive
 * expired permission. One-shot grants are consumed at most once, and mounting or replaying stored
 * data grants no new permission.
 */

const FORM_FIELDS = ["button", "textarea", "input", "select"];

const IN_TAB_ORDER = ':not([tabindex="-1"])';

const TAB_STOP = `[tabindex]${IN_TAB_ORDER}`;

const SUMMARY = "details > summary:first-of-type";

const FOCUSABLE = [
  `a[href]${IN_TAB_ORDER}`,
  `${SUMMARY}${IN_TAB_ORDER}`,
  ...FORM_FIELDS.map((tag) => `${tag}:not(:disabled)${IN_TAB_ORDER}`),
  TAB_STOP,
].join(", ");

export function focusableIn(container: Element): HTMLElement[] {
  return [...container.querySelectorAll<HTMLElement>(FOCUSABLE)].filter(
    (element) => element.closest("[hidden]") === null
  );
}

export function firstFocusableIn(
  container: Element,
  accept: (control: HTMLElement) => boolean
): HTMLElement | undefined {
  for (const element of container.querySelectorAll<HTMLElement>(FOCUSABLE)) {
    if (element.closest("[hidden]") === null && accept(element)) return element;
  }
  return undefined;
}

export function focusOnMount(element: HTMLElement | null): void {
  element?.focus();
}

function placesFrom(
  controls: readonly HTMLElement[],
  index: number,
  atPlace: (control: Element) => boolean
): HTMLElement[] {
  const before = controls.slice(0, Math.min(index, controls.length)).reverse();
  const at = controls[index];
  return at === undefined || !atPlace(at) ? before : [at, ...before];
}

function inRowWithin(element: Element, within: Element): boolean {
  const row = element.closest(ROW_SELECTOR);
  return row !== null && row !== within && within.contains(row);
}

function atPlaceOf(rows: readonly Element[], within: Element): (control: Element) => boolean {
  if (rows.length === 0) return (control) => !inRowWithin(control, within);
  const own = rows.filter((row) => row.isConnected && within.contains(row));
  return (control) => own.some((row) => row.contains(control));
}

function placeIn(container: Element, element: Element): { index: number; counted: boolean } {
  let index = 0;
  for (const control of container.querySelectorAll(FOCUSABLE)) {
    if (control.closest("[hidden]") !== null) continue;
    if (control === element) return { counted: true, index };
    if (!(control.compareDocumentPosition(element) & Node.DOCUMENT_POSITION_FOLLOWING)) break;
    index += 1;
  }
  return { counted: false, index };
}

interface Place {
  readonly around: RegionPlace | null;
  readonly container: Element;
  readonly element: Element;
  index: number;
  readonly portal: Element | null;
  spots: readonly Spot[];
}

/** Where a focused control stood in the region around it or around its component's container
 *  (`handOffRegionAround`): the region, the control's place among the controls the focus can
 *  reach there (`placeIn`), and where it stood in it (`spotsOf`). Read while it holds the
 *  focus, since a control or container that went has no ancestors left to say its region.
 *  A hand-off walks back over that region (`walkBackInRegion`) or focuses its own stop
 *  (`handOffRegionOf`). */
interface RegionPlace {
  index: number;
  readonly region: HTMLElement;
  spots: readonly Spot[];
}

/** Where `element` stands in `region` (`RegionPlace`), or null if it has no such region. */
function regionPlaceOf(region: HTMLElement | null, element: Element): RegionPlace | null {
  if (region === null || region.matches("html, body") || !region.contains(element)) return null;
  return { index: placeIn(region, element).index, region, spots: spotsOf(element, region) };
}

/** The walk back over the region a pressed control or its component's container was in: among
 *  the controls the region draws that are its own
 *  (`drawnIn`), from the place `element` left there (`placeLeft`), to the control now at that
 *  place where it moved there from the element's own row, or from no row where the element stood
 *  in none (`atPlaceOf`), else to the nearest one before it, passing over every control that
 *  takes typed text (`walkBack`) and every control the reader cannot see now (`inSightNow`), and
 *  landed with `land`. Where none of them takes the focus, the region's own stop takes it with
 *  no scroll (`focusOwnStop`). A region no longer in the page and drawn (`present`) moves
 *  nothing. Returns the actual landing, if any. */
function walkBackInRegion(element: Element, around: RegionPlace): HTMLElement | null {
  const { region, spots } = around;
  if (!present(region)) return null;
  const drawn = drawnIn(region);
  const back = walkBack(
    drawn,
    placeLeft({ ...around, element }, region, drawn),
    atPlaceOf(rowsIn(spots), region)
  );
  const landed = landFirstInSight(back);
  if (landed !== null) return landed;
  focusOwnStop(region);
  return document.activeElement === region ? region : null;
}

/** Records the place a dialog's opener stood before focus moved into the dialog. If the opener
 *  goes, walk back in the nearest region that still exists, just as for a lost held control. */
export function returnFromPlaceOf(opener: HTMLElement): () => void {
  const places: RegionPlace[] = [];
  for (
    let element: HTMLElement | null = opener.parentElement;
    element !== null;
    element = element.parentElement
  ) {
    if (!element.matches(`${PRESS_REGION}, main, ${SIDE_LANDMARK}`)) continue;
    const place = regionPlaceOf(element, opener);
    if (place !== null) places.push(place);
  }
  return () => {
    for (const place of places) {
      if (!present(place.region)) continue;
      walkBackInRegion(opener, place);
      return;
    }
  };
}

type FocusLossReader = () => boolean;
const focusLossOwners = new WeakMap<Element, FocusLossReader>();

/** Registers a container's replacement hand-off for a commit that only renders descendants.
 *  The held-control watch and dialog return can ask it after a control leaves the page, when
 *  the owner has had no layout effect to read the loss. */
export function useFocusLossOwner(
  container: { readonly current: Element | null },
  read: FocusLossReader
): void {
  const registered = useRef<Element | null>(null);
  // A child dialog records its opener in a layout effect, before this component's layout
  // setup runs. Keep a surviving root registered across commits so the dialog finds it.
  useLayoutEffect(() => {
    const element = container.current;
    if (registered.current !== null && registered.current !== element) {
      focusLossOwners.delete(registered.current);
    }
    registered.current = element;
    if (element !== null) focusLossOwners.set(element, read);
  });
  useLayoutEffect(
    () => () => {
      if (registered.current !== null) focusLossOwners.delete(registered.current);
      registered.current = null;
    },
    []
  );
}

/** Records the registered owners while `control` still has ancestors. Once it leaves, ask
 *  their current readers nearest first, skipping unregistered owners and stopping at the
 *  first reader that takes the loss. */
export function focusLossOwnerOf(control: Element): FocusLossReader | null {
  let owners: Element[] | null = null;
  for (let element: Element | null = control; element !== null; element = element.parentElement) {
    if (!focusLossOwners.has(element)) continue;
    owners ??= [];
    owners.push(element);
  }
  if (owners === null) return null;
  return () =>
    !control.isConnected && owners.some((owner) => focusLossOwners.get(owner)?.() === true);
}

/**
 * Keeps the keyboard focus off the page's body when a press takes away the element holding it
 * while the component around it stays - a page control that removes itself, a menu's trigger
 * that goes once its value is picked. The focus goes to the control now at that element's place
 * in its container where that control moved there from the element's own row, or from no row
 * where the element stood in none (`atPlaceOf`), else to the nearest one before that place,
 * passing over every control that takes typed text (`walkBack`): the reader never chose such a
 * field, and their next key would be typed into it. Where no other control stands there, the
 * focus goes to what `fallback` names for that container, told the element's place among the
 * container's controls as well (`Place`'s `index`): a table row's fallback is the row itself, a
 * row that has left the page names none, and a group's heading line that has left the table names
 * the control at that place in the heading line now at its place (`DataTable`). A fallback that
 * takes typed text, as a search box does, is passed over by the same rule, so it names no control.
 *
 * The hand-off keeps a sight rule as well. It passes over each of those controls, the fallback
 * included, that the reader cannot see now (`inSightNow`), and lands the first one in sight that
 * takes the focus with `land`. A control partly in sight is scrolled to its nearest edge, the
 * least distance that shows it whole, as it lands and again once the commit is done: a layout
 * effect after this one in that commit can scroll the page back under it, as the Inbox list's
 * `ViewportAnchor` does. A control wholly in sight scrolls nothing. The browser's own scroll of a
 * focused control would pull the page back to one out of sight: the Delivery page's **clear brush
 * window**, with the Window control scrolled out above the window, scrolled the page 46 to 147 px
 * back to that control. Where no control in sight takes the focus, the focus goes with no scroll
 * to the own stop (`focusOwnStop`) that `stopOf` names for the container, where it names one in
 * the page and drawn (`present`) - the table's own, for a heading line that has left it
 * (`DataTable`) - else to the own stop of the region the container is in (`handOffRegionOf`): the
 * dialog or panel holding it, else the shell's main content. A container that has left the page
 * has no ancestors left to say its region, so for one it is the region noted as the element took
 * the focus (`Place`'s `around`): the search bar's dialog a slot of its control row stood in, not
 * the page's main content behind it. Where that region is not in the page and drawn, nothing
 * moves. Where neither the walk nor `fallback` names any control, and `stopOf` names no stop -
 * the container gone, as the project List's head goes with the table when a column filter's pick
 * sends the List to read its issues, or holding none the focus can reach, as the Agents page's
 * header with its select-all disabled - the hand-off walks back over the region the container was
 * in as the element took the focus, from the place the element left there (`walkBackInRegion`).
 *
 * The component puts the handler this returns on its root as `onFocus`, which every focus inside
 * it bubbles to, from a portal too, since React bubbles through its own tree. `containerOf` names
 * the container a focused element is counted in, or null for one outside every container, whose
 * going moves nothing. A focus in a dialog, a panel or a selection bar drawn inside the container
 * (`inRegionWithin`) is no focus on a control of the component either, so its going moves nothing
 * here, and the hand-off never walks out of that region to the component's controls; in a
 * selection bar, the bar's own hand-off (`SelectionBar`) answers a loss the reader caused. An
 * element React bubbled up from a portal is no control of the container, so it is counted at the
 * place of the one counted before it there, in that one's spots, and not at all without one: a
 * nested panel's input is counted where the trigger that opened that panel is. A loss inside a
 * region of its own that such an element stands in (`portalRegionOf`) - the list a `MultiSelect`
 * among the container's controls opens - is that region's to answer while the region stays in the
 * page and drawn: the hand-off moves nothing then, and keeps the place, so the focus the region
 * hands on, as the list hands a focused option its pick takes away to its own text box, is
 * counted where the control that opened the region is. A loss that takes the region away with it
 * is the container's, and the walk starts at that control's place.
 *
 * The place is counted again once the element has gone, off the spot it went from in the
 * container (`placeLeft`): its place counted while it stood there takes in every control before
 * it that went with it - a link taken away with the button after it, in the one parent the
 * press takes away - and the walk would start at the control after them. Where no spot of it went
 * from a parent still in the container, the place counted while it stood there is used.
 *
 * The check runs after every commit of the component, so after the one that took the element
 * away, and moves the focus only when the element has left the page and the focus is on the
 * body. An element still in the page that no longer holds the focus is one the reader moved off,
 * so it is forgotten, and its going later moves nothing. Nor does the going of an element the
 * reader had scrolled out of their sight (`outOfSight`), read from the armed press's record: a
 * live update taking a control out of a row drawn beyond the view, or Mark all read going while
 * the reader is scrolled away, pulls neither a list nor the page back to the control at its
 * place. An element the page's own draw moved out of sight with no scroll of the window or of a
 * box around it is not one the reader scrolled away (`readSight`), so its going is handed on to a
 * control in sight, else to the own stop. Nor does a going the reader did not cause
 * (`causedByReader`): a loss is the reader's only while a press that armed the hand-off is live
 * (`armHandOff`), which is why the component puts `armOnPress` on the same root as this handler,
 * and any other loss leaves the focus on the body with no scroll. Nor does a loss under a press on
 * a row's mark while the selection bar's own landing is owed (`yieldMarkPressTo`): that landing
 * puts the mark at the place in the focus.
 * Such a loss is held back, not dropped: each later commit of the component reads it again while
 * the press that armed it is live (`causedByReader`), so where the bar owes nothing by then and
 * the focus is still on the body, the hand-off answers it as it answers any loss. The press's end
 * ends that wait: a frame and a task after its arm where nothing holds it (`armHandOff`), and
 * never later than its bound (`ACTION_BOUND_MS`), which waits while a write the press began is
 * out.
 * A component with its own replacement rule reads it in a layout effect before this hook.
 * It can register that rule with `useFocusLossOwner` so a lost held
 * control or dialog opener can also reach it after a descendant-only commit.
 * A loss whose container `releases` names, read as the loss is, is another landing's: the hook
 * drops it and moves nothing.
 */
export function useFocusPlace(
  containerOf: (element: Element) => Element | null,
  fallback: (container: Element, index: number) => HTMLElement | null,
  stopOf?: (container: Element) => HTMLElement | null,
  releases?: (container: Element) => boolean
): (event: FocusEvent) => void {
  const place = useRef<Place | null>(null);
  useLayoutEffect(() => {
    const held = place.current;
    if (held === null) return;
    if (held.element === document.activeElement) {
      if (held.container.contains(held.element)) {
        const { counted, index } = placeIn(held.container, held.element);
        if (counted) held.index = index;
        held.spots = spotsOf(held.element, held.container);
        const { around } = held;
        if (around?.region.contains(held.element)) {
          around.index = placeIn(around.region, held.element).index;
          around.spots = spotsOf(held.element, around.region);
        }
      }
      return;
    }
    if (held.portal !== null && !held.element.isConnected && present(held.portal)) return;
    if (!lostInSight(held.element) || releases?.(held.container) === true) {
      place.current = null;
      return;
    }
    const press = armed;
    if (press === null || !causedByReader(held.element)) {
      place.current = null;
      return;
    }
    // The selection bar's landing is owed: the loss is held back for it, and read again at the
    // next commit, until the press ends (above).
    if (press.yieldsTo?.() === true) return;
    place.current = null;
    let walked: HTMLElement[] = [];
    if (held.container.isConnected) {
      const controls = focusableIn(held.container);
      walked = walkBack(
        controls,
        placeLeft(held, held.container, controls),
        atPlaceOf(rowsIn(held.spots), held.container)
      );
    }
    const fallbackControl = fallback(held.container, held.index);
    const candidates =
      fallbackControl === null || takesText(fallbackControl)
        ? walked
        : [...walked, fallbackControl];
    const named = stopOf?.(held.container) ?? null;
    const stop = named !== null && present(named) ? named : null;
    let target =
      candidates.length === 0 && stop === null
        ? held.around === null
          ? null
          : walkBackInRegion(held.element, held.around)
        : landFirstInSight(candidates);
    if (target === null && (candidates.length > 0 || stop !== null)) {
      const region = stop ?? handOffRegionOf(held);
      if (region !== null) {
        focusOwnStop(region);
        if (document.activeElement === region) target = region;
      }
    }
    if (target !== null && armed === press) press.keepRedraw(target);
  });
  return (event) => {
    const element = event.target;
    const container = containerOf(element);
    if (container === null || inRegionWithin(container, element)) {
      place.current = null;
      return;
    }
    const before = place.current;
    const carried = before?.container === container ? before : null;
    if (!container.contains(element)) {
      place.current =
        carried === null
          ? null
          : { ...carried, element, portal: portalRegionOf(container, element) };
      return;
    }
    const { counted, index } = placeIn(container, element);
    place.current = {
      around: regionPlaceOf(handOffRegionAround(container), element),
      container,
      element,
      index: counted ? index : (carried?.index ?? -1),
      portal: null,
      spots: spotsOf(element, container),
    };
  };
}

/** Answers the loss of a held control after layout effects have had their turn. When a
 *  component has moved the focus, or the reader had scrolled the control out of sight, this
 *  hand-off moves nothing. A selection bar owns its removals, even where its return waits
 *  for the foot's pass (`SelectionBar`). The control it lands on is the one the press watches from
 *  then on (`ArmedPress`'s `follow`), so where the same write takes that one away too, the press
 *  hands the focus on again from there, while the focus is still where the press put it. */
function handOffHeldControl(control: Element, place: RegionPlace): void {
  if (!control.isConnected && place.region.matches(SELECTION_BAR)) return;
  const press = armed;
  if (
    press !== null &&
    focusOnDocument() &&
    causedByReader(control) &&
    !outOfSight(control) &&
    press.yieldsTo?.() !== true
  ) {
    const handle = handleOfPress.get(press);
    // A refusal's leaving watch hears focusin during the walk, before its result is recorded.
    // That automatic move belongs to this press, not to a reader who moved away.
    if (handle !== undefined) handle.placingIn = place.region;
    let landing: HTMLElement | null;
    try {
      landing = walkBackInRegion(control, place);
    } finally {
      if (handle !== undefined) handle.placingIn = undefined;
    }
    // A held replacement, such as Snoozing…, can leave in the same write's final redraw.
    if (landing !== null && armed === press && isHeld(landing)) press.keepRedraw(landing);
    if (landing !== null && armed === press) press.follow(landing);
    if (landing !== null && handle !== undefined) {
      const mark = { region: new WeakRef(place.region), target: new WeakRef(landing) };
      handle.landing = mark;
      landing.addEventListener(
        "focusout",
        () => {
          if (handle.landing === mark) handle.landing = undefined;
        },
        { once: true }
      );
    }
  }
}

const DIALOG = `[role="dialog"], [${PANEL_ATTRIBUTE}]`;

function rowsAround(element: Element): Element[] {
  const rows: Element[] = [];
  for (
    let row = element.closest(ROW_SELECTOR);
    row !== null;
    row = row.parentElement?.closest(ROW_SELECTOR) ?? null
  ) {
    rows.push(row);
  }
  return rows;
}

const MARK = 'input[type="checkbox"]';

function isRowMark(element: Element): boolean {
  return element.matches(MARK) && element.closest(ROW_SELECTOR) !== null;
}

const barSelections = new WeakMap<Element, () => readonly Element[]>();

export function registerBarSelection(bar: Element, marked: () => readonly Element[]): () => void {
  barSelections.set(bar, marked);
  return () => {
    if (barSelections.get(bar) === marked) barSelections.delete(bar);
  };
}

function markedListAround(bar: Element, marked: readonly Element[]): Element | null {
  for (let around = bar.parentElement; around !== null; around = around.parentElement) {
    for (const row of marked) {
      if (around.contains(row)) return around;
    }
  }
  return null;
}

const SELECTION_BAR = `[data-control="${CONTROL.selectionBar}"]`;

const PRESS_REGION = `${DIALOG}, ${SELECTION_BAR}`;

/** Landmarks that can hold a focus hand-off outside main. */
const SIDE_LANDMARK = "aside, nav";

function rendered(element: Element): boolean {
  return element.closest("[hidden]") === null && element.getClientRects().length > 0;
}

function drawnIn(region: Element): HTMLElement[] {
  const boundary = region.matches(SELECTION_BAR) ? PRESS_REGION : DIALOG;
  return focusableIn(region).filter(
    (control) => (control.closest(boundary) ?? region) === region && rendered(control)
  );
}

function present(region: Element): boolean {
  return region.isConnected && rendered(region);
}

function handOffRegionAround(container: Element): HTMLElement | null {
  const region =
    container.closest(DIALOG) ?? container.closest("main") ?? document.querySelector("main");
  return region instanceof HTMLElement ? region : null;
}

function handOffRegionOf({ around, container }: Place): HTMLElement | null {
  const region = container.isConnected ? handOffRegionAround(container) : (around?.region ?? null);
  return region !== null && present(region) ? region : null;
}

function inRegionWithin(container: Element, element: Element): boolean {
  const region = element.closest(PRESS_REGION);
  return region !== null && region !== container && container.contains(region);
}

function portalRegionOf(container: Element, element: Element): Element | null {
  const region = element.closest(DIALOG);
  return region !== null && !region.contains(container) ? region : null;
}

function countBefore(controls: readonly Element[], node: Node): number {
  let index = 0;
  for (const control of controls) {
    if (
      control === node ||
      !(control.compareDocumentPosition(node) & Node.DOCUMENT_POSITION_FOLLOWING)
    ) {
      break;
    }
    index += 1;
  }
  return index;
}

/** Whether the keyboard focus is lost: on the body, or still on an element that has left the
 *  page. Chromium, Firefox and WebKit, as Playwright runs them, name the body at once when the
 *  focused element or a parent of it is removed (measured: read at once, in a microtask, a task and
 *  a frame); an element hidden or disabled under the focus stays named until the task after the
 *  next frame. The element that has left the page is checked as well, so an engine that names it
 *  until its focus fixup is read the same way. `MultiSelect` asks it as its list closes over its
 *  own text box and after a press on a row. `useDialog` and the Priorities page ask it too.
 *  Through `lostInSight`, a component's hand-off (`useFocusPlace`) and the Inbox hand-off
 *  (`useInboxHandOff`) ask it. The held control's hand-off (`handOffHeldControl`), ControlRow's
 *  chips hand-off and the selection bar's (`SelectionBar`), among others, ask `focusOnDocument()`
 *  instead, the body alone, which agrees with this after a removal, since every engine names
 *  the body at once then (measured above). */
export function focusLost(): boolean {
  const focused = document.activeElement;
  return focused === null || focused === document.body || !focused.isConnected;
}

function land(element: HTMLElement, show: () => void): boolean {
  if (!focusNoScroll(element)) return false;
  show();
  queueMicrotask(() => {
    if (document.activeElement === element) show();
  });
  return true;
}

function showWhole(element: HTMLElement, clips: Map<Element, boolean>, onlyCut: boolean): void {
  const boxes = clippingBoxes(element, clips);
  const sight = sightOf(boxes);
  const drawn = boxOf(element);
  if (liesWithin(drawn, sight) || (onlyCut && !meets(drawn, sight))) return;
  placeInView(element, { block: "nearest" });
  for (const box of [...boxes, null]) {
    scrollAcross(box, boxOf(element), box === null ? viewport() : scrollportOf(box));
  }
}

/** Lands the first of `candidates`, in their order, that the reader can see now (`inSightNow`)
 *  and that takes the focus (`land`): a component's hand-off lands so (`useFocusPlace`,
 *  `walkBackInRegion`). Returns the control that took it, if any. */
export function landFirstInSight(candidates: readonly HTMLElement[]): HTMLElement | null {
  const clips = new Map<Element, boolean>();
  return (
    candidates.find(
      (candidate) =>
        inSightNow(candidate, clips) && land(candidate, () => showWhole(candidate, clips, true))
    ) ?? null
  );
}

export function landWhole(element: HTMLElement): boolean {
  const clips = new Map<Element, boolean>();
  return land(element, () => showWhole(element, clips, false));
}

const READING_COLUMN = "[data-inbox-pane-scroller]";

export function movePageFocus(element: HTMLElement, { pressed = false } = {}): void {
  if (element.closest(READING_COLUMN) === null) element.focus();
  else if (pressed) focusNoScroll(element);
  else landWhole(element);
}

export function scrollToNearest(
  element: Element,
  head: Element | null = null,
  origin?: { readonly box: HTMLElement; readonly top: number },
  over: Element | null = null,
  foot: Element | null = null
): void {
  const boxes = clippingBoxes(element);
  const headBox = head === null ? undefined : boxes.find((box) => box.contains(head));
  for (const box of boxes) {
    const drawn = boxOf(element);
    const sight = aboveFoot(
      belowHead(scrollportOf(box), box === headBox ? head : null),
      foot,
      drawn
    );
    const from = box === origin?.box ? origin.top - box.scrollTop : 0;
    scrollNearestIn(box, drawn, sight, from, roomIn(box, sight));
  }
  const drawn = boxOf(element);
  scrollNearestIn(
    null,
    drawn,
    aboveFoot(
      belowHead(belowHead(viewport(), headBox === undefined ? head : null), over),
      foot,
      drawn
    )
  );
}

export function landNearest(
  element: HTMLElement,
  head: Element | null = null,
  origin?: { readonly box: HTMLElement; readonly top: number },
  over: Element | null = null,
  foot: Element | null = null
): boolean {
  let firstOrigin = origin;
  return land(element, () => {
    scrollToNearest(element, head, firstOrigin, over, foot);
    firstOrigin = undefined;
  });
}

/** Keeps a component's landing attributable to its write until the redraw settles. */
export function keepFocusThroughRedraw(press: WritePress, target: HTMLElement): void {
  if (armed !== null && pressOf(press) === armed) armed.keepRedraw(target);
}

/** Whether the focus is still on a landing outside the dialog from a press inside it. */
export function focusOnPressLandingFrom(dialog: HTMLElement): boolean {
  const press = armed;
  const landing = press?.redraw;
  return (
    landing != null &&
    landing === document.activeElement &&
    landing.isConnected &&
    !dialog.contains(landing) &&
    (press?.regionAtArm === dialog || pressMadeIn(dialog))
  );
}

function scrollNearestIn(
  scroller: HTMLElement | null,
  drawn: Edges,
  sight: Edges,
  from = 0,
  room = sight
): void {
  const fits =
    Math.ceil(drawn.bottom - sight.bottom) <= from && from <= Math.floor(drawn.top - sight.top);
  const top = fits ? from : nearestDelta(drawn.top, drawn.bottom, room.top, room.bottom, from);
  moveTheBox(scroller, top, acrossBy(drawn, sight));
}

function scrollAcross(scroller: HTMLElement | null, drawn: Edges, sight: Edges): void {
  moveTheBox(scroller, 0, acrossBy(drawn, sight));
}

function acrossBy(drawn: Edges, sight: Edges): number {
  return nearestDelta(drawn.left, drawn.right, sight.left, sight.right);
}

function nearestDelta(start: number, end: number, low: number, high: number, from = 0): number {
  const min = Math.ceil(end - high);
  const max = Math.floor(start - low);
  if (min <= max) return Math.max(min, Math.min(from, max));
  if (start < low && end > high) return 0;
  return Math.abs(from - min) <= Math.abs(from - max) ? min : max;
}

interface Edges {
  readonly bottom: number;
  readonly left: number;
  readonly right: number;
  readonly top: number;
}

function boxOf(element: Element): Edges {
  const { bottom, left, right, top } = element.getBoundingClientRect();
  return { bottom, left, right, top };
}

function viewport(): Edges {
  return { bottom: window.innerHeight, left: 0, right: window.innerWidth, top: 0 };
}

function scrollportOf(box: Element): Edges {
  const drawn = boxOf(box);
  const top = drawn.top + box.clientTop;
  const left = drawn.left + box.clientLeft;
  return {
    bottom: box.clientHeight ? top + box.clientHeight : drawn.bottom,
    left,
    right: box.clientWidth ? left + box.clientWidth : drawn.right,
    top,
  };
}

function belowHead(edges: Edges, head: Element | null): Edges {
  return head === null
    ? edges
    : { ...edges, top: Math.max(edges.top, head.getBoundingClientRect().bottom) };
}

function aboveFoot(edges: Edges, foot: Element | null, drawn: Edges): Edges {
  if (foot === null) return edges;
  const cover = foot.getBoundingClientRect();
  const under =
    cover.height > 0 &&
    cover.left < drawn.right &&
    cover.right > drawn.left &&
    cover.top > edges.top &&
    cover.top < edges.bottom;
  return under ? { ...edges, bottom: cover.top } : edges;
}

function roomIn(box: Element, sight: Edges): Edges {
  const port = scrollportOf(box);
  const padding = (value: string): number => {
    const size = Number.parseFloat(value);
    if (!Number.isFinite(size)) return 0;
    return value.endsWith("%") ? (size * (port.bottom - port.top)) / 100 : size;
  };
  const { scrollPaddingBottom, scrollPaddingTop } = getComputedStyle(box);
  return {
    ...sight,
    bottom: Math.min(sight.bottom, port.bottom - padding(scrollPaddingBottom)),
    top: Math.max(sight.top, port.top + padding(scrollPaddingTop)),
  };
}

function sightOf(boxes: Iterable<Element>, edgesOf = boxOf): Edges {
  let { bottom, left, right, top } = viewport();
  for (const box of boxes) {
    const edges = edgesOf(box);
    top = Math.max(top, edges.top);
    left = Math.max(left, edges.left);
    bottom = Math.min(bottom, edges.bottom);
    right = Math.min(right, edges.right);
  }
  return { bottom, left, right, top };
}

export function visibleMarkPoint(
  mark: HTMLElement,
  clips: Map<Element, boolean>,
  head: Element | null,
  foot: Element | null = null
): { x: number; y: number } | null {
  const drawn = boxOf(mark);
  const sight = aboveFoot(
    belowHead(sightOf(clippingBoxes(mark, clips), scrollportOf), head),
    foot,
    drawn
  );
  const left = Math.max(drawn.left, sight.left);
  const right = Math.min(drawn.right, sight.right);
  const top = Math.max(drawn.top, sight.top);
  const bottom = Math.min(drawn.bottom, sight.bottom);
  if (left < right && top < bottom) return { x: (left + right) / 2, y: (top + bottom) / 2 };
  if (drawn.top === drawn.bottom && drawn.left === drawn.right && liesWithin(drawn, sight)) {
    return { x: drawn.left, y: drawn.top };
  }
  return null;
}

function meets(drawn: Edges, sight: Edges): boolean {
  return (
    drawn.bottom >= sight.top &&
    drawn.top <= sight.bottom &&
    drawn.right >= sight.left &&
    drawn.left <= sight.right
  );
}

function liesWithin(drawn: Edges, sight: Edges): boolean {
  return (
    drawn.top >= sight.top &&
    drawn.bottom <= sight.bottom &&
    drawn.left >= sight.left &&
    drawn.right <= sight.right
  );
}

function inSight(element: Element, boxes: Iterable<Element>): boolean {
  return meets(boxOf(element), sightOf(boxes));
}

export const CLIPPING_OVERFLOW: Record<string, true> = {
  auto: true,
  clip: true,
  hidden: true,
  scroll: true,
};

function clippingBoxes(element: Element, clips?: Map<Element, boolean>): HTMLElement[] {
  return clippingBoxesFrom(element.parentElement, clips);
}

function clippingBoxesFrom(
  nearest: HTMLElement | null,
  clips?: Map<Element, boolean>
): HTMLElement[] {
  const boxes: HTMLElement[] = [];
  for (
    let box = nearest;
    box !== null && box !== document.body && box !== document.documentElement;
    box = box.parentElement
  ) {
    let clipping = clips?.get(box);
    if (clipping === undefined) {
      const { overflowX, overflowY } = getComputedStyle(box);
      clipping = CLIPPING_OVERFLOW[overflowX] === true || CLIPPING_OVERFLOW[overflowY] === true;
      clips?.set(box, clipping);
    }
    if (clipping) boxes.push(box);
  }
  return boxes;
}

export function boxInSight(box: DOMRect, inside: Node): DOMRect | null {
  const nearest = inside instanceof HTMLElement ? inside : inside.parentElement;
  return meets(box, sightOf(clippingBoxesFrom(nearest))) ? box : null;
}

/** The element the focus was last noted on while a press is armed, and whether the reader has
 *  scrolled it out of sight. Read at the focus, each animation frame, and before page-owned
 *  scroll writes. The last boundary preserves a reader scroll that precedes a correction in
 *  the same frame. A hand-off keeps the last read before the element leaves; a detached
 *  element's zero rectangle cannot establish that it is in sight (`outOfSight`). */
interface Sight {
  readonly boxes: readonly Element[];
  readonly element: HTMLElement;
  /** The scroll positions of the window and of each box in `boxes`, each as left then top - the
   *  window's `scrollX` and `scrollY`, then each box's `scrollLeft` and `scrollTop` - as of the
   *  last save (`readSight`): a read that found the element in sight, the read at the focus
   *  included, one that found every position standing at the save again, or one that read a move
   *  since as the page's own place-keeping; null until a read has found it in sight. */
  scrolls: number[] | null;
  /** How many scrolls the page's own place-keeping had recorded at the save of `scrolls`
   *  (`thePagesOwnScrollCount`): a move since then is the page's only where a scroll it recorded
   *  after this mark left the box there (`movedByThePage`). */
  pageScrolls: number;
  seen: boolean;
}

function saveScrolls(watched: Sight): void {
  const scrolls: number[] = watched.scrolls ?? [];
  scrolls[0] = window.scrollX;
  // Not the reader's place: a snapshot the next read compares to tell that a scroll moved.
  scrolls[1] = window.scrollY;
  let at = 2;
  for (const box of watched.boxes) {
    scrolls[at] = box.scrollLeft;
    scrolls[at + 1] = box.scrollTop;
    at += 2;
  }
  watched.scrolls = scrolls;
  watched.pageScrolls = thePagesOwnScrollCount();
}

function stillAt(scrolls: readonly number[], boxes: readonly Element[]): boolean {
  // Not the reader's place: the offsets `saveScrolls` kept, compared to tell that a scroll moved.
  if (window.scrollX !== scrolls[0] || window.scrollY !== scrolls[1]) return false;
  let at = 2;
  for (const box of boxes) {
    if (box.scrollLeft !== scrolls[at] || box.scrollTop !== scrolls[at + 1]) return false;
    at += 2;
  }
  return true;
}

/** Whether every changed scroll position matches a page-owned record newer than the sight's
 *  last save, on both axes (`thePageLeftItThereSince`). A record predating the save cannot
 *  excuse a reader's jump back to an old page position. */
function movedByThePage(scrolls: readonly number[], watched: Sight): boolean {
  const mark = watched.pageScrolls;
  // Not the reader's place: the offsets `saveScrolls` kept, compared to tell that a scroll moved.
  const windowMoved = window.scrollX !== scrolls[0] || window.scrollY !== scrolls[1];
  if (windowMoved && !thePageLeftItThereSince(null, mark)) return false;
  let at = 2;
  for (const box of watched.boxes) {
    const moved = box.scrollLeft !== scrolls[at] || box.scrollTop !== scrolls[at + 1];
    if (moved && !(box instanceof HTMLElement && thePageLeftItThereSince(box, mark))) return false;
    at += 2;
  }
  return true;
}

/** Reads whether a scroll took the tracked control out of sight. Content moving without a
 *  scroll is not the reader scrolling away, and a matching fresh page-scroll record can keep
 *  the last reading. Reading before page writes prevents their new records from hiding an
 *  earlier reader scroll, even within one frame. Once a read finds the reader scrolled away,
 *  page records cannot reclaim it: only finding the element in sight again, or every offset
 *  back at the saved positions, refreshes that baseline. */
function readSight(watched: Sight): void {
  const { scrolls } = watched;
  // Every position standing where the last save left it is that save again, mark included: a page
  // record from before it describes a scroll these positions have already been through.
  if (
    inSight(watched.element, watched.boxes) ||
    (scrolls !== null && stillAt(scrolls, watched.boxes))
  ) {
    saveScrolls(watched);
    watched.seen = true;
    return;
  }
  if (scrolls === null) {
    watched.seen = true;
    return;
  }
  if (watched.seen && movedByThePage(scrolls, watched)) {
    saveScrolls(watched);
    return;
  }
  watched.seen = false;
}

/** Whether the reader had scrolled `element` out of their sight, as the armed press last read it
 *  (`ArmedPress`'s `sight`): a scroll of the window or of a box that clips it took it out of
 *  sight after a read had found it in sight (`readSight`). An element the page's own draw moved
 *  out of sight with no scroll is not one, nor is one a scroll of the page's own place-keeping
 *  moved. False for an element it has not noted, and with nothing armed. The two component
 *  hand-offs (`useFocusPlace`, `SelectionBar`) ask it before they move the focus, so neither
 *  pulls a list or the page back to a place the reader scrolled away from. A read at the loss
 *  would be wrong, since an element that has left the page has the viewport's top-left corner
 *  for its box, which counts as in sight. */
export function outOfSight(element: Element): boolean {
  const watched = armed?.sight ?? null;
  return watched?.element === element && !watched.seen;
}

/** The element left the page, focus fell to the body, and the reader had not scrolled it away. */
export function lostInSight(element: Element): boolean {
  return !element.isConnected && focusLost() && !outOfSight(element);
}

export function focusedOutOfSight(): boolean {
  const watched = armed?.sight ?? null;
  return watched !== null && !watched.seen;
}

const HELD = '[aria-disabled="true"], :disabled';

function isPress(event: Event): event is Event & { readonly target: Element } {
  const { target } = event;
  if (!(target instanceof Element)) return false;
  if (event.type === "change" || event.type === "input") return !commitsOnBlur(target);
  if (!(event instanceof KeyboardEvent)) return true;
  if (inputMethodKey(event)) return false;
  if (!takesText(target)) return true;
  const { key } = event;
  return (
    key === "Escape" ||
    key === "Tab" ||
    (key === "Enter" && target instanceof HTMLInputElement) ||
    ((event.ctrlKey || event.metaKey || event.altKey) && !typesCharacter(event))
  );
}

function typesCharacter(event: KeyboardEvent): boolean {
  return (
    event.getModifierState("AltGraph") ||
    (event.altKey && !event.ctrlKey && !event.metaKey && event.key.length === 1)
  );
}

function heldControl(element: Element): Element | null {
  return element.isConnected ? element.closest(HELD) : null;
}

function isHeld(element: Element): boolean {
  return heldControl(element) !== null;
}

/** The longest an armed press stays live once no write it began is out, counted from the arm
 *  (`armHandOff`), again from each write its action begins where the action says so
 *  (`actionWriteBegins`), and again from the end of each write it began (`pressWriteOut`), but
 *  never while such a write is out: the app's write deadline (`SEND_DEADLINE_MS`), the longest its
 *  control's hold keeps it live, and then the request deadline (`REQUEST_DEADLINE_MS`), which
 *  bounds the hold through the re-read that answers the write (`useReadBound`). It is the longest
 *  one write that lands within its deadline, and then its re-read, can take, and it bounds every
 *  hold over the press the same way: a write that ended leaving open whether it was made keeps
 *  its press live through the read that would draw it, up to this bound from its end
 *  (`pressFollowsWrite`). So an action of several writes, as the List's Start next, keeps its
 *  press live while it writes and ends it that long after the last write it began or ended. */
export const ACTION_BOUND_MS = SEND_DEADLINE_MS + REQUEST_DEADLINE_MS;

export const LONE_MODIFIERS: Readonly<Record<string, true>> = {
  Alt: true,
  Control: true,
  Meta: true,
  Shift: true,
};

interface ArmedPress {
  readonly addRoot: (root: Element, rows?: () => readonly Element[]) => void;
  readonly blankInBar: (pressed: Element) => boolean;
  readonly control: Element;
  readonly end: () => void;
  /** Makes `landing`, the control a hand-off of the press's put the focus on, the one the press
   *  watches for a loss in place of its own control or an earlier landing (`watchControl`), and
   *  the press's own (`causedByReader`), until the press ends. */
  readonly follow: (landing: Element) => void;
  /** The control the press follows (`follow`), else null. */
  readonly followed: Element | null;
  readonly hold: () => () => void;
  /** Keeps the press live while a write it began is out (`pressWriteOut`), with no bound counted
   *  meanwhile (`ACTION_BOUND_MS`). Answers what ends that, which counts the bound from then;
   *  once the press has ended, or its bound has passed, it keeps nothing. */
  readonly beginWrite: () => () => void;
  /** What keeps the press live beyond its control's own hold (`Keepers`). */
  readonly keepers: Keepers;
  /** Keeps this landing attributable to the press until its write and redraw settle. */
  readonly keepRedraw: (target: HTMLElement) => void;
  readonly redraw: HTMLElement | null;
  readonly holds: (pressed: Element) => boolean;
  /** Where the focus went when it last moved away from where the press put it, else null: from
   *  an element of the press's (`ownsElement`), still in the page and enabled, to one outside the
   *  press's places that the press does not hold, by no pointer press on a control it holds
   *  (`onFocus`). A hand-off moves the focus from a control that has gone or been disabled, so it
   *  is no such move. While that element is still outside the press's places, the reader has left
   *  the press (`leftPress`), even once the focus comes back: a focus moved back by a key or a
   *  script grants nothing new. A component that moves the focus first and then makes its target
   *  the press's own, as a pick's trigger becomes a root (`armPickFrom`) or a hand-off's landing
   *  its redraw (`keepFocusThroughRedraw`), leaves nothing. */
  left: Element | null;
  note: { readonly element: Element; readonly region: Element | null } | null;
  /** The region of the press itself, even if its control left before the region closed. */
  readonly regionAtArm: Element | null;
  readonly roots: ReadonlySet<Element>;
  sight: Sight | null;
  takenFrom: Element | null;
  readonly wrote: () => void;
  /** Watches this press's own control for a loss the component has not answered
   *  (`armHeldControl`). Other presses arm only the component hand-offs. */
  readonly watchControl: () => void;
  yieldsTo: (() => boolean) | null;
}

/** What keeps an armed press live beyond its control's own hold: the holds on what answers it
 *  that are on (`holdHandOff`) and the writes it began that are out (`pressWriteOut`), with what
 *  the press that holds them now does as one ends. A press a dialog's close moves to the dialog's
 *  opener takes them over (`armHeldControl`), so what began under the press in the dialog keeps
 *  the opener's press live. */
interface Keepers {
  readonly answers: Set<object>;
  readonly writes: Set<object>;
  /** Reads again whether anything keeps the press that holds these live. */
  changed: () => void;
  /** Counts that press's bound from now (`ArmedPress`'s `wrote`). */
  wrote: () => void;
}

let armed: ArmedPress | null = null;

/**
 * Arms the component hand-offs for the reader's press on `pressed`: a loss counts as the reader's
 * only while a press that armed them is live, and with nothing armed a loss is answered as the
 * page answered it before it had any hand-off, on the body with nothing scrolled
 * (`causedByReader`). A component calls it at its own root through `armOnPress`, which hands it
 * that root (`root`); the selection bar also arms it for a press on a row's mark
 * (`SelectionBar`), with no root. A selection bar's root hands it `rows` as well: the elements the
 * list it stands over names as its rows where their markup makes them none (`SelectionBar`'s
 * `rows`, the Inbox's reading view for the row it shows), read at the arm with that list.
 *
 * The press records the control it landed on (`ArmedPress`'s `control`), the root of the
 * component it was armed at (`roots`) with the controls already held in it, the region it was
 * made in (`madeIn`: the dialog, panel or selection bar around that control, `PRESS_REGION`, else
 * the main element holding it, else none), whether that control was already held (`heldBefore`),
 * and the focused element with the region around it (`note`). A second press while one is armed
 * ends the one before it, save two, which add only the root they are armed at. A press on the
 * armed control again - a checkbox's `click` and then its `change`, or the same click heard at a
 * component's root inside another's - restarts nothing. Nor does a press on a control the armed
 * press holds now by a hold that began after it, or on anything inside that control (`holds`):
 * its own control, a control of a root it was armed at that was not held as it was armed, or,
 * for a press armed at a selection bar, such a control in a marked row of the list the bar stands
 * over (`markedListAround`) or in a marked row of the `rows` it was handed, which counts for
 * nothing else. A double click or a repeated Enter on a held control takes the press without a
 * write, so the first press stays the cause, with its bounds as they were: a second Enter on the
 * Inbox bar's Snooze selected asks, held while the snooze picked in its list is out, though that
 * pick took the list's text box it was made in away, a double click on a marked Inbox card's own
 * Snooze, which that snooze holds too, and a press on the Snooze in the head of the Inbox's
 * reading view, which the bar's Snooze holds over the row the view shows. A
 * press on a control held before the arm is the reader's next act, and arms anew, and so is any
 * other press in that list: another row's own Dismiss, a row's link, a control in a marked row
 * the bar's action does not hold. A press on a control the armed press holds outside its own
 * control notes where it took the focus from (`takenFrom`), which the selection bar reads as it
 * goes (`repeatTookFocusFrom`). A press on a row's mark takes what says whether the selection
 * bar's own landing is owed (`yieldMarkPressTo`), and while it is, a component's hand-off leaves
 * a loss under that press to the bar's landing (`useFocusPlace`).
 *
 * The press is live from the arm until a frame and a task after the last of what keeps it live
 * ends (`afterComponents`), so the commit that draws its answer and the effects after it are
 * still its own. A press that holds nothing ends a frame and a task after the arm. A write it
 * began keeps it live while the write is out, however late (`pressWriteOut`). A hold on what
 * answers it (`holdHandOff`), begun while it is live, keeps it live until the hold ends, and one
 * begun once it has ended keeps nothing live. Its control held by a hold that began after the arm
 * keeps it live too, up to the app's write deadline (`SEND_DEADLINE_MS`) from the arm, and only
 * until a hold on what answers it has begun: once every such hold has ended its action is
 * answered, and a control still held after that - the project List's Move, which its own press
 * leaves with no epic to move to - says only that there is nothing to do, which keeps no press
 * live. The control's hold is watched rather than polled, with a watch on the page's
 * `aria-disabled`, `disabled` and children, so the control going, its fieldset enabled again or
 * its write refused ends that hold. Nothing pulls the focus back to a control a refused write lets
 * go. At `ACTION_BOUND_MS` from the arm, from the last write its action began where the action
 * says so (`actionWriteBegins`), or from the end of the last write it began, and never while a
 * write it began is out, the press stops counting whatever is still on and ends a frame and a
 * task later.
 * The same watch sees a held control's removal or native disable. If the browser still names
 * the disabled control as active when the press would end, the press allows one more frame
 * and task for the browser's focus fixup, within its action bound.
 *
 * The reader's next act disarms it, read by listeners on the document installed only while a
 * press is armed: a pointer press anywhere outside the armed control, the controls it holds
 * (`holds`), and empty space inside a selection bar root it was armed at while its write is out
 * (`blankInBar`, where a click focuses the bar's line and acts on no control, so the bar's later
 * going still hands the focus on as from the bar, while a press on another control in the bar or
 * anywhere outside it still ends it), and any key that is a press of theirs (`isPress`) and no
 * modifier pressed alone, other than a key on one of those. Tab, with Shift or without, moves the
 * focus off that control to another, so it disarms the press as well, save while the press's write
 * is out - a write it began out, a hold on what answers it on, or its control held as above -
 * where it waits for the focus to land
 * (`focusin`, or the Tab's own `keyup`): a landing inside the region the press was made in keeps
 * it live, since that region's later going is the press's own doing, as the project List's
 * selection bar goes once the writes of its Take out of epic land and the list read after them
 * settles, and a landing anywhere else disarms it. Escape arms nothing at a component's root
 * (`armOnPress`): a control it takes away is the reader leaving it. The selection bar alone arms
 * on it (`SelectionBar`), whose hand-off counts Escape from a control inside it as the reader's.
 *
 * While armed, the press reads at every animation frame what the reader can see of the focused
 * element (`readSight`): one out of sight counts as scrolled away only once a read has found it in
 * sight and the window's scroll position, or that of a box that clips it, has moved since the last
 * read that did. An element never yet in sight is not counted as scrolled away, since WebKit
 * scrolls a focused control into view a frame after the focus, and neither is one the page's own
 * draw moved out of sight with no scroll. The read stops while that element is not in the page
 * and drawn, so what the last read before it went saw stands, and the loop stops with the press.
 */
export function armHandOff(
  pressed: Element,
  root?: Element,
  rows?: () => readonly Element[]
): void {
  const control = pressed.matches(ROW_CONTROL)
    ? pressed
    : (pressed.closest(ROW_CONTROL) ?? pressed);
  const before = armed;
  if (
    before !== null &&
    (before.control === control || before.holds(pressed) || before.blankInBar(pressed))
  ) {
    if (root !== undefined) before.addRoot(root, rows);
    return;
  }
  before?.end();
  armed = armPress(control, { root, rows });
}

/** Arms the shared hand-off before a hold primitive runs its press. A root may already have
 *  armed the same press. Only the press's own control is watched: a repeat on a control another
 *  press holds must not take over its hand-off. When a dialog returns focus, only a live press
 *  made inside that dialog transfers to the opener. The opener may already be held by the write
 *  the dialog started: that hold counts as part of the transferred press, not as an earlier one.
 *  The transferred press takes over what kept the press in the dialog live (`Keepers`), and the
 *  handle of that press (`pressOfWrite`) stands for it from then on, so a write begun in the
 *  dialog, and every hold over it, follows the press to the opener. */
export function armHeldControl(control: Element, fromDialog?: HTMLElement): void {
  if (fromDialog === undefined) {
    armHandOff(control);
  } else {
    const from = armed;
    if (from === null || !(from.regionAtArm === fromDialog || pressMadeIn(fromDialog))) return;
    from.end();
    armed = armPress(control, { keepers: from.keepers });
    const handle = handleOfPress.get(from);
    if (handle !== undefined) {
      handle[pressOfHandle] = new WeakRef(armed);
      handleOfPress.set(armed, handle);
    }
  }
  if (armed?.control === control) armed.watchControl();
}

/** The hand-off of a pick from a list a trigger opened, portalled outside the trigger's
 *  component (`MultiSelect`). Where a root armed the pick (`ARM_ON_PRESS`), the trigger becomes
 *  one more root of that press (`roots`), so a place that holds the trigger - the row it stands
 *  in - holds the press, and the press stays the pick's. Where nothing is armed, the pick is the
 *  trigger's own press (`armHeldControl`). */
export function armPickFrom(trigger: Element): void {
  if (armed === null) armHeldControl(trigger);
  else armed.addRoot(trigger);
}

export function armAtRowMarks(accepts: (mark: Element) => boolean): () => void {
  const armOnMark = (event: Event) => {
    const { target } = event;
    if (target instanceof Element && isRowMark(target) && accepts(target)) armHandOff(target);
  };
  document.addEventListener("click", armOnMark, true);
  document.addEventListener("change", armOnMark, true);
  return () => {
    document.removeEventListener("click", armOnMark, true);
    document.removeEventListener("change", armOnMark, true);
  };
}

export function armOnPress(event: SyntheticEvent, rows?: () => readonly Element[]): void {
  const pressed = event.nativeEvent;
  if (pressed instanceof KeyboardEvent) {
    const { key, target } = pressed;
    if (!(target instanceof Element) || inputMethodKey(pressed)) return;
    if (key === "Enter" || (key === " " && !takesText(target))) {
      armHandOff(target, event.currentTarget, rows);
    }
    return;
  }
  if (isPress(pressed)) armHandOff(pressed.target, event.currentTarget, rows);
}

export const ARM_ON_PRESS = {
  onChangeCapture: armOnPress,
  onClickCapture: armOnPress,
  onKeyDownCapture: armOnPress,
} as const;

const pressOfHandle = Symbol("press of a write");

/** A handle on the press a write began under (`WritePress`): it holds the press weakly, so the
 *  context a write keeps through its whole run - a keyed write's, handed from its `onMutate` to
 *  its `onSuccess` - never keeps a finished press, and the page it read, alive. A press that is
 *  not over is never collected: the listeners it puts on the document hold it until it ends. A
 *  press a dialog's close moves to the opener moves the handle with it (`armHeldControl`). */
interface PressHandle {
  [pressOfHandle]: WeakRef<ArmedPress>;
  landing?: { region: WeakRef<HTMLElement>; target: WeakRef<HTMLElement> };
  /** Set only while the shared hand-off synchronously places focus in this region. */
  placingIn?: HTMLElement;
}

const handleOfPress = new WeakMap<ArmedPress, PressHandle>();

export type WritePress = PressHandle | null;

function pressOf(handle: WritePress): ArmedPress | null {
  return handle?.[pressOfHandle].deref() ?? null;
}

/** A replacement surface can reclaim a press's automatic landing in its own region, during
 *  that landing's focus event and afterwards until it loses the focus. */
export function focusOnHeldControlLanding(press: WritePress, surface: Element): boolean {
  const focused = document.activeElement;
  if (focused === null || focused === document.body || !focused.isConnected) return false;
  if (press?.placingIn?.contains(surface) === true) return true;
  const landing = press?.landing;
  return landing?.target.deref() === focused && landing?.region.deref()?.contains(surface) === true;
}

export function pressOfWrite(): WritePress {
  if (armed === null) return null;
  let handle = handleOfPress.get(armed);
  if (handle === undefined) {
    handle = { [pressOfHandle]: new WeakRef(armed) };
    handleOfPress.set(armed, handle);
  }
  return handle;
}

/** Begins a hold on what answers the write `press` began (`pressOfWrite`), or, with no `press`
 *  given, on what answers the press armed now, for a hold that begins as its write does. Begun
 *  while that press is live, it keeps the press live until the function it answers runs, up to
 *  the press's bound (`ACTION_BOUND_MS`), and from its start the press's control's own hold counts
 *  no longer. A hold of a press that has ended, or of none, does nothing: a later press of the
 *  reader's is never kept live by an earlier write's hold. Every hold on what answers a write
 *  begins one: the control held while the write is out and through the commit after its answer
 *  (`useHeldThroughAnswer`), begun in the commit that draws the write, and only of the press its
 *  caller passes where the control was first drawn after its write began; through the re-read
 *  that draws what the write changed (`useReadBound`) and until the update that carries the
 *  write is drawn (`useHoldUntilDrawn`), each begun as the write's answer comes, of the press the
 *  write began under; and through the whole run of a project List action
 *  (`issues-table-actions.ts`'s `perform`). So the row or the form that what answers the write
 *  takes away is still the press's doing (`causedByReader`). A refusal answers a press as a write
 *  does: a project List action refused with no write begins one and ends it at once with the
 *  refusal (`issues-table-actions.ts`'s `moveTo`), so the press's control, which its press leaves
 *  held with nothing to do, keeps it live no longer. Answers what ends the hold; ending it again
 *  does nothing. */
export function holdHandOff(press?: WritePress): () => void {
  const held = press === undefined ? armed : pressOf(press);
  return held === null ? () => undefined : held.hold();
}

/** Counts the bound of `press` (`ACTION_BOUND_MS`) from now, as the action that holds it
 *  (`holdHandOff`) begins another write: the project List's actions say so before each write
 *  they send, of the press the action began under (`issues-table-actions.ts`'s `perform`). So a
 *  press stays live while its action writes - Start next writes one step at a time, each step a
 *  write and its re-read within the bound - and ends `ACTION_BOUND_MS` after the last write its
 *  action began, or after the end of the last write it began that was still out then
 *  (`pressWriteOut`). A press that has ended, or whose bound has passed, is left as it is. */
export function actionWriteBegins(press: WritePress): void {
  pressOf(press)?.wrote();
}

/** Keeps the press `press` stands for (`pressOfWrite`) live while a write it began is out,
 *  however late, with no bound of the press counted meanwhile (`ACTION_BOUND_MS`). Answers what
 *  ends that, called as the write ends: the press's bound counts from then. Of a press that has
 *  ended, or whose bound has passed, or of none, it keeps nothing. The write store begins one for
 *  each write it makes (`pressFollowsWrite`), and a keyed write keeps one on through the read its
 *  surface's `onSuccess` returns (`useKeyedWrite`). */
export function pressWriteOut(press: WritePress): () => void {
  return pressOf(press)?.beginWrite() ?? (() => undefined);
}

/** Whether the press `press` stands for (`pressOfWrite`) is still live: neither ended nor replaced
 *  by a later press of the reader's. */
export function pressLive(press: WritePress): boolean {
  const held = pressOf(press);
  return held !== null && held === armed;
}

function sightOfFocused(element: HTMLElement): Sight {
  const sight: Sight = {
    boxes: clippingBoxes(element),
    element,
    pageScrolls: 0,
    scrolls: null,
    seen: true,
  };
  readSight(sight);
  return sight;
}

/** Tracks a hold primitive's own control, not every control armed at a component root, and then
 *  each control a hand-off of its press lands on in turn (`follow`). */
function watchHeldControl(pressed: Element) {
  let control = pressed;
  let active = false;
  let place: RegionPlace | null = null;
  let readOwner: FocusLossReader | null = null;

  // Returns true while the browser still names a natively disabled control as active.
  const read = () => {
    if (!active) return false;
    if (document.activeElement === control && control.isConnected) {
      if (control.matches(":disabled")) return place !== null;
      const region =
        control.closest<HTMLElement>(PRESS_REGION) ??
        control.closest("main") ??
        control.closest<HTMLElement>(SIDE_LANDMARK);
      place = regionPlaceOf(region, control);
      readOwner = focusLossOwnerOf(control);
      return false;
    }
    const lostPlace = place;
    const owner = readOwner;
    place = null;
    readOwner = null;
    if (lostPlace !== null && (!control.isConnected || control.matches(":disabled"))) {
      if (!(owner?.() ?? false)) handOffHeldControl(control, lostPlace);
    }
    return false;
  };
  // The browser can fire focusout before removal, so read after the commit.
  const onFocusOut = (event: globalThis.FocusEvent) => {
    if (place !== null && event.target === control) queueMicrotask(read);
  };
  return {
    get active() {
      return active;
    },
    start() {
      active = true;
      read();
      document.addEventListener("focusout", onFocusOut, true);
    },
    stop() {
      active = false;
      place = null;
      readOwner = null;
      document.removeEventListener("focusout", onFocusOut, true);
    },
    read,
    follow(landing: Element) {
      control = landing;
      place = null;
      readOwner = null;
      read();
    },
    readSight(watched: Sight) {
      // Keep the last sight of the enabled control while the browser fixes up its focus.
      if (place !== null && watched.element === control && control.matches(":disabled")) read();
      else readSight(watched);
    },
    finish(end: () => void) {
      if (read()) {
        // Native focus fixup can run after the first post-frame task. Allow one more turn.
        return afterComponents(() => {
          read();
          end();
        });
      }
      end();
      return null;
    },
  };
}

/** Only the control placed by a hand-off inherits its press through a redraw. */
function keepThroughRedraw(onSettled: () => void) {
  let target: HTMLElement | null = null;
  let settleRedraw: (() => void) | null = null;
  const stop = () => {
    settleRedraw?.();
    settleRedraw = null;
    target = null;
  };
  return {
    get target() {
      return target;
    },
    keep(landing: HTMLElement) {
      stop();
      target = landing;
    },
    stop,
    read(writeOut: boolean) {
      if (target === null) return;
      // A held replacement can still belong to the unfinished write (e.g. Snoozing…).
      if (writeOut && heldControl(target) !== null) {
        settleRedraw?.();
        settleRedraw = null;
      } else {
        settleRedraw ??= afterComponents(() => {
          stop();
          onSettled();
        });
      }
    },
    focusMoved(to: Element) {
      if (target === null || target === to) return false;
      stop();
      return true;
    },
  };
}

/** Arms a press on `control`, armed at `root` where a component's root armed it, with the `rows`
 *  a selection bar's root names (`armHandOff`), or taking over `keepers` from the press a dialog's
 *  close moves to its opener (`armHeldControl`): starts its timers, its watch, its listeners and
 *  its frame loop, and answers it. */
function armPress(
  control: Element,
  {
    keepers: handedOver,
    root,
    rows,
  }: {
    keepers?: Keepers;
    root?: Element;
    rows?: () => readonly Element[];
  }
): ArmedPress {
  /** Whether `control` was already held (`HELD`) as the press was made: that hold took the press
   *  without a write, so it keeps the press armed no longer than a press on a control held by
   *  nothing. A press moved to a dialog's opener counts the opener's hold as its own. */
  const heldBefore = handedOver === undefined && isHeld(control);
  const madeIn = control.closest(PRESS_REGION) ?? control.closest("main");
  const roots = new Set<Element>();
  const heldAtArm = new Set<Element>();
  let markedList: Element | null = null;
  let namedRows: readonly Element[] = [];
  let markedRows: () => readonly Element[] = () => [];
  const heldInList = new Set<Element>();
  const addRoot = (added: Element, rowsOfBar?: () => readonly Element[]) => {
    if (roots.has(added)) return;
    let covered = false;
    for (const each of roots) covered ||= each.contains(added);
    roots.add(added);
    if (!covered) for (const held of added.querySelectorAll(HELD)) heldAtArm.add(held);
    if (markedList !== null || !added.matches(SELECTION_BAR)) return;
    markedRows = barSelections.get(added) ?? markedRows;
    markedList = markedListAround(added, markedRows());
    namedRows = rowsOfBar?.() ?? [];
    for (const list of [markedList, ...namedRows]) {
      for (const held of list?.querySelectorAll(HELD) ?? []) heldInList.add(held);
    }
  };
  if (root !== undefined) addRoot(root, rows);
  const holds = (pressed: Element) => {
    if (!heldBefore && heldControl(control)?.contains(pressed) === true) return true;
    const held = heldControl(pressed);
    if (held === null) return false;
    if (!heldAtArm.has(held)) {
      for (const each of roots) {
        if (each.contains(held)) return true;
      }
    }
    if (heldInList.has(held)) return false;
    const marked = markedRows();
    return (
      (markedList?.contains(held) === true &&
        rowsAround(held).some((row) => marked.includes(row))) ||
      namedRows.some((row) => row.contains(held) && marked.includes(row))
    );
  };
  let ending: (() => void) | null = null;
  let late = false;
  let answerBegun = false;
  let pastBound = false;
  let tabbing = false;
  let pointed: Element | null = null;
  let frame = 0;
  let over = false;
  let watching = false;
  /** The holds on what answers the press, begun while it is live (`hold`), and the writes it
   *  began (`beginWrite`), that are still on, with those of the press it took them over from. */
  const keepers: Keepers = handedOver ?? {
    answers: new Set(),
    changed: () => undefined,
    writes: new Set(),
    wrote: () => undefined,
  };
  const held = watchHeldControl(control);
  const redraw = keepThroughRedraw(() => {
    if (writeOut()) changed();
    else end();
  });
  /** Reads again whether anything still keeps the press armed. */
  let changed = () => read();
  const watcher = new MutationObserver(() => {
    // A commit can remove or disable the control without a focus event. The observer runs
    // after layout effects, even when a hold on the write rather than the control keeps it live.
    held.read();
    changed();
  });
  /** Whether the press's write is out: a write it began is out, a hold on what answers it is on,
   *  or, up to the write deadline and until such a hold has begun, its control is held by a hold
   *  that began after the arm. */
  const writeOut = () =>
    keepers.writes.size > 0 ||
    keepers.answers.size > 0 ||
    (!late && !answerBegun && !heldBefore && isHeld(control));
  const read = () => {
    if (keepers.answers.size > 0) answerBegun = true;
    const writing = writeOut();
    redraw.read(writing);
    // Keep the watch while the control's hold can keep the press live (`writeOut`), or while
    // the press is watching its own control for a focus loss.
    if (!held.active && (answerBegun || late || heldBefore)) {
      watcher.disconnect();
      watching = false;
    } else if (!watching) {
      watching = true;
      watcher.observe(document.body, {
        attributeFilter: ["aria-disabled", "disabled"],
        childList: true,
        subtree: true,
      });
    }
    if (writing || redraw.target !== null) {
      ending?.();
      ending = null;
      return;
    }
    ending ??= afterComponents(() => {
      ending = held.finish(end);
    });
  };
  const look = () => {
    frame = 0;
    const watched = press.sight;
    if (over || watched === null || !watched.element.isConnected || !rendered(watched.element)) {
      return;
    }
    held.readSight(watched);
    frame = window.requestAnimationFrame(look);
  };
  const noteFocused = (element: Element) => {
    press.note = { element, region: element.closest(PRESS_REGION) };
    if (!(element instanceof HTMLElement) || press.sight?.element === element) return;
    press.sight = sightOfFocused(element);
    if (frame === 0) frame = window.requestAnimationFrame(look);
  };
  const settleTab = (landing: Element | null) => {
    if (!tabbing) return;
    tabbing = false;
    if (landing === null || madeIn?.contains(landing) !== true) end();
  };
  const takeFocusFrom = (from: EventTarget | null) => {
    if (press.takenFrom !== null || !(from instanceof Element)) return;
    if (from !== document.body && from.isConnected) press.takenFrom = from;
  };
  const blankInBar = (pressed: Element): boolean => {
    if (!writeOut() || pastBound) return false;
    for (const each of roots) {
      if (each.matches(SELECTION_BAR) && each.contains(pressed)) {
        const hit = pressed.closest(ROW_CONTROL);
        return hit === null || !each.contains(hit);
      }
    }
    return false;
  };
  const onPointer = ({ target }: PointerEvent) => {
    if (
      !(
        target instanceof Element &&
        (control.contains(target) || holds(target) || blankInBar(target))
      )
    ) {
      end();
    } else if (control.contains(target) || blankInBar(target)) {
      pointed = null;
    } else {
      pointed = target;
      takeFocusFrom(document.activeElement);
    }
  };
  const onKey = (event: KeyboardEvent) => {
    pointed = null;
    if (!isPress(event) || LONE_MODIFIERS[event.key] === true) return;
    const { key, target } = event;
    if (key === "Tab") {
      if (madeIn !== null && writeOut()) tabbing = true;
      else end();
    } else if (!control.contains(target) && !holds(target)) {
      end();
    }
  };
  const onKeyUp = (event: KeyboardEvent) => {
    if (event.key === "Tab") settleTab(document.activeElement);
  };
  const onFocus = (event: globalThis.FocusEvent) => {
    const { relatedTarget, target } = event;
    if (!(target instanceof Element)) return;
    settleTab(target);
    if (armed !== press) return;
    if (redraw.focusMoved(target)) changed();
    noteFocused(target);
    held.read();
    const pressed = pointed;
    pointed = null;
    if (pressed !== null && target.contains(pressed)) return;
    if (
      relatedTarget instanceof Element &&
      relatedTarget.isConnected &&
      !relatedTarget.matches(":disabled") &&
      causedByReader(relatedTarget) &&
      !causedByReader(target) &&
      !holds(target)
    ) {
      press.left = target;
    }
    if (!control.contains(target) && holds(target)) takeFocusFrom(relatedTarget);
    else press.takenFrom = null;
  };
  const end = () => {
    if (over) return;
    over = true;
    redraw.stop();
    changed = () => undefined;
    watcher.disconnect();
    window.clearTimeout(deadline);
    window.clearTimeout(bound);
    ending?.();
    window.cancelAnimationFrame(frame);
    stopReadingPageScroll();
    document.removeEventListener("pointerdown", onPointer, true);
    document.removeEventListener("keydown", onKey, true);
    document.removeEventListener("keyup", onKeyUp, true);
    document.removeEventListener("focusin", onFocus, true);
    held.stop();
    if (armed === press) armed = null;
  };
  /** The control a hand-off of the press's last put the focus on, which it watches (`follow`). */
  let followed: Element | null = null;
  const press: ArmedPress = {
    addRoot,
    blankInBar,
    control,
    end,
    follow: (landing) => {
      if (over) return;
      followed = landing;
      held.follow(landing);
    },
    get followed() {
      return followed;
    },
    hold: () => {
      if (over) return () => undefined;
      const hold = {};
      keepers.answers.add(hold);
      changed();
      return () => {
        if (keepers.answers.delete(hold)) keepers.changed();
      };
    },
    beginWrite: () => {
      if (over || pastBound) return () => undefined;
      const write = {};
      keepers.writes.add(write);
      changed();
      return () => {
        if (!keepers.writes.delete(write)) return;
        keepers.wrote();
        keepers.changed();
      };
    },
    keepers,
    keepRedraw: (target) => {
      if ((late && keepers.writes.size === 0) || pastBound) return;
      redraw.keep(target);
      changed();
    },
    get redraw() {
      return redraw.target;
    },
    holds,
    left: null,
    note: null,
    regionAtArm: madeIn,
    roots,
    sight: null,
    takenFrom: null,
    watchControl: () => {
      if (held.active || pastBound) return;
      held.start();
      changed();
    },
    wrote: () => {
      if (over || pastBound) return;
      window.clearTimeout(bound);
      bound = window.setTimeout(atBound, ACTION_BOUND_MS);
    },
    yieldsTo: null,
  };
  // The press that holds these now: a dialog's close hands them on (`armHeldControl`).
  keepers.changed = () => changed();
  keepers.wrote = press.wrote;
  const deadline = window.setTimeout(() => {
    late = true;
    // A landing the press handed the focus to stays its own while a write it began is out.
    if (keepers.writes.size === 0) redraw.stop();
    changed();
  }, SEND_DEADLINE_MS);
  /** The action bound: whatever is still on counts no longer, and the press ends a frame and a
   *  task later. While a write the press began is out the bound waits, and that write's end
   *  counts it again (`beginWrite`). */
  const atBound = () => {
    if (over) return;
    if (keepers.writes.size > 0) return;
    pastBound = true;
    changed = () => undefined;
    watcher.disconnect();
    ending?.();
    ending = afterComponents(end);
  };
  let bound = window.setTimeout(atBound, ACTION_BOUND_MS);
  const stopReadingPageScroll = watchPageScroll((scroller) => {
    const watched = press.sight;
    if (
      over ||
      watched === null ||
      (scroller !== null && !watched.boxes.includes(scroller)) ||
      !watched.element.isConnected ||
      !rendered(watched.element) ||
      watched.element.matches(":disabled")
    ) {
      return;
    }
    // This boundary only reads sight. The held-control watch may move focus, so it remains on
    // its normal frame/commit path rather than re-entering a keeper's scroll here.
    readSight(watched);
  });
  document.addEventListener("pointerdown", onPointer, true);
  document.addEventListener("keydown", onKey, true);
  document.addEventListener("keyup", onKeyUp, true);
  document.addEventListener("focusin", onFocus, true);
  const focused = document.activeElement;
  if (focused !== null && focused !== document.body) noteFocused(focused);
  read();
  return press;
}

function pressRegionOf(element: Element): Element | null {
  const note = armed?.note ?? null;
  if (!element.isConnected && note?.element === element) return note.region;
  return element.closest(PRESS_REGION);
}

function pressPlaces(element: Element): Element[] {
  const places: Element[] = [element, ...rowsAround(element)];
  const region = pressRegionOf(element);
  if (region !== null) places.push(region);
  return places;
}

/** Whether `press` was made inside `place`: `place` is the press's control or holds it, or holds
 *  a root the press was armed at (`ArmedPress`'s `roots`). */
function madeInPlace(press: ArmedPress, place: Element): boolean {
  if (place.contains(press.control)) return true;
  for (const root of press.roots) {
    if (place.contains(root)) return true;
  }
  return false;
}

/** Whether `element` is where `press` put the focus: the control a hand-off of that press put the
 *  focus on (`redraw`, `followed`), or an element one of whose places (`pressPlaces`) - the
 *  element, any row it was in, or the dialog, panel or selection bar it was lost from - holds the
 *  press (`madeInPlace`). */
function ownsElement(press: ArmedPress, element: Element): boolean {
  return (
    press.redraw === element ||
    press.followed === element ||
    pressPlaces(element).some((place) => madeInPlace(press, place))
  );
}

/** Whether the reader has left `press`: the focus moved away from where it put it, to an element
 *  still outside its places (`ArmedPress`'s `left`). */
function leftPress(press: ArmedPress): boolean {
  return press.left !== null && !ownsElement(press, press.left);
}

/**
 * Whether the reader caused the loss of `element`'s focus: the armed press (`armHandOff`) is
 * still live, the reader has not left it (`leftPress`), and `element` is where it put the focus
 * (`ownsElement`) - a hand-off's landing, or an element in a place that holds the press, as a pick
 * in a list portalled out of the selection bar is a press in the bar. A loss the reader caused
 * keeps the hand-off that pulls the focus to the control now at the lost one's place; one they did
 * not - a live update taking a row away, a refetch emptying a bar - and every loss with nothing
 * armed leaves the focus on the body, and scrolls nothing. A component hand-off that can move the
 * focus to another row reads this one rule unless it answers its own press without it, as these
 * do, for example: the Agents page's follow of a row the reader's own pin moved (`AgentsPage`'s
 * `focusAfterPin`), which runs only in the commit after that pin, from its own record of it, and
 * hands a focused control of the moved row the reader cannot see whole to the row now at that
 * row's place (`controlsLikeRow`); and the issue page's Unpin (`IssuePins`), which hands the
 * focus to the next pin's link, else the one before, else the section's heading, in the press
 * itself, before its row goes. The pending-writes indicator
 * (`features/writes/PendingWritesIndicator.tsx`'s `usePanelFocusReturn`) reads this rule: a loss
 * the reader's press caused moves the focus, with no scroll, to the first button of the lost
 * control's row the reader can see now (`inSightNow`), else the panel's first such button, else
 * the element the focus came from where they can see it, else the page's main region (`app.tsx`'s
 * `main-content`), and moves nothing once they had scrolled the lost control out of their sight
 * (`outOfSight`). A loss they did not cause, such as a late write that lands or is refused while
 * its Stop trying holds the focus, moves nothing. A hand-off to the lost control's own row, as
 * AskCard's is, is no move to another row.
 */
export function causedByReader(element: Element): boolean {
  const press = armed;
  return press !== null && !leftPress(press) && ownsElement(press, element);
}

/** Whether the armed press (`armHandOff`) is live, the reader has not left it (`leftPress`), and
 *  it was made inside `place` (`madeInPlace`). It reads `place` alone, never the places around
 *  it: where no focused element says where a press was - WebKit leaves the focus on the body after
 *  a click on a button - a component asks it of its own element, as the Inbox's anchor does of the
 *  page's control row (`ViewportAnchor`'s `pressedRow`). */
export function pressMadeIn(place: Element): boolean {
  const press = armed;
  return press !== null && !leftPress(press) && madeInPlace(press, place);
}

export function pressArmed(): boolean {
  return armed !== null;
}

export function repeatTookFocusFrom(place: Element): boolean {
  const from = armed?.takenFrom ?? null;
  return from !== null && place.contains(from);
}

export function pressIsArmedOwn(target: EventTarget | null): boolean {
  return (
    armed !== null &&
    target instanceof Element &&
    (armed.control.contains(target) || armed.holds(target))
  );
}

export function pressOnRowMark(): boolean {
  return armed?.control.isConnected === true && isRowMark(armed.control);
}

export function yieldMarkPressTo(landingOwed: () => boolean): void {
  if (armed !== null && pressOnRowMark()) armed.yieldsTo = landingOwed;
}

interface Spot {
  readonly next: Node | null;
  readonly node: Node;
  readonly parent: Node;
  readonly previous: Node | null;
}

function spotsOf(element: Element, within: Element): Spot[] {
  const spots: Spot[] = [];
  let node: Node = element;
  for (let parent = node.parentNode; parent !== null && node !== within; parent = node.parentNode) {
    spots.push({ next: node.nextSibling, node, parent, previous: node.previousSibling });
    node = parent;
  }
  return spots;
}

function rowsIn(spots: readonly Spot[]): Element[] {
  const rows: Element[] = [];
  for (const { node } of spots) {
    if (node instanceof Element && node.matches(ROW_SELECTOR)) rows.push(node);
  }
  return rows;
}

function goneFrom(spot: Spot, within: Element): boolean {
  return !spot.node.isConnected && spot.parent.isConnected && within.contains(spot.parent);
}

const ROW_CONTROL = [
  ...["a[href]", SUMMARY, ...FORM_FIELDS].map((tag) => `${tag}${IN_TAB_ORDER}`),
  TAB_STOP,
].join(", ");

function rowControls(row: Element): Element[] {
  const inside = [...row.querySelectorAll(ROW_CONTROL)];
  return row.matches(ROW_CONTROL) ? [row, ...inside] : inside;
}

function placeOfRemoval(controls: readonly Element[], spot: Spot): number {
  const next = spot.next?.isConnected ? spot.next : null;
  const through = spot.previous?.isConnected ? spot.previous : spot.parent;
  let index = 0;
  for (const control of controls) {
    const before =
      next === null
        ? through.contains(control) ||
          control.compareDocumentPosition(through) & Node.DOCUMENT_POSITION_FOLLOWING
        : control.compareDocumentPosition(next) & Node.DOCUMENT_POSITION_FOLLOWING;
    if (!before) break;
    index += 1;
  }
  return index;
}

export function controlsLikeRow(row: Element, control: Element, from: Element): HTMLElement[] {
  const controls = focusableIn(row).filter(rendered);
  const first = controls[0];
  if (first === undefined) return [];
  const same = rowControls(row)[rowControls(from).indexOf(control)];
  const alike =
    same instanceof HTMLElement &&
    same !== first &&
    controls.includes(same) &&
    same.tagName === control.tagName &&
    same.getAttribute("role") === control.getAttribute("role");
  return alike ? [same, first] : [first];
}

export function focusNoScroll(target: HTMLElement): boolean {
  target.focus({ preventScroll: true });
  return document.activeElement === target;
}

/** `region`, made a stop of its own: given `tabindex="-1"` where it carries no `tabindex`, so a
 *  script can focus it while the keyboard's Tab passes it by. A hand-off that ends on a region
 *  rather than a control returns it so, for `useFocusHandOff` to focus (`ThreadCard`'s card). */
export function ownStopOf(region: HTMLElement): HTMLElement {
  if (!region.hasAttribute("tabindex")) region.tabIndex = -1;
  return region;
}

/** Focuses `region` at its own stop (`ownStopOf`) without a scroll. A component's hand-off ends
 *  there where no control in sight takes the focus (`useFocusPlace`, `walkBackInRegion`), and so
 *  does the selection bar's hand-off in a list (`focusListStop`). */
export function focusOwnStop(region: HTMLElement): void {
  focusNoScroll(ownStopOf(region));
}

function walkBack(
  controls: readonly HTMLElement[],
  index: number,
  atPlace: (control: Element) => boolean
): HTMLElement[] {
  return placesFrom(controls, index, atPlace).filter((control) => !takesText(control));
}

export function inSightNow(element: Element, clips: Map<Element, boolean>): boolean {
  return inSight(element, clippingBoxes(element, clips));
}

export function inSightWhole(element: Element, clips: Map<Element, boolean>): boolean {
  return liesWithin(boxOf(element), sightOf(clippingBoxes(element, clips)));
}

/** The place among `controls`, the controls the focus can reach in `within` now, that `lost`
 *  left: a component's control in its container, or in the region its container is in
 *  (`useFocusPlace`, `walkBackInRegion`). It is where the control still stands, for one hidden
 *  or disabled rather than taken away (`countBefore`), else off the spot it went from, the
 *  nearest of its spots whose node has gone from a parent still in `within` (`goneFrom`,
 *  `placeOfRemoval`), else the place counted while the control stood there. That count includes
 *  every control before it that went or was hidden with it since: a link taken away with the
 *  button after it, in the one parent a press takes away. */
function placeLeft(
  lost: { readonly element: Element; readonly index: number; readonly spots: readonly Spot[] },
  within: Element,
  controls: readonly Element[]
): number {
  if (lost.element.isConnected) return countBefore(controls, lost.element);
  const spot = lost.spots.find((each) => goneFrom(each, within));
  return spot === undefined ? lost.index : placeOfRemoval(controls, spot);
}
