import { firstGrapheme, stepCharacters } from "@legion/contracts/text-cut";
import { CardHeaderIssueTitle } from "@legion/design/compositions";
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

export function StripText({
  children,
  className = "",
  cutAtWord = false,
}: {
  children: string;
  className?: string;
  cutAtWord?: boolean;
}): ReactNode {
  const text = children.trim();
  const first = firstGrapheme(text);
  const minimum = text === first ? text : `${first}…`;
  return (
    <span
      className={`grid max-w-max grow basis-[min-content] *:col-start-1 *:row-start-1 ${cutAtWord ? "font-medium" : ""} ${className}`}
    >
      {cutAtWord ? (
        <span className="flex w-0 min-w-full">
          <CardHeaderIssueTitle title={text} />
        </span>
      ) : (
        <TruncatedText className="w-0 min-w-full text-start">{children}</TruncatedText>
      )}
      <StripMeasure className="whitespace-nowrap pe-px" text={minimum} />
      <StripMeasure className="whitespace-normal [overflow-wrap:anywhere]" text={text} />
    </span>
  );
}

export const stripTitleWidth = "w-0 min-w-full!";

export function stripPrefix(label: string): string {
  return `${label.slice(0, stepCharacters(label, 0, 3))}…`;
}

export function StripTitle({
  children,
  floor,
  weight = "font-semibold",
}: {
  children: ReactNode;
  floor: string;
  weight?: string;
}): ReactNode {
  return (
    <span className="grid min-w-0 grow items-center *:col-start-1 *:row-start-1">
      {children}
      <StripMeasure
        className={`whitespace-nowrap pe-px text-sm ${weight}`}
        text={`${firstGrapheme(floor)}…`}
      />
      <StripMeasure
        className={`whitespace-normal pe-px text-sm [overflow-wrap:anywhere] ${weight}`}
        text={floor}
      />
    </span>
  );
}
