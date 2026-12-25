const counts = new Intl.NumberFormat();
const decimals = new Intl.NumberFormat(undefined, { maximumFractionDigits: 1 });
const utcMinute = new Intl.DateTimeFormat("en-GB", {
  month: "short",
  day: "numeric",
  hour: "2-digit",
  minute: "2-digit",
  timeZone: "UTC",
});
const utcSecond = new Intl.DateTimeFormat("en-GB", {
  month: "short",
  day: "numeric",
  hour: "2-digit",
  minute: "2-digit",
  second: "2-digit",
  timeZone: "UTC",
});

export function number(value: number) {
  return counts.format(value);
}

export function countLabel(value: number, noun: string, plural = `${noun}s`) {
  return `${number(value)} ${value === 1 ? noun : plural}`;
}

export function measureValue(value: number, uncertain: boolean) {
  if (!uncertain) return number(value);
  return value === 0 ? "Unknown" : `At least ${number(value)}`;
}

export function measureLabel(value: number, uncertain: boolean, noun: string, plural = `${noun}s`) {
  if (uncertain && value === 0) return `Unknown number of ${plural}`;
  return `${measureValue(value, uncertain)} ${value === 1 ? noun : plural}`;
}

export function duration(value: number) {
  if (value < 1_000) return `${number(value)} ms`;
  if (value < 60_000) return `${decimals.format(value / 1_000)} s`;
  if (value < 3_600_000) return `${decimals.format(value / 60_000)} min`;
  return `${decimals.format(value / 3_600_000)} h`;
}

export function stamp(value: string, seconds = false) {
  return (seconds ? utcSecond : utcMinute).format(Date.parse(value));
}

export function period(from: string, to: string, seconds = false) {
  return `${stamp(from, seconds)} – ${stamp(to, seconds)} UTC`;
}
