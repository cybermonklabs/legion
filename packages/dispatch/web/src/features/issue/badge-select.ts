import type { SyntheticEvent } from "react";

import { hasFocusVisibleRing } from "../../theme/classes";

/** The frame `main` gives a badge-select wrapper, which every surface #3729 draws keeps: the
 *  44 px tap target, 32 px from `md`. This part's design governs the Inbox's card, both issue
 *  headers and the sidebar, and not the project Board's cards or the project List's rows, so
 *  its own control height is a look of its own below (`badgeSelectDesignWrapper`) and never
 *  the shared default (the merge's rule 2: a look goes on a shared component as a prop, never
 *  as the component's own). */
const badgeSelectFrame = "relative inline-flex min-h-11 shrink-0 items-center rounded-sm";

/** The "tinted badge with a control over it" wrappers (the priority on a Board card and in a
 *  List row): the wrapper is the tap target and draws the keyboard focus ring. Under it is the
 *  shared list's single pick whose trigger shows the badge (`badgeSelectTrigger`). */
export const badgeSelectWrapper = `${badgeSelectFrame} md:min-h-8 has-focus-visible:ring-2 ${hasFocusVisibleRing}`;

/** The same wrapper in this part's own look, on the surfaces its design draws (the ask card's
 *  "Asked of" line and its Snooze): the design language's one control height (Part 3, 15.1),
 *  28 px from 768 px up and 36 px below it, with `ds-control`'s 44 px press square under a
 *  finger (`badgeSelectDesignTrigger`), and the keyboard focus ring. */
export const badgeSelectDesignWrapper = `relative inline-flex h-7 shrink-0 items-center rounded-sm max-md:h-9 has-focus-visible:ring-2 ${hasFocusVisibleRing}`;
/** The same wrapper in the new issue page's header properties line, where the controls are the
 *  line's own height, as the pictures draw them: 24 px, the least a touch target may be (WCAG
 *  2.5.8), because the header at 390 px is held to eight lines and 250 px, nine and 280 px while
 *  an approval request waits on the reader, which leaves no room for more. It is 24 px at every
 *  width, from `md` too, since a 24 px target holds at every width and not only on a phone. It
 *  holds a value - a person, a priority - so it narrows to its line rather than keep its width,
 *  and the value inside breaks anywhere (`min-w-0 max-w-full`). */
export const badgeSelectHeaderWrapper = `relative inline-flex h-7 min-w-0 max-w-full items-center rounded-sm max-md:h-9 has-focus-visible:ring-2 ${hasFocusVisibleRing}`;
/** The visible badge; the caller appends its tone's `bg` and `text`. */
export const badgeSelectBadge =
  "inline-flex items-center rounded-sm px-2 py-0.5 text-xs font-semibold";
/** `badgeSelectBadge` for a value that can be longer than its row - today's Repository list in
 *  its row of the issue header's Details: a block of one line, as wide as its text up to its
 *  row's width, that ends what does not fit in an ellipsis. A flex box's own text takes no
 *  ellipsis (`TruncatedText`), so this badge is a block, and the caller passes its whole text as
 *  its `title`. Its 20 px is one 20 px line with no padding above or below it, which draws the
 *  box and the words where `badgeSelectBadge`'s 2 px above and below its 16 px line draw them:
 *  2 px is no step of the spacing scale (the design's Part 3, 15.1). */
export const badgeSelectTruncatedBadge =
  "inline-block max-w-full truncate rounded-sm px-2 align-middle text-xs leading-5 font-semibold";
/** Inside `NoTooltips` (the new issue page) every value a shared control draws wraps: it keeps
 *  `max-w-full` and breaks anywhere, and nothing around it keeps its width, so a long login with
 *  no space stays inside Details' row rather than running past it. These are
 *  `badgeSelectWrapper` in that shape, with `min-w-0 max-w-full` in place of `shrink-0`, and
 *  `badgeSelectBadge` with `max-w-full [overflow-wrap:anywhere]`. The list's trigger over the
 *  badge stays usable however many lines the badge takes: it stretches to the wrapper's height
 *  and narrows with it (`badgeSelectPageTrigger`), so it covers every line of a badge that
 *  wraps. The wrapper and the trigger also hold today's Repository list in its row of the issue
 *  header's Details (`RepoControl.tsx`, `RepositoryList`), which narrows to the row the same way;
 *  there the badge ends a long name in an ellipsis (`badgeSelectTruncatedBadge`), with the whole
 *  name as its title, rather than wrap, since a `title` can give back what it cut. */
const badgeSelectPageFrame =
  "relative inline-flex min-h-7 min-w-0 max-w-full items-center rounded-sm max-md:min-h-9";
export const badgeSelectPageWrapper = `${badgeSelectPageFrame} has-focus-visible:ring-2 ${hasFocusVisibleRing}`;
export const badgeSelectPageBadge = `${badgeSelectBadge} max-w-full [overflow-wrap:anywhere]`;
/** The trigger of a list laid over the badge, filling its wrapper's tap target and leaving the
 *  focus ring to the wrapper. */
const badgeSelectTriggerFrame =
  "flex cursor-pointer items-center self-stretch rounded-sm outline-none disabled:cursor-not-allowed";
/** The trigger of a list laid over the badge in `badgeSelectWrapper` (the priority on a Board
 *  card and in a List row): it shows the badge. Below 1280 px every button is at least 44 px
 *  tall (`styles.css`), and from `md` the wrapper is 32 px: there the trigger overhangs it by
 *  6 px above and below rather than make its line 12 px taller, so the line is the height it
 *  was when a native select lay over the badge, and the trigger is still the 44 px target that
 *  select was. This is `main`'s trigger, which the surfaces #3729 draws keep. */
export const badgeSelectTrigger = `${badgeSelectTriggerFrame} md:max-xl:-my-1.5`;
/** The same trigger in this part's own look, on the surfaces its design draws: the trigger is
 *  the button itself, so `ds-control` is on it, and below 1280 px with a finger the 44 px floor
 *  every button takes gives way to the design language's one control height, 28 px from `md`
 *  and 36 px below it, which it takes from the wrapper it stretches to; the 44 px press square
 *  is its `::after`, which takes no room in the line (`styles.css`, and the audit of every
 *  control's height). It drew 44 px tall before, overhanging its own line by 8 px. */
export const badgeSelectDesignTrigger = `ds-control ${badgeSelectTriggerFrame}`;
/** The same trigger in `badgeSelectPageWrapper` and in `badgeSelectHeaderWrapper`, each of
 *  which this part's design draws (the new issue page's header line, its sidebar's rows, the
 *  Repository row of the issue header's Details): it narrows with its wrapper, so the badge
 *  inside it wraps within the line. */
export const badgeSelectPageTrigger = `${badgeSelectDesignTrigger} min-w-0 max-w-full`;

/** The handlers a badge-select wrapper spreads. A press on the trigger, or in the list it opens
 *  (portalled, but a React child of the wrapper), is kept out of the row, card or header under
 *  it. Where the list reads its options only once the reader reaches for it (the assignee, the
 *  repository, an ask card's hand-on), the pointer over the wrapper, a touch on it or the focus
 *  in it calls `want`, which starts that read; the priority's options are fixed, and it passes
 *  none. Nothing here makes the wrapper interactive, so it needs no role of its own; and every
 *  open panel reads a press in the capture phase (`AnchoredPanel`), so stopping it here hides it
 *  from none of them. */
export function badgeReachHandlers(want?: () => void) {
  return {
    onFocus: want,
    onMouseDown: (event: SyntheticEvent) => event.stopPropagation(),
    onPointerDown: (event: SyntheticEvent) => event.stopPropagation(),
    onPointerEnter: want,
    onTouchStart: (event: SyntheticEvent) => {
      event.stopPropagation();
      want?.();
    },
  };
}
