import type { HTMLAttributes, ReactNode } from "react";

import { type IssueStatus, statusLabel, statusText } from "../../features/project/board-model";
import {
  badgeLow,
  hasFocusVisibleRing,
  statusPill,
  statusPillDot,
  textPrimaryOnSurface,
} from "../../theme/classes";
import { borderDefault } from "../../theme/shell-classes";
import { Pill } from "../Pill";
import { type PageWords, usePageWords } from "../tooltips";
import {
  eachMark,
  GLYPH_BOX,
  GLYPH_VIEW_BOX,
  type GlyphShape,
  type StatusGlyphText,
  statusGlyph,
  statusGlyphClassName,
  statusTone,
} from "./status-glyph";

function reactShapes(shapes: readonly GlyphShape[]): readonly GlyphShape[] {
  return shapes.map(({ attributes, tag }) => ({
    attributes: Object.fromEntries(
      Object.entries(attributes).map(([name, value]) => [
        name.replace(/-([a-z])/gu, (_, letter: string) => letter.toUpperCase()),
        value,
      ])
    ),
    tag,
  }));
}

const REACT_SHAPES = eachMark(reactShapes);

export function StatusGlyph(
  props: { readonly status: string } | { readonly glyph: StatusGlyphText }
): ReactNode {
  const glyph = "glyph" in props ? props.glyph : statusGlyph(props.status);
  const shapes = REACT_SHAPES[glyph].map(({ attributes, tag: Shape }, index) => (
    // biome-ignore lint/suspicious/noArrayIndexKey: a mark's shapes never move, and two of them may share a tag.
    <Shape key={index} {...attributes} />
  ));
  return "glyph" in props ? (
    <svg
      aria-hidden="true"
      className={GLYPH_BOX}
      data-status-glyph={glyph}
      data-list-part="status"
      data-list-form="glyph"
      viewBox={GLYPH_VIEW_BOX}
    >
      {shapes}
    </svg>
  ) : (
    <svg
      aria-label={statusText(props.status)}
      className={statusGlyphClassName(props.status)}
      data-status-glyph={glyph}
      data-list-part="status"
      data-list-form="glyph"
      role="img"
      viewBox={GLYPH_VIEW_BOX}
    >
      {shapes}
    </svg>
  );
}

export function StatusPill({ children }: { children: ReactNode }): ReactNode {
  const page = usePageWords();
  return (
    <Pill
      // biome-ignore lint/plugin/literal-style: INFRA-8370 R4 legacy: main's class, kept as is so the shared list parts draw nothing differently
      className="gap-1.5 font-semibold tracking-wide uppercase"
      data-list-part="status"
      data-list-form="pill"
      tone="status"
    >
      {}
      <span
        aria-hidden="true"
        className={`size-1.5 rounded-full ${page === null ? statusPillDot : "bg-page-quiet"}`}
      />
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
        <StatusGlyph glyph={statusGlyph(status)} />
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
          <span
            aria-hidden="true"
            className={`hidden h-2 w-2 rounded-full sm:block ${statusPillDot}`}
          />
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
      <StatusGlyph glyph={statusGlyph(status)} />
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
      className={`text-sm font-semibold tracking-wide ${textPrimaryOnSurface}`}
      data-list-part="status"
      data-list-form="rail"
      style={{ writingMode: "vertical-rl" }}
      {...{ elementtiming: elementTiming }}
    >
      {statusLabel(status)}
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
