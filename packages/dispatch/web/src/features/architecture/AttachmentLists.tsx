import type {
  ArchitectureTree,
  ArchitectureTreeIssueRef,
  ArchitectureTreeNoneRead,
  ArchitectureTreeRetired,
} from "@legion/contracts/dispatch-api-v2";
import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import { Button } from "@legion/design/ui";
import { type FormEvent, type ReactNode, useLayoutEffect, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { returnFromPlaceOf } from "../../components/focus-place";
import { armHeldClick } from "../../components/held-press";
import { StatusPill } from "../../components/list/status";
import { TruncatedText } from "../../components/TruncatedText";
import { submitOnModifiedEnter } from "../../hooks/submitOnModifiedEnter";
import { useLeavingWatch } from "../../hooks/useFocusHandOff";
import { statusText } from "../../lib/issue-status";
import { focusIsLoose } from "../../lib/roving";
import { badgeHigh, textPrimaryOnSurface } from "../../theme/classes";
import {
  borderDefault,
  card,
  dangerText,
  linkHoverText,
  linkText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { MentionField } from "../conversation/MentionField";
import { type IssueComponentsWrite, useIssueComponents } from "../issue/useIssueComponents";
import { MarkdownBody } from "../refs/MarkdownBody";
import { buildIssuePath } from "../refs/page-routes";
import { referenceTriggerProps } from "../refs/reference-trigger";
import { WHOLE_TEXT } from "../refs/task-comments";
import { ComponentPicker } from "./ComponentPicker";
import { useAttachmentRange } from "./useAttachmentRange";

export type AttachmentView = "unassigned" | "none" | "retired";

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
  const [inFlight, setInFlight] = useState<Record<string, InFlightRow<Row>>>({});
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
        className={`rounded-lg border p-4 ${card} ${borderDefault}`}
        data-testid={testId}
      >
        <h2 className={`text-xl font-semibold ${textPrimaryOnSurface}`} id={headingId}>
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
      <StatusPill status={issue.status}>{statusText(issue.status)}</StatusPill>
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
  const [declaring, setDeclaring] = useState(false);
  const declareNone = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (write.pending || reason.trim() === "") {
      return;
    }
    setDeclaring(true);
    void write.submit({ mode: "none", reason: reason.trim() }).finally(() => setDeclaring(false));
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
          triggerAriaLabel={
            write.pending
              ? `Saving components of ${issue.key}`
              : `Attach ${issue.key} to components`
          }
        >
          Attach to…
        </ComponentPicker>
        <Button
          aria-expanded={reasonOpen}
          onClick={(event) => {
            armHeldClick(event);
            setReasonOpen((open) => !open);
          }}
          pending={write.pending}
          variant="secondary-compact"
        >
          Not architectural…
        </Button>
        {write.pending ? <SavingNote /> : null}
      </div>
      {reasonOpen ? (
        <form className="flex flex-wrap items-end gap-2" onSubmit={declareNone}>
          {}
          <MentionField
            body={reason}
            held={write.pending}
            issueKey={issue.key}
            label={`Why ${issue.key} is not architectural`}
            labelClassName={`grid flex-1 gap-1 text-xs font-medium ${textSecondaryOnSurface}`}
            onChange={(change) => setReason(change.body)}
            onKeyDown={(event) => submitOnModifiedEnter(event)}
            project={project}
            start="twoLines"
            writing={dispatchWritingBox("architecture-reason", "architecture-reason")}
          />
          <Button
            onClick={armHeldClick}
            pending={write.pending}
            type="submit"
            variant="secondary-compact"
          >
            {declaring ? "Saving reason…" : "Save reason"}
          </Button>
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
    <div className="space-y-1 xl:any-pointer-coarse:space-y-2">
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
          <Button
            onClick={(event) => {
              armHeldClick(event);
              void write.submit({ mode: "inherit" });
            }}
            pending={write.pending}
            variant="secondary-compact"
          >
            {write.pending ? "Reconsidering…" : "Reconsider"}
          </Button>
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
            className={`inline-flex min-h-5 items-center rounded-full px-2 text-xs font-medium ${badgeHigh.bg} ${badgeHigh.text}`}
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
          triggerAriaLabel={
            write.pending
              ? `Saving components of ${issue.key}`
              : `Re-attach ${issue.key} to components`
          }
        >
          Re-attach to…
        </ComponentPicker>
        {write.pending ? <SavingNote /> : null}
      </div>
      <RowError error={write.error} />
    </div>
  );
}
