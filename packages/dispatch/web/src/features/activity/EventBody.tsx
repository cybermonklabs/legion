import type { AskAnswer, DispatchEvent, DisplayTree } from "@legion/contracts";
import { actorActText } from "@legion/contracts/actor-label";
import { Fragment, type ReactNode } from "react";
import { Link } from "react-router-dom";
import { Timestamp } from "../../components/list/age";
import { textPrimaryOnSurface } from "../../theme/classes";
import { linkText, textMutedOnSurface } from "../../theme/shell-classes";
import { AskOptionList } from "../ask-body/AskOptionList";
import { takeBackKind } from "../ask-body/answer-change";
import { ASK_RECORD_WORDS } from "../ask-body/ask-body-words";
import { eventDescription } from "../issue/event-description";
import { AskResolutionLine } from "../refs/AgentName";
import { askResolutionReason } from "../refs/actor";
import { MarkdownBody } from "../refs/MarkdownBody";
import { PostBody } from "../refs/PostBody";
import { EditedMark } from "../refs/PostMarks";
import { buildIssuePath } from "../refs/page-routes";
import { postDeletion } from "../refs/post-marks";
import { buildReferencePath, itemRoute } from "../refs/routes";
import { WHOLE_TEXT } from "../refs/task-comments";
import { type TextSource, textSourceOf } from "../refs/text-references";
import { eventTextScope, SentenceParts } from "./SentenceParts";

type AskEvent = Extract<DispatchEvent, { type: "ask.opened" | "ask.answered" | "ask.resolved" }>;

export function isAskEvent(event: DispatchEvent): event is AskEvent {
  return (
    event.type === "ask.opened" || event.type === "ask.answered" || event.type === "ask.resolved"
  );
}

function payloadTree(event: DispatchEvent, path: string): DisplayTree | undefined {
  return event.trees?.[path];
}

function EarlierAnswer({
  answer,
  event,
  lead,
  onRendered,
  path,
  source,
}: {
  answer: AskAnswer;
  event: DispatchEvent;
  lead: string;
  onRendered?: () => void;
  path: string;
  source: TextSource | undefined;
}): ReactNode {
  const selected = answer.selected ?? [];
  const text = answer.text ?? "";
  return (
    <p className={`mt-1 text-xs ${textMutedOnSurface}`}>
      <s>
        {lead}{" "}
        {selected.map((label, index) => (
          <Fragment key={label}>
            {index === 0 ? null : ", "}
            {}
            <MarkdownBody
              taskComments={WHOLE_TEXT}
              markdown={label}
              onRendered={onRendered}
              source={source}
              surface="earlier-chosen-option"
              tree={payloadTree(event, `${path}.selected.${index}`)}
              variant="inline"
              wholeText
            />
          </Fragment>
        ))}
        {selected.length === 0 || text === "" ? null : " - "}
        {text === "" ? null : (
          <MarkdownBody
            taskComments={WHOLE_TEXT}
            markdown={text}
            onRendered={onRendered}
            source={source}
            surface="activity-event-body"
            tree={payloadTree(event, `${path}.text`)}
            variant="inline"
            wholeText
          />
        )}
      </s>
    </p>
  );
}

function AskEventBody({
  event,
  onRendered,
}: {
  event: AskEvent;
  onRendered?: () => void;
}): ReactNode {
  const source = textSourceOf("ask", event.payload.id, event.issue_key, event.question_document);
  const { answer, question, options, resolution, created_at } = event.payload;
  const resolutionReason = resolution === undefined ? undefined : askResolutionReason(resolution);
  const withdrawn = event.type === "ask.opened" ? event.payload.withdrawn_answer : undefined;
  const previous = event.type === "ask.answered" ? event.payload.previous_answer : undefined;
  const optionsWithTrees = options.map((option, index) => ({
    ...option,
    description_tree: payloadTree(event, `payload.options.${index}.description`),
    label_tree: payloadTree(event, `payload.options.${index}.label`),
  }));
  return (
    <>
      <p className={`text-sm font-medium ${textPrimaryOnSurface}`}>
        {event.type !== "ask.opened"
          ? "Ask:"
          : withdrawn === undefined
            ? "Ask opened:"
            : `${ASK_RECORD_WORDS.take_back[takeBackKind(event.payload, withdrawn)].taken}:`}
      </p>
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown={question}
        onRendered={onRendered}
        source={source}
        surface="activity-event-body"
        tree={payloadTree(event, "payload.question")}
        wholeText
      />
      <AskOptionList options={optionsWithTrees} selected={answer?.selected ?? []} source={source} />
      <p className={`mt-2 text-xs ${textMutedOnSurface}`}>
        Opened <Timestamp at={created_at} />
      </p>
      {withdrawn === undefined ? null : (
        <EarlierAnswer
          answer={withdrawn}
          event={event}
          lead="taken back:"
          onRendered={onRendered}
          path="payload.withdrawn_answer"
          source={source}
        />
      )}
      {answer === null ? null : (
        <>
          <p className={`mt-1 text-xs ${textMutedOnSurface}`}>
            Answered by {actorActText(answer.user, answer.act)} <Timestamp at={answer.at} />
          </p>
          {answer.text === null || answer.text === "" ? null : (
            <div className="mt-2">
              <MarkdownBody
                taskComments={WHOLE_TEXT}
                markdown={answer.text}
                onRendered={onRendered}
                source={source}
                surface="activity-event-body"
                tree={payloadTree(event, "payload.answer.text")}
                wholeText
              />
            </div>
          )}
          {previous === undefined ? null : (
            <EarlierAnswer
              answer={previous}
              event={event}
              lead="was:"
              onRendered={onRendered}
              path="payload.previous_answer"
              source={source}
            />
          )}
        </>
      )}
      {resolution === undefined ? null : (
        <p className={`mt-1 text-xs ${textMutedOnSurface}`}>
          <AskResolutionLine resolution={resolution} />
          {resolutionReason === undefined ? null : (
            <>
              {" "}
              -{" "}
              <MarkdownBody
                taskComments={WHOLE_TEXT}
                markdown={resolutionReason}
                onRendered={onRendered}
                source={source}
                surface="activity-event-body"
                tree={payloadTree(event, "payload.resolution.reason")}
                variant="inline"
                wholeText
              />
            </>
          )}{" "}
          <Timestamp at={resolution.at} />
        </p>
      )}
    </>
  );
}

type BodyEvent = Extract<
  DispatchEvent,
  { type: "comment.answered" | "comment.created" | "message.answered" | "message.created" }
>;

function isBodyEvent(event: DispatchEvent): event is BodyEvent {
  return (
    event.type === "message.created" ||
    event.type === "message.answered" ||
    event.type === "comment.created" ||
    event.type === "comment.answered"
  );
}

export function EventEditedMark({ event }: { event: DispatchEvent }): ReactNode {
  return isBodyEvent(event) ? (
    <EditedMark at={event.payload.edited_at} deleted={postDeletion(event.payload)} />
  ) : null;
}

function wholeItemPath(event: BodyEvent): string | undefined {
  if (event.issue_key !== null) {
    return buildIssuePath({
      id: event.payload.id,
      key: event.issue_key,
      kind: event.type.startsWith("message.") ? "message" : "comment",
    });
  }
  if (event.type !== "comment.created" && event.type !== "comment.answered") return undefined;
  const { artifact_slug: slug, project_key: project } = event.payload;
  if (project === undefined || slug === undefined) return undefined;
  const route = itemRoute("comment", { id: event.payload.id, issue_key: null }, { project, slug });
  return route === undefined ? undefined : buildReferencePath(route);
}

export function EventBody({
  event,
  onRendered,
}: {
  event: DispatchEvent;
  onRendered?: () => void;
}): ReactNode {
  if (isAskEvent(event)) {
    return <AskEventBody event={event} onRendered={onRendered} />;
  }
  if (isBodyEvent(event)) {
    const message = event.type.startsWith("message.");
    const deleted = postDeletion(event.payload);
    const whole =
      deleted === null && event.payload.body_truncated === true ? wholeItemPath(event) : undefined;
    return (
      <>
        <PostBody
          taskComments={eventTextScope(event, "payload.body")}
          deleted={deleted}
          markdown={event.payload.body ?? ""}
          onRendered={onRendered}
          source={textSourceOf(
            message ? "message" : "comment",
            event.payload.id,
            event.issue_key,
            event.question_document,
            event.actor.kind
          )}
          surface="activity-event-body"
          tree={payloadTree(event, "payload.body")}
          wholeText
        />
        {whole === undefined ? null : (
          <p className="mt-1 text-xs">
            <Link className={`dispatch-inline-link underline ${linkText}`} to={whole}>
              {message ? "Read the whole message" : "Read the whole comment"}
            </Link>
          </p>
        )}
      </>
    );
  }
  return (
    <p className={`font-medium ${textPrimaryOnSurface}`}>
      <SentenceParts oneLine parts={eventDescription(event)} />
    </p>
  );
}
