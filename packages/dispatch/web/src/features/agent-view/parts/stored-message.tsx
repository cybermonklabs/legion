import {
  type DataMessagePartComponent,
  MessagePrimitive,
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
  type DispatchMessageData,
  readDispatchMarks,
} from "../dispatch-marks";
import { SENDER_LINE } from "./event-rows";
import { ImagesPart } from "./image";
import { SHELL_OUTPUT_PART, ShellOutputPart } from "./shell-output";
import { MarkdownText } from "./turn-parts";

/** The sender line of the session's own reply through Dispatch. */
export const REPLY_SENDER = "Reply via Dispatch";

/**
 * The marks the turn's stored Dispatch message carries once its author corrected it. Three
 * selectors, each returning a string or the stored row's own actor, for the `Object.is` reason
 * `AssistantMessage` gives: a rebuild of the transcript writes a new mark object, and reading
 * the mark itself would re-render every turn on every store update.
 */
function useCorrection(): { deleted: PostDeletion | null; edited: string | undefined } {
  const at = useAuiState((state) => readDispatchMarks(state.message.metadata.custom).deleted?.at);
  const by = useAuiState((state) => readDispatchMarks(state.message.metadata.custom).deleted?.by);
  const edited = useAuiState((state) => readDispatchMarks(state.message.metadata.custom).edited);
  return { deleted: at === undefined ? null : { at, by: by ?? null }, edited };
}

/** The status a stored body draws with: Dispatch's copy of a message is whole. */
const STORED = { type: "complete" } as const;

/** The line over a message Dispatch holds that names its sender, where it has one to name: the
 *  session's own reply through Dispatch, or an author other than the viewer by the name
 *  `AgentName` draws, a static name in a held form (`held`); with the marks its author's
 *  corrections left. */
export function SenderLine({
  data: { deleted, edited, sender },
  held = false,
}: {
  data: DispatchMessageData;
  held?: boolean;
}): ReactNode {
  if (sender === undefined) return null;
  return (
    <p className={SENDER_LINE} data-testid={held ? undefined : "agent-event-source"}>
      {"reply" in sender ? (
        REPLY_SENDER
      ) : (
        <>
          {held ? (
            <AgentName actor={sender.actor} inline kind="static" />
          ) : (
            <AgentName actor={sender.actor} inline />
          )}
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
    <SenderLine data={data} />
    {data.deleted === undefined ? (
      <MarkdownText status={STORED} text={data.body} type="text" />
    ) : (
      <DeletedBody deleted={data.deleted} />
    )}
  </>
);

/** What each part of a person's message is drawn as, by its data part's name: their words, the
 *  stored message, the output of their `!command` in the row that holds its line, and the images
 *  their message holds. */
export type PersonPart = "images" | "shell" | "stored" | "text";

const PERSON_PART_NAMES: Readonly<Record<string, PersonPart>> = {
  [AGENT_IMAGES_PART]: "images",
  [DISPATCH_MESSAGE_PART]: "stored",
  [SHELL_OUTPUT_PART]: "shell",
};

/** What `part` of a person's message, or of a reply through Dispatch, is drawn as, in either of
 *  the turn's forms; undefined for one that draws nothing. */
export function personPartOf(part: ThreadMessage["content"][number]): PersonPart | undefined {
  if (part.type === "text") return "text";
  return part.type === "data" ? PERSON_PART_NAMES[part.name] : undefined;
}

/** A module constant, as `EVENT_PARTS` is: the components `MessagePrimitive.Parts` draws a
 *  person's parts with, by the names `personPartOf` reads. */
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

/** A row's parts, or the deleted line in their place once its author withdrew the Dispatch
 *  message behind it: what `PostBody` is for a surface that renders a body itself. A row that
 *  draws the stored message (`StoredMessagePart`) draws its deleted line there, under its
 *  sender. */
export function CorrectedParts(): ReactNode {
  const { deleted } = useCorrection();
  const stored = useAuiState((state) =>
    state.message.content.some(
      (part) => part.type === "data" && part.name === DISPATCH_MESSAGE_PART
    )
  );
  return stored || deleted === null ? (
    <MessagePrimitive.Parts components={PERSON_PARTS} />
  ) : (
    <DeletedBody deleted={deleted} />
  );
}
