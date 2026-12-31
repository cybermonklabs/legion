import { Button } from "@legion/design/ui";
import { type UseQueryResult, useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";

import type { WriteBounds, WriteRequest } from "../../api/client";
import { waitingForPausedReads } from "../../api/query-client";
import { readWithinBound } from "../../api/read-bound";
import { holdHandOff, pressOfWrite } from "../../components/focus-place";
import { armHeldClick } from "../../components/held-press";
import { QueryError } from "../../components/QueryError";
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
import { textMutedOnCanvas } from "../../theme/classes";
import {
  dangerText,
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
  request,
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
  request: (row: Row) => WriteRequest<void>;
  revoke: (row: Row, bounds: WriteBounds) => Promise<void>;
  rowKey: (row: Row) => string;
  rowName: (row: Row) => string;
  unrevocable?: (row: Row) => string | null;
}): ReactNode {
  const queryClient = useQueryClient();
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
    request,
    target: () => undefined,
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
      <h2 className={`text-xl font-semibold ${textPrimaryOnCanvas}`} id={headingId}>
        {heading}
      </h2>
      <p className={`mt-1 text-sm ${textSecondaryOnCanvas}`}>{description}</p>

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
                      {column.cell(row)}
                    </TableCell>
                  ))}
                  <TableCell align="right">
                    {unrevocable?.(row) ? (
                      <span className={`text-xs whitespace-nowrap ${textMutedOnSurface}`}>
                        {unrevocable(row)}
                      </span>
                    ) : (
                      <Button
                        onClick={(event) => {
                          armHeldClick(event);
                          press(row);
                        }}
                        pending={mutation.isPending}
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
