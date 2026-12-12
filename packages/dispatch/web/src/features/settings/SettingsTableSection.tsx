import type { UseQueryResult } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { apiErrorMessage } from "../../api/client";
import { QueryError } from "../../components/QueryError";
import {
  TableBody,
  TableEmpty,
  TableHead,
  TableHeadCell,
  TableShell,
} from "../../components/TableShell";
import { textMutedOnCanvas } from "../../theme/classes";
import { textPrimaryOnCanvas, textSecondaryOnCanvas } from "../../theme/shell-classes";

/**
 * The frame that the Members and Groups sections of Settings both draw: a heading and the line
 * under it, the list's loading line and its failure with Retry, and, once the list has loaded,
 * the shared table with its head, one row for each item (`row`, which gives each row its key) and
 * its empty row. `children` is what the section draws under the table, such as a write's refusal
 * and its form, in every state of the list.
 */
export function SettingsTableSection<Row>({
  actions = false,
  children,
  columns,
  description,
  empty,
  heading,
  headingId,
  label,
  noun,
  query,
  row,
}: {
  /** Whether the table ends with a column of each row's controls, whose header only a screen
   *  reader reads. */
  actions?: boolean;
  children: ReactNode;
  /** The header of each column before the controls. */
  columns: readonly string[];
  description: string;
  /** What the table says when the list is empty. */
  empty: string;
  heading: string;
  headingId: string;
  /** The table's accessible name. */
  label: string;
  /** What the list holds, in its loading line and its failure: `members` gives `Loading members…`. */
  noun: string;
  query: UseQueryResult<readonly Row[]>;
  row: (item: Row) => ReactNode;
}): ReactNode {
  return (
    <section aria-labelledby={headingId}>
      <h2 className={`text-xl font-semibold ${textPrimaryOnCanvas}`} id={headingId}>
        {heading}
      </h2>
      <p className={`mt-1 text-sm ${textSecondaryOnCanvas}`}>{description}</p>
      {query.isPending ? <p className={`mt-6 ${textMutedOnCanvas}`}>{`Loading ${noun}…`}</p> : null}
      {query.isError ? (
        <QueryError
          message={apiErrorMessage(query.error, `Couldn't load ${noun}.`)}
          onRetry={() => void query.refetch()}
          retrying={query.isFetching}
        />
      ) : null}
      {query.isSuccess ? (
        <TableShell className="mt-6" holdsControls label={label}>
          <TableHead>
            {columns.map((column) => (
              <TableHeadCell key={column}>{column}</TableHeadCell>
            ))}
            {actions ? (
              <TableHeadCell>
                <span className="sr-only">Actions</span>
              </TableHeadCell>
            ) : null}
          </TableHead>
          <TableBody>
            {query.data.length === 0 ? (
              <TableEmpty colSpan={columns.length + (actions ? 1 : 0)}>{empty}</TableEmpty>
            ) : (
              query.data.map((item) => row(item))
            )}
          </TableBody>
        </TableShell>
      ) : null}
      {children}
    </section>
  );
}
