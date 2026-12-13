import { type ReactNode, type RefObject, useLayoutEffect, useRef, useState } from "react";
import { statusPill, statusPillDot, surfaceMutedStrongBg } from "../theme/classes";
import {
  surfaceMutedBg,
  textMutedOnSurfaceMuted,
  textSecondaryOnSurface,
} from "../theme/shell-classes";
import { useTooltips } from "./surface";

export type PillTone = "label" | "selected-label" | "status";

const pillTones: Record<PillTone, string> = {
  label: `${surfaceMutedBg} ${textMutedOnSurfaceMuted}`,
  "selected-label": `${surfaceMutedStrongBg} ${textSecondaryOnSurface}`,
  status: `${statusPill.bg} ${statusPill.text}`,
};

/** The pill's shape alone, with no colour of its own, for a host that paints the text itself:
 *  stacking a second text colour after `pillClassName` leaves which of the two paints to the
 *  CSS source order rather than the attribute order, so a pass, a fail or a gap mark could come
 *  out muted. */
export const pillShapeClassName =
  "inline-flex shrink-0 items-center rounded-full px-2 py-1 text-xs font-medium whitespace-nowrap";

export function pillClassName(
  tone: PillTone,
  wraps = false,
  wrapped = false
): string {
  const shape = wraps
    ? `inline-flex min-w-0 max-w-full flex-wrap items-center ${wrapped ? "rounded-lg" : "rounded-full"} px-2 py-1 text-xs font-medium [overflow-wrap:anywhere]`
    : pillShapeClassName;
  return `${shape} ${pillTones[tone]}`;
}

/**
 * Whether a pill drawn in the shape that wraps (`pillClassName`'s `wraps`) takes more than one
 * line, for its corners, read off the drawn pill (`ref`): no CSS reads how many lines an
 * element's own words take, so its content box's height is read against one of its lines, and
 * more than one and a half lines is more than one. Read before the first paint, and again each
 * time the pill's size changes - its column narrowed or widened, a name or an age arrived - in
 * the render that change schedules, batched with the page's own rather than forced inside the
 * frame: forcing it would draw, in that frame, every other update the page has waiting too. A
 * pill not in that shape (`wraps` false) is on one line, and so is one where nothing is laid
 * out: happy-dom, which has no `ResizeObserver` either.
 */
export function usePillWrapped(wraps: boolean): {
  readonly ref: RefObject<HTMLSpanElement | null>;
  readonly wrapped: boolean;
} {
  const ref = useRef<HTMLSpanElement>(null);
  const [wrapped, setWrapped] = useState(false);
  useLayoutEffect(() => {
    const pill = ref.current;
    if (!wraps || pill === null) return;
    const measure = () => {
      const style = getComputedStyle(pill);
      const edges = [
        style.paddingTop,
        style.paddingBottom,
        style.borderTopWidth,
        style.borderBottomWidth,
      ].reduce((sum, value) => sum + (Number.parseFloat(value) || 0), 0);
      setWrapped(
        pill.getBoundingClientRect().height - edges > Number.parseFloat(style.lineHeight) * 1.5
      );
    };
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const sizes = new ResizeObserver(measure);
    sizes.observe(pill);
    return () => sizes.disconnect();
  }, [wraps]);
  return { ref, wrapped: wraps && wrapped };
}

export function Pill({
  children,
  className,
  tone = "label",
}: {
  children: ReactNode;
  className?: string;
  tone?: PillTone;
}): ReactNode {
  const wraps = !useTooltips();
  const { ref, wrapped } = usePillWrapped(wraps);
  return (
    <span
      className={`${pillClassName(tone, wraps, wrapped)} ${className ?? ""}`}
      ref={ref}
    >
      {children}
    </span>
  );
}

export function LabelPill({
  children,
  selected = false,
}: {
  children: ReactNode;
  selected?: boolean;
}): ReactNode {
  return <Pill tone={selected ? "selected-label" : "label"}>{children}</Pill>;
}

export function StatusPill({ children }: { children: ReactNode }): ReactNode {
  return (
    <Pill className="gap-1.5 font-semibold tracking-wide uppercase" tone="status">
      <span
        aria-hidden="true"
        className={`size-1.5 rounded-full ${statusPillDot}`}
      />
      {children}
    </Pill>
  );
}
