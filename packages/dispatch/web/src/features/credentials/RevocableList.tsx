import { Button, Tooltip } from "@legion/design";
import { useTooltips } from "@legion/design/components/surface";
import {
  TableBody,
  TableCell,
  TableEmpty,
  TableHead,
  TableHeadCell,
  TableRow,
  TableShell,
} from "@legion/design/components/TableShell";
import { textMutedOnCanvas } from "@legion/design/theme/classes";
import {
  dangerText,
  textMutedOnSurface,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
  textSecondaryOnSurface,
} from "@legion/design/theme/shell-classes";
import type { UseQueryResult } from "@tanstack/react-query";
import type { ReactNode } from "react";
import type { WriteBounds } from "../../api/client";
import { QueryError } from "../../components/QueryError";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { Timestamp } from "../refs/Timestamp";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { refusedNote, useKeyedWrite, useRefusalOfSubject } from "../writes/useKeyedWrite";

/** One secondary line drawn under a cell's primary words. */
export interface RevocableDetailLine {
  readonly line: string;
  readonly mono?: boolean;
  readonly tooltip?: string;
}

/** Typed data a `RevocableList` cell draws: plain text, a timestamp, a monospace identifier, or a
 *  primary line with secondary detail lines below it. */
export type RevocableCellData =
  | string
  | null
  | { readonly kind: "timestamp"; readonly at: string }
  | { readonly kind: "mono"; readonly line: string }
  | {
      readonly kind: "titled";
      readonly details: readonly RevocableDetailLine[];
      readonly primary: string;
    };

/** One column of a `RevocableList`: its header, and the typed data a row shows under it. The first
 *  column names the row. */
export interface RevocableColumn<Row> {
  readonly cell: (row: Row) => RevocableCellData;
  readonly header: string;
}

function renderCellData(data: RevocableCellData, tooltips: boolean): ReactNode {
  if (data === null || typeof data === "string") return data;
  if (data.kind === "timestamp") return <Timestamp at={data.at} ownStop />;
  if (data.kind === "mono") return <span className="font-mono type-meta">{data.line}</span>;
  return (
    <>
      {data.primary}
      {data.details.map((detail, index) => {
        const key = `${index}:${detail.line}`;
        const className = `block ${detail.mono ? "font-mono " : ""}type-meta font-normal ${textSecondaryOnSurface}`;
        if (detail.tooltip === undefined) {
          return (
            <span className={className} key={key}>
              {detail.line}
            </span>
          );
        }
        return (
          <Tooltip content={detail.tooltip} key={key}>
            {/* biome-ignore lint/a11y/noNoninteractiveTabindex: this detail's complete value has no existing focus owner. */}
            <span
              className={className}
              tabIndex={tooltips && detail.tooltip.trim() !== "" ? 0 : undefined}
            >
              {detail.line}
            </span>
          </Tooltip>
        );
      })}
    </>
  );
}
/**
 * The revocable table `GrantsSection` and `MachineLoginsSection` both render: a heading and what
 * the list holds, the list's loading, failed and listed states, one row per item with a Revoke
 * button, and a refused revoke's broker message under the table (a `NOT_APPROVER` 403 among them),
 * so no refusal is silent. One line under the table speaks for every row, so it names the row the
 * revoke was of (`rowName`), and it goes once that row leaves the list - revoked elsewhere, or
 * expired - rather than stand under rows it was never about. Each section hands over its own
 * query, columns and revoke call, and `confirm` when a revoke asks first; the list owns the one
 * revoke in flight: every Revoke button is held while it is pending (`heldPress`), never disabled,
 * so the pressed Revoke keeps the focus and a press of any Revoke does nothing, and the submit
 * guard drops a second press that lands before that re-render (a same-tick double click).
 * `onRevoked` runs once a revoke succeeds, for the section to refresh what it changed. A section
 * may also list rows the broker lets nobody revoke: `unrevocable` names why for such a row, which
 * is then read-only, with that line where its button would be, so the page offers no button that
 * can only fail.
 */
export function RevocableList<Row>({
  className,
  columns,
  confirm,
  description,
  empty,
  heading,
  headingId,
  noun,
  onRevoked,
  query,
  revoke,
  rowKey,
  rowName,
  unrevocable,
}: {
  className: string;
  columns: readonly RevocableColumn<Row>[];
  confirm?: (row: Row) => string;
  description: string;
  empty: string;
  heading: string;
  headingId: string;
  noun: string;
  onRevoked: () => void;
  query: UseQueryResult<readonly Row[]>;
  /** One attempt of `row`'s revoke - a `POST` of its revoke route - under the write's key. */
  revoke: (row: Row, bounds: WriteBounds) => Promise<void>;
  rowKey: (row: Row) => string;
  /** `row` as the list's sentences of its revoke name it: `the machine login for devbox`. */
  rowName: (row: Row) => string;
  /** Why nobody may revoke `row`, in place of its Revoke button, and null for a row anybody
   *  listed here may revoke. A section gives it where the broker refuses every person's revoke
   *  of some rows it lists, so the page never offers a button that can only fail. */
  unrevocable?: (row: Row) => string | null;
}): ReactNode {
  const tooltips = useTooltips();
  const submitGuard = useSubmitGuard();
  // The list shows a refused revoke itself, under the table.
  const mutation = useKeyedWrite({
    inline: true,
    label: (row: Row) => `${heading}: revoke ${rowKey(row)}`,
    onSettled: () => submitGuard.release(),
    onSuccess: onRevoked,
    method: "POST",
    write: revoke,
  });
  const refused = useRefusalOfSubject(
    mutation,
    (row) => query.data?.some((listed) => rowKey(listed) === rowKey(row)) === true
  )
    ? mutation.variables
    : undefined;
  const press = (row: Row) => {
    if (confirm === undefined || window.confirm(confirm(row))) {
      submitGuard.guard(() => mutation.mutate(row));
    }
  };

  return (
    <section aria-labelledby={headingId} className={className}>
      <h2 className={`type-title ${textPrimaryOnCanvas}`} id={headingId}>
        {heading}
      </h2>
      <p className={`mt-1 type-body ${textSecondaryOnCanvas}`}>{description}</p>
      {query.isPending ? <p className={`mt-6 ${textMutedOnCanvas}`}>Loading {noun}…</p> : null}
      {query.isError ? (
        <div className="mt-6">
          <QueryError
            message={`Couldn't load ${noun}.`}
            onRetry={() => void query.refetch()}
            retrying={query.isFetching}
          />
        </div>
      ) : null}
      {query.isSuccess ? (
        <TableShell
          className="mt-6"
          holdsControls={query.data.some((row) => !unrevocable?.(row))}
          label={heading}
        >
          <TableHead>
            {columns.map((column) => (
              <TableHeadCell key={column.header}>{column.header}</TableHeadCell>
            ))}
            <TableHeadCell>
              <span className="sr-only">Actions</span>
            </TableHeadCell>
          </TableHead>
          <TableBody>
            {query.data.length === 0 ? (
              <TableEmpty colSpan={columns.length + 1}>{empty}</TableEmpty>
            ) : (
              query.data.map((row) => (
                <TableRow key={rowKey(row)}>
                  {columns.map((column, index) => (
                    <TableCell
                      key={column.header}
                      tone={index === 0 ? "primary" : "secondary"}
                      weight={index === 0 ? "medium" : "normal"}
                    >
                      {renderCellData(column.cell(row), tooltips)}
                    </TableCell>
                  ))}
                  <TableCell align="right">
                    {unrevocable?.(row) ? (
                      <span className={`type-meta whitespace-nowrap ${textMutedOnSurface}`}>
                        {unrevocable(row)}
                      </span>
                    ) : (
                      <Button
                        className="min-h-11 type-meta font-normal whitespace-nowrap"
                        held={mutation.isPending}
                        onPress={() => press(row)}
                        variant="ghost"
                      >
                        Revoke
                      </Button>
                    )}
                  </TableCell>
                </TableRow>
              ))
            )}
          </TableBody>
        </TableShell>
      ) : null}
      {/* A revoke the reader stopped may have been made, and Revoke is a press of its own, under
          a key of its own: it never makes the stopped revoke again. */}
      {refused === undefined ? null : (
        <p className={`mt-2 ${dangerText}`}>
          {mutation.error instanceof SendStoppedError
            ? stoppedWriteNote(`the revoke of ${rowName(refused)}`, "made", {
                anew: "Pressing Revoke again sends a new revoke.",
              })
            : refusedNote(`revoke ${rowName(refused)}`, mutation.error)}
        </p>
      )}
    </section>
  );
}
