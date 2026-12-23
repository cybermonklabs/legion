import {
  MessagePrimitive,
  type ReasoningMessagePartComponent,
  type TextMessagePartComponent,
  useAuiState,
} from "@assistant-ui/react";
import { type ReactNode, useContext, useState } from "react";

import { rumTracking } from "../../../lib/rum";
import { MarkdownBody } from "../../refs/MarkdownBody";
import { WHOLE_TEXT } from "../../refs/task-comments";
import { AGENT_IMAGES_PART, type AgentImagesData } from "../conversation";
import { TurnHoldsTheLine } from "../reasoning-body";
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
 *  `Reasoning` is: a component minted per render would remount every part. */
// Resolve references from the settled text prop in the same commit. The coalesced draft can
// still end in a partial address even when the turn's status is already complete.
// No `source` here or on the reasoning (`reasoning-body.tsx`): why a session's own turn is no
// record is the reading list's `agent-turn-text` and `agent-turn-reasoning`
// (`DISPATCH_READING_SURFACES`).
export const MarkdownText: TextMessagePartComponent = ({ text }) => {
  const running = useAuiState((state) => state.message.status?.type === "running");
  const turnHoldsTheLine = useContext(TurnHoldsTheLine);
  const draft = useFrameCoalesced(text);
  const markdown = running ? draft : text;
  return (
    <MarkdownBody
      taskComments={WHOLE_TEXT}
      elementTiming={rumTracking() && markdown.trim() !== "" ? "agent-live-content" : undefined}
      keepsPlace={!turnHoldsTheLine}
      markdown={markdown}
      preservePaintedNodes
      resolveReferences={!running}
      softBreaks="line"
      surface="agent-turn-text"
      wholeText
    />
  );
};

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

/** `MessagePrimitive.GroupedParts`' grouping: none, since a run of calls spans the turns that
 *  hold it and each call finds its run itself (`RunMemberBox`). */
const NO_GROUPS = () => null;

/** What each part of a turn the session wrote is drawn as. */
export type SessionPart = "images" | "reasoning" | "text" | "tool-call";

/** What `part` of a turn the session wrote is drawn as, in either of the turn's forms; undefined
 *  for one that draws nothing. */
export function sessionPartOf(part: {
  readonly name?: string;
  readonly type: string;
}): SessionPart | undefined {
  if (part.type === "text" || part.type === "reasoning" || part.type === "tool-call") {
    return part.type;
  }
  return part.type === "data" && part.name === AGENT_IMAGES_PART ? "images" : undefined;
}

/** The parts of a turn the session wrote, each by its type and each call by its kind: what the
 *  thread draws of the session's own turn and of a subagent's own rows. */
export function SessionTurnParts(): ReactNode {
  return (
    <MessagePrimitive.GroupedParts groupBy={NO_GROUPS} indicator="never">
      {({ part }) => {
        switch (sessionPartOf(part)) {
          case "text":
            return part.type === "text" ? <MarkdownText {...part} /> : null;
          case "reasoning":
            return part.type === "reasoning" ? <Reasoning {...part} /> : null;
          case "tool-call":
            return part.type === "tool-call" ? <ToolPart {...part} /> : null;
          case "images":
            return part.type === "data" ? (
              <ImagesPart {...part} data={part.data as AgentImagesData} />
            ) : null;
          default:
            return null;
        }
      }}
    </MessagePrimitive.GroupedParts>
  );
}
