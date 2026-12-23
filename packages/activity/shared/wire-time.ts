type TimeField = readonly [path: string, wireName?: string];
const pullTimes = (path: string): TimeField[] => [
  [`${path}.merged_at_ms`, "merged_at"],
  [`${path}.opened_at_ms`, "opened_at"],
  [`${path}.recorded_at_ms`, "recorded_at"],
];

const fields: Record<string, readonly TimeField[]> = {
  "/api/timeline": [
    ["sessions.*.spans.*.0"],
    ["sessions.*.spans.*.1"],
    ["sessions.*.markers.*.at"],
    ["markers.*.at"],
  ],
  "/api/sessions-by-issue": [["readAt"], ["issues.*.latestActivity"]],
  "/api/timeline/leads": [["leads.*.at"]],
  "/api/timeline/transcript": [["entries.*.at"]],
  "/api/status-since": [
    ["readAt"],
    ["since"],
    ["checkpoint.at"],
    ["changes.*.at"],
    ["changes.*.time"],
    ["filed.*.time"],
    ["asks.*.at"],
    ["comments.*.at"],
    ...pullTimes("open.*"),
    ...pullTimes("opened.*"),
    ...pullTimes("merged.*"),
    ...pullTimes("unknown.*"),
  ],
  "/api/rounds": [
    ["readAt"],
    ["from"],
    ["to"],
    ...pullTimes("pulls.*"),
    ...pullTimes("selected.pull"),
    ["selected.rounds.*.at"],
    ["selected.rounds.*.started_at_ms", "started_at"],
    ["selected.rounds.*.ended_at_ms", "ended_at"],
  ],
  "/api/when-done": [
    ["readAt"],
    ["treeRangeMs.*", "treeRange"],
    ["throughput.rangeMs.*", "range"],
    ["throughput.chart.*.0"],
  ],
  "/api/fleet": [
    ["readAt"],
    ["from"],
    ["to"],
    ["frontiers.*.at"],
    ["rows.*.lastActivity.at"],
    ["rows.*.lastCall.at"],
    ["rows.*.lastCall.firstAt"],
  ],
};

function renameIndex(parts: string[], wireName: string | undefined) {
  return wireName ? parts.length - (parts.at(-1) === "*" ? 2 : 1) : -1;
}

export function wireInstants(path: string) {
  const named = (fields[path] ?? []).map(([selector, wireName]) => {
    const parts = selector.split(".");
    const index = renameIndex(parts, wireName);
    if (wireName) parts[index] = wireName;
    return parts.join(".");
  });
  if (path === "/api/timeline") named.push("window.from", "window.to", "readAt");
  if (path === "/api/sessions-by-issue") named.push("window.from", "window.to");
  if (path === "/api/ask") named.push("receipt.window.from", "receipt.window.to");
  if (path === "/api/discovery")
    named.push(
      "lastRun.from",
      "lastRun.to",
      "candidates.*.occurredAt",
      "candidates.*.discoveredAt"
    );
  return named;
}

function convert(
  value: unknown,
  parts: string[],
  at: number,
  replacement: string | undefined,
  index: number,
  decode: boolean
): unknown {
  if (at === parts.length) {
    if (typeof value === "number" && !decode) return new Date(value).toISOString();
    if (typeof value === "string" && decode) return Date.parse(value);
    return value;
  }
  if (!value || typeof value !== "object") return value;
  const key = parts[at];
  if (key === "*") {
    if (Array.isArray(value)) {
      for (let i = 0; i < value.length; i++)
        value[i] = convert(value[i], parts, at + 1, replacement, index, decode);
    }
  } else if (key !== undefined) {
    const node = value as Record<string, unknown>;
    const from = at === index && decode ? (replacement ?? key) : key;
    const to = at === index && !decode ? (replacement ?? key) : key;
    if (Object.hasOwn(node, from)) {
      node[to] = convert(node[from], parts, at + 1, replacement, index, decode);
      if (to !== from) delete node[from];
    }
  }
  return value;
}

const codecs = Object.fromEntries(
  Object.entries(fields).map(([path, list]) => [
    path,
    list.map(([selector, rename]) => {
      const parts = selector.split(".");
      return { parts, rename, index: renameIndex(parts, rename) };
    }),
  ])
);

export function translateApiTimestamps(
  path: string,
  body: unknown,
  direction: "encode" | "decode"
) {
  for (const { parts, rename, index } of codecs[path] ?? [])
    convert(body, parts, 0, rename, index, direction === "decode");
  return body;
}

export function wireJson(path: string, body: unknown) {
  return Response.json(translateApiTimestamps(path, body, "encode"));
}
