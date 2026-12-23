import type { ReactNode, Ref } from "react";

import { INBOX_OPEN_TEXT_BOX_ATTRIBUTE } from "../lib/inbox-open-end";

/**
 * The box an owner draws its words in inside a link or a control of an Inbox result, tagged with
 * its `identifier` (`useInboxOpenElementTiming`): Chromium times the box's own paint, and the open
 * reads it as a text box of its own (`INBOX_OPEN_TEXT_BOX_ATTRIBUTE`). It is built again for a new
 * identifier and for each change of what it `shows`, so the paint timed is of what it shows now.
 */
export function InboxOpenTextBox({
  attributes,
  children,
  className,
  element,
  identifier,
  ref,
  shows,
}: {
  /** The box's further attributes, set before its tags; one that is undefined is not set. */
  attributes?: Readonly<Record<string, string | undefined>>;
  children: ReactNode;
  className?: string;
  /** A `div` where the owner's line is a block; a `span` otherwise. */
  element?: "div";
  identifier: string;
  /** The `span` box, for an owner that watches it. */
  ref?: Ref<HTMLSpanElement>;
  /** What the box shows; undefined where its owner builds it again itself. */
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
