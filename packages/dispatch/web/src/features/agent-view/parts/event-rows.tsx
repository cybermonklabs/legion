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

/** A delivered message's body cut to its preview. */
function previewWords(body: string): string {
  const end = eventPreviewEnd(body);
  return end < body.length ? `${body.slice(0, end)}…` : body;
}

/** The words an event row shows of its event before a press opens it, apart from its sender's
 *  (`EVENT_ROWS`). */
export function eventWords(data: AgentEventData): string {
  return EVENT_ROWS[data.kind].words(data.body);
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

/** A delivered message's body, in a monospace block where the event says it is code. */
function eventBodyClass(code: boolean): string {
  return `${HELD_TEXT} ${code ? "font-mono text-xs" : ""}`;
}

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

/** A delivered message in its turn's held form: its sender, and its body's `words` as the folded
 *  card shows them, with their formatting owed, in a card `width` px wide. */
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
    node: (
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

/** A notice's line and the class its sender is named in. */
const NOTICE_LINE = "flex min-w-0 items-center gap-2";
const NOTICE_SOURCE = `shrink-0 font-medium ${HELD_TEXT}`;

/** A runtime notice (`AgentEventData`): one muted line that names what sent it, with the first
 *  line of its words cut to the line, and its exact words one press away. */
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

/** A notice in its turn's held form: its sender and the first line of its words, `words`, cut to
 *  the line. */
function heldNotice({ source }: AgentEventData, words: string): Held {
  return {
    height: XS_LINE_PX,
    node: (
      <div className={NOTICE_LINE}>
        <span className={NOTICE_SOURCE}>{source}</span>
        <TruncatedText className="min-w-0 flex-1" title={words}>
          {words}
        </TruncatedText>
      </div>
    ),
  };
}

/** A compaction's divider and the class its sender is named in. */
const DIVIDER = `flex items-center gap-2 text-xs ${textMutedOnCanvas}`;
const DIVIDER_SOURCE = `max-w-full shrink-0 font-medium ${HELD_TEXT}`;

/** A compaction: a divider that names what sent it and opens to the summary the runtime kept;
 *  one that kept none, as Codex's encrypted one, is the divider alone. */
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

/** A compaction in its turn's held form: the divider that names what sent it. */
function heldCompaction({ source }: AgentEventData): Held {
  return {
    height: XS_LINE_PX,
    node: (
      <div className={DIVIDER}>
        <span aria-hidden="true" className={`flex-1 border-t ${borderDefault}`} />
        <span className={DIVIDER_SOURCE}>{source}</span>
        <span aria-hidden="true" className={`flex-1 border-t ${borderDefault}`} />
      </div>
    ),
  };
}

/** Each kind of event row: the words it shows of its event before a press opens it, apart from
 *  its sender's - a delivered message's body cut to its preview, a notice's first line, and none
 *  of a compaction, whose divider names only its sender - its full row, and its held row, the
 *  words given, in a column `width` px wide. */
const EVENT_ROWS: Readonly<
  Record<
    AgentEventKind,
    {
      readonly words: (body: string) => string;
      readonly Row: (props: { data: AgentEventData }) => ReactNode;
      readonly held: (data: AgentEventData, words: string, width: number | null) => Held;
    }
  >
> = {
  compaction: { held: heldCompaction, Row: CompactionEvent, words: () => "" },
  delivered: { held: heldDelivered, Row: FoldedEvent, words: previewWords },
  notice: {
    held: heldNotice,
    Row: NoticeLine,
    words: (body) => body.split("\n").find((line) => line.trim() !== "") ?? "",
  },
};

/** An event's row in its turn's held form, in a column `width` px wide (`EVENT_ROWS`). */
export function heldEvent(data: AgentEventData, width: number | null): Held {
  return EVENT_ROWS[data.kind].held(data, eventWords(data), width);
}

/** A runtime event's or an Envoy card's words (`AgentEventData`), drawn by its kind. */
const EventPart: DataMessagePartComponent<AgentEventData> = ({ data }) => {
  const kind: AgentEventKind = data.kind;
  const { Row } = EVENT_ROWS[kind];
  return <Row data={data} />;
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
