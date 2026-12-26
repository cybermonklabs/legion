import type { LiveSocketState } from "../../../api/live-socket-types";
import type { DeliveryTimelineWithMeasures } from "../../../api/types";
import { ageWords } from "../../../components/list/relative-time";

export type DeliveryFreshness = DeliveryTimelineWithMeasures["freshness"];

export const RECONCILE_INTERVAL_SECONDS = 5 * 60;

const STALE_INTERVALS = 3;

const RECONCILED = [
  { name: "prs", label: "PRs" },
  { name: "runs", label: "Deploy runs" },
  { name: "ci", label: "PR CI" },
] as const;

const READ_LIVE = [
  { name: "dispatch", label: "Dispatch" },
  { name: "agents", label: "Agents" },
] as const;

export type SourceName =
  | (typeof RECONCILED)[number]["name"]
  | (typeof READ_LIVE)[number]["name"]
  | "events"
  | "unfetchable";

export interface FreshnessRow {
  name: SourceName;
  red: boolean;
  text: string;
  detail: string;
}

function reconciledRow(
  name: (typeof RECONCILED)[number]["name"],
  label: string,
  freshness: DeliveryFreshness,
  nowMs: number
): FreshnessRow {
  const { last_reconcile_at: at, last_error: error } = freshness;
  if (at === null) {
    if (error !== null) {
      return {
        name,
        red: true,
        text: `${label} never checked: ${error}`,
        detail: `${label}: no reconcile pass has succeeded; the last one failed: ${error}`,
      };
    }
    return {
      name,
      red: true,
      text: `${label} never checked`,
      detail: `${label}: no check recorded yet`,
    };
  }
  const elapsedMs = nowMs - Date.parse(at);
  const age = ageWords(elapsedMs, "seconds");
  const checked = `${label}: last checked ${new Date(at).toLocaleString()} by the reconcile`;
  if (error !== null) {
    return {
      name,
      red: true,
      text: `${label} ${age}: ${error}`,
      detail: `${checked}; failed since: ${error}`,
    };
  }
  const limit = STALE_INTERVALS * RECONCILE_INTERVAL_SECONDS;
  if (elapsedMs > limit * 1000) {
    return {
      name,
      red: true,
      text: `${label} ${age}`,
      detail: `${checked}; no check for over ${limit / 60} min (expected every ${RECONCILE_INTERVAL_SECONDS / 60} min)`,
    };
  }
  return { name, red: false, text: `${label} ${age}`, detail: checked };
}

function eventsRow(lastEventAt: string | null, nowMs: number): FreshnessRow {
  if (lastEventAt === null) {
    return {
      name: "events",
      red: true,
      text: "Events never received",
      detail: "Events: no GitHub event processed yet",
    };
  }
  return {
    name: "events",
    red: false,
    text: `Events ${ageWords(nowMs - Date.parse(lastEventAt), "seconds")}`,
    detail: `Events: last GitHub event processed ${new Date(lastEventAt).toLocaleString()}`,
  };
}
function liveText(
  live: LiveSocketState,
  nowMs: number
): { text: string; red: boolean } | undefined {
  if (live.state === "reconnecting") {
    const lost = ageWords(nowMs - (live.since ?? nowMs), "seconds");
    return { red: true, text: `Reconnecting · lost ${lost}` };
  }
  if (live.state !== "open") return undefined;
  if (live.changedAt === null) return { red: false, text: "Live" };
  const age = ageWords(nowMs - Date.parse(live.changedAt), "seconds");
  return { red: false, text: `Live · last change ${age}` };
}

function asLive(
  row: FreshnessRow,
  label: string,
  live: { text: string; red: boolean } | undefined,
  stale: boolean
): FreshnessRow {
  if (live === undefined || row.red || stale) {
    return stale && !row.red
      ? { ...row, red: true, detail: `${row.detail}; Dispatch reports it stale` }
      : row;
  }
  return {
    ...row,
    red: live.red,
    text: `${label} ${live.text}`,
    detail: live.red
      ? `${label}: the live connection to Dispatch is lost; it is reconnecting`
      : `${label}: Dispatch sends this page every change as it is recorded`,
  };
}

export function sourceFreshness(
  body: DeliveryFreshness,
  nowMs: number,
  readAtMs: number,
  live: LiveSocketState
): FreshnessRow[] {
  const freshness = live.verdict?.freshness ?? body;
  const liveRow = liveText(live, nowMs);
  const stale = new Set(live.verdict?.stale ?? []);
  const readMs =
    live.state === "open"
      ? nowMs
      : live.state === "reconnecting"
        ? (live.since ?? readAtMs)
        : readAtMs;
  const readAge = ageWords(nowMs - readMs, "seconds");
  const rows: FreshnessRow[] = [
    ...RECONCILED.map(({ name, label }) =>
      asLive(reconciledRow(name, label, freshness, nowMs), label, liveRow, stale.has(name))
    ),
    ...READ_LIVE.map(({ name, label }) => ({
      name,
      red: false,
      text: `${label} ${readAge}`,
      detail: `${label}: read when the page was last answered, ${new Date(readMs).toLocaleString()}`,
    })),
    asLive(eventsRow(freshness.last_event_at, nowMs), "Events", liveRow, stale.has("events")),
  ];
  if (freshness.unfetchable_count > 0) {
    const count = freshness.unfetchable_count;
    rows.push({
      name: "unfetchable",
      red: true,
      text: `${count} pull request${count === 1 ? "" : "s"} can no longer be fetched from GitHub`,
      detail:
        "A 404 or 410 from GitHub for this pull request (or its repository) -- see the drill-down for which one and why.",
    });
  }
  return rows;
}
