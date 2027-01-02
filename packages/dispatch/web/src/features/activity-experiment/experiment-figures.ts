import type {
  Cost,
  ExperimentNumbers,
  HourNumbers,
  Unknown,
} from "@legion/contracts/dispatch-api-v2";

export type Band =
  | "model"
  | "tools"
  | "reply"
  | "polling"
  | "parked"
  | "stalled"
  | "interrupted"
  | "unknown"
  | "unsplit";

export const BANDS: readonly Band[] = [
  "model",
  "tools",
  "reply",
  "polling",
  "parked",
  "stalled",
  "interrupted",
  "unknown",
  "unsplit",
];

export const BAND_WORDS: Readonly<Record<Band, string>> = {
  interrupted: "interrupted",
  model: "model working",
  parked: "parked",
  polling: "polling",
  reply: "waiting for a reply (agent or person)",
  stalled: "stalled",
  tools: "tools running",
  unknown: "in a tool, work or wait not known",
  unsplit: "not split (no activity record)",
};

export type Group = "working" | "waiting" | "parked" | "stopped" | "unknown" | "unsplit";

export const GROUPS: readonly Group[] = [
  "working",
  "waiting",
  "parked",
  "stopped",
  "unknown",
  "unsplit",
];

export const GROUP_WORDS: Readonly<Record<Group, string>> = {
  parked: "parked",
  stopped: "stalled or interrupted",
  unknown: "work or wait not known",
  unsplit: "not split (no activity record)",
  waiting: "waiting or polling",
  working: "working",
};

export const GROUP_BANDS: Readonly<Record<Group, Band>> = {
  parked: "parked",
  stopped: "stalled",
  unknown: "unknown",
  unsplit: "unsplit",
  waiting: "reply",
  working: "model",
};

const STATE_BANDS: Readonly<Record<string, Band>> = {
  interrupted: "interrupted",
  message_wait: "reply",
  model: "model",
  no_spans: "unsplit",
  outside_classifier: "unsplit",
  parked: "parked",
  poll_loop: "polling",
  stalled: "stalled",
  tool_work: "tools",
};

const BAND_GROUPS: Readonly<Record<Band, Group>> = {
  interrupted: "stopped",
  model: "working",
  parked: "parked",
  polling: "waiting",
  reply: "waiting",
  stalled: "stopped",
  tools: "working",
  unknown: "unknown",
  unsplit: "unsplit",
};

export type Split<K extends string> = Readonly<Record<K, number>>;

export function zeros<K extends string>(keys: readonly K[]): Record<K, number> {
  return Object.fromEntries(keys.map((key) => [key, 0])) as Record<K, number>;
}

export function bandsOf(states: Readonly<Record<string, number>> | null | undefined): Split<Band> {
  const bands = zeros(BANDS);
  for (const [state, ms] of Object.entries(states ?? {})) {
    bands[STATE_BANDS[state] ?? "unknown"] += ms;
  }
  return bands;
}

export function groupsOf(bands: Split<Band>): Split<Group> {
  const groups = zeros(GROUPS);
  for (const band of BANDS) groups[BAND_GROUPS[band]] += bands[band];
  return groups;
}

export function totalOf<K extends string>(split: Split<K>): number {
  let total = 0;
  for (const ms of Object.values<number>(split)) total += ms;
  return total;
}

export interface LostPart {
  readonly band: Band;
  readonly ms: number;
}

const NOT_LOST: ReadonlySet<Band> = new Set<Band>(["model", "tools", "unknown", "unsplit"]);

export function lostParts(bands: Split<Band>): readonly LostPart[] {
  return BANDS.filter((band) => !NOT_LOST.has(band))
    .map((band) => ({ band, ms: bands[band] }))
    .filter((part) => part.ms > 0)
    .sort((a, b) => b.ms - a.ms);
}

export interface MoneyFigure {
  readonly atLeast: boolean;
  readonly unknown: Unknown | null;
  readonly usd: number | null;
}

export function moneyOf(cost: Cost, hours: readonly HourNumbers[]): MoneyFigure {
  if (cost.usd !== null && cost.usd !== undefined) {
    return { atLeast: false, unknown: null, usd: cost.usd };
  }
  const priced = hours.reduce(
    (sum, hour) => sum + (typeof hour.usd === "number" ? hour.usd : 0),
    0
  );
  if (cost.usd_unknown?.reason === "unpriced_call" && priced > 0) {
    return { atLeast: true, unknown: cost.usd_unknown, usd: priced };
  }
  return {
    atLeast: false,
    unknown: cost.usd_unknown ?? cost.calls_unknown ?? null,
    usd: null,
  };
}

export function lastAgentAt(numbers: ExperimentNumbers): string | null {
  return numbers.last_seen ?? null;
}

export const STOPPED_AFTER_MS = 3 * 3_600_000;

export function stoppedAt(numbers: ExperimentNumbers, cut: string): string | null {
  const last = lastAgentAt(numbers);
  if (last === null) return null;
  const end = Math.min(Date.parse(cut), Date.parse(numbers.data_to ?? cut));
  return end - Date.parse(last) >= STOPPED_AFTER_MS ? last : null;
}

export function peakSessions(hours: readonly HourNumbers[]): number {
  return hours.reduce((peak, hour) => Math.max(peak, hour.sessions ?? 0), 0);
}
