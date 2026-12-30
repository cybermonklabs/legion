import { type MouseEvent, type ReactNode, useId } from "react";

import { useTooltips } from "../../components/tooltips";
import { focusVisibleRing, linkHoverText, linkText } from "../../theme/shell-classes";

export const phoneControl = `inline-flex size-11 shrink-0 items-center justify-center rounded-lg text-base outline-none focus-visible:ring-2 disabled:opacity-40 ${focusVisibleRing} ${linkText} ${linkHoverText}`;

const PHONE_SHAPES = {
  back: "M13.5 8h-11M6.5 4 2.5 8l4 4",
  close: "M4 4l8 8M12 4l-8 8",
  next: "M6 3.5 10.5 8 6 12.5",
  previous: "M10 3.5 5.5 8l4.5 4.5",
} as const;

export function PhoneShape({ shape }: { shape: keyof typeof PHONE_SHAPES }): ReactNode {
  return (
    <svg
      aria-hidden="true"
      className="size-[1em]"
      fill="none"
      stroke="currentColor"
      strokeLinecap="round"
      strokeLinejoin="round"
      strokeWidth={1.5}
      viewBox="0 0 16 16"
    >
      <path d={PHONE_SHAPES[shape]} />
    </svg>
  );
}

export function PhoneBackButton({
  label = "Back to the Inbox list",
  onBack,
}: {
  label?: string;
  onBack: () => void;
}): ReactNode {
  return (
    <button
      aria-label={label}
      className={phoneControl}
      data-inbox-back=""
      onClick={onBack}
      type="button"
    >
      <PhoneShape shape="back" />
    </button>
  );
}

const STEP_REFUSALS = {
  next: "No item after this one",
  previous: "No item before this one",
} as const;

export function ItemStepButtons({
  className = phoneControl,
  next,
  previous,
}: {
  className?: string;
  next: ((event: MouseEvent) => void) | undefined;
  previous: ((event: MouseEvent) => void) | undefined;
}): ReactNode {
  return (
    <>
      <ItemStep className={className} go={previous} shape="previous" />
      <ItemStep className={className} go={next} shape="next" />
    </>
  );
}

function ItemStep({
  className,
  go,
  shape,
}: {
  className: string;
  go: ((event: MouseEvent) => void) | undefined;
  shape: "next" | "previous";
}): ReactNode {
  const tooltips = useTooltips();
  const reasonId = useId();
  const refused = go === undefined;
  const name = shape === "next" ? "Next item" : "Previous item";
  return (
    // biome-ignore lint/plugin/native-control: a step press in its caller's look, the phone's 44 px control (phoneControl) or the pane head's ghost control (dsGhostControl); the design IconButton takes no className and has no previous shape
    <button
      aria-describedby={refused ? reasonId : undefined}
      aria-disabled={refused || undefined}
      aria-label={name}
      className={`${className} aria-disabled:cursor-not-allowed aria-disabled:opacity-40`}
      {...{ [shape === "next" ? "data-inbox-next" : "data-inbox-previous"]: "" }}
      onClick={refused ? undefined : go}
      title={tooltips ? (refused ? STEP_REFUSALS[shape] : name) : undefined}
      type="button"
    >
      <PhoneShape shape={shape} />
      {refused ? (
        <span className="sr-only" id={reasonId}>
          {STEP_REFUSALS[shape]}
        </span>
      ) : null}
    </button>
  );
}
