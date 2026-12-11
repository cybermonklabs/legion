import type { SurfaceLooks } from "@legion/design/components/surface";
import { focusBorder, forcedColorsPressedOutline } from "@legion/design/theme/classes";
import { focusVisibleRing } from "@legion/design/theme/shell-classes";
import {
  pageComposer,
  pageComposerControl,
  pageFailedText,
  pageField,
  pageHairBg,
  pageHairBorder,
  pageInkBorder,
  pageLabelChip,
  pageMarkBg,
  pagePaneBg,
  pagePaperBg,
  pageRowAct,
  pageRowHoverBg,
  pageStatusDoneText,
} from "../../theme/classes";
import {
  pageInkFill,
  pageInkText,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
} from "../../theme/shell-classes";

/** Each look of `RefusableButton` inside `NoTooltips`, in the new issue page's colours, on the
 *  same shape as its own looks: the primary is filled with the page's ink, and refused is the
 *  page's own refused send, muted words on the hairline grey; each secondary is the page's header
 *  control, its rule and muted words on the paper, with quiet words while refused. The decision
 *  card's own buttons draw these looks too (`DecisionCard.tsx`'s `TONES`).
 *  MentionComposer supplies the page's send look directly through `pageSend`. */
export const PAGE_LOOKS = {
  primary: `rounded-lg px-3 py-2 text-sm font-semibold ${pageInkFill} refused:cursor-not-allowed refused:bg-page-hair refused:text-page-muted`,
  secondary: `min-h-11 rounded-lg border px-3 py-2 text-sm font-medium ${pageLineBorder} ${pagePaperBg} ${pageMutedText} refused:text-page-quiet`,
  "secondary-compact": `min-h-11 shrink-0 rounded-lg border px-3 py-1 text-xs font-medium whitespace-nowrap sm:min-h-7 sm:px-2 ${pageLineBorder} ${pagePaperBg} ${pageMutedText} refused:text-page-quiet`,
};

/**
 * Each colour the picker draws inside `NoTooltips`, the new issue page's, by the role `main`'s
 * colour has: the trigger is the page's header control (its rule and muted words on the
 * paper); the popover is the page's menu (the prototype's `#menu`: the hairline rule on the
 * paper), whose rows are its items, in the ink with the mark grey under the pointer and on the
 * active row; an empty list is quiet words, a refusal the failed red, and Clear the page's pane
 * with muted words. A detail is muted words too, not quiet ones: it is drawn on its row's mark
 * grey under the pointer and on the active row, where the quiet grey reads 4.11:1 in the light
 * scheme, under the 4.5:1 its words need. The search box keeps `main`'s focus rule, the one
 * focus indicator of the application.
 *
 * They stand in this table, not beside `main`'s classes, because `theme/text-on-background.test.ts`
 * pairs each text class with the nearest enclosing ground of the same file across both branches
 * of a ternary: a page colour written beside `main`'s would pair `main`'s words with the page's
 * paper and the page's words with `main`'s card. Each pair here is one `theme/classes.ts`
 * registers for the page, which `shared-controls.tooltips.test.tsx` holds, reading this table
 * with the picker's markup.
 */
const ON_PAGE = {
  checkbox: pageHairBorder,
  clear: `${pagePaneBg} ${pageMutedText}`,
  detail: pageMutedText,
  empty: pageQuietText,
  failure: `${pageLineBorder} ${pageFailedText}`,
  panel: `${pageHairBorder} ${pagePaperBg}`,
  search: `${pageHairBorder} ${pagePaperBg} ${pageInkText} placeholder:text-page-quiet ${focusBorder}`,
  trigger: `min-h-11 rounded-lg border px-3 py-2 text-sm font-semibold ${pageLineBorder} ${pagePaperBg} ${pageMutedText}`,
  rowBorder: pageLineBorder,
  rowText: pageInkText,
  rowHover: pageRowHoverBg,
  rowActive: pageMarkBg,
};
/**
 * Each colour the split button draws inside `NoTooltips`, the new issue page's, by the role its
 * colour has on today's pages: live, the control is filled with the page's ink, as the page's one
 * filled control is, with a rule of the paper between its halves; while the action cannot be
 * pressed the control is the page's header control, its rule on the paper, the action in the
 * quiet grey and the chevron in the muted grey, the mark grey under the pointer. The menu is the
 * page's menu: its items in the ink, the mark grey under the pointer, a refused one in the quiet
 * grey, and each key in the muted grey on the pane.
 */
const SPLIT_BUTTON_ON_PAGE = {
  frame: `${pageLineBorder} ${pagePaperBg}`,
  item: `${pageInkText} not-refused:hover:bg-page-mark focus-visible:bg-page-mark refused:cursor-default refused:text-page-quiet`,
  key: `${pagePaneBg} ${pageMutedText}`,
  live: pageInkFill,
  liveFrame: pageInkBorder,
  menu: `${pageHairBorder} ${pagePaperBg}`,
  menuRule: "bg-page-line",
  refusedAction: "refused:cursor-not-allowed refused:text-page-quiet",
  refusedLive: `${pageMutedText} hover:bg-page-mark`,
  rule: "bg-page-paper/35",
  ruleRefused: "bg-page-line",
} as const;

/** Every string the shared controls draw on the issue page, from its own recipes. */
export const PAGE_SURFACE_LOOKS: SurfaceLooks = {
  chip: {
    /** `Chip`'s own colours inside `NoTooltips`, the page's: at rest its hairline, its paper and
     *  its muted words, the words in its failed red where the chip warns; selected, filled with
     *  its ink, or with the page's colour for an ask urgency, the colours `inbox/AskCard.tsx`'s
     *  `PAGE_URGENCY_ACCENT` gives an ask: blocking the failed red, high the waiting orange (in
     *  its darker `page-waiting-text`, which the page's paper words are registered on), med the
     *  questions' blue and low the hairline grey, each under words `theme/classes.ts` registers
     *  on it. No hover colour: `controlHoverBorder`'s sky is none of the page's. */
    colours: {
      resting: `${pageHairBorder} ${pagePaperBg} ${pageMutedText}`,
      warning: `${pageHairBorder} ${pagePaperBg} ${pageFailedText}`,
      neutral: `${pageInkFill} ${pageInkBorder}`,
      blocking: "border-page-failed bg-page-failed text-page-paper",
      high: "border-page-waiting-text bg-page-waiting-text text-page-paper",
      low: `${pageHairBorder} ${pageHairBg} ${pageMutedText}`,
      med: "border-page-question bg-page-question text-page-paper",
    },
    /** The page's pill (the prototype's chip): its shape, type, focus ring and forced-colours
     *  mark. Its colours are the page's colours of the chip's look, as `Chip`'s own shape takes
     *  them inside `NoTooltips`. */
    pillShape: `max-w-full rounded-full border px-3 py-0.5 text-sm leading-5 font-semibold ${focusVisibleRing} ${forcedColorsPressedOutline}`,
    composer: {
      shape: pageComposer.chip,
      control: pageComposerControl,
      on: pageComposer.chipOn,
      off: pageComposer.chipOff,
    },
  },
  copyButton: {
    look: `${pageMutedText} ${pageRowAct}`,
    copied: pageStatusDoneText,
    failed: pageFailedText,
  },
  multiSelect: ON_PAGE,
  pill: {
    /** Each tone in the new issue page's colours, for a pill drawn inside `NoTooltips`, where
     *  every colour a shared control draws is one of that page's: a label and a status as the
     *  page draws a label (the prototype's `.lchip`), and a selected label, the held claim's
     *  tone, in the ink on the page's mark grey, one step stronger as `main`'s selected label
     *  is. */
    tones: {
      label: pageLabelChip,
      "selected-label": `${pageMarkBg} ${pageInkText}`,
      status: pageLabelChip,
    },
    statusDot: "bg-page-quiet",
  },
  refusableButton: PAGE_LOOKS,
  searchBox: { field: pageField },
  splitButton: SPLIT_BUTTON_ON_PAGE,
};
