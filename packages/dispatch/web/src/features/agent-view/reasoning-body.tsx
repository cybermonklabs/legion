import { useAuiState } from "@assistant-ui/react";
import {
  createContext,
  type ReactNode,
  useCallback,
  useContext,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { FIRST_CARDS, type NearCards, useCardNear } from "../../lib/near-cards";
import { rumTracking } from "../../lib/rum";
import { MarkdownBody } from "../refs/MarkdownBody";
import { markdownClassName } from "../refs/markdown-engine";
import { WHOLE_TEXT } from "../refs/task-comments";
import { useTurnKey } from "./dispatch-marks";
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

/** A held reasoning part's words (`ReasoningBody`): its own text, its line breaks kept, in a block
 *  that says its formatting is owed (`data-markdown-pending`), so find reaches every word and the
 *  view mounts no Markdown body for a part its reader is not near. */
function HeldReasoning({
  elementTiming,
  markdown,
}: {
  elementTiming: string | undefined;
  markdown: string;
}): ReactNode {
  return (
    <div
      className={`${markdownClassName} max-w-none whitespace-pre-wrap`}
      data-markdown-held="true"
      data-markdown-pending="true"
      {...{ elementtiming: elementTiming }}
    >
      {markdown}
    </div>
  );
}

/**
 * The words of an open reasoning part, which every reasoning element of the thread draws.
 *
 * A transcript opens every part it replays at once, a hundred and more, so a part draws its words
 * as plain text (`HeldReasoning`) until its turn comes near the reader (`useCardNear`) or is one
 * of the newest screenful, where the view places a reader who follows; only then does it mount
 * its Markdown body. A landing puts many such parts on screen at once, and their bodies grow or
 * shrink as they format, so the reader's place across that has one keeper: the part takes a hold
 * on the reader's line as its turn comes near, before the body replaces the text, and lets go at
 * the body's first formatted paint or as it leaves the page, a fold included (`ReadersLine`). The
 * follow hook keeps what is under the middle of the viewport where it stood meanwhile, and a body
 * that formats under the hold keeps no place of its own (`keepsPlace`).
 */
export function ReasoningBody({ text }: { text: string }): ReactNode {
  const running = useAuiState((state) => state.message.status?.type === "running");
  const newest = useAuiState(
    (state) => state.thread.messages.length - state.message.index <= FIRST_CARDS
  );
  const turns = useContext(NearTurns);
  const holdLine = useContext(ReadersLine);
  const turn = useTurnKey();
  const near = useCardNear(turns, turn, newest);
  const holding = useRef<(() => void) | undefined>(undefined);
  const [lineHeld, setLineHeld] = useState(false);
  useLayoutEffect(() => {
    if (near || holdLine === null) return;
    return turns.subscribe(turn, () => {
      if (holding.current !== undefined) return;
      holding.current = holdLine();
      setLineHeld(true);
    });
  }, [holdLine, near, turn, turns]);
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
  if (!near) return <HeldReasoning elementTiming={elementTiming} markdown={markdown} />;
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
