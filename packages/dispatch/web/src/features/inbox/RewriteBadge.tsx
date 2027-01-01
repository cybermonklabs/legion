import { Button } from "@legion/design/ui";
import { type ReactNode, type Ref, useId, useRef, useState } from "react";

import type { TextRewrite } from "../../api/types";
import { armAcceptedPress } from "../../components/focus-place";
import { heldPress } from "../../components/held-press";
import { PanelPopover } from "../../components/PanelPopover";
import { StripMeasure } from "../../components/strip-measure";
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
import {
  badgeBlocking,
  borderTransparent,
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
const REASON_PANEL = "w-72 p-3";

const ON_PAGE = {
  failed: `${pageHairBorder} ${pagePaperBg} ${pageFailedText} hover:border-page-failed`,
  original: "border-page-question bg-page-paper text-page-question hover:bg-page-question-tint",
  rewriting: pageLabelChip,
  rewritten:
    "border-page-question-tint bg-page-question-tint text-page-question hover:border-page-question",
} as const;

function ReasonBadge({
  action,
  children,
  look,
  mark,
  reason,
  tipProps,
  words,
}: {
  action: { onPress: (badge: Element | null) => void; words: string } | undefined;
  children: ReactNode;
  look: string;
  mark: string;
  reason: string;
  tipProps: { "aria-describedby"?: string; title?: string };
  words: string;
}): ReactNode {
  const tooltips = useTooltips();
  const trigger = useRef<HTMLButtonElement>(null);
  const [open, setOpen] = useState(false);
  return (
    <>
      {/* biome-ignore lint/plugin/native-control: the rewrite badge's own pill, drawn as the badge's other presses are; the shared Button has no pill look */}
      <button
        {...tipProps}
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
      {children}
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
          <div className="mt-2 -ml-3 flex">
            <Button
              data-ask-rewrite-act=""
              onClick={() => {
                setOpen(false);
                trigger.current?.focus({ preventScroll: true });
                action.onPress(trigger.current);
              }}
              variant="ghost"
            >
              {action.words}
            </Button>
          </div>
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
          action={
            onRetry === undefined
              ? undefined
              : {
                  onPress: (badge) => {
                    if (badge !== null) armAcceptedPress(badge);
                    onRetry();
                  },
                  words: press,
                }
          }
          look={look}
          mark="failed"
          reason={rewrite.reason}
          tipProps={tip.props}
          words={FAILED}
        >
          {tip.description}
        </ReasonBadge>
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
        action={{ onPress: onToggle, words: press }}
        look={tone}
        mark={showingOriginal ? "original" : "rewritten"}
        reason={reason}
        tipProps={tip.props}
        words={showingOriginal ? ORIGINAL : REWRITTEN}
      >
        {tip.description}
      </ReasonBadge>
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
          {/* biome-ignore lint/plugin/native-control: an invisible copy of the badge's button, drawn only to measure its width; nobody can press it */}
          <button className={HIT} disabled tabIndex={-1} type="button">
            <StripMeasure className={PILL} text={words} />
          </button>
        </span>
      ))}
    </span>
  );
}
