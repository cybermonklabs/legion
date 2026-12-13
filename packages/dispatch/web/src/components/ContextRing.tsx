import { Button, Popover, PopoverPopup, PopoverTrigger, Tooltip } from "@legion/design";
import { closeUnderDialogs } from "@legion/design/components/panel-nesting";
import { textMutedOnSurface, textSecondaryOnSurface } from "@legion/design/theme/shell-classes";
import { type ReactNode, useRef } from "react";

const NO_INNER_PANELS: ReadonlySet<HTMLElement> = new Set();

/** The two figures a session's `context` frame carries (INFRA-812). */
export interface ContextUsage {
  /** The current model's context window, in tokens. */
  readonly contextWindow: number;
  /** Context tokens the conversation holds now, as the host estimates them. */
  readonly tokens: number;
}

/** A share this high is nearly full: the ring turns amber and the panel says what follows. */
const NEARLY_FULL_PERCENT = 80;

/** The ring's geometry: a 16 px box, so a 6 px radius leaves room for the 2.5 px stroke. */
const RADIUS = 6;
const CIRCUMFERENCE = 2 * Math.PI * RADIUS;

/** Both figures are counts a person reads at a glance: 68000 is `68,000`. */
const count = new Intl.NumberFormat("en-US");

/** What the panel says about a window that is filling, and about one that is nearly full. The
 *  panel carries no control: compacting the session from here would drive the agent. */
const FILLING_TEXT =
  "When it is nearly full the session drops its oldest turns, so give it less to read, or give the next piece of work to another agent.";
const NEARLY_FULL_TEXT =
  "This window is nearly full. The session drops its oldest turns from here on, so give it less to read, or give the next piece of work to another agent.";
/** What the open panel says while the session reports no window: the reader opened the panel,
 *  so it stays open and says what is missing rather than closing by itself. */
const NO_READING_TEXT =
  "The session is not reporting its context window now. Its next reading shows here.";

/**
 * The share of the window in use, as a whole percent: 68,000 of 200,000 is 34. A session that
 * published no figures has no share, and neither has a window of zero or a count that is not a
 * finite number — a ring drawn at 0 percent would report a figure the session never gave, which
 * is the one thing R3 forbids. A host that counts more tokens than the window holds reads 100.
 */
export function contextShare(usage: ContextUsage | undefined): number | undefined {
  if (usage === undefined) return undefined;
  const { contextWindow, tokens } = usage;
  if (!Number.isFinite(contextWindow) || contextWindow <= 0) return undefined;
  if (!Number.isFinite(tokens) || tokens < 0) return undefined;
  return Math.min(100, Math.round((tokens / contextWindow) * 100));
}

export interface ContextRingProps {
  /** Closing and opening the panel, so the host can keep one panel of its row open at a time. */
  readonly onOpenChange: (open: boolean) => void;
  readonly open: boolean;
  /** The session's newest `context` frame, or undefined for a session that published none. */
  readonly usage: ContextUsage | undefined;
}

/**
 * How much of its context window a session fills, as a ring with the share beside it, and a
 * panel holding the tokens, the window and what a nearly full window means (INFRA-812, R3). It
 * holds no width of its own beyond its own content, so the live view's row keeps it, in its
 * Window group, at the right edge of the message box at every width.
 *
 * The host owns `open`, as `MultiSelect`'s does. Escape closes the panel wherever the focus is,
 * and so does a pointer press outside it. A session that reports no window draws no ring, since a
 * ring at 0 percent would report a figure the session never gave; but a panel the reader opened
 * is the reader's, so while it is open the ring stays, reading "No reading", and the panel says
 * the window is not reported until the next reading fills it.
 */
export function ContextRing({ onOpenChange, open, usage }: ContextRingProps): ReactNode {
  const share = contextShare(usage);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const closeReason = useRef("");

  if ((usage === undefined || share === undefined) && !open) return null;
  const reading = usage === undefined || share === undefined ? undefined : { share, usage };

  const near = reading !== undefined && reading.share >= NEARLY_FULL_PERCENT;
  const shareText = near ? "text-progress" : "text-text-muted";
  const figures =
    reading === undefined
      ? "No reading of the context window"
      : `${count.format(reading.usage.tokens)} of ${count.format(reading.usage.contextWindow)} tokens`;
  const filled = reading === undefined ? 0 : (CIRCUMFERENCE * reading.share) / 100;
  return (
    <Popover
      open={open}
      onOpenChange={(next, details) => {
        closeReason.current = details.reason;
        onOpenChange(next);
      }}
      restoreFocusTo={() =>
        closeReason.current === "outside-press" || closeReason.current === "focus-out"
          ? false
          : triggerRef.current
      }
    >
      <span className="relative shrink-0">
        <Tooltip content={figures} disabled={open} keepTrigger>
          <PopoverTrigger
            aria-label={
              reading === undefined
                ? "Context window, no reading"
                : `Context window, ${reading.share} percent used`
            }
            data-testid="agent-context-ring"
            ref={triggerRef}
            render={
              <Button
                className="min-h-8 shrink-0 gap-2 rounded-control px-2 type-meta font-normal tabular-nums"
                variant="ghost"
              />
            }
          >
            <svg
              aria-hidden="true"
              className={`h-4 w-4 shrink-0 ${shareText}`}
              fill="none"
              viewBox="0 0 16 16"
            >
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
            <span className={`whitespace-nowrap ${shareText}`} data-testid="agent-context-share">
              {reading === undefined ? (
                "No reading"
              ) : (
                <>
                  {reading.share}%<span className="hidden sm:inline"> of the window</span>
                </>
              )}
            </span>
          </PopoverTrigger>
        </Tooltip>
        <PopoverPopup
          align="end"
          aria-label="Context window"
          className="w-80 max-w-[calc(100vw-var(--space-4))] p-3"
          closeOnOutsidePointerDown
          data-testid="agent-context-popover"
          keepFocus
          ref={(panel) => {
            if (!open || panel === null) return;
            return closeUnderDialogs(panel, triggerRef, NO_INNER_PANELS, () => onOpenChange(false));
          }}
          side="top"
          sideOffset={8}
        >
          <p className="type-body font-semibold">Context window</p>
          {reading === undefined ? (
            <p className={`mt-1 type-meta ${textSecondaryOnSurface}`}>{NO_READING_TEXT}</p>
          ) : (
            <>
              <p className={`mt-1 type-meta tabular-nums ${textMutedOnSurface}`}>
                {figures} · {reading.share}%
              </p>
              <span
                aria-hidden="true"
                className="mt-2 block h-1 w-full overflow-hidden rounded-full bg-surface-hover"
              >
                <span
                  className={`block h-full rounded-full bg-current ${shareText}`}
                  style={{ width: `${reading.share}%` }}
                />
              </span>
              <p className={`mt-2 type-meta ${textSecondaryOnSurface}`}>
                {near ? NEARLY_FULL_TEXT : FILLING_TEXT}
              </p>
            </>
          )}
        </PopoverPopup>
      </span>
    </Popover>
  );
}
