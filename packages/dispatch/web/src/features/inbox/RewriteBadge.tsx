import type { TextRewrite } from "@legion/contracts";
import { Button, Chip, ChipSize, ChipText, type ChipTone } from "@legion/design/ui";
import { type ComponentPropsWithRef, type ReactNode, type Ref, useRef, useState } from "react";
import { armAcceptedPress } from "../../components/focus-place";
import { heldPress } from "../../components/held-press";
import { PanelPopover } from "../../components/PanelPopover";
import { PagePalette, useTooltips, withoutEllipsis } from "../../components/tooltips";
import { pageMutedText, textSecondaryOnSurface } from "../../theme/shell-classes";

const REWRITING = "Rewriting…";
const FAILED = "Rewrite failed";
const REWRITTEN = "Rewritten";
const ORIGINAL = "Original";
const TRY_AGAIN = "Try again (r)";
const CHANGE_INSTRUCTIONS = "Change the instructions (Shift+R)";
const REASON_PANEL = "w-72 p-3";

interface BadgeFacts {
  label: string;
  mark: "failed" | "original" | "rewritten";
  tip: string;
  tone: ChipTone;
}

function BadgeChip({
  mark,
  tip,
  ...chip
}: BadgeFacts &
  Pick<ComponentPropsWithRef<"button">, "aria-expanded" | "aria-haspopup" | "onClick" | "ref"> & {
    "aria-disabled"?: true | undefined;
  }): ReactNode {
  return (
    <PagePalette>
      <Chip {...chip} aria-description={tip} data-ask-rewrite={mark} size="page" title={tip} />
    </PagePalette>
  );
}

function ReasonBadge({
  action,
  badge,
  reason,
}: {
  action: { onPress: (badge: Element | null) => void; words: string } | undefined;
  badge: BadgeFacts;
  reason: string;
}): ReactNode {
  const tooltips = useTooltips();
  const trigger = useRef<HTMLButtonElement>(null);
  const [open, setOpen] = useState(false);
  return (
    <>
      <BadgeChip
        {...badge}
        aria-expanded={open}
        aria-haspopup="dialog"
        onClick={() => setOpen((was) => !was)}
        ref={trigger}
      />
      <PanelPopover
        anchorRef={trigger}
        className={REASON_PANEL}
        label={badge.label}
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
  if (running || rewrite?.state === "rewriting") {
    return (
      <span
        aria-label={tooltips ? undefined : withoutEllipsis(REWRITING)}
        className="inline-flex shrink-0 animate-pulse"
        data-ask-rewrite="rewriting"
        role="status"
      >
        <PagePalette>
          <ChipText label={REWRITING} size="page" tone="muted" />
        </PagePalette>
      </span>
    );
  }
  if (rewrite?.state === "failed") {
    const reason = rewrite.reason ?? "Dispatch did not apply the rewrite.";
    const press = rewrite.instructions === undefined ? TRY_AGAIN : CHANGE_INSTRUCTIONS;
    const badge: BadgeFacts = {
      label: FAILED,
      mark: "failed",
      tip: onRetry === undefined ? reason : `${reason} ${press}`,
      tone: "danger",
    };
    if (reasonPanel && rewrite.reason !== undefined) {
      return (
        <ReasonBadge
          action={
            onRetry === undefined
              ? undefined
              : {
                  onPress: (pressed) => {
                    if (pressed !== null) armAcceptedPress(pressed);
                    onRetry();
                  },
                  words: press,
                }
          }
          badge={badge}
          reason={rewrite.reason}
        />
      );
    }
    return <BadgeChip {...badge} {...heldPress(onRetry === undefined, () => onRetry?.())} />;
  }
  if (rewrite?.state !== "rewritten") return null;
  const hint = toggleKey === undefined ? "" : ` (${toggleKey})`;
  const { reason } = rewrite;
  const press = showingOriginal ? `Show the rewrite${hint}` : `Show the original wording${hint}`;
  const badge: BadgeFacts = {
    label: showingOriginal ? ORIGINAL : REWRITTEN,
    mark: showingOriginal ? "original" : "rewritten",
    tip: reason === undefined ? press : `${reason} ${press}`,
    tone: showingOriginal ? "muted" : "neutral",
  };
  if (reasonPanel && reason !== undefined) {
    return (
      <ReasonBadge action={{ onPress: onToggle, words: press }} badge={badge} reason={reason} />
    );
  }
  return <BadgeChip {...badge} onClick={onToggle} />;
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
      {[REWRITING, FAILED, REWRITTEN, ORIGINAL].map((words) => (
        <span className={box} key={words}>
          <ChipSize label={words} />
        </span>
      ))}
    </span>
  );
}
