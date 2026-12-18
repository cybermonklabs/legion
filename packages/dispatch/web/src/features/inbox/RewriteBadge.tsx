import { type ReactNode, type Ref, useId } from "react";

import type { TextRewrite } from "../../api/types";
import { StripMeasure } from "../../components/strip-text";
import { useTooltips, withoutEllipsis } from "../../components/tooltips";
import {
  badgeBlockingHoverBg,
  badgeLow,
  badgePrimary,
  badgePrimaryEdge,
  badgePrimaryHoverBg,
  badgePrimaryOutline,
  groupFocusVisibleRing,
  pageFailedText,
  pageHairBorder,
  pageLabelChip,
  pagePaperBg,
} from "../../theme/classes";
import { badgeBlocking, borderTransparent } from "../../theme/shell-classes";

/** Every state is the same box: a 1 px border, clear unless the state draws it (Original). */
const PILL =
  "inline-flex shrink-0 items-center rounded-full border px-2 py-px text-xs leading-4 font-medium whitespace-nowrap";
/** A pressable state's button is the pill's hit area: below 1280 px every button is a 44 px tap
 *  target (`styles.css`), and the pill inside keeps its own size; the focus ring is the pill's. */
const HIT = "group inline-flex shrink-0 items-center justify-center outline-none";
const REWRITING = "Rewriting…";
const FAILED = "Rewrite failed";
const REWRITTEN = "Rewritten";
const ORIGINAL = "Original";
/** How a press of Rewrite failed is told: it tries again, or, for a run of the person's own
 *  instructions, opens them again to change. */
const TRY_AGAIN = "Try again (r)";
const CHANGE_INSTRUCTIONS = "Change the instructions (Shift+R)";

/**
 * Each colour the badge draws inside `NoTooltips`, the new issue page's, by the role its colour
 * has on today's pages: Rewriting… is the page's label chip, the muted words on the pane;
 * Rewritten the questions' blue on its tint, its edge the blue under the pointer; Original the
 * same blue as an outline on the paper, the tint under the pointer; and Rewrite failed the
 * failed red on the paper inside the hairline, its edge the red under the pointer. The box keeps
 * its 1 px border in every state, drawn in a colour of the page's where today's is clear.
 */
const ON_PAGE = {
  failed: `${pageHairBorder} ${pagePaperBg} ${pageFailedText} hover:border-page-failed`,
  original: "border-page-question bg-page-paper text-page-question hover:bg-page-question-tint",
  rewriting: pageLabelChip,
  rewritten:
    "border-page-question-tint bg-page-question-tint text-page-question hover:border-page-question",
} as const;

/**
 * The one mark a rewrite leaves on an ask's card, on the card's first line after who asked and
 * when (`AskHeader`'s `badge`): **Rewriting…** while a person's Rewrite runs, **Rewritten** once
 * a rewrite is in place, and **Rewrite failed** when Dispatch did not apply one. Rewritten shows
 * the original wording in place and reads **Original** until it is pressed again (`toggleKey`,
 * where the surface has one); Rewrite failed tries again (`onRetry`, and `r`), or, where the run
 * followed the person's instructions (`changesInstructions`), opens them again to change, and why
 * it failed is its tooltip alone. A rewrite in place that kept what its instructions asked to
 * change carries the rules that kept it (`reason`), which its tooltip says first, as Rewrite
 * failed's says why it failed. `onRetry` is absent where nothing can be rewritten again from the
 * page. A state this release does not know draws nothing.
 *
 * Inside `NoTooltips` the badge draws no `title`: what its tooltip says - why a rewrite failed and
 * that a press tries again, or what a press shows - is its description, read after its name, as a
 * refused `RefusableButton` says its reason, so the words on the badge stay the state alone.
 * Rewriting… is named by its words, and every colour is the page's (`ON_PAGE`).
 */
export function RewriteBadge({
  changesInstructions = false,
  onRetry,
  onToggle,
  rewrite,
  running = false,
  showingOriginal,
  toggleKey,
}: {
  /** The failed run followed the person's instructions, which a press opens again. */
  changesInstructions?: boolean;
  onRetry?: () => void;
  onToggle: () => void;
  rewrite: Pick<TextRewrite, "reason" | "state"> | undefined;
  /** The reader's own rewrite is out, before the read says so. */
  running?: boolean;
  showingOriginal: boolean;
  /** The key that shows or hides the original on this surface, which the tooltip names. */
  toggleKey?: string;
}): ReactNode {
  const tooltips = useTooltips();
  const descriptionId = useId();
  // What the tooltip says: on a `title` where tooltips are drawn, else the badge's description.
  const told = (words: string) =>
    tooltips
      ? { description: null, props: { title: words } }
      : {
          description: (
            <span className="sr-only" id={descriptionId}>
              {words}
            </span>
          ),
          props: { "aria-describedby": descriptionId },
        };
  if (running || rewrite?.state === "rewriting") {
    return (
      <span
        aria-label={tooltips ? undefined : withoutEllipsis(REWRITING)}
        className={`${PILL} animate-pulse ${tooltips ? `${borderTransparent} ${badgeLow.bg} ${badgeLow.text}` : ON_PAGE.rewriting}`}
        data-ask-rewrite="rewriting"
        role="status"
      >
        {REWRITING}
      </span>
    );
  }
  if (rewrite?.state === "failed") {
    const reason = rewrite.reason ?? "Dispatch did not apply the rewrite.";
    const tip = told(
      onRetry === undefined
        ? reason
        : `${reason} ${changesInstructions ? CHANGE_INSTRUCTIONS : TRY_AGAIN}`
    );
    return (
      <>
        <button
          {...tip.props}
          className={HIT}
          data-ask-rewrite="failed"
          onClick={onRetry}
          type="button"
        >
          <span
            className={`${PILL} ${groupFocusVisibleRing} ${tooltips ? `${borderTransparent} ${badgeBlocking.bg} ${badgeBlocking.text} ${badgeBlockingHoverBg}` : ON_PAGE.failed}`}
          >
            {FAILED}
          </span>
        </button>
        {tip.description}
      </>
    );
  }
  if (rewrite?.state !== "rewritten") return null;
  const hint = toggleKey === undefined ? "" : ` (${toggleKey})`;
  const tone = tooltips
    ? showingOriginal
      ? badgePrimaryOutline
      : `${badgePrimaryEdge} ${badgePrimary.bg} ${badgePrimary.text} ${badgePrimaryHoverBg}`
    : showingOriginal
      ? ON_PAGE.original
      : ON_PAGE.rewritten;
  // The rules that kept what the instructions asked to change, where any did, come first.
  const reason = rewrite.reason;
  const kept = reason === undefined ? "" : `${reason} `;
  const tip = told(
    `${kept}${showingOriginal ? `Show the rewrite${hint}` : `Show the original wording${hint}`}`
  );
  return (
    <>
      <button
        {...tip.props}
        aria-pressed={showingOriginal}
        className={HIT}
        data-ask-rewrite={showingOriginal ? "original" : "rewritten"}
        onClick={onToggle}
        type="button"
      >
        <span className={`${PILL} ${groupFocusVisibleRing} ${tone}`}>
          {showingOriginal ? ORIGINAL : REWRITTEN}
        </span>
      </button>
      {tip.description}
    </>
  );
}

/**
 * Every state of the badge at once, as the box each draws, for a line that holds one layout
 * whichever state comes, or none (`AskHeader`'s card line): Rewriting…'s pill, and Rewrite
 * failed's, Rewritten's and Original's pills each in its button, which the touch floor sizes as
 * it sizes the badge's own (`styles.css`). Each stands in the host's wrapper of the badge
 * (`box`), and all of them in one grid cell, so the grid is as wide as the widest state with its
 * wrapper's margins. A state's colours change no size and are left out; every state draws the
 * same 1 px border (`PILL`). The words are generated content (`StripMeasure`), and the grid is
 * hidden, inert and out of the accessibility tree: it adds no text, name, description or id, and
 * none of its buttons takes the focus, a place in the Tab order or a press.
 */
export function RewriteBadgeSizes({
  box,
  ref,
}: {
  box: string;
  ref?: Ref<HTMLSpanElement>;
}): ReactNode {
  return (
    <span
      aria-hidden="true"
      className="invisible grid w-max *:col-start-1 *:row-start-1"
      inert
      ref={ref}
    >
      <span className={box}>
        <StripMeasure className={PILL} text={REWRITING} />
      </span>
      {[FAILED, REWRITTEN, ORIGINAL].map((words) => (
        <span className={box} key={words}>
          <button className={HIT} disabled tabIndex={-1} type="button">
            <StripMeasure className={PILL} text={words} />
          </button>
        </span>
      ))}
    </span>
  );
}
