import { Button, Tooltip } from "@legion/design";
import { useTooltips } from "@legion/design/components/surface";
import { type ReactNode, type Ref, useId } from "react";
import type { TextRewrite } from "../../api/types";
import { StripMeasure } from "../../components/strip-text";
import { withoutEllipsis } from "../../components/tooltips";

/** Every state keeps the same sheet-sized pill and border. */
const PILL =
  "inline-flex shrink-0 items-center rounded-full border px-2 py-1 type-meta font-medium whitespace-nowrap";
const HIT = "group inline-flex shrink-0 items-center justify-center outline-none";
const REWRITING = "Rewriting…";
const FAILED = "Rewrite failed";
const REWRITTEN = "Rewritten";
const ORIGINAL = "Original";

/** Rewrite state, with the original-wording toggle or the failed write's retry.
 * Tooltip-free surfaces retain the same explanation as an accessible description. */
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
  rewrite: Pick<TextRewrite, "reason" | "state"> | undefined;
  /** The reader's own rewrite is out, before the read says so. */
  running?: boolean;
  showingOriginal: boolean;
  /** The key that shows or hides the original on this surface. */
  toggleKey?: string;
}): ReactNode {
  const tooltips = useTooltips();
  const descriptionId = useId();
  if (running || rewrite?.state === "rewriting") {
    return (
      <span
        aria-label={tooltips ? undefined : withoutEllipsis(REWRITING)}
        className={`${PILL} animate-pulse border-border bg-surface text-text-muted`}
        data-ask-rewrite="rewriting"
        role="status"
      >
        {REWRITING}
      </span>
    );
  }
  if (rewrite?.state !== "failed" && rewrite?.state !== "rewritten") return null;
  const failed = rewrite.state === "failed";
  const hint = toggleKey === undefined ? "" : ` (${toggleKey})`;
  const reason = rewrite.reason ?? "Dispatch did not apply the rewrite.";
  const tip = failed
    ? onRetry === undefined
      ? reason
      : `${reason} Try again (r)`
    : showingOriginal
      ? `Show the rewrite${hint}`
      : `Show the original wording${hint}`;
  return (
    <>
      <Tooltip content={tip}>
        <Button
          variant="ghost"
          aria-describedby={tooltips ? undefined : descriptionId}
          aria-pressed={failed ? undefined : showingOriginal}
          className={`${HIT} ${PILL} ${failed ? "border-border bg-surface text-danger" : showingOriginal ? "border-accent bg-surface text-text" : "border-border bg-surface text-text"}`}
          data-ask-rewrite={failed ? "failed" : showingOriginal ? "original" : "rewritten"}
          onClick={failed ? onRetry : onToggle}
        >
          {failed ? FAILED : showingOriginal ? ORIGINAL : REWRITTEN}
        </Button>
      </Tooltip>
      {!tooltips && (
        <span className="sr-only" id={descriptionId}>
          {tip}
        </span>
      )}
    </>
  );
}

/** Hidden, inert measures reserve the largest state's width without adding text or Tab stops. */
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
          <Button variant="ghost" className={`${HIT} ${PILL}`} disabled tabIndex={-1}>
            <StripMeasure className="" text={words} />
          </Button>
        </span>
      ))}
    </span>
  );
}
