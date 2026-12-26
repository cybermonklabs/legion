import {
  type HTMLAttributes,
  type ReactNode,
  type RefObject,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import type { ArtifactApproval } from "../api/types";
import {
  approvalPill,
  pageFailedText,
  pageHairBorder,
  pageLabelChip,
  pageMarkBg,
  pagePaperBg,
  pageStatusDoneText,
  pageWaitingChip,
  statusPill,
  surfaceMutedStrongBg,
} from "../theme/classes";
import {
  pageInkText,
  pageMutedText,
  surfaceMutedBg,
  textMutedOnSurfaceMuted,
  textSecondaryOnSurface,
} from "../theme/shell-classes";
import { dsMinHeight } from "./design-controls";
import { usePageWords } from "./tooltips";

export type PillTone = "label" | "selected-label" | "status";

const pillTones: Record<PillTone, string> = {
  label: `${surfaceMutedBg} ${textMutedOnSurfaceMuted}`,
  "selected-label": `${surfaceMutedStrongBg} ${textSecondaryOnSurface}`,
  status: `${statusPill.bg} ${statusPill.text}`,
};

const pagePillTones: Record<PillTone, string> = {
  label: pageLabelChip,
  "selected-label": `${pageMarkBg} ${pageInkText}`,
  status: pageLabelChip,
};

export const pillShapeClassName =
  "inline-flex shrink-0 items-center rounded-full px-2 py-1 text-xs font-medium whitespace-nowrap";

export function pillClassName(
  tone: PillTone,
  onPage = false,
  wraps = onPage,
  wrapped = false
): string {
  const shape = wraps
    ? `inline-flex min-w-0 max-w-full flex-wrap items-center ${wrapped ? "rounded-lg" : "rounded-full"} px-2 py-1 text-xs font-medium [overflow-wrap:anywhere]`
    : pillShapeClassName;
  return `${shape} ${onPage ? pagePillTones[tone] : pillTones[tone]}`;
}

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
  ...attributes
}: HTMLAttributes<HTMLSpanElement> & {
  children: ReactNode;
  tone?: PillTone;
}): ReactNode {
  const page = usePageWords();
  const { ref, wrapped } = usePillWrapped(page !== null);
  return (
    <span
      {...attributes}
      className={`${pillClassName(tone, page !== null, page !== null, wrapped)} ${className ?? ""}`}
      ref={ref}
    >
      {children}
    </span>
  );
}

export function LabelPill({
  children,
  selected = false,
  ...attributes
}: HTMLAttributes<HTMLSpanElement> & {
  children: ReactNode;
  selected?: boolean;
}): ReactNode {
  return (
    <Pill {...attributes} tone={selected ? "selected-label" : "label"}>
      {children}
    </Pill>
  );
}

function isApprovalTone(state: string): state is keyof typeof approvalPill {
  return Object.hasOwn(approvalPill, state);
}

function approvalTone(state: string): keyof typeof approvalPill {
  return isApprovalTone(state) ? state : "draft";
}

const pageApprovalPill: Record<keyof typeof approvalPill, string> = {
  approved: `border-page-passed ${pagePaperBg} ${pageStatusDoneText}`,
  awaiting: pageWaitingChip,
  changes_requested: `border-page-failed ${pagePaperBg} ${pageFailedText}`,
  draft: `border-dashed ${pageHairBorder} ${pagePaperBg} ${pageMutedText}`,
  stale: pageWaitingChip,
};

export function approvalPillClassName(
  state: ArtifactApproval["state"],
  size: "compact" | "control" | "default" = "default",
  onPage = false
): string {
  const height =
    size === "control"
      ? `ds-control ${dsMinHeight} py-1`
      : size === "compact"
        ? "min-h-6 py-0 leading-[18px]"
        : "py-1";
  return `inline-flex min-w-0 items-center rounded-full border px-2 ${height} text-center text-xs font-medium [overflow-wrap:anywhere] ${(onPage ? pageApprovalPill : approvalPill)[approvalTone(state)]}`;
}
