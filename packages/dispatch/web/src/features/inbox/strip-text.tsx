import type { ReactNode } from "react";

import { TruncatedText } from "../../components/TruncatedText";

/** A wrapping line that clips every item that does not fit on its first line. It wraps upward
 *  (`flex-wrap-reverse`, packed at its foot), so a hidden line's box stands above the first line,
 *  inside the strip's own 44 px, rather than below it: a box below reached past the strip's foot,
 *  where the phone's rows count what holds still (builds Job e2e-rows-dzcwv, `inbox-phone.e2e.ts`:
 *  52 px held still beside a 44 px strip). */
export const stripTextLine = "flex h-[1lh] flex-wrap-reverse content-start overflow-hidden";

/** A sizing copy that supplies width without adding text to the label. */
export function StripMeasure({ className, text }: { className: string; text: string }): ReactNode {
  return (
    <span
      aria-hidden="true"
      className={`invisible h-0 before:content-[attr(data-strip-size)] ${className}`}
      data-strip-size={text}
    />
  );
}

const graphemes = new Intl.Segmenter();

/** A text's first grapheme, whole: an accent or an emoji is never split from its letter. */
export function firstGrapheme(text: string): string {
  return graphemes.segment(text).containing(0)?.segment ?? "";
}

/** Two invisible measurements set the minimum to the first letter plus an ellipsis and the
 *  maximum to the full text. The real text fills the grid cell without sizing it. A wrapping
 *  row packs this item at its minimum (its flex basis is its min-content, the first letter and
 *  the ellipsis), so it either draws at least a letter and an ellipsis or moves to the clipped
 *  line. Generated text keeps the measurements out of the DOM label. */
export function StripText({ children }: { children: string }): ReactNode {
  const text = children.trim();
  const separator = text.startsWith("· ") ? "· " : "";
  const word = text.slice(separator.length);
  const first = firstGrapheme(word);
  const minimum = word === first ? text : `${separator}${first}…`;
  return (
    <span className="grid max-w-max grow basis-[min-content] *:col-start-1 *:row-start-1">
      <TruncatedText className="w-0 min-w-full text-start">{children}</TruncatedText>
      <StripMeasure className="whitespace-nowrap pe-px" text={minimum} />
      <StripMeasure className="whitespace-normal [overflow-wrap:anywhere]" text={text} />
    </span>
  );
}

/** The version stays on the first line, and its separator wraps with the name. The reverse
 *  row draws the name to the left of the version without reversing the reading order.
 *  The outer grid sizes to the version alone at its minimum and to the whole label at its
 *  maximum. Optional words cannot increase the minimum. */
export function StripVersionedText({
  after = "",
  children,
  version,
}: {
  after?: string;
  children: string;
  version: string;
}): ReactNode {
  if (version === "") return <StripText>{`${children}${after}`}</StripText>;
  const versionText = version.trimStart();
  const separator = version.slice(0, version.length - versionText.length);
  const leading = (
    <span
      className={`${stripTextLine} flex-row-reverse ${after === "" ? "w-0 min-w-full" : "min-w-0 basis-[max-content]"}`}
    >
      <span className="flex max-w-max grow basis-[min-content]">
        <StripText>{children}</StripText>
        <span className="shrink-0 whitespace-pre">{separator}</span>
      </span>
      <span className="order-first shrink-0 whitespace-pre">{versionText}</span>
    </span>
  );
  return (
    <span className="grid *:col-start-1 *:row-start-1">
      {after === "" ? (
        leading
      ) : (
        <span className={`${stripTextLine} w-0 min-w-full gap-x-[0.25em]`}>
          {leading}
          <StripText>{after}</StripText>
        </span>
      )}
      <StripMeasure className="whitespace-pre pe-px" text={versionText} />
      <StripMeasure
        className="whitespace-normal pe-px [overflow-wrap:anywhere]"
        text={`${children}${version}${after}`}
      />
    </span>
  );
}
