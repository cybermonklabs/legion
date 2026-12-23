import type { ReactNode } from "react";

import type { Actor } from "../../api/types";
import { AgentName } from "./AgentName";
import { CUT_LINE_HOST, CUT_LINE_WORDS } from "./byline-classes";
import { BylineCutsLine } from "./SessionName";

/**
 * A session's byline on its host's one line: the host's `words`, then the session's name. Inside
 * an Inbox result the name is a box the line's ellipsis cannot cut, so the host cuts the line
 * (`cuts`) as a row whose name cuts itself (`CUT_LINE_HOST`): the words keep their width
 * (`CUT_LINE_WORDS`), and the name's box draws the ellipsis (`BylineCutsLine`) in the host's
 * `ink`. The host draws what follows the name (`children`), its words in a part the row gives up
 * first (`BYLINE_TAIL_ATTRIBUTE`).
 */
export function CutByline({
  actor,
  children,
  className,
  cuts,
  ink,
  keepsName,
  title,
  words,
}: {
  actor: Actor;
  /** What follows the name on the line. */
  children?: ReactNode;
  /** The host's own classes, which the row's and the ink's follow where the line is cut. */
  className: string;
  /** Whether the host cuts the line. Drawn here either way, the host keeps its element when its
   *  result is selected. */
  cuts: boolean;
  /** The ink of the host's words (`CUT_LINE_INK_*`), which the name's ellipsis takes. */
  ink: string;
  /** Whether the name keeps its elements when the line starts to cut; where it does not, the
   *  plain line draws the name bare and the cut line builds it again. */
  keepsName: boolean;
  title?: string;
  /** The host's words before the name, with their trailing space. */
  words: string;
}): ReactNode {
  const name = <AgentName actor={actor} inline />;
  return (
    <span className={cuts ? `${className} ${CUT_LINE_HOST} ${ink}` : className} title={title}>
      {cuts ? <span className={CUT_LINE_WORDS}>{words}</span> : words}
      {cuts || keepsName ? <BylineCutsLine value={cuts}>{name}</BylineCutsLine> : name}
      {children}
    </span>
  );
}
