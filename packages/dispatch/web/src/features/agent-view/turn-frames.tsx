import { MessagePrimitive, type ThreadMessage, useAuiState } from "@assistant-ui/react";
import {
  type ComponentProps,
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
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { PendingSendLabel, PendingSendStatus } from "../conversation/PendingSendTurn";
import type { SessionSends } from "../conversation/useSessionSends";
import { AGENT_EVENT_PART, type AgentEventData, type AgentEventKind } from "./conversation";
import { readDispatchMarks } from "./dispatch-marks";
import { RunMemberBox } from "./parts/tool-group";
import { TURN_PART_ATTRIBUTE } from "./readers-line";
import { turnMember } from "./thread-runs";

export type TurnKind = "assistant" | "person" | "reply" | AgentEventKind;

export function eventDataOf(content: ThreadMessage["content"]): AgentEventData | undefined {
  for (const part of content) {
    if (part.type === "data" && part.name === AGENT_EVENT_PART) return part.data;
  }
  return undefined;
}

export function turnKindOf(
  message: Pick<ThreadMessage, "content" | "metadata" | "role">
): TurnKind | undefined {
  if (message.role === "user") return eventDataOf(message.content)?.kind ?? "person";
  if (message.role === "assistant") {
    return readDispatchMarks(message.metadata.custom).dispatch === true ? "reply" : "assistant";
  }
  return undefined;
}

export function TurnPart({ children, index }: { children: ReactNode; index: number }): ReactNode {
  return <div {...{ [TURN_PART_ATTRIBUTE]: index }}>{children}</div>;
}

export function TurnParts({
  components,
  draws,
}: {
  components: ComponentProps<typeof MessagePrimitive.PartByIndex>["components"];
  draws: (part: ThreadMessage["content"][number]) => unknown;
}): ReactNode {
  const content = useAuiState((state) => state.message.content);
  return content.map((part, index) =>
    draws(part) === undefined ? null : (
      <TurnPart index={index} key={index}>
        <MessagePrimitive.PartByIndex components={components} index={index} />
      </TurnPart>
    )
  );
}

export interface Inset {
  readonly className: string;
  readonly across: number;
  readonly down: number;
}

export const SM_LINE_PX = 20;
export const XS_LINE_PX = 16;
export const SM_PER_XS = 14 / 12;

const INTER_CHARACTER_EM = 978 / 2048;

const REASONING_TEXT_PX = 12;

const UNMEASURED_LINE_CHARS = 95;

export function heldLines(text: string, width: number | null): number {
  const lineChars =
    width === null ? UNMEASURED_LINE_CHARS : width / (INTER_CHARACTER_EM * REASONING_TEXT_PX);
  const lines = (text.endsWith("\n") ? text.slice(0, -1) : text).split("\n");
  let count = 0;
  for (const line of lines) count += Math.max(1, Math.ceil(line.length / lineChars));
  return count;
}

export interface Held {
  readonly height: number;
  readonly node: ReactNode;
}

export const HELD_TEXT = "whitespace-pre-wrap [overflow-wrap:anywhere]";

export function smLines(text: string, width: number | null): number {
  return heldLines(text, width === null ? null : width / SM_PER_XS);
}

export function within(width: number | null, across: number): number | null {
  return width === null ? null : width - across;
}

export const CARD_INSET: Inset = {
  across: 2 * (12 + 1),
  className: "border px-3 py-2",
  down: 2 * (8 + 1),
};

export const DELIVERED_CARD = `min-w-0 rounded-lg ${CARD_INSET.className} text-sm ${card} ${borderDefault} ${textPrimaryOnCanvas}`;

export const EVENT_ROW: Readonly<Record<AgentEventKind, string>> = {
  compaction: "mt-4 min-w-0",
  delivered: `mt-4 ${DELIVERED_CARD}`,
  notice: `mt-2 min-w-0 text-xs ${textMutedOnCanvas}`,
};

export const BUBBLE_INSET: Inset = { across: 2 * 12, className: "px-3 py-2", down: 2 * 8 };
export const BUBBLE_WIDTH = { className: "max-w-[80%]", share: 0.8 } as const;

export const PERSON_BUBBLE = `${BUBBLE_WIDTH.className} rounded-lg ${BUBBLE_INSET.className} text-sm ${surfaceMutedBg} ${textPrimaryOnCanvas}`;

export const MODEL_LINE = `mb-1 truncate text-xs ${textMutedOnCanvas}`;

export interface HeldRoot {
  readonly className: string;
  readonly ref: RefObject<HTMLDivElement | null>;
  readonly style: CSSProperties;
}

export const TurnRoot = createContext<RefObject<HTMLDivElement | null> | null>(null);

function useRootProps(held: HeldRoot | undefined, className: string) {
  const fullRoot = useContext(TurnRoot);
  return held === undefined
    ? { className, ref: fullRoot ?? undefined }
    : {
        className: `${className} ${held.className}`,
        "data-turn-held": "",
        ref: held.ref,
        style: held.style,
      };
}

/** Each a string or a flag selected alone: `useAuiState` compares a selector's return by
 *  `Object.is`, and a rebuild writes a new marks object, which would draw every person's turn
 *  again on every update. */
export interface PersonMarks {
  readonly dispatchTurn: string | undefined;
  readonly heldSendRowKey: string | undefined;
  readonly other: boolean;
  readonly withdrawnBody: string | undefined;
}

export function usePersonMarks(): PersonMarks {
  const other = useAuiState(
    (state) => readDispatchMarks(state.message.metadata.custom).author !== undefined
  );
  const dispatchTurn = useAuiState(
    (state) => readDispatchMarks(state.message.metadata.custom).dispatchTurn
  );
  const heldSendRowKey = useAuiState(
    (state) => readDispatchMarks(state.message.metadata.custom).heldSendRowKey
  );
  const withdrawnBody = useAuiState(
    (state) => readDispatchMarks(state.message.metadata.custom).withdrawnBody
  );
  return { dispatchTurn, heldSendRowKey, other, withdrawnBody };
}

export const WITHDRAWN_LINE = `mt-1 flex items-center gap-2 text-xs ${textSecondaryOnCanvas}`;
export const NOT_RUN = "Not run";

export const SendControls = createContext<SessionSends | null>(null);

function LiveSendStatus({ rowKey }: { rowKey: string }): ReactNode {
  const sends = useContext(SendControls);
  if (sends === null) throw new Error("A held Send row needs SendControls");
  const held = sends.pending.find((send) => send.rowKey === rowKey);
  return held === undefined ? null : <PendingSendStatus held={held} sends={sends} />;
}

export function PersonFrame({
  children,
  held,
  marks: { dispatchTurn, heldSendRowKey, other },
  turn,
}: {
  children: ReactNode;
  held?: HeldRoot;
  marks: PersonMarks;
  turn: string;
}): ReactNode {
  const unsaved = heldSendRowKey !== undefined;
  const root = useRootProps(held, other ? "mt-4" : "mt-4 flex flex-col items-end gap-1");
  return (
    <div
      data-agent-turn={other ? undefined : "user"}
      data-dispatch-turn={dispatchTurn}
      data-message-id={turn}
      data-send-held={unsaved ? "" : undefined}
      data-testid={
        unsaved ? "agent-send-held" : other ? "agent-message-other" : "agent-message-user"
      }
      {...(unsaved ? ROW_MARKER : {})}
      {...root}
    >
      <div className={other ? DELIVERED_CARD : `${PERSON_BUBBLE}${unsaved ? " opacity-80" : ""}`}>
        {unsaved ? <PendingSendLabel /> : null}
        {children}
      </div>
      {/* The held form draws no controls, so only the full form says how a held send stands. */}
      {held !== undefined || heldSendRowKey === undefined ? null : (
        <LiveSendStatus rowKey={heldSendRowKey} />
      )}
    </div>
  );
}

export function ReplyFrame({
  children,
  held,
  turn,
}: {
  children: ReactNode;
  held?: HeldRoot;
  turn: string;
}): ReactNode {
  const root = useRootProps(held, "mt-4");
  return (
    <div data-message-id={turn} data-testid="agent-dispatch-reply" {...root}>
      <div className={DELIVERED_CARD}>{children}</div>
    </div>
  );
}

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
  const root = useRootProps(held, `${continued ? "" : "mt-4"} text-sm ${textPrimaryOnCanvas}`);
  return (
    <div
      data-agent-turn="assistant"
      data-message-id={turn}
      data-testid="agent-message-assistant"
      {...root}
    >
      {model === undefined || continued ? null : (
        <p className={MODEL_LINE} data-testid="agent-message-model" title={model}>
          <TruncatedText>{model}</TruncatedText>
        </p>
      )}
      {children}
    </div>
  );
}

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
  const root = useRootProps(
    held,
    continued ? `min-w-0 text-xs ${textMutedOnCanvas}` : EVENT_ROW[kind]
  );
  return (
    <div data-event-kind={kind} data-message-id={turn} data-testid="agent-message-event" {...root}>
      <RunMemberBox held={held !== undefined} member={turnMember(turn)}>
        {children}
      </RunMemberBox>
    </div>
  );
}
