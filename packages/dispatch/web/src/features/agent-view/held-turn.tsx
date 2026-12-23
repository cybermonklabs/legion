import { type ThreadMessage, useAuiState } from "@assistant-ui/react";
import {
  type CSSProperties,
  createContext,
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useLayoutEffect,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";

import { keyedListeners } from "../../lib/keyed-listeners";
import { FIRST_CARDS, useCardNear } from "../../lib/near-cards";
import { textMutedOnCanvas } from "../../theme/classes";
import { borderDefault, surfaceMutedBg, textPrimaryOnCanvas } from "../../theme/shell-classes";
import { theReaderIsScrolling, watchTheReadersScroll } from "../doc/readers-scroll";
import { actorLabelText } from "../refs/AgentName";
import { deletedLineText, POST_MARK_WORDS } from "../refs/post-marks";
import { AGENT_EVENT_PART, type AgentEventData, type AgentToolArtifact } from "./conversation";
import {
  DISPATCH_MESSAGE_PART,
  type DispatchMessageData,
  readDispatchMarks,
} from "./dispatch-marks";
import { heldWords } from "./held-text";
import { DELIVERED_CARD, EVENT_ROW, SENDER_LINE } from "./parts/event-rows";
import { SHELL_OUTPUT_PART, type ShellOutputData } from "./parts/shell-output";
import { parseAnsi } from "./parts/terminal-block";
import { useContinuedTurn } from "./parts/tool-group";
import { callWords } from "./parts/tool-parts";
import { ColumnWidth, heldLines, NearTurns, ReadersLine, TurnHoldsTheLine } from "./reasoning-body";

/**
 * A turn of the live view that has not yet come near the reader draws in a light held form, and
 * one that comes near is drawn in full and stays full, so the page keeps every loaded turn and
 * the browser's find reaches every word of it.
 *
 * The held form (`HeldTurn`) is one element in the turn's frame, its root carrying the marks the
 * follow hook and the near watch read (`data-message-id`, `data-dispatch-turn`, `data-agent-turn`,
 * `data-testid`) and `data-turn-held`. Every word the full form shows is plain text, line breaks
 * kept: the author line, an answer's words without their Markdown marks (`heldWords`), a
 * reasoning part's whole text muted beside a bar, each call one muted line, an event's sender
 * line and whole body; no per-message state, no Markdown and no control. Its text blocks say
 * their formatting is owed (`data-markdown-pending`), and its reasoning blocks that they are held
 * (`data-markdown-held`), as a held reasoning part's block does (`ReasoningBody`). A page of
 * earlier turns lands in one commit of held forms, each one read of its message, and each held
 * at the height its words are estimated to take, its words laid out only as it nears the screen
 * (`heldBox`).
 *
 * A turn is near once the near watch says so (`useCardNear`), or while it is one of the newest
 * screenful the band has not let go (`FIRST_CARDS`), while the session still writes it, or where
 * the browser reports no intersections. The thread keeps the turns it drew in full
 * (`TurnsDrawnFull`), so neither the band's release nor a new element for the turn draws one
 * held again: its reasoning parts follow the band by themselves, a part the reader folded stays
 * folded, and a turn that holds the reader's focus or selection is never swapped from under it.
 *
 * A held turn that comes near swaps to its full form under the follow hook's hold on the
 * reader's line (`ReadersLine`), taken as the near watch reports it and kept until the full
 * form's bodies have formatted, with no `data-markdown-pending` left in the turn, or until the
 * turn leaves the page (`FullTurn`). Its bodies keep no place of their own meanwhile
 * (`TurnHoldsTheLine`). A turn that comes near while the reader's own scroll may still be moving
 * the page stays held until that scroll ends: the follow hook writes nothing meanwhile, so a full
 * form swapped in then would move the reader's line.
 */

/** A swap from the held form under a hold on the reader's line: the hold's release, and the list
 *  the turn is drawn in, where the full form's element is found. */
interface Swap {
  readonly release: () => void;
  readonly list: Element | null;
}

/** The turns a thread draws in full for good, by key. */
export interface TurnsDrawn {
  /** Whether the turn `turn` is drawn in full. */
  full(turn: string): boolean;
  /** Counts the turn `turn` drawn in full as it already is, telling no one. */
  keep(turn: string): void;
  /** Draws the turn `turn` in full in place of its held form, under `swap`'s hold where it has
   *  one, which the full form takes (`take`). */
  swap(turn: string, swap: Swap | undefined): void;
  /** Whether the turn `turn` swapped under a hold its full form has not taken yet. */
  holding(turn: string): boolean;
  /** The swap of the turn `turn` its full form takes, once. */
  take(turn: string): Swap | undefined;
  /** Tells `listener` when the turn `turn` is swapped in full, until the function it answers is
   *  called. */
  subscribe(turn: string, listener: () => void): () => void;
}

/** A store of the turns drawn in full, for the life of one thread. */
export function turnsDrawn(): TurnsDrawn {
  const full = new Set<string>();
  const swaps = new Map<string, Swap>();
  const listeners = keyedListeners();
  return {
    full: (turn) => full.has(turn),
    holding: (turn) => swaps.has(turn),
    keep: (turn) => {
      full.add(turn);
    },
    subscribe: listeners.subscribe,
    swap: (turn, swap) => {
      if (full.has(turn)) {
        swap?.release();
        return;
      }
      full.add(turn);
      if (swap !== undefined) swaps.set(turn, swap);
      listeners.tell(turn);
    },
    take: (turn) => {
      const swap = swaps.get(turn);
      swaps.delete(turn);
      return swap;
    },
  };
}

/** Outside a thread every turn is drawn in full. */
const EVERY_TURN_FULL: TurnsDrawn = {
  full: () => true,
  holding: () => false,
  keep: () => {},
  subscribe: () => () => {},
  swap: () => {},
  take: () => undefined,
};

export const TurnsDrawnFull = createContext<TurnsDrawn>(EVERY_TURN_FULL);

/** Whether the turn `turn` is drawn in full: once it was, the session still writes it, it is one
 *  of the newest screenful no band let go, or the browser reports no intersections. */
export function useTurnDrawnFull(turn: string): boolean {
  const drawn = useContext(TurnsDrawnFull);
  const turns = useContext(NearTurns);
  const kept = useAuiState((state) =>
    state.message.status?.type === "running"
      ? "written"
      : state.thread.messages.length - state.message.index <= FIRST_CARDS
        ? "newest"
        : undefined
  );
  const subscribe = useCallback(
    (listener: () => void) => drawn.subscribe(turn, listener),
    [drawn, turn]
  );
  const swapped = useSyncExternalStore(subscribe, () => drawn.full(turn));
  const full =
    swapped || kept === "written" || (kept === "newest" && !turns.released(turn)) || !turns.watches;
  useLayoutEffect(() => {
    if (full) drawn.keep(turn);
  }, [drawn, full, turn]);
  return full;
}

/** A turn's full form, `children`: under the hold its swap from the held form took, until its
 *  bodies have formatted or it leaves the page. */
export function FullTurn({ children, turn }: { children: ReactNode; turn: string }): ReactNode {
  const drawn = useContext(TurnsDrawnFull);
  const [holds, setHolds] = useState(() => drawn.holding(turn));
  useLayoutEffect(() => {
    const swap = drawn.take(turn);
    if (swap === undefined) return;
    const element = [...(swap.list?.children ?? [])].find(
      (each) => each.getAttribute("data-message-id") === turn
    );
    let held = true;
    const letGo = () => {
      if (!held) return;
      held = false;
      watch.disconnect();
      // After the paint's own mutations, which the follow hook answers in a microtask of its own.
      queueMicrotask(swap.release);
      setHolds(false);
    };
    const formatted = () => {
      if (element?.querySelector("[data-markdown-pending]") == null) letGo();
    };
    const watch = new MutationObserver(formatted);
    if (element !== undefined) {
      watch.observe(element, {
        attributeFilter: ["data-markdown-pending"],
        childList: true,
        subtree: true,
      });
    }
    // A body the parse worker takes marks itself pending in the commit after this one.
    queueMicrotask(formatted);
    return () => {
      watch.disconnect();
      if (held) swap.release();
      held = false;
    };
  }, [drawn, turn]);
  return <TurnHoldsTheLine.Provider value={holds}>{children}</TurnHoldsTheLine.Provider>;
}

/** Watches the held turn `turn`, whose element is `root`, and swaps it to its full form once it
 *  comes near, under a hold on the reader's line taken as it comes near. */
function useSwapWhenNear(turn: string, root: RefObject<HTMLElement | null>): void {
  const turns = useContext(NearTurns);
  const holdLine = useContext(ReadersLine);
  const drawn = useContext(TurnsDrawnFull);
  const holding = useRef<(() => void) | undefined>(undefined);
  const near = useCardNear(
    turns,
    turn,
    false,
    () => {
      holding.current ??= holdLine?.();
    },
    () => {
      const release = holding.current;
      holding.current = undefined;
      release?.();
    }
  );
  useLayoutEffect(() => {
    if (!near) return;
    // A turn near as it mounts came near with no report to take the hold in.
    holding.current ??= holdLine?.();
    const swap = () => {
      const release = holding.current;
      holding.current = undefined;
      drawn.swap(
        turn,
        release === undefined ? undefined : { list: root.current?.parentElement ?? null, release }
      );
    };
    if (!theReaderIsScrolling()) {
      swap();
      return;
    }
    return watchTheReadersScroll(swap);
  }, [drawn, holdLine, near, root, turn]);
  useLayoutEffect(() => () => holding.current?.(), []);
}

/** The frame of a person's message: theirs at the right in a bubble, another's in a card. */
export function personFrame(other: boolean): string {
  return other ? "mt-4" : "mt-4 flex flex-col items-end gap-1";
}

/** The bubble a person's own message is drawn in. */
export const PERSON_BUBBLE = `max-w-[80%] rounded-xl px-3 py-2 text-sm ${surfaceMutedBg} ${textPrimaryOnCanvas}`;

/** The frame of a turn the session wrote: a turn that carries on a run of calls has no gap of
 *  its own (`useContinuedTurn`). */
export function assistantFrame(continued: boolean): string {
  return `${continued ? "" : "mt-4"} text-sm ${textPrimaryOnCanvas}`;
}

/** The line that names the model a turn was written by. */
export const MODEL_LINE = `mb-1 truncate text-xs ${textMutedOnCanvas}`;

/** The sender line of the session's own reply through Dispatch. */
export const REPLY_SENDER = "Reply via Dispatch";

/** What a reasoning part's toggle reads where the view did not watch it stream. */
const REASONING_LABEL = "Reasoning";

const HELD_TEXT = "whitespace-pre-wrap [overflow-wrap:anywhere]";

/** A text the full form draws as Markdown: its words, with its formatting owed. */
function heldText(words: string, key: number): ReactNode {
  return (
    <div className={HELD_TEXT} data-markdown-pending="true" key={key}>
      {words}
    </div>
  );
}

/** A stored message's sender line, as `StoredMessagePart` draws it, and its body's `words` or
 *  the line that says it was deleted. */
function heldStored(
  { deleted, edited, sender }: DispatchMessageData,
  words: string,
  key: number
): ReactNode {
  return (
    <div key={key}>
      {sender === undefined ? null : (
        <p className={SENDER_LINE}>
          {"reply" in sender
            ? REPLY_SENDER
            : `${actorLabelText(sender.actor)}${sender.issue === undefined ? "" : ` · ${sender.issue}`}`}
          {edited === undefined || deleted !== undefined ? null : ` · ${POST_MARK_WORDS.edited}`}
        </p>
      )}
      {deleted === undefined ? heldText(words, 0) : heldDeleted(deleted)}
    </div>
  );
}

function heldDeleted(deleted: NonNullable<DispatchMessageData["deleted"]>): ReactNode {
  return (
    <p className={`italic ${textMutedOnCanvas}`}>
      {deletedLineText(deleted, { label: actorLabelText })}
    </p>
  );
}

/** The words of a person's `!` command as `TerminalBlock` draws them: the command's line and its
 *  exit, what it printed without its colour codes, and the report's notes, a line each. */
function shellWords({ command, exitCode, notes, output }: ShellOutputData): string {
  const head = [
    command === undefined ? [] : [`$ ${command}`],
    exitCode === undefined ? [] : [`exit ${exitCode}`],
  ]
    .flat()
    .join(" ");
  const printed =
    output === undefined || output === ""
      ? []
      : output.split("\n").map((line) =>
          parseAnsi(line)
            .map((segment) => segment.text)
            .join("")
        );
  return [...(head === "" ? [] : [head]), ...printed, ...notes].join("\n");
}

/** The line heights of `text-sm` and `text-xs`, in px. */
const SM_LINE_PX = 20;
const XS_LINE_PX = 16;

/** How many lines `text` takes at `text-sm` in a column `width` px wide: `heldLines` counts them
 *  at `text-xs`, so the column is narrowed by the ratio of the two sizes. */
function smLines(text: string, width: number | null): number {
  return heldLines(text, width === null ? null : (width * 12) / 14);
}

/** Each part of a turn, held, and the height in px they are estimated to take in a column
 *  `width` px wide: a picture draws nothing, having no words. */
function heldParts(
  content: ThreadMessage["content"],
  width: number | null
): { height: number; parts: ReactNode[] } {
  let height = 0;
  const parts = content.map((part, index) => {
    switch (part.type) {
      case "text": {
        const words = heldWords(part.text);
        height += smLines(words, width) * SM_LINE_PX;
        return heldText(words, index);
      }
      case "reasoning":
        height += 8 + XS_LINE_PX * (1 + heldLines(part.text, width));
        return (
          <div className={`my-1 text-xs ${textMutedOnCanvas}`} key={index}>
            <p className="font-medium">{REASONING_LABEL}</p>
            <div
              className={`border-l-2 pl-3 ${borderDefault} ${HELD_TEXT}`}
              data-markdown-held="true"
              data-markdown-pending="true"
            >
              {/* The part's words as plain text: the reading list's `agent-turn-held`. */}
              {part.text}
            </div>
          </div>
        );
      case "tool-call": {
        height += 8 + XS_LINE_PX;
        // `toThreadMessages` writes every call's artifact as an `AgentToolArtifact`.
        const artifact = part.artifact as AgentToolArtifact | undefined;
        // At the full row's text: a to-do or subagent row's, after its kind's glyph, or a call
        // box's, inside its border too.
        const indent = artifact?.kind === "plan" || artifact?.kind === "subagent" ? "pl-6" : "pl-9";
        return (
          <p className={`my-1 ${indent} text-xs ${textMutedOnCanvas} ${HELD_TEXT}`} key={index}>
            {callWords(part.toolName, part.artifact)}
          </p>
        );
      }
      case "data":
        if (part.name === DISPATCH_MESSAGE_PART) {
          const stored: DispatchMessageData = part.data;
          const words = heldWords(stored.body);
          height +=
            (stored.sender === undefined ? 0 : SM_LINE_PX) + smLines(words, width) * SM_LINE_PX;
          return heldStored(stored, words, index);
        }
        if (part.name === SHELL_OUTPUT_PART) {
          const printed = shellWords(part.data);
          height += 8 + heldLines(printed, width) * XS_LINE_PX;
          return (
            <pre className={`mt-2 font-mono text-xs ${HELD_TEXT}`} key={index}>
              {printed}
            </pre>
          );
        }
        return null;
      default:
        return null;
    }
  });
  return { height, parts };
}

/** A held turn's box: the height its words are estimated to take, its words laid out only as it
 *  nears the screen, so a page of earlier turns lands with none of theirs laid out; and as
 *  `ReasoningBody`'s held block does, it keeps that height when its words are laid out, so one
 *  the reader's own scroll brings on screen moves nothing until it swaps to its full form. */
function heldBox(height: number): CSSProperties {
  return { contentVisibility: "auto", height: `${height}px`, overflow: "hidden" };
}

/** A card's padding and border, and a bubble's padding, in px. */
const CARD_PX = 18;
const BUBBLE_PX = 16;

/** A turn that has not come near the reader, in its held form, until it comes near. */
export function HeldTurn({ turn }: { turn: string }): ReactNode {
  const message = useAuiState((state) => state.message);
  const continued = useContinuedTurn(turn);
  const width = useContext(ColumnWidth);
  const root = useRef<HTMLDivElement>(null);
  useSwapWhenNear(turn, root);
  const marks = readDispatchMarks(message.metadata.custom);
  // A card's and a bubble's text is narrower than the column by their padding and border.
  const inCard = width === null ? null : width - 26;
  const event = message.content.find(
    (part) => part.type === "data" && part.name === AGENT_EVENT_PART
  );
  if (event?.type === "data") {
    const { body, code, kind, source }: AgentEventData = event.data;
    const words =
      kind === "delivered" && !code
        ? CARD_PX + SM_LINE_PX + smLines(body, inCard) * SM_LINE_PX
        : XS_LINE_PX * (1 + heldLines(body, width));
    return (
      <div
        className={continued ? `min-w-0 text-xs ${textMutedOnCanvas}` : EVENT_ROW[kind]}
        data-event-kind={kind}
        data-message-id={turn}
        data-testid="agent-message-event"
        data-turn-held=""
        ref={root}
        style={heldBox(words)}
      >
        <p className={kind === "delivered" ? SENDER_LINE : `font-medium ${HELD_TEXT}`}>{source}</p>
        <div
          className={`${code ? "font-mono text-xs" : ""} ${HELD_TEXT}`}
          data-markdown-pending="true"
        >
          {/* The event's whole body as plain text: the reading list's `agent-turn-held`. */}
          {body}
        </div>
      </div>
    );
  }
  if (message.role === "user") {
    const other = marks.author !== undefined;
    const stored = message.content.some(
      (part) => part.type === "data" && part.name === DISPATCH_MESSAGE_PART
    );
    const held = heldParts(
      message.content,
      other ? inCard : width === null ? null : width * 0.8 - 24
    );
    return (
      <div
        className={personFrame(other)}
        data-agent-turn={other ? undefined : "user"}
        data-dispatch-turn={marks.dispatchTurn}
        data-message-id={turn}
        data-send-held={marks.heldSendRowKey === undefined ? undefined : ""}
        data-testid={other ? "agent-message-other" : "agent-message-user"}
        data-turn-held=""
        ref={root}
        style={heldBox((other ? CARD_PX : BUBBLE_PX) + held.height)}
      >
        <div className={other ? DELIVERED_CARD : PERSON_BUBBLE}>
          {stored || marks.deleted === undefined ? held.parts : heldDeleted(marks.deleted)}
        </div>
      </div>
    );
  }
  if (marks.dispatch === true) {
    const held = heldParts(message.content, inCard);
    return (
      <div
        className="mt-4"
        data-message-id={turn}
        data-testid="agent-dispatch-reply"
        data-turn-held=""
        ref={root}
        style={heldBox(CARD_PX + held.height)}
      >
        <div className={DELIVERED_CARD}>{held.parts}</div>
      </div>
    );
  }
  const held = heldParts(message.content, width);
  const modelLine = marks.model !== undefined && !continued;
  return (
    <div
      className={assistantFrame(continued)}
      data-agent-turn="assistant"
      data-message-id={turn}
      data-testid="agent-message-assistant"
      data-turn-held=""
      ref={root}
      style={heldBox((modelLine ? SM_LINE_PX : 0) + held.height)}
    >
      {modelLine ? <p className={MODEL_LINE}>{marks.model}</p> : null}
      {held.parts}
    </div>
  );
}
