import type { ReactNode, Ref } from "react";

import { INBOX_OPEN_TEXT_BOX_ATTRIBUTE } from "../lib/inbox-open-end";

export function InboxOpenTextBox({
  attributes,
  children,
  className,
  element,
  identifier,
  ref,
  shows,
}: {
  attributes?: Readonly<Record<string, string | undefined>>;
  children: ReactNode;
  className?: string;
  element?: "div";
  identifier: string;
  ref?: Ref<HTMLSpanElement>;
  shows?: readonly string[];
}): ReactNode {
  const key = shows === undefined ? undefined : [identifier, ...shows].join("\0");
  const tags = { [INBOX_OPEN_TEXT_BOX_ATTRIBUTE]: "", elementtiming: identifier };
  return element === "div" ? (
    <div className={className} key={key} {...attributes} {...tags}>
      {children}
    </div>
  ) : (
    <span className={className} key={key} ref={ref} {...attributes} {...tags}>
      {children}
    </span>
  );
}
