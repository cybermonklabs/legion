/**
 * The interval the variable `variable` names in `env`, in milliseconds, where it names a whole
 * number from 1 to `defaultMs` written in digits alone, as cipher-client's and envoy-config's
 * variables are read; else `defaultMs`. A test that runs Claude Code and this plugin's processes
 * for real names a shorter one, so that its rows do not sit out the product's full wait each time
 * it comes round. No value makes the wait longer than `defaultMs`. Any other value (a sign, a
 * space, a point, an exponent, a `0x` or `0b` prefix) is refused with a warning that names it,
 * and `defaultMs` stands.
 */
export function shorterInterval(
  env: Readonly<Record<string, string | undefined>>,
  variable: string,
  defaultMs: number,
  warn: (text: string) => void,
): number {
  const raw = env[variable]
  if (raw === undefined || raw === "") return defaultMs
  const named = /^[1-9]\d*$/.test(raw) ? Number(raw) : Number.NaN
  if (named <= defaultMs) return named
  warn(
    `${variable}=${raw} is no whole number of milliseconds from 1 to ${defaultMs} written in digits, so the wait stays ${defaultMs} ms`,
  )
  return defaultMs
}
