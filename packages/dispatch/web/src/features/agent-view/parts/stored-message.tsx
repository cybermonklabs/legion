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
  type DispatchMessageData,
  readDispatchMarks,
} from "../dispatch-marks";
import { type Held, TurnParts, XS_LINE_PX } from "../turn-frames";
import { SENDER_LINE } from "./event-rows";
import { ImagesPart } from "./image";
import { SHELL_OUTPUT_PART, ShellOutputPart } from "./shell-output";
import { heldText, MarkdownText } from "./turn-parts";

export const REPLY_SENDER = "Reply via Dispatch";

export function useCorrection(): { deleted: PostDeletion | null; edited: string | undefined } {
  const at = useAuiState((state) => readDispatchMarks(state.message.metadata.custom).deleted?.at);
  const by = useAuiState((state) => readDispatchMarks(state.message.metadata.custom).deleted?.by);
  const edited = useAuiState((state) => readDispatchMarks(state.message.metadata.custom).edited);
  return { deleted: at === undefined ? null : { at, by: by ?? null }, edited };
}

const STORED = { type: "complete" } as const;

function SenderLine({
  data: { deleted, edited, sender },
  held,
}: {
  data: DispatchMessageData;
  held: boolean;
}): ReactNode {
  if (sender === undefined) return null;
  return (
    <p className={SENDER_LINE} data-testid="agent-event-source">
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

const StoredMessagePart: DataMessagePartComponent<DispatchMessageData> = ({ data }) => (
  <>
    <SenderLine data={data} held={false} />
    {data.deleted === undefined ? (
      <MarkdownText status={STORED} text={data.body} type="text" />
    ) : (
      <DeletedBody deleted={data.deleted} />
    )}
  </>
);

export function heldStored(data: DispatchMessageData, words: string, width: number | null): Held {
  const body =
    data.deleted === undefined
      ? heldText(words, width)
      : { children: <DeletedBody deleted={data.deleted} />, height: XS_LINE_PX };
  return {
    height: (data.sender === undefined ? 0 : XS_LINE_PX) + body.height,
    children: (
      <>
        <SenderLine data={data} held />
        {body.children}
      </>
    ),
  };
}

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

export type PersonPart = Extract<Part, { type: "data" | "text" }>;

export function personPartOf(part: Part): PersonPart | undefined {
  if (part.type === "text") return part;
  return part.type === "data" && Object.hasOwn(PERSON_PARTS.data.by_name, part.name)
    ? part
    : undefined;
}

export function holdsStored(content: readonly Part[]): boolean {
  return content.some((part) => part.type === "data" && part.name === DISPATCH_MESSAGE_PART);
}

export function deletedInPlace(stored: boolean, deleted: PostDeletion | null): PostDeletion | null {
  return stored ? null : deleted;
}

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
