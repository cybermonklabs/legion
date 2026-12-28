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
import { BackgroundResult, heldBackgroundResult } from "../BackgroundResult";
import {
  AGENT_EVENT_PART,
  AGENT_IMAGES_PART,
  type AgentEventData,
  type AgentEventKind,
} from "../conversation";
import { TurnHoldsTheLine } from "../reasoning-body";
import {
  CARD_INSET,
  EventFrame,
  HELD_TEXT,
  type Held,
  heldLines,
  SM_LINE_PX,
  smLines,
  XS_LINE_PX,
} from "../turn-frames";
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

function previewWords(body: string): string {
  const end = eventPreviewEnd(body);
  return end < body.length ? `${body.slice(0, end)}…` : body;
}

export function eventWords(data: AgentEventData): string {
  return EVENT_ROWS[data.kind].words(data.body);
}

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

export const SENDER_LINE = `mb-1 text-xs font-semibold whitespace-pre-wrap [overflow-wrap:anywhere] ${textSecondaryOnCanvas}`;

function eventBodyClass(code: boolean): string {
  return `${HELD_TEXT} ${code ? "font-mono text-xs" : ""}`;
}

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
          <EventBodyTag className={eventBodyClass(code)} data-testid="agent-event-body" id={bodyId}>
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

function heldDelivered(
  { body, code, source }: AgentEventData,
  words: string,
  width: number | null
): Held {
  const EventBodyTag = code ? "pre" : "div";
  return {
    height:
      CARD_INSET.down +
      XS_LINE_PX +
      (code ? heldLines(words, width) * XS_LINE_PX : smLines(words, width) * SM_LINE_PX),
    children: (
      <>
        <p className={SENDER_LINE}>{source}</p>
        {body === "" ? null : (
          <EventBodyTag className={eventBodyClass(code)} data-markdown-pending="true">
            {words}
          </EventBodyTag>
        )}
      </>
    ),
  };
}

const NOTICE_LINE = "flex min-w-0 items-center gap-2";
const NOTICE_SOURCE = `shrink-0 font-medium ${HELD_TEXT}`;

function NoticeLine({ data }: { data: AgentEventData }): ReactNode {
  const { body, source } = data;
  const [expanded, setExpanded] = useState(false);
  const bodyId = useId();
  const first = eventWords(data);
  return (
    <ReferenceHostIs host="diff">
      <div className={NOTICE_LINE}>
        <span className={NOTICE_SOURCE} data-testid="agent-event-source">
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

function heldNotice({ source }: AgentEventData, words: string): Held {
  return {
    height: XS_LINE_PX,
    children: (
      <div className={NOTICE_LINE}>
        <span className={NOTICE_SOURCE}>{source}</span>
        <TruncatedText className="min-w-0 flex-1" title={words}>
          {words}
        </TruncatedText>
      </div>
    ),
  };
}

const DIVIDER = `flex items-center gap-2 text-xs ${textMutedOnCanvas}`;
const DIVIDER_SOURCE = `max-w-full shrink-0 font-medium ${HELD_TEXT}`;

function CompactionEvent({ data: { body, source } }: { data: AgentEventData }): ReactNode {
  const [expanded, setExpanded] = useState(false);
  const sourceId = useId();
  const bodyId = useId();
  return (
    <ReferenceHostIs host="diff">
      <div className={DIVIDER}>
        <hr aria-labelledby={sourceId} className={`flex-1 ${borderDefault}`} />
        <span className={DIVIDER_SOURCE} data-testid="agent-event-source" id={sourceId}>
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

function heldCompaction({ source }: AgentEventData): Held {
  return {
    height: XS_LINE_PX,
    children: (
      <div className={DIVIDER}>
        <span aria-hidden="true" className={`flex-1 border-t ${borderDefault}`} />
        <span className={DIVIDER_SOURCE}>{source}</span>
        <span aria-hidden="true" className={`flex-1 border-t ${borderDefault}`} />
      </div>
    ),
  };
}

const EVENT_ROWS: Readonly<
  Record<
    AgentEventKind,
    {
      readonly words: (body: string) => string;
      readonly held: (data: AgentEventData, words: string, width: number | null) => Held;
    }
  >
> = {
  compaction: { held: heldCompaction, words: () => "" },
  delivered: { held: heldDelivered, words: previewWords },
  notice: {
    held: heldNotice,
    words: (body) => body.split("\n").find((line) => line.trim() !== "") ?? "",
  },
};

export function heldEvent(data: AgentEventData, width: number | null): Held {
  if (data.kind === "notice" && data.backgroundJobs !== undefined) {
    return heldBackgroundResult(data.backgroundJobs, width);
  }
  return EVENT_ROWS[data.kind].held(data, eventWords(data), width);
}

const EventPart: DataMessagePartComponent<AgentEventData> = ({ data }) => {
  switch (data.kind) {
    case "compaction":
      return <CompactionEvent data={data} />;
    case "delivered":
      return <FoldedEvent data={data} />;
    case "notice":
      if (data.backgroundJobs !== undefined) {
        return (
          <BackgroundResult
            body={data.body}
            jobs={data.backgroundJobs}
            jobsTruncated={data.backgroundJobsTruncated}
            source={data.source}
          />
        );
      }
      return <NoticeLine data={data} />;
  }
};

const EVENT_PARTS = {
  data: { by_name: { [AGENT_EVENT_PART]: EventPart, [AGENT_IMAGES_PART]: ImagesPart } },
};

export function EventMessage({ kind, turn }: { kind: AgentEventKind; turn: string }): ReactNode {
  return (
    <EventFrame continued={useContinuedTurn(turn)} kind={kind} turn={turn}>
      <MessagePrimitive.Parts components={EVENT_PARTS} />
    </EventFrame>
  );
}
