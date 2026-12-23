import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import { type FormEvent, type ReactNode, useLayoutEffect, useRef, useState } from "react";
import { Link } from "react-router-dom";
import type {
  ArchitectureTree,
  ArchitectureTreeIssueRef,
  ArchitectureTreeNoneRead,
  ArchitectureTreeRetired,
} from "../../api/types";
import { returnFromPlaceOf } from "../../components/focus-place";
import { heldOrDisabled, heldPress } from "../../components/held-press";
import { StatusPill } from "../../components/Pill";
import { TruncatedText } from "../../components/TruncatedText";
import { submitOnModifiedEnter } from "../../hooks/submitOnModifiedEnter";
import { useLeavingWatch } from "../../hooks/useFocusHandOff";
import { badgeHigh, textPrimaryOnSurface } from "../../theme/classes";
import {
  borderDefault,
  card,
  dangerText,
  linkHoverText,
  linkText,
  secondaryButtonCompact,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { MentionField } from "../conversation/MentionField";
import { type IssueComponentsWrite, useIssueComponents } from "../issue/useIssueComponents";
import { statusText } from "../project/board-model";
import { MarkdownBody } from "../refs/MarkdownBody";
import { buildIssuePath } from "../refs/page-routes";
import { referenceTriggerProps } from "../refs/reference-trigger";
import { WHOLE_TEXT } from "../refs/task-comments";
import { focusIsLoose } from "../shell/roving";
import { ComponentPicker } from "./ComponentPicker";
import { useAttachmentRange } from "./useAttachmentRange";

export type AttachmentView = "unassigned" | "none" | "retired";

const secondaryButton = secondaryButtonCompact;

function RowError({ error }: { error: string | null }): ReactNode {
  return error === null ? null : (
    <p className={`text-xs ${dangerText}`} role="alert">
      {error}
    </p>
  );
}

function SavingNote(): ReactNode {
  return (
    <span className={`text-xs ${textMutedOnSurface}`} role="status">
      Saving…
    </span>
  );
}

export function AttachmentLists({
  project,
  tree,
  view,
}: {
  project: string;
  tree: ArchitectureTree;
  view: AttachmentView;
}): ReactNode {
  if (view === "unassigned") {
    return (
      <ListSection
        emptyMessage="Every issue is attached to a component or declared not architectural."
        heading="Unassigned"
        rows={tree.unassigned ?? []}
        testId="unassigned-list"
      >
        {(row, registry) => (
          <UnassignedRow issue={row} project={project} registry={registry} tree={tree} />
        )}
      </ListSection>
    );
  }
  if (view === "none") {
    return (
      <ListSection
        emptyMessage="No issue is declared not architectural."
        heading="Not architectural"
        rows={tree.not_architectural ?? []}
        testId="not-architectural-list"
      >
        {(row, registry) => (
          <NotArchitecturalRow issue={row} project={project} registry={registry} />
        )}
      </ListSection>
    );
  }
  return (
    <ListSection
      emptyMessage="No issue points at a retired component."
      heading="Pointing at retired components"
      rows={tree.retired_links ?? []}
      testId="retired-list"
    >
      {(row, registry) => (
        <RetiredRow issue={row} project={project} registry={registry} tree={tree} />
      )}
    </ListSection>
  );
}

interface InFlightRegistry<Row> {
  finish: (key: string, owed: boolean, accepted: boolean) => void;
  inRow: (key: string, node: Node) => boolean;
  start: (row: Row) => void;
}

interface InFlightRow<Row> {
  at: number;
  row: Row;
}

function ListSection<Row extends ArchitectureTreeIssueRef>({
  children,
  emptyMessage,
  heading,
  rows,
  testId,
}: {
  children: (row: Row, registry: InFlightRegistry<Row>) => ReactNode;
  emptyMessage: string;
  heading: string;
  rows: readonly Row[];
  testId: string;
}): ReactNode {
  // A row whose write is in flight has already left `rows` (the optimistic tree write moved
  // it); it stays rendered here at its original index, marked saving, until the PATCH and the
  // reads after it have ended.
  const [inFlight, setInFlight] = useState<Record<string, InFlightRow<Row>>>({});
  // The controls keep the focus while the write is out. Safari's pointer press can instead
  // leave it on the body or an element that holds the list. Once the write settles, preserve
  // a surviving focused control; otherwise land on the row now at its index, or walk back
  // from its recorded place when the list is empty, but only while the reader has not moved
  // the focus since the write's start (`useListWrite`'s `useLeavingWatch`), however it ended. A
  // focus that comes into anything outside the row, or a press there, means the reader moved on,
  // and the write lands the focus nowhere.
  const pendingFocus = useRef<{
    at: number;
    from: HTMLElement | null;
    returnFromPlace: () => void;
  } | null>(null);
  const listRef = useRef<HTMLUListElement>(null);
  const range = useAttachmentRange(testId);
  const registry: InFlightRegistry<Row> = {
    finish: (key, owed, accepted) => {
      if (accepted && !owed) range.retain();
      const list = listRef.current;
      const item =
        list?.querySelector<HTMLElement>(`[data-attachment-key="${CSS.escape(key)}"]`) ?? null;
      if (owed && list !== null && item !== null && item.parentElement === list) {
        const focused = document.activeElement;
        const from = focused instanceof HTMLElement && item.contains(focused) ? focused : null;
        const at = Array.prototype.indexOf.call(list.children, item);
        pendingFocus.current = { at, from, returnFromPlace: returnFromPlaceOf(from ?? item) };
      }
      setInFlight((current) => {
        const { [key]: _finished, ...rest } = current;
        return rest;
      });
    },
    inRow: (key, node) =>
      listRef.current
        ?.querySelector(`[data-attachment-key="${CSS.escape(key)}"]`)
        ?.contains(node) === true,
    start: (row) => {
      setInFlight((current) => ({
        ...current,
        [row.key]: { at: rows.findIndex((candidate) => candidate.key === row.key), row },
      }));
    },
  };
  const visible = [...rows];
  for (const { at, row } of Object.values(inFlight).sort((left, right) => left.at - right.at)) {
    if (!visible.some((candidate) => candidate.key === row.key)) {
      visible.splice(Math.min(at, visible.length), 0, row);
    }
  }
  useLayoutEffect(() => {
    const pending = pendingFocus.current;
    if (pending === null) return;
    pendingFocus.current = null;
    // On refusal the row and its control stay. Don't move focus if the reader moved it either.
    // Safari's pointer press can leave the focus on an element that holds the list.
    if (pending.from?.isConnected || !focusIsLoose(listRef.current)) return;
    const items = listRef.current?.children;
    const link = items?.[Math.min(pending.at, items.length - 1)]?.querySelector("a");
    if (link) link.focus();
    else pending.returnFromPlace();
  });
  const headingId = `attachment-list-${testId}`;
  return (
    <div ref={range.ref}>
      <section
        aria-labelledby={headingId}
        className={`rounded-xl border p-4 ${card} ${borderDefault}`}
        data-testid={testId}
      >
        <h2 className={`text-lg font-semibold ${textPrimaryOnSurface}`} id={headingId}>
          {heading}{" "}
          <span className={`text-sm font-normal ${textMutedOnSurface}`}>{rows.length}</span>
        </h2>
        {visible.length === 0 ? (
          <p className={`mt-2 text-sm ${textMutedOnSurface}`}>{emptyMessage}</p>
        ) : (
          <ul className="mt-2 space-y-2" ref={listRef}>
            {visible.map((row) => (
              <li
                className={`rounded-lg border px-3 py-2 ${borderDefault}`}
                data-attachment-key={row.key}
                data-testid={`attachment-${row.key}`}
                key={row.key}
              >
                {children(row, registry)}
              </li>
            ))}
          </ul>
        )}
      </section>
    </div>
  );
}

function useListWrite<Row extends ArchitectureTreeIssueRef>(
  issue: Row,
  project: string,
  registry: InFlightRegistry<Row>
): IssueComponentsWrite {
  const write = useIssueComponents({ ...issue, project });
  const leaving = useLeavingWatch();
  return {
    ...write,
    submit: async (input) => {
      leaving.start(true, (node) => registry.inRow(issue.key, node));
      registry.start(issue);
      const accepted = await write.submit(input);
      registry.finish(issue.key, leaving.take() !== undefined, accepted);
      return accepted;
    },
  };
}

function RowHead({ issue }: { issue: ArchitectureTreeIssueRef }): ReactNode {
  return (
    <div className="flex min-w-0 flex-1 basis-full items-center gap-x-3 sm:basis-0">
      {}
      <Link
        className={`flex min-w-0 flex-1 font-medium ${linkText} ${linkHoverText}`}
        to={buildIssuePath({ key: issue.key, kind: "issue" })}
        {...referenceTriggerProps({ key: issue.key, kind: "issue" })}
      >
        <TruncatedText className="min-w-0 flex-1">
          {issue.key} · {issue.title}
        </TruncatedText>
      </Link>
      <StatusPill>{statusText(issue.status)}</StatusPill>
    </div>
  );
}

function UnassignedRow({
  issue,
  project,
  registry,
  tree,
}: {
  issue: ArchitectureTreeIssueRef;
  project: string;
  registry: InFlightRegistry<ArchitectureTreeIssueRef>;
  tree: ArchitectureTree;
}): ReactNode {
  const write = useListWrite(issue, project, registry);
  const [reasonOpen, setReasonOpen] = useState(false);
  const [reason, setReason] = useState("");
  const declareNone = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (write.pending || reason.trim() === "") {
      return;
    }
    void write.submit({ mode: "none", reason: reason.trim() });
  };
  return (
    <div className="space-y-2">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
        <RowHead issue={issue} />
        <ComponentPicker
          components={tree.components ?? []}
          onSave={(ids) => void write.submit({ ids, mode: "explicit" })}
          saving={write.pending}
          selected={[]}
          triggerAriaLabel={`Attach ${issue.key} to components`}
        >
          Attach to…
        </ComponentPicker>
        <button
          aria-expanded={reasonOpen}
          className={secondaryButton}
          {...heldPress(write.pending, () => setReasonOpen((open) => !open))}
          type="button"
        >
          Not architectural…
        </button>
        {write.pending ? <SavingNote /> : null}
      </div>
      {reasonOpen ? (
        <form className="flex flex-wrap items-end gap-2" onSubmit={declareNone}>
          {}
          <MentionField
            body={reason}
            className="min-h-11! text-sm"
            held={write.pending}
            issueKey={issue.key}
            label={`Why ${issue.key} is not architectural`}
            labelClassName={`grid flex-1 gap-1 text-xs font-medium ${textSecondaryOnSurface}`}
            onChange={(change) => setReason(change.body)}
            onKeyDown={(event) => submitOnModifiedEnter(event)}
            project={project}
            rows={2}
            writing={dispatchWritingBox("architecture-reason", "architecture-reason")}
          />
          <button
            className={secondaryButton}
            {...heldOrDisabled(write.pending, false)}
            type="submit"
          >
            Save reason
          </button>
        </form>
      ) : null}
      <RowError error={write.error} />
    </div>
  );
}

function NotArchitecturalRow({
  issue,
  project,
  registry,
}: {
  issue: ArchitectureTreeNoneRead;
  project: string;
  registry: InFlightRegistry<ArchitectureTreeNoneRead>;
}): ReactNode {
  const write = useListWrite(issue, project, registry);
  return (
    <div className="space-y-1">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
        <RowHead issue={issue} />
        {issue.inherited_from !== null ? (
          <span className={`text-xs ${textMutedOnSurface}`}>
            inherited from{" "}
            <Link
              className={`dispatch-inline-link underline ${linkText} ${linkHoverText}`}
              to={buildIssuePath({ key: issue.inherited_from, kind: "issue" })}
            >
              {issue.inherited_from}
            </Link>
          </span>
        ) : (
          <button
            className={secondaryButton}
            {...heldPress(write.pending, () => void write.submit({ mode: "inherit" }))}
            type="button"
          >
            Reconsider
          </button>
        )}
        {write.pending ? <SavingNote /> : null}
      </div>
      <p className={`text-sm ${textSecondaryOnSurface}`}>
        {}
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown={issue.reason}
          surface="not-architectural-reason"
          tree={issue.reason_tree}
          variant="inline"
          wholeText
        />
      </p>
      <RowError error={write.error} />
    </div>
  );
}

function RetiredRow({
  issue,
  project,
  registry,
  tree,
}: {
  issue: ArchitectureTreeRetired;
  project: string;
  registry: InFlightRegistry<ArchitectureTreeRetired>;
  tree: ArchitectureTree;
}): ReactNode {
  const write = useListWrite(issue, project, registry);
  const live = (tree.components ?? [])
    .filter((component) =>
      (component.issues ?? []).some(
        (row) =>
          row.key === issue.key && (row.attached === "direct" || row.attached === "inherited")
      )
    )
    .map((component) => component.id);
  return (
    <div className="space-y-1">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
        <RowHead issue={issue} />
        {(issue.ids ?? []).map((id) => (
          <span
            className={`rounded-full px-2 py-0.5 text-xs font-medium ${badgeHigh.bg} ${badgeHigh.text}`}
            key={id}
          >
            retired: {id}
          </span>
        ))}
        <ComponentPicker
          components={tree.components ?? []}
          onSave={(ids) => void write.submit({ ids, mode: "explicit" })}
          saving={write.pending}
          selected={live}
          triggerAriaLabel={`Re-attach ${issue.key} to components`}
        >
          Re-attach to…
        </ComponentPicker>
        {write.pending ? <SavingNote /> : null}
      </div>
      <RowError error={write.error} />
    </div>
  );
}
