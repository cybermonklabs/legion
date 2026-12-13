import type { ReasoningAuthor } from "@legion/contracts";
import { type ReactNode, useLayoutEffect, useRef, useState } from "react";

import type { Actor, DisplayTree } from "../../../api/types";
import { pageMutedText } from "../../../theme/shell-classes";
import { useAgentText } from "../../refs/AgentName";
import { NodeGlyph } from "../NodeGlyph";
import { NodeMarks, useRowOnScreen } from "../NodeRow";
import { shortDay } from "../node-time";
import type { OutlineKind } from "../outline/node-kind-tables";
import { neutralKindMark, resolveNodeMarks } from "../outline/node-marks";
import { authorText, pageChrome } from "../page-structure";
import { RowText } from "../RowText";

export type LensTextRenderer = (text: string, tree?: DisplayTree) => ReactNode;

export const renderLensText: LensTextRenderer = (text, tree) => (
  <RowText markdown={text} {...(tree === undefined ? {} : { tree })} />
);

export function LensAttribution({
  author,
  time,
}: {
  readonly author: ReasoningAuthor | null;
  readonly time: string;
}): ReactNode {
  const names = useAgentText(author?.kind, author?.id);
  const actor: Actor | undefined =
    author === null
      ? undefined
      : { id: author.id, kind: author.kind === "person" ? "user" : "session" };
  return (
    <>
      <span data-node-author="" {...authorText}>
        {names.author(actor)}
      </span>
      {time === "" ? null : (
        <time dateTime={time} {...authorText}>
          {shortDay(time)}
        </time>
      )}
    </>
  );
}

export interface LensRowProps {
  readonly id: string;
  readonly address: string;
  readonly kind: Extract<OutlineKind, "lens" | "lens_block" | "risk" | "constraint">;
  readonly level: number;
  readonly state: string;
  readonly visibility: string;
  readonly words: ReactNode;
  readonly context?: ReactNode;
  readonly attribution?: ReactNode;
  readonly actions?: ReactNode;
  readonly focus?: boolean;
}

/** Domain-read rows keep the shared row's marks, glyphs and placement hook. Unlike the shared
 * frame's current API, they also expose the domain kind on the treeitem itself (LI-14). */
export function LensRow({
  actions,
  address,
  attribution,
  context,
  focus = false,
  id,
  kind,
  level,
  state,
  visibility,
  words,
}: LensRowProps): ReactNode {
  const element = useRef<HTMLDivElement>(null);
  const [focused, setFocused] = useState(false);
  const [actionsDrawn, setActionsDrawn] = useState(false);
  const press = useRowOnScreen(element, focused);
  const mark = neutralKindMark(kind);
  useLayoutEffect(() => {
    if (focus) element.current?.focus();
  }, [focus]);
  return (
    <div
      aria-level={level}
      className="relative grid min-w-0 grid-cols-[24px_minmax(0,1fr)] gap-x-2 pb-4 outline-none"
      data-lens-address={address}
      data-node-id={id}
      data-node-row=""
      data-node-state={state}
      data-node-type={kind === "lens_block" ? "finding" : kind}
      data-node-visibility={visibility}
      onBlur={(event) => {
        const to = event.relatedTarget;
        if (!(to instanceof Node && event.currentTarget.contains(to))) setFocused(false);
      }}
      onFocus={() => {
        setFocused(true);
        setActionsDrawn(true);
      }}
      onPointerDown={press}
      ref={element}
      role="treeitem"
      style={{ paddingInlineStart: Math.min(Math.max(level - 1, 0), 6) * 28 }}
      tabIndex={-1}
    >
      <span
        aria-hidden="true"
        className={`flex size-6 items-center justify-center ${pageMutedText}`}
      >
        <NodeGlyph token={mark.glyph} />
      </span>
      <div className="min-w-0 [overflow-wrap:anywhere]">
        <div data-node-words="" {...authorText}>
          {words}
        </div>
        <div className={`flex flex-wrap items-baseline gap-x-2 text-xs ${pageMutedText}`}>
          <span data-node-kind="" {...pageChrome}>
            {mark.word}
          </span>
          {attribution}
        </div>
        {context}
        <div className="flex flex-wrap gap-2 text-xs">
          <NodeMarks marks={resolveNodeMarks(state, visibility)} place="state-line" />
        </div>
        {/* Keep a visited control mounted so its pending or refused status stays at the node. */}
        {actionsDrawn ? (
          <div
            className={`mt-1 flex flex-wrap gap-2 ${focused ? "" : "[&_[data-lens-trigger]]:hidden"}`}
          >
            {actions}
          </div>
        ) : null}
      </div>
    </div>
  );
}
