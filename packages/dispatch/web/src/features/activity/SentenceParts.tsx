import type { DispatchEvent, DisplayTree } from "@legion/contracts";
import { Fragment, type ReactNode } from "react";
import { AgentName, type AgentPart, askResolutionParts } from "../refs/AgentName";
import { askResolutionReason } from "../refs/actor";
import { MarkdownBody } from "../refs/MarkdownBody";
import { MarkdownPreview } from "../refs/MarkdownPreview";
import { EMPTY_CUT, type TaskCommentScope, WHOLE_TEXT } from "../refs/task-comments";
import { type TextSource, textSourceOf } from "../refs/text-references";

export interface ProsePart {
  readonly prose: string;
  readonly taskComments: TaskCommentScope;
  readonly source: TextSource | undefined;
  readonly tree: DisplayTree | undefined;
}

export type SentencePart = AgentPart | ProsePart;

export function eventTextScope(event: DispatchEvent, path: string): TaskCommentScope {
  const cut =
    path === "payload.body" &&
    "body_truncated" in event.payload &&
    event.payload.body_truncated === true;
  return cut ? EMPTY_CUT : WHOLE_TEXT;
}

export function eventProse(
  event: DispatchEvent,
  path: string,
  prose: string,
  source: TextSource | undefined
): ProsePart {
  return { prose, source, taskComments: eventTextScope(event, path), tree: event.trees?.[path] };
}

export function askQuestionProse(
  event: DispatchEvent & { readonly payload: { readonly id: string; readonly question: string } }
): ProsePart {
  return eventProse(
    event,
    "payload.question",
    event.payload.question,
    textSourceOf("ask", event.payload.id, event.issue_key, event.question_document)
  );
}

export function askResolvedParts(
  event: Extract<DispatchEvent, { type: "ask.resolved" }>
): SentencePart[] {
  const { resolution } = event.payload;
  const reason = askResolutionReason(resolution);
  return reason === undefined
    ? askResolutionParts(resolution)
    : [
        ...askResolutionParts(resolution),
        " - ",
        eventProse(
          event,
          "payload.resolution.reason",
          reason,
          textSourceOf("ask", event.payload.id, event.issue_key, event.question_document)
        ),
      ];
}

function isProse(part: SentencePart): part is ProsePart {
  return typeof part === "object" && "prose" in part;
}

export function SentenceParts({
  children,
  oneLine = false,
  parts,
}: {
  children?: (part: string, index: number) => ReactNode;
  oneLine?: boolean;
  parts: readonly SentencePart[];
}): ReactNode {
  const clamped = oneLine && parts.some(isProse);
  const drawn = parts.map((part, index) => {
    if (isProse(part)) {
      return (
        // biome-ignore lint/suspicious/noArrayIndexKey: the parts are one fixed sentence, in order.
        <Fragment key={index}>
          {oneLine ? (
            <MarkdownPreview
              taskComments={part.taskComments}
              className="min-w-0"
              lines={1}
              markdown={part.prose}
              source={part.source}
              surface="event-line"
              tree={part.tree}
              wholeText
            />
          ) : (
            <MarkdownBody
              taskComments={part.taskComments}
              markdown={part.prose}
              source={part.source}
              surface="event-line"
              tree={part.tree}
              variant="inline"
              wholeText
            />
          )}
        </Fragment>
      );
    }
    const words =
      typeof part !== "string" ? (
        <AgentName {...part} inline />
      ) : children === undefined ? (
        part
      ) : (
        children(part, index)
      );
    return (
      // biome-ignore lint/suspicious/noArrayIndexKey: the parts are one fixed sentence, in order.
      <Fragment key={index}>
        {clamped && typeof part === "string" ? (
          <span className="whitespace-pre-wrap">{words}</span>
        ) : (
          words
        )}
      </Fragment>
    );
  });
  return clamped ? <span className="inline-flex max-w-full items-baseline">{drawn}</span> : drawn;
}
