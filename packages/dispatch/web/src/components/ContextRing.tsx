import { TextButton } from "@legion/design/ui";
import { type ReactNode, useRef } from "react";

import {
  inlineWarningText,
  progressTrack,
  surfaceMutedHoverBg,
  textPrimaryOnSurface,
} from "../theme/classes";
import {
  textMutedOnSurface,
  textSecondaryOnCanvas,
  textSecondaryOnSurface,
} from "../theme/shell-classes";
import { PanelPopover } from "./PanelPopover";

export interface ContextUsage {
  readonly contextWindow: number;
  readonly tokens: number;
}

const NEARLY_FULL_PERCENT = 80;

const RADIUS = 6;
const CIRCUMFERENCE = 2 * Math.PI * RADIUS;

const count = new Intl.NumberFormat("en-US");

const FILLING_TEXT =
  "When it is nearly full the session drops its oldest turns, so give it less to read, or give the next piece of work to another agent.";
const NEARLY_FULL_TEXT =
  "This window is nearly full. The session drops its oldest turns from here on, so give it less to read, or give the next piece of work to another agent.";
const NO_READING_TEXT =
  "The session is not reporting its context window now. Its next reading shows here.";

export function contextShare(usage: ContextUsage | undefined): number | undefined {
  if (usage === undefined) return undefined;
  const { contextWindow, tokens } = usage;
  if (!Number.isFinite(contextWindow) || contextWindow <= 0) return undefined;
  if (!Number.isFinite(tokens) || tokens < 0) return undefined;
  return Math.min(100, Math.round((tokens / contextWindow) * 100));
}

export interface ContextRingProps {
  readonly onOpenChange: (open: boolean) => void;
  readonly open: boolean;
  readonly usage: ContextUsage | undefined;
}

export function ContextRing({ onOpenChange, open, usage }: ContextRingProps): ReactNode {
  const share = contextShare(usage);
  const triggerRef = useRef<HTMLButtonElement>(null);

  if ((usage === undefined || share === undefined) && !open) return null;
  const reading = usage === undefined || share === undefined ? undefined : { share, usage };

  const near = reading !== undefined && reading.share >= NEARLY_FULL_PERCENT;
  const shareText = near ? inlineWarningText : textSecondaryOnCanvas;
  const figures =
    reading === undefined
      ? "No reading of the context window"
      : `${count.format(reading.usage.tokens)} of ${count.format(reading.usage.contextWindow)} tokens`;
  const filled = reading === undefined ? 0 : (CIRCUMFERENCE * reading.share) / 100;
  return (
    <span className="flex shrink-0 [&_button]:rounded-lg">
      <TextButton
        aria-description={figures}
        aria-expanded={open}
        aria-haspopup="dialog"
        aria-label={
          reading === undefined
            ? "Context window, no reading"
            : `Context window, ${reading.share} percent used`
        }
        data-testid="agent-context-ring"
        onClick={() => onOpenChange(!open)}
        ref={triggerRef}
        title={figures}
        tone="inherit"
        wrap
      >
        <span
          className={`flex min-h-8 items-center gap-1 rounded-lg px-1 text-xs font-medium tabular-nums ${shareText} ${surfaceMutedHoverBg}`}
        >
          <svg aria-hidden="true" className="h-4 w-4 shrink-0" fill="none" viewBox="0 0 16 16">
            <circle
              cx="8"
              cy="8"
              r={RADIUS}
              stroke="currentColor"
              strokeOpacity="0.25"
              strokeWidth="2.5"
            />
            {reading === undefined ? null : (
              <circle
                cx="8"
                cy="8"
                r={RADIUS}
                stroke="currentColor"
                strokeDasharray={`${filled.toFixed(2)} ${CIRCUMFERENCE.toFixed(2)}`}
                strokeLinecap="round"
                strokeWidth="2.5"
                transform="rotate(-90 8 8)"
              />
            )}
          </svg>
          <span className="whitespace-nowrap" data-testid="agent-context-share">
            {reading === undefined ? (
              "No reading"
            ) : (
              <>
                {reading.share}%<span className="hidden sm:inline"> of the window</span>
              </>
            )}
          </span>
        </span>
      </TextButton>
      <PanelPopover
        align="right"
        anchorRef={triggerRef}
        className="w-80 p-3"
        data-testid="agent-context-popover"
        escapeAnywhere
        focusOnOpen={false}
        label="Context window"
        makesRoom={false}
        onOpenChange={onOpenChange}
        open={open}
        side="top"
        sideOffset={8}
        tabLeavesTo="next"
      >
        <p className={`text-sm font-semibold ${textPrimaryOnSurface}`}>Context window</p>
        {reading === undefined ? (
          <p className={`mt-1 text-xs ${textSecondaryOnSurface}`}>{NO_READING_TEXT}</p>
        ) : (
          <>
            <p className={`mt-1 text-xs tabular-nums ${textMutedOnSurface}`}>
              {figures} · {reading.share}%
            </p>
            <span
              aria-hidden="true"
              className={`mt-2 block h-1.5 w-full overflow-hidden rounded-full ${progressTrack}`}
            >
              <span
                className={`block h-full rounded-full bg-current ${shareText}`}
                style={{ width: `${reading.share}%` }}
              />
            </span>
            <p className={`mt-2 text-xs ${textSecondaryOnSurface}`}>
              {near ? NEARLY_FULL_TEXT : FILLING_TEXT}
            </p>
          </>
        )}
      </PanelPopover>
    </span>
  );
}
