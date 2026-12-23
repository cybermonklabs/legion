import { type ThreadMessage, useAuiState } from "@assistant-ui/react";
import { type CSSProperties, Fragment, memo, type ReactNode, useContext, useRef } from "react";

import { DeletedBody } from "../refs/PostMarks";
import { AGENT_EVENT_PART, type AgentEventData } from "./conversation";
import { type DispatchMarks, type DispatchMessageData, readDispatchMarks } from "./dispatch-marks";
import { useSwapWhenNear } from "./full-turns";
import { heldWords } from "./held-text";
import { eventWords, SENDER_LINE } from "./parts/event-rows";
import { heldReasoning, REASONING_BAR, REASONING_ROOT } from "./parts/reasoning";
import { SHELL_OUTPUT_GAP, type ShellOutputData, shellOutputWords } from "./parts/shell-output";
import { personPartOf, SenderLine } from "./parts/stored-message";
import { useContinuedTurn } from "./parts/tool-group";
import { HELD_CALL_LINE, HeldToolPart } from "./parts/tool-parts";
import { sessionPartOf } from "./parts/turn-parts";
import { ColumnWidth, heldLines } from "./reasoning-body";
import {
  AssistantFrame,
  BUBBLE_INSET,
  BUBBLE_WIDTH,
  CARD_INSET,
  EventFrame,
  PersonFrame,
  ReplyFrame,
  SM_LINE_PX,
  SM_PER_XS,
  type TurnKind,
  XS_LINE_PX,
} from "./turn-frames";

/**
 * The held form of a turn that has not yet come near the reader (`HeldTurn`, `full-turns.tsx`):
 * one element, the frame its full form draws (`turn-frames.tsx`), its root carrying the marks the
 * follow hook and the near watch read and `data-turn-held`. Every word the full form shows is
 * plain text, line breaks kept, each part by the routing its full form reads: the author line, an
 * answer's and a reasoning part's words without their Markdown marks (`heldWords`), the reasoning
 * muted beside a bar, each call one muted line, an event's sender and the words its row shows; no
 * per-message state, no Markdown and no control. Its text blocks say their formatting is owed
 * (`data-markdown-pending`), and its reasoning blocks that they are held (`data-markdown-held`),
 * as a held reasoning part's block does (`ReasoningBody`). A page of earlier turns lands in one
 * commit of held forms, each reading its message's parts and marks once, and each sized at the
 * height its words are estimated to take while the browser skips their layout (`heldBox`).
 */

const HELD_TEXT = "whitespace-pre-wrap [overflow-wrap:anywhere]";

/** A text the full form draws as Markdown: its words, with its formatting owed. */
function heldText(words: string, key: number): ReactNode {
  return (
    <div className={HELD_TEXT} data-markdown-pending="true" key={key}>
      {words}
    </div>
  );
}

/** How many lines `text` takes at `text-sm` in a column `width` px wide: `heldLines` counts them
 *  at `text-xs`. */
function smLines(text: string, width: number | null): number {
  return heldLines(text, width === null ? null : width / SM_PER_XS);
}

/** The width a column `width` px wide leaves inside `across` px of inset. */
function within(width: number | null, across: number): number | null {
  return width === null ? null : width - across;
}

/** A turn's parts in its held form, and the height in px they are estimated to take. */
interface HeldParts {
  readonly height: number;
  readonly parts: ReactNode[];
}

type Content = ThreadMessage["content"];

/** Each part of a turn the session wrote, held, in a column `width` px wide: a picture draws
 *  nothing, having no words. */
function heldSessionParts(content: Content, width: number | null): HeldParts {
  let height = 0;
  const parts = content.map((part, index) => {
    switch (sessionPartOf(part)) {
      case "text": {
        if (part.type !== "text") return null;
        const words = heldWords(part.text);
        height += smLines(words, width) * SM_LINE_PX;
        return heldText(words, index);
      }
      case "reasoning":
        if (part.type !== "reasoning") return null;
        height +=
          REASONING_ROOT.down +
          XS_LINE_PX * (1 + heldLines(part.text, within(width, REASONING_BAR.across)));
        return heldReasoning(part.text, index);
      case "tool-call":
        if (part.type !== "tool-call") return null;
        height += HELD_CALL_LINE.down + XS_LINE_PX;
        return (
          <HeldToolPart
            artifact={part.artifact}
            key={index}
            toolCallId={part.toolCallId}
            toolName={part.toolName}
          />
        );
      default:
        return null;
    }
  });
  return { height, parts };
}

/** A message Dispatch holds, held: its sender line and its body's words, or the line that says it
 *  was deleted. */
function heldStored(data: DispatchMessageData, key: number): ReactNode {
  return (
    <Fragment key={key}>
      <SenderLine data={data} held />
      {data.deleted === undefined ? (
        // The body's words as plain text: the reading list's `agent-turn-held`.
        heldText(heldWords(data.body), 0)
      ) : (
        <DeletedBody deleted={data.deleted} />
      )}
    </Fragment>
  );
}

/** Each part of a person's message or of a reply through Dispatch, held, in a column `width` px
 *  wide, or the line that says its Dispatch message was deleted in their place. */
function heldPersonParts(content: Content, marks: DispatchMarks, width: number | null): HeldParts {
  const stored = content.some((part) => personPartOf(part) === "stored");
  if (!stored && marks.deleted !== undefined) {
    return { height: XS_LINE_PX, parts: [<DeletedBody deleted={marks.deleted} key={0} />] };
  }
  let height = 0;
  const parts = content.map((part, index) => {
    switch (personPartOf(part)) {
      case "text": {
        if (part.type !== "text") return null;
        const words = heldWords(part.text);
        height += smLines(words, width) * SM_LINE_PX;
        return heldText(words, index);
      }
      case "stored": {
        if (part.type !== "data") return null;
        const data: DispatchMessageData = part.data;
        height +=
          (data.sender === undefined ? 0 : XS_LINE_PX) +
          (data.deleted === undefined ? smLines(data.body, width) * SM_LINE_PX : XS_LINE_PX);
        return heldStored(data, index);
      }
      case "shell": {
        if (part.type !== "data") return null;
        const data: ShellOutputData = part.data;
        const words = shellOutputWords(data);
        height += SHELL_OUTPUT_GAP.down + heldLines(words, width) * XS_LINE_PX;
        return (
          <pre
            className={`${SHELL_OUTPUT_GAP.className} font-mono text-xs ${HELD_TEXT}`}
            key={index}
          >
            {/* The command's words as plain text: the reading list's `agent-turn-held`. */}
            {words}
          </pre>
        );
      }
      default:
        return null;
    }
  });
  return { height, parts };
}

/** An event row's words, held: its sender, and the words the row shows of its body
 *  (`eventWords`). */
function heldEvent(data: AgentEventData, width: number | null): HeldParts {
  const words = eventWords(data);
  switch (data.kind) {
    case "notice":
      return {
        height: XS_LINE_PX,
        parts: [
          <p className="truncate" key={0}>
            {/* The event's words as plain text: the reading list's `agent-turn-held`. */}
            <span className="font-medium">{data.source}</span> {words}
          </p>,
        ],
      };
    case "compaction":
      return {
        height: XS_LINE_PX,
        parts: [
          <p className={`text-center text-xs font-medium ${HELD_TEXT}`} key={0}>
            {data.source}
          </p>,
        ],
      };
    default:
      return {
        height:
          CARD_INSET.down +
          XS_LINE_PX +
          (data.code ? heldLines(words, width) * XS_LINE_PX : smLines(words, width) * SM_LINE_PX),
        parts: [
          <p className={SENDER_LINE} key={0}>
            {data.source}
          </p>,
          words === "" ? null : (
            <div
              className={`${data.code ? "font-mono text-xs" : ""} ${HELD_TEXT}`}
              data-markdown-pending="true"
              key={1}
            >
              {words}
            </div>
          ),
        ],
      };
  }
}

/** A held turn's box: as tall as its words are estimated to take while the browser skips their
 *  layout far from the screen, so a page of earlier turns lands with none of theirs laid out,
 *  and as tall as its words once they are laid out, so no estimate cuts one off. */
function heldBox(height: number): CSSProperties {
  return { containIntrinsicBlockSize: `auto ${height}px`, contentVisibility: "auto" };
}

/** The data of an event turn's `agent-event` part. */
function eventDataOf(content: Content): AgentEventData | undefined {
  for (const part of content) {
    if (part.type === "data" && part.name === AGENT_EVENT_PART) return part.data;
  }
  return undefined;
}

/** A turn of `kind` that has not come near the reader, in its held form, until it comes near.
 *  It reads its message's parts and marks, which keep their objects while the message is
 *  unchanged, so a frame written to another turn draws it again no more than its list does. */
export const HeldTurn = memo(function HeldTurn({
  kind,
  turn,
}: {
  kind: TurnKind;
  turn: string;
}): ReactNode {
  const content = useAuiState((state) => state.message.content);
  const custom = useAuiState((state) => state.message.metadata.custom);
  const continued = useContinuedTurn(turn);
  const width = useContext(ColumnWidth);
  const ref = useRef<HTMLDivElement>(null);
  useSwapWhenNear(turn, ref);
  const marks = readDispatchMarks(custom);
  const inCard = within(width, CARD_INSET.across);
  switch (kind) {
    case "person": {
      const other = marks.author !== undefined;
      const held = heldPersonParts(
        content,
        marks,
        other
          ? inCard
          : within(width === null ? null : width * BUBBLE_WIDTH.share, BUBBLE_INSET.across)
      );
      return (
        <PersonFrame
          dispatchTurn={marks.dispatchTurn}
          held={{
            ref,
            style: heldBox((other ? CARD_INSET.down : BUBBLE_INSET.down) + held.height),
          }}
          other={other}
          turn={turn}
          unsaved={marks.heldSendRowKey !== undefined}
        >
          {held.parts}
        </PersonFrame>
      );
    }
    case "reply": {
      const held = heldPersonParts(content, marks, inCard);
      return (
        <ReplyFrame held={{ ref, style: heldBox(CARD_INSET.down + held.height) }} turn={turn}>
          {held.parts}
        </ReplyFrame>
      );
    }
    case "assistant": {
      const held = heldSessionParts(content, width);
      const modelLine = marks.model !== undefined && !continued;
      return (
        <AssistantFrame
          continued={continued}
          held={{ ref, style: heldBox((modelLine ? XS_LINE_PX : 0) + held.height) }}
          model={marks.model}
          turn={turn}
        >
          {held.parts}
        </AssistantFrame>
      );
    }
    default: {
      const data = eventDataOf(content);
      const held =
        data === undefined
          ? { height: 0, parts: [] }
          : heldEvent(data, within(width, CARD_INSET.across));
      return (
        <EventFrame
          continued={continued}
          held={{ ref, style: heldBox(held.height) }}
          kind={kind}
          turn={turn}
        >
          {held.parts}
        </EventFrame>
      );
    }
  }
});
