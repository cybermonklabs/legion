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

/**
 * The frame of each kind of turn, which a turn's full form and its held form both draw in
 * (`HeldTurn`), so the two share their classes, test ids and markers and the swap from one to
 * the other changes only what stands inside the frame. The held form passes its root's ref and
 * box (`HeldRoot`), and its root carries `data-turn-held`.
 */

/** What a turn is drawn as: a person's message, the session's reply through Dispatch, a turn the
 *  session wrote, or an event row of its kind. */
export type TurnKind = "assistant" | "person" | "reply" | AgentEventKind;

/** The data of `content`'s `agent-event` part, which marks a runtime event or a Pi card. */
export function eventDataOf(content: ThreadMessage["content"]): AgentEventData | undefined {
  for (const part of content) {
    if (part.type === "data" && part.name === AGENT_EVENT_PART) return part.data;
  }
  return undefined;
}

/** The kind of `message`'s turn, or undefined for a role the thread draws nothing of. A runtime
 *  event or a Pi card keeps the wire's v1 user role; what marks one is its `agent-event` data part
 *  (`toThreadMessages`), whose kind sets the row it draws as. */
export function turnKindOf(
  message: Pick<ThreadMessage, "content" | "metadata" | "role">
): TurnKind | undefined {
  if (message.role === "user") return eventDataOf(message.content)?.kind ?? "person";
  if (message.role === "assistant") {
    return readDispatchMarks(message.metadata.custom).dispatch === true ? "reply" : "assistant";
  }
  return undefined;
}

/** One part of a turn, by its index among its message's parts, in either of the turn's forms:
 *  what a hold on the reader's line keeps across the swap from one form to the other
 *  (`relinedTurn`). */
export function TurnPart({ children, index }: { children: ReactNode; index: number }): ReactNode {
  return <div {...{ [TURN_PART_ATTRIBUTE]: index }}>{children}</div>;
}

/** The parts of the turn's message that `draws` says it draws, each in its `TurnPart`, by
 *  `components`. */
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

/** Inter's average character width over English text, in em: Capsize's `xWidthAvg` of the app's
 *  own subset, 978 of its 2048 units, which this prints when run outside the repository (Bun
 *  installs the package an import names only where no `node_modules` holds it):
 *  `bun -e "import { fromFile } from '@capsizecss/unpack@4.0.1/fs'; console.log((await
 *  fromFile('<path of web/src/fonts/inter/InterVariable-subset.woff2>')).xWidthAvg)"`. */
const INTER_CHARACTER_EM = 978 / 2048;

/** The size reasoning's words are drawn at (`text-xs`). */
const REASONING_TEXT_PX = 12;

/** The characters a line holds in a column not measured yet: a guess at a desktop pane's, for a
 *  commit before the thread's column is drawn. */
const UNMEASURED_LINE_CHARS = 95;

/** How many lines a held block's words take in a column `width` px wide; a final line break draws
 *  no line of its own. The block holds this height whatever its words draw to, and the browser
 *  skips their layout far from the screen, so a block far from the reader costs no layout of
 *  its words, and the transcript's height stays near what drawing them would give. */
export function heldLines(text: string, width: number | null): number {
  const lineChars =
    width === null ? UNMEASURED_LINE_CHARS : width / (INTER_CHARACTER_EM * REASONING_TEXT_PX);
  const lines = (text.endsWith("\n") ? text.slice(0, -1) : text).split("\n");
  let count = 0;
  for (const line of lines) count += Math.max(1, Math.ceil(line.length / lineChars));
  return count;
}

/** A part in its turn's held form, and the height in px it is estimated to take. */
export interface Held {
  readonly height: number;
  readonly node: ReactNode;
}

/** How a held form draws a text: line breaks kept, a long word broken anywhere. */
export const HELD_TEXT = "whitespace-pre-wrap [overflow-wrap:anywhere]";

/** How many lines `text` takes at `text-sm` in a column `width` px wide: `heldLines` counts them
 *  at `text-xs`. */
export function smLines(text: string, width: number | null): number {
  return heldLines(text, width === null ? null : width / SM_PER_XS);
}

/** The width a column `width` px wide leaves inside `across` px of inset. */
export function within(width: number | null, across: number): number | null {
  return width === null ? null : width - across;
}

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
export const PERSON_BUBBLE = `${BUBBLE_WIDTH.className} rounded-lg ${BUBBLE_INSET.className} text-sm ${surfaceMutedBg} ${textPrimaryOnCanvas}`;

/** The line that names the model a turn was written by. */
export const MODEL_LINE = `mb-1 truncate text-xs ${textMutedOnCanvas}`;

/** What the held form adds to its turn's frame: its root's ref, and the box its words are held
 *  in, its class and its style. */
export interface HeldRoot {
  readonly className: string;
  readonly ref: RefObject<HTMLDivElement | null>;
  readonly style: CSSProperties;
}

/** The element of a full turn's frame, which its full form watches for its bodies' formatting
 *  (`FullTurn`); null outside one. */
export const TurnRoot = createContext<RefObject<HTMLDivElement | null> | null>(null);

/** The props of a frame's root of `className`, in the form `held` says. */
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

/** The marks a person's turn is drawn by, each a string or a flag selected alone: `useAuiState`
 *  compares a selector's return by `Object.is`, and a rebuild of the transcript writes a new mark
 *  object, so reading the marks object would draw every person's turn again on every update. */
export interface PersonMarks {
  readonly dispatchTurn: string | undefined;
  /** A Send not saved yet: a row of its own, its bubble faded. */
  readonly heldSendRowKey: string | undefined;
  /** Sent by someone other than the viewer, drawn in a delivered card on the session's side. */
  readonly other: boolean;
  /** The body of a message its author withdrew before it ran. */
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

/** The line under a withdrawn message, and its words, which a press beside them may send again. */
export const WITHDRAWN_LINE = `mt-1 flex items-center gap-2 text-xs ${textSecondaryOnCanvas}`;
export const NOT_RUN = "Not run";

/** A person's message as a row of the thread: theirs at the right, another's at the session's
 *  side, under the sender line its stored part draws; a Send not saved yet is a row of its own.
 *  It holds the message's bubble (`PersonBubble`) and, in the full form, its send's state. */
export function PersonRoot({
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
      // A held row is not yet saved, whatever stored message it names (`browser-timings.ts`).
      data-send-held={unsaved ? "" : undefined}
      data-testid={
        unsaved ? "agent-send-held" : other ? "agent-message-other" : "agent-message-user"
      }
      {...(unsaved ? ROW_MARKER : {})}
      {...root}
    >
      {children}
    </div>
  );
}

/** A person's message itself: theirs in a bubble, another's in a delivered card; a Send not saved
 *  yet faded and labelled. */
export function PersonBubble({
  children,
  marks: { heldSendRowKey, other },
}: {
  children: ReactNode;
  marks: PersonMarks;
}): ReactNode {
  const unsaved = heldSendRowKey !== undefined;
  return (
    <div className={other ? DELIVERED_CARD : `${PERSON_BUBBLE}${unsaved ? " opacity-80" : ""}`}>
      {unsaved ? <PendingSendLabel /> : null}
      {children}
    </div>
  );
}

/** A person's message in its row and its bubble, with nothing beside the bubble: the held form. */
export function PersonFrame({
  children,
  held,
  marks,
  turn,
}: {
  children: ReactNode;
  held?: HeldRoot;
  marks: PersonMarks;
  turn: string;
}): ReactNode {
  return (
    <PersonRoot held={held} marks={marks} turn={turn}>
      <PersonBubble marks={marks}>{children}</PersonBubble>
    </PersonRoot>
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
  const root = useRootProps(held, "mt-4");
  return (
    <div data-message-id={turn} data-testid="agent-dispatch-reply" {...root}>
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
