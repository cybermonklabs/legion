/**
 * Class strings of the shell every page draws first - the rail, the status corner, the page's
 * frame - and of the texts, borders, buttons, fields and callouts they share, with every string
 * one of them is built from. Every other class string of the theme, and every OKLCH pair with its
 * contrast check (`CONTRAST_CHECKS`), is in `classes.ts`: that module builds its pairs and
 * registers its checks as it loads, so any chunk that imports it carries all of them, and a
 * module that imports only this one carries none. A string here is still a static literal for
 * Tailwind's scanner, under the rules `classes.ts` states, and its pair and check are in that
 * module under the role's name. A string the shell comes to draw can move here; every importer
 * reads the module that holds its names.
 */

// Tailwind scans literal classes. Keep their spacing steps tied to the width calculation.
export const SHELL_MAIN_INSET_STEPS = 6;
export const SHELL_RAIL_INSET_STEPS = 20;
type InsetClass<Prefix extends string, Steps extends number> = `${Prefix}${Steps}`;
export const shellMainInset: InsetClass<"p-", typeof SHELL_MAIN_INSET_STEPS> = "p-6";
export const shellLeftRailInset: InsetClass<"xl:pl-", typeof SHELL_RAIL_INSET_STEPS> = "xl:pl-20";
export const shellRightRailInset: InsetClass<"xl:pr-", typeof SHELL_RAIL_INSET_STEPS> = "xl:pr-20";
/** Decorative highlight for an agent pane that can receive a dragged row: the focus accent's
 *  rule and ring, and a wash of `rail-badge`'s `sky-500`, which is fixed in both schemes, as
 *  `brushBand` washes `quote-accent`'s. */
export const workspaceDropTarget = {
  border: "border-focus",
  ring: "ring-focus",
  resting: "bg-rail-badge/5",
  over: "bg-rail-badge/20",
};
/** A small circular status dot inline next to an agent's name (the agent state mark's filled
 * dot for a running session) — unlike the `STATUS_CONNECTED_BG`/`STATUS_OFFLINE_BG` pill
 * palettes of `classes.ts`, it has no label text of its own, so it uses a bolder, more saturated
 * fill to stay legible at that size. Purely decorative — no contrast check applies. */
export const liveDotBg = "bg-dot-success";
/** The agent state mark's rings (`features/refs/SessionName.tsx`), beside `liveDotBg`'s filled dot
 * for a running session: a session that has missed its heartbeats without ending is a solid
 * amber ring, one the registry no longer lists a hollow slate ring, and one whose state is
 * unknown (no successful registry read yet, or the latest failed) a dashed neutral ring. Filled,
 * amber, hollow and dashed are the distinction that does not rest on colour alone.
 * Decorative — the mark's own `aria-label` names the state, so no contrast check applies. */
export const stalledDotBorder = "border-dot-warning";
export const offlineDotBorder = "border-ink-disabled";
export const unknownDotBorder = "border-dot-unknown";
export const pageInkText = "text-page-ink";
export const pageMutedText = "text-page-muted";
export const pageQuietText = "text-page-quiet";
export const pageLineBorder = "border-page-line";
/** The header's one filled control, Approve, filled with the page's ink as the composer's Send
 *  is (the prototype's own palette: the issue page draws no application blue). */
export const pageInkFill = "bg-page-ink text-page-paper";
/** The children's progress as a row of segments, one per child (the prototype's `.segs`): done
 *  in the passed green, in progress in the in-progress blue, the rest in the hairline grey. The
 *  two counts beside it say the same in words, so the bar is decoration. */
export const pageSegmentDoneBg = "bg-page-passed";
