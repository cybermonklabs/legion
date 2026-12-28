import type { ReactNode } from "react";

import { dsGhostHoverOnHead, dsGhostRefused } from "../theme/classes";
import { focusVisibleRing, linkHoverText, linkText } from "../theme/shell-classes";

export const dsHeight = "h-7 pointer-coarse:h-9";
export const dsMinHeight = "min-h-7 pointer-coarse:min-h-9";

const ghostControlBox = `ds-control inline-flex ${dsHeight} shrink-0 items-center gap-1 rounded-md px-2 text-sm font-medium outline-none focus-visible:ring-2 ${focusVisibleRing} ${dsGhostHoverOnHead}`;

export const dsGhostControl = `${ghostControlBox} ${dsGhostRefused}`;
export const dsPageGhostControl = `${ghostControlBox} refused:cursor-not-allowed refused:text-page-quiet`;

export const dsGhostControlStart = `${dsGhostControl} -ml-2`;

export const dsControlBox = `ds-control inline-flex ${dsHeight} items-center rounded-md px-3 text-sm`;

export const dsTextAction = `ds-control inline-flex ${dsHeight} items-center text-sm font-medium ${linkText} ${linkHoverText}`;

export const dsGhostTrigger = `${dsGhostControl} min-w-0`;
export const dsPageGhostTrigger = `${dsPageGhostControl} min-w-0`;

export const dsGhostTriggerFace = "flex items-center";

export const dsGhostTriggerValue = `ds-control inline-flex ${dsMinHeight} min-w-0 items-center gap-1 rounded-md px-2 text-sm font-medium outline-none focus-visible:ring-2 ${focusVisibleRing} ${dsGhostHoverOnHead} ${dsGhostRefused}`;

function StrokeIcon({ children, className }: { children: ReactNode; className?: string }) {
  return (
    <svg
      aria-hidden="true"
      className={`size-4 shrink-0 ${className ?? ""}`}
      fill="none"
      stroke="currentColor"
      strokeLinecap="round"
      strokeLinejoin="round"
      strokeWidth={1.5}
      viewBox="0 0 16 16"
    >
      {children}
    </svg>
  );
}

export function ClockIcon({ className, paused = false }: { className?: string; paused?: boolean }) {
  return (
    <StrokeIcon className={className}>
      <circle cx={8} cy={8} r={6} />
      {paused ? <path d="M6.75 5.75v4.5M9.25 5.75v4.5" /> : <path d="M8 4.75V8l2.25 1.5" />}
    </StrokeIcon>
  );
}

export function ChevronDownIcon({ className }: { className?: string }) {
  return (
    <StrokeIcon className={className}>
      <path d="M4.5 6.25 8 9.75l3.5-3.5" />
    </StrokeIcon>
  );
}

export function MoreIcon({ className }: { className?: string }) {
  return (
    <StrokeIcon className={className}>
      <path d="M3.5 8h.01M8 8h.01M12.5 8h.01" strokeWidth={2.25} />
    </StrokeIcon>
  );
}

export function OrderIcon({ className }: { className?: string }) {
  return (
    <StrokeIcon className={className}>
      <path d="M5 13V3M2.75 5.25 5 3l2.25 2.25M11 3v10M8.75 10.75 11 13l2.25-2.25" />
    </StrokeIcon>
  );
}

export function AssignIcon({ className }: { className?: string }) {
  return (
    <StrokeIcon className={className}>
      <circle cx={6.5} cy={5.5} r={2.5} />
      <path d="M2 13.5c.6-2.3 2.4-3.5 4.5-3.5s3.9 1.2 4.5 3.5M12.5 5v4M10.5 7h4" />
    </StrokeIcon>
  );
}

export function DeclineIcon({ className }: { className?: string }) {
  return (
    <StrokeIcon className={className}>
      <circle cx={8} cy={8} r={5.5} />
      <path d="m4.25 11.75 7.5-7.5" />
    </StrokeIcon>
  );
}

export function CloseIssueIcon({ className }: { className?: string }) {
  return (
    <StrokeIcon className={className}>
      <circle cx={8} cy={8} r={5.5} />
      <path d="m5.5 8.25 1.75 1.75 3.25-3.5" />
    </StrokeIcon>
  );
}
