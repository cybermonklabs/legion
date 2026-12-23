import type { ReactNode } from "react";

import type { Actor } from "../../api/types";
import { AgentName } from "./AgentName";
import { CUT_LINE_HOST, CUT_LINE_WORDS } from "./byline-classes";
import { BylineCutsLine } from "./SessionName";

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
  children?: ReactNode;
  className: string;
  cuts: boolean;
  ink: string;
  keepsName: boolean;
  title?: string;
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
