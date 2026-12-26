import type { ReactNode } from "react";

import { textMutedOnCanvas } from "../../theme/classes";
import type { Coverage } from "./overview-shape";

const SENTENCE = /(?<=[.!?])\s+(?=[A-Z0-9])/;

/**
 * One figure, as the server's claim for it allows.
 *
 * An unknown claim shows "Unknown" and its reason, and nothing of the figure: no number, no
 * time, no empty-list text. A partial or complete claim shows the figure alone, because the
 * page states each gap once, in the line under its cards. A figure with no value shows nothing
 * of itself either: a missing value is never rendered as a zero.
 *
 * `quiet` is for a figure another part of the page already states; it shows nothing at all for
 * an unknown claim rather than repeating the reason once per row.
 */
export function Claimed<T>({
  block = false,
  children,
  claim,
  figure,
  quiet = false,
  value,
}: {
  block?: boolean;
  children: (value: T) => ReactNode;
  claim: Coverage;
  figure: string;
  quiet?: boolean;
  value: T | null | undefined;
}): ReactNode {
  const Element = block ? "div" : "span";
  if (claim.state === "unknown" || value === null || value === undefined) {
    if (quiet) return null;
    return (
      <Element data-claim="unknown" data-figure={figure}>
        Unknown
        {claim.detail !== null && <span className={textMutedOnCanvas}> {claim.detail}</span>}
      </Element>
    );
  }
  return (
    <Element data-claim={claim.state} data-figure={figure} data-quiet={quiet || undefined}>
      {children(value)}
    </Element>
  );
}

/**
 * The gap sentences of the page's partial claims, each once and in page order. A sentence an
 * unknown figure already gives as its reason, where it stands, is left out.
 */
export function pageGaps(claims: readonly Coverage[]): string[] {
  const said = new Set(
    claims.flatMap(({ detail, state }) => (state === "unknown" && detail ? detail.split(SENTENCE) : []))
  );
  const gaps: string[] = [];
  for (const { detail, state } of claims) {
    if (state !== "partial" || detail === null) continue;
    for (const text of detail.split(SENTENCE)) {
      if (!said.has(text) && !gaps.includes(text)) gaps.push(text);
    }
  }
  return gaps;
}

/**
 * The sentences of one partial claim's gap that the page's line of gaps does not already
 * carry, for a figure that states its own gap in its own card: one figure, one place.
 */
export function unsaidGaps(claim: Coverage, said: readonly string[]): string[] {
  if (claim.state !== "partial" || claim.detail === null) return [];
  return claim.detail.split(SENTENCE).filter((text) => !said.includes(text));
}

/** The one line under the cards that states each gap of the page's partial figures once. */
export function Gaps({ claims }: { claims: readonly Coverage[] }): ReactNode {
  const gaps = pageGaps(claims);
  if (gaps.length === 0) return null;
  return (
    <p className={`mt-3 text-sm ${textMutedOnCanvas}`} data-gaps={gaps.length}>
      {gaps.join(" ")}
    </p>
  );
}
