import { Button } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { type FormEvent, useState } from "react";
import type { FleetReading } from "../../../../shared/fleet";
import { api } from "../../lib/api";
import { Sessions } from "./Sessions";
import { Trees } from "./Trees";
import "./fleet.css";

const windows = [
  [6, "6 hours"],
  [24, "One day"],
  [72, "3 days"],
  [168, "7 days"],
] as const;
const thresholds = [
  [15, "15 minutes"],
  [30, "30 minutes"],
  [60, "One hour"],
  [180, "3 hours"],
  [360, "6 hours"],
  [1_440, "1 day"],
] as const;
const time = new Intl.DateTimeFormat(undefined, {
  month: "short",
  day: "numeric",
  hour: "2-digit",
  minute: "2-digit",
  timeZoneName: "short",
});
const clock = new Intl.DateTimeFormat(undefined, {
  hour: "2-digit",
  minute: "2-digit",
  timeZoneName: "short",
});
const selectStyle = "min-h-8 rounded-md border border-border bg-bg px-2 text-sm";

export function FleetView() {
  const [hours, setHours] = useState(24);
  const [quiet, setQuiet] = useState(60);
  const [at, setAt] = useState<string>();
  const [draft, setDraft] = useState("");
  const [pickTime, setPickTime] = useState(false);
  const [tab, setTab] = useState<"sessions" | "trees" | "quiet">("sessions");
  const reading = useQuery({
    queryKey: ["fleet", at, hours, quiet],
    queryFn: ({ signal }) => {
      const params = new URLSearchParams({ hours: String(hours), quiet: String(quiet) });
      if (at) params.set("at", at);
      return api<FleetReading>(`/api/fleet?${params}`, { signal });
    },
    retry: false,
    refetchOnWindowFocus: false,
  });
  const result = reading.data;
  const threshold = thresholds.find(([value]) => value === quiet)?.[1];
  function applyTime(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!draft) return;
    setAt(new Date(draft).toISOString());
    setPickTime(false);
  }
  const stats = [
    ["sessions", result?.rows.length, "Running sessions"],
    ["trees", result?.trees.length, "Launch trees"],
    [
      "quiet",
      result?.rows.some((row) => row.activityCoverage === "current" || row.quiet)
        ? result.quietCount
        : undefined,
      "No activity recorded",
    ],
  ] as const;
  return (
    <div className="flex min-h-0 flex-1 flex-col gap-3">
      <div className="flex flex-wrap items-end justify-between gap-x-8 gap-y-2">
        <div>
          <h1 className="text-2xl font-semibold tracking-tight sm:text-3xl">Fleet</h1>
          <p className="text-sm text-text-muted">Which agent sessions are running?</p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <Button
            variant="secondary"
            aria-expanded={pickTime}
            onClick={() => setPickTime(!pickTime)}
          >
            {at ? "Past moment ▾" : "Now ▾"}
          </Button>
          <label className="flex items-center gap-1 text-xs text-text-muted">
            Window{" "}
            <select
              className={selectStyle}
              value={hours}
              onChange={(event) => setHours(Number(event.currentTarget.value))}
            >
              {windows.map(([value, label]) => (
                <option key={value} value={value}>
                  {label}
                </option>
              ))}
            </select>
          </label>
          <Button
            variant="ghost"
            pending={reading.isFetching}
            onClick={() => void reading.refetch()}
          >
            Refresh
          </Button>
        </div>
      </div>
      {pickTime && (
        <form
          onSubmit={applyTime}
          className="flex flex-wrap items-end gap-2 rounded-lg border border-border bg-surface p-2"
        >
          <label className="grid gap-1 text-xs text-text-muted">
            Moment (local time)
            <input
              className={selectStyle}
              type="datetime-local"
              required
              value={draft}
              onChange={(event) => setDraft(event.currentTarget.value)}
            />
          </label>
          <Button type="submit" variant="primary">
            Show moment
          </Button>
          <Button
            variant="ghost"
            type="button"
            onClick={() => {
              setAt(undefined);
              setPickTime(false);
            }}
          >
            Use now
          </Button>
        </form>
      )}
      <div className="grid grid-cols-3 gap-2">
        {stats.map(([id, count, label]) => (
          <button
            type="button"
            key={id}
            aria-pressed={tab === id}
            onClick={() => setTab(id)}
            className="flex min-h-19 min-w-0 cursor-pointer flex-col items-start justify-start rounded-lg border border-border bg-surface px-2 py-2 text-left whitespace-normal hover:bg-surface-hover aria-pressed:border-accent sm:px-4"
          >
            <span className="text-2xl leading-7 font-semibold tabular-nums">{count ?? "—"}</span>
            <span className="text-[11px] leading-tight text-text-muted sm:text-sm">{label}</span>
            {id === "quiet" && (
              <span className="text-[10px] leading-tight text-text-muted sm:text-xs">
                over {threshold?.toLowerCase()} before import
              </span>
            )}
          </button>
        ))}
      </div>
      <div className="flex flex-wrap items-center justify-between gap-x-2 gap-y-1 text-xs text-text-muted">
        <span title={result ? time.format(result.to) : undefined}>
          {result
            ? result.historical
              ? `Moment · ${time.format(result.to)}`
              : `Read · ${clock.format(result.to)}`
            : reading.isPending
              ? "Reading Fleet records…"
              : "Fleet records unavailable"}
        </span>
        <label className="flex items-center gap-1">
          No activity for{" "}
          <select
            className={selectStyle}
            value={quiet}
            onChange={(event) => setQuiet(Number(event.currentTarget.value))}
          >
            {thresholds.map(([value, label]) => (
              <option key={value} value={value}>
                {label}
              </option>
            ))}
          </select>
        </label>
      </div>
      {result && result.frontiers.length > 0 && (
        <div className="shrink-0 space-y-1 text-xs text-text-muted">
          {result.frontiers
            .filter(({ kind }) => kind === "box")
            .map(({ host, at }) => (
              <p key={host}>
                {host} ·{" "}
                {at
                  ? `Box records imported up to ${time.format(at)}`
                  : "Box import time not recorded"}
              </p>
            ))}
          {result.frontiers.some(({ kind }) => kind === "pod") && (
            <details>
              <summary className="cursor-pointer rounded">Pod import times by host</summary>
              <ul className="max-h-24 space-y-1 overflow-auto p-2">
                {result.frontiers
                  .filter(({ kind }) => kind === "pod")
                  .map(({ host, at }) => (
                    <li key={host}>
                      {host} ·{" "}
                      {at
                        ? `Records imported up to ${time.format(at)}`
                        : "Import time not recorded"}
                    </li>
                  ))}
              </ul>
            </details>
          )}
        </div>
      )}
      {result?.coverage.length ? (
        <p role="status" className="text-xs text-text-muted">
          {result.coverage[0]} {result.coverage.slice(1).join(" ")}
        </p>
      ) : null}
      {reading.error && (
        <p role="alert" className="text-sm text-danger">
          {reading.error.message}
        </p>
      )}
      {result &&
        (tab === "trees" ? (
          <Trees trees={result.trees} />
        ) : (
          <Sessions
            rows={result.rows}
            quietOnly={tab === "quiet"}
            hours={hours}
            frontiers={result.frontiers}
          />
        ))}
      <details className="shrink-0 text-xs text-text-muted">
        <summary className="cursor-pointer rounded py-1">What the records can show</summary>
        <div className="max-h-32 space-y-2 overflow-auto rounded-md border border-border bg-surface p-2">
          <p>
            The activity count compares the last activity with the newest records imported for that
            host. It excludes sessions when the import does not cover them or the box has a newer
            local transcript. A gap in these records does not mean the agent stopped working.
          </p>
          <p>
            Repeat counts include the last recorded call and earlier calls with the same tool and
            stored arguments in the selected window. Other calls can occur between matches. The
            count does not say what a call waits for.
          </p>
          <p>
            Who authorized a launch, whether work overlaps, what work remains, and whether it is
            safe to stop: not recorded as fleet-wide facts. Pod CPU and memory are requests, not
            measured use.
          </p>
        </div>
      </details>
    </div>
  );
}
