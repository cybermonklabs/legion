import { type QueryKey, type UseQueryResult, useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";

import type { WriteBounds } from "../../api/client";
import { usePageRead } from "../../api/page-error";
import { waitingForPausedReads } from "../../api/query-client";
import { readWithinBound } from "../../api/read-bound";
import { holdHandOff, pressOfWrite } from "../../components/focus-place";
import { heldPress } from "../../components/held-press";
import { PageError } from "../../components/PageError";
import { RefreshFailed } from "../../components/RefreshFailed";
import {
  TableBody,
  TableCell,
  TableEmpty,
  TableHead,
  TableHeadCell,
  TableRow,
  TableShell,
} from "../../components/TableShell";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { hoverToDangerText, textMutedOnCanvas } from "../../theme/classes";
import {
  dangerText,
  secondaryButtonBorder,
  secondaryButtonDisabledText,
  secondaryButtonHoverBorder,
  secondaryButtonText,
  textMutedOnSurface,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { refusedNote, useKeyedWrite, useRefusalOfSubject } from "../writes/useKeyedWrite";

export interface RevocableColumn<Row> {
  cell: (row: Row) => ReactNode;
  header: string;
}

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
  queryKey,
  revoke,
  rowKey,
  rowName,
  unrevocable,
}: {
  className: string;
  columns: readonly RevocableColumn<Row>[];
  confirm?: (row: Row) => string;
  description: ReactNode;
  empty: string;
  heading: string;
  headingId: string;
  noun: string;
  onRevoked: () => Promise<void>;
  query: UseQueryResult<readonly Row[]>;
  queryKey: QueryKey;
  revoke: (row: Row, bounds: WriteBounds) => Promise<void>;
  rowKey: (row: Row) => string;
  rowName: (row: Row) => string;
  unrevocable?: (row: Row) => string | null;
}): ReactNode {
  const queryClient = useQueryClient();
  const read = usePageRead(queryKey, query);
  const submitGuard = useSubmitGuard();
  const mutation = useKeyedWrite({
    inline: true,
    label: (row: Row) => `${heading}: revoke ${rowKey(row)}`,
    onSettled: () => submitGuard.release(),
    onMutate: pressOfWrite,
    onSuccess: async (_result, _row, press) => {
      const answered = holdHandOff(press);
      try {
        await readWithinBound(waitingForPausedReads(queryClient, onRevoked));
      } finally {
        answered();
      }
    },
    method: "POST",
    write: revoke,
  });
  const refused = useRefusalOfSubject(
    mutation,
    (row) => !read.replaced && query.data?.some((listed) => rowKey(listed) === rowKey(row)) === true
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
      <h2 className={`text-xl font-semibold ${textPrimaryOnCanvas}`} id={headingId}>
        {heading}
      </h2>
      <p className={`mt-1 text-sm ${textSecondaryOnCanvas}`}>{description}</p>

      {read.kind === "loading" ? (
        <p className={`mt-6 ${textMutedOnCanvas}`}>Loading {noun}…</p>
      ) : null}
      {read.replaced ? (
        <div className="mt-6">
          <PageError message={`Couldn't load ${noun}.`} reads={[read]} />
        </div>
      ) : null}
      <RefreshFailed className="mt-6" reads={[read]} what={`the ${noun}`} />
      {query.data !== undefined && !read.replaced ? (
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
                      {column.cell(row)}
                    </TableCell>
                  ))}
                  <TableCell align="right">
                    {unrevocable?.(row) ? (
                      <span className={`text-xs whitespace-nowrap ${textMutedOnSurface}`}>
                        {unrevocable(row)}
                      </span>
                    ) : (
                      <button
                        className={`min-h-11 rounded-lg border px-3 py-1 text-xs font-medium whitespace-nowrap refused:cursor-not-allowed refused:opacity-50 ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder} ${secondaryButtonDisabledText} ${hoverToDangerText}`}
                        {...heldPress(mutation.isPending, () => press(row))}
                        type="button"
                      >
                        Revoke
                      </button>
                    )}
                  </TableCell>
                </TableRow>
              ))
            )}
          </TableBody>
        </TableShell>
      ) : null}
      {}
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
