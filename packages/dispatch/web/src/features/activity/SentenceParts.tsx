import { Fragment, type ReactNode } from "react";
import type { DispatchEvent, DisplayTree } from "../../api/types";
import { type AgentPart, AgentParts, askResolutionParts } from "../refs/AgentName";
import { askResolutionReason } from "../refs/actor";
import { MarkdownBody } from "../refs/MarkdownBody";
import { MarkdownPreview } from "../refs/MarkdownPreview";
import { EMPTY_CUT, type TaskCommentScope, WHOLE_TEXT } from "../refs/task-comments";
import { type TextSource, textSourceOf } from "../refs/text-references";

/**
 * A text of the record inside a sentence the dashboard writes - the question in `asked “…”`, the
 * question a reply answers, a resolution's reason - kept as a part until the sentence is drawn,
 * so the one reader reads it (`SentenceParts`) rather than the sentence carrying its source.
 */
export interface ProsePart {
  /** The text as it is stored. */
  readonly prose: string;
  readonly taskComments: TaskCommentScope;
  /** The record the text is - the ask whose question or reason it is, the comment or message
   *  whose body it is - whose document a `#id` in it names a question block of. */
  readonly source: TextSource | undefined;
  /** The reading Go made of it, where the event carries one (`DispatchEvent.trees`). */
  readonly tree: DisplayTree | undefined;
}

/** One part of an event's sentence: the dashboard's own words, an agent it names, or a text of
 *  the record. */
export type SentencePart = AgentPart | ProsePart;

/** The scope of the text an event's payload holds at `path`: an event body can be cut
 *  (`model.EventBody`), which its `body_truncated` says, and ask texts ride whole
 *  (`api/event_trees.go`). */
export function eventTextScope(event: DispatchEvent, path: string): TaskCommentScope {
  const cut =
    path === "payload.body" &&
    "body_truncated" in event.payload &&
    event.payload.body_truncated === true;
  return cut ? EMPTY_CUT : WHOLE_TEXT;
}

/** The text an event's payload holds at `path` (`payload.question`, `payload.resolution.reason`)
 *  as a part of the event's sentence, with the tree that rides beside the payload for it and the
 *  record the text is. */
export function eventProse(
  event: DispatchEvent,
  path: string,
  prose: string,
  source: TextSource | undefined
): ProsePart {
  return { prose, source, taskComments: eventTextScope(event, path), tree: event.trees?.[path] };
}

/** An ask event's question as a part of its sentence: the ask is the record the question is,
 *  whose document the events read names for its reader (`question_document`, absent from a live
 *  frame). */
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

/** An `ask.resolved` event's sentence: who resolved, retracted, declined or withdrew the ask
 *  (`askResolutionParts`), and after it the reason they gave, which is their own stored text. */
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

/**
 * Draws a sentence's parts: its words and the agents it names as `AgentParts` draws them, and
 * each text of the record through the renderer, with its record, so a reference in it is a link
 * reading as its target's name, as it is in the record's own body. No host of a sentence holds
 * it inside a link or a button, so its references link (R6): the reading list's `event-line`
 * (`DISPATCH_READING_SURFACES`).
 *
 * Two hosts give the sentence one line (`oneLine`): the Activity tab's line (`ActivityTab`,
 * through `ActivityLine`) and the margin's event line (`EventBody`). There a text of the record
 * is formatted and cut to that line (`MarkdownPreview` at one line), so `**held**` reads as bold
 * `held`, a list's items and a fence's command read on that line, and a long question ends in
 * the browser's own ellipsis rather than wrapping the row. A clamped preview is a box of its own,
 * which cannot sit inside a run of text, so a sentence that holds one is drawn as a row of its
 * parts: the sentence's own words sit beside the box and keep their spaces
 * (`whitespace-pre-wrap`, which a flex item's text would otherwise collapse at its edges).
 *
 * Every other host - Details' history on the issue page, the issue's pins - draws the sentence as
 * a run of text, and a text of the record in it is inline Markdown (`MarkdownBody`) that wraps
 * with the words around it, so the entry grows to every line the text takes, a reference's name
 * included once its target loads.
 */
export function SentenceParts({
  oneLine = false,
  parts,
  text,
}: {
  /** The host gives the sentence one line, so a text of the record in it is cut to that line. */
  oneLine?: boolean;
  parts: readonly SentencePart[];
  /** How the host marks up a part that is the dashboard's own words (`AgentParts`). */
  text?: (part: string, index: number) => ReactNode;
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
    const words = (
      <AgentParts
        parts={[part]}
        text={text === undefined ? undefined : (written) => text(written, index)}
      />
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
