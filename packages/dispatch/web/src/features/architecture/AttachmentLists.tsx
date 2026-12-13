import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import { Button, Row, RowActions, RowBody, RowGrid, RowState, RowWords } from "@legion/design";
import { StatusPill } from "@legion/design/components/Pill";
import { TruncatedText } from "@legion/design/components/TruncatedText";
import { useLeavingWatch } from "@legion/design/hooks/useFocusHandOff";
import { focusIsLoose } from "@legion/design/shell/roving";
import { badgeHigh, textPrimaryOnSurface } from "@legion/design/theme/classes";
import {
  borderDefault,
  card,
  dangerText,
  linkHoverText,
  linkText,
  secondaryButtonCompact,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "@legion/design/theme/shell-classes";
import { useQueryClient } from "@tanstack/react-query";
import {
  type FormEvent,
  type ReactNode,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { Link } from "react-router-dom";
import type {
  ArchitectureTree,
  ArchitectureTreeIssueRef,
  ArchitectureTreeNoneRead,
  ArchitectureTreeRetired,
} from "../../api/types";
import { submitOnModifiedEnter } from "../../hooks/submitOnModifiedEnter";
import { MentionField } from "../conversation/MentionField";
import { type IssueComponentsWrite, useIssueComponents } from "../issue/useIssueComponents";
import { statusText } from "../project/board-model";
import { MarkdownBody } from "../refs/MarkdownBody";
import { buildIssuePath } from "../refs/page-routes";
import { referenceTriggerProps } from "../refs/reference-trigger";
import { ComponentPicker } from "./ComponentPicker";
import { useAttachmentRange } from "./useAttachmentRange";

export type AttachmentView = "unassigned" | "none" | "retired";

const secondaryButton = secondaryButtonCompact;

/** The write's server-side refusal, under the row it belongs to. */
function RowError({ error }: { error: string | null }): ReactNode {
  return error === null ? null : (
    <p className={`type-meta ${dangerText}`} role="alert">
      {error}
    </p>
  );
}

function SavingNote(): ReactNode {
  return (
    <span className={`type-meta ${textMutedOnSurface}`} role="status">
      Saving…
    </span>
  );
}

/**
 * The side lists under the tree (spec item 12): **Unassigned** — issues no ancestor chain
 * attached, each with the component picker (`explicit`) and a `Not architectural…` reason form
 * (`none`); **Not architectural** — each with its reason, the ancestor it inherited from, and
 * `Reconsider` (`inherit`) on an issue's own row; **Retired** — issues whose set names components
 * a re-import retired, with the picker to re-attach them. Every write goes through
 * `useIssueComponents`: the row moves in the tree cache at once and stays visible here, in its
 * place, marked saving, until the PATCH resolves; a failure keeps the row with its error through
 * rollback.
 */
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
        project={project}
        rows={tree.unassigned ?? []}
        testId="unassigned-list"
        tree={tree}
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
        project={project}
        rows={tree.not_architectural ?? []}
        testId="not-architectural-list"
        tree={tree}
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
      project={project}
      rows={tree.retired_links ?? []}
      testId="retired-list"
      tree={tree}
    >
      {(row, registry) => (
        <RetiredRow issue={row} project={project} registry={registry} tree={tree} />
      )}
    </ListSection>
  );
}

interface InFlightRegistry<Item> {
  finish: (key: string, owed: boolean, accepted: boolean) => void;
  /** Whether `node` is inside the drawn row of the issue `key`. */
  inRow: (key: string, node: Node) => boolean;
  start: (row: Item) => void;
}

interface InFlightRow<Item> {
  /** The row's index in the list when its write started, so it keeps its place. */
  at: number;
  rollbackFrom?: ArchitectureTree;
  row: Item;
}

function ListSection<Item extends ArchitectureTreeIssueRef>({
  children,
  emptyMessage,
  heading,
  project,
  rows,
  testId,
  tree,
}: {
  children: (row: Item, registry: InFlightRegistry<Item>) => ReactNode;
  emptyMessage: string;
  heading: string;
  project: string;
  rows: readonly Item[];
  testId: string;
  tree: ArchitectureTree;
}): ReactNode {
  // Query observers deliver the rollback after the write settles; releasing its row first
  // would discard its native root and the failed write's inline error. A newer read can omit
  // that row legitimately, so retention ends on delivery, not on membership alone.
  const queryClient = useQueryClient();
  const [inFlight, setInFlight] = useState<Record<string, InFlightRow<Item>>>({});
  const renderedTree = useRef(tree);
  useLayoutEffect(() => {
    renderedTree.current = tree;
  }, [tree]);
  // The write draws the row's saving note in place of its controls, so the reader's own press
  // drops the focus to the body, or leaves it on an element that holds the list, where Safari's
  // pointer press of a control puts it (`focusIsLoose`): once the write settles, the focus lands
  // on the row's link (a failure keeps the row) or on the row now at its index (success), but
  // only while the reader has not moved the focus since the write's start (`useListWrite`'s
  // `useLeavingWatch`). The row draws no control while its write is out, so a focus that comes
  // into anything outside the row, or a press there, means the reader moved on, and the write
  // lands the focus nowhere.
  const pendingFocus = useRef<number | null>(null);
  const listRef = useRef<HTMLUListElement>(null);
  const range = useAttachmentRange(testId);
  const registry: InFlightRegistry<Item> = {
    finish: (key, owed, accepted) => {
      // Hold the measured local box before React removes the saved row: even the first layout
      // read after removal must still have room for the reader's current offsets.
      if (accepted && !owed) range.retain();
      const rollbackFrom = renderedTree.current;
      const awaitingRollback =
        !accepted &&
        queryClient.getQueryData<ArchitectureTree>(["architecture", project]) !== rollbackFrom;
      setInFlight((current) => {
        const { [key]: finished, ...rest } = current;
        if (finished !== undefined && owed) {
          pendingFocus.current = finished.at;
        }
        return awaitingRollback && finished !== undefined
          ? { ...current, [key]: { ...finished, rollbackFrom } }
          : rest;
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
  for (const { at, row, rollbackFrom } of Object.values(inFlight).sort(
    (left, right) => left.at - right.at
  )) {
    if (rollbackFrom !== undefined && rollbackFrom !== tree) continue;
    if (!visible.some((candidate) => candidate.key === row.key)) {
      visible.splice(Math.min(at, visible.length), 0, row);
    }
  }
  useEffect(() => {
    const delivered = Object.entries(inFlight).filter(
      ([, retained]) => retained.rollbackFrom !== undefined && retained.rollbackFrom !== tree
    );
    if (delivered.length === 0) return;
    setInFlight((current) => {
      const rest = { ...current };
      for (const [key, retained] of delivered) {
        if (rest[key] === retained) delete rest[key];
      }
      return rest;
    });
  }, [inFlight, tree]);
  useEffect(() => {
    const at = pendingFocus.current;
    if (at === null) {
      return;
    }
    pendingFocus.current = null;
    if (!focusIsLoose(listRef.current)) {
      return;
    }
    const items = listRef.current?.children;
    if (items === undefined || items.length === 0) {
      return;
    }
    items[Math.min(at, items.length - 1)]?.querySelector("a")?.focus();
  });
  const headingId = `attachment-list-${testId}`;
  return (
    <div ref={range.ref}>
      <section
        aria-labelledby={headingId}
        className={`rounded-card border p-4 ${card} ${borderDefault}`}
        data-testid={testId}
      >
        <h2 className={`type-title font-semibold ${textPrimaryOnSurface}`} id={headingId}>
          {heading}{" "}
          <span className={`type-body font-normal ${textMutedOnSurface}`}>{rows.length}</span>
        </h2>
        {visible.length === 0 ? (
          <p className={`mt-2 type-body ${textMutedOnSurface}`}>{emptyMessage}</p>
        ) : (
          <ul className="mt-2 space-y-2" ref={listRef}>
            {visible.map((row) => (
              <li
                className={`rounded-card border px-3 py-2 ${borderDefault}`}
                // The row's own mark of its issue, by which its write's watch finds it.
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

/** Runs a components write for `issue`, keeping its row in the list while it is in flight. */
function useListWrite<Item extends ArchitectureTreeIssueRef>(
  issue: Item,
  project: string,
  registry: InFlightRegistry<Item>
): IssueComponentsWrite {
  const write = useIssueComponents({ ...issue, project });
  // The row stays drawn under its key until `registry.finish` lets it leave, so the watch of its
  // write lives as long as the write; `ListSection` says what ends it.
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
    <RowWords>
      <Row>
        {/* A coarse pointer makes links inline-flex; only their inner text can ellipsize. */}
        <Link
          className={`flex min-w-0 flex-1 font-medium ${linkText} ${linkHoverText}`}
          to={buildIssuePath({ key: issue.key, kind: "issue" })}
          {...referenceTriggerProps({ key: issue.key, kind: "issue" })}
        >
          <TruncatedText className="min-w-0 flex-1">
            {issue.key} · {issue.title}
          </TruncatedText>
        </Link>
      </Row>
    </RowWords>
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
    if (reason.trim() === "") {
      return;
    }
    setReasonOpen(false);
    void write.submit({ mode: "none", reason: reason.trim() });
  };
  return (
    <Row className="space-y-2">
      <RowGrid>
        <RowHead issue={issue} />
        <RowState>
          <StatusPill>{statusText(issue.status)}</StatusPill>
          {write.pending ? <SavingNote /> : null}
        </RowState>
        <RowActions>
          {write.pending ? null : (
            <>
              <ComponentPicker
                components={tree.components ?? []}
                onSave={(ids) => void write.submit({ ids, mode: "explicit" })}
                saving={false}
                selected={[]}
                triggerAriaLabel={`Attach ${issue.key} to components`}
              >
                Attach to…
              </ComponentPicker>
              <Button
                aria-expanded={reasonOpen}
                className={secondaryButton}
                onClick={() => setReasonOpen((open) => !open)}
                variant="secondary"
              >
                Not architectural…
              </Button>
            </>
          )}
        </RowActions>
      </RowGrid>
      {reasonOpen && !write.pending ? (
        <form className="flex flex-wrap items-end gap-2" onSubmit={declareNone}>
          {/* The form lays its boxes out in a row, so the label the field wraps the box in is
              what flexes. An empty reason is refused by `declareNone` rather than by the
              browser, the box being the shared field now. */}
          <MentionField
            body={reason}
            className="min-h-11! type-body"
            issueKey={issue.key}
            label={`Why ${issue.key} is not architectural`}
            labelClassName={`grid flex-1 gap-1 type-meta ${textSecondaryOnSurface}`}
            onChange={(change) => setReason(change.body)}
            onKeyDown={(event) => submitOnModifiedEnter(event)}
            project={project}
            rows={2}
            writing={dispatchWritingBox("architecture-reason", "architecture-reason")}
          />
          <Button className={secondaryButton} type="submit" variant="secondary">
            Save reason
          </Button>
        </form>
      ) : null}
      <RowError error={write.error} />
    </Row>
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
    <Row className="space-y-1">
      <RowGrid>
        <RowHead issue={issue} />
        <RowState>
          <StatusPill>{statusText(issue.status)}</StatusPill>
          {write.pending ? <SavingNote /> : null}
        </RowState>
        {issue.inherited_from !== null ? (
          <RowBody>
            <span className={`type-meta ${textMutedOnSurface}`}>
              inherited from{" "}
              <Link
                className={`dispatch-inline-link underline ${linkText} ${linkHoverText}`}
                to={buildIssuePath({ key: issue.inherited_from, kind: "issue" })}
              >
                {issue.inherited_from}
              </Link>
            </span>
          </RowBody>
        ) : null}
        <RowActions>
          {issue.inherited_from !== null || write.pending ? null : (
            <Button
              className={secondaryButton}
              onClick={() => void write.submit({ mode: "inherit" })}
              variant="secondary"
            >
              Reconsider
            </Button>
          )}
        </RowActions>
      </RowGrid>
      <p className={`type-body ${textSecondaryOnSurface}`}>
        {/* No `source`: why the reason is no record is the reading list's
            `not-architectural-reason` (`DISPATCH_READING_SURFACES`). It is drawn from the tree
            the architecture read sends of it (`reason_tree`). */}
        <MarkdownBody
          markdown={issue.reason}
          surface="not-architectural-reason"
          tree={issue.reason_tree}
          variant="inline"
        />
      </p>
      <RowError error={write.error} />
    </Row>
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
  // The issue's surviving live attachments: its own set's components (`direct`), or the set it
  // inherits from an ancestor (`inherited`). The picker starts from them so a re-attach adds
  // the pick instead of replacing the whole set with it.
  const live = (tree.components ?? [])
    .filter((component) =>
      (component.issues ?? []).some(
        (row) =>
          row.key === issue.key && (row.attached === "direct" || row.attached === "inherited")
      )
    )
    .map((component) => component.id);
  return (
    <Row className="space-y-1">
      <RowGrid>
        <RowHead issue={issue} />
        <RowState>
          <StatusPill>{statusText(issue.status)}</StatusPill>
          {(issue.ids ?? []).map((id) => (
            <span
              className={`rounded-full px-2 py-1 type-meta ${badgeHigh.bg} ${badgeHigh.text}`}
              key={id}
            >
              retired: {id}
            </span>
          ))}
          {write.pending ? <SavingNote /> : null}
        </RowState>
        <RowActions>
          {write.pending ? null : (
            <ComponentPicker
              components={tree.components ?? []}
              onSave={(ids) => void write.submit({ ids, mode: "explicit" })}
              saving={false}
              selected={live}
              triggerAriaLabel={`Re-attach ${issue.key} to components`}
            >
              Re-attach to…
            </ComponentPicker>
          )}
        </RowActions>
      </RowGrid>
      <RowError error={write.error} />
    </Row>
  );
}
