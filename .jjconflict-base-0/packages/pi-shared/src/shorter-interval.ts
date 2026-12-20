/**
 * The interval the variable `variable` names in `env`, in milliseconds, where it names a whole
 * number from 1 to `defaultMs` written in digits alone; else `defaultMs`. The rules are those of
 * claude-envoy's own reader of the same name (`packages/claude-envoy/src/shorter-interval.ts`),
 * which this package cannot import, since that package depends on this one. A test that runs Oh My
 * Pi and these plugins for real names a shorter interval, so that its rows do not sit out the
 * product's full wait each time it comes round; no deployment sets one. No value makes the wait
 * longer than `defaultMs`. Any other value (a sign, a space, a point, an exponent, a `0x` or `0b`
 * prefix, a number above `defaultMs`) is refused with a warning that names it, and `defaultMs`
 * stands. An unset or empty variable is no value at all: `defaultMs`, with no warning.
 */
export function shorterInterval(
  env: Readonly<Record<string, string | undefined>>,
  variable: string,
  defaultMs: number,
  warn: (text: string) => void
): number {
  const raw = env[variable];
  if (raw === undefined || raw === "") return defaultMs;
  const named = /^[1-9]\d*$/.test(raw) ? Number(raw) : Number.NaN;
  if (named <= defaultMs) return named;
  warn(
    `${variable}=${raw} is no whole number of milliseconds from 1 to ${defaultMs} written in digits, so the wait stays ${defaultMs} ms`
  );
  return defaultMs;
}
