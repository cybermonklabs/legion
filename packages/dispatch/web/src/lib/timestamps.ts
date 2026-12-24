const RFC3339 = /^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(?:\.(\d+))?(Z|[+-]\d{2}:\d{2})$/;

interface Instant {
  fraction: string;
  second: number;
}

function parseInstant(value: string): Instant | undefined {
  const match = RFC3339.exec(value);
  if (match === null) return undefined;
  const second = Date.parse(`${match[1]}${match[3]}`);
  return Number.isNaN(second) ? undefined : { fraction: match[2] ?? "", second };
}

function instant(value: string): Instant {
  const parsed = parseInstant(value);
  if (parsed === undefined) {
    throw new Error(`not an RFC 3339 timestamp: ${JSON.stringify(value)}`);
  }
  return parsed;
}

export function isTimestamp(value: string): boolean {
  return parseInstant(value) !== undefined;
}

export function compareTimestamps(left: string, right: string): number {
  const a = instant(left);
  const b = instant(right);
  if (a.second !== b.second) {
    return a.second - b.second;
  }
  const width = Math.max(a.fraction.length, b.fraction.length);
  const leftFraction = a.fraction.padEnd(width, "0");
  const rightFraction = b.fraction.padEnd(width, "0");
  if (leftFraction === rightFraction) {
    return 0;
  }
  return leftFraction < rightFraction ? -1 : 1;
}

export function newestTimeFirst(first: string, second: string): number {
  const firstRead = isTimestamp(first);
  const secondRead = isTimestamp(second);
  if (firstRead && secondRead) return compareTimestamps(second, first);
  return Number(secondRead) - Number(firstRead);
}
