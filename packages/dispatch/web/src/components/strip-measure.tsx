import type { ReactNode } from "react";

export function StripMeasure({ className, text }: { className: string; text: string }): ReactNode {
  return (
    <span
      aria-hidden="true"
      className={`invisible h-0 before:content-[attr(data-strip-size)] ${className}`}
      data-strip-size={text}
    />
  );
}
