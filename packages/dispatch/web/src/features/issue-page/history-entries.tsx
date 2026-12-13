import { Time as TimeForm, Tooltip } from "@legion/design";
import { Button } from "@legion/design/components/Button";
import { Row, RowActions, RowGrid, RowMetadata, RowWords } from "@legion/design/components/Row";
import { useTooltips } from "@legion/design/components/surface";
import { useMediaQuery } from "@legion/design/hooks/useMediaQuery";
import { type ReactNode, useId } from "react";
import { Link } from "react-router-dom";
import type { Artifact, HandoffSummary } from "../../api/types";
import { PinButton, PinFact, PinIcon } from "../../components/PinButton";
import { ActivityLine } from "../activity/ActivityLine";
import { activityDescription } from "../activity/activity-model";
import { type SentencePart, SentenceParts } from "../activity/SentenceParts";
import { HISTORY_ENTRY_ATTRIBUTE } from "../margin/details-focus-keeper";
import { KEEPS_DETAILS_ATTRIBUTE } from "../margin/Margin";
import { AgentName } from "../refs/AgentName";
import { MarkdownBody } from "../refs/MarkdownBody";
import { EditedMark } from "../refs/PostMarks";
import { buildIssuePath } from "../refs/page-routes";
import { buildReferencePath, documentRoute } from "../refs/routes";
import { fullTimeLabel, Timestamp, TimestampFact } from "../refs/Timestamp";
import { textSourceOf } from "../refs/text-references";
import { PHONE_VIEWPORT_QUERY } from "../shell/viewport-queries";
import { Identifier, Time } from "../steps/StepsTab";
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
import { DeletedLine, lineOrKindWord, useNodeLine } from "./node-line";
import { useOutlineWriter } from "./outline-writer";
import { authorText, PROPERTY_LABELS, pageChrome } from "./page-structure";
import { CONTROL_LABELS } from "./page-words";
import { ROW_LINK } from "./row-references";
import { useThreadsOpen } from "./threads-open";

// The entries of the issue's history as `IssueHistory.tsx` draws them: each kind of entry, and
// the key each run of uploads is drawn under.

/** One entry, the prototype's `.hev`: 12 px on 18 px in the muted grey, 14 px from a 2 px rule
 *  at its left in the page's line, the rule 4 px from the column's edge, 4 px above and 6 px
 *  below. The prototype's rule is #EEEAE3, which no page token holds; `page-line` is #ECEAE7. */
const ENTRY = "ml-1 border-l-2 border-border pt-1 pb-2 pl-4 type-meta text-text-muted";

/** When an entry was made, which opens it (`.ht`). */
const TIME = "mr-2 text-text-muted";

/** Who made the entry (`.hev b`). */
const AUTHOR = "font-semibold text-text";

/** An agent's words (`.hb`): body size, 4 px under the entry's line. */
const WORDS = "mt-1 min-w-0 type-body [overflow-wrap:anywhere] text-text";

/** An entry's Pin keeps the 44 px target on every breakpoint, as `PinButton`'s quiet form does,
 *  so an entry's height never depends on its asynchronously drawn words. */
const PIN =
  "flex min-h-[var(--size-touch-target)] min-w-[var(--size-touch-target)] shrink-0 items-center justify-center rounded-control";

/**
 * The key each run of uploads among `days` is drawn under, by the run's id. The model names a
 * run by its newest upload (`HistoryEntry`), so a newer upload that joins a run renames it;
 * drawn under that name, the run would be mounted anew, and a focus on one of its files' links
 * or Pins would fall to the page. So a run keeps the key it was first drawn under: the key one
 * of its files was drawn under (`held`, by each file's upload) unless another run here took it,
 * else its own id, with a count where that is taken too. A newer upload can split a run drawn
 * before (`buildHistory`): the runs are read newest first, so the part that holds the newer
 * upload keeps the run's key, and the files split off, more than a minute older than that
 * upload, are drawn anew under their own run's id, which can be the very key the newer part
 * kept. Every file of the run is then held under its key.
 */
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

/** One entry of the history (`HistoryEntry`). */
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
}: {
  /** The id of the entry a handoff's address names, which is drawn marked, as the turn an
   *  address names is (`Turn`). */
  addressed: string | undefined;
  /** The reads of the bodies of the history's handoffs (`useHandoffBodies`). */
  bodies: HandoffBodyReads;
  /** The id the entry is drawn under: its own, or a run's key (`runKeys`). */
  drawnId: string;
  entry: HistoryEntry;
  /** The handoffs the reader folded on the issue's page (`useHandoffFold`). */
  fold: HandoffFold;
  issueKey: string;
  item: string | undefined;
  onPin: (eventId: number) => void;
  pinned: (eventId: number) => boolean;
}): ReactNode {
  const timeFactId = useId();
  const tooltips = useTooltips();
  if (entry.kind === "unread") {
    return (
      <li
        aria-label={CONTROL_LABELS.history_unread}
        className="my-1 flex items-center gap-3 type-meta font-semibold text-text"
        {...pageChrome}
      >
        <span className="h-px flex-1 bg-border" />
        {CONTROL_LABELS.history_unread}
        <span className="h-px flex-1 bg-border" />
      </li>
    );
  }
  // The entry a handoff's address names is marked, as the turn an address names is (`Turn`).
  const marked = addressed === entry.id;
  const mark = marked ? " rounded-control bg-surface-hover" : "";
  // that reports none holds no control, so that entry itself takes the focus Show more hands to
  // the first entry it drew (`IssueHistory.tsx`), out of the tab order, named by its task and step.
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
          recorded={entry.recorded}
        />
      </li>
    );
  }
  if (entry.kind === "event") {
    const isPinned = pinned(entry.event.id);
    const pinLabel = isPinned ? CONTROL_LABELS.unpin : CONTROL_LABELS.pin;
    return (
      <li
        className={`${ENTRY} flex min-w-0 flex-col`}
        data-event-seq={entry.seq}
        {...{ [HISTORY_ENTRY_ATTRIBUTE]: drawnId }}
      >
        <Row className="min-w-0">
          <RowGrid>
            {/* What a dated entry opens with (`.hev`): when, then who, then what they did. */}
            <RowMetadata>
              <Timestamp at={entry.at} className={TIME} describedBy={timeFactId} />
              <span className={AUTHOR}>
                <AgentName actor={entry.author} inline />
              </span>
            </RowMetadata>
            {/* Marked as a node's words, so any link an inline renderer draws inside a quoted
                text (an approval request's question, a resolution's reason) takes the words' own
                ink and underline (`styles.css`), never the old application's link blue. */}
            <RowWords className="break-words" data-node-words="">
              {/* `main`'s line links a document's name in the application's link blue, which
                  Details draws in no line: those two lines are the history's own. So is a line
                  that names a block by its node's words, where `main`'s names it by its id. */}
              {entry.event.type === "artifact.created" ||
              entry.event.type === "artifact.renamed" ? (
                <DocumentLine
                  artifact={entry.event.payload.artifact}
                  description={entry.description}
                />
              ) : entry.block === undefined ? (
                <ActivityLine
                  description={entry.description}
                  event={entry.event}
                  issueKey={issueKey}
                />
              ) : (
                <BlockLine block={entry.block} description={entry.description} />
              )}
            </RowWords>
            <RowActions>
              <Tooltip content={pinLabel}>
                <Button
                  aria-describedby={tooltips ? undefined : `${timeFactId}-pin`}
                  aria-label={pinLabel}
                  aria-pressed={isPinned}
                  className={PIN}
                  iconOnly
                  onPress={() => onPin(entry.event.id)}
                  variant={isPinned ? "primary" : "ghost"}
                >
                  <PinIcon pinned={isPinned} />
                </Button>
              </Tooltip>
            </RowActions>
            <TimestampFact at={entry.at} id={timeFactId} />
          </RowGrid>
          <PinFact id={`${timeFactId}-pin`} label={pinLabel} />
        </Row>
      </li>
    );
  }
  // Each file of a run is one event's upload, so each has that event's Pin and Unpin, as every
  // line of the history has its event's: the run's line says who uploaded, and each file
  // stands under it on a line of its own, beside its pin, as an event's words stand beside theirs.
  // Each file is an entry the reader's place is held by (`ViewportAnchor`), so an older page
  // that adds files under the one they read leaves it where it was.
  if (entry.kind === "uploads") {
    return (
      <li
        className={`${ENTRY} flex min-w-0 flex-col`}
        data-event-seq={entry.seq}
        {...{ [HISTORY_ENTRY_ATTRIBUTE]: drawnId }}
        data-history-uploads={entry.files.length}
      >
        <Row className="min-w-0 break-words">
          <RowGrid>
            {/* When, then who, then what they did, as every dated entry opens. */}
            <RowMetadata>
              <Timestamp at={entry.at} className={TIME} describedBy={timeFactId} />
              <span className={AUTHOR}>
                <AgentName actor={entry.author} inline />
              </span>
            </RowMetadata>
            <RowWords>
              <span {...pageChrome}>{CONTROL_LABELS.history_uploaded}</span>
            </RowWords>
            <TimestampFact at={entry.at} id={timeFactId} />
          </RowGrid>
        </Row>
        <ul className="flex min-w-0 flex-col">
          {entry.files.map((file) => {
            const isPinned = pinned(file.id);
            const pinLabel = isPinned ? CONTROL_LABELS.unpin : CONTROL_LABELS.pin;
            return (
              <li
                className="flex min-w-0 flex-wrap items-center gap-x-2"
                {...{ [HISTORY_ENTRY_ATTRIBUTE]: `file:${file.id}` }}
                key={file.id}
              >
                <span className="min-w-0 flex-1 break-words">
                  {file.slug === undefined ? (
                    file.name
                  ) : (
                    <Link
                      className={`dispatch-inline-link ${ROW_LINK} text-text`}
                      to={buildIssuePath({ key: issueKey, kind: "artifact", slug: file.slug })}
                    >
                      {file.name}
                    </Link>
                  )}
                </span>
                <PinButton
                  describedBy={`${timeFactId}-pin-${file.id}`}
                  label={pinLabel}
                  onClick={() => onPin(file.id)}
                  pinned={isPinned}
                  quiet
                />
                <PinFact id={`${timeFactId}-pin-${file.id}`} label={pinLabel} />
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
        <ol className="ml-4 flex min-w-0 flex-col">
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

/** The line of a handoff of the list, which names its phase and its version, in the words of
 *  `main`'s line of its event (`activityDescription`), which carries the same three members: the
 *  handoff's entry is drawn from the list, never from that event. */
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

/**
 * A handoff of the issue as the list of its handoffs gives it, in its own entry or in the entry of
 * the run that reports it: when it was written, who wrote it and its phase and version, as the
 * line of its event reads (`handoffLine`), with the Pin of that event where the log holds it
 * (`recorded`), then its fields, open until the reader folds them (`HistoryHandoff`), which stand
 * on a row of their own in the flex line the caller draws them in.
 */
function HandoffParts({
  bodies,
  fold,
  handoff,
  onPin,
  pinned,
  recorded,
}: {
  bodies: HandoffBodyReads;
  fold: HandoffFold;
  handoff: HandoffSummary;
  onPin: (eventId: number) => void;
  pinned: (eventId: number) => boolean;
  recorded: number | undefined;
}): ReactNode {
  const timeFactId = useId();
  const tooltips = useTooltips();
  const isPinned = recorded !== undefined && pinned(recorded);
  const pinLabel = isPinned ? CONTROL_LABELS.unpin : CONTROL_LABELS.pin;
  return (
    <>
      <Row className="min-w-40 flex-1 break-words" data-handoff-line={handoff.id}>
        <RowGrid>
          <RowMetadata>
            <Timestamp at={handoff.created_at} className={TIME} describedBy={timeFactId} />
            <span className={AUTHOR}>
              <AgentName actor={handoff.author} inline />
            </span>
          </RowMetadata>
          <RowWords>
            <span>
              <SentenceParts parts={handoffLine(handoff)} />
            </span>
          </RowWords>
          {recorded === undefined ? null : (
            <RowActions>
              <Tooltip content={pinLabel}>
                <Button
                  aria-describedby={tooltips ? undefined : `${timeFactId}-pin`}
                  aria-label={pinLabel}
                  aria-pressed={isPinned}
                  className={PIN}
                  iconOnly
                  onPress={() => onPin(recorded)}
                  variant={isPinned ? "primary" : "ghost"}
                >
                  <PinIcon pinned={isPinned} />
                </Button>
              </Tooltip>
            </RowActions>
          )}
          <TimestampFact at={handoff.created_at} id={timeFactId} />
        </RowGrid>
        {recorded === undefined ? null : <PinFact id={`${timeFactId}-pin`} label={pinLabel} />}
      </Row>
      <HistoryHandoff
        bodies={bodies}
        folded={fold.folded(handoff.id)}
        handoffId={handoff.id}
        onFold={(folded) => fold.setFolded(handoff.id, folded)}
      />
    </>
  );
}

/** The label of each field of a run, and how a run ended, in the page's words. */
const STEP_FIELDS = CONTROL_LABELS.step_fields;
const STEP_RESULTS = CONTROL_LABELS.step_results;

/** The colour each result Details has a word for is drawn in, as Details' other states are
 *  drawn: a run that runs in the in-progress blue, one that passed in the passed green, one that
 *  failed in the failed red, and one that stopped in the ink every value of a run is drawn in
 *  (`RunField`). Each is a state of `StepEnd` but `other`, so a state `StepEnd` adds fails to
 *  compile until it has a colour here. */
const RESULT_COLOURS: Record<Exclude<StepRow["state"], "other">, string> = {
  failed: "text-danger",
  passed: "text-success",
  running: "text-progress",
  stopped: "",
};

/** How a run ended, or that it runs, in its colour (`RESULT_COLOURS`): a state a run's result and
 *  a planned step share (`ShownState`). A state this build has no word for shows the server's
 *  own. */
export function StateWords({ shown }: { shown: ShownState }): ReactNode {
  if (shown.state === "other") return <span {...authorText}>{shown.result}</span>;
  return (
    <span className={`font-medium ${RESULT_COLOURS[shown.state]}`} {...pageChrome}>
      {STEP_RESULTS[shown.state]}
    </span>
  );
}

/** One labelled value of a run: its label in the quiet grey, as Details labels its rows, and the
 *  value in the ink beside it, given the width Details has left so it wraps rather than runs
 *  past it. `field` names it for a reader of the page's markup. */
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
      <dt className="text-text-muted" {...pageChrome}>
        {label}
      </dt>
      <dd className="min-w-0 break-words text-text">{children}</dd>
    </div>
  );
}

/** An agent token or a model id in the type every id of a run is drawn in, broken as the Steps
 *  tab breaks it (`Identifier`), or None for one the record does not hold. */
function IdentifierValue({ value }: { value: string }): ReactNode {
  return value === "" ? (
    <NoValue />
  ) : (
    <span className="font-mono" {...authorText}>
      <Identifier value={value} />
    </span>
  );
}

/** When a run started or ended, as the Steps tab writes it (`Time`), or None for a time the
 *  record does not hold. */
export function TimeValue({ at }: { at: string | null }): ReactNode {
  return at === null ? (
    <NoValue />
  ) : (
    <span {...authorText}>
      <Time at={at} />
    </span>
  );
}

/** The whole instant a run's start or end stands for, drawn after its short form where no
 *  tooltip carries it (`NoTooltips`), as the history's other times draw theirs (`TimestampFact`).
 *  Its own label-and-value group keeps the run's started and ended values as they read. */
function RunTimeFact({ at, field }: { at: string | null; field: "started" | "ended" }): ReactNode {
  const tooltips = useTooltips();
  if (tooltips || at === null) return null;
  const date = new Date(at);
  if (Number.isNaN(date.getTime())) return null;
  const full = fullTimeLabel(date);
  return (
    <div className="grid min-w-0 grid-cols-[88px_minmax(0,1fr)] gap-2" data-step-field-fact={field}>
      <dt className="text-text-muted" {...pageChrome}>
        {PROPERTY_LABELS.time}
      </dt>
      <dd className="min-w-0 break-words text-text">
        <TimeForm
          focusableWhenNoTooltips={false}
          value={{ dateTime: at, full, relative: full, dataAttributes: authorText }}
        />
      </dd>
    </div>
  );
}

/**
 * One run's task and the ten values the Steps section drew of it (the plan's D10), as a list of
 * labelled values rather than a row of a table, so each value has the width of Details to wrap
 * in: its step, role, type, agent, model, attempt, start, end and result, and where a failed or
 * stopped run sent its task back, where it sent it (`StepEnd.returnedTo`), which wraps at any
 * width. Its agent, model, start and end are drawn as the Steps tab draws them (`Identifier`,
 * `Time`), as text the page did not author, and one the record does not hold reads None. A
 * result this build has no word for shows the server's own.
 */
function RunFields({ row, task }: { row: StepRow; task: string }): ReactNode {
  return (
    <dl className="flex min-w-0 flex-col gap-1 type-meta">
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
        <IdentifierValue value={row.agent} />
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
      <RunTimeFact at={row.started} field="started" />
      <RunField field="ended" label={STEP_FIELDS.ended}>
        <TimeValue at={row.ended} />
      </RunField>
      <RunTimeFact at={row.ended} field="ended" />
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

/** The line of a document added or renamed, as `ActivityLine` draws it - its words, with the
 *  last reading of the document's name a link to its page, the new title of a rename, whose slug
 *  does not move - in the page's ink and its rows' underline, as an upload's file is. */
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
      <SentenceParts
        parts={description.flatMap((part, index): SentencePart[] => {
          if (index !== linked || typeof part !== "string") return [part];
          const at = part.lastIndexOf(name);
          return [
            part.slice(0, at),
            {
              label: name,
              to: buildReferencePath(documentRoute(artifact)),
              className: `dispatch-inline-link ${ROW_LINK} text-text`,
            },
            part.slice(at + name.length),
          ];
        })}
      />
    </span>
  );
}

/** The line of a block repaired or found invalid that names the block by its node's one line
 *  (`HistoryEntry.block`), as `DocumentLine` draws a document's: its words, with the block's -
 *  the part of the line `block.part` names - drawn as that line (`BlockName`). */
function BlockLine({
  block,
  description,
}: {
  block: NamedBlock;
  description: readonly SentencePart[];
}): ReactNode {
  return (
    <span>
      <SentenceParts parts={description.slice(0, block.part)} />
      <BlockName block={block.block} />
      <SentenceParts parts={description.slice(block.part + 1)} />
    </span>
  );
}

/** The one line of the node that carries a block a line of the history names, as the outline
 *  draws a node's (`node-line.tsx`'s `useNodeLine`): its first line, each reference in it read as
 *  its target's name, and the page's word for its kind where its words hold none; a link to the
 *  node in the page's ink and its rows' underline, where its address reads as one. Nothing of it
 *  until the projection has answered. */
function BlockName({ block }: { block: HistoryBlock }): ReactNode {
  const { line, reads } = useNodeLine(block.node, { surface: "issue-page-history-block" });
  const marks = line === "" ? pageChrome : authorText;
  const words = lineOrKindWord(line, block.node.type);
  return (
    <>
      {reads}
      {block.path === undefined ? (
        <span {...marks}>{words}</span>
      ) : (
        <Link className={`dispatch-inline-link ${ROW_LINK} text-text`} to={block.path} {...marks}>
          {words}
        </Link>
      )}
    </>
  );
}

/**
 * One turn of a thread the history holds: when, who, and ` · edited` after the author where
 * the author edited it (`EditedMark`), with Reply in the line's actions; then its words whole
 * at any length, or, where its author deleted it, the deleted line in their place, as the
 * outline's rows draw it (`DeletedLine`). A deleted turn has no Reply, as Dispatch takes no
 * reply to it, and no turn draws one under Threads, where the page mounts no box at the foot
 * for it to aim (`useThreadsOpen`).
 */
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
  const timeFactId = useId();
  const tooltips = useTooltips();
  return (
    <article
      aria-current={marked ? "true" : undefined}
      className={`${ENTRY} flex min-w-0 flex-col ${marked ? "rounded-control bg-surface-hover" : ""}`}
      data-history-item={turn.id}
      data-history-kind={turn.kind}
      data-issue-comment-result={turn.kind === "comment" ? turn.id : undefined}
    >
      <Row className="min-w-0">
        <RowGrid>
          <RowMetadata className="break-words">
            <Link
              aria-describedby={tooltips ? undefined : timeFactId}
              className={`dispatch-inline-link ${TIME} hover:text-text hover:underline`}
              data-history-time=""
              to={buildIssuePath({ id: turn.id, key: issueKey, kind: turn.kind })}
              {...{ [KEEPS_DETAILS_ATTRIBUTE]: "" }}
            >
              <Timestamp at={turn.at} describedBy={timeFactId} />
            </Link>
            <span className={AUTHOR}>
              <AgentName actor={turn.author} inline />
            </span>
            <EditedMark at={turn.editedAt} deleted={turn.deleted} marks={pageChrome} />
          </RowMetadata>
          {writer === undefined || threads || turn.deleted !== null ? null : (
            <RowActions>
              <Button
                className="dispatch-inline-link min-h-0! px-0 py-0 type-meta font-normal text-text-muted hover:text-text hover:underline"
                data-history-reply={turn.id}
                onClick={() => {
                  // On a phone Details covers the outline whose foot the line is at, so it
                  // closes for the reader to write there.
                  if (phone) drawer?.setOpen(false, "reader");
                  writer.replyTo({
                    author: turn.author,
                    id: turn.id,
                    kind: turn.kind,
                    text: turn.body,
                  });
                }}
                type="button"
                variant="ghost"
                {...pageChrome}
              >
                {CONTROL_LABELS.reply}
              </Button>
            </RowActions>
          )}
        </RowGrid>
        <TimestampFact at={turn.at} id={timeFactId} />
      </Row>
      {/* Marked as a node's words, so `styles.css` keeps a wide table or line of code scrolling
          sideways inside itself and gives the words the rhythm, links, chips and pictures of a
          node's words elsewhere on the page. */}
      <div className={WORDS} data-node-words="">
        {turn.deleted === null ? (
          <MarkdownBody
            markdown={turn.body}
            source={textSourceOf(turn.kind, turn.id, issueKey)}
            surface="issue-page-history-turn"
            tree={turn.bodyTree}
          />
        ) : (
          <DeletedLine deleted={turn.deleted} />
        )}
      </div>
    </article>
  );
}
