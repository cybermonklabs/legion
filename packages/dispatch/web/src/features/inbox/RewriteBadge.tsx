import { type ReactNode, type Ref, useId } from "react";

import type { TextRewrite } from "../../api/types";
import { heldPress } from "../../components/held-press";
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

const PILL =
  "inline-flex shrink-0 items-center rounded-full border px-2 py-px text-xs leading-4 font-medium whitespace-nowrap";
const HIT = "group inline-flex shrink-0 items-center justify-center outline-none";
const REWRITING = "Rewriting…";
const FAILED = "Rewrite failed";
const REWRITTEN = "Rewritten";
const ORIGINAL = "Original";
/** How a press of Rewrite failed is told: it tries again, or, for a run of the person's own
 *  instructions, opens them again to change. */
const TRY_AGAIN = "Try again (r)";
const CHANGE_INSTRUCTIONS = "Change the instructions (Shift+R)";

const ON_PAGE = {
  failed: `${pageHairBorder} ${pagePaperBg} ${pageFailedText} hover:border-page-failed`,
  original: "border-page-question bg-page-paper text-page-question hover:bg-page-question-tint",
  rewriting: pageLabelChip,
  rewritten:
    "border-page-question-tint bg-page-question-tint text-page-question hover:border-page-question",
} as const;

export function RewriteBadge({
  onRetry,
  onToggle,
  rewrite,
  running = false,
  showingOriginal,
  toggleKey,
}: {
  onRetry?: () => void;
  onToggle: () => void;
  rewrite: Pick<TextRewrite, "instructions" | "reason" | "state"> | undefined;
  running?: boolean;
  showingOriginal: boolean;
  toggleKey?: string;
}): ReactNode {
  const tooltips = useTooltips();
  const descriptionId = useId();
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
        : `${reason} ${rewrite.instructions === undefined ? TRY_AGAIN : CHANGE_INSTRUCTIONS}`
    );
    return (
      <>
        <button
          {...tip.props}
          className={HIT}
          data-ask-rewrite="failed"
          {...(onRetry === undefined ? {} : heldPress(false, onRetry))}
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
