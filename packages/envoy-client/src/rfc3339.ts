const RFC3339 = /^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(?:\.(\d+))?(Z|[+-]\d{2}:\d{2})$/;

export function rfc3339Millis(text: string): number | undefined {
  const match = RFC3339.exec(text);
  if (match === null) return undefined;
  const fraction = (match[2] ?? "").padEnd(3, "0").slice(0, 3);
  const ms = Date.parse(`${match[1]}.${fraction}${match[3]}`);
  return Number.isNaN(ms) ? undefined : ms;
}

export function rfc3339MillisIfSet(value: unknown): number | undefined {
  const ms = typeof value === "string" ? rfc3339Millis(value) : undefined;
  return ms !== undefined && ms > 0 ? ms : undefined;
}

const DISPATCH_TIME =
  /^(\d{4}-\d{2}-\d{2})T(?:[01]?\d|2[0-3]):[0-5]\d:[0-5]\d(?:[.,]\d+)?(?:Z|[+-](?:[01]\d|2[0-4]):(?:[0-5]\d|60))$/;

/**
 * Whether Dispatch reads the text as a time. It reads one as Go's time.Parse does, which takes more
 * than RFC 3339: an hour of one digit, a comma before the fraction, an offset of up to 24:60.
 */
export function isDispatchTime(text: string): boolean {
  const day = DISPATCH_TIME.exec(text)?.[1];
  const at = day === undefined ? Number.NaN : Date.parse(`${day}T00:00:00Z`);
  return !Number.isNaN(at) && new Date(at).toISOString().startsWith(`${day}T`);
}
