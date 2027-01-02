import { Button } from "@legion/design/ui";
import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useEffect, useId } from "react";
import {
  type StuckOverview,
  stuckOverviewPath,
  stuckOverviewSchema,
} from "../../../../server/surfaces/overview/stuck-contract";
import { activityPageOptions } from "../../pages";
import { LoadError } from "../../receipt";
import type { SurfaceProps } from "../../surface";
import { formatCount } from "./layout";
import { formatUtc } from "./present";

type Row = StuckOverview["rows"][number];
type Wait = Row["waitsOn"];

/** A row with the rows it blocks, which stand under it. */
type Listed = { row: Row; blocks: Row[] };

/** The groups, each by what would move its items. A row's wait kind chooses its group. */
const groups = [
  { id: "person", label: "Waits for a person", kinds: ["ask", "review", "changes_requested"] },
  { id: "agent", label: "Agent stopped", kinds: ["agent"] },
  { id: "check", label: "Check failed", kinds: ["check"] },
  { id: "merge", label: "Approved, not merged", kinds: ["merge", "queue"] },
  { id: "blocked", label: "Blocked by another issue", kinds: ["blocker"] },
  { id: "idle", label: "Nobody claimed it", kinds: ["unclaimed", "none"] },
] as const;
const groupOf = (kind: Wait["kind"]) =>
  groups.find(({ kinds }) => (kinds as readonly string[]).includes(kind)) ?? groups[5];

/** The first words of a label, so that a wait never takes a line of its own. */
const firstWords = (text: string, words: number) => {
  const cut = text.split(/\s+/).slice(0, words).join(" ");
  return cut.length < text.length ? `${cut}…` : cut;
};

/** What the row waits on, in two to five words. The whole of the server's words is the tooltip. */
function waitWords({ kind, label }: Wait) {
  switch (kind) {
    case "check":
      return /check/i.test(label) ? "Check failed" : `${firstWords(label, 3)} failed`;
    case "ask":
      return "Waits for an answer";
    case "agent":
      return "Agent stopped";
    case "queue":
      return "In the merge queue";
    case "merge":
      return "Approved, not merged";
    case "review":
      return "Needs review";
    case "unclaimed":
      return "Nobody claimed it";
    case "none":
      return "Nothing to wait on";
    default:
      return firstWords(label, 5);
  }
}

/** How long the wait has lasted at the read's time, in one or two characters and a unit. */
function age(since: string | null, asOf: number) {
  if (since === null) return "—";
  const minutes = Math.floor(Math.max(0, asOf - Date.parse(since)) / 60_000);
  if (minutes < 60) return `${Math.max(1, minutes)} m`;
  const hours = Math.floor(minutes / 60);
  return hours < 48 ? `${hours} h` : `${Math.floor(hours / 24)} d`;
}

/** Everything the records say about one cell, for the tooltip of that cell. */
const notes = (...parts: (string | null)[]) => parts.filter((part) => part !== null).join(" ");

function StuckRow({ row, asOf, under }: { row: Row; asOf: number; under?: boolean }) {
  const { item, waitsOn: wait, nextActor, lastMovedAt, lastMovedBy, lastMovedReason } = row;
  const name = item.kind === "issue" ? item.key : `#${item.number}`;
  return (
    <li className="stuck-row" data-under={under ? "" : undefined} data-wait={wait.kind}>
      <a
        className="stuck-item text-link"
        href={item.href}
        data-source-link
        title={item.title ?? name}
      >
        <span className="stuck-key">{name}</span>
        {item.title && <span className="stuck-title-text"> {item.title}</span>}
      </a>
      {wait.href ? (
        <a
          className="stuck-wait text-link"
          href={wait.href}
          data-source-link
          title={notes(wait.label, wait.reason)}
        >
          {waitWords(wait)}
        </a>
      ) : (
        <span className="stuck-wait" title={notes(wait.label, wait.reason)}>
          {waitWords(wait)}
        </span>
      )}
      <span
        className="stuck-age"
        title={notes(
          wait.since === null ? wait.timeReason : `Waiting since ${formatUtc(wait.since)}.`,
          wait.sinceBasis,
          `Last moved ${formatUtc(lastMovedAt)}: ${lastMovedBy}.`,
          lastMovedReason
        )}
      >
        {age(wait.since, asOf)}
      </span>
      {nextActor.href ? (
        <a
          className="stuck-who text-link"
          href={nextActor.href}
          data-source-link
          title={notes(nextActor.basis, nextActor.reason)}
        >
          {nextActor.label}
        </a>
      ) : (
        <span className="stuck-who" title={notes(nextActor.basis, nextActor.reason)}>
          {nextActor.label ?? "—"}
        </span>
      )}
    </li>
  );
}

/** The key of the issue a blocked row waits for, from the wait's own words. */
function blockerKey(row: Row) {
  if (row.waitsOn.kind !== "blocker") return null;
  return /([A-Z][A-Z0-9]*-\d+)\s*$/.exec(row.waitsOn.label)?.[1] ?? null;
}

/**
 * The rows by group, each group with the rows it holds: a blocked row stands under the row that
 * blocks it, wherever that row is listed, so that one repair visibly frees several. Groups with
 * the most held-up work first, and the longest wait first inside a group.
 */
export function groupRows(rows: readonly Row[]) {
  const waited = (row: Row) =>
    row.waitsOn.since === null ? Number.MAX_SAFE_INTEGER : Date.parse(row.waitsOn.since);
  const byKey = new Map<string, Row>();
  for (const row of rows) if (row.item.kind === "issue") byKey.set(row.item.key, row);
  const parentOf = new Map<Row, Row>();
  for (const row of rows) {
    const key = blockerKey(row);
    const blocker = key === null ? undefined : byKey.get(key);
    if (blocker && blocker !== row) parentOf.set(row, blocker);
  }
  // In a loop of blockers, the row that has waited longest stands at the top.
  for (const row of rows) {
    const seen = new Set<Row>();
    let at: Row | undefined = row;
    while (at && !seen.has(at)) {
      seen.add(at);
      at = parentOf.get(at);
    }
    if (!at) continue;
    const loop: Row[] = [];
    let member = at;
    do {
      loop.push(member);
      member = parentOf.get(member) ?? at;
    } while (member !== at);
    parentOf.delete(loop.reduce((a, b) => (waited(b) < waited(a) ? b : a)));
  }
  const topOf = (row: Row) => {
    let at = row;
    for (let next = parentOf.get(at); next; next = parentOf.get(at)) at = next;
    return at;
  };
  const blocks = new Map<Row, Row[]>();
  const own: Row[] = [];
  for (const row of rows) {
    if (!parentOf.has(row)) own.push(row);
    else {
      const top = topOf(row);
      blocks.set(top, [...(blocks.get(top) ?? []), row]);
    }
  }
  const listed = own
    .map((row): Listed => ({ row, blocks: blocks.get(row) ?? [] }))
    .sort((a, b) => waited(a.row) - waited(b.row));
  return groups
    .map(({ id, label }) => ({
      id,
      label,
      rows: listed.filter(({ row }) => groupOf(row.waitsOn.kind).id === id),
    }))
    .map((group) => ({
      ...group,
      held: group.rows.reduce((sum, { blocks: under }) => sum + 1 + under.length, 0),
    }))
    .filter(({ held }) => held > 0)
    .sort((a, b) => b.held - a.held);
}

/** The page's title: how many items are stuck, and the rule in a few words. */
function StuckTitle({ page, id }: { page: StuckOverview; id: string }) {
  const { recordedCount, countReason, notes: pageNotes } = page;
  const gaps = [countReason, ...pageNotes].join(" ");
  return (
    <h2 id={id} className="stuck-title">
      {recordedCount === null ? (
        <span title={gaps}>Not known</span>
      ) : (
        <span className="stuck-count" title={gaps}>
          {formatCount(recordedCount)}
          {page.total === null ? "+" : ""} stuck
        </span>
      )}
      <span className="stuck-rule">nothing moved for {page.inactivityMs / 3_600_000} h</span>
    </h2>
  );
}

export function StuckWork({
  selection,
  observedAt,
  onWindowRead,
  counts,
}: Pick<SurfaceProps, "selection" | "onWindowRead"> & {
  observedAt: string | null;
  counts?: ReactNode;
}) {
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
  const asOf = first ? Date.parse(first.asOf) : 0;
  const published = first ? new Date(first.receipt.publishedAt).toISOString().slice(11, 16) : null;

  return (
    <main className="overview overview-stuck" data-overview-ready={first ? "" : undefined}>
      <header className="stuck-head">
        {first ? (
          <StuckTitle page={first} id={heading} />
        ) : (
          <h2 id={heading} className="stuck-title">
            Stuck
          </h2>
        )}
        <span className="stuck-data">
          {first?.receipt.refreshError ? (
            <span className="form-error" title={first.receipt.refreshError}>
              Refresh failed
            </span>
          ) : (
            published && `Data from ${published}`
          )}
        </span>
      </header>
      {counts}
      {query.isPending && (
        <p className="loading" role="status">
          Loading…
        </p>
      )}
      {first?.recordedCount === null && (
        <p className="stuck-empty">Which issues belong here is not known.</p>
      )}
      {first && first.recordedCount !== null && rows.length === 0 && (
        <p className="stuck-empty">
          {first.total === 0 ? "Nothing is stuck." : "No stuck item found."}
        </p>
      )}
      {rows.length > 0 && (
        <section className="stuck-list" aria-labelledby={heading}>
          {groupRows(rows).map((group) => (
            <section key={group.id} className="stuck-group" data-group={group.id}>
              <h3>
                {group.label}{" "}
                <span className="stuck-group-count">
                  {formatCount(group.held)}
                  {query.hasNextPage ? "+" : ""}
                </span>
              </h3>
              <ul>
                {group.rows.map(({ row, blocks: under }) => (
                  <li key={row.item.href} className="stuck-entry">
                    <ul>
                      <StuckRow row={row} asOf={asOf} />
                      {under.map((blocked) => (
                        <StuckRow key={blocked.item.href} row={blocked} asOf={asOf} under />
                      ))}
                    </ul>
                  </li>
                ))}
              </ul>
            </section>
          ))}
        </section>
      )}
      {query.error && (
        <LoadError
          error={query.error}
          reload={() => void client.resetQueries({ queryKey: options.queryKey, exact: true })}
          action={first ? "Reload" : "Retry"}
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
            Load more
          </Button>
        </div>
      )}
    </main>
  );
}
