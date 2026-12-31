import { Button, PaletteScope } from "@legion/design/ui";
import { Fragment, type ReactNode } from "react";
import { Link } from "react-router-dom";
import type { Artifact, HandoffSummary } from "../../api/types";
import { Timestamp } from "../../components/list/age";
import { PinButton } from "../../components/PinButton";
import {
  pageHairBg,
  pageKindTag,
  pageMarkBg,
  pageRowAct,
  pageStateText,
  pageStatusProgressText,
} from "../../theme/classes";
import {
  pageInkText,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
} from "../../theme/shell-classes";
import { ActivityLine } from "../activity/ActivityLine";
import { activityDescription } from "../activity/activity-model";
import { type SentencePart, SentenceParts } from "../activity/SentenceParts";
import { DeliveryRecipient } from "../conversation/DeliveryRecipient";
import { HISTORY_ENTRY_ATTRIBUTE } from "../margin/details-focus-keeper";
import { KEEPS_DETAILS_ATTRIBUTE } from "../margin/details-links";
import { AgentName } from "../refs/AgentName";
import { MarkdownBody } from "../refs/MarkdownBody";
import { EditedMark } from "../refs/PostMarks";
import { buildIssuePath } from "../refs/page-routes";
import { buildReferencePath, documentRoute } from "../refs/routes";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import { PHONE_VIEWPORT_QUERY, useMediaQuery } from "../shell/useDialog";
import { Identifier, RunAgent, Time } from "../steps/StepsTab";
import type { ShownState, StepRow } from "../steps/steps-model";
import { type HandoffFold, HistoryHandoff, NoValue } from "./HistoryHandoff";
import type { HandoffBodyReads } from "./handoff-band";
import type {
  HistoryBlock,
  HistoryDay,
  HistoryEntry,
  HistoryTurn,
  NamedBlock,
} from "./history-model";
import { useMarginDrawer } from "./margin-slot";
import { DeletedLine, renderNodeLineName, useNodeLine } from "./node-line";
import { useOutlineWriter } from "./outline-writer";
import { authorText, pageChrome, pressLine } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";
import { ROW_LINK } from "./row-references";
import { useThreadsOpen } from "./threads-open";

const ENTRY = `ml-1 border-l-2 pt-1 pb-1.5 pl-3.5 text-xs leading-[18px] ${pageLineBorder} ${pageMutedText}`;

const TIME = `mr-1.5 ${pageQuietText}`;

const AUTHOR = `font-semibold ${pageInkText}`;

const WORDS = `mt-0.5 min-w-0 text-sm leading-5 [overflow-wrap:anywhere] ${pageKindTag.issue}`;

export function runKeys(
  days: readonly HistoryDay[],
  held: Map<number, string>
): ReadonlyMap<string, string> {
  const keys = new Map<string, string>();
  const taken = new Set<string>();
  for (const day of days) {
    for (const entry of day.entries) {
      if (entry.kind !== "uploads") continue;
      let key = entry.id;
      for (const file of entry.files) {
        const kept = held.get(file.id);
        if (kept !== undefined && !taken.has(kept)) {
          key = kept;
          break;
        }
      }
      for (let count = 1; taken.has(key); count += 1) key = `${entry.id}:${count}`;
      taken.add(key);
      keys.set(entry.id, key);
      for (const file of entry.files) held.set(file.id, key);
    }
  }
  return keys;
}

export function Entry({
  addressed,
  bodies,
  drawnId,
  entry,
  fold,
  issueKey,
  item,
  onPin,
  pinned,
  readableConversations,
}: {
  addressed: string | undefined;
  bodies: HandoffBodyReads;
  drawnId: string;
  entry: HistoryEntry;
  fold: HandoffFold;
  issueKey: string;
  item: string | undefined;
  onPin: (eventId: number) => void;
  pinned: (eventId: number) => boolean;
  readableConversations: ReadonlySet<string>;
}): ReactNode {
  if (entry.kind === "unread") {
    return (
      <li
        aria-label={CONTROL_LABELS.history_unread}
        className={`my-1 flex items-center gap-3 text-xs leading-[18px] font-semibold ${pageInkText}`}
        {...pageChrome}
      >
        <span className={`h-px flex-1 ${pageHairBg}`} />
        {CONTROL_LABELS.history_unread}
        <span className={`h-px flex-1 ${pageHairBg}`} />
      </li>
    );
  }
  const marked = addressed === entry.id;
  const mark = marked ? ` rounded-r-md ${pageMarkBg}` : "";
  if (entry.kind === "run") {
    const bare = entry.handoff === undefined;
    return (
      <li
        aria-current={marked ? "true" : undefined}
        aria-label={
          bare
            ? `${CONTROL_LABELS.history_run}: ${CONTROL_LABELS.steps_task} ${entry.task}, ${STEP_FIELDS.step} ${entry.row.label}`
            : undefined
        }
        className={`${ENTRY} flex min-w-0 flex-col gap-1${mark}`}
        data-event-seq={entry.seq}
        data-step-run={entry.row.id}
        tabIndex={bare ? -1 : undefined}
        {...{ [HISTORY_ENTRY_ATTRIBUTE]: drawnId }}
      >
        <RunFields row={entry.row} task={entry.task} />
        {entry.handoff === undefined ? null : (
          <div className="flex min-w-0 flex-wrap items-baseline gap-x-2">
            <HandoffParts
              bodies={bodies}
              fold={fold}
              handoff={entry.handoff}
              onPin={onPin}
              pinned={pinned}
              readableConversations={readableConversations}
              recorded={entry.recorded}
            />
          </div>
        )}
      </li>
    );
  }
  if (entry.kind === "handoff") {
    return (
      <li
        aria-current={marked ? "true" : undefined}
        className={`${ENTRY} flex min-w-0 flex-wrap items-baseline gap-x-2${mark}`}
        data-event-seq={entry.seq}
        {...{ [HISTORY_ENTRY_ATTRIBUTE]: drawnId }}
      >
        <HandoffParts
          bodies={bodies}
          fold={fold}
          handoff={entry.handoff}
          onPin={onPin}
          pinned={pinned}
          readableConversations={readableConversations}
          recorded={entry.recorded}
        />
      </li>
    );
  }
  const head = (
    <>
      <Timestamp at={entry.at} className={TIME} />
      <span className={AUTHOR}>
        <AgentName actor={entry.author} inline />
      </span>{" "}
    </>
  );
  if (entry.kind === "event") {
    const isPinned = pinned(entry.event.id);
    return (
      <li
        className={`${ENTRY} flex min-w-0 flex-wrap items-baseline gap-x-2`}
        data-event-seq={entry.seq}
        {...{ [HISTORY_ENTRY_ATTRIBUTE]: drawnId }}
      >
        {}
        <span className="min-w-40 flex-1 break-words" data-node-words="">
          {head}
          {}
          {entry.event.type === "artifact.created" ||
          entry.event.type === "artifact.renamed" ||
          entry.event.type === "artifact.restored" ? (
            <DocumentLine artifact={entry.event.payload.artifact} description={entry.description} />
          ) : entry.event.type === "comment.delivery" ? (
            <MentionDeliveryLine
              description={entry.description}
              reached={entry.event.payload.session_id}
            />
          ) : entry.block === undefined ? (
            <ActivityLine description={entry.description} event={entry.event} issueKey={issueKey} />
          ) : (
            <BlockLine block={entry.block} description={entry.description} />
          )}
        </span>
        <PinButton
          label={isPinned ? CONTROL_LABELS.unpin : CONTROL_LABELS.pin}
          onClick={() => onPin(entry.event.id)}
          pinned={isPinned}
          quiet
        />
      </li>
    );
  }
  if (entry.kind === "uploads") {
    return (
      <li
        className={`${ENTRY} flex min-w-0 flex-col`}
        data-event-seq={entry.seq}
        {...{ [HISTORY_ENTRY_ATTRIBUTE]: drawnId }}
        data-history-uploads={entry.files.length}
      >
        <span className="min-w-0 break-words">
          {head}
          <span {...pageChrome}>{CONTROL_LABELS.history_uploaded}</span>
        </span>
        <ul className="flex min-w-0 flex-col">
          {entry.files.map((file) => {
            const isPinned = pinned(file.id);
            return (
              <li
                className="flex min-w-0 items-center gap-x-2"
                {...{ [HISTORY_ENTRY_ATTRIBUTE]: `file:${file.id}` }}
                key={file.id}
              >
                <span className="min-w-0 flex-1 break-words">
                  {file.slug === undefined ? (
                    file.name
                  ) : (
                    <Link
                      className={`dispatch-inline-link ${ROW_LINK} ${pageInkText}`}
                      to={buildIssuePath({ key: issueKey, kind: "artifact", slug: file.slug })}
                    >
                      {file.name}
                    </Link>
                  )}
                </span>
                <PinButton
                  label={isPinned ? CONTROL_LABELS.unpin : CONTROL_LABELS.pin}
                  onClick={() => onPin(file.id)}
                  pinned={isPinned}
                  quiet
                />
              </li>
            );
          })}
        </ul>
      </li>
    );
  }
  return (
    <li
      className="flex min-w-0 flex-col"
      data-event-seq={entry.seq}
      {...{ [HISTORY_ENTRY_ATTRIBUTE]: drawnId }}
    >
      <Turn issueKey={issueKey} marked={item === entry.root.id} turn={entry.root} />
      {entry.replies.length === 0 ? null : (
        <ol className="ml-3.5 flex min-w-0 flex-col">
          {entry.replies.map((reply) => (
            <li key={reply.id}>
              <Turn issueKey={issueKey} marked={item === reply.id} turn={reply} />
            </li>
          ))}
        </ol>
      )}
    </li>
  );
}

function handoffLine(handoff: HandoffSummary): SentencePart[] {
  return activityDescription({
    actor: handoff.author,
    created_at: handoff.created_at,
    id: 0,
    issue_key: handoff.issue_key,
    notify: false,
    payload: { handoff_id: handoff.id, phase: handoff.phase, version: handoff.version },
    seq: 0,
    type: "handoff.recorded",
  });
}

function HandoffParts({
  bodies,
  fold,
  handoff,
  onPin,
  pinned,
  readableConversations,
  recorded,
}: {
  bodies: HandoffBodyReads;
  fold: HandoffFold;
  handoff: HandoffSummary;
  onPin: (eventId: number) => void;
  pinned: (eventId: number) => boolean;
  readableConversations: ReadonlySet<string>;
  recorded: number | undefined;
}): ReactNode {
  const isPinned = recorded !== undefined && pinned(recorded);
  return (
    <>
      <span className="min-w-40 flex-1 break-words" data-handoff-line={handoff.id}>
        <Timestamp at={handoff.created_at} className={TIME} />
        <span className={AUTHOR}>
          <AgentName actor={handoff.author} inline />
        </span>{" "}
        {handoff.step_session === undefined ? null : (
          <span data-handoff-step-session={handoff.step_session}>
            {CONTROL_LABELS.handoff_for_step}{" "}
            <span className={AUTHOR}>
              <RunAgent
                agent=""
                conversationAvailable={readableConversations.has(handoff.step_session)}
                inline
                session={handoff.step_session}
              />
            </span>{" "}
          </span>
        )}
        <SentenceParts parts={handoffLine(handoff)} />
      </span>
      {recorded === undefined ? null : (
        <PinButton
          label={isPinned ? CONTROL_LABELS.unpin : CONTROL_LABELS.pin}
          onClick={() => onPin(recorded)}
          pinned={isPinned}
          quiet
        />
      )}
      <HistoryHandoff
        bodies={bodies}
        folded={fold.folded(handoff.id)}
        handoffId={handoff.id}
        onFold={(folded) => fold.setFolded(handoff.id, folded)}
      />
    </>
  );
}

const STEP_FIELDS = CONTROL_LABELS.step_fields;
const STEP_RESULTS = CONTROL_LABELS.step_results;

const RESULT_COLOURS: Record<Exclude<StepRow["state"], "other">, string> = {
  failed: pageStateText.failed,
  passed: pageStateText.passed,
  running: pageStatusProgressText,
  stopped: "",
};

export function StateWords({ shown }: { shown: ShownState }): ReactNode {
  if (shown.state === "other") return <span {...authorText}>{shown.result}</span>;
  return (
    <span className={`font-medium ${RESULT_COLOURS[shown.state]}`} {...pageChrome}>
      {STEP_RESULTS[shown.state]}
    </span>
  );
}

function RunField({
  children,
  field,
  label,
}: {
  children: ReactNode;
  field: string;
  label: string;
}): ReactNode {
  return (
    <div className="grid min-w-0 grid-cols-[88px_minmax(0,1fr)] gap-2" data-step-field={field}>
      <dt className={pageQuietText} {...pageChrome}>
        {label}
      </dt>
      <dd className={`min-w-0 break-words ${pageInkText}`}>{children}</dd>
    </div>
  );
}

function IdentifierValue({ value }: { value: string }): ReactNode {
  return value === "" ? (
    <NoValue />
  ) : (
    <span className="font-mono" {...authorText}>
      <Identifier value={value} />
    </span>
  );
}

export function TimeValue({ at }: { at: string | null }): ReactNode {
  return at === null ? (
    <NoValue />
  ) : (
    <span {...authorText}>
      <Time at={at} />
    </span>
  );
}

function RunFields({ row, task }: { row: StepRow; task: string }): ReactNode {
  return (
    <dl className="flex min-w-0 flex-col gap-0.5 text-xs leading-[18px]">
      <RunField field="task" label={CONTROL_LABELS.steps_task}>
        <span className="font-semibold" {...authorText}>
          {task}
        </span>
      </RunField>
      <RunField field="step" label={STEP_FIELDS.step}>
        <span className="font-semibold" {...authorText}>
          {row.label}
        </span>
      </RunField>
      <RunField field="role" label={STEP_FIELDS.role}>
        {row.role === "" ? <NoValue /> : <span {...authorText}>{row.role}</span>}
      </RunField>
      <RunField field="type" label={STEP_FIELDS.type}>
        {row.type === "" ? <NoValue /> : <span {...authorText}>{row.type}</span>}
      </RunField>
      <RunField field="agent" label={STEP_FIELDS.agent}>
        {row.agent === "" && row.session === "" ? (
          <NoValue />
        ) : (
          <span className="font-mono" {...authorText}>
            <RunAgent {...row} />
          </span>
        )}
      </RunField>
      <RunField field="model" label={STEP_FIELDS.model}>
        <IdentifierValue value={row.model} />
      </RunField>
      <RunField field="attempt" label={STEP_FIELDS.attempt}>
        <span className="tabular-nums" {...authorText}>
          {row.attempt}
        </span>
      </RunField>
      <RunField field="started" label={STEP_FIELDS.started}>
        <TimeValue at={row.started} />
      </RunField>
      <RunField field="ended" label={STEP_FIELDS.ended}>
        <TimeValue at={row.ended} />
      </RunField>
      <RunField field="result" label={STEP_FIELDS.result}>
        <StateWords shown={row} />
      </RunField>
      {(row.state === "failed" || row.state === "stopped") && row.returnedTo !== null ? (
        <RunField field="returned_to" label={STEP_FIELDS.returned_to}>
          <span {...authorText}>{row.returnedTo}</span>
        </RunField>
      ) : null}
    </dl>
  );
}

function DocumentLine({
  artifact,
  description,
}: {
  artifact: Pick<
    Artifact,
    "issue_key" | "kind" | "name" | "primary" | "project" | "session_id" | "slug"
  >;
  description: readonly SentencePart[];
}): ReactNode {
  const name = artifact.name;
  const linked = description.findIndex((part) => typeof part === "string" && part.includes(name));
  return (
    <span>
      <SentenceParts parts={description}>
        {(part, index) => {
          if (index !== linked) return part;
          const at = part.lastIndexOf(name);
          return (
            <>
              {part.slice(0, at)}
              <Link
                className={`dispatch-inline-link ${ROW_LINK} ${pageInkText}`}
                to={buildReferencePath(documentRoute(artifact))}
              >
                {name}
              </Link>
              {part.slice(at + name.length)}
            </>
          );
        }}
      </SentenceParts>
    </span>
  );
}

function MentionDeliveryLine({
  description,
  reached,
}: {
  description: readonly SentencePart[];
  reached: string | null;
}): ReactNode {
  return (
    <span>
      {description.map((part, index) => (
        // biome-ignore lint/suspicious/noArrayIndexKey: the parts are one fixed sentence, in order.
        <Fragment key={index}>
          {typeof part === "object" && "sessionId" in part ? (
            <DeliveryRecipient reached={reached} recipient={part} />
          ) : (
            <SentenceParts parts={[part]} />
          )}
        </Fragment>
      ))}
    </span>
  );
}

function BlockLine({
  block,
  description,
}: {
  block: NamedBlock;
  description: readonly SentencePart[];
}): ReactNode {
  return (
    <span>
      <SentenceParts parts={description}>
        {(part, index) => (index === block.part ? <BlockName block={block.block} /> : part)}
      </SentenceParts>
    </span>
  );
}

function BlockName({ block }: { block: HistoryBlock }): ReactNode {
  const title = useNodeLine(block.node, { surface: "issue-page-history-block" });
  const marks = title.line === "" ? pageChrome : authorText;
  const name = renderNodeLineName(title, block.node.type);
  return (
    <>
      {title.reads}
      {block.path === undefined ? (
        <span {...marks}>{name}</span>
      ) : (
        <Link
          className={`dispatch-inline-link ${ROW_LINK} ${pageInkText}`}
          to={block.path}
          {...marks}
        >
          {name}
        </Link>
      )}
    </>
  );
}

function Turn({
  issueKey,
  marked,
  turn,
}: {
  issueKey: string;
  marked: boolean;
  turn: HistoryTurn;
}): ReactNode {
  const writer = useOutlineWriter();
  const drawer = useMarginDrawer();
  const phone = useMediaQuery(PHONE_VIEWPORT_QUERY);
  const threads = useThreadsOpen();
  return (
    <article
      aria-current={marked ? "true" : undefined}
      className={`${ENTRY} flex min-w-0 flex-col ${marked ? `rounded-r-md ${pageMarkBg}` : ""}`}
      data-history-item={turn.id}
      data-history-kind={turn.kind}
      data-issue-comment-result={turn.kind === "comment" ? turn.id : undefined}
    >
      <p className="min-w-0 break-words">
        <Link
          className={`dispatch-inline-link ${TIME} ${pageRowAct}`}
          data-history-time=""
          to={buildIssuePath({ id: turn.id, key: issueKey, kind: turn.kind })}
          {...{ [KEEPS_DETAILS_ATTRIBUTE]: "" }}
        >
          <Timestamp at={turn.at} />
        </Link>
        <span className={AUTHOR}>
          <AgentName actor={turn.author} inline />
        </span>
        <EditedMark at={turn.editedAt} deleted={turn.deleted} marks={pageChrome} />
      </p>
      {}
      <div className={WORDS} data-node-words="">
        {turn.deleted === null ? (
          <MarkdownBody
            taskComments={WHOLE_TEXT}
            markdown={turn.body}
            source={textSourceOf(
              turn.kind,
              turn.id,
              issueKey,
              turn.questionDocument,
              turn.author.kind
            )}
            surface="issue-page-history-turn"
            tree={turn.bodyTree}
            wholeText
          />
        ) : (
          <DeletedLine deleted={turn.deleted} />
        )}
      </div>
      {writer === undefined || threads || turn.deleted !== null ? null : (
        <p className={pressLine}>
          <PaletteScope name="page">
            <Button
              data-history-reply={turn.id}
              onClick={() => {
                if (phone) drawer?.setOpen(false, "reader");
                writer.replyTo({
                  author: turn.author,
                  id: turn.id,
                  kind: turn.kind,
                  questionDocument: turn.questionDocument,
                  text: turn.body,
                });
              }}
              variant="link"
              {...pageChrome}
            >
              {CONTROL_LABELS.reply}
            </Button>
          </PaletteScope>
        </p>
      )}
    </article>
  );
}
