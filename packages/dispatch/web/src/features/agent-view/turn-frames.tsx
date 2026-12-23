import type { ThreadMessage } from "@assistant-ui/react";
import {
  type CSSProperties,
  createContext,
  type ReactNode,
  type RefObject,
  useContext,
} from "react";

import { ROW_MARKER } from "../../components/row-marker";
import { TruncatedText } from "../../components/TruncatedText";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  card,
  surfaceMutedBg,
  textPrimaryOnCanvas,
} from "../../theme/shell-classes";
import { AGENT_EVENT_PART, type AgentEventData, type AgentEventKind } from "./conversation";
import { readDispatchMarks } from "./dispatch-marks";
import { RunMemberBox } from "./parts/tool-group";
import { turnMember } from "./thread-runs";

/**
 * The frame of each kind of turn, which a turn's full form and its held form both draw in
 * (`HeldTurn`), so the two share their classes, test ids and markers and the swap from one to
 * the other changes only what stands inside the frame. The held form passes its root's ref and
 * box (`HeldRoot`), and its root carries `data-turn-held`.
 */

/** What a turn is drawn as: a person's message, the session's reply through Dispatch, a turn the
 *  session wrote, or an event row of its kind. */
export type TurnKind = "assistant" | "person" | "reply" | AgentEventKind;

/** The kind of `message`'s turn, or undefined for a role the thread draws nothing of. A runtime
 *  event or a Pi card keeps the wire's v1 user role; what marks one is its `agent-event` data part
 *  (`toThreadMessages`), whose kind sets the row it draws as. */
export function turnKindOf(
  message: Pick<ThreadMessage, "content" | "metadata" | "role">
): TurnKind | undefined {
  if (message.role === "user") {
    for (const part of message.content) {
      if (part.type === "data" && part.name === AGENT_EVENT_PART) {
        const data: AgentEventData = part.data;
        return data.kind;
      }
    }
    return "person";
  }
  if (message.role === "assistant") {
    return readDispatchMarks(message.metadata.custom).dispatch === true ? "reply" : "assistant";
  }
  return undefined;
}

/** A class and the px it adds on each axis, for a held turn's estimate of its own height. */
export interface Inset {
  readonly className: string;
  readonly across: number;
  readonly down: number;
}

/** The line height of `text-sm` and of `text-xs`, and the size of `text-sm` against that of
 *  `text-xs`, which a held turn's estimate counts lines by. */
export const SM_LINE_PX = 20;
export const XS_LINE_PX = 16;
export const SM_PER_XS = 14 / 12;

/** A delivered card's padding and border. */
export const CARD_INSET: Inset = {
  across: 2 * (12 + 1),
  className: "border px-3 py-2",
  down: 2 * (8 + 1),
};

/** The card a message delivered to the agent is drawn in: an Envoy card's event row, and a row
 *  Dispatch's stored message draws under its sender, which keeps its own gap above. */
export const DELIVERED_CARD = `min-w-0 rounded-lg ${CARD_INSET.className} text-sm ${card} ${borderDefault} ${textPrimaryOnCanvas}`;

/** Each kind of event row's frame: a delivered message is a card, a notice a muted line, and a
 *  compaction's divider draws its own rule. */
export const EVENT_ROW: Readonly<Record<AgentEventKind, string>> = {
  compaction: "mt-4 min-w-0",
  delivered: `mt-4 ${DELIVERED_CARD}`,
  notice: `mt-2 min-w-0 text-xs ${textMutedOnCanvas}`,
};

/** A person's bubble's padding, and the share of the column the bubble takes at most. */
export const BUBBLE_INSET: Inset = { across: 2 * 12, className: "px-3 py-2", down: 2 * 8 };
export const BUBBLE_WIDTH = { className: "max-w-[80%]", share: 0.8 } as const;

/** The bubble a person's own message is drawn in. */
export const PERSON_BUBBLE = `${BUBBLE_WIDTH.className} rounded-xl ${BUBBLE_INSET.className} text-sm ${surfaceMutedBg} ${textPrimaryOnCanvas}`;

/** The line that names the model a turn was written by. */
export const MODEL_LINE = `mb-1 truncate text-xs ${textMutedOnCanvas}`;

/** What the held form adds to its turn's frame: its root's ref, and the box its words are held
 *  in. */
export interface HeldRoot {
  readonly ref: RefObject<HTMLDivElement | null>;
  readonly style: CSSProperties;
}

/** The element of a full turn's frame, which its full form watches for its bodies' formatting
 *  (`FullTurn`); null outside one. */
export const TurnRoot = createContext<RefObject<HTMLDivElement | null> | null>(null);

function useRootProps(held: HeldRoot | undefined) {
  const fullRoot = useContext(TurnRoot);
  return held === undefined
    ? { ref: fullRoot ?? undefined }
    : { "data-turn-held": "", ref: held.ref, style: held.style };
}

/** A person's message: theirs at the right in a bubble, another's in a delivered card, under the
 *  sender line its stored part draws. A Send not saved yet (`unsaved`) is a row of its own, its
 *  bubble faded. `after` stands under the bubble. */
export function PersonFrame({
  after,
  children,
  dispatchTurn,
  held,
  other,
  turn,
  unsaved,
}: {
  after?: ReactNode;
  children: ReactNode;
  dispatchTurn: string | undefined;
  held?: HeldRoot;
  other: boolean;
  turn: string;
  unsaved: boolean;
}): ReactNode {
  const root = useRootProps(held);
  return (
    <div
      className={other ? "mt-4" : "mt-4 flex flex-col items-end gap-1"}
      data-agent-turn={other ? undefined : "user"}
      data-dispatch-turn={dispatchTurn}
      data-message-id={turn}
      // A held row is not yet saved, whatever stored message it names (`browser-timings.ts`).
      data-send-held={unsaved ? "" : undefined}
      data-testid={
        unsaved ? "agent-send-held" : other ? "agent-message-other" : "agent-message-user"
      }
      {...(unsaved ? ROW_MARKER : {})}
      {...root}
    >
      <div className={other ? DELIVERED_CARD : `${PERSON_BUBBLE}${unsaved ? " opacity-80" : ""}`}>
        {children}
      </div>
      {after}
    </div>
  );
}

/** The session's own reply through Dispatch, in a delivered card. */
export function ReplyFrame({
  children,
  held,
  turn,
}: {
  children: ReactNode;
  held?: HeldRoot;
  turn: string;
}): ReactNode {
  const root = useRootProps(held);
  return (
    <div className="mt-4" data-message-id={turn} data-testid="agent-dispatch-reply" {...root}>
      <div className={DELIVERED_CARD}>{children}</div>
    </div>
  );
}

/** A turn the session wrote, under the line that names its model. A turn that carries on a run of
 *  calls (`continued`) draws inside the run's block: no gap or model of its own, so a folded run
 *  stays one line (`thread-runs.ts`). */
export function AssistantFrame({
  children,
  continued,
  held,
  model,
  turn,
}: {
  children: ReactNode;
  continued: boolean;
  held?: HeldRoot;
  model: string | undefined;
  turn: string;
}): ReactNode {
  const root = useRootProps(held);
  return (
    <div
      className={`${continued ? "" : "mt-4"} text-sm ${textPrimaryOnCanvas}`}
      data-agent-turn="assistant"
      data-message-id={turn}
      data-testid="agent-message-assistant"
      {...root}
    >
      {model === undefined || continued ? null : (
        <p
          className={MODEL_LINE}
          data-testid={held === undefined ? "agent-message-model" : undefined}
          title={model}
        >
          <TruncatedText>{model}</TruncatedText>
        </p>
      )}
      {children}
    </div>
  );
}

/** An event row of its kind, in its run's box where it is a member of one: a notice that a run of
 *  subagent calls holds (`continued`) draws in the run's box, with no gap of its own above it. */
export function EventFrame({
  children,
  continued,
  held,
  kind,
  turn,
}: {
  children: ReactNode;
  continued: boolean;
  held?: HeldRoot;
  kind: AgentEventKind;
  turn: string;
}): ReactNode {
  const root = useRootProps(held);
  return (
    <div
      className={continued ? `min-w-0 text-xs ${textMutedOnCanvas}` : EVENT_ROW[kind]}
      data-event-kind={kind}
      data-message-id={turn}
      data-testid="agent-message-event"
      {...root}
    >
      <RunMemberBox member={turnMember(turn)}>{children}</RunMemberBox>
    </div>
  );
}
