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

function HeldTextWords({ words }: { words: string }): ReactNode {
  return (
    <div className={HELD_TEXT} data-markdown-pending="true">
      {words}
    </div>
  );
}

export function heldText(words: string, width: number | null): Held {
  return { children: <HeldTextWords words={words} />, height: smLines(words, width) * SM_LINE_PX };
}

function useThoughtSeconds(thinking: boolean): number | undefined {
  const [since] = useState(() => (thinking ? Date.now() : undefined));
  const [seconds, setSeconds] = useState<number>();
  if (!thinking && since !== undefined && seconds === undefined) {
    setSeconds(Math.max(1, Math.round((Date.now() - since) / 1000)));
  }
  return seconds;
}

export const Reasoning: ReasoningMessagePartComponent = ({ status, text }) => {
  const thinking = status.type === "running";
  const seconds = useThoughtSeconds(thinking);
  return <ReasoningRoot defaultOpen seconds={seconds} streaming={thinking} text={text} />;
};

type Part = ThreadMessage["content"][number];

export type SessionPart =
  | Extract<Part, { type: "reasoning" | "text" | "tool-call" }>
  | (Extract<Part, { type: "data" }> & { readonly data: AgentImagesData });

export function sessionPartOf(part: Part): SessionPart | undefined {
  if (part.type === "text" || part.type === "reasoning" || part.type === "tool-call") return part;
  return part.type === "data" && part.name === AGENT_IMAGES_PART ? part : undefined;
}

const SESSION_PARTS = {
  data: { by_name: { [AGENT_IMAGES_PART]: ImagesPart } },
  Reasoning,
  Text: MarkdownText,
  tools: { Fallback: ToolPart },
};

export function SessionTurnParts(): ReactNode {
  return <TurnParts components={SESSION_PARTS} draws={sessionPartOf} />;
}
