import {
  type ReasoningMessagePartComponent,
  type TextMessagePartComponent,
  type ThreadMessage,
  useAuiState,
} from "@assistant-ui/react";
import { useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useCallback, useContext, useState } from "react";

import { rumTracking } from "../../../lib/rum";
import { heldWords } from "../../refs/held-text";
import { cachedReferenceNames } from "../../refs/held-text-references";
import { MarkdownBody } from "../../refs/MarkdownBody";
import { WHOLE_TEXT } from "../../refs/task-comments";
import { AGENT_IMAGES_PART, type AgentImagesData } from "../conversation";
import { TurnHoldsTheLine } from "../reasoning-body";
import { HELD_TEXT, type Held, SM_LINE_PX, smLines, TurnParts } from "../turn-frames";
import { useFrameCoalesced } from "../useFrameCoalesced";
import { ImagesPart } from "./image";
import { ReasoningRoot } from "./reasoning";
import { ToolPart } from "./tool-parts";

/** A text part of a turn the session wrote, rendered as Markdown - re-parsed as the streamed
 *  text grows, so a heading or a list formats the moment its syntax closes; until then the
 *  partial syntax reads as the literal characters, at the surrounding text's size. A single
 *  newline is a line break here (`softBreaks="line"`): a model's prose puts its lines on lines
 *  rather than hard-wrapping a paragraph, and the document reading (one paragraph, joined by
 *  spaces) made `First, check the config.\nThen, verify the credentials.` one run-on line. Each
 *  re-parse reads the whole turn so far (about 3.6 ms per KB), so the text is read once per
 *  animation frame (`useFrameCoalesced`) rather than once per delta: the publisher sends at most
 *  ten snapshots a second, and a frame is the most anyone can see anyway. A module constant, as
 *  `Reasoning` is: a component minted per render would remount every part.
 *
 *  Drawn as its turn swaps from its held form, under the hold the swap handed over
 *  (`TurnHoldsTheLine`), it draws its held words in their place until its body has formatted, and
 *  only then its body: a body whose parse is owed holds its raw Markdown, its line breaks dropped
 *  and its marks shown, so the words would reflow twice under the reader's line. */
// Resolve references from the settled text prop in the same commit. The coalesced draft can
// still end in a partial address even when the turn's status is already complete.
// No `source` here or on the reasoning (`reasoning-body.tsx`): why a session's own turn is no
// record is the reading list's `agent-turn-text` and `agent-turn-reasoning`
// (`DISPATCH_READING_SURFACES`).
export const MarkdownText: TextMessagePartComponent = ({ text }) => {
  const running = useAuiState((state) => state.message.status?.type === "running");
  const turnHoldsTheLine = useContext(TurnHoldsTheLine);
  const client = useQueryClient();
  const [swapped] = useState(turnHoldsTheLine && !running);
  const [formatted, setFormatted] = useState(!swapped);
  const showBody = useCallback(() => setFormatted(true), []);
  const draft = useFrameCoalesced(text);
  const markdown = running ? draft : text;
  const body = (
    <MarkdownBody
      taskComments={WHOLE_TEXT}
      elementTiming={rumTracking() && markdown.trim() !== "" ? "agent-live-content" : undefined}
      keepsPlace={!turnHoldsTheLine}
      markdown={markdown}
      onPaintFailed={formatted ? undefined : showBody}
      onRendered={formatted ? undefined : showBody}
      preservePaintedNodes
      resolveReferences={!running}
      softBreaks="line"
      surface="agent-turn-text"
      wholeText
    />
  );
  if (!swapped) return body;
  return (
    <>
      {formatted ? null : (
        <HeldTextWords words={heldWords(markdown, cachedReferenceNames(client))} />
      )}
      <div hidden={!formatted}>{body}</div>
    </>
  );
};

/** A text part's words without their Markdown marks as its held form draws them, plain text with
 *  its formatting owed: one element for both its forms, so the swap moves none of its words. */
function HeldTextWords({ words }: { words: string }): ReactNode {
  return (
    <div className={HELD_TEXT} data-markdown-pending="true">
      {words}
    </div>
  );
}

/** A text part, `words` without their Markdown marks, in its turn's held form: plain text at
 *  `text-sm` in a column `width` px wide, with its formatting owed. */
export function heldText(words: string, width: number | null): Held {
  return { height: smLines(words, width) * SM_LINE_PX, node: <HeldTextWords words={words} /> };
}

/** How long this view watched a reasoning part stream, in whole seconds and at least one: from
 *  the render that first drew it streaming to the first that drew it done. No frame carries how
 *  long a session thought, so it is undefined while the part streams and for a part already done
 *  when the view first drew it, as on a replayed or fetched turn. */
function useThoughtSeconds(thinking: boolean): number | undefined {
  const [since] = useState(() => (thinking ? Date.now() : undefined));
  const [seconds, setSeconds] = useState<number>();
  if (!thinking && since !== undefined && seconds === undefined) {
    setSeconds(Math.max(1, Math.round((Date.now() - since) / 1000)));
  }
  return seconds;
}

/** A turn's reasoning through the copied reasoning element (`ReasoningRoot`), open from its first
 *  draw however the view came on it, so a reader sees what the session thought with no press:
 *  only the reader's press folds it, and their next press opens it. Its words are
 *  `ReasoningBody`'s. */
export const Reasoning: ReasoningMessagePartComponent = ({ status, text }) => {
  const thinking = status.type === "running";
  const seconds = useThoughtSeconds(thinking);
  return <ReasoningRoot defaultOpen seconds={seconds} streaming={thinking} text={text} />;
};

type Part = ThreadMessage["content"][number];

/** A part of a turn the session wrote that the turn draws: its words, its reasoning, a call, or
 *  its pictures. */
export type SessionPart =
  | Extract<Part, { type: "reasoning" | "text" | "tool-call" }>
  | (Extract<Part, { type: "data" }> & { readonly data: AgentImagesData });

/** `part` of a turn the session wrote where the turn draws it, in either of its forms; undefined
 *  for one that draws nothing. */
export function sessionPartOf(part: Part): SessionPart | undefined {
  if (part.type === "text" || part.type === "reasoning" || part.type === "tool-call") return part;
  return part.type === "data" && part.name === AGENT_IMAGES_PART ? part : undefined;
}

/** A module constant, as `EVENT_PARTS` is: the components a session's turn draws its parts with,
 *  each call by its kind (`ToolPart`). */
const SESSION_PARTS = {
  data: { by_name: { [AGENT_IMAGES_PART]: ImagesPart } },
  Reasoning,
  Text: MarkdownText,
  tools: { Fallback: ToolPart },
};

/** The parts of a turn the session wrote that `sessionPartOf` draws: what the thread draws of the
 *  session's own turn and of a subagent's own rows. */
export function SessionTurnParts(): ReactNode {
  return <TurnParts components={SESSION_PARTS} draws={sessionPartOf} />;
}
