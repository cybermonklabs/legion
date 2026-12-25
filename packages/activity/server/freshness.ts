import { z } from "zod";

/** The wait between the end of one refresh and the start of the next, unless the deployment sets
 * `ACTIVITY_REFRESH_SECONDS`. */
export const defaultRefreshSeconds = 300;

/** The longest wait a timer holds: Bun and Node run a delay over 2^31 - 1 ms at once. */
export const maxRefreshSeconds = Math.floor((2 ** 31 - 1) / 1_000);

/** `ACTIVITY_REFRESH_SECONDS`, as the service's settings and the receipt's age limit both read it:
 * whole seconds that a timer can wait. */
export const refreshSecondsSetting = z.coerce
  .number()
  .int()
  .positive()
  .max(maxRefreshSeconds)
  .default(defaultRefreshSeconds);

export function refreshSeconds(env: Record<string, string | undefined> = process.env): number {
  return refreshSecondsSetting.parse(env.ACTIVITY_REFRESH_SECONDS);
}

/**
 * How old the data may get in normal running, in seconds after its generation was published:
 * the wait before the next refresh plus the usual time a refresh takes from its cut to its
 * publication (`usualRefreshMs`, the median of the recent refreshes). A refresh slower than
 * usual can pass it. This is the one place the page's age limit comes from.
 */
export function ageLimitSeconds(
  usualRefreshMs: number,
  env: Record<string, string | undefined> = process.env
): number {
  return refreshSeconds(env) + Math.ceil(Math.max(0, usualRefreshMs) / 1_000);
}
