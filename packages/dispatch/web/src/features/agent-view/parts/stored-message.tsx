import {
  type DataMessagePartComponent,
  type ThreadMessage,
  useAuiState,
} from "@assistant-ui/react";
import type { ReactNode } from "react";

import { AgentName } from "../../refs/AgentName";
import { DeletedBody, EditedMark } from "../../refs/PostMarks";
import type { PostDeletion } from "../../refs/post-marks";
import { AGENT_IMAGES_PART } from "../conversation";
import {
  DISPATCH_MESSAGE_PART,
  type DispatchAuthor,
  type DispatchMessageData,
  readDispatchMarks,
} from "../dispatch-marks";
import { type Held, TurnParts, XS_LINE_PX } from "../turn-frames";
import { SENDER_LINE } from "./event-rows";
import { ImagesPart } from "./image";
import { SHELL_OUTPUT_PART, ShellOutputPart } from "./shell-output";
import { heldText, MarkdownText } from "./turn-parts";

/** The sender line of the session's own reply through Dispatch. */
export const REPLY_SENDER = "Reply via Dispatch";

/**
 * The marks the turn's stored Dispatch message carries once its author corrected it. Three
 * selectors, each returning a string or the stored row's own actor, for the `Object.is` reason
 * `AssistantMessage` gives: a rebuild of the transcript writes a new mark object, and reading
 * the mark itself would re-render every turn on every store update.
 */
export function useCorrection(): { deleted: PostDeletion | null; edited: string | undefined } {
  const at = useAuiState((state) => readDispatchMarks(state.message.metadata.custom).deleted?.at);
  const by = useAuiState((state) => readDispatchMarks(state.message.metadata.custom).deleted?.by);
  const edited = useAuiState((state) => readDispatchMarks(state.message.metadata.custom).edited);
  return { deleted: at === undefined ? null : { at, by: by ?? null }, edited };
}

/** The status a stored body draws with: Dispatch's copy of a message is whole. */
const STORED = { type: "complete" } as const;

/** A sender's name as `AgentName` draws it, a link to them in a turn's full form. */
function liveName(actor: DispatchAuthor["actor"]): ReactNode {
  return <AgentName actor={actor} inline />;
}

/** A sender's name with no control, in a turn's held form. */
function staticName(actor: DispatchAuthor["actor"]): ReactNode {
  return <AgentName actor={actor} inline kind="static" />;
}

/** The line over a message Dispatch holds that names its sender, where it has one to name: the
 *  session's own reply through Dispatch, or an author other than the viewer by the name `nameOf`
 *  draws; with the marks its author's corrections left. */
function SenderLine({
  data: { deleted, edited, sender },
  nameOf,
}: {
  data: DispatchMessageData;
  nameOf: (actor: DispatchAuthor["actor"]) => ReactNode;
}): ReactNode {
  if (sender === undefined) return null;
  return (
    <p className={SENDER_LINE} data-testid="agent-event-source">
      {"reply" in sender ? (
        REPLY_SENDER
      ) : (
        <>
          {nameOf(sender.actor)}
          {sender.issue === undefined ? null : ` · ${sender.issue}`}
        </>
      )}
      <EditedMark at={edited} deleted={deleted ?? null} />
    </p>
  );
}

/** A message Dispatch holds, drawn as it stored it (`DispatchMessageData`): its sender line, then
 *  the stored body as Markdown, or the deleted line in its place. The body keeps its place
 *  whether a sender line stands above it or not, so a row keeps its drawn body as a read names
 *  its author or stops naming it. */
const StoredMessagePart: DataMessagePartComponent<DispatchMessageData> = ({ data }) => (
  <>
    <SenderLine data={data} nameOf={liveName} />
    {data.deleted === undefined ? (
      <MarkdownText status={STORED} text={data.body} type="text" />
    ) : (
      <DeletedBody deleted={data.deleted} />
    )}
  </>
);

/** A message Dispatch holds, in its turn's held form, `words` its body's words without their
 *  Markdown marks: its sender line, naming the sender with no control, then the words as
 *  `heldText` draws a text, or the deleted line in their place; in a column `width` px wide. */
export function heldStored(data: DispatchMessageData, words: string, width: number | null): Held {
  const body =
    data.deleted === undefined
      ? heldText(words, width)
      : { height: XS_LINE_PX, node: <DeletedBody deleted={data.deleted} /> };
  return {
    height: (data.sender === undefined ? 0 : XS_LINE_PX) + body.height,
    node: (
      <>
        <SenderLine data={data} nameOf={staticName} />
        {body.node}
      </>
    ),
  };
}

/** A module constant, as `EVENT_PARTS` is: the components a person's parts draw with, by their
 *  data part's name: the stored message, the output of their `!command` in the row that holds
 *  its line, and the pictures their message holds, besides their words. */
const PERSON_PARTS = {
  data: {
    by_name: {
      [AGENT_IMAGES_PART]: ImagesPart,
      [DISPATCH_MESSAGE_PART]: StoredMessagePart,
      [SHELL_OUTPUT_PART]: ShellOutputPart,
    },
  },
  Text: MarkdownText,
};

type Part = ThreadMessage["content"][number];

/** A part of a person's message, or of a reply through Dispatch, that the turn draws. */
export type PersonPart = Extract<Part, { type: "data" | "text" }>;

/** `part` of a person's message, or of a reply through Dispatch, where the turn draws it, in
 *  either of its forms (`PERSON_PARTS`); undefined for one that draws nothing. */
export function personPartOf(part: Part): PersonPart | undefined {
  if (part.type === "text") return part;
  return part.type === "data" && Object.hasOwn(PERSON_PARTS.data.by_name, part.name)
    ? part
    : undefined;
}

/** Whether `content` holds the message Dispatch stored, which draws its own deleted line. */
export function holdsStored(content: readonly Part[]): boolean {
  return content.some((part) => part.type === "data" && part.name === DISPATCH_MESSAGE_PART);
}

/** The deletion a row draws in place of its parts once its author withdrew the Dispatch message
 *  behind it, `deleted`, or null where it draws its parts: a row that draws the stored message
 *  (`stored`) draws its deleted line there, under its sender. */
export function deletedInPlace(stored: boolean, deleted: PostDeletion | null): PostDeletion | null {
  return stored ? null : deleted;
}

/** A row's parts, or the deleted line in their place (`deletedInPlace`): what `PostBody` is for a
 *  surface that renders a body itself. */
export function CorrectedParts(): ReactNode {
  const { deleted } = useCorrection();
  const stored = useAuiState((state) => holdsStored(state.message.content));
  const inPlace = deletedInPlace(stored, deleted);
  return inPlace === null ? (
    <TurnParts components={PERSON_PARTS} draws={personPartOf} />
  ) : (
    <DeletedBody deleted={inPlace} />
  );
}
