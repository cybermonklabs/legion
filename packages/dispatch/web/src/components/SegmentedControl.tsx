import type { ReactNode } from "react";

import {
  bgTransparent,
  surfaceMutedStrongBg,
  textPrimaryOnSurface,
  textSecondaryHoverToPrimary,
  textSecondaryOnSurfaceMuted,
} from "../theme/classes";
import { focusVisibleRing, surfaceBg, surfaceMutedBg } from "../theme/shell-classes";
import { CONTROL, type ControlSize, controlPadding } from "./control-names";

export interface SegmentedPart {
  readonly count?: number;
  readonly label: string;
  readonly short?: string;
  readonly title?: string;
  readonly value: string;
}

export interface SegmentedControlProps {
  readonly label: string;
  readonly narrow?: boolean;
  readonly onChange: (value: string) => void;
  readonly parts: readonly [SegmentedPart, SegmentedPart, ...SegmentedPart[]];
  readonly size?: ControlSize;
  readonly value: string;
}

const PART = `inline-flex shrink-0 items-center gap-1.5 rounded-lg text-sm whitespace-nowrap outline-none focus-visible:ring-2 ${focusVisibleRing}`;
const CHOSEN = `font-semibold shadow-sm ${surfaceBg} ${textPrimaryOnSurface}`;
const UNCHOSEN = `font-medium ${bgTransparent} ${textSecondaryOnSurfaceMuted} ${textSecondaryHoverToPrimary}`;

const COUNT = `rounded-full px-1.5 text-xs font-semibold tabular-nums ${surfaceMutedStrongBg}`;

export function SegmentedControl({
  label,
  narrow = false,
  onChange,
  parts,
  size = "comfortable",
  value,
}: SegmentedControlProps): ReactNode {
  return (
    <fieldset
      aria-label={label}
      className={`inline-flex shrink-0 items-stretch rounded-lg ${surfaceMutedBg}`}
      data-control={CONTROL.segmentedControl}
    >
      {parts.map((part) => {
        const chosen = part.value === value;
        const counted = part.count !== undefined && part.count > 0;
        const short = narrow ? part.short : undefined;
        const name =
          part.title ??
          (short === undefined ? undefined : counted ? `${part.label} ${part.count}` : part.label);
        return (
          <button
            aria-label={name}
            aria-pressed={chosen}
            className={`${PART} ${controlPadding[size]} ${chosen ? CHOSEN : UNCHOSEN}`}
            key={part.value}
            onClick={() => onChange(part.value)}
            title={part.title}
            type="button"
          >
            {short === undefined ? (
              <>
                {part.label}
                {}
                {counted ? (
                  <>
                    {" "}
                    <span className={COUNT}>{part.count}</span>
                  </>
                ) : null}
              </>
            ) : counted ? (
              `${short} · ${part.count}`
            ) : (
              short
            )}
          </button>
        );
      })}
    </fieldset>
  );
}
