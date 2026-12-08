/** The reserved string attribute for an authored task estimate. Go's twin is pmdoc.SizeAttribute. */
export const SIZE_ATTRIBUTE = "size";

/** The largest positive total an authored size may hold, in whole minutes. */
export const PLAN_TASK_SIZE_MAX_MINUTES = 10_000;

/** Why a present size is invalid. Accepted strings are never rewritten. */
export function planTaskSizeProblem(value: unknown): string | undefined {
  if (typeof value !== "string" || !validSize(value)) {
    return `must be whole minutes, hours, or hours followed by minutes (45m, 2h, 1h30m), with a positive total of at most ${PLAN_TASK_SIZE_MAX_MINUTES} minutes`;
  }
  return undefined;
}

function validSize(value: string): boolean {
  let index = 0;
  let total = 0;
  let hours = false;
  while (index < value.length) {
    const start = index;
    let component = 0;
    while (index < value.length && value.charCodeAt(index) >= 48 && value.charCodeAt(index) <= 57) {
      const digit = value.charCodeAt(index) - 48;
      if (component > Math.floor((PLAN_TASK_SIZE_MAX_MINUTES - digit) / 10)) return false;
      component = component * 10 + digit;
      index += 1;
    }
    if (index === start) return false;
    const unit = value[index];
    index += 1;
    if (unit === "h" && !hours) {
      if (component > Math.floor(PLAN_TASK_SIZE_MAX_MINUTES / 60)) return false;
      total = component * 60;
      hours = true;
      if (index < value.length) continue;
    } else if (unit === "m") {
      if (component > PLAN_TASK_SIZE_MAX_MINUTES - total || index !== value.length) return false;
      total += component;
    } else {
      return false;
    }
    return total > 0;
  }
  return false;
}

/** Boundary and spelling cases shared by the server and editor tests. */
export const DISPATCH_TASK_SIZE_VALUES: readonly { value: string; ok: boolean }[] = [
  ...[
    "45m",
    "2h",
    "1h30m",
    "1m",
    "10000m",
    "166h40m",
    "0h1m",
    "1h0m",
    "1h60m",
    "00h001m",
    "00045m",
    "0002h",
    "0h10000m",
  ].map((value) => ({ value, ok: true })),
  ...[
    "",
    "0m",
    "0h",
    "0h0m",
    "00h000m",
    "10001m",
    "166h41m",
    "167h",
    "1h10000m",
    "2d",
    "30s",
    "-1m",
    "+1m",
    "1.5h",
    "1m2h",
    "1h2h",
    "1h2m3m",
    "1h30",
    "h",
    "m",
    "1",
    " 1m",
    "1m ",
    "1h 30m",
    "1H",
    "1M",
    "١m",
    "1m\n",
    "999999999999999999999999999999999999999h",
    "999999999999999999999999999999999999999m",
  ].map((value) => ({ value, ok: false })),
];
