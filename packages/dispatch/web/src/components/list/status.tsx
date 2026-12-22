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

/** A shape's attributes by the names React takes them by: `stroke-width` as `strokeWidth`, and
 *  `class` as `className`. */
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

/** A status's rings icon (`status-glyph.ts`), 16 px square: the mark every issue status draws,
 *  the same markup as `statusGlyphElement` builds, apart from its `data-list-form`. By default an
 *  image named by the status's words, in the status's colour. `decorative` is for a place whose
 *  words beside it say the status already - a status pill, the issue page's Details row, the
 *  icon of its Status row: the icon is hidden from assistive technology and takes its slot's
 *  colour, which a pill sets to the status's own (`TonedGlyph`). `testId={false}` is for an icon
 *  that stands for no issue's status - the Status row's label - so a row that finds a status by
 *  its test id never reads it. */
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

/** A decorative rings icon in its status's colour, inside a slot of another colour - a pill's
 *  or a column heading's ink - so work in progress reads yellow there as it does on a
 *  reference. The words beside it say the status, so the whole slot is hidden from assistive
 *  technology. */
function TonedGlyph({ status }: { readonly status: string }): ReactNode {
  return (
    <span aria-hidden="true" className={`inline-flex shrink-0 ${statusTone(status)}`}>
      <StatusGlyph decorative status={status} />
    </span>
  );
}

/** A status as a pill: its rings icon in the status's colour and the words beside it, which say
 *  the status, so the icon is decorative. `status` is the status the words name; `children` the
 *  words a caller draws, in its own vocabulary and cut as its row needs. */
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

/** The page's outlined status pill, with its status select filling the box beside the shape. */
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

/** The status select's pill and trigger words; the caller keeps its picker and writes. */
export function StatusSelectPill({
  children,
  status,
}: {
  children: (label: ReactNode) => ReactNode;
  status: string;
}): ReactNode {
  return (
    <span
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

/** The Details row's read-only status, in the page's words. */
export function StatusDetails({
  status,
  words,
}: {
  status: string;
  words: Pick<PageWords, "issueStatusWord" | "pageChrome">;
}): ReactNode {
  return (
    <span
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

/** One status as words, keeping the host's attributes and its page or plain vocabulary. */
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

/** A collapsed board column's vertical status words, with its rings icon above them. */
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

/** A search hit's owner status badge. */
export function StatusBadge({ status }: { status: string }): ReactNode {
  return (
    <span
      className={`rounded-full px-2 py-0.5 font-medium ${badgeLow.bg} ${badgeLow.text}`}
      data-list-part="status"
      data-list-form="badge"
    >
      {statusText(status)}
    </span>
  );
}

/** A compact status mark beside an issue key and title. */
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
