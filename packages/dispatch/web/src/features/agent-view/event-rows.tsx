import { type DataMessagePartComponent, MessagePrimitive, useAuiState } from "@assistant-ui/react";
import {
  AGENT_STREAM_SOURCE_HEADING_SUFFIX,
  type AgentStreamEventKind,
} from "@legion/contracts/agent-stream";
import { DisclosureButton } from "@legion/design/ui";
import { type ReactNode, useId, useLayoutEffect, useRef, useState } from "react";

import { TruncatedText } from "../../components/TruncatedText";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  card,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { MarkdownBody } from "../refs/MarkdownBody";
import { ReferenceHostIs } from "../refs/reference-host";
import { EMPTY_CUT, WHOLE_TEXT } from "../refs/task-comments";
import { AgentImagesPart } from "./agent-images-part";
import { BackgroundResult } from "./BackgroundResult";
import { AGENT_EVENT_PART, AGENT_IMAGES_PART, type AgentEventData } from "./conversation";
import { FOLD_LINE } from "./fold-line";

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

function firstLine(body: string): string {
  let start = 0;
  while (start < body.length) {
    const end = body.indexOf("\n", start);
    const line = body.slice(start, end === -1 ? body.length : end).trim();
    if (line !== "") return line.slice(0, EVENT_PREVIEW_CHARS);
    if (end === -1) break;
    start = end + 1;
  }
  return "";
}

function OpenedBody({
  body,
  expanded,
  id,
  open,
}: {
  body: string;
  expanded: boolean;
  id: string;
  open: (expanded: boolean) => void;
}) {
  const folded = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const element = folded.current;
    if (element === null) return;
    if (expanded) element.removeAttribute("hidden");
    else element.setAttribute("hidden", "until-found");
    const found = () => open(true);
    element.addEventListener("beforematch", found);
    return () => element.removeEventListener("beforematch", found);
  }, [expanded, open]);
  return (
    <div id={id} ref={folded}>
      <div
        className={`mt-1 mb-2 whitespace-pre-wrap [overflow-wrap:anywhere] ${textPrimaryOnCanvas}`}
        data-testid="agent-event-body"
      >
        <ReferenceHostIs host="diff">
          <MarkdownBody
            markdown={body}
            surface="agent-event-words"
            taskComments={WHOLE_TEXT}
            variant="inline"
          />
        </ReferenceHostIs>
      </div>
    </div>
  );
}

function NoticeLine({ body, source }: { body: string; source: string }): ReactNode {
  const [expanded, setExpanded] = useState(false);
  const bodyId = useId();
  const whole = expanded || body === "";
  const sender = (
    <span
      className={`min-w-0 font-semibold ${whole ? "[overflow-wrap:anywhere]" : "flex max-w-[70%] shrink-0"}`}
      data-testid="agent-event-source"
    >
      {whole ? source : <TruncatedText title={source}>{source}</TruncatedText>}
    </span>
  );
  if (body === "") return <p className="flex min-h-8 items-center">{sender}</p>;
  return (
    <>
      <div className={`${FOLD_LINE} ${textMutedOnCanvas}`}>
        <DisclosureButton
          aria-controls={bodyId}
          data-testid="agent-event-toggle"
          dense
          onClick={() => setExpanded((open) => !open)}
          open={expanded}
        >
          {sender} <TruncatedText className="min-w-0 flex-1">{firstLine(body)}</TruncatedText>
        </DisclosureButton>
      </div>
      <OpenedBody body={body} expanded={expanded} id={bodyId} open={setExpanded} />
    </>
  );
}

function CompactionDivider({ body, source }: { body: string; source: string }): ReactNode {
  const [expanded, setExpanded] = useState(false);
  const bodyId = useId();
  const nameId = useId();
  const name = source.endsWith(AGENT_STREAM_SOURCE_HEADING_SUFFIX)
    ? source.slice(0, -AGENT_STREAM_SOURCE_HEADING_SUFFIX.length)
    : source;
  const rule = <span aria-hidden="true" className={`min-w-4 flex-1 border-t ${borderDefault}`} />;
  const label = (
    <span className="min-w-0 truncate" data-testid="agent-event-source" id={nameId}>
      {name}
    </span>
  );
  if (body === "") {
    return (
      <div className={`flex min-h-8 items-center gap-2 text-xs ${textMutedOnCanvas}`}>
        <hr aria-labelledby={nameId} className={`m-0 min-w-4 flex-1 ${borderDefault}`} />
        {label}
        {rule}
      </div>
    );
  }
  return (
    <>
      <div
        className={`flex min-h-8 items-center gap-2 text-xs any-pointer-coarse:min-h-11 ${textMutedOnCanvas}`}
      >
        {rule}
        <span className="flex min-w-0">
          <DisclosureButton
            aria-controls={bodyId}
            data-testid="agent-event-toggle"
            dense
            onClick={() => setExpanded((open) => !open)}
            open={expanded}
          >
            {label}
          </DisclosureButton>
        </span>
        {rule}
      </div>
      <OpenedBody body={body} expanded={expanded} id={bodyId} open={setExpanded} />
    </>
  );
}

function GenericEventPart({ data: { body, code, source } }: { data: AgentEventData }): ReactNode {
  const [expanded, setExpanded] = useState(false);
  const bodyId = useId();
  const previewEnd = eventPreviewEnd(body);
  const foldable = previewEnd < body.length;
  const EventBodyTag = code ? "pre" : "div";
  return (
    <>
      <ReferenceHostIs host="diff">
        <p
          className={`mb-1 text-xs font-semibold whitespace-pre-wrap [overflow-wrap:anywhere] ${textSecondaryOnCanvas}`}
          data-testid="agent-event-source"
        >
          <MarkdownBody
            markdown={source}
            surface="agent-event-words"
            taskComments={WHOLE_TEXT}
            variant="inline"
          />
        </p>
        {body === "" ? null : (
          <EventBodyTag
            className={`whitespace-pre-wrap [overflow-wrap:anywhere] ${code ? "font-mono text-xs" : ""}`}
            data-testid="agent-event-body"
            id={bodyId}
          >
            <MarkdownBody
              markdown={foldable && !expanded ? `${body.slice(0, previewEnd)}…` : body}
              surface="agent-event-words"
              taskComments={foldable && !expanded ? EMPTY_CUT : WHOLE_TEXT}
              variant="inline"
            />
          </EventBodyTag>
        )}
      </ReferenceHostIs>
      {foldable ? (
        <DisclosureButton
          aria-controls={bodyId}
          data-testid="agent-event-toggle"
          onClick={() => setExpanded((open) => !open)}
          open={expanded}
        >
          {expanded ? "Hide full event" : "Show full event"}
        </DisclosureButton>
      ) : null}
    </>
  );
}

const EventPart: DataMessagePartComponent<AgentEventData> = ({ data }) => {
  if (data.backgroundJobs !== undefined) {
    return (
      <BackgroundResult
        body={data.body}
        jobsTruncated={data.backgroundJobsTruncated}
        jobs={data.backgroundJobs}
        source={data.source}
      />
    );
  }
  switch (data.kind) {
    case "notice":
      return <NoticeLine body={data.body} source={data.source} />;
    case "compaction":
      return <CompactionDivider body={data.body} source={data.source} />;
    default:
      return <GenericEventPart data={data} />;
  }
};

const EVENT_PARTS = {
  data: { by_name: { [AGENT_EVENT_PART]: EventPart, [AGENT_IMAGES_PART]: AgentImagesPart } },
};

const ROW_CLASSES: Readonly<Record<AgentStreamEventKind, string>> = {
  compaction: "mt-4 min-w-0",
  notice: `mt-2 min-w-0 text-xs ${textMutedOnCanvas}`,
};

export const ReplyFailurePart: DataMessagePartComponent<AgentEventData> = ({ data }) => (
  <div className={ROW_CLASSES.notice} data-event-kind="notice" data-testid="agent-reply-failure">
    <NoticeLine body={data.body} source={data.source} />
  </div>
);

export function EventMessage({ turn }: { turn: string }): ReactNode {
  const kind = useAuiState((state) => {
    for (const part of state.message.content) {
      if (part.type === "data" && part.name === AGENT_EVENT_PART) {
        return (part.data as AgentEventData).kind;
      }
    }
    return undefined;
  });
  return (
    <div
      className={
        kind === undefined
          ? `mt-4 min-w-0 rounded-lg border px-3 py-2 text-sm ${card} ${borderDefault} ${textPrimaryOnCanvas}`
          : ROW_CLASSES[kind]
      }
      data-event-kind={kind}
      data-message-id={turn}
      data-testid="agent-message-event"
    >
      <MessagePrimitive.Parts components={EVENT_PARTS} />
    </div>
  );
}
