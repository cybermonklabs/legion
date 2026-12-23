import { type ThreadMessage, useAuiState } from "@assistant-ui/react";
import { type CSSProperties, memo, type ReactNode, useContext, useRef } from "react";
import { heldWords } from "../refs/held-text";
import { useCachedReferenceNames } from "../refs/held-text-references";
import type { ReferenceNameLookup } from "../refs/markdown-engine";
import { DeletedBody } from "../refs/PostMarks";
import {
  DISPATCH_MESSAGE_PART,
  type DispatchMessageData,
  readDispatchMarks,
} from "./dispatch-marks";
import { useSwapWhenNear } from "./full-turns";
import { HELD_BOX, useLaidOutAhead } from "./held-layout";
import { heldEvent } from "./parts/event-rows";
import { heldReasoning } from "./parts/reasoning";
import { heldShellOutput, SHELL_OUTPUT_PART, type ShellOutputData } from "./parts/shell-output";
import {
  deletedInPlace,
  heldStored,
  holdsStored,
  personPartOf,
  useCorrection,
} from "./parts/stored-message";
import { useContinuedTurn, useHeldRuns } from "./parts/tool-group";
import { heldCall } from "./parts/tool-parts";
import { heldText, sessionPartOf } from "./parts/turn-parts";
import { ReasoningThread } from "./reasoning-body";
import type { RunsStore } from "./thread-runs";
import {
  AssistantFrame,
  BUBBLE_INSET,
  BUBBLE_WIDTH,
  CARD_INSET,
  EventFrame,
  eventDataOf,
  type Held,
  type HeldRoot,
  NOT_RUN,
  PersonFrame,
  ReplyFrame,
  type TurnKind,
  TurnPart,
  usePersonMarks,
  WITHDRAWN_LINE,
  within,
  XS_LINE_PX,
} from "./turn-frames";

/**
 * The held form of a turn that has not yet come near the reader (`HeldTurn`, `full-turns.tsx`):
 * one element, the frame its full form draws (`turn-frames.tsx`), its root carrying the marks the
 * follow hook and the near watch read and `data-turn-held`. Every word the full form shows is
 * plain text, line breaks kept, each part in its `TurnPart` as its own module holds it beside its
 * full component: the author line, an answer's and a reasoning part's words without their
 * Markdown marks (`heldWords`), each reference the page's cache names drawn by that name where
 * the full form names it, once its turn has settled, and drawn again as a read it was named from
 * answers anew (`useCachedReferenceNames`), the reasoning muted beside a bar, each call one muted
 * line, an event's sender and the words its row shows; no per-message state, no Markdown and no
 * control.
 * Its text blocks say their formatting is owed (`data-markdown-pending`), and its reasoning blocks
 * that they are held (`data-markdown-held`), as a held reasoning part's block does
 * (`ReasoningBody`). Why its words are drawn as plain text is the reading list's
 * `agent-turn-held` (`DISPATCH_READING_SURFACES`). A page of earlier turns lands in one commit of
 * held forms, each reading its message's parts and the marks it is drawn by once, each sized at
 * the height its words are estimated to take (`heldBox`) until it is laid out ahead of the reader
 * (`useLaidOutAhead`).
 */

type Content = ThreadMessage["content"];

/** Each part `held` draws of `content` in its `TurnPart`, and the height they are estimated to
 *  take together. */
function heldParts(
  content: Content,
  held: (part: Content[number]) => Held | null
): { height: number; nodes: ReactNode[] } {
  let height = 0;
  const nodes = content.map((part, index) => {
    const each = held(part);
    if (each === null) return null;
    height += each.height;
    return (
      <TurnPart index={index} key={index}>
        {each.node}
      </TurnPart>
    );
  });
  return { height, nodes };
}

/** A part of a turn the session wrote, held, in a column `width` px wide, its references drawn by
 *  the `names` known, none while the session writes it, its calls by the thread's `runs`: a
 *  picture draws nothing, having no words. */
function heldSessionPart(
  part: Content[number],
  width: number | null,
  names: ReferenceNameLookup | undefined,
  runs: RunsStore
): Held | null {
  const drawn = sessionPartOf(part);
  switch (drawn?.type) {
    case "text":
      return heldText(heldWords(drawn.text, names), width);
    case "reasoning":
      return heldReasoning(drawn.text, width, names);
    case "tool-call":
      return heldCall(drawn, runs);
    default:
      return null;
  }
}

/** A part of a person's message, or of a reply through Dispatch, held, in a column `width` px
 *  wide, its references drawn by the `names` known: a picture draws nothing, having no words. */
function heldPersonPart(
  part: Content[number],
  width: number | null,
  names: ReferenceNameLookup | undefined
): Held | null {
  const drawn = personPartOf(part);
  if (drawn === undefined) return null;
  if (drawn.type === "text") return heldText(heldWords(drawn.text, names), width);
  switch (drawn.name) {
    case DISPATCH_MESSAGE_PART: {
      const data: DispatchMessageData = drawn.data;
      return heldStored(data, heldWords(data.body, names), width);
    }
    case SHELL_OUTPUT_PART: {
      const data: ShellOutputData = drawn.data;
      return heldShellOutput(data, width);
    }
    default:
      return null;
  }
}

/** A person's or a reply's parts, held, or the deleted line in their place (`deletedInPlace`). */
function useHeldPersonParts(width: number | null): { height: number; nodes: ReactNode[] } {
  const content = useAuiState((state) => state.message.content);
  const { deleted } = useCorrection();
  const names = useCachedReferenceNames(true);
  const inPlace = deletedInPlace(holdsStored(content), deleted);
  return inPlace === null
    ? heldParts(content, (part) => heldPersonPart(part, width, names))
    : { height: XS_LINE_PX, nodes: [<DeletedBody deleted={inPlace} key={0} />] };
}

/** A held turn's box: as tall as its words are estimated to take while the browser skips their
 *  layout far from the screen, so a page of earlier turns lands with none of theirs laid out,
 *  and as tall as its words once they are laid out, so no estimate cuts one off (`HELD_BOX`). */
function heldBox(height: number): CSSProperties {
  return { containIntrinsicBlockSize: `auto ${height}px` };
}

/** The held root a frame draws: `root`, its box at its estimate `height`. */
type HeldBox = (height: number) => HeldRoot;

function HeldPersonTurn({ box, turn }: { box: HeldBox; turn: string }): ReactNode {
  const marks = usePersonMarks();
  const { width } = useContext(ReasoningThread);
  const held = useHeldPersonParts(
    marks.other
      ? within(width, CARD_INSET.across)
      : within(width === null ? null : width * BUBBLE_WIDTH.share, BUBBLE_INSET.across)
  );
  const label = marks.heldSendRowKey === undefined ? 0 : XS_LINE_PX;
  const withdrawn = marks.withdrawnBody === undefined ? 0 : XS_LINE_PX + 4;
  return (
    <PersonFrame
      held={box(
        (marks.other ? CARD_INSET.down : BUBBLE_INSET.down) + label + held.height + withdrawn
      )}
      marks={marks}
      turn={turn}
    >
      {held.nodes}
      {marks.withdrawnBody === undefined ? null : (
        <div className={WITHDRAWN_LINE}>
          <span>{NOT_RUN}</span>
        </div>
      )}
    </PersonFrame>
  );
}

function HeldReplyTurn({ box, turn }: { box: HeldBox; turn: string }): ReactNode {
  const held = useHeldPersonParts(within(useContext(ReasoningThread).width, CARD_INSET.across));
  return (
    <ReplyFrame held={box(CARD_INSET.down + held.height)} turn={turn}>
      {held.nodes}
    </ReplyFrame>
  );
}

function HeldAssistantTurn({ box, turn }: { box: HeldBox; turn: string }): ReactNode {
  const content = useAuiState((state) => state.message.content);
  const model = useAuiState((state) => readDispatchMarks(state.message.metadata.custom).model);
  const continued = useContinuedTurn(turn);
  const { width } = useContext(ReasoningThread);
  const running = useAuiState((state) => state.message.status?.type === "running");
  const names = useCachedReferenceNames(!running);
  const runs = useHeldRuns();
  const held = heldParts(content, (part) => heldSessionPart(part, width, names, runs));
  const modelLine = model !== undefined && !continued ? XS_LINE_PX : 0;
  return (
    <AssistantFrame
      continued={continued}
      held={box(modelLine + held.height)}
      model={model}
      turn={turn}
    >
      {held.nodes}
    </AssistantFrame>
  );
}

function HeldEventTurn({
  box,
  kind,
  turn,
}: {
  box: HeldBox;
  kind: Exclude<TurnKind, "assistant" | "person" | "reply">;
  turn: string;
}): ReactNode {
  const content = useAuiState((state) => state.message.content);
  const continued = useContinuedTurn(turn);
  const { width } = useContext(ReasoningThread);
  const data = eventDataOf(content);
  const held = data === undefined ? null : heldEvent(data, within(width, CARD_INSET.across));
  return (
    <EventFrame continued={continued} held={box(held?.height ?? 0)} kind={kind} turn={turn}>
      {held?.node}
    </EventFrame>
  );
}

/** A turn of `kind` that has not come near the reader, in its held form, until it comes near.
 *  It reads its message's parts and the marks it is drawn by, which keep their objects while the
 *  message is unchanged, so a frame written to another turn draws it again no more than its list
 *  does. */
export const HeldTurn = memo(function HeldTurn({
  kind,
  turn,
}: {
  kind: TurnKind;
  turn: string;
}): ReactNode {
  const root = useRef<HTMLDivElement>(null);
  useSwapWhenNear(turn, root);
  useLaidOutAhead(root);
  const box: HeldBox = (height) => ({ className: HELD_BOX, ref: root, style: heldBox(height) });
  switch (kind) {
    case "person":
      return <HeldPersonTurn box={box} turn={turn} />;
    case "reply":
      return <HeldReplyTurn box={box} turn={turn} />;
    case "assistant":
      return <HeldAssistantTurn box={box} turn={turn} />;
    default:
      return <HeldEventTurn box={box} kind={kind} turn={turn} />;
  }
});
