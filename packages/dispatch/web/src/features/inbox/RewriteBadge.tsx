import { type ReactNode, type Ref, useId, useRef, useState } from "react";

import type { TextRewrite } from "../../api/types";
import { dsGhostControl, dsPageGhostControl } from "../../components/design-controls";
import { heldPress } from "../../components/held-press";
import { PanelPopover } from "../../components/PanelPopover";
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
  textPrimaryOnSurface,
} from "../../theme/classes";
import {
  badgeBlocking,
  borderTransparent,
  pageInkText,
  pageMutedText,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";

const PILL =
  "inline-flex shrink-0 items-center rounded-full border px-2 py-px text-xs leading-4 font-medium whitespace-nowrap";
const HIT = "group inline-flex shrink-0 items-center justify-center outline-none";
const REWRITING = "Rewriting…";
const FAILED = "Rewrite failed";
const REWRITTEN = "Rewritten";
const ORIGINAL = "Original";
const TRY_AGAIN = "Try again (r)";
const CHANGE_INSTRUCTIONS = "Change the instructions (Shift+R)";
const REASON_PANEL = "w-64 p-3";

const ON_PAGE = {
  failed: `${pageHairBorder} ${pagePaperBg} ${pageFailedText} hover:border-page-failed`,
  original: "border-page-question bg-page-paper text-page-question hover:bg-page-question-tint",
  rewriting: pageLabelChip,
  rewritten:
    "border-page-question-tint bg-page-question-tint text-page-question hover:border-page-question",
} as const;

function ReasonBadge({
  action,
  look,
  mark,
  reason,
  tip,
  words,
}: {
  action: { onPress: () => void; pressed?: boolean; words: string } | undefined;
  look: string;
  mark: string;
  reason: string;
  tip: { description: ReactNode; props: { "aria-describedby"?: string; title?: string } };
  words: string;
}): ReactNode {
  const tooltips = useTooltips();
  const trigger = useRef<HTMLButtonElement>(null);
  const [open, setOpen] = useState(false);
  const act = (press: () => void) => () => {
    setOpen(false);
    press();
  };
  return (
    <>
      <button
        {...tip.props}
        aria-expanded={open}
        aria-haspopup="dialog"
        className={HIT}
        data-ask-rewrite={mark}
        onClick={() => setOpen((was) => !was)}
        ref={trigger}
        type="button"
      >
        <span className={`${PILL} ${groupFocusVisibleRing} ${look}`}>{words}</span>
      </button>
      {tip.description}
      <PanelPopover
        anchorRef={trigger}
        className={REASON_PANEL}
        label={words}
        onOpenChange={setOpen}
        open={open}
      >
        <p
          className={`text-xs ${tooltips ? textSecondaryOnSurface : pageMutedText}`}
          data-ask-rewrite-reason=""
        >
          {reason}
        </p>
        {action === undefined ? null : (
          <button
            {...heldPress(false, act(action.onPress))}
            aria-pressed={action.pressed}
            className={`mt-2 w-full justify-start text-left ${tooltips ? dsGhostControl : dsPageGhostControl} ${tooltips ? textPrimaryOnSurface : pageInkText}`}
            data-ask-rewrite-act=""
            type="button"
          >
            {action.words}
          </button>
        )}
      </PanelPopover>
    </>
  );
}

export function RewriteBadge({
  onRetry,
  onToggle,
  reasonPanel = false,
  rewrite,
  running = false,
  showingOriginal,
  toggleKey,
}: {
  onRetry?: () => void;
  onToggle: () => void;
  reasonPanel?: boolean;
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
    const press = rewrite.instructions === undefined ? TRY_AGAIN : CHANGE_INSTRUCTIONS;
    const tip = told(onRetry === undefined ? reason : `${reason} ${press}`);
    const look = tooltips
      ? `${borderTransparent} ${badgeBlocking.bg} ${badgeBlocking.text} ${badgeBlockingHoverBg}`
      : ON_PAGE.failed;
    if (reasonPanel && rewrite.reason !== undefined) {
      return (
        <ReasonBadge
          action={onRetry === undefined ? undefined : { onPress: onRetry, words: press }}
          look={look}
          mark="failed"
          reason={rewrite.reason}
          tip={tip}
          words={FAILED}
        />
      );
    }
    return (
      <>
        <button
          {...tip.props}
          className={HIT}
          data-ask-rewrite="failed"
          {...(onRetry === undefined ? {} : heldPress(false, onRetry))}
          type="button"
        >
          <span className={`${PILL} ${groupFocusVisibleRing} ${look}`}>{FAILED}</span>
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
  const reason = rewrite.reason;
  const kept = reason === undefined ? "" : `${reason} `;
  const press = showingOriginal ? `Show the rewrite${hint}` : `Show the original wording${hint}`;
  const tip = told(`${kept}${press}`);
  if (reasonPanel && reason !== undefined) {
    return (
      <ReasonBadge
        action={{ onPress: onToggle, pressed: showingOriginal, words: press }}
        look={tone}
        mark={showingOriginal ? "original" : "rewritten"}
        reason={reason}
        tip={tip}
        words={showingOriginal ? ORIGINAL : REWRITTEN}
      />
    );
  }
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
