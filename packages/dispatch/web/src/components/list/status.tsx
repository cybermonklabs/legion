import { issueRing } from "@legion/design/forms";
import { ChipText } from "@legion/design/ui";
import type { HTMLAttributes, ReactNode } from "react";

import { type IssueStatus, statusLabel, statusText } from "../../features/project/board-model";
import {
  badgeLow,
  dsStrokePaper,
  hasFocusVisibleRing,
  statusPill,
  textPrimaryOnSurface,
} from "../../theme/classes";
import { borderDefault } from "../../theme/shell-classes";
import { type PageWords, useTooltips } from "../tooltips";
import {
  GLYPH_BOX,
  GLYPH_VIEW_BOX,
  statusGlyphClassName,
  statusIconTestId,
  statusTone,
} from "./status-glyph";

export function StatusGlyph({
  decorative = false,
  status,
  testId = true,
}: {
  readonly decorative?: boolean;
  readonly status: string;
  readonly testId?: boolean;
}): ReactNode {
  return (
    <svg
      aria-hidden={decorative || undefined}
      aria-label={decorative ? undefined : statusText(status)}
      className={decorative ? GLYPH_BOX : statusGlyphClassName(status)}
      data-status-glyph={status}
      data-list-part="status"
      data-list-form="glyph"
      data-testid={testId ? statusIconTestId(status) : undefined}
      role={decorative ? undefined : "img"}
      viewBox={GLYPH_VIEW_BOX}
    >
      {issueRing(status, dsStrokePaper)}
    </svg>
  );
}

function TonedGlyph({ status }: { readonly status: string }): ReactNode {
  return (
    <span aria-hidden="true" className={`inline-flex shrink-0 ${statusTone(status)}`}>
      <StatusGlyph decorative status={status} />
    </span>
  );
}

export function StatusPill({
  children,
  status,
}: {
  children: ReactNode;
  status: string;
}): ReactNode {
  return (
    <ChipText marks={{ "data-list-form": "pill", "data-list-part": "status" }} tone="status">
      <span className="flex items-center gap-2">
        <TonedGlyph status={status} />
        {children}
      </span>
    </ChipText>
  );
}

export function StatusSelectPill({
  children,
  status,
}: {
  children: (label: ReactNode) => ReactNode;
  status: string;
}): ReactNode {
  return (
    <span
      className={`flex min-h-11 shrink-0 items-center rounded-full border text-sm font-semibold md:min-h-8 has-focus-visible:ring-2 ${hasFocusVisibleRing} ${borderDefault} ${statusPill.bg} ${statusPill.text}`}
      data-list-part="status"
      data-list-form="select-pill"
    >
      {children(
        <span className="flex items-center gap-2">
          <TonedGlyph status={status} />
          {statusText(status)}
        </span>
      )}
    </span>
  );
}

export function StatusDetails({
  status,
  words,
}: {
  status: string;
  words: Pick<PageWords, "issueStatusWord" | "pageChrome">;
}): ReactNode {
  return (
    <span
      className={`inline-flex min-h-5 items-center gap-1 rounded-full border border-current px-2 text-xs font-semibold ${statusTone(status)}`}
      data-list-part="status"
      data-list-form="details"
      {...words.pageChrome}
    >
      <StatusGlyph decorative status={status} />
      {words.issueStatusWord(status)}
    </span>
  );
}

export function StatusWord({
  status,
  wording,
  words,
  ...attributes
}: HTMLAttributes<HTMLSpanElement> & { status: string } & (
    | { wording: "page"; words: Pick<PageWords, "issueStatusWord"> }
    | { wording: "plain"; words?: never }
  )): ReactNode {
  return (
    <span {...attributes} data-list-part="status" data-list-form="word">
      {wording === "page" ? words.issueStatusWord(status) : statusText(status)}
    </span>
  );
}

export function StatusRail({
  elementTiming,
  status,
}: {
  elementTiming?: string;
  status: IssueStatus;
}): ReactNode {
  return (
    <span
      className={`flex flex-col items-center gap-1 text-sm font-semibold tracking-wide ${textPrimaryOnSurface}`}
      data-list-part="status"
      data-list-form="rail"
    >
      <TonedGlyph status={status} />
      <span style={{ writingMode: "vertical-rl" }} {...{ elementtiming: elementTiming }}>
        {statusLabel(status)}
      </span>
    </span>
  );
}

export function StatusBadge({ status }: { status: string }): ReactNode {
  return (
    <span
      className={`inline-flex min-h-5 items-center rounded-full px-2 font-medium ${badgeLow.bg} ${badgeLow.text}`}
      data-list-part="status"
      data-list-form="badge"
    >
      {statusText(status)}
    </span>
  );
}

export function StatusMark({
  labelled = false,
  status,
  testId,
}: {
  labelled?: boolean;
  status: string;
  testId?: string;
}): ReactNode {
  const words = statusText(status);
  const tooltips = useTooltips();
  return (
    <>
      <span
        aria-hidden="true"
        className={`inline-flex shrink-0 ${statusTone(status)}`}
        data-status={status}
        data-testid={testId}
        title={tooltips ? words : undefined}
      >
        <StatusGlyph decorative status={status} testId={false} />
      </span>
      <span className="sr-only">{labelled ? `Status: ${words}` : words}</span>
    </>
  );
}
