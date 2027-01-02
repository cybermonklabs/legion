import { type ReactNode, useRef } from "react";

import { useNamedScrollers } from "./scroll-box-names";

export function ScrollingText({
  children,
  className,
  name,
  testId,
}: {
  children: ReactNode;
  className: string;
  name?: string;
  testId?: string;
}): ReactNode {
  const box = useRef<HTMLPreElement>(null);
  useNamedScrollers(box, { name, selfOnly: true });
  return (
    <pre className={className} data-testid={testId} ref={box}>
      {children}
    </pre>
  );
}
