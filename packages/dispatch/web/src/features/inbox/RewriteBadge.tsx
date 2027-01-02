import type { TextRewrite } from "@legion/contracts";
import { CardBadge, CardBadgeSizes, type CardBadgeValue } from "@legion/design/compositions";
import { Button } from "@legion/design/ui";
import { type ReactNode, type Ref, type RefObject, useRef, useState } from "react";
import { armAcceptedPress } from "../../components/focus-place";
import { heldPress } from "../../components/held-press";
import { PanelPopover } from "../../components/PanelPopover";
import { useTooltips, withoutEllipsis } from "../../components/tooltips";
import { pageMutedText, textSecondaryOnSurface } from "../../theme/shell-classes";

const REWRITING = "Rewriting…";
const FAILED = "Rewrite failed";
const REWRITTEN = "Rewritten";
const ORIGINAL = "Original";
const TRY_AGAIN = "Try again (r)";
const CHANGE_INSTRUCTIONS = "Change the instructions (Shift+R)";
const REASON_PANEL = "w-72 p-3";

export const REWRITE_WORDS = [REWRITING, FAILED, REWRITTEN, ORIGINAL] as const;

export interface RewriteBadgeProps {
  onRetry?: () => void;
  onToggle: () => void;
  reasonPanel?: boolean;
  rewrite: Pick<TextRewrite, "instructions" | "reason" | "state"> | undefined;
  running?: boolean;
  showingOriginal: boolean;
  toggleKey?: string;
}

interface ReasonPanelFacts {
  readonly action: { readonly onPress: () => void; readonly words: string } | undefined;
  readonly anchorRef: RefObject<HTMLButtonElement | null>;
  readonly label: string;
  readonly onOpenChange: (open: boolean) => void;
  readonly open: boolean;
  readonly reason: string;
}

interface BadgeFacts {
  readonly action: { readonly onPress: () => void; readonly words: string } | undefined;
  readonly label: string;
  readonly mark: "failed" | "original" | "rewritten";
  readonly reason: string | undefined;
  readonly tip: string;
  readonly tone: CardBadgeValue["tone"];
}

function pressedBadge({
  onRetry,
  onToggle,
  rewrite,
  showingOriginal,
  toggleKey,
}: RewriteBadgeProps): BadgeFacts | undefined {
  if (rewrite?.state === "failed") {
    const reason = rewrite.reason ?? "Dispatch did not apply the rewrite.";
    const words = rewrite.instructions === undefined ? TRY_AGAIN : CHANGE_INSTRUCTIONS;
    return {
      action: onRetry === undefined ? undefined : { onPress: onRetry, words },
      label: FAILED,
      mark: "failed",
      reason: rewrite.reason,
      tip: onRetry === undefined ? reason : `${reason} ${words}`,
      tone: "danger",
    };
  }
  if (rewrite?.state !== "rewritten") return undefined;
  const hint = toggleKey === undefined ? "" : ` (${toggleKey})`;
  const words = showingOriginal ? `Show the rewrite${hint}` : `Show the original wording${hint}`;
  return {
    action: { onPress: onToggle, words },
    label: showingOriginal ? ORIGINAL : REWRITTEN,
    mark: showingOriginal ? "original" : "rewritten",
    reason: rewrite.reason,
    tip: rewrite.reason === undefined ? words : `${rewrite.reason} ${words}`,
    tone: showingOriginal ? "muted" : "neutral",
  };
}

export function useRewriteBadge(props: RewriteBadgeProps | undefined): {
  readonly badge: CardBadgeValue | undefined;
  readonly panel: ReasonPanelFacts | null;
} {
  const tooltips = useTooltips();
  const trigger = useRef<HTMLButtonElement>(null);
  const [open, setOpen] = useState(false);
  const runs = props?.running === true || props?.rewrite?.state === "rewriting";
  const facts = props === undefined || runs ? undefined : pressedBadge(props);
  const reason = props?.reasonPanel === true ? facts?.reason : undefined;
  if (open && reason === undefined) setOpen(false);
  if (runs) {
    return {
      badge: {
        label: REWRITING,
        marks: { "data-ask-rewrite": "rewriting" },
        name: tooltips ? undefined : withoutEllipsis(REWRITING),
        tone: "muted",
      },
      panel: null,
    };
  }
  if (facts === undefined) return { badge: undefined, panel: null };
  const { action, label, mark, tip, tone } = facts;
  const badge = { label, marks: { "data-ask-rewrite": mark }, tone };
  if (reason === undefined) {
    const press =
      mark === "failed"
        ? heldPress(action === undefined, () => action?.onPress())
        : { onClick: () => action?.onPress() };
    return { badge: { ...badge, press: { ...press, hint: tip } }, panel: null };
  }
  return {
    badge: {
      ...badge,
      press: {
        "aria-expanded": open,
        "aria-haspopup": "dialog",
        hint: tip,
        onClick: () => setOpen((was) => !was),
        ref: trigger,
      },
    },
    panel: {
      action:
        action === undefined
          ? undefined
          : {
              onPress: () => {
                setOpen(false);
                trigger.current?.focus({ preventScroll: true });
                if (mark === "failed" && trigger.current !== null) {
                  armAcceptedPress(trigger.current);
                }
                action.onPress();
              },
              words: action.words,
            },
      anchorRef: trigger,
      label,
      onOpenChange: setOpen,
      open,
      reason,
    },
  };
}

export function ReasonPanel({ panel }: { readonly panel: ReasonPanelFacts | null }): ReactNode {
  const tooltips = useTooltips();
  if (panel === null) return null;
  const { action, reason, ...popover } = panel;
  return (
    <PanelPopover {...popover} className={REASON_PANEL}>
      <p
        className={`text-xs ${tooltips ? textSecondaryOnSurface : pageMutedText}`}
        data-ask-rewrite-reason=""
      >
        {reason}
      </p>
      {action === undefined ? null : (
        <div className="mt-2 -ml-3 flex">
          <Button data-ask-rewrite-act="" onClick={action.onPress} variant="ghost">
            {action.words}
          </Button>
        </div>
      )}
    </PanelPopover>
  );
}

export function RewriteBadge(props: RewriteBadgeProps): ReactNode {
  const tooltips = useTooltips();
  const { badge, panel } = useRewriteBadge(props);
  return (
    <>
      {badge === undefined ? null : (
        <CardBadge badge={badge} palette={tooltips ? undefined : "page"} />
      )}
      <ReasonPanel panel={panel} />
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
  return <CardBadgeSizes box={box} ref={ref} words={REWRITE_WORDS} />;
}
