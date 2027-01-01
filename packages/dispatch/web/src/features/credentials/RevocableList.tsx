import { Button } from "@legion/design/ui";
import { type QueryKey, type UseQueryResult, useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";

import type { WriteBounds, WriteRequest } from "../../api/client";
import { usePageRead } from "../../api/page-error";
import { waitingForPausedReads } from "../../api/query-client";
import { readWithinBound } from "../../api/read-bound";
import { holdHandOff, pressOfWrite } from "../../components/focus-place";
import { armHeldClick } from "../../components/held-press";
import { LoadingLine } from "../../components/LoadingLine";
import { Timestamp } from "../../components/list/age";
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
import {
  dangerText,
  textMutedOnSurface,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { doubtedNote } from "../writes/keyed-write";
import { refusedNote, useKeyedWrite, useRefusalOfSubject } from "../writes/useKeyedWrite";

type RevocableCell =
  | string
  | null
  | { readonly at: string }
  | { readonly id: string }
  | {
      readonly text: string;
      readonly under: readonly {
        readonly mono?: true;
        readonly text: string;
        readonly title?: string;
      }[];
    };

export interface RevocableColumn<Row> {
  cell: (row: Row) => RevocableCell;
  header: string;
}

function CellContent({ cell }: { readonly cell: RevocableCell }): ReactNode {
  if (cell === null || typeof cell === "string") return cell;
  if ("at" in cell) return <Timestamp at={cell.at} />;
  if ("id" in cell) return <span className="font-mono text-xs">{cell.id}</span>;
  return (
    <>
      {cell.text}
      {cell.under.map((line, index) => (
        <span
          className={`block text-xs font-normal ${line.mono === true ? "font-mono " : ""}${textSecondaryOnSurface}`}
          // biome-ignore lint/suspicious/noArrayIndexKey: two lines can hold the same words, and their order is fixed.
          key={index}
          title={line.title}
        >
          {line.text}
        </span>
      ))}
    </>
  );
}

export function RevocableList<Row>({
  children,
  className,
  columns,
  confirm,
  empty,
  heading,
  headingId,
  noun,
  onRevoked,
  query,
  queryKey,
  request,
  revoke,
  rowKey,
  rowName,
  unrevocable,
}: {
  children: ReactNode;
  className: string;
  columns: readonly RevocableColumn<Row>[];
  confirm?: (row: Row) => string;
  empty: string;
  heading: string;
  headingId: string;
  noun: string;
  onRevoked: () => Promise<void>;
  query: UseQueryResult<readonly Row[]>;
  queryKey: QueryKey;
  request: (row: Row) => WriteRequest<void>;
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
    request,
    target: () => undefined,
    write: revoke,
  });
  const refused = useRefusalOfSubject(
    mutation,
    (row) => !read.replaced && query.data?.some((listed) => rowKey(listed) === rowKey(row)) === true
  )
    ? mutation.variables
    : undefined;
  const revoking = (row: Row) =>
    mutation.isPending &&
    mutation.variables !== undefined &&
    rowKey(mutation.variables) === rowKey(row);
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
      <p className={`mt-1 text-sm ${textSecondaryOnCanvas}`}>{children}</p>

      {read.kind === "loading" ? (
        <LoadingLine className="mt-6">{`Loading ${noun}…`}</LoadingLine>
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
                      <CellContent cell={column.cell(row)} />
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
                        {revoking(row) ? "Revoking…" : "Revoke"}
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
          {doubtedNote(
            mutation.error,
            `the revoke of ${rowName(refused)}`,
            "made",
            "Pressing Revoke again sends a new revoke."
          ) ?? refusedNote(`revoke ${rowName(refused)}`, mutation.error)}
        </p>
      )}
    </section>
  );
}
