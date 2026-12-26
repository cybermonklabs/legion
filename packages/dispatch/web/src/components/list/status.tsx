import type { HTMLAttributes, ReactNode } from "react";

import { type IssueStatus, statusLabel, statusText } from "../../features/project/board-model";
import {
  badgeLow,
  hasFocusVisibleRing,
  statusPill,
  textPrimaryOnSurface,
} from "../../theme/classes";
import { borderDefault } from "../../theme/shell-classes";
import { Pill } from "../Pill";
import type { PageWords } from "../tooltips";
import {
  GLYPH_BOX,
  GLYPH_VIEW_BOX,
  type GlyphShape,
  statusGlyphClassName,
  statusIconTestId,
  statusShapes,
  statusTone,
} from "./status-glyph";

function reactAttributes(shape: GlyphShape): Readonly<Record<string, string>> {
  return Object.fromEntries(
    Object.entries(shape.attributes).map(([name, value]) => [
      name === "class"
        ? "className"
        : name.replace(/-([a-z])/gu, (_, letter: string) => letter.toUpperCase()),
      value,
    ])
  );
}

export function StatusGlyph({
  decorative = false,
  status,
  testId = true,
}: {
  readonly decorative?: boolean;
  readonly status: string;
  readonly testId?: boolean;
}): ReactNode {
  const shapes = statusShapes(status).map((shape, index) => {
    const Shape = shape.tag;
    // biome-ignore lint/suspicious/noArrayIndexKey: a status's shapes are one fixed list in one fixed order (`statusShapes`), so the index names the same shape on every render of that status.
    return <Shape key={index} {...reactAttributes(shape)} />;
  });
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
      {shapes}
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
    <Pill
      className="gap-2 font-semibold"
      data-list-part="status"
      data-list-form="pill"
      tone="status"
    >
      <TonedGlyph status={status} />
      {children}
    </Pill>
  );
}

export function StatusOutline({
  children,
  status,
}: {
  children: ReactNode;
  status: string;
}): ReactNode {
  return (
    // biome-ignore lint/a11y/noLabelWithoutControl: the caller supplies the status select as this label's child.
    <label
      // biome-ignore lint/plugin/literal-style: INFRA-8370 R4 legacy: main's class, kept as is so the shared list parts draw nothing differently
      className={`inline-flex min-h-6 shrink-0 items-stretch gap-1 rounded-full px-2 text-xs leading-[18px] font-semibold shadow-[inset_0_0_0_1px_currentColor] ${statusTone(status)}`}
      data-list-part="status"
      data-list-form="outline"
    >
      <span className="self-center">
        <StatusGlyph decorative status={status} />
      </span>
      {children}
    </label>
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
      // biome-ignore lint/plugin/literal-style: INFRA-8370 R4 legacy: main's class, kept as is so the shared list parts draw nothing differently
      className={`flex min-h-11 shrink-0 items-center rounded-full border text-sm font-semibold uppercase tracking-wide md:min-h-8 has-focus-visible:ring-2 ${hasFocusVisibleRing} ${borderDefault} ${statusPill.bg} ${statusPill.text}`}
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
      // biome-ignore lint/plugin/literal-style: INFRA-8370 R4 legacy: main's class, kept as is so the shared list parts draw nothing differently
      className={`inline-flex items-center gap-1 rounded-full border border-current px-2 text-xs leading-[18px] font-semibold ${statusTone(status)}`}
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
      // biome-ignore lint/plugin/literal-style: INFRA-8370 R4 legacy: main's class, kept as is so the shared list parts draw nothing differently
      className={`rounded-full px-2 py-0.5 font-medium ${badgeLow.bg} ${badgeLow.text}`}
      data-list-part="status"
      data-list-form="badge"
    >
      {statusText(status)}
    </span>
  );
}

export function StatusDot({ status, testId }: { status: string; testId?: string }): ReactNode {
  const words = statusText(status);
  return (
    <>
      <span
        aria-hidden="true"
        className={`size-2 shrink-0 rounded-full bg-current ${statusTone(status)}`}
        data-list-form="dot"
        data-list-part="status"
        data-status={status}
        data-testid={testId}
        title={words}
      />
      <span className="sr-only">{words}</span>
    </>
  );
}
