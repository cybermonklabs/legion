import { ISSUE_KEY_PATTERN } from "@legion/contracts/dispatch-block-ref";
import { type ReactNode, useMemo, useState } from "react";

import type { IssuePriority } from "../../api/types";
import { MultiSelect } from "../../components/MultiSelect";
import { LabelPill, pillShapeClassName } from "../../components/Pill";
import {
  diffAddedBg,
  diffAddedText,
  diffRemovedBg,
  diffRemovedText,
  textPrimaryOnSurface,
} from "../../theme/classes";
import {
  borderDefault,
  secondaryButtonCompact,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { changedWords } from "../doc/change-set";
import { NO_VALUE_WORD } from "../issue-page/property-labels";
import { priorityLanes } from "../project/board-model";
import { TimedWords } from "../refs/dispatch-time";
import { ItemChip } from "../refs/ItemChip";
import {
  type DocumentChange,
  documentChange,
  editedDraft,
  newIssueTitles,
  type Plan,
  type PlanDraft,
  type PlanRow,
  type RowChange,
  rowChanges,
  toggledDraft,
} from "./plan-rows";
import { PriorityValue } from "./PriorityValue";

interface PlanViewProps {
  readonly draft: PlanDraft;
  readonly onDraftChange: (draft: PlanDraft) => void;
  readonly plan: Plan;
}

export interface PlanRowsProps extends PlanViewProps {
  readonly rows: readonly PlanRow[];
}

const added = `${diffAddedBg} ${diffAddedText} no-underline`;
const removed = `${diffRemovedBg} ${diffRemovedText}`;
const unsetPriority = "";
const priorityOptions = [
  unsetPriority,
  ...priorityLanes.filter((level) => level !== null).map(String),
];
const editPriority = "Edit priority";

function PlanPriorityEditor({
  item,
  onEdit,
  value,
}: {
  readonly item: string;
  readonly onEdit: (value: IssuePriority | null) => void;
  readonly value: IssuePriority | null;
}): ReactNode {
  const [open, setOpen] = useState(false);
  return (
    <MultiSelect
      chevron={false}
      emptyMessage="No priority matches that."
      label={`Priority of ${item}`}
      mode="single"
      onOpenChange={setOpen}
      onPick={(picked) => {
        const priority =
          picked === unsetPriority ? null : priorityLanes.find((level) => String(level) === picked);
        if (priority !== undefined && priority !== value) onEdit(priority);
      }}
      open={open}
      optionLabel={(option) => (option === unsetPriority ? "Unset" : `P${option}`)}
      options={priorityOptions}
      searchLabel="Search priorities"
      triggerAriaLabel={editPriority}
      triggerClassName={secondaryButtonCompact}
      value={value === null ? unsetPriority : String(value)}
    >
      {editPriority}
    </MultiSelect>
  );
}

function isLabel(value: unknown): value is string {
  return typeof value === "string";
}

function LabelChanges({
  before,
  labels,
}: {
  readonly before: readonly string[];
  readonly labels: readonly string[];
}): ReactNode {
  if (before.length === 0 && labels.length === 0) return NO_VALUE_WORD;
  const kept = new Set(before.map((label) => label.toLowerCase()));
  const next = new Set(labels.map((label) => label.toLowerCase()));
  return (
    <span className="inline-flex flex-wrap items-center gap-1">
      {labels.map((label) =>
        kept.has(label.toLowerCase()) ? (
          <LabelPill key={label}>{label}</LabelPill>
        ) : (
          <ins className={`${pillShapeClassName} ${added}`} key={label}>
            <span className="sr-only">Added </span>
            {label}
          </ins>
        )
      )}
      {before.map((label) =>
        next.has(label.toLowerCase()) ? null : (
          <del className={`${pillShapeClassName} ${removed}`} key={label}>
            <span className="sr-only">Removed </span>
            {label}
          </del>
        )
      )}
    </span>
  );
}

function PlanField({
  change,
  item,
  onPriorityEdit,
}: {
  readonly change: RowChange;
  readonly item: string;
  readonly onPriorityEdit: (value: IssuePriority | null) => void;
}): ReactNode {
  const { edited, field, label, nextWords, nowWords, priorityNext, priorityNow } = change;
  let now: ReactNode = nowWords;
  let next: ReactNode = nextWords;
  if (field === "labels") {
    const before = Array.isArray(change.now) ? change.now.filter(isLabel) : [];
    const after = Array.isArray(change.next) ? change.next.filter(isLabel) : [];
    now =
      before.length === 0 ? (
        nowWords
      ) : (
        <span className="inline-flex flex-wrap items-center gap-1">
          {before.map((name) => (
            <LabelPill key={name}>{name}</LabelPill>
          ))}
        </span>
      );
    next = <LabelChanges before={before} labels={after} />;
  } else if (field === "priority") {
    if (priorityNow !== undefined) now = <PriorityValue priority={priorityNow} />;
    if (priorityNext !== undefined) next = <PriorityValue priority={priorityNext} />;
  }
  return (
    <div
      className="flex flex-wrap items-baseline gap-x-2 gap-y-1 text-xs [overflow-wrap:anywhere]"
      data-field={field}
      data-testid="going-plan-field"
    >
      <span className={`font-medium ${textSecondaryOnSurface}`}>{label}:</span>
      <span className={textMutedOnSurface} data-testid="going-plan-now">
        {now}
      </span>
      <span aria-hidden="true">→</span>
      <span className={textPrimaryOnSurface} data-testid="going-plan-next">
        {next}
      </span>
      {priorityNext === undefined ? null : (
        <PlanPriorityEditor item={item} onEdit={onPriorityEdit} value={priorityNext.own} />
      )}
      {edited ? (
        <span className={`font-medium ${textMutedOnSurface}`} data-testid="going-plan-edited">
          Edited
        </span>
      ) : null}
    </div>
  );
}

function DiffPiece({
  after,
  before,
}: {
  readonly after: string;
  readonly before: string;
}): ReactNode {
  const parts = useMemo(() => changedWords(before, after), [before, after]);
  return (
    <p
      className="break-words whitespace-pre-wrap font-mono text-xs"
      data-testid="going-plan-diff-piece"
    >
      {parts.map(({ kind, value }, index) => {
        const Mark = kind === "added" ? "ins" : kind === "removed" ? "del" : "span";
        const markClass = kind === "added" ? added : kind === "removed" ? removed : undefined;
        return (
          // biome-ignore lint/suspicious/noArrayIndexKey: a run is identified by its position in this diff.
          <Mark className={markClass} key={index}>
            {value}
          </Mark>
        );
      })}
    </p>
  );
}

function DocumentPreview({ document }: { readonly document: DocumentChange }): ReactNode {
  return (
    <>
      <p className={textSecondaryOnSurface} data-testid="going-plan-sentences">
        <TimedWords text={document.sentences} />
      </p>
      <details data-testid="going-plan-diff">
        <summary className={`cursor-pointer text-xs ${textMutedOnSurface}`}>The diff</summary>
        {document.pieces.map((piece, index) => (
          // biome-ignore lint/suspicious/noArrayIndexKey: an operation is identified by its position in the proposed edit.
          <DiffPiece after={piece.added} before={piece.removed} key={index} />
        ))}
      </details>
    </>
  );
}

export function PlanRows({ draft, onDraftChange, plan, rows }: PlanRowsProps): ReactNode {
  if (rows.length === 0) return null;
  const allRows = plan.rows ?? [];
  const newIssues = newIssueTitles(allRows, draft);
  return (
    <ol className="list-none" data-testid="going-plan-card-rows">
      {rows.map((row) => {
        const item = row.issue || row.item;
        const document = documentChange(row, plan.summary);
        const number = row.row + 1;
        const ticked = !draft.unticked.has(row.row);
        const onPriorityEdit = (value: IssuePriority | null) =>
          onDraftChange(editedDraft(draft, row.row, "priority", value));
        return (
          <li
            className={`flex items-start gap-2 border-t py-2 first:border-t-0 ${borderDefault}`}
            data-row={row.row}
            data-state={row.state}
            data-testid="going-plan-row"
            data-ticked={String(ticked)}
            key={row.row}
          >
            <input
              aria-label={`Include change ${number}`}
              checked={ticked}
              className="mt-1 size-4 shrink-0 cursor-pointer"
              onChange={() => onDraftChange(toggledDraft(draft, allRows, row.row))}
              type="checkbox"
            />
            <div className="min-w-0 flex-1 space-y-1 text-sm">
              <div className="flex flex-wrap items-baseline gap-2">
                <span className={`text-xs font-medium ${textMutedOnSurface}`}>Change {number}</span>
                {document === undefined ? null : <span>Edit document</span>}
                {row.class === "create_plain" ? (
                  <LabelPill>New issue</LabelPill>
                ) : ISSUE_KEY_PATTERN.test(item) ? (
                  <ItemChip issue={item} />
                ) : (
                  <span className="[overflow-wrap:anywhere]">{item}</span>
                )}
              </div>
              {document === undefined ? (
                rowChanges(row, draft.edits.get(row.row), newIssues).map((change) => (
                  <PlanField
                    change={change}
                    item={item}
                    key={change.field}
                    onPriorityEdit={onPriorityEdit}
                  />
                ))
              ) : (
                <DocumentPreview document={document} />
              )}
            </div>
          </li>
        );
      })}
    </ol>
  );
}

export function PlanCard({ draft, onDraftChange, plan }: PlanViewProps): ReactNode {
  return (
    <section
      aria-label="Plan"
      className={`space-y-2 rounded-lg border p-3 ${borderDefault}`}
      data-plan={plan.plan}
      data-state={plan.state}
      data-testid="going-plan"
    >
      <header className="flex flex-wrap items-baseline justify-between gap-2">
        <h3
          className={`text-sm font-semibold ${textPrimaryOnSurface}`}
          data-testid="going-plan-title"
        >
          Proposed changes
        </h3>
        <span className={`text-xs ${textMutedOnSurface}`} data-testid="going-plan-mode">
          Approval: {plan.mode === "ask" ? "Ask" : "Auto-review"}
        </span>
      </header>
      {plan.summary === "" ? null : (
        <p className={`text-sm ${textSecondaryOnSurface}`}>
          <TimedWords text={plan.summary} />
        </p>
      )}
      <PlanRows draft={draft} onDraftChange={onDraftChange} plan={plan} rows={plan.rows ?? []} />
    </section>
  );
}
