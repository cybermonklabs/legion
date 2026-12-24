import type { ReactNode } from "react";

export function TruncatedText({
  children,
  className = "",
  elementTiming,
  title,
}: {
  children: ReactNode;
  className?: string;
  elementTiming?: string | undefined;
  title?: string;
}): ReactNode {
  return (
    <span className={`truncate ${className}`} title={title} {...{ elementtiming: elementTiming }}>
      {children}
    </span>
  );
}
