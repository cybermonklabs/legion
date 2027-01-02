import { useQuery } from "@tanstack/react-query";
import {
  type ColumnDef,
  getCoreRowModel,
  getFilteredRowModel,
  getGroupedRowModel,
  getPaginationRowModel,
  type OnChangeFn,
  type PaginationState,
  useReactTable,
} from "@tanstack/react-table";
import type { ReactNode } from "react";
import type { RowNoun } from "../../components/DataTable";
import { EmptyState } from "../../components/EmptyState";
import { LoadingLine } from "../../components/LoadingLine";
import { exactTimeLabel } from "../../components/list/age";
import { Pager, type PagerOptions } from "../../components/Pager";
import { QueryError } from "../../components/QueryError";
import { useTableAddress } from "../../lib/page-address";
import { textMutedOnCanvas } from "../../theme/classes";
import { borderDefault, textSecondaryOnCanvas } from "../../theme/shell-classes";
import { ActivityShell } from "../activity-shell/ActivityShell";
import { type ActivityScope, useActivityScope } from "../activity-shell/activity-address";
import { claimOf } from "../activity-shell/activity-claims";
import { ClaimNote } from "../activity-shell/ClaimNote";
import { StuckTable } from "./StuckTable";
import type { ActivityStuckAnswer, StuckFacts } from "./stuck-answer";
import { TELEMETRY_CONFIGURED } from "./stuck-answer";
import { type StuckLineRow, stuckLines } from "./stuck-lines";
import { STUCK_PAGE_SIZES, STUCK_TABLE, type StuckPaging, stuckQuery } from "./stuck-read";
import {
  countWords,
  hoursWords,
  MOVEMENT_SUMMARY,
  STUCK_EMPTY,
  STUCK_EMPTY_NOT_KNOWN,
  STUCK_LOADING,
  STUCK_NOT_KNOWN,
  STUCK_READ_FAILED,
} from "./stuck-words";

const PAGER: PagerOptions = {
  pageSizes: [...STUCK_PAGE_SIZES],
  testId: "activity-stuck-pager",
  total: false,
};

const NOUN: RowNoun = {
  group: { many: "groups", one: "group" },
  line: { many: "issues", one: "issue" },
  many: "issues",
  one: "issue",
};

const PAGER_COLUMNS: ColumnDef<{ readonly key: string }>[] = [{ accessorKey: "key", id: "key" }];

function countOfPage(answer: ActivityStuckAnswer, paging: StuckPaging): number {
  if (answer.total !== null) return answer.total;
  const read = paging.page * paging.pageSize + answer.items.length;
  return answer.items.length < paging.pageSize ? read : read + paging.pageSize;
}

function StuckPager({
  answer,
  onPaginate,
  paging,
}: {
  readonly answer: ActivityStuckAnswer;
  readonly onPaginate: OnChangeFn<PaginationState>;
  readonly paging: StuckPaging;
}): ReactNode {
  const table = useReactTable({
    columns: PAGER_COLUMNS,
    data: answer.items.map(({ key }) => ({ key })),
    getCoreRowModel: getCoreRowModel(),
    getFilteredRowModel: getFilteredRowModel(),
    getGroupedRowModel: getGroupedRowModel(),
    getPaginationRowModel: getPaginationRowModel(),
    getRowId: (row) => row.key,
    manualFiltering: true,
    manualPagination: true,
    onPaginationChange: onPaginate,
    rowCount: countOfPage(answer, paging),
    state: { pagination: { pageIndex: paging.page, pageSize: paging.pageSize } },
  });
  return <Pager {...PAGER} noun={NOUN} table={table} />;
}

function MovementRule({ facts }: { readonly facts: StuckFacts }): ReactNode {
  return (
    <details className={`rounded-lg border px-3 py-2 ${borderDefault}`}>
      <summary className="min-h-11 cursor-pointer py-2 text-sm">{MOVEMENT_SUMMARY}</summary>
      <p className={`mt-1 text-sm ${textSecondaryOnCanvas}`}>
        An issue moves on: {facts.movement.issues}
      </p>
      <p className={`mt-1 text-sm ${textSecondaryOnCanvas}`}>
        A pull request moves on: {facts.movement.pulls}
      </p>
    </details>
  );
}

function StuckWorkFacts({ answer }: { readonly answer: ActivityStuckAnswer }): ReactNode {
  const facts = answer.stuck ?? null;
  const count = claimOf(answer.total, answer.total_unknown);
  const telemetry = answer.telemetry;
  return (
    <section
      aria-label="Stuck work facts"
      className={`mb-4 grid gap-2 border-b pb-4 text-sm ${borderDefault}`}
    >
      {facts === null ? null : (
        <p className={textSecondaryOnCanvas}>
          As of <time dateTime={facts.as_of}>{exactTimeLabel(new Date(facts.as_of))}</time>. Listed
          when no record moved it for at least {hoursWords(facts.inactivity_ms)} before that time.
        </p>
      )}
      <p className="font-semibold">
        <ClaimNote claim={count} notKnown={STUCK_NOT_KNOWN}>
          {(total) => countWords(total, facts?.lines ?? 0)}
        </ClaimNote>
      </p>
      {(facts?.notes ?? []).map((note) => (
        <p className={textMutedOnCanvas} key={note}>
          {note}
        </p>
      ))}
      {telemetry.state === TELEMETRY_CONFIGURED || telemetry.note === null ? null : (
        <p className={textMutedOnCanvas}>{telemetry.note}</p>
      )}
      {facts === null ? null : <MovementRule facts={facts} />}
    </section>
  );
}

function StuckWork({ scope }: { readonly scope: ActivityScope }): ReactNode {
  const { setPagination, view } = useTableAddress(STUCK_TABLE);
  const paging: StuckPaging = { page: view.page, pageSize: view.pageSize };
  const read = useQuery(stuckQuery(scope, paging));
  if (read.isPending) return <LoadingLine>{STUCK_LOADING}</LoadingLine>;
  if (read.isError) {
    return (
      <QueryError
        error={read.error}
        message={`${STUCK_READ_FAILED} ${read.error.message}`}
        onRetry={() => read.refetch()}
        retrying={read.isFetching}
      />
    );
  }
  const answer = read.data;
  const lines: readonly StuckLineRow[] = stuckLines(answer.items);
  const count = claimOf(answer.total, answer.total_unknown);
  return (
    <>
      <StuckWorkFacts answer={answer} />
      {lines.length === 0 || answer.stuck == null ? (
        <EmptyState
          label="Stuck work empty state"
          message={count.known === null ? STUCK_EMPTY_NOT_KNOWN : STUCK_EMPTY}
        />
      ) : (
        <StuckTable asOf={answer.stuck.as_of} rows={lines} />
      )}
      <div className="mt-3">
        <StuckPager answer={answer} onPaginate={setPagination} paging={paging} />
      </div>
    </>
  );
}

export function ActivityStuckPage(): ReactNode {
  const [scope] = useActivityScope();
  return (
    <ActivityShell view="stuck">
      <StuckWork scope={scope} />
    </ActivityShell>
  );
}
