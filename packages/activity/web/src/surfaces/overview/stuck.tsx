// biome-ignore-all lint/a11y/noRedundantRoles: Keep table semantics when rows stack on phones.
import { Button } from "@legion/design/ui";
import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useId } from "react";
import {
  type StuckOverview,
  stuckOverviewPath,
  stuckOverviewSchema,
} from "../../../../server/surfaces/overview/stuck-contract";
import { activityPageOptions } from "../../pages";
import { DataAge, LoadError, receiptTime, surfaceDataText } from "../../receipt";
import type { SurfaceProps } from "../../surface";
import { formatCount, Period, Timestamp } from "./layout";
import { holdAge } from "./present";

type Row = StuckOverview["rows"][number];

function StuckRow({ row, asOf }: { row: Row; asOf: number }) {
  const { item, waitsOn: wait, lastMovedAt, lastMovedBy, lastMovedReason, nextActor } = row;
  const name = item.kind === "issue" ? item.key : `${item.repo} #${item.number}`;
  const source = item.kind === "issue" ? "Dispatch" : "GitHub";
  return (
    <tr role="row">
      <th scope="row" role="rowheader">
        <a className="text-link overview-item-title" href={item.href} data-source-link>
          {name}
          {item.title && <> {item.title}</>}
          <span className="overview-muted"> · {source}</span>
        </a>
        {item.kind === "pull" && item.issueKeys.length > 0 && (
          <p className="overview-muted">Credited to {item.issueKeys.join(", ")}</p>
        )}
      </th>
      <td role="cell">
        <span className="overview-stuck-mobile-label" aria-hidden="true">
          Waiting on
        </span>
        {wait.kind === "check" && wait.label !== "Failed check" && (
          <span className="overview-gap">Failed check</span>
        )}
        {wait.href ? (
          <a className="text-link" href={wait.href} data-source-link>
            {wait.label}
            <span className="overview-muted"> · {source}</span>
          </a>
        ) : (
          wait.label
        )}
        {wait.reason && <p className="overview-gap">{wait.reason}</p>}
      </td>
      <td role="cell">
        <span className="overview-stuck-mobile-label" aria-hidden="true">
          Wait started
        </span>
        {wait.since === null ? (
          <span className="overview-gap">{wait.timeReason}</span>
        ) : (
          <>
            {holdAge(asOf - Date.parse(wait.since))}
            <span className="overview-gap">
              <Timestamp at={wait.since} />
            </span>
            {wait.sinceBasis && <span className="overview-gap">{wait.sinceBasis}</span>}
          </>
        )}
      </td>
      <td role="cell">
        <span className="overview-stuck-mobile-label" aria-hidden="true">
          Last movement
        </span>
        <Timestamp at={lastMovedAt} />
        <span className="overview-gap">{lastMovedBy}</span>
        {lastMovedReason && <p className="overview-gap">{lastMovedReason}</p>}
      </td>
      <td role="cell">
        <span className="overview-stuck-mobile-label" aria-hidden="true">
          Next actor
        </span>
        {nextActor.label &&
          (nextActor.href ? (
            <a className="text-link" href={nextActor.href} data-source-link>
              {nextActor.label}
            </a>
          ) : (
            nextActor.label
          ))}
        {nextActor.basis && <span className="overview-gap">{nextActor.basis}</span>}
        {nextActor.reason && <p className="overview-gap">{nextActor.reason}</p>}
      </td>
    </tr>
  );
}

function StuckSummary({ page }: { page: StuckOverview }) {
  const { receipt } = page;
  const clipped = receipt.coverage.some(
    ({ source, state }) => source === "read model" && state === "partial"
  );
  const surfaceAge = surfaceDataText(receipt.surfaceData).age;
  return (
    <>
      <div className="overview-stuck-count-line">
        <p className="overview-stuck-count">
          {page.recordedCount === null
            ? "Stuck work is not known for this selection"
            : page.recordedCount === 0
              ? "No recorded stuck work"
              : `${formatCount(page.recordedCount)} recorded stuck ${page.recordedCount === 1 ? "item" : "items"}`}
        </p>
        {page.recordedCount === null ? (
          <>
            <p className="overview-gap">{page.countReason}</p>
            {page.notes.map((note) => (
              <p key={note} className="overview-gap">
                {note}
              </p>
            ))}
          </>
        ) : (
          // The count is a lower bound: the row says so, and the gaps open from it.
          <details className="overview-stuck-gaps">
            <summary>Lower bound: what the records miss</summary>
            <p className="overview-gap">{page.countReason}</p>
            {page.notes.map((note) => (
              <p key={note} className="overview-gap">
                {note}
              </p>
            ))}
          </details>
        )}
      </div>
      <div className="overview-stuck-rule">
        <p>
          An open issue or pull request is listed when no record moved it for at least{" "}
          {page.inactivityMs / 3_600_000} hours before <Timestamp at={page.asOf} />.
        </p>
        <details className="overview-stuck-movement">
          <summary>What counts as movement</summary>
          <p className="overview-muted">
            For an issue, these records count as movement: {page.movement.issues}.
          </p>
          <p className="overview-muted">
            For a pull request, these records count as movement: {page.movement.pulls}.
          </p>
        </details>
      </div>
      <p className="overview-muted overview-stuck-data">
        {clipped ? "Available window" : "Selected window"} <Period {...page.receipt.window} />.{" "}
        {surfaceAge ?? (
          <>
            {receipt.refreshError ? "Last good data" : "Data published"}:{" "}
            <time dateTime={receipt.publishedAt}>
              {receiptTime.format(Date.parse(receipt.publishedAt))} UTC
            </time>
            .
          </>
        )}{" "}
        <DataAge receipt={receipt} />
      </p>
      {receipt.refreshError && <p className="form-error">Refresh failed: {receipt.refreshError}</p>}
    </>
  );
}

export function StuckWork({
  selection,
  observedAt,
  onWindowRead,
}: Pick<SurfaceProps, "selection" | "onWindowRead"> & { observedAt: string | null }) {
  const heading = useId();
  const client = useQueryClient();
  const options = activityPageOptions(
    stuckOverviewPath,
    stuckOverviewSchema,
    selection,
    observedAt === null ? {} : { observedAt },
    (page) => page
  );
  const query = useInfiniteQuery({ ...options, retry: false });
  const first = query.data?.pages[0];
  const windowRead = first?.receipt.window;
  useEffect(() => {
    if (windowRead) onWindowRead({ selection, window: windowRead });
  }, [windowRead, onWindowRead, selection]);
  const rows = query.data?.pages.flatMap((page) => page.rows) ?? [];

  return (
    <main className="overview overview-stuck" data-overview-ready={first ? "" : undefined}>
      <header className="overview-stuck-heading">
        <h2 id={heading}>Stuck work</h2>
        {first && <StuckSummary page={first} />}
      </header>
      {query.isPending && (
        <p className="loading" role="status">
          Loading stuck work…
        </p>
      )}
      {first && rows.length > 0 && (
        <div className="overview-stuck-list">
          <table className="overview-stuck-table" role="table" aria-labelledby={heading}>
            <thead role="rowgroup">
              <tr role="row">
                <th scope="col">Item</th>
                <th scope="col">Waiting on</th>
                <th scope="col">Wait started</th>
                <th scope="col">Last movement</th>
                <th scope="col">Next actor</th>
              </tr>
            </thead>
            <tbody role="rowgroup">
              {rows.map((row) => (
                <StuckRow key={row.item.href} row={row} asOf={Date.parse(first.asOf)} />
              ))}
            </tbody>
          </table>
        </div>
      )}
      {query.error && (
        <LoadError
          error={query.error}
          reload={() => void client.resetQueries({ queryKey: options.queryKey, exact: true })}
          action={first ? "Reload Overview" : "Retry"}
        />
      )}
      {query.hasNextPage && !query.error && (
        <div className="overview-pager">
          <Button
            type="button"
            variant="secondary-compact"
            pending={query.isFetchingNextPage}
            onClick={() => void query.fetchNextPage()}
          >
            Load more stuck work
          </Button>
        </div>
      )}
    </main>
  );
}
