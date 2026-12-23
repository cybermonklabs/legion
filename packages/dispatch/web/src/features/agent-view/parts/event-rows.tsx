import { type DataMessagePartComponent, MessagePrimitive } from "@assistant-ui/react";
import { type ReactNode, useContext, useId, useState } from "react";

import { DisclosureToggle } from "../../../components/DisclosureToggle";
import { TruncatedText } from "../../../components/TruncatedText";
import { textMutedOnCanvas } from "../../../theme/classes";
import {
  borderDefault,
  textSecondaryOnCanvas,
  textSecondaryOnSurface,
} from "../../../theme/shell-classes";
import { MarkdownBody } from "../../refs/MarkdownBody";
import { ReferenceHostIs } from "../../refs/reference-host";
import { EMPTY_CUT, WHOLE_TEXT } from "../../refs/task-comments";
import {
  AGENT_EVENT_PART,
  AGENT_IMAGES_PART,
  type AgentEventData,
  type AgentEventKind,
} from "../conversation";
import { TurnHoldsTheLine } from "../reasoning-body";
import { EventFrame } from "../turn-frames";
import { ImagesPart } from "./image";
import { useContinuedTurn } from "./tool-group";

const EVENT_PREVIEW_CHARS = 480;
const EVENT_PREVIEW_LINES = 6;

function eventPreviewEnd(body: string): number {
  const end = Math.min(body.length, EVENT_PREVIEW_CHARS);
  let lines = 1;
  for (let offset = 0; offset < end; offset += 1) {
    if (body[offset] !== "\n") continue;
    lines += 1;
    if (lines > EVENT_PREVIEW_LINES) return offset;
  }
  return end > 0 && (body.codePointAt(end - 1) ?? 0) > 0xffff ? end - 1 : end;
}

/** The words an event row shows of its event before a press opens it, apart from its sender's: a
 *  delivered message's body cut to its preview, a notice's first line, and none of a compaction,
 *  whose divider names only its sender. */
export function eventWords({ body, kind }: AgentEventData): string {
  switch (kind) {
    case "compaction":
      return "";
    case "notice":
      return body.split("\n").find((line) => line.trim() !== "") ?? "";
    default: {
      const end = eventPreviewEnd(body);
      return end < body.length ? `${body.slice(0, end)}…` : body;
    }
  }
}

/** An event's words as the stream wrote them: the literal host draws their characters, never
 *  Markdown read from them. */
function EventWords({ markdown, cut }: { markdown: string; cut: boolean }): ReactNode {
  const turnHoldsTheLine = useContext(TurnHoldsTheLine);
  return (
    <MarkdownBody
      keepsPlace={!turnHoldsTheLine}
      markdown={markdown}
      surface="agent-event-words"
      taskComments={cut ? EMPTY_CUT : WHOLE_TEXT}
      variant="inline"
    />
  );
}

/** The sender line of a message delivered to the agent: a delivered event's card's, and that of
 *  a message Dispatch holds (`StoredMessagePart`). */
export const SENDER_LINE = `mb-1 text-xs font-semibold whitespace-pre-wrap [overflow-wrap:anywhere] ${textSecondaryOnCanvas}`;

/** A message delivered to the agent (`AgentEventData`): its sender, and its body, which folds to
 *  a preview past `EVENT_PREVIEW_LINES` lines or `EVENT_PREVIEW_CHARS` characters, in a card. */
function FoldedEvent({ data }: { data: AgentEventData }): ReactNode {
  const { body, code, source } = data;
  const [expanded, setExpanded] = useState(false);
  const bodyId = useId();
  const foldable = eventPreviewEnd(body) < body.length;
  const EventBodyTag = code ? "pre" : "div";
  return (
    <>
      <ReferenceHostIs host="diff">
        <p className={SENDER_LINE} data-testid="agent-event-source">
          <EventWords cut={false} markdown={source} />
        </p>
        {body === "" ? null : (
          <EventBodyTag
            className={`whitespace-pre-wrap [overflow-wrap:anywhere] ${code ? "font-mono text-xs" : ""}`}
            data-testid="agent-event-body"
            id={bodyId}
          >
            <EventWords cut={foldable && !expanded} markdown={expanded ? body : eventWords(data)} />
          </EventBodyTag>
        )}
      </ReferenceHostIs>
      {foldable ? (
        <DisclosureToggle
          controls={bodyId}
          expanded={expanded}
          label={expanded ? "Hide full event" : "Show full event"}
          onToggle={() => setExpanded((open) => !open)}
          testId="agent-event-toggle"
          textClassName={textSecondaryOnSurface}
        />
      ) : null}
    </>
  );
}

/** A runtime notice (`AgentEventData`): one muted line that names what sent it, with the first
 *  line of its words cut to the line, and its exact words one press away. */
function NoticeLine({ data }: { data: AgentEventData }): ReactNode {
  const { body, source } = data;
  const [expanded, setExpanded] = useState(false);
  const bodyId = useId();
  const first = eventWords(data);
  return (
    <ReferenceHostIs host="diff">
      <div className="flex min-w-0 items-center gap-2">
        <span
          className="shrink-0 font-medium whitespace-pre-wrap [overflow-wrap:anywhere]"
          data-testid="agent-event-source"
        >
          <EventWords cut={false} markdown={source} />
        </span>
        {expanded ? null : (
          <TruncatedText className="min-w-0 flex-1" title={first}>
            {first}
          </TruncatedText>
        )}
        {body === "" ? null : (
          <DisclosureToggle
            controls={bodyId}
            expanded={expanded}
            label={expanded ? "Hide notice" : "Show notice"}
            onToggle={() => setExpanded((open) => !open)}
            testId="agent-event-toggle"
            textClassName={textMutedOnCanvas}
          />
        )}
      </div>
      {body === "" ? null : (
        <div
          className="whitespace-pre-wrap [overflow-wrap:anywhere]"
          data-testid={expanded ? "agent-event-body" : undefined}
          id={bodyId}
        >
          {expanded ? <EventWords cut={false} markdown={body} /> : null}
        </div>
      )}
    </ReferenceHostIs>
  );
}

/** A compaction: a divider that names what sent it and opens to the summary the runtime kept;
 *  one that kept none, as Codex's encrypted one, is the divider alone. */
function CompactionEvent({ data: { body, source } }: { data: AgentEventData }): ReactNode {
  const [expanded, setExpanded] = useState(false);
  const sourceId = useId();
  const bodyId = useId();
  return (
    <ReferenceHostIs host="diff">
      <div className={`flex items-center gap-2 text-xs ${textMutedOnCanvas}`}>
        <hr aria-labelledby={sourceId} className={`flex-1 ${borderDefault}`} />
        <span
          className="max-w-full shrink-0 font-medium whitespace-pre-wrap [overflow-wrap:anywhere]"
          data-testid="agent-event-source"
          id={sourceId}
        >
          <EventWords cut={false} markdown={source} />
        </span>
        <span aria-hidden="true" className={`flex-1 border-t ${borderDefault}`} />
      </div>
      {body === "" ? null : (
        <div className="flex flex-col items-center">
          <DisclosureToggle
            controls={bodyId}
            expanded={expanded}
            label={expanded ? "Hide summary" : "Show summary"}
            onToggle={() => setExpanded((open) => !open)}
            testId="agent-event-toggle"
            textClassName={textMutedOnCanvas}
          />
          <div
            className={`w-full text-xs whitespace-pre-wrap [overflow-wrap:anywhere] ${textMutedOnCanvas}`}
            data-testid={expanded ? "agent-event-body" : undefined}
            id={bodyId}
          >
            {expanded ? <EventWords cut={false} markdown={body} /> : null}
          </div>
        </div>
      )}
    </ReferenceHostIs>
  );
}

/** A runtime event's or an Envoy card's words (`AgentEventData`), drawn by its kind. */
const EventPart: DataMessagePartComponent<AgentEventData> = ({ data }) => {
  switch (data.kind) {
    case "compaction":
      return <CompactionEvent data={data} />;
    case "notice":
      return <NoticeLine data={data} />;
    default:
      return <FoldedEvent data={data} />;
  }
};

/** A module constant: `MessagePrimitive.Parts` draws a part again whenever the `data` it is
 *  given is a new object. */
const EVENT_PARTS = {
  data: { by_name: { [AGENT_EVENT_PART]: EventPart, [AGENT_IMAGES_PART]: ImagesPart } },
};

/** An event row. A notice that a run of subagent calls holds (`thread-runs.ts`) draws in the
 *  run's box, with no gap of its own above it. */
export function EventMessage({ kind, turn }: { kind: AgentEventKind; turn: string }): ReactNode {
  return (
    <EventFrame continued={useContinuedTurn(turn)} kind={kind} turn={turn}>
      <MessagePrimitive.Parts components={EVENT_PARTS} />
    </EventFrame>
  );
}
