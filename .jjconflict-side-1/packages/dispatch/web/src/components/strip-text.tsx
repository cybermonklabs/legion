import { firstGrapheme } from "@legion/contracts/text-cut";
import type { ReactNode } from "react";

import { TruncatedText } from "./TruncatedText";

export const stripTextLine = "flex h-[1lh] flex-wrap-reverse content-start overflow-hidden";

export function StripMeasure({ className, text }: { className: string; text: string }): ReactNode {
  return (
    <span
      aria-hidden="true"
      className={`invisible h-0 before:content-[attr(data-strip-size)] ${className}`}
      data-strip-size={text}
    />
  );
}

export function StripText({ children }: { children: string }): ReactNode {
  const text = children.trim();
  const first = firstGrapheme(text);
  const minimum = text === first ? text : `${first}…`;
  return (
    <span className="grid max-w-max grow basis-[min-content] *:col-start-1 *:row-start-1">
      <TruncatedText className="w-0 min-w-full text-start">{children}</TruncatedText>
      <StripMeasure className="whitespace-nowrap pe-px" text={minimum} />
      <StripMeasure className="whitespace-normal [overflow-wrap:anywhere]" text={text} />
    </span>
  );
}
