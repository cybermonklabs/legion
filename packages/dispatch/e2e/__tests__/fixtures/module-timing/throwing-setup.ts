/** Job: the global setup the module-timing fixture project runs under MODULE_TIMING_SETUP_THROW=1,
 *  which throws synchronously: a plain function, not async, so its error leaves the observer's
 *  span through `measured`'s synchronous catch rather than as a rejection. */
export default function setup(): void {
  throw new Error("deliberate fixture global setup failure");
}
