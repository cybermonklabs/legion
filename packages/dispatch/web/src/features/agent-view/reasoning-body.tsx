import {
  createContext,
  type ReactNode,
  useCallback,
  useContext,
  useDeferredValue,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { type NearCards, useCardNear } from "../../lib/near-cards";
import { rumTracking } from "../../lib/rum";
import { MarkdownBody } from "../refs/MarkdownBody";
import { markdownClassName } from "../refs/markdown-engine";
import { WHOLE_TEXT } from "../refs/task-comments";
import { useFrameCoalesced } from "./useFrameCoalesced";

/** The turns of the transcript near the reader (`useNearCards`); a view that watches nothing, as
 *  outside a thread, holds nothing. */
export const NearTurns = createContext<NearCards>({
  keep: () => {},
  near: () => true,
  subscribe: () => () => {},
  watches: false,
});

/** Holds the reader's line while parts near them change height (`useLiveFollow`'s `holdLine`);
 *  null outside a thread, which holds no place. */
export const ReadersLine = createContext<(() => () => void) | null>(null);

/** What a reasoning part reads of the turn it is drawn in, which the turn already holds: the key
 *  the nearness and the follow hook know it by, whether the session still writes it, and whether
 *  it is one of the newest screenful (`FIRST_CARDS`), which is never held. A part reads it here
 *  rather than through selectors of its own, since a replay draws a hundred and more parts. */
export interface ReasoningTurnFacts {
  readonly newest: boolean;
  readonly running: boolean;
  readonly turn: string;
}

/** The turn a part is drawn in (`ReasoningTurnFacts`); outside a turn, a part is never held. */
export const ReasoningTurn = createContext<ReasoningTurnFacts>({
  newest: true,
  running: false,
  turn: "",
});

/** How many characters a line of a held block holds in the live view's column, as estimated:
 *  `heldLines`' one guess at a width the block has not been drawn at yet. */
const HELD_LINE_CHARS = 95;

/** How many lines a held block takes while the browser skips its layout (`content-visibility:
 *  auto`), until it has drawn the block once and keeps the drawn height instead: one for each of
 *  the text's lines, a final line break drawing none, and one more for each wrap of a long line.
 *  A block far from the screen then costs no layout of its words, and the transcript's height
 *  stays near what drawing them would give. */
export function heldLines(text: string): number {
  const lines = (text.endsWith("\n") ? text.slice(0, -1) : text).split("\n");
  let count = 0;
  for (const line of lines) count += Math.max(1, Math.ceil(line.length / HELD_LINE_CHARS));
  return count;
}

/** A held part's words, drawn in a render deferred after the commit that mounts them, so the
 *  commit that draws a page of earlier turns carries none of their text to lay out. A near part
 *  draws none of these, so its frames during a stream run no deferred render. */
function DeferredWords({ text }: { text: string }): string {
  return useDeferredValue(text, "");
}

/**
 * The words of an open reasoning part, which every reasoning element of the thread draws.
 *
 * A transcript opens every part it replays at once, a hundred and more, so a part draws its words
 * as plain text, line breaks kept, in a block that says its formatting is owed
 * (`data-markdown-pending`, `data-markdown-held`), until its turn comes near the reader
 * (`useCardNear`) or is one of the newest screenful, where the view places a reader who follows;
 * only then does it mount its Markdown body. A part that mounts held draws its words after its
 * mounting commit (`DeferredWords`), and the browser lays them out only as the block nears the
 * screen (`heldLines`): a held part on the screen at its first draw shows its toggle over an
 * empty block until that render commits, and the newest turns are never held. A landing
 * puts many held parts on screen at once, and their bodies grow or shrink as they format, so the
 * reader's place across that has one keeper: the part takes a hold on the reader's line as its
 * turn comes near (`useCardNear`'s `comingNear`), before the body replaces the text, and lets go
 * at the body's first formatted paint or as it leaves the page, a fold included
 * (`ReadersLine`). The follow hook keeps what is under the middle of the viewport where it stood
 * meanwhile, and a body that formats under the hold keeps no place of its own (`keepsPlace`).
 */
export function ReasoningBody({ text }: { text: string }): ReactNode {
  const { newest, running, turn } = useContext(ReasoningTurn);
  const turns = useContext(NearTurns);
  const holdLine = useContext(ReadersLine);
  const holding = useRef<(() => void) | undefined>(undefined);
  const [lineHeld, setLineHeld] = useState(false);
  const near = useCardNear(turns, turn, newest, () => {
    if (holding.current !== undefined || holdLine === null) return;
    holding.current = holdLine();
    setLineHeld(true);
  });
  const letGo = useCallback(() => {
    const release = holding.current;
    holding.current = undefined;
    // After the paint's own mutations, which the follow hook answers in a microtask of its own.
    if (release !== undefined) queueMicrotask(release);
  }, []);
  useLayoutEffect(() => () => holding.current?.(), []);
  const draft = useFrameCoalesced(text);
  const markdown = running ? draft : text;
  const elementTiming = rumTracking() && markdown.trim() !== "" ? "agent-live-content" : undefined;
  if (!near) {
    return (
      <div
        className={`${markdownClassName} max-w-none whitespace-pre-wrap`}
        data-markdown-held="true"
        data-markdown-pending="true"
        {...{ elementtiming: elementTiming }}
        style={{
          containIntrinsicBlockSize: `auto ${heldLines(markdown)}lh`,
          contentVisibility: "auto",
        }}
      >
        <DeferredWords text={markdown} />
      </div>
    );
  }
  return (
    // A body that shows its own text, as while the worker parses it, keeps its line breaks as
    // the held block did, so the part reflows once, when the parse lands.
    <div className="[&>[data-markdown-source]]:whitespace-pre-wrap">
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        elementTiming={elementTiming}
        keepsPlace={!lineHeld}
        markdown={markdown}
        onRendered={letGo}
        preservePaintedNodes
        resolveReferences={!running}
        softBreaks="line"
        surface="agent-turn-reasoning"
        wholeText
      />
    </div>
  );
}
