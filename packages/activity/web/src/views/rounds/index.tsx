import { Badge, Button } from "@legion/design/ui";
import type { ColumnDef } from "@tanstack/react-table";
import { ScatterChart } from "echarts/charts";
import { GridComponent, TooltipComponent } from "echarts/components";
import { init, use } from "echarts/core";
import { SVGRenderer } from "echarts/renderers";
import { useEffect, useRef, useState } from "react";
import type { RoundsResponse } from "../../../../server/views/rounds";
import type { RoundReceipt } from "../../../../server/views/rounds-model";
import { useTimeWindow } from "../../lib/time-window";
import { AskAbout, ExternalRecordLink, ViewHeading } from "../../lib/view-ui";
import type { ViewProps } from "../../routes";
import {
  ActivityTable,
  duration,
  Figures,
  pullHref,
  RecordTime,
  sourceLink,
  titleCase,
  useActivityView,
  ViewState,
} from "../status-since/presentation";

use([ScatterChart, GridComponent, TooltipComponent, SVGRenderer]);

const clock = new Intl.DateTimeFormat("en", {
  month: "short",
  day: "numeric",
  hour: "numeric",
  minute: "2-digit",
  timeZone: "UTC",
  hourCycle: "h23",
});
const attention = [
  "failure",
  "timed_out",
  "changes_requested",
  "action_required",
  "startup_failure",
];
function RoundChart({ rows, from, to }: { rows: RoundReceipt[]; from: number; to: number }) {
  const element = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!element.current) return;
    const node = element.current;
    const chart = init(node, undefined, { renderer: "svg" });
    const theme = getComputedStyle(node);
    const muted = theme.getPropertyValue("--color-text-muted").trim();
    const accent = theme.getPropertyValue("--color-danger").trim();
    const foreground = theme.getPropertyValue("--color-text").trim();
    const bg = theme.getPropertyValue("--color-bg").trim();
    const border = theme.getPropertyValue("--color-border").trim();
    chart.setOption({
      useUTC: true,
      animation: false,
      grid: { left: 53, right: 18, top: 10, bottom: 28 },
      tooltip: {
        renderMode: "richText",
        confine: true,
        trigger: "item",
        backgroundColor: bg,
        textStyle: { color: foreground },
      },
      xAxis: {
        type: "time",
        min: from,
        max: to,
        splitNumber: 3,
        axisLabel: { color: muted, hideOverlap: true },
        axisLine: { lineStyle: { color: border } },
        splitLine: { show: false },
      },
      yAxis: {
        type: "category",
        data: ["Checks", "Reviews"],
        axisLabel: { color: muted },
        axisTick: { show: false },
        axisLine: { show: false },
        splitLine: { show: true, lineStyle: { color: border } },
      },
      series: [
        {
          type: "scatter",
          encode: { x: 0, y: 1, tooltip: [2, 3], itemName: 2 },
          data: rows.map((row) => ({
            value: [
              Math.max(from, row.at),
              row.kind === "review" ? 1 : 0,
              `${row.label || titleCase(row.kind)} · ${titleCase(row.verdict)}`,
              `${clock.format(row.at)} UTC`,
            ],
            symbol: attention.includes(row.verdict.toLowerCase()) ? "triangle" : "circle",
            symbolSize: 8,
            itemStyle: {
              color: attention.includes(row.verdict.toLowerCase()) ? accent : foreground,
            },
          })),
        },
      ],
    });
    const resize = new ResizeObserver(() => chart.resize());
    resize.observe(node);
    return () => {
      resize.disconnect();
      chart.dispose();
    };
  }, [rows, from, to]);
  return (
    <figure className="rounded-lg border border-border bg-surface px-2 pt-2">
      <div
        ref={element}
        role="img"
        aria-label="Time of each recorded review and check. Triangles mark verdicts that need attention. Exact times and verdicts are in the table."
        className="h-28 w-full"
      />
      <figcaption className="px-2 pb-2 text-xs text-text-muted">
        UTC · Triangles mark failures or requests for changes.
      </figcaption>
    </figure>
  );
}

interface RoundRow extends RoundReceipt {
  gapMs: number | null;
  priorSource?: string;
}
const columns: ColumnDef<RoundRow>[] = [
  {
    id: "name",
    accessorFn: (r) => `${titleCase(r.kind)} ${r.label}`,
    header: "Record",
    cell: ({ row: { original: r } }) => (
      <a href={r.source} className={`${sourceLink} block max-w-md`}>
        <span className="block line-clamp-2 font-medium">{r.label || titleCase(r.kind)}</span>
        <small className="text-xs text-text-muted">
          {titleCase(r.kind)}
          {r.revision ? ` · ${r.revision.slice(0, 6)}` : ""}
        </small>
      </a>
    ),
  },
  {
    id: "verdict",
    accessorFn: (r) => titleCase(r.verdict),
    header: "Verdict",
    cell: ({ getValue }) => <Badge>{String(getValue())}</Badge>,
  },
  {
    accessorKey: "at",
    header: "UTC",
    enableGlobalFilter: false,
    cell: ({ row: { original: r } }) => (
      <>
        <RecordTime at={r.at} />
        {r.started_at_ms === null && r.kind === "check" && (
          <small className="block text-xs text-text-muted">Seen</small>
        )}
        {r.ended_at_ms !== null && r.started_at_ms !== null && r.ended_at_ms >= r.started_at_ms && (
          <small className="block text-xs text-text-muted">
            {duration(r.ended_at_ms - r.started_at_ms)}
          </small>
        )}
      </>
    ),
  },
  {
    accessorKey: "gapMs",
    header: "Gap",
    enableGlobalFilter: false,
    cell: ({ row: { original: r } }) =>
      r.gapMs === null ? (
        "—"
      ) : (
        <a
          href={r.priorSource}
          className={`${sourceLink} tabular-nums`}
          title="Open the previous attempt"
        >
          {duration(r.gapMs)}
        </a>
      ),
  },
];

export function RoundsView(props: ViewProps) {
  return <RoundsDetail key={JSON.stringify([props.rootKey, props.tree.relatedRoots])} {...props} />;
}

function RoundsDetail(props: ViewProps) {
  const window = useTimeWindow();
  const [choice, setChoice] = useState(
    () => new URLSearchParams(globalThis.location.search).get("pull") ?? ""
  );
  const [allTime, setAllTime] = useState(
    () => new URLSearchParams(globalThis.location.search).get("allTime") === "1"
  );
  function selectPull(pull: string, all: boolean) {
    const url = new URL(globalThis.location.href);
    if (pull) url.searchParams.set("pull", pull);
    else url.searchParams.delete("pull");
    if (all) url.searchParams.set("allTime", "1");
    else url.searchParams.delete("allTime");
    globalThis.history.replaceState(null, "", url);
    setChoice(pull);
    setAllTime(all);
  }
  const query = useActivityView<RoundsResponse>(
    "rounds",
    props,
    {
      from: window.from,
      to: window.to,
      ...(choice ? { pull: choice } : {}),
      allTime: allTime ? "1" : "0",
    },
    true
  );
  const data = query.data;
  const selected = data?.selected;
  const rounds = selected?.rounds ?? [];
  const reviews = rounds.filter((record) => record.kind === "review").length;
  const gaps = new Map(selected?.gaps.map((gap) => [gap.beforeId, gap]));
  const sources = new Map(
    selected?.rounds.filter((row) => row.kind === "check").map(({ id, source }) => [id, source])
  );
  const scopeEmpty = Boolean(
    data?.pulls.length && !data.scopeHasRounds && !choice && !query.isPlaceholderData
  );
  const chartStart = data?.allTime ? (rounds[0]?.at ?? data.from) : (data?.from ?? 0);
  const chartEnd = data?.allTime
    ? Math.max(chartStart + 60_000, rounds.at(-1)?.at ?? chartStart)
    : (data?.to ?? 0);
  const receipts =
    data?.coverage &&
    [data.coverage.reviewReceipts ? "review" : null, data.coverage.checkReceipts ? "check" : null]
      .filter(Boolean)
      .join(" and ");
  return (
    <section
      className="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto sm:gap-4"
      aria-labelledby="rounds-heading"
    >
      <ViewHeading
        id="rounds-heading"
        question="What did reviews and checks find?"
        readAt={data?.readAt}
      />
      {data ? (
        <>
          <Figures
            items={[
              { value: data.pulls.length, label: "Pull requests" },
              ...(!selected || scopeEmpty
                ? []
                : [
                    {
                      value: query.isPlaceholderData ? ("—" as const) : reviews,
                      label: "Reviews here",
                    },
                    {
                      value: query.isPlaceholderData ? ("—" as const) : rounds.length - reviews,
                      label: "Checks here",
                    },
                  ]),
            ]}
          />
          {scopeEmpty ? (
            <div className="flex flex-wrap items-center gap-2">
              <p className="text-sm text-text-muted">
                {data.allTime
                  ? "No rounds recorded for any pull request in this tree."
                  : "No rounds recorded for any pull request in this tree during the selected window."}
              </p>
              <Button variant="secondary" onClick={() => selectPull("", !data.allTime)}>
                {data.allTime ? "Back to selected window" : "Show all time"}
              </Button>
            </div>
          ) : selected ? (
            <>
              <div className="flex flex-wrap items-center gap-2 border-t border-border pt-3">
                <select
                  aria-label="Pull request"
                  className="min-h-10 w-full max-w-xl truncate rounded-md border border-border-strong bg-bg px-2 text-sm sm:w-auto"
                  value={
                    query.isPlaceholderData && choice
                      ? choice
                      : `${selected.pull.repo}/${selected.pull.number}`
                  }
                  onChange={(event) => selectPull(event.currentTarget.value, false)}
                >
                  {data.pulls.map((pull) => (
                    <option key={pullHref(pull)} value={`${pull.repo}/${pull.number}`}>
                      #{pull.number} · {pull.title || pull.repo}
                    </option>
                  ))}
                </select>
                {!query.isPlaceholderData && (
                  <>
                    <AskAbout
                      pull={selected.pull}
                      issue={selected.pull.current_issue || selected.pull.merged_issue || undefined}
                    />
                    <ExternalRecordLink href={pullHref(selected.pull)} />
                  </>
                )}
                {data.allTime && (
                  <Button
                    variant="ghost"
                    onClick={() =>
                      selectPull(`${selected.pull.repo}/${selected.pull.number}`, false)
                    }
                  >
                    Back to selected window
                  </Button>
                )}
              </div>
              {query.isPlaceholderData ? (
                <ViewState error={null} />
              ) : selected.rounds.length > 0 ? (
                <>
                  <RoundChart rows={selected.rounds} from={chartStart} to={chartEnd} />
                  <p className="text-xs text-text-muted">
                    Gaps connect repeated attempts of the same check only when both times are
                    recorded.
                  </p>
                  <ActivityTable
                    key={pullHref(selected.pull)}
                    rows={selected.rounds.map((r) => {
                      const gap = r.kind === "check" ? gaps.get(r.id) : undefined;
                      return {
                        ...r,
                        gapMs: gap?.gapMs ?? null,
                        priorSource: gap ? sources.get(gap.afterId) : undefined,
                      };
                    })}
                    columns={columns}
                    description="Review and check rounds"
                    matches="name, type or verdict"
                    empty="No records."
                    initialSorting={[{ id: "at", desc: false }]}
                    numeric={["gapMs"]}
                    pageSize={4}
                  />
                </>
              ) : (
                <div className="rounded-lg border border-border bg-surface p-4">
                  <p className="font-medium">
                    {data.allTime
                      ? "No recorded rounds for this pull request"
                      : "No recorded rounds in this window"}
                  </p>
                  {data.coverage && (
                    <p className="mt-1 text-xs text-text-muted">
                      {receipts
                        ? `GitHub ${receipts} receipts exist for this repository, but none in this window link to the selected pull request.`
                        : "No review or check receipts were recorded for this repository in this window."}
                    </p>
                  )}
                  {!data.allTime && (
                    <div className="mt-2">
                      <Button
                        variant="secondary"
                        onClick={() =>
                          selectPull(`${selected.pull.repo}/${selected.pull.number}`, true)
                        }
                      >
                        Show all time
                      </Button>
                    </div>
                  )}
                </div>
              )}
            </>
          ) : (
            <p className="text-sm text-text-muted">
              Dispatch recorded no pull requests credited to this tree.
            </p>
          )}
        </>
      ) : (
        <>
          <ViewState error={query.error} retry={() => void query.refetch()} />
          {allTime && query.error && (
            <Button variant="secondary" onClick={() => selectPull(choice, false)}>
              Back to selected window
            </Button>
          )}
        </>
      )}
    </section>
  );
}
