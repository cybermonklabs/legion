import { type ReactNode, useRef } from "react";

import { useNamedScrollers } from "./scroll-box-names";

/**
 * Words in a `<pre>` of their own that holds no control and scrolls its own content once the text
 * runs past it (`className` gives it the overflow). Firefox makes a box that scrolls a Tab stop
 * of its own, holding controls or not, and Chromium and WebKit do so for one that holds no
 * control, so the box is named while its text runs past it (`useNamedScrollers`): by `name`
 * where one is given, else by what it scrolls, a code block.
 */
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
