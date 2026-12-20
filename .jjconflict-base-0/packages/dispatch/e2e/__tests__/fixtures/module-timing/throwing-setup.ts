/** A global setup that throws synchronously: a plain function, not async, so its error leaves the
 *  observer's span through `measured`'s synchronous catch rather than as a rejection. */
export default function setup(): void {
  throw new Error("deliberate fixture global setup failure");
}
